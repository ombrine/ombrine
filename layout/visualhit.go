package layout

import (
	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout/fc"
)

// VisualHitTest returns the topmost DOM node that visibly paints at
// document point (x, y) in paint order, honoring the clip chain and
// stacking order but ignoring pointer-events. Boxes that paint nothing
// visible at (x, y) (transparent background without a visible border at
// that point, opacity: 0 groups, visibility: hidden) are skipped. Used by
// embedder security checks (e.g. autofill occlusion) that must detect
// opaque overlays with pointer-events: none.
func (t *Tree) VisualHitTest(x, y float64) (*dom.Node, geom.Point) {
	if t == nil || t.displayList() == nil || !finite(x) || !finite(y) {
		return t.missNode(x, y)
	}
	items := t.dl.items
	// Mark items inside any fully transparent effect group (opacity: 0 or
	// filter: opacity(0)) so they do not occlude content behind them.
	var invisible []bool
	hideDepth := 0
	for i := range items {
		it := &items[i]
		switch it.kind {
		case dPush:
			if hideDepth > 0 {
				hideDepth++
			} else if visualGroupHidden(it) {
				hideDepth = 1
				if invisible == nil {
					invisible = make([]bool, len(items))
				}
			}
		case dPop:
			if hideDepth > 0 {
				hideDepth--
			}
		default:
			if hideDepth > 0 {
				invisible[i] = true
			}
		}
	}
	gen := t.queryGen()
	pt := geom.Pt(x, y)
	for i := len(items) - 1; i >= 0; i-- {
		if invisible != nil && invisible[i] {
			continue
		}
		it := &items[i]
		b, local, inner, ok := t.visualHitItem(it, pt, gen)
		if !ok {
			continue
		}
		if inner != nil {
			return inner, local
		}
		return nodeOf(b), local
	}
	return t.missNode(x, y)
}

func visualGroupHidden(it *ditem) bool {
	if it.opacity <= 0 {
		return true
	}
	for _, f := range it.filters {
		if f.Kind == css.FilterOpacity && f.Amount <= 0 {
			return true
		}
	}
	return false
}

func (t *Tree) visualHitItem(it *ditem, pt geom.Point, gen int) (*Box, geom.Point, *dom.Node, bool) {
	switch it.kind {
	case dBox, dInlineBox, dText, dReplaced:
	default:
		return nil, geom.Point{}, nil, false
	}
	b := it.box
	if b == nil {
		return nil, geom.Point{}, nil, false
	}
	if it.kind == dText {
		if !visualTextPaints(it) {
			return nil, geom.Point{}, nil, false
		}
	} else if b.Style == nil || !visible(b) {
		return nil, geom.Point{}, nil, false
	}
	inv, ok := invertFast(it.sp.worldMatrix(gen))
	if !ok {
		return nil, geom.Point{}, nil, false
	}
	lp := applyInv(inv, pt)
	if !rectContains(it.rect, lp) {
		return nil, geom.Point{}, nil, false
	}
	if it.kind == dBox || it.kind == dReplaced {
		radii := borderRadii(b.Style, b.W, b.H)
		if !radii.IsZero() && !inRoundRect(it.rect, radii, lp) {
			return nil, geom.Point{}, nil, false
		}
	}
	switch it.kind {
	case dBox:
		if !visualBoxPaintsAt(it, b.border, lp) {
			return nil, geom.Point{}, nil, false
		}
	case dInlineBox:
		bw := b.border
		if it.fr != nil {
			if !it.fr.startEdge {
				bw.Left = 0
			}
			if !it.fr.endEdge {
				bw.Right = 0
			}
		}
		if !visualBoxPaintsAt(it, bw, lp) {
			return nil, geom.Point{}, nil, false
		}
	}
	if !t.inClipChain(it.clip, pt, gen) {
		return nil, geom.Point{}, nil, false
	}
	local := geom.Pt(lp.X-b.ax, lp.Y-b.ay)
	if it.kind == dReplaced && b.repl != nil && b.repl.kind == replSVG && SVGHitTest != nil && b.Node != nil {
		g := makeGeom(b.Style, borderRect(b), b.border, b.padding)
		if n := t.svgHitTest(b.Node, g.content, lp); n != nil {
			return b, local, n, true
		}
	}
	return b, local, nil, true
}

func visualTextPaints(it *ditem) bool {
	fr := it.fr
	if fr == nil || (len(fr.glyphs) == 0 && fr.symbol == 0) {
		return false
	}
	cs := fr.style
	if cs == nil {
		cs = it.box.Style
	}
	if cs == nil || cs.Visibility != css.VisibilityVisible {
		return false
	}
	col := cs.Color
	if !cs.WebkitTextFillColor.Current {
		col = cs.WebkitTextFillColor
	}
	if !col.IsTransparent() {
		return true
	}
	if sw, _ := textStroke(cs); sw > 0 {
		return true
	}
	for _, s := range cs.TextShadow {
		if !s.Color.IsTransparent() {
			return true
		}
	}
	return false
}

func visualBoxPaintsAt(it *ditem, bw fc.Edges, lp geom.Point) bool {
	b := it.box
	cs := b.Style
	if cs.Appearance != css.AppearanceNone || cs.BorderImageSource != nil || len(cs.BackdropFilter) > 0 {
		return true
	}
	if it.opacity != -1 && hasBackground(cs) {
		return true
	}
	for _, s := range cs.BoxShadow {
		if s.Inset && !s.Color.IsTransparent() {
			return true
		}
	}
	g := makeGeom(cs, it.rect, bw, b.padding)
	inPad := rectContains(g.padding, lp) && (g.rPadding.IsZero() || inRoundRect(g.padding, g.rPadding, lp))
	if inPad {
		return false
	}
	sides := borderSides(cs, g.bw)
	if lp.Y < g.padding.Min.Y && sides[0].visible() {
		return true
	}
	if lp.X >= g.padding.Max.X && sides[1].visible() {
		return true
	}
	if lp.Y >= g.padding.Max.Y && sides[2].visible() {
		return true
	}
	if lp.X < g.padding.Min.X && sides[3].visible() {
		return true
	}
	if !g.rPadding.IsZero() {
		for _, s := range sides {
			if s.visible() {
				return true
			}
		}
	}
	return false
}
