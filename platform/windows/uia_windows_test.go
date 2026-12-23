//go:build windows

package windows

import (
	"math"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"browser/a11y"
	"browser/internal/geom"
)

// recordHandler records actions.
type recordHandler struct {
	mu  sync.Mutex
	got []a11y.Action
}

func (h *recordHandler) Do(a a11y.Action) bool {
	h.mu.Lock()
	h.got = append(h.got, a)
	h.mu.Unlock()
	return true
}

func (h *recordHandler) last() (a11y.Action, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.got) == 0 {
		return a11y.Action{}, false
	}
	return h.got[len(h.got)-1], true
}

// comMethod calls method k of the COM interface pointer this. Objects
// whose addresses are passed (as uintptr(unsafe.Pointer(&x)) in the call
// expression) escape to the heap and do not move while our own
// callbacks run on this goroutine and grow its stack.
//
//go:uintptrescapes
func comMethod(this uintptr, k int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(ptrFromUintptr(this))
	fn := *(*uintptr)(ptrFromUintptr(vtbl + uintptr(k)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{this}, args...)...)
	return r
}

func comName(t *testing.T, simple uintptr) string {
	t.Helper()
	var v uiaVariant
	if hr := comMethod(simple, 5, propName, uintptr(unsafe.Pointer(&v))); hr != hrOK {
		t.Fatalf("GetPropertyValue: %#x", hr)
	}
	if v.vt != vtBSTR {
		return ""
	}
	s := bstrString(uintptr(v.val))
	procVariantClear.Call(uintptr(unsafe.Pointer(&v)))
	return s
}

func bstrString(b uintptr) string {
	if b == 0 {
		return ""
	}
	n := *(*uint32)(ptrFromUintptr(b - 4)) / 2
	return syscall.UTF16ToString(unsafe.Slice((*uint16)(ptrFromUintptr(b)), n))
}

func queryIface(t *testing.T, p uintptr, i int) uintptr {
	t.Helper()
	var out uintptr
	g := ifaceIIDs[i]
	if hr := comMethod(p, 0, uintptr(unsafe.Pointer(&g)), uintptr(unsafe.Pointer(&out))); hr != hrOK || out == 0 {
		pr, pi := lookupThis(p)
		var refs int32
		var mem uintptr
		if pr != nil {
			uiaReg.Lock()
			refs, mem = pr.refs, pr.mem
			uiaReg.Unlock()
		}
		t.Fatalf("QueryInterface(%d) on %#x: hr %#x out %#x; vtbl %#x (ours %#x), provider %v iface %d refs %d mem %#x",
			i, p, hr, out, *(*uintptr)(ptrFromUintptr(p)), uiaVtables[ifSimple], pr != nil, pi, refs, mem)
	}
	return out
}

// TestUIAProviderVtables drives the providers through their vtables (as
// the UIA core does), including the double-argument thunks.
func TestUIAProviderVtables(t *testing.T) {
	win := openTest(t, 400, 400)
	hub, _, page := testHub(t)
	page.Apply(&a11y.Update{Root: 1, Focus: 3, Scale: 2, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleRootWebArea, Children: []a11y.NodeID{2, 3, 5}, Bounds: geom.RectXYWH(0, 0, 400, 300)},
		{ID: 5, Parent: 1, Role: a11y.RoleSlider, Name: "Vol", HasRange: true, ValueMax: 10, ValueNow: 2,
			Actions: a11y.ActSetValue, Bounds: geom.RectXYWH(10, 100, 100, 20)},
	}})
	rec := &recordHandler{}
	page.SetHandler(rec, nil)
	stop, err := win.SetAccessibility(hub, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	b := win.bridgeUIA()
	uiaReg.Lock()
	base := len(uiaReg.byID)
	uiaReg.Unlock()

	root := b.rootProv.iface(ifSimple)
	frag := queryIface(t, root, ifFragment)
	defer comMethod(frag, 2)
	var wv uintptr
	if hr := comMethod(frag, 3, navLastChild, uintptr(unsafe.Pointer(&wv))); hr != hrOK || wv == 0 {
		t.Fatalf("Navigate(last child): %#x", hr)
	}
	var doc uintptr
	if hr := comMethod(wv, 3, navFirstChild, uintptr(unsafe.Pointer(&doc))); hr != hrOK || doc == 0 {
		t.Fatalf("web view has no child: %#x", hr)
	}
	docSimple := queryIface(t, doc, ifSimple)
	var ct uiaVariant
	comMethod(docSimple, 5, propControlType, uintptr(unsafe.Pointer(&ct)))
	if ct.vt != vtI4 || int32(ct.val) != uiaDocument {
		t.Errorf("document control type = %d/%d", ct.vt, int32(ct.val))
	}
	// parent of the document is the web view
	var par uintptr
	comMethod(doc, 3, navParent, uintptr(unsafe.Pointer(&par)))
	if par != wv {
		t.Errorf("parent of document %#x, want web view %#x", par, wv)
	}
	comMethod(par, 2)

	// focus is the page's link
	rootIf := queryIface(t, root, ifRoot)
	var foc uintptr
	if hr := comMethod(rootIf, 4, uintptr(unsafe.Pointer(&foc))); hr != hrOK || foc == 0 {
		t.Fatalf("GetFocus: %#x", hr)
	}
	focSimple := queryIface(t, foc, ifSimple)
	if n := comName(t, focSimple); n != "Go" {
		t.Errorf("focused name %q", n)
	}
	// Invoke on the link
	var inv uintptr
	comMethod(focSimple, 4, patInvoke, uintptr(unsafe.Pointer(&inv)))
	if inv == 0 {
		t.Fatal("link has no Invoke pattern")
	}
	comMethod(inv, 3)
	if a, ok := rec.last(); !ok || a.Kind != a11y.DoDefault || a.Node != 3 {
		t.Errorf("invoke action %+v", a)
	}
	comMethod(inv, 2)

	// ElementProviderFromPoint (doubles: thunk on amd64/arm64)
	ox, oy := b.clientOrigin()
	var hit uintptr
	x, y := ox+30*2, oy+100+60*2
	if hr := comMethod(rootIf, 3, uintptr(math.Float64bits(x)), uintptr(math.Float64bits(y)), uintptr(unsafe.Pointer(&hit))); hr != hrOK || hit == 0 {
		t.Fatalf("ElementProviderFromPoint: %#x", hr)
	}
	hitSimple := queryIface(t, hit, ifSimple)
	if n := comName(t, hitSimple); n != "Go" {
		t.Errorf("hit name %q (want link text)", n)
	}
	var rc [4]float64
	comMethod(hit, 5, uintptr(unsafe.Pointer(&rc)))
	if rc[0] != ox+20 || rc[1] != oy+200 || rc[2] != 80 || rc[3] != 40 {
		t.Errorf("bounding rect %v (origin %v,%v)", rc, ox, oy)
	}

	// RangeValue.SetValue(double) through the thunk
	var sl uintptr
	comMethod(doc, 3, navLastChild, uintptr(unsafe.Pointer(&sl)))
	slSimple := queryIface(t, sl, ifSimple)
	var rv uintptr
	comMethod(slSimple, 4, patRangeValue, uintptr(unsafe.Pointer(&rv)))
	if rv == 0 {
		t.Fatal("slider has no RangeValue")
	}
	if hr := comMethod(rv, 3, uintptr(math.Float64bits(7.5))); hr != hrOK {
		t.Errorf("RangeValue.SetValue: %#x", hr)
	}
	if a, _ := rec.last(); a.Kind != a11y.DoSetValue || a.Number != 7.5 || a.Node != 5 {
		t.Errorf("set value action %+v", a)
	}
	var max float64
	comMethod(rv, 6, uintptr(unsafe.Pointer(&max)))
	if max != 10 {
		t.Errorf("maximum %v", max)
	}
	// runtime ids
	var psa uintptr
	comMethod(sl, 4, uintptr(unsafe.Pointer(&psa)))
	if psa == 0 {
		t.Error("no runtime id")
	} else {
		oleaut32.NewProc("SafeArrayDestroy").Call(psa)
	}
	// a pattern the node does not have
	var none uintptr
	comMethod(slSimple, 4, patToggle, uintptr(unsafe.Pointer(&none)))
	if none != 0 {
		t.Error("slider offers Toggle")
	}
	// bogus this pointers are refused, not dereferenced
	var junk [4]uintptr
	if r := uiaAddRef(uintptr(unsafe.Pointer(&junk[0]))); r != 0 {
		t.Error("AddRef on unknown pointer")
	}

	for _, p := range []uintptr{rv, slSimple, sl, hitSimple, hit, focSimple, foc, rootIf, docSimple, doc, wv} {
		comMethod(p, 2)
	}
	uiaReg.Lock()
	left := len(uiaReg.byID)
	uiaReg.Unlock()
	if left != base {
		t.Errorf("providers alive after release: %d, want %d", left, base)
	}
}

// TestUIAClient walks the window with the real UI Automation client
// (CUIAutomation), end to end through the UIA core.
func TestUIAClient(t *testing.T) {
	win := openTest(t, 400, 400)
	hub, _, page := testHub(t)
	stop, err := win.SetAccessibility(hub, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	type result struct {
		names      []string
		pointName  string
		pointOurs  bool // the point is over the test window (interactive desktop)
		foreground bool
		focusName  string
		err        string
	}
	done := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		procCoInitializeEx.Call(0, 0) // MTA
		defer procCoUninitialize.Call()
		clsid := mkGUID(0xff48dba4, 0x60ef, 0x4201, 0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e)
		iid := mkGUID(0x30cbe57d, 0xd9d0, 0x452a, 0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee)
		var auto uintptr
		hr, _, _ := ole32.NewProc("CoCreateInstance").Call(uintptr(unsafe.Pointer(&clsid)), 0, 1|4,
			uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&auto)))
		if hr != 0 || auto == 0 {
			done <- result{err: "CoCreateInstance(CUIAutomation) failed"}
			return
		}
		defer comMethod(auto, 2)
		var el uintptr
		if hr := comMethod(auto, 6, win.hwnd, uintptr(unsafe.Pointer(&el))); hr != 0 || el == 0 {
			done <- result{err: "ElementFromHandle failed"}
			return
		}
		var walker uintptr
		comMethod(auto, 16, uintptr(unsafe.Pointer(&walker))) // get_RawViewWalker
		if walker == 0 {
			var cond uintptr
			comMethod(auto, 21, uintptr(unsafe.Pointer(&cond))) // CreateTrueCondition
			if cond != 0 {
				comMethod(auto, 13, cond, uintptr(unsafe.Pointer(&walker))) // CreateTreeWalker
				comMethod(cond, 2)
			}
		}
		if walker == 0 {
			comMethod(auto, 14, uintptr(unsafe.Pointer(&walker))) // get_ControlViewWalker
		}
		if walker == 0 {
			comMethod(el, 2)
			done <- result{err: "no raw view walker"}
			return
		}
		var names []string
		var walk func(e uintptr, depth int)
		walk = func(e uintptr, depth int) {
			var b uintptr
			comMethod(e, 23, uintptr(unsafe.Pointer(&b))) // get_CurrentName
			names = append(names, bstrString(b))
			oleaut32.NewProc("SysFreeString").Call(b)
			if depth > 10 {
				return
			}
			var c uintptr
			comMethod(walker, 4, e, uintptr(unsafe.Pointer(&c)))
			for i := 0; c != 0 && i < 50; i++ {
				walk(c, depth+1)
				var nx uintptr
				comMethod(walker, 6, c, uintptr(unsafe.Pointer(&nx)))
				comMethod(c, 2)
				c = nx
			}
		}
		walk(el, 0)
		comMethod(el, 2)
		comMethod(walker, 2)
		res := result{names: names}

		// ElementFromPoint (POINT by value) on the link text: page origin
		// (0,100), scale 2, text at css (10,50)-(50,70)
		ox, oy := win.bridgeUIA().clientOrigin()
		pt := uintptr(uint32(int32(ox+60))) | uintptr(uint32(int32(oy+220)))<<32
		var pe uintptr
		top, _, _ := user32.NewProc("WindowFromPoint").Call(pt)
		res.pointOurs = top == win.hwnd
		if unsafe.Sizeof(uintptr(0)) == 8 && comMethod(auto, 7, pt, uintptr(unsafe.Pointer(&pe))) == 0 && pe != 0 {
			var b uintptr
			comMethod(pe, 23, uintptr(unsafe.Pointer(&b)))
			res.pointName = bstrString(b)
			oleaut32.NewProc("SysFreeString").Call(b)
			comMethod(pe, 2)
		}

		// focus-changed events: a handler object of our own
		got := make(chan string, 16)
		var hvt [4]uintptr
		iidHandler := mkGUID(0xc270f6b5, 0x5c69, 0x4290, 0x97, 0x45, 0x7a, 0x7f, 0x97, 0x16, 0x94, 0x68)
		iidAgile := mkGUID(0x94ea2b94, 0xe9cc, 0x49e0, 0xc0, 0xff, 0xee, 0x64, 0xca, 0x8f, 0x5b, 0x90)
		hvt[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
			g := *(*comGUID)(ptrFromUintptr(riid))
			if g == iidUnknown || g == iidHandler || g == iidAgile {
				putPtr(ppv, this)
				return 0
			}
			putPtr(ppv, 0)
			return hrNoInterface
		})
		hvt[1] = syscall.NewCallback(func(this uintptr) uintptr { return 1 })
		hvt[2] = syscall.NewCallback(func(this uintptr) uintptr { return 1 })
		hvt[3] = syscall.NewCallback(func(this, sender uintptr) uintptr {
			var b uintptr
			comMethod(sender, 23, uintptr(unsafe.Pointer(&b)))
			select {
			case got <- bstrString(b):
			default:
			}
			oleaut32.NewProc("SysFreeString").Call(b)
			return 0
		})
		handler := &struct{ vt uintptr }{uintptr(unsafe.Pointer(&hvt[0]))}
		if comMethod(auto, 39, 0, uintptr(unsafe.Pointer(handler))) == 0 { // AddFocusChangedEventHandler
			procSetForegroundWindow.Call(win.hwnd)
			fg, _, _ := user32.NewProc("GetForegroundWindow").Call()
			res.foreground = fg == win.hwnd
			page.Apply(&a11y.Update{Root: 1, Focus: 2, Scale: 2, Events: []a11y.Event{{Kind: a11y.EventFocus, Node: 2}}})
			// other windows' focus events may come first
			deadline := time.After(5 * time.Second)
		wait:
			for {
				select {
				case n := <-got:
					res.focusName = n
					if n == "Title" {
						break wait
					}
				case <-deadline:
					break wait
				}
			}
			comMethod(auto, 40, uintptr(unsafe.Pointer(handler))) // RemoveFocusChangedEventHandler
		}
		runtime.KeepAlive(handler)
		runtime.KeepAlive(&hvt)
		done <- res
	}()
	select {
	case r := <-done:
		if r.err != "" {
			t.Skip(r.err)
		}
		t.Logf("UIA names: %q", r.names)
		want := map[string]bool{"Back": false, "Title": false, "Go": false}
		for _, n := range r.names {
			if _, ok := want[n]; ok {
				want[n] = true
			}
		}
		for n, ok := range want {
			if !ok {
				t.Errorf("UIA client did not see %q", n)
			}
		}
		t.Logf("ElementFromPoint: %q, focus event: %q", r.pointName, r.focusName)
		if unsafe.Sizeof(uintptr(0)) == 8 && r.pointOurs && !underWine() && r.pointName != "Go" {
			t.Errorf("ElementFromPoint name %q, want link text", r.pointName)
		}
		if r.focusName != "Title" {
			t.Errorf("no focus-changed event for the heading")
			b := win.bridgeUIA()
			t.Logf("no focus-changed event for the heading (got %q; raised %d, flushes %d, deaf %d; foreground %v)",
				r.focusName, b.raised.Load(), b.flushes.Load(), b.deaf.Load(), r.foreground)
		}
		if !hub.Active() {
			t.Error("hub not activated by the UIA root request")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("UIA client timed out")
	}
}

// underWine reports whether the test runs under Wine (whose UIA core is
// partial).
func underWine() bool {
	return syscall.NewLazyDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil
}
