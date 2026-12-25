package pdfrender

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/gfx"
	"browser/internal/geom"
	"browser/pdfread"
)

// Text showing (PDF 32000-1 9.4) and text extraction.

// maxShowBytes bounds one string operand of a text-showing operator.
const maxShowBytes = 1 << 16

// maxTextGeometry bounds the glyph-outline geometry (points plus verbs)
// held at once by a text object: the outlines of one text-showing
// operator plus the clip accumulated by modes 4-7 until ET (about 20 MiB).
// Every glyph is also charged to the task's Budget.ChargeGeometry.
const maxTextGeometry = 1 << 20

var errTextGeometry = fmt.Errorf("%w: text outlines too large", pdfread.ErrBudget)

// pathSize is the geometry of p in ChargeGeometry units.
func pathSize(p *gfx.Path) int {
	if p == nil {
		return 0
	}
	return len(p.Points()) + len(p.Verbs())
}

func (in *interp) showTextArray(a pdfread.Array) {
	for _, e := range a {
		switch v := e.(type) {
		case pdfread.String:
			in.showText([]byte(v))
		case int, float64:
			adj, _ := pdfread.Num(v)
			gs := in.gs
			if gs.font != nil && gs.font.vertical {
				in.tm = in.tm.Mul(geom.Translate(0, -adj/1000*gs.fontSize))
			} else {
				in.tm = in.tm.Mul(geom.Translate(-adj/1000*gs.fontSize*gs.hscale, 0))
			}
			if in.tc != nil && adj < -200 {
				in.tc.space = true // a large kern usually separates words
			}
		}
	}
}

// showText draws a string with the current font.
func (in *interp) showText(s []byte) {
	gs := in.gs
	f := gs.font
	if f == nil {
		f = in.r.defaultFont()
		gs.font = f
	}
	if len(s) > maxShowBytes {
		s = s[:maxShowBytes]
	}
	if err := in.b.ChargeOps(int64(len(s)/4 + 1)); err != nil {
		in.fail(err)
		return
	}
	mode := gs.renderMode & 7
	fill := mode == 0 || mode == 2 || mode == 4 || mode == 6
	stroke := mode == 1 || mode == 2 || mode == 5 || mode == 6
	clip := mode >= 4
	// glyph outlines accumulated in user space, painted at the end
	var acc *gfx.Path
	if in.c != nil && (fill || stroke || clip) && f.kind != fontType3 {
		acc = gfx.NewPath()
	}
	size := gs.fontSize
	th := gs.hscale
	// geometry held: the pending text clip, plus acc (twice in clip
	// modes: it is copied into the clip at the end)
	held := pathSize(in.textClip)
	perGlyph := 1
	if clip {
		perGlyph = 2
	}
	for k := 0; len(s) > 0; k++ {
		// per-glyph lookups (codespace, CID, ToUnicode, widths) can be
		// slow on hostile fonts: poll the deadline/interrupt
		if k&255 == 255 {
			if err := in.b.Err(); err != nil {
				in.fail(err)
				return
			}
		}
		code, n := f.nextCode(s)
		if n <= 0 {
			n = 1
		}
		s = s[n:]
		g := f.glyphFor(in.r, code, n)
		// text rendering matrix (text space -> user space)
		trm := in.tm.Mul(geom.Matrix{A: size * th, D: size, F: gs.rise})
		if f.vertical {
			trm = trm.Mul(geom.Translate(-g.vx, -g.vyO))
		}
		if f.kind == fontType3 {
			if in.c != nil && mode != 3 && mode != 7 {
				in.drawType3(f, code, trm)
			}
		} else if acc != nil && g.path != nil {
			n := pathSize(g.path)
			held += n * perGlyph
			if held > maxTextGeometry {
				in.fail(errTextGeometry)
				return
			}
			if err := in.b.ChargeGeometry(int64(n)); err != nil {
				in.fail(err)
				return
			}
			acc.Append(g.path, trm)
		}
		if in.tc != nil {
			in.tc.add(in, f, g, trm, size)
		}
		// advance
		w := g.width
		if f.kind == fontType3 {
			w = f.width(code, g) / 1000
		}
		spacing := gs.charSpace
		if n == 1 && code == 32 {
			spacing += gs.wordSpace
		}
		if f.vertical {
			ty := g.vy*size + spacing
			in.tm = in.tm.Mul(geom.Translate(0, ty))
		} else {
			tx := (w*size + spacing) * th
			in.tm = in.tm.Mul(geom.Translate(tx, 0))
		}
	}
	if acc == nil || acc.Empty() {
		return
	}
	if (fill || stroke) && in.c != nil {
		if ab := acc.Bounds(); !in.chargePaint(&ab, gs.ctm, 2) {
			return
		}
	}
	if fill && !in.isNonePaint(&gs.fill) {
		in.c.SetTransform(gs.ctm)
		in.c.SetGlobalAlpha(gs.fillAlpha)
		in.c.SetCompositeOp(gs.blend)
		if _, ok := gs.fill.cs.(*patternSpace); ok && !in.uncolored {
			in.fillWithPattern(acc, gfx.NonZero, &gs.fill)
		} else {
			in.c.Fill(acc, gfx.NonZero, in.paintFor(&gs.fill))
		}
		in.resetPaintState()
	}
	if stroke && !in.isNonePaint(&gs.stroke) {
		in.c.SetTransform(gs.ctm)
		in.c.SetGlobalAlpha(gs.strokeAlpha)
		in.c.SetCompositeOp(gs.blend)
		in.c.Stroke(acc, in.strokeStyle(), in.paintFor(&gs.stroke))
		in.resetPaintState()
	}
	if clip {
		if err := in.b.Err(); err != nil { // before a copy of up to maxTextGeometry
			in.fail(err)
			return
		}
		if in.textClip == nil {
			in.textClip = gfx.NewPath()
		}
		in.textClip.Append(acc, gs.ctm)
		in.textClipOn = true
	}
}

// endTextClip applies the clip accumulated by modes 4-7 at ET.
func (in *interp) endTextClip() {
	if !in.textClipOn || in.c == nil {
		in.textClip = nil
		in.textClipOn = false
		return
	}
	in.c.SetTransform(geom.Identity)
	p := in.textClip
	if p == nil {
		p = gfx.NewPath()
	}
	in.c.ClipPath(p, gfx.NonZero)
	in.textClip = nil
	in.textClipOn = false
}

// drawType3 runs a Type 3 glyph procedure.
func (in *interp) drawType3(f *pdfFont, code uint32, trm geom.Matrix) {
	if in.depth+1 > maxDepth || f.t3 == nil || code > 255 {
		return
	}
	d := in.r.doc
	proc := d.Stream(f.t3.procs[pdfread.Name(f.t3.names[code])])
	if proc == nil {
		return
	}
	data, err := d.Decode(proc, in.b)
	if err != nil {
		if errors.Is(err, pdfread.ErrBudget) || errors.Is(err, pdfread.ErrInterrupted) {
			in.fail(err)
			return
		}
	}
	in.save()
	defer in.restore()
	gs := in.gs
	gs.ctm = gs.ctm.Mul(trm).Mul(f.fmat)
	sub := in.sub(in.c, gs)
	sub.tc = nil
	sub.uncoloredPaint = in.paintFor(&in.gs.fill)
	res := f.t3.res
	if res == nil {
		res = in.res
	}
	if err := sub.run(data, res); err != nil {
		in.fail(err)
	}
}

// defaultFont is used when text is shown without a font.
func (r *Renderer) defaultFont() *pdfFont {
	r.mu.Lock()
	f, ok := r.fonts["__default"]
	r.mu.Unlock()
	if ok {
		return f
	}
	f = r.parseFont(nil, nil)
	r.mu.Lock()
	r.fonts["__default"] = f
	r.mu.Unlock()
	return f
}

// ---- text extraction ----

// TextRun is a run of text on one baseline, in display coordinates
// (points, top-left origin, the page's rotation applied; see Geometry).
type TextRun struct {
	Text string
	// X, Y is the baseline start; the run extends Width along Angle
	// (radians, clockwise from the x axis since y points down).
	X, Y, Width float64
	// Size is the font size along the vertical; Ascent and Descent are
	// distances above and below the baseline (both positive).
	Size, Ascent, Descent float64
	Angle                 float64
	// Offsets has len(Text runes)+1 entries: the distance along the
	// baseline of each character boundary (for selection).
	Offsets []float64
}

type textCollector struct {
	runs    []TextRun
	cur     *TextRun
	curBuf  strings.Builder
	lastSpc bool
	space   bool // a word gap was seen since the last glyph
	max     int
	n       int
}

const maxTextGlyphs = 1 << 20

func (tc *textCollector) add(in *interp, f *pdfFont, g *glyph, trm geom.Matrix, size float64) {
	if tc.n >= tc.max {
		return
	}
	tc.n++
	m := in.gs.ctm.Mul(trm) // text space (size 1) -> display
	o := m.Apply(geom.Pt(0, 0))
	adv := g.width
	if f.kind == fontType3 {
		adv = f.width(0, g) / 1000
		if adv == 0 {
			adv = g.width
		}
	}
	end := m.Apply(geom.Pt(adv, 0))
	up := m.ApplyVec(geom.Pt(0, 1))
	hSize := math.Hypot(up.X, up.Y)
	if hSize < 1e-6 || hSize > 1e5 {
		return
	}
	dx, dy := end.X-o.X, end.Y-o.Y
	adv2 := math.Hypot(dx, dy)
	angle := math.Atan2(up.X, -up.Y) // direction perpendicular to "up"
	if adv2 > 1e-6 {
		angle = math.Atan2(dy, dx)
	}
	txt := g.uni
	if txt == "" {
		txt = "\uFFFD"
		if f.subst != nil || f.kind == fontType3 {
			txt = ""
		}
	}
	// drop control characters
	txt = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			if r == '\t' {
				return ' '
			}
			return -1
		}
		return r
	}, txt)
	nRunes := utf8.RuneCountInString(txt)
	if nRunes > 1 {
		if tc.n+nRunes-1 > tc.max {
			return
		}
		tc.n += nRunes - 1
	}
	asc, desc := f.ascent*hSize, -f.descent*hSize
	if asc <= 0 {
		asc = 0.8 * hSize
	}
	if desc <= 0 {
		desc = 0.2 * hSize
	}
	if c := tc.cur; c != nil {
		// continue the run when on the same baseline and close enough
		cos, sin := math.Cos(c.Angle), math.Sin(c.Angle)
		ex, ey := c.X+c.Width*cos, c.Y+c.Width*sin
		along := (o.X-ex)*cos + (o.Y-ey)*sin
		perp := -(o.X-c.X)*sin + (o.Y-c.Y)*cos
		sameLine := math.Abs(perp) < 0.3*math.Max(c.Size, hSize) && math.Abs(angle-c.Angle) < 0.05 &&
			math.Abs(hSize-c.Size) < 0.4*c.Size
		if sameLine && along > -0.6*hSize && along < 2.5*hSize {
			gap := along > 0.2*hSize || (tc.space && along > 0.05*hSize)
			if gap && !tc.lastSpc && !strings.HasPrefix(txt, " ") {
				tc.curBuf.WriteByte(' ')
				tc.lastSpc = true
				c.Offsets = append(c.Offsets, c.Width+math.Max(0, along))
			}
			pos := c.Width + math.Max(along, 0)
			if along < 0 {
				pos = c.Width + along
			}
			if nRunes > 0 {
				for k := 0; k < nRunes; k++ {
					c.Offsets = append(c.Offsets, pos+adv2*float64(k+1)/float64(nRunes))
				}
				tc.curBuf.WriteString(txt)
				tc.lastSpc = strings.HasSuffix(txt, " ")
			}
			c.Width = pos + adv2
			c.Ascent = math.Max(c.Ascent, asc)
			c.Descent = math.Max(c.Descent, desc)
			tc.space = false
			return
		}
		tc.flush()
	}
	run := TextRun{X: o.X, Y: o.Y, Width: adv2, Size: hSize, Angle: angle, Ascent: asc, Descent: desc}
	run.Offsets = append(run.Offsets, 0)
	if nRunes > 0 {
		for k := 0; k < nRunes; k++ {
			run.Offsets = append(run.Offsets, adv2*float64(k+1)/float64(nRunes))
		}
	}
	tc.curBuf.Reset()
	tc.curBuf.WriteString(txt)
	tc.lastSpc = strings.HasSuffix(txt, " ")
	tc.cur = &run
	tc.space = false
}

func (tc *textCollector) flush() {
	if tc.cur != nil {
		c := tc.cur
		c.Text = strings.TrimRightFunc(tc.curBuf.String(), unicode.IsSpace)
		tc.curBuf.Reset()
		tc.lastSpc = false
		if c.Text != "" && len(tc.runs) < 1<<18 {
			// keep Offsets consistent with the trimmed text
			if n := len([]rune(c.Text)) + 1; n < len(c.Offsets) {
				c.Offsets = c.Offsets[:n]
			}
			tc.runs = append(tc.runs, *c)
		}
		tc.cur = nil
	}
}

// PageText extracts the text runs of page i in display coordinates for
// an extra rotation (see Geometry), in content order.
func (r *Renderer) PageText(i int, rotate int, b *pdfread.Budget) (runs []TextRun, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("pdf: text panic: %v", rec)
		}
	}()
	p, err := r.doc.Page(i)
	if err != nil {
		return nil, err
	}
	g := pageGeometry(p, rotate)
	tc := &textCollector{max: maxTextGlyphs}
	err = r.renderPage(nil, p, g.Matrix, RenderOptions{Budget: b, NoAnnotations: true}, tc)
	tc.flush()
	return tc.runs, err
}
