package atspi

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/a11y"
	"browser/internal/geom"
	"browser/platform/internal/dbus"
)

// Calls on a grafted page's root that need its host (GetIndexInParent,
// GetExtents in parent coordinates, hyperlink ranges) used to lock the
// chrome mirror while holding the page's, and then the page's again
// (exposedChildren reads the grafted tree's Doc): with Apply waiting on
// either mirror, that deadlocked the bridge and both appliers. Focus
// events did the same in the other order. Mirrors must only ever be
// locked host first.
func TestCrossTreeCallsNoDeadlock(t *testing.T) {
	b, _, hub, page, _ := startTest(t)
	chrome := hub.Root()
	pageRoot := b.path(obj{tree: page.ID(), node: 1})
	webView := b.path(obj{tree: chrome.ID(), node: 3})
	msgs := []*dbus.Message{
		{Path: pageRoot, Interface: ifAccessible, Member: "GetIndexInParent"},
		{Path: pageRoot, Interface: ifComponent, Member: "GetExtents", Body: []any{uint32(2)}},
		{Path: pageRoot, Interface: ifComponent, Member: "GetPosition", Body: []any{uint32(2)}},
		{Path: pageRoot, Interface: ifAccessible, Member: "GetChildren"},
		{Path: webView, Interface: ifAccessible, Member: "GetChildren"},
		{Path: webView, Interface: ifAccessible, Member: "GetChildAtIndex", Body: []any{int32(0)}},
	}
	// sanity: the page root is child 0 of the web view
	sig, body, err := b.serve(msgs[0])
	if err != nil || sig != "i" || len(body) != 1 || body[0] != int32(0) {
		t.Fatalf("GetIndexInParent = %v %v %v, want i [0]", sig, body, err)
	}
	if _, body, err := b.serve(msgs[1]); err != nil || len(body) != 1 {
		t.Fatalf("GetExtents: %v %v", body, err)
	} else if r, ok := body[0].(dbus.Struct); !ok || len(r) != 4 || r[0] != int32(0) || r[1] != int32(0) {
		t.Errorf("page root extents relative to the web view = %v, want origin 0,0", body[0])
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var served atomic.Int64
	applier := func(m *a11y.Mirror, mk func(i int) *a11y.Update) {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			m.Apply(mk(i))
		}
	}
	wg.Add(2)
	go applier(page, func(i int) *a11y.Update {
		f := a11y.NodeID(30)
		if i%2 == 1 {
			f = 40
		}
		return &a11y.Update{Root: 1, Focus: f, Title: "Test page", URL: "http://t.test/",
			Nodes: []a11y.Node{{ID: 50, Parent: 1, Role: a11y.RoleSlider, Name: "Vol", HasRange: true, ValueMax: 10,
				ValueNow: float64(i % 10), Bounds: geom.RectXYWH(0, 140, 100, 20)}},
			Events: []a11y.Event{{Kind: a11y.EventFocus, Node: f}}}
	})
	go applier(chrome, func(i int) *a11y.Update {
		return &a11y.Update{Root: 1, Focus: 3, Nodes: []a11y.Node{
			{ID: 2, Parent: 1, Role: a11y.RoleButton, Name: "Back", Actions: a11y.ActDefault | a11y.ActFocus,
				States: a11y.StateFocusable, Bounds: geom.RectXYWH(0, 0, float64(30+i%5), 30)}}}
	})
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				b.serve(msgs[i%len(msgs)])
				served.Add(1)
			}
		}(w)
	}
	deadline := time.Now().Add(400 * time.Millisecond)
	last, lastAt := served.Load(), time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		if n := served.Load(); n != last {
			last, lastAt = n, time.Now()
		} else if time.Since(lastAt) > 2*time.Second {
			break
		}
	}
	done := make(chan struct{})
	go func() {
		close(stop)
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("deadlock: bridge calls and Apply stopped after %d calls", served.Load())
	}
	if served.Load() < 10 {
		t.Errorf("only %d calls served", served.Load())
	}
}
