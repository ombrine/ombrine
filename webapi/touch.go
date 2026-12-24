package webapi

import (
	"browser/dom"
	"browser/js"
	"browser/netload"
)

// Touch Events: Touch, TouchList and TouchEvent (always defined, as in
// Chrome), and on touch-screen windows (TouchHost.MaxTouchPoints > 0)
// the ontouchstart/move/end/cancel handlers and navigator.maxTouchPoints.
// The engine dispatches trusted touch events with EventData.Touch
// (engine/touch.go).

// TouchHost is optionally implemented by the Host of touch-screen
// windows.
type TouchHost interface {
	MaxTouchPoints() int
}

// TouchPoint is the data of one Touch object.
type TouchPoint struct {
	Identifier                       int
	Target                           *dom.Node
	ScreenX, ScreenY                 float64
	ClientX, ClientY, PageX, PageY   float64
	RadiusX, RadiusY, RotationAngle  float64
	Force, AltitudeAngle, AzimuthAng float64
	TouchType                        string // "direct" or "stylus"
}

// TouchData is the touch lists of a trusted TouchEvent.
type TouchData struct {
	Touches, TargetTouches, ChangedTouches []TouchPoint
}

var touchHandlerNames = []string{"touchstart", "touchend", "touchmove", "touchcancel"}

// touchObj is the host of a Touch object.
type touchObj struct {
	p       TouchPoint
	targetV js.Value // target of a script-constructed Touch
}

// maxTouchPoints is navigator.maxTouchPoints: the window's touch screen,
// at least what the UA string's system implies (5 for a mobile identity,
// as a phone reports; netload/uaidentity.go), so that a mobile UA does not
// come with a desktop's 0.
func (w *Window) maxTouchPoints() int {
	n := 0
	if th, ok := w.host.(TouchHost); ok {
		n = min(max(th.MaxTouchPoints(), 0), 32)
	}
	return max(n, netload.UAProfileOf(w.navigatorUA()).TouchPoints)
}

// touchHandlerType reports whether typ is a touch event with an
// event handler attribute in this window (touch-screen windows only).
func (w *Window) touchHandlerType(typ string) bool {
	switch typ {
	case "touchstart", "touchend", "touchmove", "touchcancel":
		return w.wk == nil && w.maxTouchPoints() > 0
	}
	return false
}

func (w *Window) newTouch(p TouchPoint) js.Value {
	return w.rt.NewHostObject(w.classes["Touch"].JS, &touchObj{p: p}).Value()
}

func (w *Window) newTouchList(vals []js.Value) js.Value {
	h := &ListHooks{
		Length: func() int { return len(vals) },
		Item:   func(i int) js.Value { return vals[i] },
	}
	return w.NewList(w.classes["TouchList"], &vals, h).Value()
}

var touchEventMembers = []evMember{{"altKey", 'b', ""}, {"metaKey", 'b', ""}, {"ctrlKey", 'b', ""}, {"shiftKey", 'b', ""}}

func (w *Window) installTouch() {
	if w.wk != nil || w.classes["UIEvent"] == nil {
		return
	}
	// Touch
	num := func(c *Call, dict *js.Object, name string) float64 {
		if v := c.Get(dict, name); !v.IsUndefined() {
			return w.toNum(v)
		}
		return 0
	}
	tc := w.DefineClass("Touch", "", func(c *Call) js.Value {
		c.Need(1)
		dict := c.Arg(0).Object()
		if dict == nil {
			c.TypeError("Failed to construct 'Touch': parameter 1 is not of type 'TouchInit'.")
		}
		idv, tv := c.Get(dict, "identifier"), c.Get(dict, "target")
		if idv.IsUndefined() {
			c.RequiredMember("TouchInit", "identifier")
		}
		if tv.IsUndefined() {
			c.RequiredMember("TouchInit", "target")
		}
		if w.targetOf(tv) == nil {
			c.enterMember("TouchInit", "target")
			c.TypeError("Failed to convert value to 'EventTarget'.")
		}
		t := &touchObj{targetV: tv}
		t.p.Identifier = int(toInt32(w.toNum(idv)))
		t.p.ClientX, t.p.ClientY = num(c, dict, "clientX"), num(c, dict, "clientY")
		t.p.ScreenX, t.p.ScreenY = num(c, dict, "screenX"), num(c, dict, "screenY")
		t.p.PageX, t.p.PageY = num(c, dict, "pageX"), num(c, dict, "pageY")
		t.p.RadiusX, t.p.RadiusY = num(c, dict, "radiusX"), num(c, dict, "radiusY")
		t.p.RotationAngle, t.p.Force = num(c, dict, "rotationAngle"), num(c, dict, "force")
		t.p.AltitudeAngle, t.p.AzimuthAng = num(c, dict, "altitudeAngle"), num(c, dict, "azimuthAngle")
		t.p.TouchType = "direct"
		if v := c.Get(dict, "touchType"); !v.IsUndefined() {
			s := w.toStr(v)
			if s != "direct" && s != "stylus" {
				c.TypeError("Failed to construct 'Touch': The provided value '%s' is not a valid enum value of type TouchType.", s)
			}
			t.p.TouchType = s
		}
		c.This.Object().SetHost(t)
		return js.Undefined
	}, 1)
	th := func(c *Call) *touchObj { return HostAs[*touchObj](c) }
	for _, g := range []struct {
		name string
		get  func(p *TouchPoint) float64
	}{
		{"screenX", func(p *TouchPoint) float64 { return p.ScreenX }},
		{"screenY", func(p *TouchPoint) float64 { return p.ScreenY }},
		{"clientX", func(p *TouchPoint) float64 { return p.ClientX }},
		{"clientY", func(p *TouchPoint) float64 { return p.ClientY }},
		{"pageX", func(p *TouchPoint) float64 { return p.PageX }},
		{"pageY", func(p *TouchPoint) float64 { return p.PageY }},
		{"radiusX", func(p *TouchPoint) float64 { return p.RadiusX }},
		{"radiusY", func(p *TouchPoint) float64 { return p.RadiusY }},
		{"rotationAngle", func(p *TouchPoint) float64 { return p.RotationAngle }},
		{"force", func(p *TouchPoint) float64 { return p.Force }},
		{"altitudeAngle", func(p *TouchPoint) float64 { return p.AltitudeAngle }},
		{"azimuthAngle", func(p *TouchPoint) float64 { return p.AzimuthAng }},
	} {
		get := g.get
		tc.Getter(g.name, func(c *Call) js.Value { return Num(get(&th(c).p)) })
	}
	tc.Getter("identifier", func(c *Call) js.Value { return Int(th(c).p.Identifier) })
	tc.Getter("touchType", func(c *Call) js.Value { return Str(th(c).p.TouchType) })
	tc.Getter("target", func(c *Call) js.Value {
		t := th(c)
		if t.p.Target != nil {
			return w.Wrap(t.p.Target)
		}
		if t.targetV.IsUndefined() {
			return js.Null
		}
		return t.targetV
	})

	// TouchList
	tl := w.DefineClass("TouchList", "", nil, 0)
	tl.Getter("length", func(c *Call) js.Value { return Int(len(*HostAs[*[]js.Value](c))) })
	tl.Method("item", 1, func(c *Call) js.Value {
		l := *HostAs[*[]js.Value](c)
		if i := int(c.ULong(0)); i < len(l) {
			return l[i]
		}
		return js.Null
	})
	w.copyArrayMethods(tl)

	// TouchEvent
	lists := []string{"touches", "targetTouches", "changedTouches"}
	te := w.DefineClass("TouchEvent", "UIEvent", func(c *Call) js.Value {
		c.Need(1)
		e := dom.NewEvent(c.Str(0), false, false)
		e.Interface = "TouchEvent"
		e.TimeStamp = w.nowMS()
		d := &EventData{wrapper: c.This.Object(), wrapperW: w}
		e.Detail = d
		dict := c.Arg(1).Object()
		if !c.Arg(1).IsNullish() && dict == nil {
			c.TypeError("Failed to construct 'TouchEvent': The provided value is not of type 'TouchEventInit'.")
		}
		w.initEventDict(c, e, dict)
		for _, m := range touchEventMembers {
			w.initMember(c, e, d, m, dict)
		}
		if ui := findEvClass("UIEvent"); ui != nil {
			for _, m := range ui.members {
				w.initMember(c, e, d, m, dict)
			}
		}
		for _, name := range lists {
			var vals []js.Value
			if dict != nil {
				if v := c.Get(dict, name); !v.IsUndefined() {
					for _, x := range c.Sequence(v) {
						if _, ok := ArgHostValue[*touchObj](x); !ok {
							c.TypeError("Failed to construct 'TouchEvent': Failed to read the '%s' property from 'TouchEventInit': Failed to convert value to 'Touch'.", name)
						}
						vals = append(vals, x)
					}
				}
			}
			d.setValue(name, w.newTouchList(vals))
		}
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 1)
	evh := func(c *Call) *dom.Event { return HostAs[*dom.Event](c) }
	for _, m := range touchEventMembers {
		m := m
		te.Getter(m.name, func(c *Call) js.Value {
			d := eventData(evh(c))
			if d == nil {
				return Bool(false)
			}
			return w.memberValue(evh(c), d, m)
		})
	}
	for i, name := range lists {
		i, name := i, name
		te.Getter(name, func(c *Call) js.Value {
			e := evh(c)
			d := eventData(e)
			if d == nil {
				return w.newTouchList(nil)
			}
			if v := d.value(name); !v.IsUndefined() {
				if d.wrapperW != nil && d.wrapperW != w {
					v = w.importValue(d.wrapperW, v)
				}
				return v
			}
			var pts []TouchPoint
			if td := d.Touch; td != nil {
				pts = [][]TouchPoint{td.Touches, td.TargetTouches, td.ChangedTouches}[i]
			}
			vals := make([]js.Value, len(pts))
			for j := range pts {
				vals[j] = w.newTouch(pts[j])
			}
			v := w.newTouchList(vals)
			d.setValue(name, v) // the same object on every get
			return v
		})
	}
	te.Method("getModifierState", 1, func(c *Call) js.Value {
		d := eventData(evh(c))
		if d == nil {
			return Bool(false)
		}
		switch c.Str(0) {
		case "Control":
			return Bool(d.CtrlKey)
		case "Shift":
			return Bool(d.ShiftKey)
		case "Alt":
			return Bool(d.AltKey)
		case "Meta":
			return Bool(d.MetaKey)
		}
		return Bool(false)
	})

	// touch-screen windows
	n := w.maxTouchPoints()
	if nav := w.classes["Navigator"]; nav != nil {
		nav.Getter("maxTouchPoints", func(c *Call) js.Value { return Int(n) })
	}
	if n == 0 {
		return
	}
	for _, name := range []string{"Window", "Document", "HTMLElement", "SVGElement", "MathMLElement"} {
		if cl := w.classes[name]; cl != nil {
			cl.Handlers(touchHandlerNames...)
		}
	}
}
