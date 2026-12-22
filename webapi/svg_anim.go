package webapi

import (
	"math"
	"net/url"
	"strconv"
	"strings"

	"browser/dom"
	"browser/js"
	"browser/svg"
)

// SVG SMIL animation DOM: SVGAnimationElement and subclasses,
// SVGMPathElement, the SVGSVGElement time container methods, TimeEvent
// and SVGAnimatedXxx.animVal. The timing model lives in svg.Timeline; the
// engine exposes the document's timeline through the optional host
// extension SVGTimelineHost (host.go). Without it, a small per-document
// fallback keeps the time container methods consistent (pause flag and
// document time) and the animation element methods behave as for an
// element without a current interval.

// smilFallbackKey is the dom.Node user data key of *smilFallback on the
// document node.
const smilFallbackKey = "webapi.smilFallback"

// smilFallback is the time container state used without a host timeline.
// Clock: seconds since the window's time origin (performance.now()/1000).
type smilFallback struct {
	paused   bool
	pausedAt float64 // document time while paused
	origin   float64 // clock time of document time 0
}

func (s *smilFallback) current(now float64) float64 {
	if s.paused {
		return s.pausedAt
	}
	t := now - s.origin
	if t < 0 || math.IsNaN(t) {
		return 0
	}
	return t
}

// smilTimeline returns the host timeline for node n (nil when the host
// has none or n does not belong to the window's document) and the clock
// value to pass to its methods.
func (w *Window) smilTimeline(n *dom.Node) (*svg.Timeline, float64) {
	h, ok := w.host.(SVGTimelineHost)
	if !ok {
		return nil, 0
	}
	if n != nil && w.doc != nil && n.OwnerDocument != w.doc {
		return nil, 0
	}
	tl, now := h.SVGTimeline()
	if tl == nil || math.IsNaN(now) || math.IsInf(now, 0) {
		return nil, 0
	}
	return tl, now
}

// smilFallbackState returns the fallback time container state of n's
// document and the fallback clock value.
func (w *Window) smilFallbackState(n *dom.Node) (*smilFallback, float64) {
	now := w.nowMS() / 1000
	doc := w.doc
	if n != nil && n.OwnerDocument != nil {
		doc = n.OwnerDocument
	}
	if doc == nil {
		return &smilFallback{}, now
	}
	if s, ok := doc.Node.UserData(smilFallbackKey).(*smilFallback); ok {
		return s, now
	}
	s := &smilFallback{}
	doc.Node.SetUserData(smilFallbackKey, s)
	return s, now
}

// smilDocTime is the document time (getCurrentTime()) for n's document.
func (w *Window) smilDocTime(n *dom.Node) float64 {
	if tl, now := w.smilTimeline(n); tl != nil {
		return tl.CurrentTime(now)
	}
	s, now := w.smilFallbackState(n)
	return s.current(now)
}

// smilAnimVal returns the animated value of attribute attr of n given its
// base value (SVGAnimatedXxx.animVal); base when not animated.
func (w *Window) smilAnimVal(n *dom.Node, attr, base string) string {
	if tl, _ := w.smilTimeline(n); tl != nil {
		if v, ok := tl.AnimatedValue(n, attr, base); ok {
			return v
		}
	}
	return base
}

// webidlFloat converts argument i to a restricted IDL float (TypeError
// when non-finite, rounded to single precision).
func webidlFloat(c *Call, i int) float64 {
	f := c.Num(i)
	f32 := float32(f)
	if math.IsNaN(f) || math.IsInf(f, 0) || math.IsInf(float64(f32), 0) {
		c.TypeError("The provided float value is non-finite.")
	}
	return float64(f32)
}

// idlFloat rounds a result to single precision (IDL float return type).
func idlFloat(f float64) js.Value {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return Num(0)
	}
	return Num(float64(float32(f)))
}

// smilHandlerEvent maps the onbegin/onend/onrepeat content attributes of
// SVG animation elements to their event types ("" otherwise).
func smilHandlerEvent(el *dom.Node, attr string) string {
	if !isSMILAnimationElement(el) {
		return ""
	}
	switch attr {
	case "onbegin":
		return "beginEvent"
	case "onend":
		return "endEvent"
	case "onrepeat":
		return "repeatEvent"
	}
	return ""
}

func isSMILAnimationElement(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode || !n.IsSVG() {
		return false
	}
	switch n.LocalName {
	case "animate", "set", "animateTransform", "animateMotion":
		return true
	}
	return false
}

// smilHref returns the href (or xlink:href) attribute of n.
func smilHref(n *dom.Node) (string, bool) {
	if v, ok := n.GetAttributeNS("", "href"); ok {
		return v, true
	}
	return n.GetAttributeNS(dom.NamespaceXLink, "href")
}

// smilTargetElement is SVGAnimationElement.targetElement: the element
// referenced by href ("#id", in the element's tree scope), else the
// parent element; only SVG elements qualify.
func smilTargetElement(n *dom.Node) *dom.Node {
	var t *dom.Node
	if h, ok := smilHref(n); ok {
		h = strings.TrimSpace(h)
		if !strings.HasPrefix(h, "#") || len(h) < 2 {
			return nil
		}
		id := h[1:]
		if u, err := url.PathUnescape(id); err == nil {
			id = u
		}
		root := n.Root()
		switch {
		case root != nil && (root.Type == dom.DocumentNode || root.IsShadowRoot()):
			t = root.GetElementByID(id)
		case n.OwnerDocument != nil:
			t = n.OwnerDocument.GetElementByID(id)
		}
	} else {
		t = n.ParentElement()
	}
	if t == nil || !t.IsSVG() {
		return nil
	}
	return t
}

// smilParseDur parses a simple duration Clock-value ("2s", "250ms",
// "1.5min", "1h", "3", "01:02.5", "1:00:00") for the fallback
// getSimpleDuration(); ok is false for indefinite, media or invalid
// values.
func smilParseDur(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return 0, false
	}
	if strings.Contains(s, ":") {
		parts := strings.Split(s, ":")
		if len(parts) > 3 {
			return 0, false
		}
		v := 0.0
		for i, p := range parts {
			if p == "" || strings.ContainsAny(p, "+-eE") {
				return 0, false
			}
			f, err := strconv.ParseFloat(p, 64)
			if err != nil || f < 0 || (i > 0 && f >= 60) || (i < len(parts)-1 && strings.Contains(p, ".")) {
				return 0, false
			}
			v = v*60 + f
		}
		return v, v > 0 && !math.IsInf(v, 0)
	}
	mul := 1.0
	switch {
	case strings.HasSuffix(s, "ms"):
		s, mul = s[:len(s)-2], 0.001
	case strings.HasSuffix(s, "min"):
		s, mul = s[:len(s)-3], 60
	case strings.HasSuffix(s, "h"):
		s, mul = s[:len(s)-1], 3600
	case strings.HasSuffix(s, "s"):
		s = s[:len(s)-1]
	}
	if s == "" || strings.ContainsAny(s, "+-eExXpP_") || s[0] == '.' || s[len(s)-1] == '.' {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	v := f * mul
	return v, v > 0 && !math.IsInf(v, 0)
}

// installSVGAnimation defines the SMIL interfaces. It runs after
// installSVGElement (svgClasses defines the classes themselves).
func (w *Window) installSVGAnimation() {
	an := w.classes["SVGAnimationElement"]
	an.Getter("targetElement", func(c *Call) js.Value {
		if t := smilTargetElement(c.Node()); t != nil {
			return w.Wrap(t)
		}
		return js.Null
	})
	beginEnd := func(c *Call, offset float64, end bool) js.Value {
		n := c.Node()
		tl, now := w.smilTimeline(n)
		if tl == nil {
			return js.Undefined
		}
		if end {
			_ = tl.EndElementAt(n, offset, now)
		} else {
			_ = tl.BeginElementAt(n, offset, now)
		}
		w.host.RequestRender()
		return js.Undefined
	}
	an.Method("beginElement", 0, func(c *Call) js.Value { return beginEnd(c, 0, false) })
	an.Method("beginElementAt", 1, func(c *Call) js.Value {
		c.Need(1)
		return beginEnd(c, webidlFloat(c, 0), false)
	})
	an.Method("endElement", 0, func(c *Call) js.Value { return beginEnd(c, 0, true) })
	an.Method("endElementAt", 1, func(c *Call) js.Value {
		c.Need(1)
		return beginEnd(c, webidlFloat(c, 0), true)
	})
	an.Method("getStartTime", 0, func(c *Call) js.Value {
		n := c.Node()
		if tl, _ := w.smilTimeline(n); tl != nil {
			if t, ok := tl.StartTime(n); ok {
				return idlFloat(t)
			}
		}
		c.DOMError("InvalidStateError", "No current interval.")
		return js.Undefined
	})
	an.Method("getCurrentTime", 0, func(c *Call) js.Value { return idlFloat(w.smilDocTime(c.Node())) })
	an.Method("getSimpleDuration", 0, func(c *Call) js.Value {
		n := c.Node()
		if tl, _ := w.smilTimeline(n); tl != nil {
			if d, ok := tl.SimpleDuration(n); ok {
				return idlFloat(d)
			}
		} else if d, ok := smilParseDur(n.GetAttr("dur")); ok {
			return idlFloat(d)
		}
		c.DOMError("NotSupportedError", "The simple duration is not determined on the given element.")
		return js.Undefined
	})
	for _, h := range [][2]string{{"onbegin", "beginEvent"}, {"onend", "endEvent"}, {"onrepeat", "repeatEvent"}} {
		typ := h[1]
		an.Prop(h[0], func(c *Call) js.Value {
			return w.EventHandler(w.handlerTarget(c, typ), typ)
		}, func(c *Call, v js.Value) {
			w.SetEventHandler(w.handlerTarget(c, typ), typ, v)
		})
	}

	// SVGAnimateTransformElement / SVGAnimateMotionElement / SVGSetElement
	// / SVGAnimateElement / SVGMPathElement add no members beyond
	// SVGAnimationElement (SVGMPathElement.href is SVGURIReference).
	w.classes["SVGMPathElement"].Getter("href", func(c *Call) js.Value {
		n := c.Node()
		if !n.HasAttribute("href") && n.HasAttributeNS(dom.NamespaceXLink, "href") {
			v, _ := n.GetAttributeNS(dom.NamespaceXLink, "href")
			return w.animatedValue(Str(v))
		}
		return w.animatedString(n, "href")
	})

	// TimeEvent (SVG 1.1 / SMIL) has no constructor. Chromium does not
	// expose the interface at all (typeof TimeEvent == "undefined"; its
	// SMIL events are plain Events), so the class is hidden: trusted
	// events with Interface "TimeEvent" still get view/detail/
	// initTimeEvent, as in Firefox.
	te := w.HiddenClass("TimeEvent", "Event")
	evh := func(c *Call) *dom.Event { return HostAs[*dom.Event](c) }
	dataOf := func(c *Call) *EventData {
		e := evh(c)
		d := eventData(e)
		if d == nil {
			d = &EventData{}
			if e.Detail == nil {
				e.Detail = d
			}
		}
		return d
	}
	te.Getter("view", func(c *Call) js.Value {
		return w.memberValue(evh(c), dataOf(c), evMember{"view", 'w', ""})
	})
	te.Getter("detail", func(c *Call) js.Value { return Int(dataOf(c).Detail) })
	te.Method("initTimeEvent", 3, func(c *Call) js.Value {
		e, d := evh(c), dataOf(c)
		c.Need(3)
		view := c.Arg(1)
		if !view.IsNullish() && !w.isWindowValue(view) {
			c.TypeError("Failed to execute 'initTimeEvent' on 'TimeEvent': parameter 2 is not of type 'Window'.")
		}
		e.InitEvent(c.Str(0), false, false)
		if view.IsNullish() {
			view = js.Null
		}
		d.setValue("view", view)
		d.Detail = c.Long(2)
		return js.Undefined
	})
}

// isWindowValue reports whether v is a WindowProxy.
func (w *Window) isWindowValue(v js.Value) bool {
	o := v.Object()
	if o == nil {
		return false
	}
	_, ok := o.Host().(*Window)
	return ok
}

// installSVGSVGTimeline defines the SVGSVGElement time container methods.
func (w *Window) installSVGSVGTimeline(cl *Class) {
	cl.Method("pauseAnimations", 0, func(c *Call) js.Value {
		n := c.Node()
		if tl, now := w.smilTimeline(n); tl != nil {
			tl.Pause(now)
			w.host.RequestRender()
			return js.Undefined
		}
		s, now := w.smilFallbackState(n)
		if !s.paused {
			s.pausedAt = s.current(now)
			s.paused = true
		}
		return js.Undefined
	})
	cl.Method("unpauseAnimations", 0, func(c *Call) js.Value {
		n := c.Node()
		if tl, now := w.smilTimeline(n); tl != nil {
			tl.Unpause(now)
			w.host.RequestRender()
			return js.Undefined
		}
		s, now := w.smilFallbackState(n)
		if s.paused {
			s.paused = false
			s.origin = now - s.pausedAt
		}
		return js.Undefined
	})
	cl.Method("animationsPaused", 0, func(c *Call) js.Value {
		n := c.Node()
		if tl, _ := w.smilTimeline(n); tl != nil {
			return Bool(tl.Paused())
		}
		s, _ := w.smilFallbackState(n)
		return Bool(s.paused)
	})
	cl.Method("getCurrentTime", 0, func(c *Call) js.Value { return idlFloat(w.smilDocTime(c.Node())) })
	cl.Method("setCurrentTime", 1, func(c *Call) js.Value {
		c.Need(1)
		t := webidlFloat(c, 0)
		if t < 0 {
			t = 0
		}
		n := c.Node()
		if tl, now := w.smilTimeline(n); tl != nil {
			tl.SetCurrentTime(t, now)
			w.host.RequestRender()
			return js.Undefined
		}
		s, now := w.smilFallbackState(n)
		if s.paused {
			s.pausedAt = t
		} else {
			s.origin = now - t
		}
		return js.Undefined
	})
}
