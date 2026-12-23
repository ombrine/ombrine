package dom_test

import (
	"fmt"
	"runtime"
	"testing"
	"weak"

	"browser/dom"
)

// collected runs the collector until wp is cleared (a few rounds: one
// cycle may not reach everything).
func collected[T any](wp weak.Pointer[T]) bool {
	for i := 0; i < 10; i++ {
		runtime.GC()
		if wp.Value() == nil {
			return true
		}
	}
	return false
}

type leakCallback struct{ name string }

// TestRemovedListenersCollectable: a listener removed from a long-lived
// target (first, middle, last or only entry) becomes garbage while the
// target lives on. append(s[:i:i], s[i+1:]...) kept the old backing
// array when the last entry went, and with it the removed listener and
// its callback (which, in webapi, closes over a whole JS realm).
func TestRemovedListenersCollectable(t *testing.T) {
	removers := []struct {
		name   string
		remove func(l *dom.ListenerList, li *dom.Listener)
	}{
		{"Remove", func(l *dom.ListenerList, li *dom.Listener) { l.Remove(li.Type, li.Callback, li.Capture) }},
		{"RemoveListener", func(l *dom.ListenerList, li *dom.Listener) { l.RemoveListener(li) }},
		{"Once", func(_ *dom.ListenerList, li *dom.Listener) {}}, // removed by dispatch
	}
	for _, rm := range removers {
		for _, pos := range []string{"only", "first", "middle", "last"} {
			t.Run(fmt.Sprintf("%s/%s", rm.name, pos), func(t *testing.T) {
				d := dom.NewDocument()
				target := d.CreateElement("div")
				ll := target.Listeners()
				var fill []*leakCallback
				addFill := func() {
					cb := &leakCallback{name: "fill"}
					fill = append(fill, cb)
					ll.Add(&dom.Listener{Type: "x", Callback: cb})
				}
				var wl weak.Pointer[dom.Listener]
				var wc weak.Pointer[leakCallback]
				func() {
					cb := &leakCallback{name: "target"}
					li := &dom.Listener{Type: "x", Callback: cb, Once: rm.name == "Once"}
					wl, wc = weak.Make(li), weak.Make(cb)
					switch pos {
					case "first":
						ll.Add(li)
						addFill()
						addFill()
					case "middle":
						addFill()
						ll.Add(li)
						addFill()
					case "last":
						addFill()
						addFill()
						ll.Add(li)
					default:
						ll.Add(li)
					}
					if rm.name == "Once" {
						dom.Dispatch(target, dom.NewEvent("x", false, false), nil)
					} else {
						rm.remove(ll, li)
					}
				}()
				if want := len(fill); ll.Len() != want {
					t.Fatalf("%d listeners left, want %d", ll.Len(), want)
				}
				if !collected(wl) || !collected(wc) {
					t.Error("removed listener still reachable")
				}
				runtime.KeepAlive(fill)
				runtime.KeepAlive(target)
			})
		}
	}
}

// TestCollectionDropsLeftNodes: a live collection that shrinks must not
// keep the nodes that left it (a detached subtree) reachable.
func TestCollectionDropsLeftNodes(t *testing.T) {
	d := dom.NewDocument()
	root := d.CreateElement("div")
	d.AppendChild(root)
	c := root.ChildrenCollection()
	var wk weak.Pointer[dom.Node]
	func() {
		for i := 0; i < 4; i++ {
			root.AppendChild(d.CreateElement("p"))
		}
		last := d.CreateElement("span")
		wk = weak.Make(last)
		root.AppendChild(last)
		if c.Len() != 5 {
			t.Fatalf("len %d, want 5", c.Len())
		}
		last.Remove()
		root.FirstChild.Remove()
	}()
	if c.Len() != 3 {
		t.Fatalf("len %d, want 3", c.Len())
	}
	if !collected(wk) {
		t.Error("node that left the collection still reachable")
	}
	runtime.KeepAlive(c)
}
