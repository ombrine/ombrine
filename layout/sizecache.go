package layout

import "browser/css"

// Size-only layout cache hits (cachedLayout, incremental.go).
//
// Grid and flex containers measure an item (indefinite height) and then
// lay it out again at its stretched height, which is very often the
// height the measurement produced (the tallest item of a row). A block
// container whose children do not refer to its height lays out the same
// way at a forced height equal to its auto height, so the second layout
// can reuse the first (Chromium: a size-only change of a box with no
// percentage-height descendants). The containing block height cbH only
// matters to a box whose own sizes refer to it.

// sizeOnlyHit reports whether e, recorded with other cbH / forcedH
// inputs, also describes the layout of b with cbH and forcedH. The other
// inputs of e must match already.
func (l *lctx) sizeOnlyHit(b *Box, e *layoutEntry, cbH, forcedH float64) bool {
	if b.kind != kindBlock || b.abspos || b.Parent == nil || l.quirks || b.mc() != nil || isMulticol(b) {
		return false
	}
	if lineClampBox(b.Style) || b.marker() != nil {
		return false
	}
	if !b.establishesBFC() {
		// collapsing margins and float containment depend on forcedH; a
		// cbH-only change does not reach a block whose own sizes do not
		// refer to cbH: its children's containing block height is its own
		// (definite or not) height, never cbH (except anonymous blocks in
		// block flow). The body text of an article in a stretched grid or
		// flex item is laid out once, not again at the stretched height.
		return e.forcedH == forcedH && !anonBlockFlow(b) && !dependsOnCBH(b.Style) && !stretchHeights(b.Style)
	}
	if e.cbH != cbH && (dependsOnCBH(b.Style) || stretchHeights(b.Style)) {
		return false
	}
	if e.forcedH != forcedH {
		// the layout at forced height h equals the auto-height layout
		// that produced h
		if forcedH < 0 || e.forcedH >= 0 || e.h != forcedH {
			return false
		}
		if kidsUseCBH(b, 0) {
			return false
		}
	}
	return true
}

// kidsUseCBH reports whether a child of b (or an atomic inline inside
// its inline boxes, or a child of an anonymous block in block flow) has
// sizes that refer to its containing block height, which b's forced
// height makes definite.
func kidsUseCBH(b *Box, depth int) bool {
	if depth > maxBoxDepth {
		return true
	}
	for _, c := range b.Kids {
		switch {
		case c.abspos:
			// containing block heights of abspos boxes are used heights,
			// equal in both layouts
			continue
		case c.kind == kindText || c.kind == kindBR || c.kind == kindWBR:
			continue
		case c.kind == kindInline || anonBlockFlow(c):
			// an anonymous block is skipped when its content resolves
			// percentage heights (block.go): a height:100% inline-block
			// next to a block sibling uses b's height
			if kidsUseCBH(c, depth+1) {
				return true
			}
			continue
		}
		if c.Style == nil || dependsOnCBH(c.Style) || stretchHeights(c.Style) || wrappedDependsOnCBH(c) {
			return true
		}
	}
	return false
}

// stretchHeights reports block-axis sizes that fill the containing block.
func stretchHeights(cs *css.ComputedStyle) bool {
	return cs.Height.Unit == css.UnitStretch || cs.MinHeight.Unit == css.UnitStretch || cs.MaxHeight.Unit == css.UnitStretch
}
