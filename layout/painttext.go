package layout

import (
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// paintText paints a text fragment with its shadows and decorations.
func (p *painter) paintText(it *ditem) {
	fr := it.fr
	cs := fr.style
	if cs == nil {
		cs = it.box.Style
	}
	if fr.symbol != 0 {
		p.paintSymbol(it)
		return
	}
	if len(fr.glyphs) == 0 && len(fr.decos) == 0 {
		return
	}
	col := cs.Color
	if f := cs.WebkitTextFillColor; !f.Current {
		// -webkit-text-fill-color (currentcolor by default) fills the glyphs
		col = f
	}
	if p.t.print != nil {
		col = p.t.printTextColor(col, cs) // paged.go
	}
	// -webkit-text-stroke: only when it paints, so plain text keeps the
	// glyph-mask fast path alone.
	sw, scol := textStroke(cs)
	strokeFirst := sw > 0 && strokeBeforeFill(cs.PaintOrder)
	ox := it.ox + fr.x
	base := it.oy + fr.baseline
	origin := geom.Pt(ox, base)
	// shadows (first shadow on top: paint in reverse); as in Chromium, they
	// are cast by the glyph fill shape only, never by -webkit-text-stroke
	for i := len(cs.TextShadow) - 1; i >= 0; i-- {
		s := cs.TextShadow[i]
		if s.Color.IsTransparent() {
			continue
		}
		if s.Blur <= 0 && !hasColorGlyphs(fr.glyphs) {
			p.drawRun(fr, geom.Pt(ox+s.OffsetX, base+s.OffsetY), s.Color)
			p.paintDecorations(it, s.OffsetX, s.OffsetY, &s.Color)
			p.paintEmphasisShadow(it, cs, ox, base, s)
			continue
		}
		p.shadowRun(fr, origin, s)
		p.paintEmphasisShadow(it, cs, ox, base, s)
	}
	// find-in-page highlights, then the selection highlight (below the text)
	if p.hl != nil {
		p.paintHighlights(fr, ox, it.oy)
	}
	var selRect geom.Rect
	var selColor *css.Color
	var selX0, selX1 float64
	if p.sel.ok {
		if a, b, ok := p.t.fragSelection(fr, p.sel); ok {
			x0, x1 := fragXAt(fr, a), fragXAt(fr, b)
			if x1 < x0 {
				x0, x1 = x1, x0
			}
			selX0, selX1 = x0, x1
			selRect = geom.Rect{Min: geom.Pt(ox+x0, it.oy+fr.y), Max: geom.Pt(ox+x1, it.oy+fr.y+fr.h)}
			bg, fg := p.selectionColors(it.box, cs)
			if !bg.IsTransparent() {
				p.c.FillRect(selRect, solid(bg))
			}
			selColor = fg
		}
	}
	// underline and overline are painted below the text, line-through above
	p.paintDecorationsKind(it, 0, 0, nil, css.TextDecorationUnderline|css.TextDecorationOverline)
	p.fillStrokeRun(fr, origin, col, sw, scol, strokeFirst)
	if selColor != nil && !selRect.Empty() {
		p.c.Save()
		p.c.ClipRect(selRect)
		ssc := scol
		if cs.WebkitTextStrokeColor.Current {
			// an inherited currentcolor stroke follows the ::selection color
			ssc = *selColor
		}
		p.fillStrokeRun(fr, origin, *selColor, sw, ssc, strokeFirst)
		p.c.Restore()
	}
	p.paintEmphasis(it, cs, ox, base, selColor, selX0, selX1) // emphasis.go
	p.paintDecorationsKind(it, 0, 0, nil, css.TextDecorationLineThrough)
}

// selectionColors returns the ::selection background and the selected
// text color (nil: unchanged) for text of box b with style cs.
func (p *painter) selectionColors(b *Box, cs *css.ComputedStyle) (css.Color, *css.Color) {
	el := nodeOf(b)
	if el == nil || p.t.r == nil {
		return defaultSelectionBG, nil
	}
	if e, ok := p.selCache[el]; ok {
		return e.bg, e.fg
	}
	e := selColors{bg: defaultSelectionBG}
	if ps := p.t.r.PseudoBox(el, css.PseudoSelection); ps != nil {
		if !ps.BackgroundColor.IsTransparent() {
			e.bg = ps.BackgroundColor
		} else {
			e.bg = css.Color{}
		}
		if es := p.t.r.Style(el); es == nil || ps.Color != es.Color {
			c := ps.Color
			e.fg = &c
		}
	}
	if p.selCache == nil {
		p.selCache = map[*dom.Node]selColors{}
	}
	p.selCache[el] = e
	return e.bg, e.fg
}

type selColors struct {
	bg css.Color
	fg *css.Color
}

func (p *painter) drawRun(fr *frag, origin geom.Point, col css.Color) {
	if len(fr.glyphs) == 0 || col.IsTransparent() {
		return
	}
	text.DrawText(p.c, fr.glyphs, origin, solid(col))
}

// textStroke returns the -webkit-text-stroke width and color of cs, width
// 0 when the stroke paints nothing.
func textStroke(cs *css.ComputedStyle) (float64, css.Color) {
	w := cs.WebkitTextStrokeWidth
	if !(w > 0) || math.IsInf(w, 0) {
		return 0, css.Color{}
	}
	c := cs.WebkitTextStrokeColor
	if c.Current {
		c = cs.Color // ::first-line may have changed color after resolution
	}
	if c.IsTransparent() {
		return 0, css.Color{}
	}
	return w, c
}

// strokeBeforeFill reports whether paint-order puts the stroke under the
// fill (Chromium honors paint-order for HTML text): listed keywords come
// first, omitted ones follow in the default order fill, stroke, markers.
func strokeBeforeFill(order string) bool {
	if order == "" || order == "normal" {
		return false
	}
	for _, k := range strings.Fields(order) {
		switch k {
		case "stroke":
			return true
		case "fill":
			return false
		}
	}
	return false
}

// fillStrokeRun fills a run with fill and, when sw > 0, strokes its glyph
// outlines (stroke centered on the outline) in stroke, in paint order.
func (p *painter) fillStrokeRun(fr *frag, origin geom.Point, fill css.Color, sw float64, stroke css.Color, strokeFirst bool) {
	if strokeFirst {
		p.strokeRun(fr, origin, sw, stroke)
	}
	if p.c.VectorSink() != nil && len(fr.glyphs) > 0 && !fill.IsTransparent() {
		// vector output (PDF): pass the source text so it stays
		// extractable
		src := fragSource(fr)
		if fr.cbase >= 0 && fr.cbase <= fr.end && fr.end <= len(src) {
			src = src[fr.cbase:fr.end]
		} else {
			src = ""
		}
		text.DrawTextSource(p.c, fr.glyphs, src, origin, solid(fill))
	} else {
		p.drawRun(fr, origin, fill)
	}
	if !strokeFirst {
		p.strokeRun(fr, origin, sw, stroke)
	}
}

// strokeRun strokes the glyph outlines of a run (-webkit-text-stroke):
// miter joins with Skia's default limit 4 and butt caps, as Blink.
func (p *painter) strokeRun(fr *frag, origin geom.Point, sw float64, col css.Color) {
	if len(fr.glyphs) == 0 || !(sw > 0) || col.IsTransparent() {
		return
	}
	text.StrokeText(p.c, fr.glyphs, origin, gfx.StrokeStyle{Width: sw, Join: gfx.MiterJoin, MiterLimit: 4}, solid(col))
}

// hasColorGlyphs reports whether a run contains color glyphs (emoji):
// DrawText paints those with their own colors, so a shadow must be cast
// from their silhouette (shadowRun) rather than by redrawing them.
func hasColorGlyphs(gs text.Glyphs) bool {
	for _, g := range gs {
		if g.Face != nil && text.IsColorGlyph(g.Face, g.ID) {
			return true
		}
	}
	return false
}

// shadowRun draws a blurred text shadow using the canvas shadow with the
// text itself drawn far outside the clip.
func (p *painter) shadowRun(fr *frag, origin geom.Point, s css.Shadow) {
	if len(fr.glyphs) == 0 {
		return
	}
	m := p.c.Transform()
	sc := p.deviceScale()
	cb := p.c.ClipBounds()
	k := (cb.W()+cb.H())/sc + fr.w + 6*s.Blur + 100
	p.c.Save()
	d := m.ApplyVec(geom.Pt(s.OffsetX-k, s.OffsetY))
	p.c.SetShadow(gfx.Shadow{OffsetX: d.X, OffsetY: d.Y, Blur: s.Blur * sc, Color: nrgba(s.Color)})
	text.DrawText(p.c, fr.glyphs, geom.Pt(origin.X+k, origin.Y), solid(css.Color{R: s.Color.R, G: s.Color.G, B: s.Color.B, A: 255}))
	p.c.Restore()
}

func (p *painter) paintDecorations(it *ditem, dx, dy float64, col *css.Color) {
	p.paintDecorationsKind(it, dx, dy, col, css.TextDecorationUnderline|css.TextDecorationOverline|css.TextDecorationLineThrough)
}

// paintDecorationsKind paints the text decorations of a fragment whose
// lines are in mask.
func (p *painter) paintDecorationsKind(it *ditem, dx, dy float64, override *css.Color, mask css.TextDecorationLine) {
	fr := it.fr
	if len(fr.decos) == 0 || fr.w <= 0 {
		return
	}
	f := fr.font
	if f == nil {
		return
	}
	x0 := it.ox + fr.x + dx
	x1 := x0 + fr.w
	base := it.oy + fr.baseline + dy
	for _, d := range fr.decos {
		col := d.color
		if override != nil {
			col = *override
		}
		if col.IsTransparent() {
			continue
		}
		// Geometry as in Blink (TextDecorationInfo, DrawLineForText): the
		// auto thickness is font-size/10, explicit thicknesses are rounded,
		// the painted band is the thickness truncated to whole device
		// pixels with its top edge rounded to the pixel grid.
		th := math.Max(1, f.size/10)
		if d.thickness > 0 {
			th = math.Max(1, math.Round(d.thickness))
		}
		sc := p.deviceScale()
		band := math.Max(1, math.Floor(th*sc)) / sc
		snap := func(y float64) float64 { return math.Floor(y*sc+0.5) / sc }
		asc := f.ascent
		lines := d.line & mask
		if lines&css.TextDecorationUnderline != 0 {
			y := base + math.Round(d.offset)
			if d.offAuto {
				y = base + math.Max(1, math.Ceil(th/2))
			}
			p.decoBand(x0, x1, snap(y), band, d.style, col)
		}
		if lines&css.TextDecorationOverline != 0 {
			p.decoBand(x0, x1, snap(base-asc-band), band, d.style, col)
		}
		if lines&css.TextDecorationLineThrough != 0 {
			p.decoBand(x0, x1, snap(base-asc/3-th/2), band, d.style, col)
		}
	}
}

// decoBand draws a decoration line whose band starts at top.
func (p *painter) decoBand(x0, x1, top, th float64, style css.TextDecorationStyle, col css.Color) {
	if style == css.TextDecorationStyleSolid {
		if x1 > x0 {
			p.c.FillRect(geom.Rect{Min: geom.Pt(x0, top), Max: geom.Pt(x1, top+th)}, solid(col))
		}
		return
	}
	p.decoLine(x0, x1, top+th/2, th, style, col)
}

// decoLine draws a horizontal decoration line centered at y.
func (p *painter) decoLine(x0, x1, y, th float64, style css.TextDecorationStyle, col css.Color) {
	if x1 <= x0 {
		return
	}
	paint := solid(col)
	switch style {
	case css.TextDecorationStyleDouble:
		p.c.FillRect(geom.Rect{Min: geom.Pt(x0, y-th/2), Max: geom.Pt(x1, y+th/2)}, paint)
		y2 := y + th*2
		p.c.FillRect(geom.Rect{Min: geom.Pt(x0, y2-th/2), Max: geom.Pt(x1, y2+th/2)}, paint)
	case css.TextDecorationStyleDotted, css.TextDecorationStyleDashed:
		path := gfx.NewPath()
		path.MoveTo(x0, y)
		path.LineTo(x1, y)
		st := gfx.StrokeStyle{Width: th}
		if style == css.TextDecorationStyleDotted {
			st.Dash = []float64{th, th}
		} else {
			st.Dash = []float64{3 * th, 2 * th}
		}
		p.c.Stroke(path, st, paint)
	case css.TextDecorationStyleWavy:
		amp := math.Max(th, 1)
		wl := amp * 4
		path := gfx.NewPath()
		path.MoveTo(x0, y)
		n := 0
		for x := x0; x < x1 && n < 10000; x += wl {
			path.CubicTo(x+wl/4, y-amp*1.3, x+wl/4, y-amp*1.3, x+wl/2, y)
			path.CubicTo(x+3*wl/4, y+amp*1.3, x+3*wl/4, y+amp*1.3, x+wl, y)
			n++
		}
		p.c.Save()
		p.c.ClipRect(geom.Rect{Min: geom.Pt(x0, y-3*amp), Max: geom.Pt(x1, y+3*amp)})
		p.c.Stroke(path, gfx.StrokeStyle{Width: th}, paint)
		p.c.Restore()
	default:
		p.c.FillRect(geom.Rect{Min: geom.Pt(x0, y-th/2), Max: geom.Pt(x1, y+th/2)}, paint)
	}
}

// drawLabel draws a single line of text in style cs with its baseline at
// (x, y), clipped to nothing; returns the advance.
func (p *painter) drawLabel(cs *css.ComputedStyle, s string, x, y float64, col css.Color) float64 {
	if s == "" || p.t.lc == nil {
		return 0
	}
	f := p.t.lc.font(cs)
	if f.face == nil {
		return 0
	}
	g := p.t.lc.shape(cs, f, s, false, "")
	text.DrawText(p.c, g, geom.Pt(x, y), solid(col))
	return g.Width()
}

func (p *painter) labelWidth(cs *css.ComputedStyle, s string) float64 {
	if s == "" || p.t.lc == nil {
		return 0
	}
	f := p.t.lc.font(cs)
	if f.face == nil {
		return 0
	}
	return p.t.lc.shape(cs, f, s, false, "").Width()
}
