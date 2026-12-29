package layout

import (
	"math"

	"browser/css"
	"browser/gfx/text"
	"browser/layout/fc"
	"browser/layout/flex"
	"browser/layout/grid"
	"browser/layout/table"
)

// contentWidths returns b's min-content and max-content border-box widths
// ignoring its own width/min-width/max-width (fc.Item semantics).
func (l *lctx) contentWidths(b *Box, cbW float64) (float64, float64) {
	// the percentage-resolution height of b (see lctx.mmH): b's results
	// depend on it only when b's own sizes are percentages of it; its
	// definite content height is the basis of its children
	basis, hasBasis := l.mmH, l.mmHOK
	if b.kind == kindInline || anonBlockFlow(b) {
		// inline boxes and anonymous blocks pass their basis on to their
		// content
		if hasBasis {
			return l.contentWidthsUncached(b, cbW, basis)
		}
	} else if hasBasis && dependsOnCBH(b.Style) {
		defer l.setBasisH(basis, hasBasis)
		l.setBasisH(l.childBasisH(b, basis))
		return l.contentWidthsUncached(b, cbW, basis)
	} else if ch, ok := l.childBasisH(b, -1); ok || hasBasis {
		defer l.setBasisH(basis, hasBasis)
		l.setBasisH(ch, ok)
	}
	// cached per containing block width (keyed, so that results do not
	// depend on the order of the queries: incremental.go)
	if m := b.mm; m != nil {
		if cbW < 0 {
			if m.gen == l.gen {
				return m.min, m.max
			}
		} else if m.gen2 == l.gen && m.cbW2 == cbW {
			return m.min2, m.max2
		}
	}
	mn, mx := l.contentWidthsUncached(b, cbW, -1)
	l.storeMM(b, cbW, mn, mx)
	return mn, mx
}

// setBasisH sets the percentage-resolution height of intrinsic sizing.
func (l *lctx) setBasisH(h float64, ok bool) { l.mmH, l.mmHOK = h, ok }

// childBasisH returns the percentage-resolution height b gives its
// children during intrinsic sizing (its definite content height), given
// its own basis cbH (< 0: none). Grid items and table content resolve
// against their own areas: none.
func (l *lctx) childBasisH(b *Box, cbH float64) (float64, bool) {
	switch b.kind {
	case kindBlock, kindFlex, kindCell:
	default:
		return 0, false
	}
	if b.Style.Height.IsAuto() {
		return 0, false
	}
	h, ok := l.specH(b, cbH)
	if !ok {
		return 0, false
	}
	lo, hi := l.minMaxH(b, cbH)
	bp := fc.Border(b.Style).V() + fc.Padding(b.Style, 0).V()
	return math.Max(0, fc.ClampSize(h, lo, hi)-bp), true
}

// contentWidthsH is contentWidths for a box whose percentage-resolution
// height is cbH (< 0: indefinite).
func (l *lctx) contentWidthsH(b *Box, cbW, cbH float64) (float64, float64) {
	if cbH < 0 && !l.mmHOK {
		return l.contentWidths(b, cbW)
	}
	defer l.setBasisH(l.mmH, l.mmHOK)
	l.setBasisH(cbH, cbH >= 0)
	return l.contentWidths(b, cbW)
}

// contentWidthsForcedH computes b's intrinsic widths treating contentH (>= 0)
// as b's own definite content-box height for its children's percentage
// heights (used for stretched flex items during intrinsic sizing).
func (l *lctx) contentWidthsForcedH(b *Box, cbW, contentH float64) (float64, float64) {
	if contentH < 0 {
		return l.contentWidths(b, cbW)
	}
	defer l.setBasisH(l.mmH, l.mmHOK)
	l.setBasisH(contentH, true)
	return l.contentWidthsUncached(b, cbW, contentH)
}

// contentWidthsUncached computes contentWidths; basisH (< 0: none) is
// b's percentage-resolution height.
func (l *lctx) contentWidthsUncached(b *Box, cbW, basisH float64) (mn, mx float64) {
	l.depth++
	defer func() { l.depth-- }()
	l.work++
	l.t.tick()
	if l.depth > maxLayoutDepth {
		l.degraded++
		return 0, 0
	}
	if l.overBudget() {
		// Give untouched items one intrinsic measurement. Reuse it for
		// every basis so flex and table columns still have readable widths.
		l.degraded++
		if m := b.mm; m != nil {
			if m.gen == l.gen {
				return m.min, m.max
			}
			if m.gen2 == l.gen {
				return m.min2, m.max2
			}
		}
		l.storeMM(b, -1, 0, 0) // guard reentry
		defer func() { l.storeMM(b, -1, mn, mx) }()
	}
	bc := math.Max(cbW, 0)
	if cbW < 0 {
		bc = -1
	}
	bp := fc.Border(b.Style).H() + fc.Padding(b.Style, math.Max(bc, 0)).H()
	if b.kind == kindTable && b.Style.BorderCollapse == css.BorderCollapseCollapse {
		bp = fc.Border(b.Style).H()
	}
	if b.kind == kindCell && b.collapsedBorder {
		// collapsed borders: the cell's half of the winning borders
		bp = b.border.H() + fc.Padding(b.Style, math.Max(bc, 0)).H()
	}
	if inlineSizeContained(b) {
		// size / inline-size containment (container-type, contain): the
		// content does not contribute to the intrinsic inline size
		return bp, bp
	}
	switch b.kind {
	case kindReplaced:
		saved := b.border
		savedP := b.padding
		savedM := b.margin
		l.resolveEdges(b, math.Max(cbW, 0))
		sizeCBW := cbW
		if b.Style.Width.HasPercent() {
			sizeCBW = -1 // a percentage width behaves as auto here
		}
		// a ratio-only box contributes 0, except as a flex item, whose
		// content-based flex basis fills the container (as in Blink).
		// For a flex item, fc.Item.ContentWidths ignores the item's own
		// width/min-width/max-width (flex applies those itself, so min-width
		// must not inflate the flex base size).
		var w float64
		if b.Parent != nil && b.Parent.kind == kindFlex {
			w, _ = l.replacedFlexContentSize(b, sizeCBW, basisH)
		} else {
			w, _ = l.replacedSizeMode(b, sizeCBW, basisH, true)
		}
		b.border, b.padding, b.margin = saved, savedP, savedM
		// the min-content size of a replaced element is its natural size
		// even when it is compressible (contribution applies that, and
		// the flex automatic minimum uses this size, as in Blink). Form
		// controls with a percentage width have a compressed min-content
		// size there too.
		mn, mx = w, w
		if cw, ok := compressedMin(b); ok && compressibleControl(b.repl.kind) {
			mn = math.Min(compressedClamp(b.Style, cw), mx)
		}
		return mn, mx
	case kindBlock, kindCell, kindMarker:
		if hasInlineContent(b) {
			mn, mx = l.ifcMinMax(b, bc)
		} else {
			floatRun := 0.0
			for _, c := range b.Kids {
				if c.abspos {
					continue
				}
				cmn, cmx := l.contribution(c, -1)
				if c.float != css.FloatNone {
					if c.Style.Clear != css.ClearNone {
						floatRun = 0
					}
					floatRun += cmx
					mn = math.Max(mn, cmn)
					mx = math.Max(mx, floatRun)
					continue
				}
				if c.Style.Clear != css.ClearNone {
					floatRun = 0
				}
				mn = math.Max(mn, cmn)
				mx = math.Max(mx, cmx)
				if c.establishesBFC() {
					mx = math.Max(mx, floatRun+cmx)
				}
			}
		}
	case kindFlex, kindGrid:
		items := l.fcItems(b)
		c := fc.Container{Style: b.Style, ContentW: -1, ContentH: -1, MaxH: math.Inf(1), Tracks: l.gridMeter()}
		if b.kind == kindFlex {
			if ch, ok := l.childBasisH(b, basisH); ok {
				c.ContentH = ch
			}
			bpV := fc.Border(b.Style).V() + fc.Padding(b.Style, 0).V()
			lo, hi := l.minMaxH(b, basisH)
			c.MinH = math.Max(0, lo-bpV)
			if !math.IsInf(hi, 1) {
				c.MaxH = math.Max(0, hi-bpV)
			}
			mn, mx = flex.IntrinsicWidths(c, items)
		} else {
			bpV := fc.Border(b.Style).V() + fc.Padding(b.Style, 0).V()
			lo, hi := fc.MinMaxHeight(b.Style, basisH, bpV)
			if basisH < 0 && b.Style.MinHeight.HasPercent() {
				lo = bpV
			}
			if basisH < 0 && b.Style.MaxHeight.HasPercent() {
				hi = math.Inf(1)
			}
			if !b.Style.Height.IsAuto() {
				if h, ok := fc.Height(b.Style, basisH, bpV); ok {
					c.ContentH = math.Max(0, fc.ClampSize(h, lo, hi)-bpV)
				}
			}
			c.MinH = math.Max(0, lo-bpV)
			if !math.IsInf(hi, 1) {
				c.MaxH = math.Max(0, hi-bpV)
			}
			mn, mx = grid.IntrinsicWidths(c, items)
		}
	case kindTableWrapper:
		g := tableGrid(b)
		if g != nil {
			t, _ := l.buildTable(g)
			mn, mx = table.IntrinsicWidths(t, -1)
			if b.kind == kindTableWrapper {
				bp = 0 // the grid box includes its own border/padding
			}
		}
		for _, c := range b.Kids {
			if c.kind == kindTable {
				continue
			}
			cmn, _ := l.contribution(c, -1)
			mn = math.Max(mn, cmn)
		}
		mx = math.Max(mx, mn)
	case kindInline:
		mn, mx = l.ifcMinMax(b, bc)
	}
	mn = clampf(mn + bp)
	mx = clampf(math.Max(mx+bp, mn))
	return mn, mx
}

// storeMM caches b's intrinsic widths for containing block width cbW.
func (l *lctx) storeMM(b *Box, cbW, mn, mx float64) {
	m := b.mm
	if m == nil {
		m = &mmCache{}
		b.mm = m
	}
	if cbW < 0 {
		m.gen, m.min, m.max = l.gen, mn, mx
	} else {
		m.gen2, m.min2, m.max2, m.cbW2 = l.gen, mn, mx, cbW
	}
}

// contribution returns c's outer min/max-content contribution: its border
// box widths with its own width properties applied, plus margins.
func (l *lctx) contribution(c *Box, cbW float64) (float64, float64) {
	cs := c.Style
	m := 0.0
	if !cs.MarginLeft.HasPercent() {
		m += fc.LengthOr(cs.MarginLeft, 0, 0)
	}
	if !cs.MarginRight.HasPercent() {
		m += fc.LengthOr(cs.MarginRight, 0, 0)
	}
	if c.kind == kindTableWrapper || c.kind == kindReplaced {
		mn, mx := l.contentWidths(c, cbW)
		if w, ok := compressedMin(c); ok {
			mn = math.Min(compressedClamp(cs, w), mx)
		}
		return mn + m, mx + m
	}
	bp := fc.Border(cs).H() + fc.Padding(cs, 0).H()
	var mn, mx float64
	if w, ok := fc.Width(cs, -1, bp); ok && !cs.Width.HasPercent() {
		mn, mx = w, w
	} else if w, ok := ratioWidth(cs, bp, fc.Border(cs).V()+fc.Padding(cs, 0).V(), -1); ok {
		mn, mx = w, w
	} else if cs.Width.Unit == css.UnitMinContent {
		mn, _ = l.contentWidths(c, cbW)
		mx = mn
	} else {
		mn, mx = l.contentWidths(c, cbW)
	}
	lo, hi := fc.MinMaxWidth(cs, -1, bp)
	if cs.MaxWidth.HasPercent() {
		hi = math.Inf(1)
	}
	if cs.MinWidth.HasPercent() {
		lo = bp
	}
	mn = fc.ClampSize(mn, lo, hi)
	mx = fc.ClampSize(mx, lo, hi)
	return mn + m, mx + m
}

// compressedMin returns the border-box min-content contribution of a
// compressible replaced element (CSS Sizing 3 §5.2.2), before min/max-width
// and margins; ok=false when b is not compressible. This follows Blink:
// images, video, iframes, canvas, svg, ... are compressible when width or
// max-width is a percentage (calc() included) and then contribute only
// their border and padding. Text inputs, selects, textareas and the other
// non-button form controls are compressible only through width, whose
// percentages then resolve against zero. Buttons, checkboxes and radio
// buttons keep their content-based contribution.
func compressedMin(b *Box) (float64, bool) {
	if b.kind != kindReplaced || b.repl == nil {
		return 0, false
	}
	cs := b.Style
	bp := fc.Border(cs).H() + fc.Padding(cs, 0).H()
	switch k := b.repl.kind; {
	case k == replButton || k == replCheckbox || k == replRadio:
		return 0, false
	case compressibleControl(k):
		if !cs.Width.HasPercent() {
			return 0, false
		}
		w, ok := fc.Width(cs, 0, bp)
		if !ok {
			w = bp
		}
		return clampf(math.Max(w, bp)), true
	}
	if cs.Width.HasPercent() || cs.MaxWidth.HasPercent() {
		return clampf(bp), true
	}
	return 0, false
}

// compressibleControl reports the form controls that are compressible
// through a percentage width.
func compressibleControl(k replKind) bool {
	switch k {
	case replTextInput, replRange, replColor, replFile, replSelect, replTextarea, replMeter, replProgress:
		return true
	}
	return false
}

// compressedClamp applies min-width and (non-percentage) max-width to a
// compressed border-box min-content contribution w.
func compressedClamp(cs *css.ComputedStyle, w float64) float64 {
	bp := fc.Border(cs).H() + fc.Padding(cs, 0).H()
	lo, hi := fc.MinMaxWidth(cs, -1, bp)
	if cs.MinWidth.HasPercent() {
		lo = bp
	}
	if cs.MaxWidth.HasPercent() {
		hi = math.Inf(1)
	}
	return fc.ClampSize(w, lo, hi)
}

// ifcMinMax returns the min-content / max-content widths of the inline
// content of root (content box).
func (l *lctx) ifcMinMax(root *Box, cbW float64) (float64, float64) {
	if root.ifc == nil || root.ifc.items == nil {
		root.ifc = l.collectInline(root)
	}
	d := root.ifc
	if d.base != nil {
		d.items = d.base // intrinsic sizes ignore ::first-line styling
	}
	para := d.para
	l.shapeItems(d)
	var mn, mx float64
	// seg is the current unbreakable segment (min-content), line the
	// current forced line (max-content). Both sum each text item's part
	// rounded up to 1/64 px exactly as the line builder does (finish), so
	// a box sized to these widths holds its own text without overflowing
	// it by a rounding error (text-overflow: ellipsis).
	var seg, line runAcc
	floats := 0.0
	// text-indent is an edge at the start of the lines it applies to: the
	// first one and, with each-line, those after a forced break; hanging
	// inverts that (as in run). For min-content only the first segment
	// takes it (Chromium).
	ti := root.Style.TextIndent
	indV, _ := fc.Length(ti.Length, math.Max(cbW, 0))
	if indV != indV || math.Abs(indV) > 1e6 {
		indV = 0
	}
	first := holdsFirstLine(root)
	seed := func(a *runAcc, firstLine, forced bool) {
		if indV != 0 && (firstLine || ti.EachLine && forced) != ti.Hanging {
			a.edge(indV)
		}
	}
	// only a line or segment with content beyond its indent counts
	used := func(a *runAcc, s runAcc) bool { return a.done != s.done || a.cur != 0 || a.curText }
	var segSeed, lineSeed runAcc
	seed(&segSeed, first, false)
	seed(&lineSeed, first, false)
	seg, line = segSeed, lineSeed
	closeSeg := func() {
		if used(&seg, segSeed) {
			mn = math.Max(mn, seg.width())
		}
		segSeed = runAcc{}
		seg = segSeed
	}
	closeLine := func() {
		if used(&line, lineSeed) {
			mx = math.Max(mx, line.width())
		}
		lineSeed = runAcc{}
		seed(&lineSeed, false, true)
		line = lineSeed
	}
	var addText func(it *inlineItem, a, b int)
	addRun := func(it *inlineItem, a, b int) {
		if b <= a {
			return
		}
		w := it.textWidth(a, b)
		k := b
		// trim the trailing spaces the line builder hangs (not white-space:
		// pre ones, which stay in the line's width)
		hang := it.ws == css.WhiteSpaceCollapseCollapse || it.ws == css.WhiteSpaceCollapsePreserveBreaks || (it.ws == css.WhiteSpaceCollapsePreserve && !it.nowrap)
		for hang && k > a && para[k-1] == ' ' {
			k--
		}
		tr := it.textWidth(k, b)
		seg.add(w, tr, k == a)
		// a max-content line ends at a forced break or the end of the
		// block, where preserved spaces hang only if they don't fit
		if it.ws == css.WhiteSpaceCollapsePreserve {
			line.add(w, 0, false)
		} else {
			line.add(w, tr, k == a)
		}
	}
	addText = func(it *inlineItem, a, b int) {
		cs := it.style
		if b <= a || it.nowrap || cs.OverflowWrap != css.OverflowWrapAnywhere && cs.WordBreak != css.WordBreakBreakWord {
			addRun(it, a, b)
			return
		}
		// overflow-wrap: anywhere (and word-break: break-word) breaks
		// between any two grapheme clusters for min-content
		s := para[a:b]
		prev := 0
		for _, g := range text.GraphemeBoundaries(s) {
			if g <= prev || g >= len(s) || it.insideCluster(a+g-it.start, para[it.start:it.end]) {
				continue
			}
			addRun(it, a+prev, a+g)
			closeSeg()
			prev = g
		}
		addRun(it, a+prev, b)
	}
	// A break opportunity at the end of a text item or atomic inline is
	// taken only after the closing edges that follow it: the inline-end
	// padding/border/margin of a box stays on the line of its last
	// content (the end of the paragraph is such a break too, so the last
	// span's end padding must not start a line of its own).
	var pendAllowed, pendMandatory bool
	takePending := func() {
		if pendAllowed {
			closeSeg()
		}
		if pendMandatory {
			closeLine()
		}
		pendAllowed, pendMandatory = false, false
	}
	k := 0
	for i := range d.items {
		it := &d.items[i]
		seg.flush()
		line.flush()
		if it.kind != itClose && it.kind != itAbs {
			// out-of-flow boxes take no room: a trailing abspos child
			// must not push the closing edges past the break (faz.net
			// navigation with an absolute underline)
			takePending()
		}
		switch it.kind {
		case itText, itBR:
			if it.kind == itText {
				l.shapeItem(it, para)
			}
			pos := it.start
			for k < len(d.breaks) && d.breaks[k].Pos <= it.end {
				bpos := d.breaks[k].Pos
				if bpos > pos {
					if it.kind == itText {
						addText(it, pos, bpos)
					}
					pos = bpos
				}
				if bpos == it.end && it.kind == itText {
					pendAllowed = pendAllowed || d.allowed[k]
					pendMandatory = pendMandatory || d.breaks[k].Mandatory
					k++
					continue
				}
				if d.allowed[k] {
					closeSeg()
				}
				if d.breaks[k].Mandatory {
					closeLine()
				}
				k++
			}
			if pos < it.end && it.kind == itText {
				addText(it, pos, it.end)
			}
		case itOpen, itClose:
			b := it.box
			cs := b.Style
			e := 0.0
			if it.kind == itOpen {
				e = fc.LengthOr(cs.MarginLeft, math.Max(cbW, 0), 0) + fc.Border(cs).Left + fc.LengthOr(cs.PaddingLeft, math.Max(cbW, 0), 0)
			} else {
				e = fc.LengthOr(cs.MarginRight, math.Max(cbW, 0), 0) + fc.Border(cs).Right + fc.LengthOr(cs.PaddingRight, math.Max(cbW, 0), 0)
			}
			seg.edge(e)
			line.edge(e)
		case itAtomic:
			cmn, cmx := l.contribution(it.box, cbW)
			seg.edge(cmn)
			line.edge(cmx)
			for k < len(d.breaks) && d.breaks[k].Pos <= it.end {
				if d.breaks[k].Pos == it.end {
					pendAllowed = pendAllowed || d.allowed[k]
					pendMandatory = pendMandatory || d.breaks[k].Mandatory
				} else if d.breaks[k].Pos > it.start {
					if d.allowed[k] {
						closeSeg()
					}
					if d.breaks[k].Mandatory {
						closeLine()
					}
				}
				k++
			}
		case itFloat:
			cmn, cmx := l.contribution(it.box, cbW)
			mn = math.Max(mn, cmn)
			floats += cmx
		case itBlock:
			closeSeg()
			closeLine()
			cmn, cmx := l.contribution(it.box, cbW)
			mn = math.Max(mn, cmn)
			mx = math.Max(mx, cmx)
			for k < len(d.breaks) && d.breaks[k].Pos <= it.end {
				k++
			}
		}
	}
	closeSeg()
	closeLine()
	mx += floats
	return mn, math.Max(mn, mx)
}

// runAcc sums the inline sizes of one line (or unbreakable segment) for
// intrinsic sizing, rounding each text item's part up to 1/64 px like the
// line builder, and trimming trailing spaces the way it hangs them.
type runAcc struct {
	done      float64 // finished parts (rounded text items, edges, atomics)
	doneTrail float64 // how much of done trailing spaces would trim away
	cur       float64 // unrounded width of the current text item's part
	curTrail  float64 // its trailing spaces
	curText   bool    // it holds more than spaces
}

// add appends a run of the current text item: w wide, the last tr of it
// trailing spaces; space says the run is only spaces.
func (a *runAcc) add(w, tr float64, space bool) {
	a.cur += w
	if space {
		a.curTrail += w
	} else {
		a.curTrail = tr
		a.curText = true
	}
}

// flush ends the current text item's part.
func (a *runAcc) flush() {
	if a.cur == 0 && !a.curText {
		return
	}
	r := ceilLU(a.cur)
	if a.curText {
		a.doneTrail = r - ceilLU(a.cur-a.curTrail)
	} else {
		a.doneTrail += r
	}
	a.done += r
	a.cur, a.curTrail, a.curText = 0, 0, false
}

// edge appends a non-text inline size (inline box edges, atomic inlines).
func (a *runAcc) edge(e float64) {
	a.flush()
	a.done += e
	a.doneTrail = 0
}

// width is the inline size with trailing spaces trimmed.
func (a *runAcc) width() float64 {
	if a.curText {
		return a.done + ceilLU(a.cur-a.curTrail)
	}
	return a.done - a.doneTrail
}
