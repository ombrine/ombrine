// Package flex implements CSS Flexible Box Layout Level 1 on top of the
// formatting-context contract in package layout/fc.
//
// Only horizontal writing modes are supported (vertical writing modes are
// laid out as horizontal-tb). The implementation follows §9 of the spec:
// flex base sizes and hypothetical main sizes (§9.2), line collection
// (§9.3), the freeze loop for flexible lengths (§9.7), cross sizing with
// baseline alignment (§9.4), auto margins, justify-content, align-content
// and align-self (§9.5–9.6).
package flex

import (
	"math"
	"sort"

	"browser/css"
	"browser/layout/fc"
)

// Layout lays out the in-flow items of a flex container (absolutely
// positioned children are excluded by the caller) and positions them with
// SetPosition (border-box coordinates of the container, i.e. including
// c.OffsetX/OffsetY). Items are given in DOM order; Layout applies `order`.
func Layout(c fc.Container, items []fc.Item) fc.ContainerResult {
	st := newState(c)
	res := fc.ContainerResult{Baseline: math.NaN(), LastBaseline: math.NaN()}
	if len(items) == 0 {
		h := st.cbH
		if h < 0 {
			h = fc.ClampSize(0, st.minH, st.maxH)
		}
		res.ContentH = nonneg(h)
		return res
	}
	st.prepare(items)
	st.baseSizes()
	st.collectLines()
	st.determineMainSize()
	for _, ln := range st.lines {
		st.resolveFlexible(st.items[ln.start:ln.end])
	}
	st.crossSizes()
	if st.hasCollapsed {
		st.collapseItems()
	}
	st.alignLines()
	st.placeItems()
	return st.result(res)
}

// collapseItems runs the second pass of CSS Flexbox §4.4 for visibility:collapse
// flex items: each collapsed item turns into a zero-main-size strut preserving
// its original line's cross size, and lines/flexing/cross-sizing are recomputed.
func (st *state) collapseItems() {
	for _, ln := range st.lines {
		for _, f := range st.items[ln.start:ln.end] {
			if f.collapsed {
				f.strutCross = ln.cross
				f.hyp = 0
				f.base = 0
				f.target = 0
				f.mMainStart, f.mMainEnd = 0, 0
				f.autoMainStart, f.autoMainEnd = false, false
			}
		}
	}
	st.collapsePass = true
	if !st.row && st.cbH < 0 {
		st.mainSize = fc.Indefinite
	}
	st.collectLines()
	st.determineMainSize()
	for _, ln := range st.lines {
		st.resolveFlexible(st.items[ln.start:ln.end])
	}
	st.crossSizes()
}

// IntrinsicWidths returns the min-content and max-content widths of the
// container's content box (c.ContentW is ignored).
func IntrinsicWidths(c fc.Container, items []fc.Item) (minContent, maxContent float64) {
	st := newState(c)
	st.cbW = fc.Indefinite
	if len(items) == 0 {
		return 0, 0
	}
	if !st.row {
		return st.intrinsicColumnWidths(items)
	}
	return st.intrinsicRowWidths(items)
}

type rowEntry struct {
	baseMin, baseMax float64
	minC, maxC       float64
	lo, hi           float64
	grow, shrink     float64
	mH               float64
}

// intrinsicRowWidths computes the min-content and max-content widths of a row
// flex container per CSS Flexbox §9.9.1.
func (st *state) intrinsicRowWidths(items []fc.Item) (float64, float64) {
	gap := fc.Gap(st.cs.ColumnGap, fc.Indefinite)
	wrap := !st.singleLine
	entries := make([]rowEntry, 0, len(items))
	for _, it := range items {
		if it == nil {
			continue
		}
		cs := styleOf(it.Style())
		if cs.Visibility == css.VisibilityCollapse {
			continue
		}
		f := &item{it: it, cs: cs}
		f.m, f.autoM = fc.Margins(cs, fc.Indefinite)
		bp := fc.BorderPadding(cs, fc.Indefinite)
		f.bp = fc.Edges{Top: nonneg(bp.Top), Right: nonneg(bp.Right), Bottom: nonneg(bp.Bottom), Left: nonneg(bp.Left)}
		f.mainBP, f.crossBP = f.bp.H(), f.bp.V()
		f.grow, f.shrink = factor(cs.FlexGrow), factor(cs.FlexShrink)
		f.ratio = sanitizeRatio(it.AspectRatio())
		if f.ratio == 0 {
			f.ratio = sanitizeRatio(cs.AspectRatio.Ratio)
		}
		const top, bottom = 0, 2
		if st.crossRev {
			f.mCrossStart, f.mCrossEnd = f.m.Bottom, f.m.Top
			f.autoCrossStart, f.autoCrossEnd = f.autoM[bottom], f.autoM[top]
		} else {
			f.mCrossStart, f.mCrossEnd = f.m.Top, f.m.Bottom
			f.autoCrossStart, f.autoCrossEnd = f.autoM[top], f.autoM[bottom]
		}
		f.minCross, f.maxCross = fc.MinMaxHeight(cs, st.cbH, f.crossBP)
		specH, hasSpecH := fc.Height(cs, st.cbH, f.crossBP)
		f.crossAuto = !hasSpecH && cs.Height.Unit != css.UnitPercent && cs.Height.Unit != css.UnitCalc
		st.resolveAlign(f)

		var defCross float64
		var hasDefCross, stretched bool
		if hasSpecH {
			defCross, hasDefCross = fc.ClampSize(specH, f.minCross, f.maxCross), true
		} else if st.singleLine && st.cbH >= 0 && f.align == alignStretch && f.crossAuto && !f.autoCrossStart && !f.autoCrossEnd {
			defCross = nonneg(fc.ClampSize(st.cbH-f.m.V(), f.minCross, f.maxCross))
			hasDefCross, stretched = true, true
		}

		var rawMn, rawMx float64
		if stretched {
			rawMn, rawMx = fc.ContentWidthsForcedH(it, fc.Indefinite, math.Max(0, defCross-f.crossBP))
		} else if st.cbH >= 0 {
			rawMn, rawMx = fc.ContentWidthsH(it, fc.Indefinite, st.cbH)
		} else {
			rawMn, rawMx = it.ContentWidths(fc.Indefinite)
		}
		rawMn, rawMx = nonneg(rawMn), nonneg(rawMx)
		if rawMx < rawMn {
			rawMx = rawMn
		}
		f.minC, f.maxC, f.cwOK = rawMn, rawMx, true

		mn, mx := rawMn, rawMx
		if w, ok := fc.CompressedMinContent(it); ok {
			mn = math.Min(w, mx)
		}
		lo, hi := f.minMaxWidth(fc.Indefinite, -1)

		var specW float64
		var hasSpecW bool
		if cs.Width.Unit == css.UnitFitContent && cs.Width.Calc == nil {
			// width: fit-content keeps mn for min-content and mx for max-content
		} else if w, ok := f.widthProp(fc.Indefinite, -1); ok {
			specW, hasSpecW = w, true
		} else if f.ratio > 0 && hasDefCross {
			specW, hasSpecW = st.transfer(f, defCross), true
		}

		if cs.MinWidth.IsAuto() && !isScrollContainer(cs) {
			// Use compressed min-content mn here so compressible replaced
			// elements (e.g. img with max-width: 100%) keep their CSS Sizing 3
			// intrinsic min-width of 0 rather than applying natural-size auto
			// minimum during intrinsic sizing.
			cm := mn
			if f.ratio > 0 {
				if it.IsReplaced() && hasDefCross {
					cm = st.transfer(f, defCross)
				}
				if !cs.MinHeight.IsAuto() {
					cm = math.Max(cm, st.transfer(f, f.minCross))
				}
				if !math.IsInf(f.maxCross, 1) {
					cm = math.Min(cm, st.transfer(f, f.maxCross))
				}
			}
			if hasSpecW {
				cm = math.Min(cm, specW)
			} else if f.ratio > 0 && hasDefCross {
				cm = math.Min(cm, st.transfer(f, defCross))
			}
			cm = math.Min(cm, hi)
			lo = nonneg(math.Max(cm, lo))
		}

		fb := cs.FlexBasis
		var baseMin, baseMax float64
		switch {
		case fb.IsAuto():
			if hasSpecW {
				baseMin, baseMax = specW, specW
			} else if f.ratio > 0 && hasDefCross {
				t := st.transfer(f, defCross)
				baseMin, baseMax = t, t
			} else {
				// Content-based flex-basis uses min-content for min-content
				// sizing and max-content for max-content sizing (§9.9.1).
				baseMin, baseMax = mn, mx
			}
		case fb.Unit == css.UnitMinContent:
			baseMin, baseMax = mn, mn
		case fb.IsKeyword():
			if f.ratio > 0 && hasDefCross {
				t := st.transfer(f, defCross)
				baseMin, baseMax = t, t
			} else if fb.Unit == css.UnitContent || fb.Unit == css.UnitFitContent {
				baseMin, baseMax = mn, mx
			} else {
				baseMin, baseMax = mx, mx
			}
		default:
			if v, ok := fc.Length(fb, fc.Indefinite); ok {
				t := toBorderBox(cs, v, f.mainBP)
				baseMin, baseMax = t, t
			} else if f.ratio > 0 && hasDefCross {
				t := st.transfer(f, defCross)
				baseMin, baseMax = t, t
			} else {
				baseMin, baseMax = mn, mx
			}
		}
		baseMin = nonneg(math.Max(baseMin, f.mainBP))
		baseMax = nonneg(math.Max(baseMax, f.mainBP))

		var minC, maxC float64
		if fb.IsAuto() {
			if hasSpecW {
				minC, maxC = specW, specW
			} else {
				minC, maxC = mn, mx
			}
		} else {
			if hasSpecW {
				minC, maxC = math.Max(mn, specW), math.Max(mx, specW)
			} else {
				minC, maxC = mn, mx
			}
		}
		minC = fc.ClampSize(minC, lo, hi)
		maxC = fc.ClampSize(maxC, lo, hi)

		entries = append(entries, rowEntry{
			baseMin: baseMin, baseMax: baseMax, minC: minC, maxC: maxC,
			lo: lo, hi: hi,
			grow: f.grow, shrink: f.shrink,
			mH: f.m.H(),
		})
	}
	if len(entries) == 0 {
		return 0, 0
	}
	calc := func(isMin bool) float64 {
		baseOf := func(e rowEntry) float64 {
			if isMin {
				return e.baseMin
			}
			return e.baseMax
		}
		if wrap && isMin {
			var best float64
			for _, e := range entries {
				cb := fc.ClampSize(e.baseMin, e.lo, e.hi)
				c := e.minC
				if c > cb && e.grow == 0 {
					c = cb
				}
				if c < cb && e.shrink == 0 {
					c = cb
				}
				best = math.Max(best, nonneg(c+e.mH))
			}
			return best
		}
		var maxFrac, sumGrow float64
		for _, e := range entries {
			b := baseOf(e)
			c := e.maxC
			if isMin {
				c = e.minC
			}
			sumGrow += e.grow
			if c > b && e.grow > 0 {
				diff := c - b
				frac := diff / e.grow
				if e.grow < 1 {
					frac = diff * e.grow
				}
				if frac > maxFrac {
					maxFrac = frac
				}
			}
		}
		var sum float64
		if maxFrac > 0 {
			if sumGrow < 1 {
				for _, e := range entries {
					sum += fc.ClampSize(baseOf(e), e.lo, e.hi) + e.mH
				}
				sum += maxFrac
			} else {
				for _, e := range entries {
					sz := fc.ClampSize(baseOf(e)+maxFrac*e.grow, e.lo, e.hi)
					sum += sz + e.mH
				}
			}
		} else {
			for _, e := range entries {
				b := baseOf(e)
				c := e.maxC
				if isMin {
					c = e.minC
				}
				cb := fc.ClampSize(b, e.lo, e.hi)
				if c < cb && e.shrink > 0 {
					sum += c + e.mH
				} else {
					sum += cb + e.mH
				}
			}
		}
		gaps := gap * math.Max(float64(len(entries)-1), 0)
		return nonneg(sum + gaps)
	}
	mn, mx := calc(true), calc(false)
	if mx < mn {
		mx = mn
	}
	return mn, mx
}

// intrinsicColumnWidths computes the min-content and max-content widths of a
// column flex container, including multi-line column-wrap containers whose
// height or max-height is constrained (§9.9.2).
func (st *state) intrinsicColumnWidths(items []fc.Item) (float64, float64) {
	if st.singleLine || (st.cbH < 0 && math.IsInf(st.maxH, 1)) {
		var maxMin, maxMax float64
		for _, it := range items {
			if it == nil {
				continue
			}
			mn, mx := contribution(it, st.cbH)
			maxMin = math.Max(maxMin, mn)
			maxMax = math.Max(maxMax, mx)
		}
		maxMin, maxMax = nonneg(maxMin), nonneg(maxMax)
		if maxMax < maxMin {
			maxMax = maxMin
		}
		return maxMin, maxMax
	}
	// Multi-line column container with a definite height or max-height: break
	// items into lines in order-modified document order and sum each line's
	// cross width plus column gaps.
	st.items = make([]*item, 0, len(items))
	for _, it := range items {
		if it == nil {
			continue
		}
		st.items = append(st.items, &item{it: it, cs: styleOf(it.Style())})
	}
	if len(st.items) == 0 {
		return 0, 0
	}
	sort.SliceStable(st.items, func(i, j int) bool { return st.items[i].cs.Order < st.items[j].cs.Order })
	itemMin := make([]float64, len(st.items))
	itemMax := make([]float64, len(st.items))
	for i, f := range st.items {
		cs := f.cs
		f.m, f.autoM = fc.Margins(cs, fc.Indefinite)
		bp := fc.BorderPadding(cs, fc.Indefinite)
		f.bp = fc.Edges{Top: nonneg(bp.Top), Right: nonneg(bp.Right), Bottom: nonneg(bp.Bottom), Left: nonneg(bp.Left)}
		f.mainBP, f.crossBP = f.bp.V(), f.bp.H()
		f.grow, f.shrink = factor(cs.FlexGrow), factor(cs.FlexShrink)
		f.ratio = sanitizeRatio(f.it.AspectRatio())
		if f.ratio == 0 {
			f.ratio = sanitizeRatio(cs.AspectRatio.Ratio)
		}
		const top, right, bottom, left = 0, 1, 2, 3
		if st.mainRev {
			f.mMainStart, f.mMainEnd = f.m.Bottom, f.m.Top
			f.autoMainStart, f.autoMainEnd = f.autoM[bottom], f.autoM[top]
		} else {
			f.mMainStart, f.mMainEnd = f.m.Top, f.m.Bottom
			f.autoMainStart, f.autoMainEnd = f.autoM[top], f.autoM[bottom]
		}
		if st.crossRev {
			f.mCrossStart, f.mCrossEnd = f.m.Right, f.m.Left
			f.autoCrossStart, f.autoCrossEnd = f.autoM[right], f.autoM[left]
		} else {
			f.mCrossStart, f.mCrossEnd = f.m.Left, f.m.Right
			f.autoCrossStart, f.autoCrossEnd = f.autoM[left], f.autoM[right]
		}
		f.minMain, f.maxMain = fc.MinMaxHeight(cs, st.cbH, f.mainBP)
		f.minCross, f.maxCross = f.minMaxWidth(fc.Indefinite, -1)
		mn, mx := contribution(f.it, st.cbH)
		itemMin[i], itemMax[i] = mn, mx
		f.colW = nonneg(mx - f.m.H())
	}
	st.baseSizes()
	st.collectLines()
	crossGap := fc.Gap(st.cs.ColumnGap, fc.Indefinite)
	var sumMin, sumMax float64
	for _, ln := range st.lines {
		var lMin, lMax float64
		for i := ln.start; i < ln.end; i++ {
			lMin = math.Max(lMin, itemMin[i])
			lMax = math.Max(lMax, itemMax[i])
		}
		sumMin += lMin
		sumMax += lMax
	}
	gaps := crossGap * math.Max(float64(len(st.lines)-1), 0)
	sumMin = nonneg(sumMin + gaps)
	sumMax = nonneg(sumMax + gaps)
	if sumMax < sumMin {
		sumMax = sumMin
	}
	return sumMin, sumMax
}

// contribution returns the outer min-/max-content width contributions of an
// item (percentages resolve against an indefinite width, and cbH for height).
func contribution(it fc.Item, cbH float64) (float64, float64) {
	f := &item{it: it, cs: styleOf(it.Style())}
	f.m, _ = fc.Margins(f.cs, fc.Indefinite)
	f.bp = fc.BorderPadding(f.cs, fc.Indefinite)
	f.bp = fc.Edges{Top: nonneg(f.bp.Top), Right: nonneg(f.bp.Right), Bottom: nonneg(f.bp.Bottom), Left: nonneg(f.bp.Left)}
	var mn, mx float64
	if cbH >= 0 {
		mn, mx = fc.ContentWidthsH(it, fc.Indefinite, cbH)
		mn, mx = nonneg(mn), nonneg(mx)
		if mx < mn {
			mx = mn
		}
		f.minC, f.maxC, f.cwOK = mn, mx, true
	} else {
		mn, mx = f.cw(fc.Indefinite)
	}
	if w, ok := fc.CompressedMinContent(it); ok {
		// compressible replaced element (CSS Sizing 3 §5.2.2)
		mn = math.Min(w, mx)
	}
	if f.cs.Width.Unit == css.UnitFitContent && f.cs.Width.Calc == nil {
		// width: fit-content in an indefinite space: its min-content
		// contribution is the min-content size and its max-content
		// contribution the max-content size (CSS Sizing 3 §5.1, as
		// Blink)
	} else if w, ok := f.widthProp(fc.Indefinite, -1); ok {
		mn, mx = w, w
	} else if w, ok := f.ratioWidth(cbH); ok {
		mn, mx = w, w
	}
	lo, hi := f.minMaxWidth(fc.Indefinite, -1)
	mn = fc.ClampSize(mn, lo, hi)
	mx = fc.ClampSize(mx, lo, hi)
	mh := f.m.H()
	return nonneg(mn + mh), nonneg(mx + mh)
}

// ratioWidth returns the border-box width an auto-width, non-replaced item
// with an aspect ratio takes from its definite height (CSS Sizing 4 §5.1),
// clamped by min-/max-height.
func (f *item) ratioWidth(cbH float64) (float64, bool) {
	cs := f.cs
	r := sanitizeRatio(cs.AspectRatio.Ratio)
	if r <= 0 || !cs.Width.IsAuto() || f.it.IsReplaced() {
		return 0, false
	}
	bpH, bpV := f.bp.H(), f.bp.V()
	h, ok := fc.Height(cs, cbH, bpV)
	if !ok {
		return 0, false
	}
	lo, hi := fc.MinMaxHeight(cs, cbH, bpV)
	h = fc.ClampSize(h, lo, hi)
	if cs.BoxSizing == css.BoxSizingBorderBox {
		return nonneg(math.Max(h*r, bpH)), true
	}
	return nonneg(math.Max(0, h-bpV)*r + bpH), true
}

// ---------------------------------------------------------------------------

type flexLine struct {
	start, end int
	cross      float64 // line cross size
	pos        float64 // logical cross offset from the container's cross-start
	// baseline groups (row containers only), physical, margin-box based
	maxA, maxB   float64
	maxAL, maxBL float64
}

type state struct {
	cs *css.ComputedStyle

	row        bool // main axis horizontal
	dirRev     bool // row-reverse / column-reverse
	rtl        bool
	mainRev    bool // main-start is the physical right/bottom
	crossRev   bool // cross-start is the physical right/bottom
	wrapRev    bool
	singleLine bool

	cbW, cbH   float64
	minH, maxH float64
	offX, offY float64

	mainSize       float64 // inner main size (-1 until known)
	containerCross float64
	mainGap        float64
	crossGap       float64

	// where the alignment keywords map, in logical (flex-relative) terms
	wsMain, leftMain, rightMain    place
	wsCross, leftCross, rightCross place

	items []*item
	lines []flexLine

	hasCollapsed bool
	collapsePass bool
}

func newState(c fc.Container) *state {
	cs := styleOf(c.Style)
	st := &state{cs: cs}
	st.cbW = nonneg(c.ContentW)
	st.cbH = c.ContentH
	if st.cbH != st.cbH || st.cbH < 0 {
		st.cbH = fc.Indefinite
	} else {
		st.cbH = fc.Clamp(st.cbH)
	}
	st.minH = nonneg(c.MinH)
	st.maxH = c.MaxH
	if st.maxH != st.maxH || math.IsInf(st.maxH, 1) {
		st.maxH = math.Inf(1)
	} else {
		st.maxH = nonneg(st.maxH)
	}
	st.offX, st.offY = fc.Clamp(c.OffsetX), fc.Clamp(c.OffsetY)

	switch cs.FlexDirection {
	case css.FlexDirectionRowReverse:
		st.row, st.dirRev = true, true
	case css.FlexDirectionColumn:
	case css.FlexDirectionColumnReverse:
		st.dirRev = true
	default:
		st.row = true
	}
	st.rtl = cs.Direction == css.DirectionRtl
	st.wrapRev = cs.FlexWrap == css.FlexWrapWrapReverse
	st.singleLine = cs.FlexWrap == css.FlexWrapNowrap
	if st.row {
		st.mainRev = st.rtl != st.dirRev
		st.crossRev = st.wrapRev
	} else {
		st.mainRev = st.dirRev
		st.crossRev = st.rtl != st.wrapRev
	}

	// Keyword mapping. "start"/"end" follow the container's writing mode,
	// which differs from main-start when the direction is reversed.
	st.wsMain = placeStart
	if st.dirRev {
		st.wsMain = placeEnd
	}
	if st.row {
		st.leftMain = placeStart
		if st.mainRev {
			st.leftMain = placeEnd
		}
		st.rightMain = st.leftMain.opposite()
	} else {
		st.leftMain, st.rightMain = st.wsMain, st.wsMain
	}
	st.wsCross = placeStart
	if st.wrapRev {
		st.wsCross = placeEnd
	}
	if st.row {
		st.leftCross, st.rightCross = st.wsCross, st.wsCross
	} else {
		st.leftCross = placeStart
		if st.crossRev {
			st.leftCross = placeEnd
		}
		st.rightCross = st.leftCross.opposite()
	}

	if st.row {
		st.mainSize = st.cbW
		st.mainGap = fc.Gap(cs.ColumnGap, st.cbW)
		st.crossGap = fc.Gap(cs.RowGap, st.cbH)
	} else {
		st.mainSize = st.cbH
		st.mainGap = fc.Gap(cs.RowGap, st.cbH)
		st.crossGap = fc.Gap(cs.ColumnGap, st.cbW)
	}
	return st
}

// prepare builds the item list in order-modified document order and
// resolves margins, paddings, min/max sizes, flex factors and alignment.
func (st *state) prepare(items []fc.Item) {
	st.items = make([]*item, 0, len(items))
	for _, it := range items {
		if it == nil {
			continue
		}
		st.items = append(st.items, &item{it: it, cs: styleOf(it.Style())})
	}
	sort.SliceStable(st.items, func(i, j int) bool { return st.items[i].cs.Order < st.items[j].cs.Order })

	for _, f := range st.items {
		cs := f.cs
		f.m, f.autoM = fc.Margins(cs, st.cbW)
		bp := fc.BorderPadding(cs, st.cbW)
		f.bp = fc.Edges{Top: nonneg(bp.Top), Right: nonneg(bp.Right), Bottom: nonneg(bp.Bottom), Left: nonneg(bp.Left)}
		bpH, bpV := f.bp.H(), f.bp.V()
		f.grow, f.shrink = factor(cs.FlexGrow), factor(cs.FlexShrink)
		f.ratio = sanitizeRatio(f.it.AspectRatio())
		if f.ratio == 0 {
			f.ratio = sanitizeRatio(cs.AspectRatio.Ratio)
		}
		f.baseline, f.lastBaseline = math.NaN(), math.NaN()
		if cs.Visibility == css.VisibilityCollapse {
			f.collapsed = true
			st.hasCollapsed = true
		}

		const top, right, bottom, left = 0, 1, 2, 3
		if st.row {
			f.mainBP, f.crossBP = bpH, bpV
			if st.mainRev {
				f.mMainStart, f.mMainEnd = f.m.Right, f.m.Left
				f.autoMainStart, f.autoMainEnd = f.autoM[right], f.autoM[left]
			} else {
				f.mMainStart, f.mMainEnd = f.m.Left, f.m.Right
				f.autoMainStart, f.autoMainEnd = f.autoM[left], f.autoM[right]
			}
			if st.crossRev {
				f.mCrossStart, f.mCrossEnd = f.m.Bottom, f.m.Top
				f.autoCrossStart, f.autoCrossEnd = f.autoM[bottom], f.autoM[top]
			} else {
				f.mCrossStart, f.mCrossEnd = f.m.Top, f.m.Bottom
				f.autoCrossStart, f.autoCrossEnd = f.autoM[top], f.autoM[bottom]
			}
			f.minCross, f.maxCross = fc.MinMaxHeight(cs, st.cbH, bpV)
			_, ok := fc.Height(cs, st.cbH, bpV)
			// an unresolvable percentage behaves as auto for sizing but is
			// not auto: the item is not stretched (Chromium, Firefox)
			f.crossAuto = !ok && cs.Height.Unit != css.UnitPercent && cs.Height.Unit != css.UnitCalc
			st.resolveAlign(f)
			if isIntrinsicKeyword(cs.MinWidth) || isIntrinsicKeyword(cs.MaxWidth) {
				// Populate the height-aware content width cache before
				// minMaxWidth resolves intrinsic keywords via f.cw.
				st.itemCW(f)
			}
			f.minMain, f.maxMain = f.minMaxWidth(st.cbW, math.Max(0, st.cbW-f.m.H()))
		} else {
			f.mainBP, f.crossBP = bpV, bpH
			if st.mainRev {
				f.mMainStart, f.mMainEnd = f.m.Bottom, f.m.Top
				f.autoMainStart, f.autoMainEnd = f.autoM[bottom], f.autoM[top]
			} else {
				f.mMainStart, f.mMainEnd = f.m.Top, f.m.Bottom
				f.autoMainStart, f.autoMainEnd = f.autoM[top], f.autoM[bottom]
			}
			if st.crossRev {
				f.mCrossStart, f.mCrossEnd = f.m.Right, f.m.Left
				f.autoCrossStart, f.autoCrossEnd = f.autoM[right], f.autoM[left]
			} else {
				f.mCrossStart, f.mCrossEnd = f.m.Left, f.m.Right
				f.autoCrossStart, f.autoCrossEnd = f.autoM[left], f.autoM[right]
			}
			f.minMain, f.maxMain = fc.MinMaxHeight(cs, st.cbH, bpV)
			f.minCross, f.maxCross = f.minMaxWidth(st.cbW, math.Max(0, st.cbW-f.m.H()))
			_, ok := f.widthProp(st.cbW, 0)
			f.crossAuto = !ok
			st.resolveAlign(f)
			f.colW = st.columnWidth(f)
		}
	}
}

// resolveAlign computes the item's align-self behaviour.
func (st *state) resolveAlign(f *item) {
	a := f.cs.AlignSelf
	if a.Keyword == css.AlignKeywordAuto {
		a = st.cs.AlignItems
	}
	f.alignSafe = a.Safe
	f.align = alignPlace
	autoCross := f.autoCrossStart || f.autoCrossEnd
	selfStart := func() place {
		// row: the item's block-start (top); column: its inline-start.
		startIsLeftOrTop := true
		if !st.row {
			startIsLeftOrTop = f.cs.Direction != css.DirectionRtl
		}
		if startIsLeftOrTop == !st.crossRev {
			return placeStart
		}
		return placeEnd
	}
	switch a.Keyword {
	case css.AlignKeywordNormal, css.AlignKeywordStretch, css.AlignKeywordAuto, css.AlignKeywordLegacy:
		f.align = alignStretch
	case css.AlignKeywordBaseline:
		if !autoCross {
			f.align = alignBaseline
		} else {
			f.alignAt, f.alignSafe = selfStart(), true
		}
	case css.AlignKeywordLastBaseline:
		if st.row && !autoCross {
			f.align = alignLastBaseline
		} else {
			f.alignAt, f.alignSafe = selfStart().opposite(), true
		}
	case css.AlignKeywordCenter, css.AlignKeywordAnchorCenter:
		f.alignAt = placeCenter
	case css.AlignKeywordFlexStart:
		f.alignAt = placeStart
	case css.AlignKeywordFlexEnd:
		f.alignAt = placeEnd
	case css.AlignKeywordStart:
		f.alignAt = st.wsCross
	case css.AlignKeywordEnd:
		f.alignAt = st.wsCross.opposite()
	case css.AlignKeywordSelfStart:
		f.alignAt = selfStart()
	case css.AlignKeywordSelfEnd:
		f.alignAt = selfStart().opposite()
	case css.AlignKeywordLeft:
		f.alignAt = st.leftCross
	case css.AlignKeywordRight:
		f.alignAt = st.rightCross
	default:
		f.alignAt = placeStart
	}
}

// columnWidth is the cross size (border-box width) of an item in a column
// container before line cross sizes are known.
func (st *state) columnWidth(f *item) float64 {
	avail := math.Max(0, st.cbW-f.m.H())
	if v, ok := f.widthProp(st.cbW, avail); ok {
		return nonneg(fc.ClampSize(v, f.minCross, f.maxCross))
	}
	if st.singleLine && f.align == alignStretch && !f.autoCrossStart && !f.autoCrossEnd {
		return nonneg(fc.ClampSize(avail, f.minCross, f.maxCross))
	}
	mn, mx := f.cw(st.cbW)
	return nonneg(fc.ClampSize(math.Max(mn, math.Min(avail, mx)), f.minCross, f.maxCross))
}

// mainSizeProp resolves the item's main size property (border-box).
func (st *state) mainSizeProp(f *item) (float64, bool) {
	if st.row {
		return f.widthProp(st.cbW, math.Max(0, st.cbW-f.m.H()))
	}
	return fc.Height(f.cs, st.cbH, f.bp.V())
}

// crossSizeProp resolves the item's cross size property (border-box).
func (st *state) crossSizeProp(f *item) (float64, bool) {
	if st.row {
		return fc.Height(f.cs, st.cbH, f.bp.V())
	}
	return f.widthProp(st.cbW, math.Max(0, st.cbW-f.m.H()))
}

// transfer converts a border-box cross size to a border-box main size
// through the item's aspect ratio (applied to the box-sizing box for an
// explicit non-auto aspect-ratio, or the content box for replaced elements'
// natural ratios per CSS Sizing 4 §5.1).
func (st *state) transfer(f *item, cross float64) float64 {
	r := f.ratio
	if r <= 0 {
		return f.mainBP
	}
	var v float64
	if f.borderBoxRatio() {
		if st.row {
			v = cross * r
		} else {
			v = cross / r
		}
		return nonneg(math.Max(v, f.mainBP))
	}
	inner := math.Max(0, cross-f.crossBP)
	if st.row {
		v = inner * r
	} else {
		v = inner / r
	}
	return nonneg(v + f.mainBP)
}

// measure returns the content height of an item in a column container,
// laid out at its pre-line cross size (one cached Layout call). As in
// Blink, percentage heights resolve against an indefinite size there: the
// measurement is the item's intrinsic block size, so a nested column
// container with height:100% (and height:100% children) reports its
// contents' height instead of the height it would get from the percentage.
func (st *state) measure(f *item) float64 {
	if !f.measOK {
		r := f.layout(f.colW, fc.Indefinite, st.cbW, fc.Indefinite)
		f.measH, f.measOK = r.Height, true
		f.measC = r.Height
		if r.HasContentHeight {
			f.measC = r.ContentHeight
		}
	}
	return f.measH
}

// measureContent returns the content-based height of an item in a column
// container: its contents' height at the pre-line cross size, ignoring the
// item's own height / min-height / max-height (the content size
// suggestion of §4.5).
func (st *state) measureContent(f *item) float64 {
	st.measure(f)
	return f.measC
}

// definiteCross returns the item's definite border-box cross size: its
// cross size property, or the container's definite inner cross size for a
// stretched item of a single-line container (§9.8 step 1 / §9.2.3 B).
func (st *state) definiteCross(f *item) (float64, bool) {
	if c, ok := st.crossSizeProp(f); ok {
		return fc.ClampSize(c, f.minCross, f.maxCross), true
	}
	if st.singleLine && f.align == alignStretch && !f.autoCrossStart && !f.autoCrossEnd {
		inner := st.cbH
		if !st.row {
			inner = st.cbW
		}
		if inner >= 0 {
			return nonneg(fc.ClampSize(inner-f.mCrossStart-f.mCrossEnd, f.minCross, f.maxCross)), true
		}
	}
	return 0, false
}

// itemCW returns f's content widths in st, resolving descendant percentage
// heights against st.cbH (or f's definite stretched cross height for a
// single-line row container with definite height).
func (st *state) itemCW(f *item) (float64, float64) {
	if st.row && st.cbH >= 0 {
		stretchedH := fc.Indefinite
		if st.singleLine && f.align == alignStretch && f.crossAuto && !f.autoCrossStart && !f.autoCrossEnd {
			sh := nonneg(fc.ClampSize(st.cbH-f.mCrossStart-f.mCrossEnd, f.minCross, f.maxCross))
			stretchedH = math.Max(0, sh-f.crossBP)
		}
		return f.cwH(st.cbW, st.cbH, stretchedH)
	}
	return f.cw(st.cbW)
}

// contentMain is the max-content main size of an item.
func (st *state) contentMain(f *item) float64 {
	if f.ratio > 0 {
		if c, ok := st.definiteCross(f); ok {
			return st.transfer(f, c)
		}
	}
	if st.row {
		_, mx := st.itemCW(f)
		if f.ratio > 0 {
			// the cross min/max sizes transfer through the ratio (CSS
			// Sizing 4 §5.1): an image with max-height: 80% of a definite
			// container height is narrower than its natural width
			lo := 0.0
			if !f.cs.MinHeight.IsAuto() {
				lo = st.transfer(f, f.minCross)
			}
			hi := math.Inf(1)
			if !math.IsInf(f.maxCross, 1) {
				hi = st.transfer(f, f.maxCross)
			}
			mx = fc.ClampSize(mx, lo, hi)
		}
		return mx
	}
	return st.measure(f)
}

// flexBase determines the flex base size (§9.2.3), border-box.
func (st *state) flexBase(f *item) float64 {
	b := f.cs.FlexBasis
	f.baseDefinite = false
	switch {
	case b.IsAuto():
		if v, ok := st.mainSizeProp(f); ok {
			f.baseDefinite = true
			return v
		}
	case b.Unit == css.UnitMinContent:
		if st.row {
			mn, _ := st.itemCW(f)
			return mn
		}
	case b.IsKeyword():
	default:
		if v, ok := fc.Length(b, st.mainSize); ok {
			f.baseDefinite = true
			return toBorderBox(f.cs, v, f.mainBP)
		}
	}
	return st.contentMain(f)
}

// autoMinMain returns the used min main size, applying the automatic
// minimum size of flex items (§4.5) when min-width/min-height is auto (or
// an intrinsic block-size keyword in column containers).
func (st *state) autoMinMain(f *item) float64 {
	cs := f.cs
	minProp, minCrossProp := cs.MinWidth, cs.MinHeight
	if !st.row {
		minProp, minCrossProp = cs.MinHeight, cs.MinWidth
	}
	intrinsicBlockMin := !st.row && isIntrinsicKeyword(minProp)
	if !minProp.IsAuto() && !intrinsicBlockMin {
		return f.minMain
	}
	if minProp.IsAuto() && isScrollContainer(cs) {
		return f.minMain
	}
	var content float64
	if st.row {
		content, _ = st.itemCW(f)
	} else {
		content = st.measureContent(f)
	}
	if f.ratio > 0 {
		if f.it.IsReplaced() {
			if c, ok := st.definiteCross(f); ok {
				// CSS Flexbox §4.5 / CSSWG #5663: a replaced aspect-ratio
				// item's content size suggestion uses its definite (including
				// stretched) cross size transferred through its ratio.
				content = st.transfer(f, c)
			}
		}
		if !minCrossProp.IsAuto() {
			content = math.Max(content, st.transfer(f, f.minCross))
		}
		if !math.IsInf(f.maxCross, 1) {
			content = math.Min(content, st.transfer(f, f.maxCross))
		}
	}
	content = math.Min(content, f.maxMain)
	if spec, ok := st.mainSizeProp(f); ok {
		content = math.Min(content, spec)
	} else if f.ratio > 0 {
		if c, ok := st.definiteCross(f); ok {
			content = math.Min(content, st.transfer(f, c))
		}
	}
	content = math.Min(content, f.maxMain)
	return nonneg(math.Max(content, f.minMain))
}

// baseSizes computes flex base sizes and hypothetical main sizes.
func (st *state) baseSizes() {
	for _, f := range st.items {
		if !st.row && isIntrinsicKeyword(f.cs.MaxHeight) {
			f.maxMain = nonneg(math.Max(st.measureContent(f), f.mainBP))
		}
		f.base = nonneg(math.Max(st.flexBase(f), f.mainBP))
		f.minMain = st.autoMinMain(f)
		if fc.IsTable(f.it) {
			// CSS Tables 3: a table's minimum main size is never smaller than
			// its min-content size even when min-width/min-height is smaller.
			if st.row {
				mn, _ := st.itemCW(f)
				f.minMain = math.Max(f.minMain, mn)
			} else {
				f.minMain = math.Max(f.minMain, st.measureContent(f))
			}
		}
		f.hyp = nonneg(fc.ClampSize(f.base, f.minMain, f.maxMain))
	}
}

func (f *item) outerHyp() float64 { return f.hyp + f.mMainStart + f.mMainEnd }

// collectLines splits the items into flex lines (§9.3).
func (st *state) collectLines() {
	n := len(st.items)
	if st.singleLine {
		st.lines = []flexLine{{start: 0, end: n}}
		return
	}
	limit := st.mainSize
	if limit < 0 {
		limit = math.Max(st.maxH, st.minH)
	}
	const eps = 1e-6
	st.lines = st.lines[:0]
	start, sum, vis := 0, 0.0, 0
	for i, f := range st.items {
		if st.collapsePass && f.collapsed {
			continue
		}
		outer := f.outerHyp()
		gap := 0.0
		if vis > 0 {
			gap = st.mainGap
		}
		switch {
		case vis == 0:
			sum = outer
			vis = 1
		case sum+gap+outer > limit+eps:
			st.lines = append(st.lines, flexLine{start: start, end: i})
			start, sum, vis = i, outer, 1
		default:
			sum += gap + outer
			vis++
		}
	}
	st.lines = append(st.lines, flexLine{start: start, end: n})
}

// determineMainSize sets the inner main size of a column container whose
// height is indefinite (§9.2.4).
func (st *state) determineMainSize() {
	if st.mainSize >= 0 {
		return
	}
	var longest float64
	for _, ln := range st.lines {
		var s float64
		vis := 0
		for _, f := range st.items[ln.start:ln.end] {
			if st.collapsePass && f.collapsed {
				continue
			}
			s += f.outerHyp()
			vis++
		}
		if vis > 1 {
			s += st.mainGap * float64(vis-1)
		}
		longest = math.Max(longest, s)
	}
	st.mainSize = nonneg(fc.ClampSize(longest, st.minH, st.maxH))
}

// resolveFlexible resolves the flexible lengths of one line (§9.7).
func (st *state) resolveFlexible(line []*item) {
	n := len(line)
	if n == 0 {
		return
	}
	avail := st.mainSize
	vis := 0
	var sumHyp float64
	for _, f := range line {
		if st.collapsePass && f.collapsed {
			continue
		}
		sumHyp += f.outerHyp()
		vis++
	}
	gaps := st.mainGap * math.Max(float64(vis-1), 0)
	grow := sumHyp+gaps < avail

	for _, f := range line {
		if st.collapsePass && f.collapsed {
			f.frozen = true
			f.target = 0
			continue
		}
		f.frozen = false
		f.target = f.hyp
		fac := f.shrink
		if grow {
			fac = f.grow
		}
		if fac == 0 || (grow && f.base > f.hyp) || (!grow && f.base < f.hyp) {
			f.frozen = true
		}
	}
	freeSpace := func() float64 {
		used := gaps
		for _, f := range line {
			if st.collapsePass && f.collapsed {
				continue
			}
			sz := f.base
			if f.frozen {
				sz = f.target
			}
			used += sz + f.mMainStart + f.mMainEnd
		}
		return avail - used
	}
	initial := freeSpace()

	for iter := 0; iter <= n; iter++ {
		var sumFactors, sumScaled float64
		unfrozen := 0
		for _, f := range line {
			if f.frozen {
				continue
			}
			unfrozen++
			if grow {
				sumFactors += f.grow
			} else {
				sumFactors += f.shrink
				sumScaled += f.shrink * (f.base - f.mainBP)
			}
		}
		if unfrozen == 0 {
			break
		}
		remaining := freeSpace()
		if sumFactors < 1 {
			if v := initial * sumFactors; math.Abs(v) < math.Abs(remaining) {
				remaining = v
			}
		}
		for _, f := range line {
			if f.frozen {
				continue
			}
			f.target = f.base
			if remaining == 0 {
				continue
			}
			if grow {
				if sumFactors > 0 {
					f.target = f.base + remaining*(f.grow/sumFactors)
				}
			} else if sumScaled > 0 {
				f.target = f.base + remaining*(f.shrink*(f.base-f.mainBP)/sumScaled)
			}
			f.target = fc.Clamp(f.target)
		}
		var total float64
		for _, f := range line {
			if f.frozen {
				continue
			}
			c := math.Max(fc.ClampSize(f.target, f.minMain, f.maxMain), f.mainBP)
			f.violation = c - f.target
			total += f.violation
			f.target = c
		}
		for _, f := range line {
			if f.frozen {
				continue
			}
			switch {
			case total == 0:
				f.frozen = true
			case total > 0 && f.violation > 0:
				f.frozen = true
			case total < 0 && f.violation < 0:
				f.frozen = true
			}
		}
	}
	for _, f := range line {
		f.frozen = true
		f.target = nonneg(f.target)
	}
}

// crossSizes computes hypothetical cross sizes, line cross sizes and the
// container's cross size (§9.4).
func (st *state) crossSizes() {
	for _, f := range st.items {
		if st.collapsePass && f.collapsed {
			f.hypCross = 0
			continue
		}
		if st.row {
			r := f.layout(f.target, fc.Indefinite, st.cbW, st.cbH)
			f.hypCross = r.Height
			f.setBaselines(r)
		} else {
			f.hypCross = f.colW
			// Column container cross-axis synthesized baseline (CSS Align 3):
			// border-box left edge for first baseline, right edge for last.
			f.baseline = 0
			f.lastBaseline = f.hypCross
		}
	}
	crossDefinite := !st.row || st.cbH >= 0
	definiteCross := st.cbW
	if st.row {
		definiteCross = st.cbH
	}
	for i := range st.lines {
		ln := &st.lines[i]
		ln.maxA, ln.maxB, ln.maxAL, ln.maxBL = 0, 0, 0, 0
		var maxOuter float64
		for _, f := range st.items[ln.start:ln.end] {
			if st.collapsePass && f.collapsed {
				maxOuter = math.Max(maxOuter, f.strutCross)
				continue
			}
			outer := f.hypCross + f.mCrossStart + f.mCrossEnd
			mStart := f.m.Top
			if !st.row {
				mStart = f.m.Left
			}
			switch f.align {
			case alignBaseline:
				a := mStart + f.baseline
				ln.maxA = math.Max(ln.maxA, a)
				ln.maxB = math.Max(ln.maxB, outer-a)
			case alignLastBaseline:
				a := mStart + f.lastBaseline
				ln.maxAL = math.Max(ln.maxAL, a)
				ln.maxBL = math.Max(ln.maxBL, outer-a)
			default:
				maxOuter = math.Max(maxOuter, outer)
			}
		}
		ln.cross = math.Max(maxOuter, math.Max(ln.maxA+ln.maxB, ln.maxAL+ln.maxBL))
		if st.singleLine {
			if crossDefinite {
				ln.cross = definiteCross
			} else if st.row {
				ln.cross = fc.ClampSize(ln.cross, st.minH, st.maxH)
			}
		}
		ln.cross = nonneg(ln.cross)
	}
	if crossDefinite {
		st.containerCross = definiteCross
	} else {
		var sum float64
		for _, ln := range st.lines {
			sum += ln.cross
		}
		sum += st.crossGap * float64(len(st.lines)-1)
		st.containerCross = nonneg(fc.ClampSize(sum, st.minH, st.maxH))
	}
}

func (f *item) setBaselines(r fc.Result) {
	f.baseline, f.lastBaseline = r.Baseline, r.LastBaseline
	// Items without a baseline get one synthesized from the bottom edge of
	// their border box.
	if f.baseline != f.baseline {
		f.baseline = r.Height
	}
	if f.lastBaseline != f.lastBaseline {
		f.lastBaseline = r.Height
	}
}

// alignLines applies align-content (§9.4 step 15, §9.6).
func (st *state) alignLines() {
	nl := len(st.lines)
	if st.singleLine || nl == 0 {
		for i := range st.lines {
			st.lines[i].pos = 0
		}
		return
	}
	var sum float64
	for _, ln := range st.lines {
		sum += ln.cross
	}
	free := st.containerCross - sum - st.crossGap*float64(nl-1)
	off, between, stretch := distribute(st.cs.AlignContent, free, nl, st.wsCross, st.leftCross, st.rightCross)
	if stretch && free > 0 {
		add := free / float64(nl)
		for i := range st.lines {
			st.lines[i].cross += add
		}
	}
	pos := off
	for i := range st.lines {
		st.lines[i].pos = pos
		pos += st.lines[i].cross + st.crossGap + between
	}
}

// distribute resolves a content-distribution property (justify-content /
// align-content) to the offset of the first subject and the extra space
// between subjects. stretch reports normal/stretch (the caller grows lines
// for align-content; justify-content treats it as flex-start).
func distribute(a css.Alignment, free float64, n int, ws, left, right place) (off, between float64, stretch bool) {
	if n <= 0 {
		return 0, 0, false
	}
	if free < 0 && a.Safe {
		return ws.offset(free), 0, false
	}
	switch a.Keyword {
	case css.AlignKeywordSpaceBetween:
		if free > 0 && n > 1 {
			return 0, free / float64(n-1), false
		}
		return 0, 0, false
	case css.AlignKeywordSpaceAround:
		if free < 0 { // falls back to safe center (css-align-3 §4.3)
			return ws.offset(free), 0, false
		}
		b := free / float64(n)
		return b / 2, b, false
	case css.AlignKeywordSpaceEvenly:
		if free < 0 { // falls back to safe center (css-align-3 §4.3)
			return ws.offset(free), 0, false
		}
		b := free / float64(n+1)
		return b, b, false
	case css.AlignKeywordNormal, css.AlignKeywordStretch:
		return 0, 0, true
	case css.AlignKeywordFlexEnd:
		return free, 0, false
	case css.AlignKeywordCenter:
		return free / 2, 0, false
	case css.AlignKeywordStart:
		return ws.offset(free), 0, false
	case css.AlignKeywordEnd:
		return ws.opposite().offset(free), 0, false
	case css.AlignKeywordLeft:
		return left.offset(free), 0, false
	case css.AlignKeywordRight:
		return right.offset(free), 0, false
	}
	return 0, 0, false
}

// placeItems determines final cross sizes (stretch), lays the items out at
// their final sizes and positions them (§9.5, §9.6).
func (st *state) placeItems() {
	jc := st.cs.JustifyContent
	for li := range st.lines {
		ln := &st.lines[li]
		line := st.items[ln.start:ln.end]
		lc := ln.cross

		// cross axis
		for _, f := range line {
			if st.collapsePass && f.collapsed {
				f.cross = 0
				f.crossOff = 0
				f.layout(0, 0, st.cbW, st.cbH)
				continue
			}
			stretched := false
			if f.align == alignStretch && f.crossAuto && !f.autoCrossStart && !f.autoCrossEnd {
				f.cross = nonneg(fc.ClampSize(lc-f.mCrossStart-f.mCrossEnd, f.minCross, f.maxCross))
				stretched = true
			} else {
				f.cross = f.hypCross
			}
			if st.row {
				if stretched {
					f.setBaselines(f.layout(f.target, f.cross, st.cbW, st.cbH))
				}
			} else {
				var r fc.Result
				// An item in an indefinite-height column container with an
				// indefinite flex-basis keeps an indefinite height unless
				// flex-grow expanded it to fill a min-height constraint
				// (CSS Flexbox §9.8 / CSSWG #4852).
				if st.cbH < 0 && !f.baseDefinite && !(f.grow > 0 && f.target > f.measH) {
					if f.measOK && f.lastOK && !f.lastIndef && f.lastW == f.cross && f.lastH == fc.Indefinite && f.target == f.measH && f.cs.Height.IsAuto() {
						// Already laid out during measure() at this exact width,
						// natural height, and indefinite containing height.
						r = f.lastRes
					} else {
						r = f.layoutIndefH(f.cross, f.target, st.cbW, st.cbH)
					}
				} else {
					r = f.layout(f.cross, f.target, st.cbW, st.cbH)
				}
				// Column items' physical vertical baselines are needed for
				// container baseline propagation (§8.5).
				if f.align != alignBaseline && f.align != alignLastBaseline {
					f.setBaselines(r)
				} else {
					// Keep cross-axis baseline for alignment below; we store
					// the vertical baseline after computing crossOff.
					f.lastRes = r
				}
			}

			outer := f.cross + f.mCrossStart + f.mCrossEnd
			free := lc - outer
			var logical float64
			physical := false
			switch {
			case f.autoCrossStart || f.autoCrossEnd:
				ms := f.mCrossStart
				if free > 0 {
					if f.autoCrossStart && f.autoCrossEnd {
						ms += free / 2
					} else if f.autoCrossStart {
						ms += free
					}
				}
				logical = ms
			case f.align == alignBaseline:
				f.crossOff = ln.maxA - f.baseline
				if st.crossRev {
					f.crossOff += lc - (ln.maxA + ln.maxB)
				}
				physical = true
			case f.align == alignLastBaseline:
				if st.crossRev {
					f.crossOff = ln.maxAL - f.lastBaseline
				} else {
					f.crossOff = lc - ln.maxBL - f.lastBaseline
				}
				physical = true
			default:
				p := f.alignAt
				if f.align == alignStretch {
					p = placeStart
				}
				if free < 0 && f.alignSafe {
					p = st.wsCross
				}
				logical = f.mCrossStart + p.offset(free)
			}
			if !st.row && (f.align == alignBaseline || f.align == alignLastBaseline) {
				f.setBaselines(f.lastRes)
			}
			if !physical {
				if st.crossRev {
					f.crossOff = lc - logical - f.cross
				} else {
					f.crossOff = logical
				}
			}
		}

		// main axis
		vis := 0
		var used float64
		nAuto := 0
		for _, f := range line {
			if st.collapsePass && f.collapsed {
				continue
			}
			vis++
			used += f.target + f.mMainStart + f.mMainEnd
			if f.autoMainStart {
				nAuto++
			}
			if f.autoMainEnd {
				nAuto++
			}
		}
		used += st.mainGap * math.Max(float64(vis-1), 0)
		free := st.mainSize - used
		var per float64
		if free > 0 && nAuto > 0 {
			per = free / float64(nAuto)
			free = 0
		}
		off, between, _ := distribute(jc, free, vis, st.wsMain, st.leftMain, st.rightMain)
		pos := off
		for _, f := range line {
			if st.collapsePass && f.collapsed {
				f.mainPos = pos
				continue
			}
			if f.autoMainStart {
				pos += per
			}
			pos += f.mMainStart
			f.mainPos = pos
			pos += f.target + f.mMainEnd
			if f.autoMainEnd {
				pos += per
			}
			pos += st.mainGap + between
		}

		// physical positions
		linePhys := ln.pos
		if st.crossRev {
			linePhys = st.containerCross - ln.pos - lc
		}
		for _, f := range line {
			mainPhys := f.mainPos
			if st.mainRev {
				mainPhys = st.mainSize - f.mainPos - f.target
			}
			crossPhys := linePhys + f.crossOff
			if st.row {
				f.physX, f.physY = fc.Clamp(mainPhys), fc.Clamp(crossPhys)
			} else {
				f.physX, f.physY = fc.Clamp(crossPhys), fc.Clamp(mainPhys)
			}
			f.it.SetPosition(fc.Clamp(st.offX+f.physX), fc.Clamp(st.offY+f.physY))
		}
	}
}

// result computes the container's used content height and baselines
// (§8.5), relative to the content-box top.
func (st *state) result(res fc.ContainerResult) fc.ContainerResult {
	if st.row {
		res.ContentH = nonneg(st.containerCross)
	} else {
		res.ContentH = nonneg(st.mainSize)
	}
	if len(st.lines) == 0 || len(st.items) == 0 {
		return res
	}
	// A scroll container synthesizes its baseline from its margin-box edge
	// rather than propagating its flex items' baselines (CSS Align 3 / §8.5).
	if isScrollContainer(st.cs) {
		return res
	}
	firstLineIdx, lastLineIdx := 0, len(st.lines)-1
	if st.wrapRev {
		firstLineIdx, lastLineIdx = lastLineIdx, firstLineIdx
	}
	pickItem := func(ln flexLine, last bool) *item {
		if st.row {
			want := alignBaseline
			if last {
				want = alignLastBaseline
			}
			if last {
				for i := ln.end - 1; i >= ln.start; i-- {
					if f := st.items[i]; !(st.collapsePass && f.collapsed) && f.align == want {
						return f
					}
				}
			} else {
				for i := ln.start; i < ln.end; i++ {
					if f := st.items[i]; !(st.collapsePass && f.collapsed) && f.align == want {
						return f
					}
				}
			}
		}
		// Pick the start-most (first baseline) or end-most (last baseline)
		// non-collapsed item in the container's writing mode (reversing when
		// dirRev is true: row-reverse / column-reverse).
		fromEnd := last != st.dirRev
		if fromEnd {
			for i := ln.end - 1; i >= ln.start; i-- {
				if f := st.items[i]; !(st.collapsePass && f.collapsed) {
					return f
				}
			}
		} else {
			for i := ln.start; i < ln.end; i++ {
				if f := st.items[i]; !(st.collapsePass && f.collapsed) {
					return f
				}
			}
		}
		return nil
	}
	if fi := pickItem(st.lines[firstLineIdx], false); fi != nil {
		res.Baseline = fc.Clamp(fi.physY + fi.baseline)
	}
	if la := pickItem(st.lines[lastLineIdx], true); la != nil {
		res.LastBaseline = fc.Clamp(la.physY + la.lastBaseline)
	}
	return res
}
