package pdfrender

import (
	"math"
	"strconv"

	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/pdfread"
)

// Text encoding and measuring for generated form field appearances
// (pdfform.Fonts): the codes and widths of the fonts the page is drawn
// with, so that filled-in values are laid out with the widths they are
// rendered with; glyph outlines of a system face for text that no font
// of the document can show.

const (
	maxFormFonts     = 64
	maxFormFontBytes = 32 << 20
	maxOutlineRunes  = 4096
	maxOutlineBytes  = 1 << 20
)

// formFont is a font prepared for encoding: its reverse map from text to
// character codes.
type formFont struct {
	f      *pdfFont
	rev    map[rune]uint16
	cost   int64
	twoB   bool // Type 0 font with two-byte codes
	usable bool
}

func (fm *formFont) memCost() int64 {
	n := int64(256) + 16*int64(len(fm.rev))
	if fm.f != nil {
		n += fm.f.fontCost()
	}
	return n
}

// FormFonts returns a pdfform.Fonts implementation over the renderer's
// fonts (Encode, Outline methods).
func (r *Renderer) FormFonts() *FormFonts { return &FormFonts{r: r} }

// FormFonts encodes and measures text in the document's fonts.
type FormFonts struct{ r *Renderer }

func (ff *FormFonts) font(o pdfread.Object) *formFont {
	r := ff.r
	key := ""
	switch v := o.(type) {
	case pdfread.Ref:
		key = v.String()
	case pdfread.Dict:
		// direct (standard 14) fonts of generated appearances
		key = "/" + string(r.doc.Name(v["BaseFont"])) + "/" + string(r.doc.Name(v["Encoding"])) + "/" + string(r.doc.Name(v["Subtype"]))
	default:
		return nil
	}
	r.mu.Lock()
	if r.formFonts == nil {
		r.formFonts = map[string]*formFont{}
	}
	fm, ok := r.formFonts[key]
	r.mu.Unlock()
	if ok {
		return fm
	}
	b := &pdfread.Budget{MaxDecoded: 64 << 20}
	fm = &formFont{f: r.loadFont(o, b)}
	if fm.f != nil {
		fm.build(r)
	}
	fm.cost = fm.memCost()
	if (fm.f != nil && fm.f.noCache) || fm.cost > maxFormFontBytes/2 {
		return fm
	}
	r.mu.Lock()
	if r.formFonts == nil {
		r.formFonts = map[string]*formFont{}
	}
	if existing, ok := r.formFonts[key]; ok {
		r.mu.Unlock()
		return existing
	}
	for (len(r.formFonts) >= maxFormFonts || r.formFontBytes+fm.cost > maxFormFontBytes) && len(r.formFonts) > 0 {
		for k, old := range r.formFonts {
			delete(r.formFonts, k)
			r.formFontBytes -= old.cost
			break
		}
	}
	if r.formFontBytes < 0 {
		r.formFontBytes = 0
	}
	r.formFonts[key] = fm
	r.formFontBytes += fm.cost
	r.mu.Unlock()
	return fm
}

func (fm *formFont) build(r *Renderer) {
	f := fm.f
	fm.rev = map[rune]uint16{}
	switch f.kind {
	case fontType3:
		return
	case fontType0:
		if f.cmap == nil {
			return
		}
		if _, n := f.cmap.next([]byte{0, 0x41}); n != 2 {
			return
		}
		if f.toUnicode == nil && !f.cmap.unicode {
			return
		}
		fm.twoB = true
		if f.toUnicode != nil && f.toUnicode.bfFast && !f.toUnicode.unicode && !f.cmap.unicode {
			// Walk disjoint sorted bf ranges in reverse so smaller codes win.
			for i := len(f.toUnicode.bf) - 1; i >= 0; i-- {
				br := &f.toUnicode.bf[i]
				if br.hi < 1 || br.lo > 0xffff {
					continue
				}
				hi := min(br.hi, uint32(0xffff))
				lo := max(br.lo, uint32(1))
				for c := hi; ; c-- {
					if s, ok := bfLookup(br, c); ok {
						if rs := []rune(s); len(rs) == 1 {
							fm.rev[rs[0]] = uint16(c)
						}
					}
					if c == lo {
						break
					}
				}
			}
		} else {
			for c := 0xffff; c >= 1; c-- {
				s := f.unicode(uint32(c), 2)
				if rs := []rune(s); len(rs) == 1 {
					fm.rev[rs[0]] = uint16(c)
				}
			}
		}
	default:
		for c := 255; c >= 1; c-- {
			s := f.unicode(uint32(c), 1)
			if rs := []rune(s); len(rs) == 1 {
				fm.rev[rs[0]] = uint16(c)
			}
		}
	}
	if sp, ok := fm.rev[' ']; ok {
		if _, has := fm.rev[0xa0]; !has {
			fm.rev[0xa0] = sp
		}
	}
	fm.usable = len(fm.rev) > 0
}

// Encode returns the codes of s in font resource o and the advance of s
// at size 1; ok is false when a character has no code in the font.
func (ff *FormFonts) Encode(o pdfread.Object, s string) (codes []byte, width float64, ok bool) {
	defer func() {
		if rec := recover(); rec != nil {
			codes, width, ok = nil, 0, false
		}
	}()
	fm := ff.font(o)
	if fm == nil || !fm.usable {
		return nil, 0, false
	}
	ok = true
	for _, ru := range s {
		c, has := fm.rev[ru]
		if !has {
			ok = false
			continue
		}
		var clen int
		if fm.twoB {
			codes = append(codes, byte(c>>8), byte(c))
			clen = 2
		} else {
			codes = append(codes, byte(c))
			clen = 1
		}
		code := uint32(c)
		w := fm.f.width(code, nil)
		if w == 0 && !fm.twoB {
			g := fm.f.glyphFor(ff.r, code, clen)
			w = fm.f.width(code, g)
		}
		if w > 0 && w < 1e5 {
			width += w / 1000
		}
	}
	return codes, width, ok
}

// Outline returns path operators drawing s at size 1 (baseline origin
// at 0, 0, y up) with a system sans-serif face and its fallbacks, and
// the advance; nil when nothing can be drawn.
func (ff *FormFonts) Outline(s string) (ops []byte, width float64) {
	defer func() {
		if rec := recover(); rec != nil {
			ops, width = nil, 0
		}
	}()
	if s == "" {
		return nil, 0
	}
	if rs := []rune(s); len(rs) > maxOutlineRunes {
		s = string(rs[:maxOutlineRunes])
	}
	face := ff.r.fontDB().Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	if face == nil {
		return nil, 0
	}
	const size = 1000.0
	run := text.Shape(face, size, s, text.ShapeOptions{})
	if len(run) == 0 {
		return nil, 0
	}
	p := run.Path(geom.Pt(0, 0))
	num := func(v float64) {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			v = 0
		}
		ops = strconv.AppendFloat(ops, math.Round(v/size*10000)/10000, 'f', -1, 64)
		ops = append(ops, ' ')
	}
	var cur, start geom.Point
	pt := func(q geom.Point) {
		num(q.X)
		num(-q.Y)
	}
	p.Iterate(func(v gfx.Verb, pts []geom.Point) {
		if len(ops) > maxOutlineBytes {
			return
		}
		switch v {
		case gfx.VerbMoveTo:
			pt(pts[0])
			ops = append(ops, "m\n"...)
			cur, start = pts[0], pts[0]
		case gfx.VerbLineTo:
			pt(pts[0])
			ops = append(ops, "l\n"...)
			cur = pts[0]
		case gfx.VerbQuadTo:
			// PDF has no quadratic curves: the equivalent cubic
			c, e := pts[0], pts[1]
			pt(geom.Pt(cur.X+2.0/3*(c.X-cur.X), cur.Y+2.0/3*(c.Y-cur.Y)))
			pt(geom.Pt(e.X+2.0/3*(c.X-e.X), e.Y+2.0/3*(c.Y-e.Y)))
			pt(e)
			ops = append(ops, "c\n"...)
			cur = e
		case gfx.VerbCubicTo:
			pt(pts[0])
			pt(pts[1])
			pt(pts[2])
			ops = append(ops, "c\n"...)
			cur = pts[2]
		case gfx.VerbClose:
			ops = append(ops, "h\n"...)
			cur = start
		}
	})
	if len(ops) > maxOutlineBytes {
		return nil, 0
	}
	return ops, run.Width() / size
}

// OutlineWidth returns the advance of s at size 1 as Outline draws it,
// without building the path (pdfform.OutlineMeasurer).
func (ff *FormFonts) OutlineWidth(s string) (width float64) {
	defer func() {
		if rec := recover(); rec != nil {
			width = 0
		}
	}()
	if s == "" {
		return 0
	}
	if rs := []rune(s); len(rs) > maxOutlineRunes {
		s = string(rs[:maxOutlineRunes])
	}
	face := ff.r.fontDB().Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	if face == nil {
		return 0
	}
	const size = 1000.0
	w := text.Shape(face, size, s, text.ShapeOptions{}).Width() / size
	if math.IsNaN(w) || math.IsInf(w, 0) || w < 0 {
		return 0
	}
	return w
}
