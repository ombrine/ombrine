//go:build windows

package windows

// UI Automation provider: exposes an a11y.Hub (browser chrome plus tab
// documents) to Narrator, NVDA, JAWS and other UIA clients.
//
// The window answers WM_GETOBJECT(UiaRootObjectId) with a fragment root
// standing for the root tree's root node; every other node gets a
// provider object on demand (uia_com_windows.go). Providers only read the
// hub's Mirrors (thread-safe), so the UIA core may call them on any
// thread; actions are forwarded through Mirror.Do, which posts to the
// tree's source and never blocks. Events from the hub are queued
// (bounded) and raised on the window thread.

import (
	"errors"
	"sync"
	"sync/atomic"
	"unsafe"

	"browser/a11y"
	"browser/internal/brand"
)

type uiaQueued struct {
	tree a11y.TreeID
	ev   a11y.Event
}

// uiaBridge connects one window to a hub.
type uiaBridge struct {
	w         *Window
	hub       *a11y.Hub
	nav       uiaNav
	appName   string
	rootProv  *uiaProv
	closed    atomic.Bool
	activated atomic.Bool
	unsub     func()

	evMu     sync.Mutex
	evQ      []uiaQueued
	evPosted bool
	raised   atomic.Int32 // events raised (tests)
	flushes  atomic.Int32 // event flushes (tests)
	deaf     atomic.Int32 // flushes skipped: no client listening (tests)
}

var uiaBridges = struct {
	sync.Mutex
	m map[*Window]*uiaBridge
}{m: map[*Window]*uiaBridge{}}

func (w *Window) bridgeUIA() *uiaBridge {
	uiaBridges.Lock()
	defer uiaBridges.Unlock()
	return uiaBridges.m[w]
}

// SetAccessibility exposes hub through UI Automation on this window
// (platform.StartAccessibility). The returned function detaches it.
func (w *Window) SetAccessibility(hub *a11y.Hub, appName string) (func(), error) {
	if hub == nil {
		return func() {}, errors.New("windows: nil accessibility hub")
	}
	if !uiaInit() {
		return func() {}, errors.New("windows: UI Automation is not available")
	}
	b := &uiaBridge{w: w, hub: hub, nav: uiaNav{hub}, appName: appName}
	b.rootProv = getProv(b, a11y.NodeRef{}, true)
	if b.rootProv == nil {
		return func() {}, errors.New("windows: cannot allocate the UIA root provider")
	}
	uiaBridges.Lock()
	old := uiaBridges.m[w]
	uiaBridges.m[w] = b
	uiaBridges.Unlock()
	if old != nil {
		old.stop()
	}
	b.unsub = hub.Subscribe(b.onEvents)
	var once sync.Once
	return func() { once.Do(b.stop) }, nil
}

func (b *uiaBridge) stop() {
	if b.closed.Swap(true) {
		return
	}
	if b.unsub != nil {
		b.unsub()
	}
	uiaBridges.Lock()
	if uiaBridges.m[b.w] == b {
		delete(uiaBridges.m, b.w)
	}
	uiaBridges.Unlock()
	root := b.rootProv
	b.w.do(func() {
		if b.w.hwnd != 0 {
			procUiaReturnRawElementProvider.Call(b.w.hwnd, 0, 0, 0)
		}
		procUiaDisconnectProvider.Call(root.iface(ifSimple))
		root.release()
	})
}

// uiaGetObject answers WM_GETOBJECT (window thread).
func (w *Window) uiaGetObject(hwnd, wp, lp uintptr) (uintptr, bool) {
	if int32(lp) != uiaRootObjectID {
		return 0, false
	}
	b := w.bridgeUIA()
	if b == nil || b.closed.Load() {
		return 0, false
	}
	if !b.activated.Swap(true) {
		// the hub's listeners (ui, engine) start building trees; never
		// run them on the window thread
		go b.hub.SetActive(true)
	}
	r, _, _ := procUiaReturnRawElementProvider.Call(hwnd, wp, lp, b.rootProv.iface(ifSimple))
	return r, true
}

// uiaDestroyed tells UIA the window is gone (WM_DESTROY).
func (w *Window) uiaDestroyed(hwnd uintptr) {
	if b := w.bridgeUIA(); b != nil && b.activated.Load() {
		procUiaReturnRawElementProvider.Call(hwnd, 0, 0, 0)
	}
}

// --- provider state ---

// refOf returns the node a provider stands for (the root resolves to the
// root tree's current root node).
func (b *uiaBridge) refOf(p *uiaProv) a11y.NodeRef {
	if p.root {
		return b.nav.root()
	}
	return p.ref
}

func (b *uiaBridge) node(p *uiaProv) (a11y.Node, bool) {
	if b.closed.Load() {
		return a11y.Node{}, false
	}
	r := b.refOf(p)
	if r.Tree == 0 {
		return a11y.Node{}, false
	}
	_, n, ok := b.nav.node(r)
	return n, ok
}

// provFor returns an AddRef'd provider for ref (the root provider for
// the root node), nil for a zero ref.
func (b *uiaBridge) provFor(ref a11y.NodeRef) *uiaProv {
	if ref.Tree == 0 || b.closed.Load() {
		return nil
	}
	if ref == b.nav.root() {
		b.rootProv.addRef()
		return b.rootProv
	}
	return getProv(b, ref, false)
}

// putProv stores an AddRef'd interface pointer (or NULL) at pp.
func putProv(pp uintptr, p *uiaProv, iface int) {
	if p == nil {
		putPtr(pp, 0)
		return
	}
	putPtr(pp, p.iface(iface))
}

// this resolves a callback's this pointer to a live provider.
func provOf(this uintptr) (*uiaProv, a11y.Node, bool) {
	p, _ := lookupThis(this)
	if p == nil {
		return nil, a11y.Node{}, false
	}
	n, ok := p.b.node(p)
	return p, n, ok
}

func (b *uiaBridge) mirror(p *uiaProv) *a11y.Mirror {
	return b.hub.Tree(b.refOf(p).Tree)
}

func (b *uiaBridge) do(p *uiaProv, a a11y.Action) uintptr {
	m := b.mirror(p)
	if m == nil {
		return uiaENotAvailable
	}
	a.Node = b.refOf(p).Node
	if !m.Do(a) {
		return uiaEInvalidOp
	}
	return hrOK
}

// --- IRawElementProviderSimple ---

func uiaProviderOptions(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	putI32(pRet, providerServerSide)
	return hrOK
}

func uiaGetPatternProvider(this, pat, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	i := patternIface(int32(pat))
	if i < 0 || !uiaHasPattern(&n, int32(pat)) {
		return hrOK
	}
	p.addRef()
	putPtr(ppRet, p.iface(i))
	return hrOK
}

func uiaGetPropertyValue(this, prop, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	v := variantAt(pRet)
	v.clear()
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	p.b.property(p, &n, int32(prop), v)
	return hrOK
}

// property fills v with the value of prop (VT_EMPTY: not supported, UIA
// uses its default or the host window's value).
func (b *uiaBridge) property(p *uiaProv, n *a11y.Node, prop int32, v *uiaVariant) {
	ref := b.refOf(p)
	s := n.States
	switch prop {
	case propControlType:
		ct := uiaControlType(n.Role)
		if p.root {
			ct = uiaWindow
		}
		v.setI4(ct)
	case propLocalizedControlType:
		if t := uiaLocalizedType(n); t != "" {
			v.setStr(t)
		}
	case propName:
		name := n.Name
		if p.root && name == "" {
			return // the host window's title
		}
		v.setStr(name)
	case propHelpText:
		if n.Description != "" {
			v.setStr(n.Description)
		} else if n.Placeholder != "" {
			v.setStr(n.Placeholder)
		}
	case propFullDescription:
		if n.Description != "" {
			v.setStr(n.Description)
		}
	case propAcceleratorKey:
		if n.KeyShortcuts != "" {
			v.setStr(n.KeyShortcuts)
		}
	case propAccessKey:
		if n.AccessKey != "" {
			v.setStr(n.AccessKey)
		}
	case propAutomationID:
		if !p.root {
			// stable within the session: tree and node ids
			v.setStr(itoa(int64(ref.Tree)) + "." + itoa(int64(ref.Node)))
		}
	case propClassName:
		if n.Tag != "" {
			v.setStr(n.Tag)
		}
	case propFrameworkID:
		v.setStr(brand.Name)
	case propHasKeyboardFocus:
		v.setBool(b.nav.focus() == ref)
	case propIsKeyboardFocusable:
		v.setBool(s.Has(a11y.StateFocusable))
	case propIsEnabled:
		v.setBool(!s.Has(a11y.StateDisabled))
	case propIsOffscreen:
		v.setBool(s.Has(a11y.StateOffscreen) || s.Has(a11y.StateInvisible))
	case propIsPassword:
		v.setBool(s.Has(a11y.StateProtected))
	case propIsRequiredForForm:
		v.setBool(s.Has(a11y.StateRequired))
	case propIsDataValidForForm:
		v.setBool(!s.Has(a11y.StateInvalid))
	case propIsControlElement:
		v.setBool(uiaIsControl(n))
	case propIsContentElement:
		v.setBool(uiaIsControl(n) && n.Role != a11y.RoleLineBreak)
	case propIsDialog:
		v.setBool(n.Role == a11y.RoleDialog || n.Role == a11y.RoleAlertDialog)
	case propOrientation:
		switch {
		case s.Has(a11y.StateHorizontal):
			v.setI4(orientationHorizontal)
		case s.Has(a11y.StateVertical):
			v.setI4(orientationVertical)
		}
	case propAriaRole:
		if r := uiaAriaRole(n.Role); r != "" {
			v.setStr(r)
		}
	case propAriaProperties:
		if a := uiaAriaProperties(n); a != "" {
			v.setStr(a)
		}
	case propLevel:
		if n.Level > 0 && n.Role != a11y.RoleHeading {
			v.setI4(n.Level)
		}
	case propHeadingLevel:
		v.setI4(uiaHeadingLevel(n))
	case propPositionInSet:
		if n.PosInSet > 0 {
			v.setI4(n.PosInSet)
		}
	case propSizeOfSet:
		if n.SetSize > 0 {
			v.setI4(n.SetSize)
		}
	case propLandmarkType:
		if id, _ := uiaLandmark(n.Role); id != 0 {
			v.setI4(id)
		}
	case propLocalizedLandmarkType:
		if _, l := uiaLandmark(n.Role); l != "" {
			v.setStr(l)
		}
	case propLiveSetting:
		if l := uiaLiveSetting(n); l != liveOff {
			v.setI4(l)
		}
	case propItemStatus:
		if n.Current != "" {
			v.setStr("current " + n.Current)
		}
	case propValueValue:
		if uiaHasValue(n) {
			v.setStr(uiaValue(n))
		}
	case propValueIsReadOnly:
		if uiaHasValue(n) {
			v.setBool(uiaValueReadOnly(n))
		}
	case propRangeValueValue, propRangeValueMinimum, propRangeValueMaximum, propRangeValueIsReadOnly,
		propRangeValueLargeChange, propRangeValueSmallChange:
		if !n.HasRange {
			return
		}
		switch prop {
		case propRangeValueValue:
			v.setR8(n.ValueNow)
		case propRangeValueMinimum:
			v.setR8(n.ValueMin)
		case propRangeValueMaximum:
			v.setR8(n.ValueMax)
		case propRangeValueIsReadOnly:
			v.setBool(uiaValueReadOnly(n))
		case propRangeValueLargeChange:
			v.setR8(rangeStep(n, true))
		case propRangeValueSmallChange:
			v.setR8(rangeStep(n, false))
		}
	case propToggleState:
		if t, ok := uiaToggleState(n); ok {
			v.setI4(t)
		}
	case propExpandCollapseState:
		if e, ok := uiaExpandState(n); ok {
			v.setI4(e)
		}
	case propSelectionItemSelected:
		if uiaSelectable(n) {
			v.setBool(s.Has(a11y.StateSelected) || s.Has(a11y.StateChecked))
		}
	case propLabeledBy:
		if len(n.LabelledBy) > 0 {
			if lp := b.provFor(a11y.NodeRef{Tree: ref.Tree, Node: n.LabelledBy[0]}); lp != nil {
				v.setUnknown(lp.iface(ifSimple)) // the VARIANT owns the reference
			}
		}
	case propControllerFor, propDescribedBy, propFlowsTo:
		ids := n.Controls
		if prop == propDescribedBy {
			ids = n.DescribedBy
		} else if prop == propFlowsTo {
			ids = n.FlowTo
		}
		if len(ids) == 0 {
			return
		}
		var ps []*uiaProv
		for _, id := range ids {
			if len(ps) >= maxRelationTargets {
				break
			}
			if tp := b.provFor(a11y.NodeRef{Tree: ref.Tree, Node: id}); tp != nil {
				ps = append(ps, tp)
			}
		}
		if len(ps) > 0 {
			v.setArray(vtUnknown, safeArrayProviders(ps, ifSimple))
		}
	}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [24]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func uiaHostRawElementProvider(this, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, _ := lookupThis(this)
	if p == nil || p.b.closed.Load() {
		return uiaENotAvailable
	}
	if p.root && p.b.w.hwnd != 0 {
		r, _, _ := procUiaHostProviderFromHwnd.Call(p.b.w.hwnd, ppRet)
		return r
	}
	return hrOK
}

// --- IRawElementProviderFragment ---

func uiaNavigate(this, dir, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, _, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	b := p.b
	ref := b.refOf(p)
	var to a11y.NodeRef
	switch dir {
	case navParent:
		if p.root {
			return hrOK // UIA uses the host window
		}
		to = b.nav.parent(ref)
	case navNextSibling, navPreviousSibling:
		if p.root {
			return hrOK
		}
		d := 1
		if dir == navPreviousSibling {
			d = -1
		}
		to = b.nav.sibling(ref, d)
	case navFirstChild, navLastChild:
		kids := b.nav.children(ref)
		if len(kids) == 0 {
			return hrOK
		}
		to = kids[0]
		if dir == navLastChild {
			to = kids[len(kids)-1]
		}
	default:
		return hrInvalidArg
	}
	putProv(ppRet, b.provFor(to), ifFragment)
	return hrOK
}

func uiaGetRuntimeID(this, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, _, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if p.root {
		return hrOK // the host window supplies it
	}
	putPtr(ppRet, safeArrayI4(uiaRuntimeID(p.ref)))
	return hrOK
}

// clientOrigin returns the window's client-area origin on screen.
func (b *uiaBridge) clientOrigin() (float64, float64) {
	pt := point{}
	if b.w.hwnd != 0 {
		procClientToScreen.Call(b.w.hwnd, uintptr(unsafe.Pointer(&pt)))
	}
	return float64(pt.X), float64(pt.Y)
}

func uiaBoundingRect(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	r := (*[4]float64)(ptrFromUintptr(pRet))
	*r = [4]float64{}
	p, _, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if p.root {
		return hrOK // the host window supplies it
	}
	wr, vis := p.b.nav.windowRect(p.ref)
	if !vis {
		return hrOK
	}
	ox, oy := p.b.clientOrigin()
	*r = [4]float64{wr.Min.X + ox, wr.Min.Y + oy, wr.W(), wr.H()}
	return hrOK
}

func uiaEmbeddedRoots(this, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	return hrOK
}

func uiaSetFocus(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, _, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoFocus})
}

func uiaFragmentRoot(this, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, _ := lookupThis(this)
	if p == nil || p.b.closed.Load() {
		return uiaENotAvailable
	}
	p.b.rootProv.addRef()
	putPtr(ppRet, p.b.rootProv.iface(ifRoot))
	return hrOK
}

// --- IRawElementProviderFragmentRoot ---

func uiaElementFromPoint(this uintptr, x, y float64, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, _ := lookupThis(this)
	if p == nil || p.b.closed.Load() {
		return uiaENotAvailable
	}
	if x != x || y != y || x > 1e9 || x < -1e9 || y > 1e9 || y < -1e9 {
		return hrInvalidArg
	}
	ox, oy := p.b.clientOrigin()
	hit := p.b.nav.hitTest(x-ox, y-oy)
	putProv(ppRet, p.b.provFor(hit), ifFragment)
	return hrOK
}

func uiaGetFocus(this, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, _ := lookupThis(this)
	if p == nil || p.b.closed.Load() {
		return uiaENotAvailable
	}
	f := p.b.nav.focus()
	if f == p.b.nav.root() {
		return hrOK
	}
	putProv(ppRet, p.b.provFor(f), ifFragment)
	return hrOK
}

// --- control patterns ---

func uiaInvoke(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if n.States.Has(a11y.StateDisabled) {
		return uiaENotEnabled
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoDefault})
}

func uiaValueSet(this, str uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if uiaValueReadOnly(&n) {
		return uiaENotEnabled
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoSetValue, Str: readWString(str)})
}

func uiaValueGet(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	putPtr(pRet, 0)
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	putPtr(pRet, sysAllocString(uiaValue(&n)))
	return hrOK
}

func uiaValueIsReadOnlyCB(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	putBool(pRet, uiaValueReadOnly(&n))
	return hrOK
}

func uiaToggle(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if n.States.Has(a11y.StateDisabled) {
		return uiaENotEnabled
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoDefault})
}

func uiaToggleStateGet(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	t, _ := uiaToggleState(&n)
	putI32(pRet, t)
	return hrOK
}

func uiaExpand(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if n.States.Has(a11y.StateDisabled) {
		return uiaENotEnabled
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoExpand})
}

func uiaCollapse(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if n.States.Has(a11y.StateDisabled) {
		return uiaENotEnabled
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoCollapse})
}

func uiaExpandStateGet(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	e, has := uiaExpandState(&n)
	if !has {
		e = expandLeaf
	}
	putI32(pRet, e)
	return hrOK
}

func uiaSelect(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if n.States.Has(a11y.StateDisabled) {
		return uiaENotEnabled
	}
	if n.States.Has(a11y.StateSelected) {
		return hrOK
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoSelect})
}

func uiaAddToSelection(this uintptr) (ret uintptr) { return uiaSelect(this) }

func uiaRemoveFromSelection(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if !n.States.Has(a11y.StateSelected) {
		return hrOK
	}
	// only multi-selection containers can deselect (toggle) an item
	par := p.b.nav.parent(p.b.refOf(p))
	if _, pn, ok := p.b.nav.node(par); !ok || !pn.States.Has(a11y.StateMultiselectable) {
		return uiaEInvalidOp
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoDefault})
}

func uiaIsSelected(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	putBool(pRet, n.States.Has(a11y.StateSelected) || n.States.Has(a11y.StateChecked) && n.Role == a11y.RoleRadio)
	return hrOK
}

func uiaSelectionContainerCB(this, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, _, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	r := p.b.nav.parent(p.b.refOf(p))
	for i := 0; i < maxNavDepth && r.Tree != 0; i++ {
		if _, n, ok := p.b.nav.node(r); ok && uiaSelectionContainer(n.Role) {
			putProv(ppRet, p.b.provFor(r), ifSimple)
			return hrOK
		}
		r = p.b.nav.parent(r)
	}
	return hrOK
}

func uiaRangeSetValue(this uintptr, val float64) (ret uintptr) {
	defer recoverHR(&ret)
	p, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	if uiaValueReadOnly(&n) {
		return uiaENotEnabled
	}
	if val != val || val < n.ValueMin || val > n.ValueMax {
		return hrInvalidArg
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoSetValue, Number: val})
}

func rangeGetter(this, pRet uintptr, f func(n *a11y.Node) float64) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	putF64(pRet, 0)
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	putF64(pRet, f(&n))
	return hrOK
}

func uiaRangeValue(this, pRet uintptr) uintptr {
	return rangeGetter(this, pRet, func(n *a11y.Node) float64 { return n.ValueNow })
}
func uiaRangeMax(this, pRet uintptr) uintptr {
	return rangeGetter(this, pRet, func(n *a11y.Node) float64 { return n.ValueMax })
}
func uiaRangeMin(this, pRet uintptr) uintptr {
	return rangeGetter(this, pRet, func(n *a11y.Node) float64 { return n.ValueMin })
}
func uiaRangeLarge(this, pRet uintptr) uintptr {
	return rangeGetter(this, pRet, func(n *a11y.Node) float64 { return rangeStep(n, true) })
}
func uiaRangeSmall(this, pRet uintptr) uintptr {
	return rangeGetter(this, pRet, func(n *a11y.Node) float64 { return rangeStep(n, false) })
}

func uiaRangeReadOnly(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	putBool(pRet, uiaValueReadOnly(&n))
	return hrOK
}

func uiaGetSelection(this, ppRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppRet == 0 {
		return hrPointer
	}
	putPtr(ppRet, 0)
	p, _, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	b := p.b
	var sel []*uiaProv
	// selected descendants, not below another selection container
	visits := 0
	var walk func(r a11y.NodeRef, depth int)
	walk = func(r a11y.NodeRef, depth int) {
		for _, k := range b.nav.children(r) {
			visits++
			if visits > maxHitTestVisits || depth > 64 || len(sel) >= maxRelationTargets*16 {
				return
			}
			_, n, ok := b.nav.node(k)
			if !ok {
				continue
			}
			if uiaSelectable(&n) && (n.States.Has(a11y.StateSelected) || n.Role == a11y.RoleRadio && n.States.Has(a11y.StateChecked)) {
				if kp := b.provFor(k); kp != nil {
					sel = append(sel, kp)
				}
			}
			if !uiaSelectionContainer(n.Role) {
				walk(k, depth+1)
			}
		}
	}
	walk(b.refOf(p), 0)
	putPtr(ppRet, safeArrayProviders(sel, ifSimple))
	return hrOK
}

func uiaCanSelectMultiple(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	putBool(pRet, n.States.Has(a11y.StateMultiselectable))
	return hrOK
}

func uiaSelectionRequired(this, pRet uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if pRet == 0 {
		return hrPointer
	}
	_, n, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	putBool(pRet, n.Role == a11y.RoleTabList || n.Role == a11y.RoleRadioGroup && n.States.Has(a11y.StateRequired))
	return hrOK
}

func uiaScrollIntoView(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, _, ok := provOf(this)
	if !ok {
		return uiaENotAvailable
	}
	return p.b.do(p, a11y.Action{Kind: a11y.DoScrollIntoView})
}

// --- events ---

// onEvents queues hub events (on the source's goroutine; never blocks)
// and schedules their delivery on the window thread.
func (b *uiaBridge) onEvents(t a11y.TreeID, evs []a11y.Event) {
	if b.closed.Load() || !b.activated.Load() {
		return
	}
	b.evMu.Lock()
	for _, e := range evs {
		if len(b.evQ) >= maxQueuedUIAEvents {
			break
		}
		e.Text = "" // not needed here; do not keep page text queued
		b.evQ = append(b.evQ, uiaQueued{t, e})
	}
	post := !b.evPosted && len(b.evQ) > 0
	if post {
		b.evPosted = true
	}
	b.evMu.Unlock()
	if post && !b.w.do(b.flushEvents) {
		b.evMu.Lock()
		b.evQ, b.evPosted = nil, false
		b.evMu.Unlock()
	}
}

func (b *uiaBridge) flushEvents() {
	b.evMu.Lock()
	q := b.evQ
	b.evQ, b.evPosted = nil, false
	b.evMu.Unlock()
	if b.closed.Load() || len(q) == 0 {
		return
	}
	b.flushes.Add(1)
	if r, _, _ := procUiaClientsAreListening.Call(); r == 0 {
		b.deaf.Add(1)
		return
	}
	structure := map[a11y.NodeRef]bool{}
	for _, e := range q {
		ref := a11y.NodeRef{Tree: e.tree, Node: e.ev.Node}
		switch e.ev.Kind {
		case a11y.EventChildrenChanged:
			structure[ref] = true
		case a11y.EventDocumentChanged, a11y.EventLoadComplete:
			if h := b.hub.Host(e.tree); h.Tree != 0 {
				structure[h] = true
			}
		default:
			b.raise(ref, e.ev)
		}
	}
	for ref := range structure {
		p := b.provFor(ref)
		if p == nil {
			continue
		}
		var rid []int32
		if !p.root {
			rid = uiaRuntimeID(ref)
		}
		// The address is converted in the call expression, so that
		// LazyProc.Call's uintptrescapes keeps rid on the heap and alive
		// (nil for the root's empty runtime ID).
		procUiaRaiseStructureChangedEvent.Call(p.iface(ifSimple), structureChildrenInvalid,
			uintptr(unsafe.Pointer(unsafe.SliceData(rid))), uintptr(len(rid)))
		p.release()
	}
}

func (b *uiaBridge) raise(ref a11y.NodeRef, e a11y.Event) {
	if ref.Node == 0 {
		return
	}
	_, n, ok := b.nav.node(ref)
	if !ok {
		return
	}
	p := b.provFor(ref)
	if p == nil {
		return
	}
	defer p.release()
	simple := p.iface(ifSimple)
	event := func(id int32) {
		b.raised.Add(1)
		procUiaRaiseAutomationEvent.Call(simple, uintptr(id))
	}
	prop := func(id int32) {
		var old, nw uiaVariant
		b.property(p, &n, id, &nw)
		if nw.vt == vtEmpty {
			return
		}
		uiaRaisePropChanged(simple, id, &old, &nw)
		procVariantClear.Call(uintptr(unsafe.Pointer(&nw)))
	}
	switch e.Kind {
	case a11y.EventFocus:
		if b.nav.focus() == ref {
			event(evFocusChanged)
		}
	case a11y.EventNameChanged:
		prop(propName)
	case a11y.EventDescriptionChanged:
		prop(propHelpText)
	case a11y.EventValueChanged, a11y.EventTextInserted, a11y.EventTextRemoved:
		if n.HasRange {
			prop(propRangeValueValue)
		} else if uiaHasValue(&n) {
			prop(propValueValue)
		}
	case a11y.EventStateChanged:
		switch {
		case e.State&(a11y.StateChecked|a11y.StateMixed|a11y.StatePressed) != 0:
			if _, ok := uiaToggleState(&n); ok {
				prop(propToggleState)
			} else if uiaSelectable(&n) {
				prop(propSelectionItemSelected)
			}
		case e.State&(a11y.StateExpanded|a11y.StateCollapsed) != 0:
			prop(propExpandCollapseState)
		case e.State&a11y.StateSelected != 0:
			prop(propSelectionItemSelected)
			if e.On {
				event(evSelectionItemSelected)
			}
		case e.State&a11y.StateDisabled != 0:
			prop(propIsEnabled)
		case e.State&a11y.StateInvalid != 0:
			prop(propIsDataValidForForm)
		case e.State&(a11y.StateOffscreen|a11y.StateInvisible) != 0:
			prop(propIsOffscreen)
		}
	case a11y.EventSelectedChildrenChanged:
		event(evSelectionInvalidated)
	case a11y.EventLiveRegionChanged:
		event(evLiveRegionChanged)
	case a11y.EventAlert:
		event(evSystemAlert)
	case a11y.EventMenuPopupStart:
		event(evMenuOpened)
	case a11y.EventMenuPopupEnd:
		event(evMenuClosed)
	}
}
