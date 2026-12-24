package ui

import (
	"fmt"
	"reflect"
	"runtime"
	"testing"
	"time"
	"weak"

	"browser/engine"
	"browser/internal/retain"
	"browser/platform"
)

// Found by the long-session harness (cmd/soak): after closing every tab
// but one, the heap stayed at its peak. Removing a tab with
// append(tabs[:i], tabs[i+1:]...) left the old last element in the
// slice's spare capacity, so closing tabs from the end kept every closed
// tab, and its whole page (DOM, JS heap, images), reachable until new
// tabs overwrote the slots. Closed windows stayed in app.wins the same
// way, and in the agent control's closing set. Timers on the pages'
// contexts (fetch timeouts) used to keep closed pages for up to a minute
// too (netload newFetchTimer, engine withCSPDoc).

// soakGC collects until the cleanups of freed pages have run.
func soakGC() {
	for i := 0; i < 3; i++ {
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
	}
}

// waitPagesFreed waits until at most want pages are alive and reports
// what keeps the others (retain) on failure.
func waitPagesFreed(t *testing.T, want int64, wps []weak.Pointer[engine.Page]) {
	t.Helper()
	var pages int64
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		soakGC()
		if pages, _ = engine.LiveCounts(); pages <= want {
			return
		}
	}
	var alive []uintptr
	for _, w := range wps {
		if a := retain.Addr(w.Value()); a != 0 {
			alive = append(alive, a)
		}
	}
	why, err := retain.Why(alive...)
	t.Errorf("%d pages alive, want at most %d; %d closed pages still reachable:\n%s%v", pages, want, len(alive), why, err)
}

func TestClosedTabsAreFreed(t *testing.T) {
	for _, fromEnd := range []bool{true, false} {
		t.Run(fmt.Sprint("fromEnd=", fromEnd), func(t *testing.T) {
			srv := tabServer(t)
			h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
			h.waitFor("first tab", func() bool { return len(h.b.tabs) == 1 && !h.b.tabs[0].loading })
			soakGC()
			base, _ := engine.LiveCounts()
			const n = 6
			for i := 1; i <= n; i++ {
				h.on(func() { h.b.newTab(fmt.Sprintf("%s/heavy?%d", srv.URL, i)) })
				h.waitFor("tab load", func() bool { return len(h.b.tabs) == i+1 && !h.b.tabs[i].loading })
			}
			var wps []weak.Pointer[engine.Page]
			h.on(func() {
				for _, t := range h.b.tabs[1:] {
					wps = append(wps, weak.Make(t.page))
				}
			})
			for i := 0; i < n; i++ {
				h.on(func() {
					if fromEnd {
						h.b.closeTabAsk(len(h.b.tabs) - 1)
					} else {
						h.b.closeTabAsk(1)
					}
				})
				h.waitFor("tab closed", func() bool { return len(h.b.tabs) == n-i })
			}
			waitPagesFreed(t, base, wps)
		})
	}
}

func TestClosedWindowIsFreed(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, true)
	h.waitFor("first tab", func() bool { return len(h.b.tabs) == 1 && !h.b.tabs[0].loading })
	soakGC()
	base, _ := engine.LiveCounts()
	h.key("n", "n", accelMod())
	waitUntil(t, "second window", func() bool { return h.b.app.count() == 2 })
	nb := h.b.app.windows()[1]
	tabsOnUI(t, nb, func() { nb.navigateInput(nb.cur(), srv.URL+"/heavy?w") })
	waitUntil(t, "second window loaded", func() bool {
		ok := false
		tabsOnUI(t, nb, func() { ok = len(nb.tabs) == 1 && !nb.tabs[0].loading && nb.tabs[0].url != "" })
		return ok
	})
	var wps []weak.Pointer[engine.Page]
	tabsOnUI(t, nb, func() { wps = append(wps, weak.Make(nb.tabs[0].page)) })
	wb := weak.Make(nb)
	h.mu.Lock()
	w2 := h.wins[0]
	h.mu.Unlock()
	nb = nil
	w2.Inject(platform.CloseEvent{})
	waitUntil(t, "second window closed", func() bool { return h.b.app.count() == 1 })
	waitPagesFreed(t, base, wps)
	deadline := time.Now().Add(5 * time.Second)
	for wb.Value() != nil && time.Now().Before(deadline) {
		soakGC()
	}
	if a := retain.Addr(wb.Value()); a != 0 {
		why, err := retain.Why(a)
		t.Errorf("the closed window is still reachable:\n%s%v", why, err)
	}
}

// TestClosedTabStateForgotten: the window's per-tab state (maps keyed by
// tab, bars pointing at a tab) lets go of a closed tab at once. The maps
// used to prune closed tabs only when they grew past a slack, keeping up
// to 8 closed pages alive (forgetTab).
func TestClosedTabStateForgotten(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.waitFor("first tab", func() bool { return len(h.b.tabs) == 1 && !h.b.tabs[0].loading })
	h.on(func() { h.b.newTab(srv.URL + "/p/1") })
	h.waitFor("second tab", func() bool { return len(h.b.tabs) == 2 && !h.b.tabs[1].loading })
	var ptr uintptr
	h.on(func() {
		x := h.b.tabs[1]
		ptr = reflect.ValueOf(x).Pointer()
		h.b.pwTabState(x)
		h.b.findOf(x)
		addTabKey(&h.b.gpubar.pending, x)
		h.b.gpubar.tab = x
		addTabKey(&h.b.jsbar.hidden, x)
		h.b.jsbar.tab = x
		h.b.xl.tab, h.b.xl.confirm = x, x
		h.b.closeTabAsk(1)
	})
	h.waitFor("tab closed", func() bool { return len(h.b.tabs) == 1 })
	var refs []string
	h.on(func() {
		refsTo(reflect.ValueOf(h.b).Elem(), ptr, "b", 0, map[uintptr]bool{}, &refs)
	})
	for _, r := range refs {
		t.Errorf("the window still references the closed tab: %s", r)
	}
}

// addTabKey adds t to a per-tab map with a zero value.
func addTabKey[M ~map[*tab]V, V any](m *M, t *tab) {
	if *m == nil {
		*m = make(M)
	}
	var zero V
	(*m)[t] = zero
}

// refsTo appends to out the paths in v that hold the pointer ptr. It
// follows struct fields, slices, maps, interfaces and pointers to the ui
// package's own structs, except other tabs and windows (depth-bounded).
func refsTo(v reflect.Value, ptr uintptr, path string, depth int, seen map[uintptr]bool, out *[]string) {
	if depth > 8 || len(*out) > 32 {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		p := v.Pointer()
		if p == ptr {
			*out = append(*out, path)
			return
		}
		et := v.Type().Elem()
		if et.PkgPath() != "browser/ui" || et.Kind() != reflect.Struct || seen[p] {
			return
		}
		switch et {
		case reflect.TypeOf(tab{}), reflect.TypeOf(Browser{}), reflect.TypeOf(app{}):
			return
		}
		seen[p] = true
		refsTo(v.Elem(), ptr, path, depth+1, seen, out)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			refsTo(v.Field(i), ptr, path+"."+v.Type().Field(i).Name, depth+1, seen, out)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < min(v.Len(), 4096); i++ {
			refsTo(v.Index(i), ptr, fmt.Sprintf("%s[%d]", path, i), depth+1, seen, out)
		}
	case reflect.Map:
		it := v.MapRange()
		for n := 0; n < 4096 && it.Next(); n++ {
			refsTo(it.Key(), ptr, path+"{key}", depth+1, seen, out)
			refsTo(it.Value(), ptr, path+"{value}", depth+1, seen, out)
		}
	case reflect.Interface:
		if !v.IsNil() {
			refsTo(v.Elem(), ptr, path, depth+1, seen, out)
		}
	}
}
