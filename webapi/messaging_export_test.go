package webapi

import "browser/js"

// RegisterWindowOnlyCloneableForTest makes `new EventTarget()` objects
// structured-cloneable in w only, so that a worker (which lacks the
// registration) fails to deserialize them and fires messageerror.
func (w *Window) RegisterWindowOnlyCloneableForTest() {
	type token struct{}
	w.RegisterCloneable(func(o *js.Object) (any, bool) {
		if _, ok := o.Host().(*Target); ok {
			return &token{}, true
		}
		return nil, false
	}, func(v any) js.Value {
		if _, ok := v.(*token); ok {
			return w.rt.NewObject().Value()
		}
		return js.Undefined
	})
}

// OwnedPortsForTest returns the number of live message ports w owns.
func (w *Window) OwnedPortsForTest() int {
	msgMu.Lock()
	defer msgMu.Unlock()
	if w.msg == nil {
		return 0
	}
	n := 0
	for wp := range w.msg.ports {
		if wp.Value() != nil {
			n++
		}
	}
	return n
}

// SetCloneNodeLimitForTest lowers the number of values one structured
// serialization may hold; the returned function restores it.
func SetCloneNodeLimitForTest(n int) func() {
	old := maxCloneNodes
	maxCloneNodes = n
	return func() { maxCloneNodes = old }
}
