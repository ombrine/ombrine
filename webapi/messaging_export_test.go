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
