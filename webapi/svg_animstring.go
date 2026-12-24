package webapi

import (
	"browser/dom"
	"browser/js"
)

// svgAnimString is an SVGAnimatedString: the reflection of a string
// attribute of an SVG element (href, className). ns is the attribute's
// namespace (xlink:href).
type svgAnimString struct {
	n    *dom.Node
	attr string
	ns   string
}

func (s *svgAnimString) get() string {
	if s.ns != "" {
		v, _ := s.n.GetAttributeNS(s.ns, s.attr)
		return v
	}
	return s.n.GetAttr(s.attr)
}

// installSVGAnimatedString defines the SVGAnimatedString interface
// (VitePress and d3 test `el.href instanceof SVGAnimatedString`).
func (w *Window) installSVGAnimatedString() {
	cl := w.DefineClass("SVGAnimatedString", "", nil, 0)
	h := func(c *Call) *svgAnimString { return HostAs[*svgAnimString](c) }
	cl.Prop("baseVal", func(c *Call) js.Value { return Str(h(c).get()) }, func(c *Call, v js.Value) {
		s := h(c)
		val := w.ttAttrValue(c, s.n, s.attr, s.ns, v, ttSetErr("SVGAnimatedString", "baseVal")) // trustedtypes.go: script href
		if s.ns != "" {
			_ = s.n.SetAttributeNS(s.ns, "xlink:"+s.attr, val)
			return
		}
		s.n.SetAttribute(s.attr, val)
	})
	cl.Getter("animVal", func(c *Call) js.Value {
		s := h(c)
		if s.ns != "" {
			return Str(s.get())
		}
		return Str(w.smilAnimVal(s.n, s.attr, s.get())) // svg_anim.go
	})
}

// newSVGAnimString returns an SVGAnimatedString for attr of n.
func (w *Window) newSVGAnimString(n *dom.Node, attr, ns string) js.Value {
	return w.rt.NewHostObject(w.classes["SVGAnimatedString"].JS, &svgAnimString{n: n, attr: attr, ns: ns}).Value()
}
