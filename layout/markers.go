package layout

import (
	"math"

	"browser/css"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout/fc"
)

// markerSym is a list marker symbol (list-style-type disc, circle or
// square). Blink does not draw these with the font's glyphs: it paints a
// shape sized from the font's ascent (ListMarker::RelativeSymbolMarkerRect)
// in a box of fixed geometry, and so do we.
type markerSym uint8

const (
	symNone markerSym = iota
	symDisc
	symCircle
	symSquare
)

func symbolOf(name string) markerSym {
	switch name {
	case "disc":
		return symDisc
	case "circle":
		return symCircle
	case "square":
		return symSquare
	}
	return symNone
}

// symbolMetrics returns, for a marker font, the symbol's size and its top
// relative to the text top (baseline - ascent), in whole pixels as Blink
// computes them from the rounded ascent.
func symbolMetrics(f *fontInfo) (size, top float64) {
	asc := int(math.Round(f.ascent))
	if asc < 0 {
		asc = 0
	}
	bw := (asc*2/3 + 1) / 2
	return float64(bw), float64(3 * (asc - asc*2/3) / 2)
}

// symbolItem gives a symbol marker item its Blink width: the symbol plus
// 2px (ListMarker::WidthOfSymbol); inside markers also take Blink's
// inline margins (-1px before, 1em after). The advance sits on the symbol
// character so that the trailing space neither hangs nor wraps.
func (l *lctx) symbolItem(it *inlineItem, s string) {
	f := it.font
	bw, _ := symbolMetrics(f)
	w := bw + 2
	if !outsideMarker(it.box) {
		w += -1 + f.size
	}
	it.glyphs = nil
	it.cum = make([]float64, len(s)+1)
	for i := 1; i <= len(s); i++ {
		it.cum[i] = w
	}
}

// outsideMarker reports whether text box b is the content of an outside
// list marker.
func outsideMarker(b *Box) bool {
	for p := b.Parent; p != nil; p = p.Parent {
		if p.kind == kindMarker {
			return true
		}
		if p.pseudo != css.PseudoMarker {
			return false
		}
	}
	return false
}

// symbolMarkerOffset returns, for an outside marker box holding only a
// symbol, the distance from the list item's content edge to the marker's
// start edge (Blink's InlineMarginsForOutside: ascent*2/3 + 8px).
func (l *lctx) symbolMarkerOffset(m *Box) (float64, bool) {
	if len(m.Kids) != 1 || m.Kids[0].symbol == symNone {
		return 0, false
	}
	f := l.font(m.Kids[0].Style)
	asc := int(math.Round(f.ascent))
	return float64(asc*2/3 + 8), true
}

// paintSymbol paints a disc, circle or square list marker.
func (p *painter) paintSymbol(it *ditem) {
	fr := it.fr
	cs := fr.style
	if cs == nil {
		cs = it.box.Style
	}
	f := fr.font
	if f == nil || cs.Color.IsTransparent() {
		return
	}
	bw, top := symbolMetrics(f)
	if bw <= 0 {
		return
	}
	x := it.ox + fr.x + 1
	inside := fr.box != nil && !outsideMarker(fr.box)
	if inside {
		x = it.ox + fr.x
	}
	if fr.level%2 == 1 || cs.Direction == css.DirectionRtl {
		x = it.ox + fr.x + fr.w - (x - it.ox - fr.x) - bw
		if inside {
			x = it.ox + fr.x + fr.w - f.size - bw
		}
	}
	y := it.oy + fr.baseline - math.Round(f.ascent) + top
	r := geom.RectXYWH(x, y, bw, bw)
	paint := solid(cs.Color)
	switch fr.symbol {
	case symSquare:
		p.c.FillRect(r, paint)
	case symDisc:
		path := gfx.NewPath()
		path.Ellipse(x+bw/2, y+bw/2, bw/2, bw/2, 0, 0, 2*math.Pi, false)
		p.c.Fill(path, gfx.NonZero, paint)
	case symCircle:
		path := gfx.NewPath()
		path.Ellipse(x+bw/2, y+bw/2, bw/2, bw/2, 0, 0, 2*math.Pi, false)
		p.c.Stroke(path, gfx.StrokeStyle{Width: 1}, paint)
	}
}

// markerExtent lays out an outside marker's content and returns its
// line box extent relative to its first baseline.
func (l *lctx) markerExtent(m *Box) (top, bot float64, ok bool) {
	m.W = 1e6
	m.border, m.padding, m.margin = fc.Edges{}, fc.Edges{}, fc.Edges{}
	m.lines = nil
	m.ifc = nil
	l.layoutInlineContent(m, &bfc{}, 0, 0, -1)
	if len(m.lines) == 0 {
		return 0, 0, false
	}
	base := m.lines[0].baseline
	h := 0.0
	for _, ln := range m.lines {
		h = math.Max(h, ln.y+ln.h)
	}
	return -base, h - base, true
}
