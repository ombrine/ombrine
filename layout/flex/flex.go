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
	st.alignLines()
	st.placeItems()
	return st.result(res)
}

// IntrinsicWidths returns the min-content and max-content widths of the
// container's content box (c.ContentW is ignored).
func IntrinsicWidths(c fc.Container, items []fc.Item) (minContent, maxContent float64) {
	cs := styleOf(c.Style)
	if len(items) == 0 {
		return 0, 0
	}
	row := cs.FlexDirection == css.FlexDirectionRow || cs.FlexDirection == css.FlexDirectionRowReverse
	gap := fc.Gap(cs.ColumnGap, fc.Indefinite)
	wrap := cs.FlexWrap != css.FlexWrapNowrap
	var sumMin, sumMax, maxMin, maxMax float64
	for _, it := range items {
		if it == nil {
			continue
		}
		mn, mx := contribution(it)
		sumMin += mn
		sumMax += mx
		maxMin = math.Max(maxMin, mn)
		maxMax = math.Max(maxMax, mx)
	}
	n := float64(len(items))
	gaps := gap * math.Max(n-1, 0)
	switch {
	case !row:
		minContent, maxContent = maxMin, maxMax
	case wrap:
		minContent, maxContent = maxMin, sumMax+gaps
	default:
		minContent, maxContent = sumMin+gaps, sumMax+gaps
	}
	minContent, maxContent = nonneg(minContent), nonneg(maxContent)
	if maxContent < minContent {
		maxContent = minContent
	}
	return minContent, maxContent
}

// contribution returns the outer min-/max-content width contributions of an
// item (percentages resolve against an indefinite size).
func contribution(it fc.Item) (float64, float64) {
	f := &item{it: it, cs: styleOf(it.Style())}
	f.m, _ = fc.Margins(f.cs, fc.Indefinite)
	f.bp = fc.BorderPadding(f.cs, fc.Indefinite)
	f.bp = fc.Edges{Top: nonneg(f.bp.Top), Right: nonneg(f.bp.Right), Bottom: nonneg(f.bp.Bottom), Left: nonneg(f.bp.Left)}
	mn, mx := f.cw(fc.Indefinite)
	if w, ok := fc.CompressedMinContent(it); ok {
		// compressible replaced element (CSS Sizing 3 §5.2.2)
		mn = math.Min(w, mx)
	}
	if f.cs.Width.Unit == css.UnitFitContent && f.cs.Width.Calc == nil {
		// width: fit-content in an indefinite space: its min-content
		// contribution is the min-content size and its max-content
		// contribution the max-content size (CSS Sizing 3 §5.1, as
		// Blink); widthProp would give max-content for both, so a
		// flex container holding such an item could never shrink below
		// the item's unwrapped text (a centered banner then overflowed
		// on both sides)
	} else if w, ok := f.widthProp(fc.Indefinite, -1); ok {
		mn, mx = w, w
	} else if w, ok := f.ratioWidth(); ok {
		mn, mx = w, w
	}
	lo, hi := f.minMaxWidth(fc.Indefinite, -1)
	mn = fc.ClampSize(mn, lo, hi)
	mx = fc.ClampSize(mx, lo, hi)
	mh := f.m.H()
	return nonneg(mn + mh), nonneg(mx + mh)
}

// ratioWidth returns the border-box width an auto-width, non-replaced item
// with an aspect ratio takes from its definite height (CSS Sizing 4 §5.1;
// percentage heights are indefinite here), clamped by min-/max-height.
// The layout package's block-flow contribution does the same (ratioWidth
// in layout/sizing.go).
func (f *item) ratioWidth() (float64, bool) {
	cs := f.cs
	r := sanitizeRatio(cs.AspectRatio.Ratio)
	if r <= 0 || !cs.Width.IsAuto() || f.it.IsReplaced() {
		return 0, false
	}
	bpH, bpV := f.bp.H(), f.bp.V()
	h, ok := fc.Height(cs, fc.Indefinite, bpV)
	if !ok {
		return 0, false
	}
	lo, hi := fc.MinMaxHeight(cs, fc.Indefinite, bpV)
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
		f.baseline, f.lastBaseline = math.NaN(), math.NaN()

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
			f.minMain, f.maxMain = f.minMaxWidth(st.cbW, math.Max(0, st.cbW-f.m.H()))
			f.minCross, f.maxCross = fc.MinMaxHeight(cs, st.cbH, bpV)
			_, ok := fc.Height(cs, st.cbH, bpV)
			// an unresolvable percentage behaves as auto for sizing but is
			// not auto: the item is not stretched (Chromium, Firefox)
			f.crossAuto = !ok && cs.Height.Unit != css.UnitPercent && cs.Height.Unit != css.UnitCalc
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
		}
		st.resolveAlign(f)
		if !st.row {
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
		if st.row && !autoCross {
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
// through the item's aspect ratio (applied to the box-sizing box).
func (st *state) transfer(f *item, cross float64) float64 {
	r := f.ratio
	if r <= 0 {
		return f.mainBP
	}
	var v float64
	if f.cs.BoxSizing == css.BoxSizingBorderBox {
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

// contentMain is the max-content main size of an item.
func (st *state) contentMain(f *item) float64 {
	if f.ratio > 0 {
		if c, ok := st.definiteCross(f); ok {
			return st.transfer(f, c)
		}
	}
	if st.row {
		_, mx := f.cw(st.cbW)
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
	switch {
	case b.IsAuto():
		if v, ok := st.mainSizeProp(f); ok {
			return v
		}
	case b.Unit == css.UnitMinContent:
		if st.row {
			mn, _ := f.cw(st.cbW)
			return mn
		}
	case b.IsKeyword():
	default:
		if v, ok := fc.Length(b, st.mainSize); ok {
			return toBorderBox(f.cs, v, f.mainBP)
		}
	}
	return st.contentMain(f)
}

// autoMinMain returns the used min main size, applying the automatic
// minimum size of flex items (§4.5) when min-width/min-height is auto.
func (st *state) autoMinMain(f *item) float64 {
	cs := f.cs
	minProp, minCrossProp := cs.MinWidth, cs.MinHeight
	if !st.row {
		minProp, minCrossProp = cs.MinHeight, cs.MinWidth
	}
	if !minProp.IsAuto() || isScrollContainer(cs) {
		return f.minMain
	}
	var content float64
	if st.row {
		content, _ = f.cw(st.cbW)
	} else {
		content = st.measureContent(f)
	}
	if f.ratio > 0 {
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
		f.base = nonneg(math.Max(st.flexBase(f), f.mainBP))
		f.minMain = st.autoMinMain(f)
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
	start, sum := 0, 0.0
	for i, f := range st.items {
		outer := f.outerHyp()
		switch {
		case i == start:
			sum = outer
		case sum+st.mainGap+outer > limit+eps:
			st.lines = append(st.lines, flexLine{start: start, end: i})
			start, sum = i, outer
		default:
			sum += st.mainGap + outer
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
		for _, f := range st.items[ln.start:ln.end] {
			s += f.outerHyp()
		}
		s += st.mainGap * float64(ln.end-ln.start-1)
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
	gaps := st.mainGap * float64(n-1)
	var sumHyp float64
	for _, f := range line {
		sumHyp += f.outerHyp()
	}
	grow := sumHyp+gaps < avail

	for _, f := range line {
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
		if st.row {
			r := f.layout(f.target, fc.Indefinite, st.cbW, st.cbH)
			f.hypCross = r.Height
			f.setBaselines(r)
		} else {
			f.hypCross = f.colW
		}
	}
	crossDefinite := !st.row || st.cbH >= 0
	definiteCross := st.cbW
	if st.row {
		definiteCross = st.cbH
	}
	for i := range st.lines {
		ln := &st.lines[i]
		var maxOuter float64
		for _, f := range st.items[ln.start:ln.end] {
			outer := f.hypCross + f.mCrossStart + f.mCrossEnd
			switch f.align {
			case alignBaseline:
				a := f.m.Top + f.baseline
				ln.maxA = math.Max(ln.maxA, a)
				ln.maxB = math.Max(ln.maxB, outer-a)
			case alignLastBaseline:
				a := f.m.Top + f.lastBaseline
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
				f.setBaselines(f.layout(f.cross, f.target, st.cbW, st.cbH))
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
				if st.wrapRev {
					f.crossOff += lc - (ln.maxA + ln.maxB)
				}
				physical = true
			case f.align == alignLastBaseline:
				if st.wrapRev {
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
			if !physical {
				if st.crossRev {
					f.crossOff = lc - logical - f.cross
				} else {
					f.crossOff = logical
				}
			}
		}

		// main axis
		n := len(line)
		used := st.mainGap * float64(n-1)
		nAuto := 0
		for _, f := range line {
			used += f.target + f.mMainStart + f.mMainEnd
			if f.autoMainStart {
				nAuto++
			}
			if f.autoMainEnd {
				nAuto++
			}
		}
		free := st.mainSize - used
		var per float64
		if free > 0 && nAuto > 0 {
			per = free / float64(nAuto)
			free = 0
		}
		off, between, _ := distribute(jc, free, n, st.wsMain, st.leftMain, st.rightMain)
		pos := off
		for _, f := range line {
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
	first := st.lines[0]
	var fi *item
	if st.row {
		for _, f := range st.items[first.start:first.end] {
			if f.align == alignBaseline {
				fi = f
				break
			}
		}
	}
	if fi == nil && first.end > first.start {
		fi = st.items[first.start]
	}
	if fi != nil {
		res.Baseline = fc.Clamp(fi.physY + fi.baseline)
	}
	last := st.lines[len(st.lines)-1]
	var la *item
	if st.row {
		for i := last.end - 1; i >= last.start; i-- {
			if st.items[i].align == alignLastBaseline {
				la = st.items[i]
				break
			}
		}
	}
	if la == nil && last.end > last.start {
		la = st.items[last.end-1]
	}
	if la != nil {
		res.LastBaseline = fc.Clamp(la.physY + la.lastBaseline)
	}
	return res
}
