package webapi

import "testing"

// An entry into another window's realm that a panic unwinds (one the
// realm's runtime did not contain) must not leave that window marked as
// running script: every later microtask checkpoint of the frame tree
// would wait for it (agent.go busyFor).
func TestInRealmPanicRestoresDepth(t *testing.T) {
	caller, w := &Window{}, &Window{}
	a := &agentState{windows: []*Window{caller, w}}
	caller.agent, w.agent = a, a
	caller.depth = 1 // the calling script is running

	w.inRealm(func() {
		if w.depth != 1 {
			t.Errorf("depth inside %d", w.depth)
		}
	})
	if w.depth != 0 || !w.cpDeferred {
		t.Fatalf("after a normal entry: depth %d, checkpoint deferred %v", w.depth, w.cpDeferred)
	}
	a.deferred, w.cpDeferred = nil, false

	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v, want the original panic", r)
			}
		}()
		w.inRealm(func() { panic("boom") })
	}()
	if w.depth != 0 {
		t.Errorf("depth after a panic %d, want 0", w.depth)
	}
	if a.busyFor(caller) {
		t.Error("the window still counts as running script")
	}
	if !w.cpDeferred {
		t.Error("the skipped checkpoint was not deferred")
	}

	// nested: the outer entry's depth is kept
	w.depth = 2
	func() {
		defer func() { recover() }()
		w.inRealm(func() { panic("boom") })
	}()
	if w.depth != 2 {
		t.Errorf("nested depth %d, want 2", w.depth)
	}
}
