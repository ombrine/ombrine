package webapi

import (
	"fmt"
	"math"

	"browser/internal/geom"
	"browser/js"
	"browser/layout"
)

// rectHost is the host of DOMRect / DOMRectReadOnly.
type rectHost struct{ x, y, w, h float64 }

type pointHost struct{ x, y, z, w float64 }

type matrixHost struct {
	m     geom.Matrix
	is2D  bool
	owner *svgTransform // set for SVGTransform.matrix (writes go through it)
}

// layoutTree is the layout geometry provider (nil when unavailable).
type layoutTree = *layout.Tree

func (w *Window) newDOMRect(r geom.Rect, readOnly bool) js.Value {
	cl := w.classes["DOMRect"]
	return w.rt.NewHostObject(cl.JS, &rectHost{r.Min.X, r.Min.Y, r.W(), r.H()}).Value()
}

func (w *Window) newRectList(vals []js.Value) js.Value {
	h := &ListHooks{
		Length: func() int { return len(vals) },
		Item:   func(i int) js.Value { return vals[i] },
	}
	return w.NewList(w.classes["DOMRectList"], &vals, h).Value()
}

func (w *Window) newDOMPoint(x, y float64) js.Value {
	return w.rt.NewHostObject(w.classes["DOMPoint"].JS, &pointHost{x, y, 0, 1}).Value()
}

func (w *Window) newDOMMatrix(m geom.Matrix) js.Value {
	return w.rt.NewHostObject(w.classes["DOMMatrix"].JS, &matrixHost{m: m, is2D: true}).Value()
}

func (w *Window) installGeometry() {
	rro := w.DefineClass("DOMRectReadOnly", "", func(c *Call) js.Value {
		c.This.Object().SetHost(&rectHost{c.NumOr(0, 0), c.NumOr(1, 0), c.NumOr(2, 0), c.NumOr(3, 0)})
		return js.Undefined
	}, 0)
	rh := func(c *Call) *rectHost { return HostAs[*rectHost](c) }
	ro := func(name string, f func(r *rectHost) float64) {
		rro.Getter(name, func(c *Call) js.Value { return Num(f(rh(c))) })
	}
	ro("top", func(r *rectHost) float64 { return math.Min(r.y, r.y+r.h) })
	ro("bottom", func(r *rectHost) float64 { return math.Max(r.y, r.y+r.h) })
	ro("left", func(r *rectHost) float64 { return math.Min(r.x, r.x+r.w) })
	ro("right", func(r *rectHost) float64 { return math.Max(r.x, r.x+r.w) })
	rw := func(name string, f func(r *rectHost) *float64) {
		rro.Getter(name, func(c *Call) js.Value { return Num(*f(rh(c))) })
	}
	rw("x", func(r *rectHost) *float64 { return &r.x })
	rw("y", func(r *rectHost) *float64 { return &r.y })
	rw("width", func(r *rectHost) *float64 { return &r.w })
	rw("height", func(r *rectHost) *float64 { return &r.h })
	rro.Method("toJSON", 0, func(c *Call) js.Value {
		r := rh(c)
		return w.PlainObject("x", r.x, "y", r.y, "width", r.w, "height", r.h,
			"top", math.Min(r.y, r.y+r.h), "right", math.Max(r.x, r.x+r.w),
			"bottom", math.Max(r.y, r.y+r.h), "left", math.Min(r.x, r.x+r.w)).Value()
	})
	rro.Static("fromRect", 0, func(c *Call) js.Value {
		r := &rectHost{}
		if o := c.Obj(0); o != nil {
			r.x, r.y = w.toNum(c.Get(o, "x")), w.toNum(c.Get(o, "y"))
			r.w, r.h = w.toNum(c.Get(o, "width")), w.toNum(c.Get(o, "height"))
			for _, p := range []*float64{&r.x, &r.y, &r.w, &r.h} {
				if math.IsNaN(*p) {
					*p = 0
				}
			}
		}
		return w.rt.NewHostObject(w.classes["DOMRect"].JS, r).Value()
	})
	dr := w.DefineClass("DOMRect", "DOMRectReadOnly", func(c *Call) js.Value {
		c.This.Object().SetHost(&rectHost{c.NumOr(0, 0), c.NumOr(1, 0), c.NumOr(2, 0), c.NumOr(3, 0)})
		return js.Undefined
	}, 0)
	for _, k := range []struct {
		n string
		f func(r *rectHost) *float64
	}{{"x", func(r *rectHost) *float64 { return &r.x }}, {"y", func(r *rectHost) *float64 { return &r.y }},
		{"width", func(r *rectHost) *float64 { return &r.w }}, {"height", func(r *rectHost) *float64 { return &r.h }}} {
		k := k
		dr.Prop(k.n, func(c *Call) js.Value { return Num(*k.f(rh(c))) }, func(c *Call, v js.Value) { *k.f(rh(c)) = w.toNum(v) })
	}
	rl := w.DefineClass("DOMRectList", "", nil, 0)
	rl.Getter("length", func(c *Call) js.Value { return Int(len(*HostAs[*[]js.Value](c))) })
	rl.Method("item", 1, func(c *Call) js.Value {
		l := *HostAs[*[]js.Value](c)
		i := int(c.ULong(0))
		if i >= len(l) {
			return js.Null
		}
		return l[i]
	})
	w.copyArrayMethods(rl)

	// DOMPoint
	pro := w.DefineClass("DOMPointReadOnly", "", func(c *Call) js.Value {
		c.This.Object().SetHost(&pointHost{c.NumOr(0, 0), c.NumOr(1, 0), c.NumOr(2, 0), c.NumOr(3, 1)})
		return js.Undefined
	}, 0)
	ph := func(c *Call) *pointHost { return HostAs[*pointHost](c) }
	pf := []struct {
		n string
		f func(p *pointHost) *float64
	}{{"x", func(p *pointHost) *float64 { return &p.x }}, {"y", func(p *pointHost) *float64 { return &p.y }},
		{"z", func(p *pointHost) *float64 { return &p.z }}, {"w", func(p *pointHost) *float64 { return &p.w }}}
	for _, k := range pf {
		k := k
		pro.Getter(k.n, func(c *Call) js.Value { return Num(*k.f(ph(c))) })
	}
	pro.Method("matrixTransform", 0, func(c *Call) js.Value {
		p := ph(c)
		m := geom.Identity
		if mh, ok := ArgHost[*matrixHost](c, 0); ok {
			m = mh.m
		}
		q := m.Apply(geom.Pt(p.x, p.y))
		return w.newDOMPoint(q.X, q.Y)
	})
	pro.Method("toJSON", 0, func(c *Call) js.Value {
		p := ph(c)
		return w.PlainObject("x", p.x, "y", p.y, "z", p.z, "w", p.w).Value()
	})
	dp := w.DefineClass("DOMPoint", "DOMPointReadOnly", func(c *Call) js.Value {
		c.This.Object().SetHost(&pointHost{c.NumOr(0, 0), c.NumOr(1, 0), c.NumOr(2, 0), c.NumOr(3, 1)})
		return js.Undefined
	}, 0)
	for _, k := range pf {
		k := k
		dp.Prop(k.n, func(c *Call) js.Value { return Num(*k.f(ph(c))) }, func(c *Call, v js.Value) { *k.f(ph(c)) = w.toNum(v) })
	}
	// SVGPoint alias used by older code (createSVGPoint().matrixTransform).
	w.global.DefineDataProperty("SVGPoint", dp.Ctor().Value(), true, false, true)

	// DOMMatrix (2D subset)
	mro := w.DefineClass("DOMMatrixReadOnly", "", func(c *Call) js.Value {
		c.This.Object().SetHost(w.parseMatrixInit(c))
		return js.Undefined
	}, 0)
	mh := func(c *Call) *matrixHost { return HostAs[*matrixHost](c) }
	fields := []struct {
		n string
		f func(m *geom.Matrix) *float64
	}{
		{"a", func(m *geom.Matrix) *float64 { return &m.A }}, {"b", func(m *geom.Matrix) *float64 { return &m.B }},
		{"c", func(m *geom.Matrix) *float64 { return &m.C }}, {"d", func(m *geom.Matrix) *float64 { return &m.D }},
		{"e", func(m *geom.Matrix) *float64 { return &m.E }}, {"f", func(m *geom.Matrix) *float64 { return &m.F }},
		{"m11", func(m *geom.Matrix) *float64 { return &m.A }}, {"m12", func(m *geom.Matrix) *float64 { return &m.B }},
		{"m21", func(m *geom.Matrix) *float64 { return &m.C }}, {"m22", func(m *geom.Matrix) *float64 { return &m.D }},
		{"m41", func(m *geom.Matrix) *float64 { return &m.E }}, {"m42", func(m *geom.Matrix) *float64 { return &m.F }},
	}
	for _, k := range fields {
		k := k
		mro.Getter(k.n, func(c *Call) js.Value { return Num(*k.f(&mh(c).m)) })
	}
	for _, k := range []string{"m13", "m14", "m23", "m24", "m31", "m32", "m34", "m43"} {
		mro.Getter(k, func(c *Call) js.Value { return Num(0) })
	}
	mro.Getter("m33", func(c *Call) js.Value { return Num(1) })
	mro.Getter("m44", func(c *Call) js.Value { return Num(1) })
	mro.Getter("is2D", func(c *Call) js.Value { return Bool(true) })
	mro.Getter("isIdentity", func(c *Call) js.Value { return Bool(mh(c).m.IsIdentity()) })
	op := func(name string, f func(c *Call, m geom.Matrix) geom.Matrix) {
		mro.Method(name, 0, func(c *Call) js.Value { return w.newDOMMatrix(f(c, mh(c).m)) })
	}
	op("translate", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.Translate(c.NumOr(0, 0), c.NumOr(1, 0))) })
	op("scale", func(c *Call, m geom.Matrix) geom.Matrix {
		sx := c.NumOr(0, 1)
		sy := c.NumOr(1, sx)
		return m.Mul(geom.Scale(sx, sy))
	})
	op("rotate", func(c *Call, m geom.Matrix) geom.Matrix {
		deg := c.NumOr(0, 0)
		if c.Has(2) {
			deg = c.Num(2)
		}
		return m.Mul(geom.Rotate(deg * math.Pi / 180))
	})
	// Legacy SVGMatrix operations kept by Geometry Interfaces 1.
	op("scaleNonUniform", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.Scale(c.NumOr(0, 1), c.NumOr(1, 1))) })
	op("rotateFromVector", func(c *Call, m geom.Matrix) geom.Matrix {
		x, y := c.NumOr(0, 0), c.NumOr(1, 0)
		if x == 0 && y == 0 {
			return m
		}
		return m.Mul(geom.Rotate(math.Atan2(y, x)))
	})
	op("skewX", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.SkewX(c.NumOr(0, 0) * math.Pi / 180)) })
	op("skewY", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.SkewY(c.NumOr(0, 0) * math.Pi / 180)) })
	op("multiply", func(c *Call, m geom.Matrix) geom.Matrix {
		if o, ok := ArgHost[*matrixHost](c, 0); ok {
			return m.Mul(o.m)
		}
		return m
	})
	op("inverse", func(c *Call, m geom.Matrix) geom.Matrix {
		if inv, ok := m.Invert(); ok {
			return inv
		}
		return geom.Matrix{A: math.NaN(), B: math.NaN(), C: math.NaN(), D: math.NaN(), E: math.NaN(), F: math.NaN()}
	})
	op("flipX", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.Scale(-1, 1)) })
	op("flipY", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.Scale(1, -1)) })
	mro.Method("transformPoint", 0, func(c *Call) js.Value {
		x, y := 0.0, 0.0
		if o := c.Obj(0); o != nil {
			x, y = w.toNum(c.Get(o, "x")), w.toNum(c.Get(o, "y"))
		}
		p := mh(c).m.Apply(geom.Pt(x, y))
		return w.newDOMPoint(p.X, p.Y)
	})
	mro.Method("toString", 0, func(c *Call) js.Value {
		m := mh(c).m
		return Str(fmt.Sprintf("matrix(%s, %s, %s, %s, %s, %s)", formatJSNumber(m.A), formatJSNumber(m.B),
			formatJSNumber(m.C), formatJSNumber(m.D), formatJSNumber(m.E), formatJSNumber(m.F)))
	})
	mro.Method("toJSON", 0, func(c *Call) js.Value {
		m := mh(c).m
		return w.PlainObject("a", m.A, "b", m.B, "c", m.C, "d", m.D, "e", m.E, "f", m.F, "is2D", true).Value()
	})
	dm := w.DefineClass("DOMMatrix", "DOMMatrixReadOnly", func(c *Call) js.Value {
		c.This.Object().SetHost(w.parseMatrixInit(c))
		return js.Undefined
	}, 0)
	for _, k := range fields {
		k := k
		dm.Prop(k.n, func(c *Call) js.Value { return Num(*k.f(&mh(c).m)) }, func(c *Call, v js.Value) {
			h := mh(c)
			f := w.toNum(v)
			w.matrixWrite(c, h, func(m *geom.Matrix) { *k.f(m) = f })
		})
	}
	self := func(name string, f func(c *Call, m geom.Matrix) geom.Matrix) {
		dm.Method(name, 0, func(c *Call) js.Value {
			h := mh(c)
			nm := f(c, h.m)
			w.matrixWrite(c, h, func(m *geom.Matrix) { *m = nm })
			return c.This
		})
	}
	self("translateSelf", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.Translate(c.NumOr(0, 0), c.NumOr(1, 0))) })
	self("scaleSelf", func(c *Call, m geom.Matrix) geom.Matrix {
		sx := c.NumOr(0, 1)
		return m.Mul(geom.Scale(sx, c.NumOr(1, sx)))
	})
	self("rotateSelf", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.Rotate(c.NumOr(0, 0) * math.Pi / 180)) })
	self("skewXSelf", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.SkewX(c.NumOr(0, 0) * math.Pi / 180)) })
	self("skewYSelf", func(c *Call, m geom.Matrix) geom.Matrix { return m.Mul(geom.SkewY(c.NumOr(0, 0) * math.Pi / 180)) })
	self("multiplySelf", func(c *Call, m geom.Matrix) geom.Matrix {
		if o, ok := ArgHost[*matrixHost](c, 0); ok {
			return m.Mul(o.m)
		}
		return m
	})
	self("preMultiplySelf", func(c *Call, m geom.Matrix) geom.Matrix {
		if o, ok := ArgHost[*matrixHost](c, 0); ok {
			return o.m.Mul(m)
		}
		return m
	})
	self("invertSelf", func(c *Call, m geom.Matrix) geom.Matrix {
		if inv, ok := m.Invert(); ok {
			return inv
		}
		return m
	})
	w.global.DefineDataProperty("WebKitCSSMatrix", dm.Ctor().Value(), true, false, true)
	w.global.DefineDataProperty("SVGMatrix", dm.Ctor().Value(), true, false, true)
}

// parseMatrixInit handles new DOMMatrix(), DOMMatrix([a,b,c,d,e,f]) and
// DOMMatrix("matrix(...)"/transform list).
func (w *Window) parseMatrixInit(c *Call) *matrixHost {
	h := &matrixHost{m: geom.Identity, is2D: true}
	a := c.Arg(0)
	switch {
	case a.IsString():
		if w.wk != nil {
			c.TypeError("Failed to construct 'DOMMatrix': DOMMatrix can't be constructed with strings on workers.")
		}
		if m, ok := parseTransformList(a.StringValue()); ok {
			h.m = m
		} else if a.StringValue() != "" && a.StringValue() != "none" {
			c.DOMError("SyntaxError", "Failed to parse '"+a.StringValue()+"'.")
		}
	case a.IsObject():
		vals := c.Sequence(a)
		f := make([]float64, len(vals))
		for i, v := range vals {
			f[i] = w.toNum(v)
		}
		switch len(f) {
		case 6:
			h.m = geom.Matrix{A: f[0], B: f[1], C: f[2], D: f[3], E: f[4], F: f[5]}
		case 16:
			h.m = geom.Matrix{A: f[0], B: f[1], C: f[4], D: f[5], E: f[12], F: f[13]}
			h.is2D = false
		default:
			c.TypeError("The sequence must contain 6 elements for a 2D matrix or 16 elements for a 3D matrix.")
		}
	}
	return h
}
