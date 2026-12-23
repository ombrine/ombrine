package engine

import (
	"sync"
	"testing"
	"time"

	"browser/a11y"
)

// a11yWatch collects the events of a hub.
type a11yWatch struct {
	mu  sync.Mutex
	evs []a11y.Event
}

func (w *a11yWatch) add(_ a11y.TreeID, evs []a11y.Event) {
	w.mu.Lock()
	w.evs = append(w.evs, evs...)
	w.mu.Unlock()
}

func (w *a11yWatch) has(f func(e a11y.Event) bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.evs {
		if f(e) {
			return true
		}
	}
	return false
}

// findNode returns the first node (in tree order) matching f.
func findNode(m *a11y.Mirror, f func(n *a11y.Node) bool) (a11y.Node, bool) {
	var out a11y.Node
	found := false
	m.Read(func(v a11y.View) {
		stack := []a11y.NodeID{v.Doc().Root}
		for len(stack) > 0 && !found {
			id := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			n := v.Node(id)
			if n == nil {
				continue
			}
			if f(n) {
				out, found = *n, true
				return
			}
			for i := len(n.Children) - 1; i >= 0; i-- {
				stack = append(stack, n.Children[i])
			}
		}
	})
	return out, found
}

func a11yWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestAccessibilityTree(t *testing.T) {
	tp := loadPage(t, `<h1 id=h>Title</h1><button id=b style="width:80px;height:30px">Press</button>
<label for=i>Name</label><input id=i value="abc"><div id=live aria-live=polite></div>
<script>b.addEventListener("click",function(){log("click")});</script>`)
	hub := a11y.NewHub()
	hub.SetActive(true)
	w := &a11yWatch{}
	hub.Subscribe(w.add)
	m := hub.NewTree()
	tp.SetAccessibility(m)
	defer tp.SetAccessibility(nil)

	a11yWait(t, "tree", func() bool {
		_, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleHeading && n.Name == "Title" })
		return ok
	})
	root, _ := m.Node(m.Doc().Root)
	if root.Role != a11y.RoleRootWebArea {
		t.Fatalf("root role %v", root.Role)
	}
	btn, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleButton })
	if !ok || btn.Name != "Press" || btn.Bounds.W() < 70 {
		t.Fatalf("button %+v", btn)
	}
	in, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleTextField })
	if !ok || in.Name != "Name" || in.Value != "abc" {
		t.Fatalf("text field %+v", in)
	}

	// actions run on the page
	if !m.Do(a11y.Action{Kind: a11y.DoDefault, Node: btn.ID}) {
		t.Fatal("DoDefault refused")
	}
	a11yWait(t, "click", func() bool { return evalJS(tp, "L.join()") == `"click"` })
	m.Do(a11y.Action{Kind: a11y.DoFocus, Node: in.ID})
	a11yWait(t, "focus event", func() bool {
		return w.has(func(e a11y.Event) bool { return e.Kind == a11y.EventFocus && e.Node == in.ID })
	})
	if got := evalJS(tp, "document.activeElement.id"); got != `"i"` {
		t.Errorf("active element %s", got)
	}
	m.Do(a11y.Action{Kind: a11y.DoSetValue, Node: in.ID, Str: "hello"})
	a11yWait(t, "value", func() bool { return evalJS(tp, "i.value") == `"hello"` })
	a11yWait(t, "value in tree", func() bool { n, _ := m.Node(in.ID); return n.Value == "hello" })

	// DOM changes update the tree incrementally, with events
	evalJS(tp, `(h.textContent="Changed", live.textContent="Saved")`)
	a11yWait(t, "name change", func() bool {
		_, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleHeading && n.Name == "Changed" })
		return ok
	})
	a11yWait(t, "live region event", func() bool {
		return w.has(func(e a11y.Event) bool { return e.Kind == a11y.EventLiveRegionChanged && e.Text == "Saved" })
	})

	// text geometry answers synchronously
	leaf, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleStaticText && n.Name == "Changed" })
	if !ok {
		t.Fatal("no heading text")
	}
	q := m.Querier()
	if q == nil {
		t.Fatal("no querier")
	}
	rs := q.CharRects(leaf.ID, 0, 3)
	if len(rs) != 3 || rs[0].W() <= 0 || rs[1].Min.X <= rs[0].Min.X {
		t.Errorf("char rects %v", rs)
	}
	if off := q.OffsetAt(leaf.ID, rs[1].Min.X+1, rs[1].Min.Y+2); off != 1 {
		t.Errorf("offset at %d", off)
	}
	// unknown nodes are refused, nothing panics
	if m.Do(a11y.Action{Kind: a11y.DoDefault, Node: 1 << 40}) {
		t.Error("action on unknown node accepted")
	}
	q.CharRects(1<<40, -5, 1<<30)
}

// TestAccessibilityOffWhenDetached: without a mirror the page builds
// nothing.
func TestAccessibilityOffWhenDetached(t *testing.T) {
	tp := loadPage(t, `<p>x</p>`)
	tp.do(func(d *Doc) {
		if d.A11yTree() != nil {
			t.Error("tree built without a mirror")
		}
	})
}
