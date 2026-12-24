package webapi

import "browser/js"

// navigator.userActivation (HTML "The UserActivation interface", as
// Chromium): hasBeenActive is the window's sticky activation, isActive
// its transient activation. Window-only, one object per navigator.

// StickyActivationStateHost is an optional Host extension reporting the
// window's own sticky activation (HTML "has been active"), unlike
// StickyActivationHost, which answers for the autoplay policy (ancestors,
// activation carried over a same-origin navigation).
type StickyActivationStateHost interface {
	HasBeenActive() bool
}

type userActivation struct{}

func (w *Window) hasBeenActive() bool {
	if h, ok := w.host.(StickyActivationStateHost); ok {
		return h.HasBeenActive()
	}
	return w.hasTransientActivation()
}

// installUserActivation defines UserActivation and navigator.userActivation.
func (w *Window) installUserActivation(nav *Class) {
	ua := w.DefineClass("UserActivation", "", nil, 0)
	ua.Getter("hasBeenActive", func(c *Call) js.Value {
		HostAs[*userActivation](c)
		return Bool(w.hasBeenActive())
	})
	ua.Getter("isActive", func(c *Call) js.Value {
		HostAs[*userActivation](c)
		return Bool(w.hasTransientActivation())
	})
	var obj *js.Object
	nav.Getter("userActivation", func(c *Call) js.Value {
		if obj == nil {
			obj = w.rt.NewHostObject(ua.JS, &userActivation{})
		}
		return obj.Value()
	})
}
