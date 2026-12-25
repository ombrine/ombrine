package pdfrender

import (
	"errors"
	"math"

	"browser/gfx"
	"browser/internal/geom"
	"browser/pdfread"
)

// paintSource is a fill or stroke colour: a solid colour or a pattern.
type paintSource struct {
	cs      colorSpace
	comps   []float64
	pattern pdfread.Object // pattern object when cs is a patternSpace
}

type gstate struct {
	ctm                     geom.Matrix
	fill, stroke            paintSource
	lineWidth               float64
	lineCap                 gfx.LineCap
	lineJoin                gfx.LineJoin
	miterLimit              float64
	dash                    []float64
	dashPhase               float64
	fillAlpha, strokeAlpha  float64
	blend                   gfx.CompositeOp
	layers                  int // canvas layers (soft masks) pushed at this level
	softMask                bool
	font                    *pdfFont
	fontSize                float64
	charSpace, wordSpace    float64
	hscale, leading, rise   float64
	renderMode              int
	strokeAdjust, overprint bool
}

func (g *gstate) clone() *gstate {
	n := *g
	n.layers = 0
	n.fill.comps = append([]float64(nil), g.fill.comps...)
	n.stroke.comps = append([]float64(nil), g.stroke.comps...)
	return &n
}

const maxStateDepth = 256

type interp struct {
	r     *Renderer
	c     *gfx.Canvas // nil when only extracting text
	b     *pdfread.Budget
	gs    *gstate
	stack []*gstate
	res   pdfread.Dict
	base  geom.Matrix // page default space -> device (patterns)

	path       *gfx.Path
	pendClip   int // 0 none, 1 nonzero, 2 even-odd
	inText     bool
	tm, tlm    geom.Matrix
	textClip   *gfx.Path // device space
	textClipOn bool
	depth      int
	uncolored  bool // inside an uncoloured Type 3 glyph or tiling pattern
	// uncoloredPaint is the paint of uncoloured content (nil: use the
	// current colour, as for d1 glyphs drawn with the fill colour)
	uncoloredPaint gfx.Paint
	tc             *textCollector
	err            error
	compat         int
	// marked content: hidden flags of the open sequences (optcontent.go)
	mc      []bool
	mcDepth int
	hidden  int
}

func newInterp(r *Renderer, c *gfx.Canvas, b *pdfread.Budget, m geom.Matrix, tc *textCollector) *interp {
	in := &interp{r: r, c: c, b: b, base: m, tc: tc, path: gfx.NewPath()}
	in.gs = &gstate{
		ctm:        m,
		fill:       paintSource{cs: deviceGray{}, comps: []float64{0}},
		stroke:     paintSource{cs: deviceGray{}, comps: []float64{0}},
		lineWidth:  1,
		miterLimit: 10,
		fillAlpha:  1, strokeAlpha: 1,
		blend:  gfx.SourceOver,
		hscale: 1,
	}
	return in
}

// sub returns an interpreter for nested content (forms, patterns, Type 3
// glyphs, soft masks) drawing on c with state gs.
func (in *interp) sub(c *gfx.Canvas, gs *gstate) *interp {
	n := &interp{r: in.r, c: c, b: in.b, gs: gs, base: in.base, path: gfx.NewPath(), depth: in.depth + 1,
		uncolored: in.uncolored, uncoloredPaint: in.uncoloredPaint, tc: in.tc}
	return n
}

var errDepth = errors.New("pdf: nesting too deep")

// run interprets a content stream with resources res.
func (in *interp) run(content []byte, res pdfread.Dict) error {
	if in.depth > maxDepth {
		return errDepth
	}
	in.res = res
	p := pdfread.NewContentParser(content)
	p.SetBudget(in.b) // polled while long malformed runs are skipped
	baseDepth := len(in.stack)
	defer func() {
		// unbalanced q: restore what this stream saved (pops its layers)
		for len(in.stack) > baseDepth {
			in.restore()
		}
	}()
	n := int64(0)
	for {
		op, args, ok := p.Next()
		if !ok {
			break
		}
		n++
		if n&63 == 0 {
			if err := in.b.ChargeOps(64); err != nil {
				return err
			}
		}
		in.do(op, args)
		if in.err != nil {
			return in.err
		}
	}
	return in.b.ChargeOps(n & 63)
}

func num(args []pdfread.Operand, i int) float64 {
	if i < len(args) && args[i].IsNum {
		v := args[i].Num
		if v != v || math.IsInf(v, 0) {
			return 0
		}
		return v
	}
	return 0
}

func nums(args []pdfread.Operand) []float64 {
	out := make([]float64, 0, len(args))
	for _, a := range args {
		if a.IsNum {
			out = append(out, a.Num)
		}
	}
	return out
}

func nameArg(args []pdfread.Operand, i int) pdfread.Name {
	if i < len(args) {
		n, _ := args[i].Obj.(pdfread.Name)
		return n
	}
	return ""
}

func (in *interp) fail(err error) {
	if in.err == nil {
		in.err = err
	}
}

func (in *interp) save() {
	if len(in.stack) >= maxStateDepth {
		return
	}
	in.stack = append(in.stack, in.gs)
	in.gs = in.gs.clone()
	if in.c != nil {
		in.c.Save()
	}
}

func (in *interp) restore() {
	if len(in.stack) == 0 {
		return
	}
	if in.c != nil {
		for in.gs.layers > 0 {
			in.c.PopLayer()
			in.gs.layers--
		}
		in.c.Restore()
	}
	in.gs = in.stack[len(in.stack)-1]
	in.stack = in.stack[:len(in.stack)-1]
}

func matrixArgs(args []pdfread.Operand) (geom.Matrix, bool) {
	if len(args) < 6 {
		return geom.Matrix{}, false
	}
	m := geom.Matrix{A: num(args, 0), B: num(args, 1), C: num(args, 2), D: num(args, 3), E: num(args, 4), F: num(args, 5)}
	return m, true
}

func (in *interp) do(op []byte, args []pdfread.Operand) {
	gs := in.gs
	if in.hidden > 0 && in.hiddenOp(string(op)) {
		return
	}
	switch string(op) {
	// ---- graphics state ----
	case "q":
		in.save()
	case "Q":
		in.restore()
	case "cm":
		if m, ok := matrixArgs(args); ok {
			gs.ctm = gs.ctm.Mul(m)
		}
	case "w":
		gs.lineWidth = math.Abs(num(args, 0))
	case "J":
		switch int(num(args, 0)) {
		case 1:
			gs.lineCap = gfx.RoundCap
		case 2:
			gs.lineCap = gfx.SquareCap
		default:
			gs.lineCap = gfx.ButtCap
		}
	case "j":
		switch int(num(args, 0)) {
		case 1:
			gs.lineJoin = gfx.RoundJoin
		case 2:
			gs.lineJoin = gfx.BevelJoin
		default:
			gs.lineJoin = gfx.MiterJoin
		}
	case "M":
		gs.miterLimit = num(args, 0)
	case "d":
		if len(args) >= 1 {
			if a, ok := args[0].Obj.(pdfread.Array); ok {
				gs.dash = gs.dash[:0:0]
				for i, e := range a {
					if i >= 64 {
						break
					}
					if v, ok := pdfread.Num(e); ok {
						gs.dash = append(gs.dash, math.Abs(v))
					}
				}
				gs.dashPhase = num(args, 1)
			}
		}
	case "ri", "i":
	case "gs":
		in.extGState(nameArg(args, 0))

	// ---- path construction ----
	case "m":
		in.path.MoveTo(num(args, 0), num(args, 1))
	case "l":
		in.ensureStart()
		in.path.LineTo(num(args, 0), num(args, 1))
	case "c":
		in.ensureStart()
		in.path.CubicTo(num(args, 0), num(args, 1), num(args, 2), num(args, 3), num(args, 4), num(args, 5))
	case "v":
		in.ensureStart()
		cp, _ := in.path.CurrentPoint()
		in.path.CubicTo(cp.X, cp.Y, num(args, 0), num(args, 1), num(args, 2), num(args, 3))
	case "y":
		in.ensureStart()
		in.path.CubicTo(num(args, 0), num(args, 1), num(args, 2), num(args, 3), num(args, 2), num(args, 3))
	case "h":
		in.path.Close()
	case "re":
		x, y, w, h := num(args, 0), num(args, 1), num(args, 2), num(args, 3)
		in.path.MoveTo(x, y)
		in.path.LineTo(x+w, y)
		in.path.LineTo(x+w, y+h)
		in.path.LineTo(x, y+h)
		in.path.Close()

	// ---- painting ----
	case "S":
		in.strokePath()
		in.endPath()
	case "s":
		in.path.Close()
		in.strokePath()
		in.endPath()
	case "f", "F":
		in.fillPath(gfx.NonZero)
		in.endPath()
	case "f*":
		in.fillPath(gfx.EvenOdd)
		in.endPath()
	case "B":
		in.fillPath(gfx.NonZero)
		in.strokePath()
		in.endPath()
	case "B*":
		in.fillPath(gfx.EvenOdd)
		in.strokePath()
		in.endPath()
	case "b":
		in.path.Close()
		in.fillPath(gfx.NonZero)
		in.strokePath()
		in.endPath()
	case "b*":
		in.path.Close()
		in.fillPath(gfx.EvenOdd)
		in.strokePath()
		in.endPath()
	case "n":
		in.endPath()
	case "W":
		in.pendClip = 1
	case "W*":
		in.pendClip = 2

	// ---- colour ----
	case "CS":
		in.setColorSpace(&gs.stroke, args)
	case "cs":
		in.setColorSpace(&gs.fill, args)
	case "SC", "SCN":
		in.setColor(&gs.stroke, args)
	case "sc", "scn":
		in.setColor(&gs.fill, args)
	case "G":
		gs.stroke = paintSource{cs: deviceGray{}, comps: nums(args)}
	case "g":
		gs.fill = paintSource{cs: deviceGray{}, comps: nums(args)}
	case "RG":
		gs.stroke = paintSource{cs: deviceRGB{}, comps: nums(args)}
	case "rg":
		gs.fill = paintSource{cs: deviceRGB{}, comps: nums(args)}
	case "K":
		gs.stroke = paintSource{cs: deviceCMYK{}, comps: nums(args)}
	case "k":
		gs.fill = paintSource{cs: deviceCMYK{}, comps: nums(args)}

	// ---- shading, XObjects, images ----
	case "sh":
		in.shadingOp(nameArg(args, 0))
	case "Do":
		in.xobject(nameArg(args, 0))
	case "BI":
		if len(args) == 1 {
			if s, ok := args[0].Obj.(*pdfread.Stream); ok {
				in.drawImage(s, true)
			}
		}

	// ---- text ----
	case "BT":
		in.inText = true
		in.tm, in.tlm = geom.Identity, geom.Identity
		in.textClip = nil
		in.textClipOn = false
	case "ET":
		in.inText = false
		in.endTextClip()
	case "Tc":
		gs.charSpace = num(args, 0)
	case "Tw":
		gs.wordSpace = num(args, 0)
	case "Tz":
		gs.hscale = num(args, 0) / 100
	case "TL":
		gs.leading = num(args, 0)
	case "Tf":
		in.setFont(nameArg(args, 0), num(args, 1))
	case "Tr":
		gs.renderMode = int(num(args, 0))
	case "Ts":
		gs.rise = num(args, 0)
	case "Td":
		in.tlm = in.tlm.Mul(geom.Translate(num(args, 0), num(args, 1)))
		in.tm = in.tlm
	case "TD":
		gs.leading = -num(args, 1)
		in.tlm = in.tlm.Mul(geom.Translate(num(args, 0), num(args, 1)))
		in.tm = in.tlm
	case "Tm":
		if m, ok := matrixArgs(args); ok {
			in.tm, in.tlm = m, m
		}
	case "T*":
		in.nextLine()
	case "Tj":
		if len(args) >= 1 {
			if s, ok := args[len(args)-1].Obj.(pdfread.String); ok {
				in.showText([]byte(s))
			}
		}
	case "'":
		in.nextLine()
		if len(args) >= 1 {
			if s, ok := args[len(args)-1].Obj.(pdfread.String); ok {
				in.showText([]byte(s))
			}
		}
	case "\"":
		if len(args) >= 3 {
			gs.wordSpace = num(args, 0)
			gs.charSpace = num(args, 1)
			in.nextLine()
			if s, ok := args[2].Obj.(pdfread.String); ok {
				in.showText([]byte(s))
			}
		}
	case "TJ":
		if len(args) >= 1 {
			if a, ok := args[len(args)-1].Obj.(pdfread.Array); ok {
				in.showTextArray(a)
			}
		}
	case "d0":
		// Type 3 glyph width only (coloured glyph)
	case "d1":
		in.uncolored = true

	// ---- marked content, compatibility ----
	case "BMC", "BDC", "EMC":
		in.markedContent(string(op), args)
	case "MP", "DP", "BX", "EX":
	}
}

func (in *interp) ensureStart() {
	if _, ok := in.path.CurrentPoint(); !ok {
		in.path.MoveTo(0, 0)
	}
}

func (in *interp) nextLine() {
	in.tlm = in.tlm.Mul(geom.Translate(0, -in.gs.leading))
	in.tm = in.tlm
}

// endPath applies a pending clip and starts a new path.
func (in *interp) endPath() {
	if in.pendClip != 0 && in.c != nil {
		rule := gfx.NonZero
		if in.pendClip == 2 {
			rule = gfx.EvenOdd
		}
		in.c.SetTransform(in.gs.ctm)
		in.c.ClipPath(in.path, rule)
	}
	in.pendClip = 0
	in.path = gfx.NewPath()
}

// ---- ExtGState ----

func (in *interp) extGState(name pdfread.Name) {
	d := in.r.doc
	egs := d.Dict(d.Dict(in.res["ExtGState"])[name])
	if egs == nil {
		return
	}
	gs := in.gs
	for k, v := range egs {
		v = d.Resolve(v)
		switch k {
		case "LW":
			if f, ok := pdfread.Num(v); ok {
				gs.lineWidth = math.Abs(f)
			}
		case "LC":
			in.do([]byte("J"), []pdfread.Operand{numOp(v)})
		case "LJ":
			in.do([]byte("j"), []pdfread.Operand{numOp(v)})
		case "ML":
			if f, ok := pdfread.Num(v); ok {
				gs.miterLimit = f
			}
		case "D":
			if a, ok := v.(pdfread.Array); ok && len(a) == 2 {
				ph, _ := d.Num(a[1])
				in.do([]byte("d"), []pdfread.Operand{{Obj: d.Resolve(a[0])}, {Num: ph, IsNum: true}})
			}
		case "Font":
			if a, ok := v.(pdfread.Array); ok && len(a) == 2 {
				size, _ := d.Num(a[1])
				if f := in.r.loadFont(a[0], in.b); f != nil {
					gs.font, gs.fontSize = f, size
				}
			}
		case "CA":
			if f, ok := pdfread.Num(v); ok {
				gs.strokeAlpha = clamp01(f)
			}
		case "ca":
			if f, ok := pdfread.Num(v); ok {
				gs.fillAlpha = clamp01(f)
			}
		case "BM":
			gs.blend = blendMode(d, v)
		case "SMask":
			in.setSoftMask(v)
		case "SA":
			gs.strokeAdjust, _ = v.(bool)
		}
	}
}

func numOp(v pdfread.Object) pdfread.Operand {
	f, _ := pdfread.Num(v)
	return pdfread.Operand{Num: f, IsNum: true}
}

func blendMode(d *pdfread.Document, v pdfread.Object) gfx.CompositeOp {
	if a, ok := v.(pdfread.Array); ok {
		for _, e := range a {
			// The array holds names only; never recurse into a nested
			// (possibly self-referencing) array: unbounded recursion.
			re := d.Resolve(e)
			if _, nested := re.(pdfread.Array); nested {
				continue
			}
			if op := blendMode(d, re); op != gfx.SourceOver {
				return op
			}
		}
		return gfx.SourceOver
	}
	n, _ := v.(pdfread.Name)
	switch n {
	case "Multiply":
		return gfx.Multiply
	case "Screen":
		return gfx.Screen
	case "Overlay":
		return gfx.Overlay
	case "Darken":
		return gfx.Darken
	case "Lighten":
		return gfx.Lighten
	case "ColorDodge":
		return gfx.ColorDodge
	case "ColorBurn":
		return gfx.ColorBurn
	case "HardLight":
		return gfx.HardLight
	case "SoftLight":
		return gfx.SoftLight
	case "Difference":
		return gfx.Difference
	case "Exclusion":
		return gfx.Exclusion
	case "Hue":
		return gfx.Hue
	case "Saturation":
		return gfx.Saturation
	case "Color":
		return gfx.Color
	case "Luminosity":
		return gfx.Luminosity
	}
	return gfx.SourceOver
}

// ---- colour operators ----

func (in *interp) setColorSpace(ps *paintSource, args []pdfread.Operand) {
	if len(args) < 1 {
		return
	}
	cs := in.r.resolveColorSpace(args[len(args)-1].Obj, in.res, in.b)
	ps.cs = cs
	ps.comps = cs.initial()
	ps.pattern = nil
}

func (in *interp) setColor(ps *paintSource, args []pdfread.Operand) {
	if _, ok := ps.cs.(*patternSpace); ok {
		ps.pattern = nil
		if n := nameArg(args, len(args)-1); n != "" {
			if pd := in.r.doc.Dict(in.res["Pattern"]); pd != nil {
				ps.pattern = pd[n]
			}
		}
		ps.comps = nums(args)
		return
	}
	ps.comps = nums(args)
}

// ---- paints ----

// solidColor returns the device colour of a non-pattern paint source.
func solidColor(ps *paintSource, alpha float64) gfx.Solid {
	var r, g, b float64
	if ps.cs != nil {
		r, g, b = ps.cs.toRGB(ps.comps)
	}
	return gfx.Solid{R: uint8(r*255 + 0.5), G: uint8(g*255 + 0.5), B: uint8(b*255 + 0.5), A: 255}
}

func (in *interp) isNonePaint(ps *paintSource) bool {
	if s, ok := ps.cs.(*separationSpace); ok && s.none {
		return true
	}
	return false
}

// chargePaint charges the device pixels a paint of r (in the space that
// m maps to device space, widened by pad device pixels) may cover,
// clipped to the canvas clip (all of the clip when r is nil); blended and
// soft-masked paints count four times. It polls the budget's interrupt
// and deadline, so expensive paints are never more than one operation
// away from a check (PDF-3 of security review 3). false: the task must
// stop.
func (in *interp) chargePaint(r *geom.Rect, m geom.Matrix, pad float64) bool {
	dev := in.c.ClipBounds()
	if r != nil {
		tr := m.TransformRect(*r).Inset(-pad, -pad, -pad, -pad)
		if !math.IsNaN(tr.Min.X) && !math.IsNaN(tr.Min.Y) && !math.IsNaN(tr.Max.X) && !math.IsNaN(tr.Max.Y) &&
			!math.IsInf(tr.Min.X, 0) && !math.IsInf(tr.Min.Y, 0) && !math.IsInf(tr.Max.X, 0) && !math.IsInf(tr.Max.Y, 0) {
			dev = dev.Intersect(tr)
		}
	}
	area := int64(1)
	if w, h := dev.W(), dev.H(); w > 0 && h > 0 && !math.IsInf(w, 0) && !math.IsInf(h, 0) {
		if p := w * h; !math.IsInf(p, 0) && p < float64(1<<50) {
			area += int64(p)
		} else {
			area = 1 << 50
		}
	}
	if in.gs.blend != gfx.SourceOver || in.gs.softMask {
		area *= 4
	}
	if err := in.b.ChargePaint(area); err != nil {
		in.fail(err)
		return false
	}
	return true
}

func (in *interp) fillPath(rule gfx.FillRule) {
	if in.c == nil || in.path.Empty() {
		return
	}
	gs := in.gs
	if in.isNonePaint(&gs.fill) {
		return
	}
	if pb := in.path.Bounds(); !in.chargePaint(&pb, gs.ctm, 1) {
		return
	}
	in.c.SetTransform(gs.ctm)
	in.c.SetGlobalAlpha(gs.fillAlpha)
	in.c.SetCompositeOp(gs.blend)
	defer in.resetPaintState()
	if _, ok := gs.fill.cs.(*patternSpace); ok && !in.uncolored {
		in.fillWithPattern(in.path, rule, &gs.fill)
		return
	}
	in.c.Fill(in.path, rule, in.paintFor(&gs.fill))
}

func (in *interp) paintFor(ps *paintSource) gfx.Paint {
	if in.uncolored && in.uncoloredPaint != nil {
		return in.uncoloredPaint
	}
	return solidColor(ps, 1)
}

func (in *interp) resetPaintState() {
	in.c.SetGlobalAlpha(1)
	in.c.SetCompositeOp(gfx.SourceOver)
}

// strokeStyle converts the line state, keeping strokes at least about
// one device pixel wide (hairlines, width 0).
func (in *interp) strokeStyle() gfx.StrokeStyle {
	gs := in.gs
	w := gs.lineWidth
	sc := math.Sqrt(math.Abs(gs.ctm.Det()))
	if sc > 0 && w*sc < 1 {
		w = 1 / sc
	}
	st := gfx.StrokeStyle{Width: w, Cap: gs.lineCap, Join: gs.lineJoin, MiterLimit: gs.miterLimit}
	if st.MiterLimit < 1 {
		st.MiterLimit = 1
	}
	if len(gs.dash) > 0 {
		sum := 0.0
		for _, d := range gs.dash {
			sum += d
		}
		if sum > 0 && sum*sc > 0.05 {
			st.Dash = gs.dash
			st.DashOffset = gs.dashPhase
		}
	}
	return st
}

func (in *interp) strokePath() {
	if in.c == nil || in.path.Empty() {
		return
	}
	gs := in.gs
	if in.isNonePaint(&gs.stroke) {
		return
	}
	st := in.strokeStyle()
	// widen by the line width (and miter joins) in device pixels
	pad := 1 + st.Width*math.Sqrt(math.Abs(gs.ctm.Det()))*math.Max(1, math.Min(st.MiterLimit, 10))
	if pb := in.path.Bounds(); !in.chargePaint(&pb, gs.ctm, pad) {
		return
	}
	in.c.SetTransform(gs.ctm)
	in.c.SetGlobalAlpha(gs.strokeAlpha)
	in.c.SetCompositeOp(gs.blend)
	defer in.resetPaintState()
	if _, ok := gs.stroke.cs.(*patternSpace); ok && !in.uncolored {
		outline := gfx.StrokeToPathStop(in.path, st, 0.25/math.Max(1e-6, math.Sqrt(math.Abs(gs.ctm.Det()))), func() bool { return in.b.Err() != nil })
		in.fillWithPattern(outline, gfx.NonZero, &gs.stroke)
		return
	}
	in.c.Stroke(in.path, st, in.paintFor(&gs.stroke))
}
