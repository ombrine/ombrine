package webapi

// Canvas bindings, part 2: CanvasRenderingContext2D (and its offscreen
// twin), the CanvasPath mixin, Path2D, CanvasGradient, CanvasPattern and
// TextMetrics. Semantics live in package canvas; this file converts
// arguments and maps errors.

import (
	"math"
	"strings"

	"browser/canvas"
	"browser/internal/geom"
	"browser/js"
)

type ctx2dHost struct{ s *surface }

type gradientHost struct{ g *canvas.CanvasGradient }

type patternHost struct {
	p     *canvas.CanvasPattern
	clean bool // origin-clean flag of the pattern's source
}

type path2DHost struct{ p *canvas.Path2D }

type textMetricsHost struct{ m canvas.TextMetrics }

// ---------------------------------------------------------------------------
// Argument helpers

// matrix2DInit converts a DOMMatrix2DInit argument (validate and fixup).
func (c *Call) matrix2DInit(i int) geom.Matrix {
	v := c.Arg(i)
	if v.IsNullish() {
		return geom.Identity
	}
	o := v.Object()
	if o == nil {
		c.TypeError("parameter %d is not of type 'DOMMatrix2DInit'.", i+1)
	}
	get := func(k string) (float64, bool) {
		x := c.Get(o, k)
		if x.IsUndefined() {
			return 0, false
		}
		return c.W.toNum(x), true
	}
	// Dictionary members are read in lexicographic order.
	a, ha := get("a")
	b, hb := get("b")
	cc, hc := get("c")
	d, hd := get("d")
	e, he := get("e")
	f, hf := get("f")
	m11, h11 := get("m11")
	m12, h12 := get("m12")
	m21, h21 := get("m21")
	m22, h22 := get("m22")
	m41, h41 := get("m41")
	m42, h42 := get("m42")
	pick := func(x float64, hx bool, m float64, hm bool, def float64, n1, n2 string) float64 {
		if hx && hm && x != m && !(math.IsNaN(x) && math.IsNaN(m)) {
			c.TypeError("The '%s' property should equal the '%s' property.", n1, n2)
		}
		if hm {
			return m
		}
		if hx {
			return x
		}
		return def
	}
	return geom.Matrix{
		A: pick(a, ha, m11, h11, 1, "a", "m11"),
		B: pick(b, hb, m12, h12, 0, "b", "m12"),
		C: pick(cc, hc, m21, h21, 0, "c", "m21"),
		D: pick(d, hd, m22, h22, 1, "d", "m22"),
		E: pick(e, he, m41, h41, 0, "e", "m41"),
		F: pick(f, hf, m42, h42, 0, "f", "m42"),
	}
}

// fillRule converts an optional CanvasFillRule argument.
func (c *Call) fillRule(i int) canvas.FillRule {
	if !c.Has(i) {
		return canvas.NonZero
	}
	s := c.Str(i)
	r, ok := canvas.ParseFillRule(s)
	if !ok {
		c.TypeError("The provided value '%s' is not a valid enum value of type CanvasFillRule.", s)
	}
	return r
}

// radii converts roundRect's radii argument: (unrestricted double or
// DOMPointInit or sequence<(unrestricted double or DOMPointInit)>).
func (c *Call) radii(i int) []canvas.Radius {
	if !c.Has(i) {
		return nil
	}
	one := func(x js.Value) canvas.Radius {
		if o := x.Object(); o != nil {
			px, py := c.Get(o, "x"), c.Get(o, "y")
			r := canvas.Radius{}
			if !px.IsUndefined() {
				r.X = c.W.toNum(px)
			}
			if !py.IsUndefined() {
				r.Y = c.W.toNum(py)
			}
			return r
		}
		return canvas.R(c.W.toNum(x))
	}
	v := c.Arg(i)
	if o := v.Object(); o != nil {
		it, err := o.GetKey(c.RT, js.SymKey(js.SymIterator))
		c.Check(err)
		if !it.IsUndefined() && !it.IsNull() {
			var out []canvas.Radius
			c.iterate(v, 64, func(x js.Value) { out = append(out, one(x)) })
			if len(out) > 4 {
				c.RangeError("Failed to execute 'roundRect': %d radii provided. Between one and four radii are necessary.", len(out))
			}
			if len(out) == 0 {
				c.RangeError("Failed to execute 'roundRect': 0 radii provided. Between one and four radii are necessary.")
			}
			return out
		}
	}
	return []canvas.Radius{one(v)}
}

// ---------------------------------------------------------------------------
// CanvasPath mixin

// pathAPI is the set of CanvasPath methods shared by Context2D and Path2D.
type pathAPI interface {
	ClosePath()
	MoveTo(x, y float64)
	LineTo(x, y float64)
	QuadraticCurveTo(cpx, cpy, x, y float64)
	BezierCurveTo(cp1x, cp1y, cp2x, cp2y, x, y float64)
	ArcTo(x1, y1, x2, y2, radius float64) error
	Rect(x, y, w, h float64)
	RoundRect(x, y, w, h float64, radii ...canvas.Radius) error
	Arc(x, y, radius, startAngle, endAngle float64, ccw bool) error
	Ellipse(x, y, rx, ry, rotation, startAngle, endAngle float64, ccw bool) error
}

func installPathMethods(cl *Class, get func(c *Call) pathAPI) {
	nums := func(c *Call, n int) []float64 {
		c.Need(n)
		out := make([]float64, n)
		for i := range out {
			out[i] = c.Num(i)
		}
		return out
	}
	cl.Method("closePath", 0, func(c *Call) js.Value { get(c).ClosePath(); return js.Undefined })
	cl.Method("moveTo", 2, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 2)
		p.MoveTo(a[0], a[1])
		return js.Undefined
	})
	cl.Method("lineTo", 2, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 2)
		p.LineTo(a[0], a[1])
		return js.Undefined
	})
	cl.Method("quadraticCurveTo", 4, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 4)
		p.QuadraticCurveTo(a[0], a[1], a[2], a[3])
		return js.Undefined
	})
	cl.Method("bezierCurveTo", 6, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 6)
		p.BezierCurveTo(a[0], a[1], a[2], a[3], a[4], a[5])
		return js.Undefined
	})
	cl.Method("arcTo", 5, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 5)
		negativeRadius(c, "radius", a[4])
		c.Check(p.ArcTo(a[0], a[1], a[2], a[3], a[4]))
		return js.Undefined
	})
	cl.Method("rect", 4, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 4)
		p.Rect(a[0], a[1], a[2], a[3])
		return js.Undefined
	})
	cl.Method("roundRect", 4, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 4)
		r := c.radii(4)
		c.Check(p.RoundRect(a[0], a[1], a[2], a[3], r...))
		return js.Undefined
	})
	cl.Method("arc", 5, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 5)
		negativeRadius(c, "radius", a[2])
		c.Check(p.Arc(a[0], a[1], a[2], a[3], a[4], c.Bool(5)))
		return js.Undefined
	})
	cl.Method("ellipse", 7, func(c *Call) js.Value {
		p := get(c)
		a := nums(c, 7)
		negativeRadius(c, "major-axis radius", a[2])
		negativeRadius(c, "minor-axis radius", a[3])
		c.Check(p.Ellipse(a[0], a[1], a[2], a[3], a[4], a[5], a[6], c.Bool(7)))
		return js.Undefined
	})
}

// ---------------------------------------------------------------------------
// CanvasGradient, CanvasPattern, TextMetrics, Path2D

func (w *Window) installCanvasSupport() {
	g := w.DefineClass("CanvasGradient", "", nil, 0)
	g.Method("addColorStop", 2, func(c *Call) js.Value {
		h := HostAs[*gradientHost](c)
		c.Need(2)
		off := c.Finite(0)
		col := c.Str(1)
		c.Check(h.g.AddColorStop(off, col))
		return js.Undefined
	})

	p := w.DefineClass("CanvasPattern", "", nil, 0)
	p.Method("setTransform", 0, func(c *Call) js.Value {
		h := HostAs[*patternHost](c)
		h.p.SetTransform(c.matrix2DInit(0))
		return js.Undefined
	})

	tm := w.DefineClass("TextMetrics", "", nil, 0)
	tmf := []struct {
		n string
		f func(m *canvas.TextMetrics) float64
	}{
		{"width", func(m *canvas.TextMetrics) float64 { return m.Width }},
		{"actualBoundingBoxLeft", func(m *canvas.TextMetrics) float64 { return m.ActualBoundingBoxLeft }},
		{"actualBoundingBoxRight", func(m *canvas.TextMetrics) float64 { return m.ActualBoundingBoxRight }},
		{"fontBoundingBoxAscent", func(m *canvas.TextMetrics) float64 { return m.FontBoundingBoxAscent }},
		{"fontBoundingBoxDescent", func(m *canvas.TextMetrics) float64 { return m.FontBoundingBoxDescent }},
		{"actualBoundingBoxAscent", func(m *canvas.TextMetrics) float64 { return m.ActualBoundingBoxAscent }},
		{"actualBoundingBoxDescent", func(m *canvas.TextMetrics) float64 { return m.ActualBoundingBoxDescent }},
		// (no emHeightAscent/emHeightDescent: Chromium 156 does not expose them)
		{"hangingBaseline", func(m *canvas.TextMetrics) float64 { return m.HangingBaseline }},
		{"alphabeticBaseline", func(m *canvas.TextMetrics) float64 { return m.AlphabeticBaseline }},
		{"ideographicBaseline", func(m *canvas.TextMetrics) float64 { return m.IdeographicBaseline }},
	}
	for _, k := range tmf {
		k := k
		tm.Getter(k.n, func(c *Call) js.Value { return Num(k.f(&HostAs[*textMetricsHost](c).m)) })
	}

	pc := w.DefineClass("Path2D", "", func(c *Call) js.Value {
		var path *canvas.Path2D
		switch {
		case !c.Has(0):
			path = canvas.NewPath2D()
		default:
			if src, ok := ArgHost[*path2DHost](c, 0); ok {
				path = canvas.ClonePath2D(src.p)
			} else {
				path = canvas.ParsePath2D(c.Str(0))
			}
		}
		c.This.Object().SetHost(&path2DHost{p: path})
		return js.Undefined
	}, 0)
	pc.Method("addPath", 1, func(c *Call) js.Value {
		h := HostAs[*path2DHost](c)
		c.Need(1)
		src, ok := ArgHost[*path2DHost](c, 0)
		if !ok {
			c.TypeError("parameter 1 is not of type 'Path2D'.")
		}
		h.p.AddPath(src.p, c.matrix2DInit(1))
		return js.Undefined
	})
	installPathMethods(pc, func(c *Call) pathAPI { return HostAs[*path2DHost](c).p })
}

// ---------------------------------------------------------------------------
// CanvasRenderingContext2D

func (w *Window) newGradient(g *canvas.CanvasGradient) js.Value {
	return w.rt.NewHostObject(w.classes["CanvasGradient"].JS, &gradientHost{g: g}).Value()
}

// styleValue maps a FillStyle()/StrokeStyle() result to JS.
func (w *Window) styleValue(s *surface, v any) js.Value {
	switch x := v.(type) {
	case string:
		return Str(x)
	case *canvas.CanvasGradient:
		if o := s.wrapperFor(x); o != nil {
			return o.Value()
		}
		o := w.rt.NewHostObject(w.classes["CanvasGradient"].JS, &gradientHost{g: x})
		s.remember(x, o)
		return o.Value()
	case *canvas.CanvasPattern:
		if o := s.wrapperFor(x); o != nil {
			return o.Value()
		}
		o := w.rt.NewHostObject(w.classes["CanvasPattern"].JS, &patternHost{p: x, clean: s.ctx.OriginClean()})
		s.remember(x, o)
		return o.Value()
	}
	return js.Null
}

// mentionsCurrentColor reports whether a color string may use currentcolor.
func mentionsCurrentColor(s string) bool {
	return len(s) >= 12 && strings.Contains(strings.ToLower(s), "currentcolor")
}

// fontMayBeRelative reports whether a font string may use units relative
// to the element's font.
func fontMayBeRelative(s string) bool {
	l := strings.ToLower(s)
	return strings.Contains(l, "em") || strings.Contains(l, "%") || strings.Contains(l, "ex") ||
		strings.Contains(l, "ch") || strings.Contains(l, "larger") || strings.Contains(l, "smaller") ||
		strings.Contains(l, "lh") || strings.Contains(l, "ic") || strings.Contains(l, "cap")
}

// setStyle implements the fillStyle/strokeStyle setters.
func (w *Window) setStyle(c *Call, s *surface, v js.Value, stroke bool) {
	ctx := s.ctx
	if o := v.Object(); o != nil {
		switch h := o.Host().(type) {
		case *gradientHost:
			if w.classes["CanvasGradient"].Is(o) {
				if stroke {
					ctx.SetStrokeStyleGradient(h.g)
				} else {
					ctx.SetFillStyleGradient(h.g)
				}
				s.remember(h.g, o)
				return
			}
		case *patternHost:
			if w.classes["CanvasPattern"].Is(o) {
				if !h.clean {
					ctx.Taint()
				}
				if stroke {
					ctx.SetStrokeStylePattern(h.p)
				} else {
					ctx.SetFillStylePattern(h.p)
				}
				s.remember(h.p, o)
				return
			}
		}
	}
	str := w.toStr(v)
	if mentionsCurrentColor(str) {
		w.updateElementStyle(s)
	}
	if stroke {
		ctx.SetStrokeStyleString(str)
	} else {
		ctx.SetFillStyleString(str)
	}
}

func (w *Window) installContext2D(cl *Class, offscreen bool) {
	hs := func(c *Call) *surface { return HostAs[*ctx2dHost](c).s }
	cx := func(c *Call) *canvas.Context2D { return HostAs[*ctx2dHost](c).s.ctx }

	cl.Getter("canvas", func(c *Call) js.Value {
		s := hs(c)
		if s.node != nil {
			return w.Wrap(s.node)
		}
		if s.offObj != nil {
			return s.offObj.Value()
		}
		return js.Null
	})

	// Attributes.
	numProp := func(name string, get func(*canvas.Context2D) float64, set func(*canvas.Context2D, float64)) {
		cl.Prop(name, func(c *Call) js.Value { return Num(get(cx(c))) },
			func(c *Call, v js.Value) { set(cx(c), w.toNum(v)) })
	}
	strProp := func(name string, get func(*canvas.Context2D) string, set func(*canvas.Context2D, string)) {
		cl.Prop(name, func(c *Call) js.Value { return Str(get(cx(c))) },
			func(c *Call, v js.Value) { set(cx(c), w.toStr(v)) })
	}
	numProp("globalAlpha", (*canvas.Context2D).GlobalAlpha, (*canvas.Context2D).SetGlobalAlpha)
	strProp("globalCompositeOperation", (*canvas.Context2D).GlobalCompositeOperation, (*canvas.Context2D).SetGlobalCompositeOperation)
	cl.Prop("imageSmoothingEnabled", func(c *Call) js.Value { return Bool(cx(c).ImageSmoothingEnabled()) },
		func(c *Call, v js.Value) { cx(c).SetImageSmoothingEnabled(w.toBool(v)) })
	strProp("imageSmoothingQuality", (*canvas.Context2D).ImageSmoothingQuality, (*canvas.Context2D).SetImageSmoothingQuality)
	cl.Prop("fillStyle", func(c *Call) js.Value { s := hs(c); return w.styleValue(s, s.ctx.FillStyle()) },
		func(c *Call, v js.Value) { w.setStyle(c, hs(c), v, false) })
	cl.Prop("strokeStyle", func(c *Call) js.Value { s := hs(c); return w.styleValue(s, s.ctx.StrokeStyle()) },
		func(c *Call, v js.Value) { w.setStyle(c, hs(c), v, true) })
	numProp("shadowOffsetX", (*canvas.Context2D).ShadowOffsetX, (*canvas.Context2D).SetShadowOffsetX)
	numProp("shadowOffsetY", (*canvas.Context2D).ShadowOffsetY, (*canvas.Context2D).SetShadowOffsetY)
	numProp("shadowBlur", (*canvas.Context2D).ShadowBlur, (*canvas.Context2D).SetShadowBlur)
	cl.Prop("shadowColor", func(c *Call) js.Value { return Str(cx(c).ShadowColor()) }, func(c *Call, v js.Value) {
		s := hs(c)
		str := w.toStr(v)
		if mentionsCurrentColor(str) {
			w.updateElementStyle(s)
		}
		s.ctx.SetShadowColor(str)
	})
	strProp("filter", (*canvas.Context2D).Filter, (*canvas.Context2D).SetFilter)
	numProp("lineWidth", (*canvas.Context2D).LineWidth, (*canvas.Context2D).SetLineWidth)
	strProp("lineCap", (*canvas.Context2D).LineCap, (*canvas.Context2D).SetLineCap)
	strProp("lineJoin", (*canvas.Context2D).LineJoin, (*canvas.Context2D).SetLineJoin)
	numProp("miterLimit", (*canvas.Context2D).MiterLimit, (*canvas.Context2D).SetMiterLimit)
	numProp("lineDashOffset", (*canvas.Context2D).LineDashOffset, (*canvas.Context2D).SetLineDashOffset)
	cl.Prop("font", func(c *Call) js.Value { return Str(cx(c).Font()) }, func(c *Call, v js.Value) {
		s := hs(c)
		str := w.toStr(v)
		if fontMayBeRelative(str) {
			w.updateElementStyle(s)
		}
		s.ctx.SetFont(str)
	})
	strProp("textAlign", (*canvas.Context2D).TextAlign, (*canvas.Context2D).SetTextAlign)
	strProp("textBaseline", (*canvas.Context2D).TextBaseline, (*canvas.Context2D).SetTextBaseline)
	strProp("direction", (*canvas.Context2D).Direction, (*canvas.Context2D).SetDirection)
	strProp("letterSpacing", (*canvas.Context2D).LetterSpacing, (*canvas.Context2D).SetLetterSpacing)
	strProp("wordSpacing", (*canvas.Context2D).WordSpacing, (*canvas.Context2D).SetWordSpacing)
	strProp("fontKerning", (*canvas.Context2D).FontKerning, (*canvas.Context2D).SetFontKerning)
	strProp("fontStretch", (*canvas.Context2D).FontStretch, (*canvas.Context2D).SetFontStretch)
	strProp("fontVariantCaps", (*canvas.Context2D).FontVariantCaps, (*canvas.Context2D).SetFontVariantCaps)
	strProp("textRendering", (*canvas.Context2D).TextRendering, (*canvas.Context2D).SetTextRendering)
	strProp("lang", (*canvas.Context2D).Lang, (*canvas.Context2D).SetLang)

	// State.
	cl.Method("save", 0, func(c *Call) js.Value { cx(c).Save(); return js.Undefined })
	cl.Method("restore", 0, func(c *Call) js.Value { cx(c).Restore(); return js.Undefined })
	cl.Method("reset", 0, func(c *Call) js.Value {
		s := hs(c)
		s.ctx.Reset()
		s.markDirty()
		return js.Undefined
	})
	cl.Method("isContextLost", 0, func(c *Call) js.Value { return Bool(cx(c).IsContextLost()) })
	cl.Method("getContextAttributes", 0, func(c *Call) js.Value {
		o := cx(c).ContextAttributes()
		cs := o.ColorSpace
		if cs == "" {
			cs = "srgb"
		}
		return w.PlainObject("alpha", o.Alpha, "colorSpace", cs, "desynchronized", o.Desynchronized,
			"willReadFrequently", o.WillReadFrequently).Value()
	})

	// Transformations.
	cl.Method("scale", 2, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(2)
		ctx.Scale(c.Num(0), c.Num(1))
		return js.Undefined
	})
	cl.Method("rotate", 1, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(1)
		ctx.Rotate(c.Num(0))
		return js.Undefined
	})
	cl.Method("translate", 2, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(2)
		ctx.Translate(c.Num(0), c.Num(1))
		return js.Undefined
	})
	cl.Method("transform", 6, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(6)
		ctx.Transform(c.Num(0), c.Num(1), c.Num(2), c.Num(3), c.Num(4), c.Num(5))
		return js.Undefined
	})
	cl.Method("setTransform", 0, func(c *Call) js.Value {
		ctx := cx(c)
		switch n := len(c.Args); {
		case n >= 6:
			ctx.SetTransform(c.Num(0), c.Num(1), c.Num(2), c.Num(3), c.Num(4), c.Num(5))
		case n <= 1:
			ctx.SetTransformMatrix(c.matrix2DInit(0))
		default:
			c.TypeError("Valid arities are: [0, 1, 6], but %d arguments provided.", n)
		}
		return js.Undefined
	})
	cl.Method("getTransform", 0, func(c *Call) js.Value { return w.newDOMMatrix(cx(c).GetTransform()) })
	cl.Method("resetTransform", 0, func(c *Call) js.Value { cx(c).ResetTransform(); return js.Undefined })

	// Gradients and patterns.
	cl.Method("createLinearGradient", 4, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(4)
		x0, y0, x1, y1 := c.Finite(0), c.Finite(1), c.Finite(2), c.Finite(3)
		g, err := ctx.CreateLinearGradient(x0, y0, x1, y1)
		c.Check(err)
		return w.newGradient(g)
	})
	cl.Method("createRadialGradient", 6, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(6)
		x0, y0, r0, x1, y1, r1 := c.Finite(0), c.Finite(1), c.Finite(2), c.Finite(3), c.Finite(4), c.Finite(5)
		if r0 < 0 {
			c.DOMError("IndexSizeError", "The r0 provided is less than 0.")
		}
		if r1 < 0 {
			c.DOMError("IndexSizeError", "The r1 provided is less than 0.")
		}
		g, err := ctx.CreateRadialGradient(x0, y0, r0, x1, y1, r1)
		c.Check(err)
		return w.newGradient(g)
	})
	cl.Method("createConicGradient", 3, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(3)
		a, x, y := c.Finite(0), c.Finite(1), c.Finite(2)
		g, err := ctx.CreateConicGradient(a, x, y)
		c.Check(err)
		return w.newGradient(g)
	})
	cl.Method("createPattern", 2, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(2)
		src := w.imageSource(c, 0)
		rep := ""
		if !c.Arg(1).IsNull() {
			rep = c.Str(1)
		}
		if src.img == nil {
			return js.Null
		}
		p, err := ctx.CreatePattern(src.img, rep)
		c.Check(err)
		if p == nil {
			return js.Null
		}
		return w.rt.NewHostObject(w.classes["CanvasPattern"].JS, &patternHost{p: p, clean: src.clean}).Value()
	})

	// Rectangles.
	rect := func(name string, fn func(ctx *canvas.Context2D, x, y, ww, hh float64)) {
		cl.Method(name, 4, func(c *Call) js.Value {
			s := hs(c)
			c.Need(4)
			fn(s.ctx, c.Num(0), c.Num(1), c.Num(2), c.Num(3))
			s.markDirty()
			return js.Undefined
		})
	}
	rect("clearRect", (*canvas.Context2D).ClearRect)
	rect("fillRect", (*canvas.Context2D).FillRect)
	rect("strokeRect", (*canvas.Context2D).StrokeRect)

	// Paths.
	cl.Method("beginPath", 0, func(c *Call) js.Value { cx(c).BeginPath(); return js.Undefined })
	cl.Method("fill", 0, func(c *Call) js.Value {
		s := hs(c)
		if p, ok := ArgHost[*path2DHost](c, 0); ok {
			s.ctx.FillPath(p.p, c.fillRule(1))
		} else {
			s.ctx.Fill(c.fillRule(0))
		}
		s.markDirty()
		return js.Undefined
	})
	cl.Method("stroke", 0, func(c *Call) js.Value {
		s := hs(c)
		if p, ok := ArgHost[*path2DHost](c, 0); ok {
			s.ctx.StrokePath(p.p)
		} else if c.Has(0) {
			c.TypeError("parameter 1 is not of type 'Path2D'.")
		} else {
			s.ctx.Stroke()
		}
		s.markDirty()
		return js.Undefined
	})
	cl.Method("clip", 0, func(c *Call) js.Value {
		ctx := cx(c)
		if p, ok := ArgHost[*path2DHost](c, 0); ok {
			ctx.ClipPath(p.p, c.fillRule(1))
		} else {
			ctx.Clip(c.fillRule(0))
		}
		return js.Undefined
	})
	cl.Method("isPointInPath", 2, func(c *Call) js.Value {
		ctx := cx(c)
		if p, ok := ArgHost[*path2DHost](c, 0); ok {
			c.Need(3)
			x, y := c.Num(1), c.Num(2)
			return Bool(ctx.IsPointInPath2D(p.p, x, y, c.fillRule(3)))
		}
		c.Need(2)
		x, y := c.Num(0), c.Num(1)
		return Bool(ctx.IsPointInPath(x, y, c.fillRule(2)))
	})
	cl.Method("isPointInStroke", 2, func(c *Call) js.Value {
		ctx := cx(c)
		if p, ok := ArgHost[*path2DHost](c, 0); ok {
			c.Need(3)
			return Bool(ctx.IsPointInStroke2D(p.p, c.Num(1), c.Num(2)))
		}
		c.Need(2)
		return Bool(ctx.IsPointInStroke(c.Num(0), c.Num(1)))
	})
	if !offscreen {
		cl.Method("drawFocusIfNeeded", 1, func(c *Call) js.Value {
			s := hs(c)
			var path *canvas.Path2D
			ei := 0
			if p, ok := ArgHost[*path2DHost](c, 0); ok {
				path, ei = p.p, 1
			}
			c.Need(ei + 1)
			el := c.ElementArg(ei)
			if s.node == nil || el.OwnerDocument == nil || el.OwnerDocument.Focused() != el || !s.node.IsInclusiveAncestorOf(el) {
				return js.Undefined
			}
			s.ctx.DrawFocusIfNeeded(true, path)
			s.markDirty()
			return js.Undefined
		})
	}
	installPathMethods(cl, func(c *Call) pathAPI { return cx(c) })

	// Text.
	text := func(name string, fn func(ctx *canvas.Context2D, s string, x, y float64, mw ...float64)) {
		cl.Method(name, 3, func(c *Call) js.Value {
			s := hs(c)
			c.Need(3)
			str, x, y := c.Str(0), c.Num(1), c.Num(2)
			if c.Has(3) {
				fn(s.ctx, str, x, y, c.Num(3))
			} else {
				fn(s.ctx, str, x, y)
			}
			s.markDirty()
			return js.Undefined
		})
	}
	text("fillText", (*canvas.Context2D).FillText)
	text("strokeText", (*canvas.Context2D).StrokeText)
	cl.Method("measureText", 1, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(1)
		m := ctx.MeasureText(c.Str(0))
		return w.rt.NewHostObject(w.classes["TextMetrics"].JS, &textMetricsHost{m: m}).Value()
	})

	// Line dashes.
	cl.Method("setLineDash", 1, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(1)
		var segs []float64
		c.iterate(c.Arg(0), 1<<17, func(x js.Value) { segs = append(segs, w.toNum(x)) })
		ctx.SetLineDash(segs)
		return js.Undefined
	})
	cl.Method("getLineDash", 0, func(c *Call) js.Value {
		d := cx(c).GetLineDash()
		vals := make([]js.Value, len(d))
		for i, f := range d {
			vals[i] = Num(f)
		}
		return w.NewArray(vals...)
	})

	// Images.
	cl.Method("drawImage", 3, func(c *Call) js.Value {
		s := hs(c)
		n := len(c.Args)
		if n != 3 && n != 5 && n != 9 {
			if n < 3 {
				c.Need(3)
			}
			c.TypeError("Valid arities are: [3, 5, 9], but %d arguments provided.", n)
		}
		src := w.imageSource(c, 0)
		a := make([]float64, n-1)
		for i := range a {
			a[i] = c.Num(i + 1)
		}
		if src.img == nil {
			return js.Undefined
		}
		var err error
		switch n {
		case 3:
			err = s.ctx.DrawImageAt(src.img, a[0], a[1])
		case 5:
			err = s.ctx.DrawImageScaled(src.img, a[0], a[1], a[2], a[3])
		default:
			err = s.ctx.DrawImage(src.img, a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7])
		}
		c.Check(err)
		if !src.clean {
			s.ctx.Taint()
		}
		s.markDirty()
		return js.Undefined
	})
	cl.Method("createImageData", 1, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(1)
		if h, ok := ArgHost[*imageDataHost](c, 0); ok {
			sw, sh := int64(h.w), int64(h.h)
			if sw <= 0 || sh <= 0 {
				c.DOMError("IndexSizeError", "The source width or height is 0.")
			}
			if sw > canvas.MaxPixels || sh > canvas.MaxPixels || sw*sh > canvas.MaxPixels {
				c.RangeError("Out of memory at ImageData creation.")
			}
			ch, ok := w.chargeImageDataPixels(sw * sh)
			if !ok {
				c.RangeError("Out of memory at ImageData creation.")
			}
			id, err := ctx.CreateImageDataFrom(&canvas.ImageData{Width: h.w, Height: h.h, ColorSpace: h.cs})
			if err != nil {
				ch.release()
				c.Check(err)
			}
			id.ColorSpace = h.cs
			return w.newImageDataCharged(id, ch)
		}
		if len(c.Args) < 2 {
			c.TypeError("parameter 1 is not of type 'ImageData'.")
		}
		sw := int(c.enforceRange(c.Arg(0), math.MinInt32, math.MaxInt32, "long"))
		sh := int(c.enforceRange(c.Arg(1), math.MinInt32, math.MaxInt32, "long"))
		cs := c.imageDataSettings(2, ctx.ContextAttributes().ColorSpace)
		if sw == 0 || sh == 0 {
			c.DOMError("IndexSizeError", "The source width or height is 0.")
		}
		aw, ah := int64(sw), int64(sh)
		if aw < 0 {
			aw = -aw
		}
		if ah < 0 {
			ah = -ah
		}
		if aw > canvas.MaxPixels || ah > canvas.MaxPixels || aw*ah > canvas.MaxPixels {
			c.RangeError("Out of memory at ImageData creation.")
		}
		ch, ok := w.chargeImageDataPixels(aw * ah)
		if !ok {
			c.RangeError("Out of memory at ImageData creation.")
		}
		id, err := ctx.CreateImageData(sw, sh)
		if err != nil {
			ch.release()
			c.Check(err)
		}
		id.ColorSpace = cs
		return w.newImageDataCharged(id, ch)
	})
	cl.Method("getImageData", 4, func(c *Call) js.Value {
		ctx := cx(c)
		c.Need(4)
		var v [4]int
		for i := range v {
			v[i] = int(c.enforceRange(c.Arg(i), math.MinInt32, math.MaxInt32, "long"))
		}
		cs := c.imageDataSettings(4, ctx.ContextAttributes().ColorSpace)
		if v[2] == 0 || v[3] == 0 {
			c.DOMError("IndexSizeError", "The source width or height is 0.")
		}
		if !ctx.OriginClean() {
			c.DOMError("SecurityError", "The canvas has been tainted by cross-origin data.")
		}
		aw, ah := int64(v[2]), int64(v[3])
		if aw < 0 {
			aw = -aw
		}
		if ah < 0 {
			ah = -ah
		}
		if aw > canvas.MaxPixels || ah > canvas.MaxPixels || aw*ah > canvas.MaxPixels {
			c.RangeError("Out of memory at ImageData creation.")
		}
		ch, ok := w.chargeImageDataPixels(aw * ah)
		if !ok {
			c.RangeError("Out of memory at ImageData creation.")
		}
		id, err := ctx.GetImageData(v[0], v[1], v[2], v[3])
		if err != nil {
			ch.release()
			c.Check(err)
		}
		id.ColorSpace = cs
		return w.newImageDataCharged(id, ch)
	})
	cl.Method("putImageData", 3, func(c *Call) js.Value {
		s := hs(c)
		n := len(c.Args)
		if n < 3 {
			c.Need(3)
		}
		h, ok := ArgHost[*imageDataHost](c, 0)
		if !ok {
			c.TypeError("parameter 1 is not of type 'ImageData'.")
		}
		if n != 3 && n < 7 {
			c.TypeError("Valid arities are: [3, 7], but %d arguments provided.", n)
		}
		m := 3
		if n >= 7 {
			m = 7
		}
		var v [7]int
		for i := 1; i < m; i++ {
			v[i] = int(c.enforceRange(c.Arg(i), math.MinInt32, math.MaxInt32, "long"))
		}
		id := w.imageDataGo(c, h)
		var err error
		if m == 3 {
			err = s.ctx.PutImageData(id, v[1], v[2])
		} else {
			err = s.ctx.PutImageDataDirty(id, v[1], v[2], v[3], v[4], v[5], v[6])
		}
		c.Check(err)
		s.markDirty()
		return js.Undefined
	})
}

// negativeRadius throws Blink's IndexSizeError for a negative radius
// argument of arc, arcTo or ellipse, which names the value.
func negativeRadius(c *Call, what string, r float64) {
	if r < 0 {
		c.DOMError("IndexSizeError", "The "+what+" provided ("+c.W.toStr(Num(r))+") is negative.")
	}
}
