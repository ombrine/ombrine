package grid

import (
	"browser/css"
	"browser/layout/fc"
)

// alignKind is a resolved self-alignment in logical terms.
type alignKind uint8

const (
	alStart alignKind = iota
	alEnd
	alCenter
	alStretch
	alBaseline
	alLastBaseline
)

// resolveJustify resolves justify-self (auto → justify-items) to a
// logical alignment.
func (g *grid) resolveJustify(it *gItem) (alignKind, bool) {
	a := it.cs.JustifySelf
	if a.Keyword == css.AlignKeywordAuto {
		a = g.cs.JustifyItems
		if a.Keyword == css.AlignKeywordLegacy || a.Keyword == css.AlignKeywordAuto {
			a.Keyword = css.AlignKeywordNormal
		}
	}
	switch a.Keyword {
	case css.AlignKeywordNormal:
		// sized as a block-level box in the inline axis (CSS Grid §6.6):
		// non-replaced boxes fill the area even with a preferred aspect
		// ratio; replaced boxes keep their natural width
		if !it.it.IsReplaced() && it.cs.Width.IsAuto() {
			return alStretch, a.Safe
		}
		return alStart, a.Safe
	case css.AlignKeywordStretch:
		return alStretch, a.Safe
	case css.AlignKeywordCenter, css.AlignKeywordAnchorCenter:
		return alCenter, a.Safe
	case css.AlignKeywordEnd, css.AlignKeywordFlexEnd, css.AlignKeywordLastBaseline:
		return alEnd, a.Safe
	case css.AlignKeywordSelfStart:
		if it.cs.Direction != g.cs.Direction {
			return alEnd, a.Safe
		}
		return alStart, a.Safe
	case css.AlignKeywordSelfEnd:
		if it.cs.Direction != g.cs.Direction {
			return alStart, a.Safe
		}
		return alEnd, a.Safe
	case css.AlignKeywordLeft:
		if g.rtl {
			return alEnd, a.Safe
		}
		return alStart, a.Safe
	case css.AlignKeywordRight:
		if g.rtl {
			return alStart, a.Safe
		}
		return alEnd, a.Safe
	}
	return alStart, a.Safe
}

// resolveAlign resolves align-self (auto → align-items).
func (g *grid) resolveAlign(it *gItem) (alignKind, bool) {
	a := it.cs.AlignSelf
	if a.Keyword == css.AlignKeywordAuto {
		a = g.cs.AlignItems
	}
	switch a.Keyword {
	case css.AlignKeywordNormal:
		if !it.it.IsReplaced() && !validRatio(it.it.AspectRatio()) && it.cs.Height.IsAuto() {
			return alStretch, a.Safe
		}
		return alStart, a.Safe
	case css.AlignKeywordStretch:
		return alStretch, a.Safe
	case css.AlignKeywordCenter, css.AlignKeywordAnchorCenter:
		return alCenter, a.Safe
	case css.AlignKeywordEnd, css.AlignKeywordFlexEnd, css.AlignKeywordSelfEnd:
		return alEnd, a.Safe
	case css.AlignKeywordBaseline:
		return alBaseline, a.Safe
	case css.AlignKeywordLastBaseline:
		return alLastBaseline, a.Safe
	}
	return alStart, a.Safe
}

// alignOffset returns the offset of an item inside free space, honoring
// auto margins (which absorb positive free space first).
func alignOffset(k alignKind, free float64, safe, autoStart, autoEnd bool) float64 {
	if autoStart || autoEnd {
		if free > 0 {
			switch {
			case autoStart && autoEnd:
				return free / 2
			case autoStart:
				return free
			}
		}
		// Auto margins absorb positive free space and resolve to zero on
		// overflow, ignoring justify-self / align-self (CSS Grid §10.2).
		return 0
	}
	var off float64
	switch k {
	case alEnd:
		off = free
	case alCenter:
		off = free / 2
	}
	if safe && free < 0 {
		off = 0
	}
	return off
}

// trackPositions computes the start offset of each track, applying the
// content-distribution property (justify-content / align-content).
// Collapsed tracks have zero size and their gutters collapse.
func trackPositions(tr []track, gap, size float64, al css.Alignment, justify, rtl bool) []float64 {
	n := 0
	total := 0.0
	for i := range tr {
		total += tr[i].base
		if !tr[i].collapsed {
			n++
		}
	}
	if n > 1 {
		total += gap * float64(n-1)
	}
	free := size - total
	off, extra := 0.0, 0.0
	switch al.Keyword {
	case css.AlignKeywordEnd, css.AlignKeywordFlexEnd, css.AlignKeywordLastBaseline:
		off = free
	case css.AlignKeywordCenter:
		off = free / 2
	case css.AlignKeywordLeft:
		if justify && rtl {
			off = free
		}
	case css.AlignKeywordRight:
		if justify && !rtl {
			off = free
		}
	case css.AlignKeywordSpaceBetween:
		if free > 0 && n > 1 {
			extra = free / float64(n-1)
		}
	case css.AlignKeywordSpaceAround:
		if free > 0 && n > 0 {
			extra = free / float64(n)
			off = extra / 2
		}
	case css.AlignKeywordSpaceEvenly:
		if free > 0 && n > 0 {
			extra = free / float64(n+1)
			off = extra
		}
	}
	if al.Safe && free < 0 {
		off = 0
	}
	pos := make([]float64, len(tr))
	p := off
	first := true
	for i := range tr {
		if !tr[i].collapsed {
			if !first {
				p += gap + extra
			}
			first = false
		}
		p = fc.Clamp(p)
		pos[i] = p
		p += tr[i].base
	}
	return pos
}
