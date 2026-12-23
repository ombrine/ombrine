package webapi

// SVG DOM transform and geometry types (SVG 2 §8.6, §4.5): SVGTransform,
// SVGTransformList, SVGAnimatedTransformList (SVGGraphicsElement.transform,
// SVGGradientElement.gradientTransform, SVGPatternElement.patternTransform),
// SVGNumber and SVGLength for SVGSVGElement.createSVGNumber/createSVGLength.
//
// The content attribute stays the source of truth (the renderer reads it):
// a list caches the parsed items together with the attribute value it was
// parsed from, re-parses lazily when the attribute changed behind its back
// (setAttribute, removeAttribute), and writes the serialized list back to
// the attribute after every mutation made through the API. Items of a list
// that was re-parsed are detached (they keep their values), as in Chromium,
// where setting the attribute replaces the list's items.

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"browser/dom"
	"browser/internal/geom"
	"browser/js"
)

// SVGTransform.type values (SVG_TRANSFORM_*).
const (
	svgTransformUnknown = iota
	svgTransformMatrix
	svgTransformTranslate
	svgTransformScale
	svgTransformRotate
	svgTransformSkewX
	svgTransformSkewY
)

// maxSVGTransformItems bounds a parsed transform list (the renderer rejects
// longer ones too); maxSVGTransformListMut bounds lists grown through the
// API (every mutation re-serializes the whole list).
const (
	maxSVGTransformItems   = 10000
	maxSVGTransformListMut = 4096
)

// svgTransform is the host of an SVGTransform. Its matrix lives in mat,
// which is also the host of the live SVGMatrix returned by .matrix.
type svgTransform struct {
	typ      int
	mat      *matrixHost
	angle    float64
	cx, cy   float64           // rotation center (rotate only)
	list     *svgTransformList // owning list; nil when detached
	obj      *js.Object        // wrapper cache
	matObj   *js.Object        // .matrix wrapper cache
	readOnly bool              // item of an animVal list
}

func newSVGTransform(typ int, m geom.Matrix) *svgTransform {
	t := &svgTransform{typ: typ, mat: &matrixHost{m: m, is2D: true}}
	t.mat.owner = t
	return t
}

// clone returns a detached copy of t.
func (t *svgTransform) clone() *svgTransform {
	c := newSVGTransform(t.typ, t.mat.m)
	c.angle, c.cx, c.cy = t.angle, t.cx, t.cy
	return c
}

func (t *svgTransform) setTranslate(tx, ty float64) {
	t.typ, t.angle, t.cx, t.cy = svgTransformTranslate, 0, 0, 0
	t.mat.m = geom.Translate(tx, ty)
}

func (t *svgTransform) setScale(sx, sy float64) {
	t.typ, t.angle, t.cx, t.cy = svgTransformScale, 0, 0, 0
	t.mat.m = geom.Scale(sx, sy)
}

func (t *svgTransform) setRotate(a, cx, cy float64) {
	t.typ, t.angle, t.cx, t.cy = svgTransformRotate, a, cx, cy
	t.mat.m = geom.Translate(cx, cy).Mul(geom.Rotate(a * math.Pi / 180)).Mul(geom.Translate(-cx, -cy))
}

func (t *svgTransform) setSkew(typ int, a float64) {
	t.typ, t.angle, t.cx, t.cy = typ, a, 0, 0
	tn := math.Tan(a * math.Pi / 180)
	if typ == svgTransformSkewX {
		t.mat.m = geom.Matrix{A: 1, C: tn, D: 1}
	} else {
		t.mat.m = geom.Matrix{A: 1, B: tn, D: 1}
	}
}

func (t *svgTransform) setMatrix(m geom.Matrix) {
	t.typ, t.angle, t.cx, t.cy = svgTransformMatrix, 0, 0, 0
	t.mat.m = m
}

// String serializes t like Chromium (SVGTransform::ValueAsString).
func (t *svgTransform) String() string {
	m := t.mat.m
	var name string
	var args []float64
	switch t.typ {
	case svgTransformMatrix:
		name, args = "matrix", []float64{m.A, m.B, m.C, m.D, m.E, m.F}
	case svgTransformTranslate:
		name, args = "translate", []float64{m.E, m.F}
	case svgTransformScale:
		name, args = "scale", []float64{m.A, m.D}
	case svgTransformRotate:
		name, args = "rotate", []float64{t.angle}
		if t.cx != 0 || t.cy != 0 {
			args = append(args, t.cx, t.cy)
		}
	case svgTransformSkewX:
		name, args = "skewX", []float64{t.angle}
	case svgTransformSkewY:
		name, args = "skewY", []float64{t.angle}
	default:
		return ""
	}
	var b strings.Builder
	b.WriteString(name)
	b.WriteByte('(')
	for i, a := range args {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(svgNumberString(a))
	}
	b.WriteByte(')')
	return b.String()
}

// svgNumberString formats f with 6 significant digits, like
// WTF::String::Number(double) used by Blink's SVG serializers
// (double-conversion ToPrecision, trailing fraction zeros trimmed in the
// fixed form: 0.1, 123.457, 1.00000e+7).
func svgNumberString(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return formatJSNumber(f)
	}
	if f == 0 {
		return "0"
	}
	e := strconv.FormatFloat(f, 'e', 5, 64) // d.ddddde±XX
	mant, exps, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(exps)
	if exp < -6 || exp >= 6 {
		// Blink keeps the zero padding of the mantissa in this form.
		sign := "+"
		if exp < 0 {
			sign, exp = "-", -exp
		}
		return mant + "e" + sign + strconv.Itoa(exp)
	}
	prec := 5 - exp
	if prec < 0 {
		prec = 0
	}
	return trimFracZeros(strconv.FormatFloat(f, 'f', prec, 64))
}

func trimFracZeros(s string) string {
	if strings.IndexByte(s, '.') < 0 {
		return s
	}
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

// svgTransformList is the host of an SVGTransformList.
type svgTransformList struct {
	node   *dom.Node
	attr   string
	anim   bool // animVal: read-only, follows the animated value
	items  []*svgTransform
	synced string // attribute value the items reflect
	has    bool   // attribute presence at the last sync
	valid  bool   // items reflect (synced, has)
	obj    *js.Object
}

// sync re-parses the attribute when it changed since the last sync.
func (l *svgTransformList) sync(w *Window) {
	v, has := l.node.GetAttribute(l.attr)
	if l.anim {
		v = w.smilAnimVal(l.node, l.attr, v)
	}
	if l.valid && has == l.has && v == l.synced {
		return
	}
	l.detachAll()
	l.items = parseSVGTransformList(v)
	for _, t := range l.items {
		t.list = l
		t.readOnly = l.anim
	}
	l.synced, l.has, l.valid = v, has, true
}

func (l *svgTransformList) detachAll() {
	for _, t := range l.items {
		t.list = nil
	}
	l.items = nil
}

// commit writes the serialized list to the content attribute.
func (l *svgTransformList) commit() {
	var b strings.Builder
	for i, t := range l.items {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(t.String())
	}
	s := b.String()
	l.synced, l.has, l.valid = s, true, true
	l.node.SetAttribute(l.attr, s)
}

// parseSVGTransformList parses the SVG transform attribute grammar into
// typed items. Any syntax error yields an empty list, as in Chromium (and
// the renderer, which then ignores the attribute).
func parseSVGTransformList(s string) []*svgTransform {
	p := svgScanner{s: s}
	var out []*svgTransform
	delim := false
	for {
		p.skipWsp()
		if p.eof() {
			break
		}
		delim = false
		if len(out) >= maxSVGTransformItems {
			return nil
		}
		start := p.i
		for !p.eof() && (p.peek() >= 'a' && p.peek() <= 'z' || p.peek() >= 'A' && p.peek() <= 'Z') {
			p.i++
		}
		name := s[start:p.i]
		p.skipWsp()
		if p.eof() || p.peek() != '(' {
			return nil
		}
		p.i++
		var args [6]float64
		na := 0
		p.skipWsp()
		for !p.eof() && p.peek() != ')' {
			if na == 6 {
				return nil
			}
			v, ok := p.number()
			if !ok {
				return nil
			}
			args[na] = v
			na++
			if p.skipCommaWsp() && !p.eof() && p.peek() == ')' {
				return nil // trailing comma inside the argument list
			}
		}
		if p.eof() {
			return nil
		}
		p.i++ // ')'
		var t *svgTransform
		switch {
		case name == "matrix" && na == 6:
			t = newSVGTransform(svgTransformMatrix, geom.Matrix{A: args[0], B: args[1], C: args[2], D: args[3], E: args[4], F: args[5]})
		case name == "translate" && (na == 1 || na == 2):
			t = newSVGTransform(svgTransformUnknown, geom.Identity)
			t.setTranslate(args[0], args[1])
		case name == "scale" && (na == 1 || na == 2):
			if na == 1 {
				args[1] = args[0]
			}
			t = newSVGTransform(svgTransformUnknown, geom.Identity)
			t.setScale(args[0], args[1])
		case name == "rotate" && (na == 1 || na == 3):
			t = newSVGTransform(svgTransformUnknown, geom.Identity)
			t.setRotate(args[0], args[1], args[2])
		case name == "skewX" && na == 1:
			t = newSVGTransform(svgTransformUnknown, geom.Identity)
			t.setSkew(svgTransformSkewX, args[0])
		case name == "skewY" && na == 1:
			t = newSVGTransform(svgTransformUnknown, geom.Identity)
			t.setSkew(svgTransformSkewY, args[0])
		default:
			return nil
		}
		out = append(out, t)
		p.skipWsp()
		if !p.eof() && p.peek() == ',' {
			p.i++
			delim = true
		}
	}
	if delim {
		return nil // trailing comma after the last function
	}
	return out
}

// svgScanner tokenizes SVG number lists (SVG 2 §4.2 grammar).
type svgScanner struct {
	s string
	i int
}

func (p *svgScanner) eof() bool  { return p.i >= len(p.s) }
func (p *svgScanner) peek() byte { return p.s[p.i] }

func (p *svgScanner) skipWsp() {
	for !p.eof() {
		switch p.peek() {
		case ' ', '\t', '\n', '\r', '\f':
			p.i++
		default:
			return
		}
	}
}

// skipCommaWsp skips wsp* ","? wsp*, reporting whether a comma was seen.
func (p *svgScanner) skipCommaWsp() bool {
	p.skipWsp()
	if !p.eof() && p.peek() == ',' {
		p.i++
		p.skipWsp()
		return true
	}
	return false
}

func (p *svgScanner) number() (float64, bool) {
	start := p.i
	if !p.eof() && (p.peek() == '+' || p.peek() == '-') {
		p.i++
	}
	digits := 0
	for !p.eof() && p.peek() >= '0' && p.peek() <= '9' {
		p.i++
		digits++
	}
	if !p.eof() && p.peek() == '.' {
		p.i++
		for !p.eof() && p.peek() >= '0' && p.peek() <= '9' {
			p.i++
			digits++
		}
	}
	if digits == 0 {
		return 0, false
	}
	if !p.eof() && (p.peek() == 'e' || p.peek() == 'E') {
		j := p.i + 1
		if j < len(p.s) && (p.s[j] == '+' || p.s[j] == '-') {
			j++
		}
		if j < len(p.s) && p.s[j] >= '0' && p.s[j] <= '9' {
			for j < len(p.s) && p.s[j] >= '0' && p.s[j] <= '9' {
				j++
			}
			p.i = j
		}
	}
	f, err := strconv.ParseFloat(p.s[start:p.i], 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0, false
	}
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

// svgTLCache holds an element's SVGAnimatedTransformList for one attribute.
type svgTLCache struct {
	w          *Window
	obj        *js.Object
	base, anim *svgTransformList
}

// animatedTransformList returns n's SVGAnimatedTransformList for attr
// (the same object on every call).
func (w *Window) animatedTransformList(n *dom.Node, attr string) js.Value {
	key := "webapi.svgtl." + attr
	if c, _ := n.UserData(key).(*svgTLCache); c != nil && c.w == w {
		return c.obj.Value()
	}
	c := &svgTLCache{w: w,
		base: &svgTransformList{node: n, attr: attr},
		anim: &svgTransformList{node: n, attr: attr, anim: true}}
	c.obj = w.rt.NewHostObject(w.classes["SVGAnimatedTransformList"].JS, c)
	n.SetUserData(key, c)
	return c.obj.Value()
}

func (w *Window) wrapTransformList(l *svgTransformList) js.Value {
	if l.obj == nil {
		h := &ListHooks{
			Length: func() int { l.sync(w); return len(l.items) },
			Item: func(i int) js.Value {
				if i < 0 || i >= len(l.items) {
					return js.Undefined
				}
				return w.wrapTransform(l.items[i])
			},
			SetIndex: func(i int, v js.Value) error {
				return w.transformListSetIndex(l, i, v)
			},
		}
		l.obj = w.NewList(w.classes["SVGTransformList"], l, h)
	}
	return l.obj.Value()
}

func (w *Window) wrapTransform(t *svgTransform) js.Value {
	if t.obj == nil {
		t.obj = w.rt.NewHostObject(w.classes["SVGTransform"].JS, t)
	}
	return t.obj.Value()
}

// mutateTransform runs fn on t and reflects the change into t's list.
func (w *Window) mutateTransform(c *Call, t *svgTransform, fn func()) {
	if t.readOnly {
		c.DOMError("NoModificationAllowedError", "The object is read-only.")
	}
	if t.list != nil {
		t.list.sync(w) // may detach t when the attribute changed
	}
	fn()
	if t.list != nil {
		t.list.commit()
	}
}

// matrixWrite applies fn to h's matrix; for the matrix of an SVGTransform
// this turns the transform into an SVG_TRANSFORM_MATRIX and updates its list.
func (w *Window) matrixWrite(c *Call, h *matrixHost, fn func(m *geom.Matrix)) {
	t := h.owner
	if t == nil {
		fn(&h.m)
		return
	}
	w.mutateTransform(c, t, func() {
		m := t.mat.m
		fn(&m)
		t.setMatrix(m)
	})
}

// matrixArg converts a DOMMatrix2DInit / SVGMatrix argument.
func (w *Window) matrixArg(c *Call, i int) geom.Matrix {
	if h, ok := ArgHost[*matrixHost](c, i); ok {
		return h.m
	}
	a := c.Arg(i)
	if !a.IsNullish() && !a.IsObject() {
		c.TypeError("parameter %d is not of type 'DOMMatrix2DInit'.", i+1)
	}
	m := geom.Identity
	o := a.Object()
	if o == nil {
		return m
	}
	get := func(k1, k2 string, def float64) float64 {
		v := c.Get(o, k1)
		if v.IsUndefined() {
			v = c.Get(o, k2)
		}
		if v.IsUndefined() {
			return def
		}
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("The provided double value is non-finite.")
		}
		return f
	}
	m.A, m.B = get("a", "m11", 1), get("b", "m12", 0)
	m.C, m.D = get("c", "m21", 0), get("d", "m22", 1)
	m.E, m.F = get("e", "m41", 0), get("f", "m42", 0)
	return m
}

// transformArg returns argument i as an SVGTransform (TypeError otherwise).
func transformArg(c *Call, i int, what string) *svgTransform {
	t, ok := ArgHost[*svgTransform](c, i)
	if !ok {
		c.TypeError("Failed to execute '%s' on 'SVGTransformList': parameter %d is not of type 'SVGTransform'.", what, i+1)
	}
	return t
}

// adopt prepares newItem for insertion into l: an item that is already in
// a list (or read-only) is copied (SVG 2 §4.5.4.2).
func adoptTransform(t *svgTransform) *svgTransform {
	if t.list != nil || t.readOnly {
		return t.clone()
	}
	return t
}

func (w *Window) transformListWritable(c *Call, l *svgTransformList) {
	if l.anim {
		c.DOMError("NoModificationAllowedError", "The object is read-only.")
	}
	l.sync(w)
}

func (w *Window) transformListSetIndex(l *svgTransformList, i int, v js.Value) error {
	if l.anim {
		return &dom.DOMException{Name: "NoModificationAllowedError", Message: "The object is read-only."}
	}
	t, ok := ArgHostValue[*svgTransform](v)
	if !ok {
		return w.toJSError(TypeErr("Failed to set an indexed property on 'SVGTransformList': parameter 2 is not of type 'SVGTransform'."))
	}
	l.sync(w)
	if i < 0 || i >= len(l.items) {
		return w.toJSError(&dom.DOMException{Name: "IndexSizeError", Message: "The index provided is out of range."})
	}
	t = adoptTransform(t)
	l.items[i].list = nil
	l.items[i] = t
	t.list = l
	l.commit()
	return nil
}

func (w *Window) installSVGTransform() {
	tc := w.DefineClass("SVGTransform", "", nil, 0)
	for i, n := range []string{"UNKNOWN", "MATRIX", "TRANSLATE", "SCALE", "ROTATE", "SKEWX", "SKEWY"} {
		tc.Const("SVG_TRANSFORM_"+n, float64(i))
	}
	th := func(c *Call) *svgTransform { return HostAs[*svgTransform](c) }
	tc.Getter("type", func(c *Call) js.Value {
		t := th(c)
		if t.list != nil {
			t.list.sync(w)
		}
		return Int(t.typ)
	})
	tc.Getter("angle", func(c *Call) js.Value { return idlFloat(th(c).angle) })
	tc.Getter("matrix", func(c *Call) js.Value {
		t := th(c)
		if t.matObj == nil {
			t.matObj = w.rt.NewHostObject(w.classes["DOMMatrix"].JS, t.mat)
		}
		return t.matObj.Value()
	})
	tc.Method("setMatrix", 1, func(c *Call) js.Value {
		t := th(c)
		c.Need(1)
		m := w.matrixArg(c, 0)
		w.mutateTransform(c, t, func() { t.setMatrix(m) })
		return js.Undefined
	})
	tc.Method("setTranslate", 2, func(c *Call) js.Value {
		t := th(c)
		c.Need(2)
		x, y := webidlFloat(c, 0), webidlFloat(c, 1)
		w.mutateTransform(c, t, func() { t.setTranslate(x, y) })
		return js.Undefined
	})
	tc.Method("setScale", 2, func(c *Call) js.Value {
		t := th(c)
		c.Need(2)
		x, y := webidlFloat(c, 0), webidlFloat(c, 1)
		w.mutateTransform(c, t, func() { t.setScale(x, y) })
		return js.Undefined
	})
	tc.Method("setRotate", 3, func(c *Call) js.Value {
		t := th(c)
		c.Need(3)
		a, x, y := webidlFloat(c, 0), webidlFloat(c, 1), webidlFloat(c, 2)
		w.mutateTransform(c, t, func() { t.setRotate(a, x, y) })
		return js.Undefined
	})
	tc.Method("setSkewX", 1, func(c *Call) js.Value {
		t := th(c)
		c.Need(1)
		a := webidlFloat(c, 0)
		w.mutateTransform(c, t, func() { t.setSkew(svgTransformSkewX, a) })
		return js.Undefined
	})
	tc.Method("setSkewY", 1, func(c *Call) js.Value {
		t := th(c)
		c.Need(1)
		a := webidlFloat(c, 0)
		w.mutateTransform(c, t, func() { t.setSkew(svgTransformSkewY, a) })
		return js.Undefined
	})

	lc := w.DefineClass("SVGTransformList", "", nil, 0)
	lh := func(c *Call) *svgTransformList {
		l := HostAs[*svgTransformList](c)
		l.sync(w)
		return l
	}
	count := func(c *Call) js.Value { return Int(len(lh(c).items)) }
	lc.Getter("length", count)
	lc.Getter("numberOfItems", count)
	index := func(c *Call, idx, n int) int {
		if idx >= n {
			c.DOMError("IndexSizeError", "The index provided ("+strconv.Itoa(idx)+") is greater than or equal to the maximum bound ("+strconv.Itoa(n)+").")
		}
		return idx
	}
	grow := func(c *Call, l *svgTransformList) {
		if len(l.items) >= maxSVGTransformListMut {
			c.DOMError("QuotaExceededError", "The transform list is too long.")
		}
	}
	lc.Method("clear", 0, func(c *Call) js.Value {
		l := HostAs[*svgTransformList](c)
		w.transformListWritable(c, l)
		l.detachAll()
		l.commit()
		return js.Undefined
	})
	lc.Method("initialize", 1, func(c *Call) js.Value {
		l := HostAs[*svgTransformList](c)
		c.Need(1)
		t := transformArg(c, 0, "initialize")
		w.transformListWritable(c, l)
		t = adoptTransform(t)
		l.detachAll()
		l.items = []*svgTransform{t}
		t.list = l
		l.commit()
		return w.wrapTransform(t)
	})
	lc.Method("getItem", 1, func(c *Call) js.Value {
		l := HostAs[*svgTransformList](c)
		c.Need(1)
		idx := int(c.ULong(0))
		l.sync(w)
		return w.wrapTransform(l.items[index(c, idx, len(l.items))])
	})
	lc.Method("insertItemBefore", 2, func(c *Call) js.Value {
		l := HostAs[*svgTransformList](c)
		c.Need(2)
		t := transformArg(c, 0, "insertItemBefore")
		idx := int(c.ULong(1))
		w.transformListWritable(c, l)
		grow(c, l)
		t = adoptTransform(t)
		if idx > len(l.items) {
			idx = len(l.items)
		}
		l.items = append(l.items, nil)
		copy(l.items[idx+1:], l.items[idx:])
		l.items[idx] = t
		t.list = l
		l.commit()
		return w.wrapTransform(t)
	})
	lc.Method("replaceItem", 2, func(c *Call) js.Value {
		l := HostAs[*svgTransformList](c)
		c.Need(2)
		t := transformArg(c, 0, "replaceItem")
		idx := int(c.ULong(1))
		w.transformListWritable(c, l)
		idx = index(c, idx, len(l.items))
		t = adoptTransform(t)
		l.items[idx].list = nil
		l.items[idx] = t
		t.list = l
		l.commit()
		return w.wrapTransform(t)
	})
	lc.Method("removeItem", 1, func(c *Call) js.Value {
		l := HostAs[*svgTransformList](c)
		c.Need(1)
		idx := int(c.ULong(0))
		w.transformListWritable(c, l)
		idx = index(c, idx, len(l.items))
		t := l.items[idx]
		l.items = slices.Delete(l.items, idx, idx+1)
		t.list = nil
		l.commit()
		return w.wrapTransform(t)
	})
	lc.Method("appendItem", 1, func(c *Call) js.Value {
		l := HostAs[*svgTransformList](c)
		c.Need(1)
		t := transformArg(c, 0, "appendItem")
		w.transformListWritable(c, l)
		grow(c, l)
		t = adoptTransform(t)
		l.items = append(l.items, t)
		t.list = l
		l.commit()
		return w.wrapTransform(t)
	})
	lc.Method("createSVGTransformFromMatrix", 1, func(c *Call) js.Value {
		HostAs[*svgTransformList](c)
		c.Need(1)
		return w.wrapTransform(newSVGTransform(svgTransformMatrix, w.matrixArg(c, 0)))
	})
	lc.Method("consolidate", 0, func(c *Call) js.Value {
		l := HostAs[*svgTransformList](c)
		w.transformListWritable(c, l)
		if len(l.items) == 0 {
			return js.Null
		}
		m := geom.Identity
		for _, t := range l.items {
			m = m.Mul(t.mat.m)
		}
		t := newSVGTransform(svgTransformMatrix, m)
		l.detachAll()
		l.items = []*svgTransform{t}
		t.list = l
		l.commit()
		return w.wrapTransform(t)
	})
	w.copyArrayMethods(lc)

	ac := w.DefineClass("SVGAnimatedTransformList", "", nil, 0)
	ah := func(c *Call) *svgTLCache { return HostAs[*svgTLCache](c) }
	ac.Getter("baseVal", func(c *Call) js.Value { return w.wrapTransformList(ah(c).base) })
	ac.Getter("animVal", func(c *Call) js.Value { return w.wrapTransformList(ah(c).anim) })

	w.installSVGNumberLength()
}

// ---------------------------------------------------------------------------
// SVGNumber / SVGLength (detached objects from createSVGNumber/createSVGLength)

type svgNumber struct{ v float64 }

// svgLength is a detached SVGLength: value in the specified unit.
type svgLength struct {
	v    float64
	unit int
}

var svgLengthUnits = []string{"", "", "%", "em", "ex", "px", "cm", "mm", "in", "pt", "pc"}

// svgLengthPx returns the user units per specified unit (detached lengths
// resolve em/ex against the default 16px font and percentages to 0 like
// Chromium does without a context element).
func svgLengthPx(unit int) float64 {
	switch unit {
	case 1, 5:
		return 1
	case 3:
		return 16
	case 4:
		return 8
	case 6:
		return 96 / 2.54
	case 7:
		return 96 / 25.4
	case 8:
		return 96
	case 9:
		return 4.0 / 3
	case 10:
		return 16
	}
	return 0
}

func (w *Window) installSVGNumberLength() {
	nc := w.DefineClass("SVGNumber", "", nil, 0)
	nh := func(c *Call) *svgNumber { return HostAs[*svgNumber](c) }
	nc.Prop("value", func(c *Call) js.Value { return idlFloat(nh(c).v) }, func(c *Call, v js.Value) {
		h := nh(c)
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("The provided float value is non-finite.")
		}
		h.v = float64(float32(f))
	})

	lc := w.DefineClass("SVGLength", "", nil, 0)
	for i, n := range []string{"UNKNOWN", "NUMBER", "PERCENTAGE", "EMS", "EXS", "PX", "CM", "MM", "IN", "PT", "PC"} {
		lc.Const("SVG_LENGTHTYPE_"+n, float64(i))
	}
	lh := func(c *Call) *svgLength { return HostAs[*svgLength](c) }
	finite := func(c *Call, v js.Value) float64 {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("The provided float value is non-finite.")
		}
		return float64(float32(f))
	}
	lc.Getter("unitType", func(c *Call) js.Value { return Int(lh(c).unit) })
	lc.Prop("value", func(c *Call) js.Value {
		l := lh(c)
		return idlFloat(l.v * svgLengthPx(l.unit))
	}, func(c *Call, v js.Value) {
		l := lh(c)
		f := finite(c, v)
		if k := svgLengthPx(l.unit); k != 0 {
			l.v = f / k
		} else {
			l.v, l.unit = f, 1
		}
	})
	lc.Prop("valueInSpecifiedUnits", func(c *Call) js.Value { return idlFloat(lh(c).v) },
		func(c *Call, v js.Value) { lh(c).v = finite(c, v) })
	lc.Prop("valueAsString", func(c *Call) js.Value {
		l := lh(c)
		return Str(svgNumberString(l.v) + svgLengthUnits[l.unit])
	}, func(c *Call, v js.Value) {
		l := lh(c)
		s := strings.TrimSpace(w.toStr(v))
		p := svgScanner{s: s}
		f, ok := p.number()
		if ok {
			ok = false
			for u := 1; u < len(svgLengthUnits); u++ {
				if strings.EqualFold(s[p.i:], svgLengthUnits[u]) && (u != 1 || p.i == len(s)) {
					l.v, l.unit, ok = f, u, true
					break
				}
			}
		}
		if !ok {
			c.DOMError("SyntaxError", "The value provided ('"+s+"') is invalid.")
		}
	})
	lc.Method("newValueSpecifiedUnits", 2, func(c *Call) js.Value {
		l := lh(c)
		c.Need(2)
		u := int(uint16(c.Num(0)))
		f := webidlFloat(c, 1)
		if u < 1 || u >= len(svgLengthUnits) {
			c.DOMError("NotSupportedError", "Cannot set value with unknown or invalid units ("+strconv.Itoa(u)+").")
		}
		l.v, l.unit = f, u
		return js.Undefined
	})
	lc.Method("convertToSpecifiedUnits", 1, func(c *Call) js.Value {
		l := lh(c)
		c.Need(1)
		u := int(uint16(c.Num(0)))
		if u < 1 || u >= len(svgLengthUnits) {
			c.DOMError("NotSupportedError", "Cannot convert to unknown or invalid units ("+strconv.Itoa(u)+").")
		}
		px := l.v * svgLengthPx(l.unit)
		if k := svgLengthPx(u); k != 0 {
			l.v = px / k
		} else {
			l.v = 0
		}
		l.unit = u
		return js.Undefined
	})
}

// installSVGSVGFactories adds the SVGSVGElement create* factory methods.
func (w *Window) installSVGSVGFactories(ssvg *Class) {
	ssvg.Method("createSVGPoint", 0, func(c *Call) js.Value { return w.newDOMPoint(0, 0) })
	ssvg.Method("createSVGMatrix", 0, func(c *Call) js.Value { return w.newDOMMatrix(geom.Identity) })
	ssvg.Method("createSVGRect", 0, func(c *Call) js.Value { return w.newDOMRect(geom.Rect{}, false) })
	ssvg.Method("createSVGNumber", 0, func(c *Call) js.Value {
		return w.rt.NewHostObject(w.classes["SVGNumber"].JS, &svgNumber{}).Value()
	})
	ssvg.Method("createSVGLength", 0, func(c *Call) js.Value {
		return w.rt.NewHostObject(w.classes["SVGLength"].JS, &svgLength{unit: 1}).Value()
	})
	ssvg.Method("createSVGTransform", 0, func(c *Call) js.Value {
		return w.wrapTransform(newSVGTransform(svgTransformMatrix, geom.Identity))
	})
	ssvg.Method("createSVGTransformFromMatrix", 1, func(c *Call) js.Value {
		c.Need(1)
		return w.wrapTransform(newSVGTransform(svgTransformMatrix, w.matrixArg(c, 0)))
	})
}
