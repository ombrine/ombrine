package webapi

import "browser/js"

// screen.orientation (Screen Orientation API): a ScreenOrientation
// EventTarget with type, angle, onchange, lock() and unlock(), as in
// Chromium. type follows the screen's shape (the host's ScreenInfo); the
// angle is 0: the engine is not told about a rotated panel, so the
// screen's current shape is taken as its natural orientation. A window
// on a desktop screen cannot be locked: lock() rejects with Chromium's
// NotSupportedError there, unlock() does nothing.

var orientationLockTypes = map[string]bool{
	"any": true, "natural": true, "landscape": true, "portrait": true,
	"portrait-primary": true, "portrait-secondary": true, "landscape-primary": true, "landscape-secondary": true,
}

func orientationType(si ScreenInfo) string {
	if si.Height > si.Width {
		return "portrait-primary"
	}
	return "landscape-primary"
}

func (w *Window) installScreenOrientation(screen *Class) {
	so := w.DefineClass("ScreenOrientation", "EventTarget", nil, 0)
	t := &Target{}
	self := func(c *Call) { HostAs[*Target](c) }
	// Stub: angle is always 0 and lock() always rejects (desktop screen);
	// a real implementation needs the platform's display rotation and an
	// orientation lock on platforms that have one (Android).
	so.Getter("angle", func(c *Call) js.Value { self(c); return Int(0) })
	so.Getter("type", func(c *Call) js.Value { self(c); return Str(orientationType(w.screenInfo())) })
	so.Handlers("change")
	so.PromiseMethod("lock", 1, func(c *Call) js.Value {
		self(c)
		c.Need(1)
		if s := c.Str(0); !orientationLockTypes[s] {
			c.TypeError("Failed to execute 'lock' on 'ScreenOrientation': The provided value '%s' is not a valid enum value of type OrientationLockType.", s)
		}
		return w.RejectedPromise(DOMErr("NotSupportedError", "screen.orientation.lock() is not available on this device."))
	})
	so.Method("unlock", 0, func(c *Call) js.Value { self(c); return js.Undefined })
	w.setToStringTag(so.Proto(), "ScreenOrientation")
	obj := w.rt.NewHostObject(so.JS, t)
	t.obj = obj
	w.navx.orientation = t
	screen.Getter("orientation", func(c *Call) js.Value { return obj.Value() })
}

// orientationChanged fires change at screen.orientation when the
// screen's orientation type differs between old and si.
func (w *Window) orientationChanged(old, si ScreenInfo) {
	if w.navx.orientation != nil && orientationType(old) != orientationType(si) {
		w.FireEvent(w.navx.orientation, "change", false, false)
	}
}
