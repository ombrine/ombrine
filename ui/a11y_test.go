package ui

import (
	"strings"
	"sync"
	"testing"
	"time"

	"browser/a11y"
	"browser/platform"
)

// waitTree waits until cond holds on the chrome tree.
func waitTree(t *testing.T, m *a11y.Mirror, what string, cond func(v a11y.View) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ok := false
		m.Read(func(v a11y.View) { ok = cond(v) })
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("chrome tree: timed out waiting for %s", what)
}

type evLog struct {
	mu  sync.Mutex
	evs []a11y.Event
}

func (l *evLog) has(k a11y.EventKind, node a11y.NodeID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.evs {
		if e.Kind == k && (node == 0 || e.Node == node) {
			return true
		}
	}
	return false
}

func TestChromeAccessibilityTree(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })
	hub := h.b.Hub()
	root := hub.Root()
	if root == nil {
		t.Fatal("no root tree")
	}
	if root.Len() != 0 {
		t.Fatal("chrome tree built while no assistive technology listens")
	}
	log := &evLog{}
	unsub := hub.Subscribe(func(tr a11y.TreeID, evs []a11y.Event) {
		if tr != root.ID() {
			return
		}
		log.mu.Lock()
		log.evs = append(log.evs, evs...)
		log.mu.Unlock()
	})
	defer unsub()
	hub.SetActive(true)
	waitTree(t, root, "window with tab list and toolbar", func(v a11y.View) bool {
		w := v.Node(axWindow)
		return w != nil && w.Role == a11y.RoleWindow && strings.HasPrefix(w.Name, "Page one") && v.Node(axToolbar) != nil
	})
	root.Read(func(v a11y.View) {
		tl := v.Node(axTabList)
		if tl == nil || len(tl.Children) != 3 { // one tab, new tab and tab search buttons
			t.Fatalf("tab list %+v", tl)
		}
		tab := v.Node(tl.Children[0])
		if tab.Role != a11y.RoleTab || tab.Name != "Page one" || !tab.States.Has(a11y.StateSelected) {
			t.Errorf("tab node %+v", tab)
		}
		if back := v.Node(axBack); back == nil || !back.States.Has(a11y.StateDisabled) || back.Name != "Back" {
			t.Errorf("back button %+v", back)
		}
		if rl := v.Node(axReload); rl == nil || rl.Name != "Reload" || rl.Actions&a11y.ActDefault == 0 {
			t.Errorf("reload button %+v", rl)
		}
		addr := v.Node(axAddr)
		if addr == nil || addr.Role != a11y.RoleTextField || addr.Name != "Address and search bar" || !strings.Contains(addr.Value, "/one") {
			t.Errorf("address bar %+v", addr)
		}
		wv := v.Node(axWebView)
		if wv == nil || wv.ChildTree == 0 {
			t.Fatalf("web view %+v", wv)
		}
		if host := hub.Host(wv.ChildTree); host.Tree != root.ID() || host.Node != axWebView {
			t.Errorf("page tree grafted at %+v", host)
		}
		if hub.Tree(wv.ChildTree) == nil {
			t.Error("page tree not registered")
		}
		if v.Doc().Focus != axWebView {
			t.Errorf("focus %d, want the web view", v.Doc().Focus)
		}
	})

	// keyboard focus moves are published with focus events
	h.key("T", platform.ModAlt|platform.ModShift)
	waitTree(t, root, "reload focused", func(v a11y.View) bool {
		n := v.Node(axReload)
		return v.Doc().Focus == axReload && n != nil && n.States.Has(a11y.StateFocused)
	})
	if !log.has(a11y.EventFocus, axReload) {
		t.Error("no focus event for the reload button")
	}

	// actions from an assistive technology
	if !root.Do(a11y.Action{Kind: a11y.DoSetValue, Node: axAddr, Str: "hello\nworld"}) {
		t.Fatal("SetValue refused")
	}
	waitTree(t, root, "address bar value", func(v a11y.View) bool {
		n := v.Node(axAddr)
		return n != nil && n.Value == "hello world" && v.Doc().Focus == axAddr
	})
	if !log.has(a11y.EventTextInserted, axAddr) {
		t.Error("no text-inserted event for the address bar")
	}
	root.Do(a11y.Action{Kind: a11y.DoReplaceText, Node: axAddr, Start: 0, End: 5, Str: "bye"})
	waitTree(t, root, "replaced text", func(v a11y.View) bool { return v.Node(axAddr).Value == "bye world" })
	if !log.has(a11y.EventTextRemoved, axAddr) {
		t.Error("no text-removed event")
	}
	root.Do(a11y.Action{Kind: a11y.DoSetSelection, Node: axAddr, Start: 4, End: 9})
	waitTree(t, root, "selection", func(v a11y.View) bool {
		n := v.Node(axAddr)
		return n.SelStart == 4 && n.SelEnd == 9
	})
	root.Do(a11y.Action{Kind: a11y.DoSetCaret, Node: axAddr, Start: 2})
	waitTree(t, root, "caret", func(v a11y.View) bool { return v.Doc().Caret == a11y.Position{Node: axAddr, Offset: 2} })
	if !log.has(a11y.EventCaretMoved, axAddr) {
		t.Error("no caret-moved event")
	}
	if root.Do(a11y.Action{Kind: a11y.DoDefault, Node: 987654}) {
		t.Error("action on an unknown node accepted")
	}
	// the new-tab button opens a tab: the tab list grows
	root.Do(a11y.Action{Kind: a11y.DoDefault, Node: axNewTab})
	waitTree(t, root, "second tab", func(v a11y.View) bool {
		tl := v.Node(axTabList)
		return tl != nil && len(tl.Children) == 4
	})
	if !log.has(a11y.EventChildrenChanged, axTabList) {
		t.Error("no children-changed event for the tab list")
	}
	var second, first a11y.NodeID
	root.Read(func(v a11y.View) {
		tl := v.Node(axTabList)
		first, second = tl.Children[0], tl.Children[1]
		if !v.Node(second).States.Has(a11y.StateSelected) || v.Node(first).States.Has(a11y.StateSelected) {
			t.Error("new tab not selected")
		}
	})
	// selecting a tab through its node
	root.Do(a11y.Action{Kind: a11y.DoDefault, Node: first})
	waitTree(t, root, "first tab selected", func(v a11y.View) bool {
		return v.Node(first).States.Has(a11y.StateSelected) && strings.HasPrefix(v.Node(axWindow).Name, "Page one")
	})
	// closing the second tab through its close button
	root.Do(a11y.Action{Kind: a11y.DoDefault, Node: second + 1})
	waitTree(t, root, "tab closed", func(v a11y.View) bool {
		return len(v.Node(axTabList).Children) == 3 && v.Node(second) == nil
	})
	// the menu button opens the menu popup, exposed as a menu
	root.Do(a11y.Action{Kind: a11y.DoDefault, Node: axMenuBtn})
	waitTree(t, root, "menu open", func(v a11y.View) bool {
		m := v.Node(axMenu)
		return m != nil && m.Role == a11y.RoleMenu && len(m.Children) > 3 && v.Node(axMenuBtn).States.Has(a11y.StateExpanded)
	})
	if !log.has(a11y.EventMenuPopupStart, axMenu) {
		t.Error("no menu-popup-start event")
	}
	h.key("Escape", 0)
	waitTree(t, root, "menu closed", func(v a11y.View) bool { return v.Node(axMenu) == nil })

	// deactivating stops the trees; reactivating rebuilds them
	hub.SetActive(false)
	h.onUI(func(b *Browser) { b.dirtyCh = true; b.render() })
	hub.SetActive(true)
	waitTree(t, root, "rebuilt", func(v a11y.View) bool { return v.Node(axWindow) != nil && v.Node(axWebView).ChildTree != 0 })
}

func TestChromeTextEvents(t *testing.T) {
	evs := textEvents(1, "abcdef", "abXYef")
	if len(evs) != 2 || evs[0].Kind != a11y.EventTextRemoved || evs[0].Text != "cd" || evs[0].Offset != 2 ||
		evs[1].Kind != a11y.EventTextInserted || evs[1].Text != "XY" {
		t.Fatalf("%+v", evs)
	}
	if evs := textEvents(1, "aaa", "aaaa"); len(evs) != 1 || evs[0].Text != "a" || evs[0].Offset != 3 {
		t.Fatalf("%+v", evs)
	}
	ce := childEvents(1, []a11y.NodeID{1, 2, 3}, []a11y.NodeID{1, 3, 4})
	if len(ce) != 2 || ce[0].Child != 2 || ce[0].On || ce[1].Child != 4 || !ce[1].On {
		t.Fatalf("%+v", ce)
	}
}
