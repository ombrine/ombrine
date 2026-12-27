package layout

import (
	"math"

	"browser/css"
	"browser/layout/fc"
)

// resolveEdges sets b's margins (auto → 0), borders and paddings against the
// containing block width cbW.
func (l *lctx) resolveEdges(b *Box, cbW float64) {
	cs := b.Style
	b.margin, _ = fc.Margins(cs, cbW)
	if b.collapsedBorder {
		// border widths were set by the table algorithm
	} else {
		b.border = fc.Border(cs)
	}
	b.padding = fc.Padding(cs, cbW)
	if b.kind == kindTable && cs.BorderCollapse == css.BorderCollapseCollapse {
		b.padding = fc.Edges{}
	}
	if b.kind == kindRow || b.kind == kindRowGroup || b.kind == kindCol || b.kind == kindColGroup {
		b.padding = fc.Edges{}
		b.margin = fc.Edges{}
	}
	if b.kind == kindCell {
		b.margin = fc.Edges{}
	}
	if b.kind == kindInline {
		// vertical margins of inline boxes have no effect on layout
	}
	l.applyGutters(b)
}

// ScrollbarSize is the thickness of classic (space-reserving) scrollbars,
// as in desktop Chrome on Linux. scrollbar-width: thin uses
// ThinScrollbarSize and none reserves nothing. Set it to 0 for overlay
// scrollbars that take no layout space.
var (
	ScrollbarSize     = classicScrollbarSize
	ThinScrollbarSize = classicThinScrollbarSize
)

const (
	classicScrollbarSize     = 15.0
	classicThinScrollbarSize = 11.0
)

// scrollbarSizes are the scrollbar sizes a layout of vp uses
// (Viewport.ClassicScrollbars).
func (vp Viewport) scrollbarSizes() (size, thin float64) {
	if vp.OverlayScrollbars {
		return 0, 0
	}
	if vp.ClassicScrollbars {
		return classicScrollbarSize, classicThinScrollbarSize
	}
	return ScrollbarSize, ThinScrollbarSize
}

// sameScrollbarSizes reports whether t was laid out with the scrollbar
// sizes a layout of vp would use now.
func (t *Tree) sameScrollbarSizes(vp Viewport) bool {
	size, thin := vp.scrollbarSizes()
	return t.sbSize == size && t.sbThin == thin
}

// scrollbarSize is the gutter of a scroll container styled cs in t.
func (t *Tree) scrollbarSize(cs *css.ComputedStyle) float64 {
	switch cs.ScrollbarWidth {
	case css.ScrollbarWidthNone:
		return 0
	case css.ScrollbarWidthThin:
		if t.sbSize <= 0 {
			return 0
		}
		return t.sbThin
	}
	return math.Max(0, t.sbSize)
}

// applyGutters reserves scrollbar space inside the padding box of scroll
// containers (overflow: scroll always, overflow: auto when the previous
// layout pass found overflow). The gutter is carried as extra right /
// bottom padding (b.sbW / b.sbH record it). Custom scrollbars
// (webkitscrollbar.go) have their own thickness per bar.
func (l *lctx) applyGutters(b *Box) {
	b.setGutters(0, 0)
	if b.Parent == nil || !b.isScrollContainer() || b.kind == kindTableWrapper || b.kind == kindInline || b.kind == kindText {
		return
	}
	cs := b.Style
	sv, sh := l.t.gutterSizes(b)
	if sv <= 0 && sh <= 0 {
		return
	}
	var g uint8
	if b.Node != nil && b.pseudo == css.PseudoNone && l.t.gutters != nil {
		g = l.t.gutters[b.Node]
	}
	if sv > 0 && (cs.OverflowY == css.OverflowScroll || (cs.OverflowY == css.OverflowAuto && g&1 != 0)) {
		b.setGutters(sv, b.sbH())
		b.padding.Right += sv
	}
	if sh > 0 && (cs.OverflowX == css.OverflowScroll || (cs.OverflowX == css.OverflowAuto && g&2 != 0)) {
		b.setGutters(b.sbW(), sh)
		b.padding.Bottom += sh
	}
}

// viewportScrollbarSize is the vertical scrollbar thickness of the
// viewport (scrollbar-width of the root element, or its custom
// scrollbar's width: webkitscrollbar.go).
func (t *Tree) viewportScrollbarSize() float64 {
	if t.vp.NoScrollbars {
		return 0
	}
	if t.Root == nil {
		return math.Max(0, t.sbSize)
	}
	if ps, _ := t.viewportBarStyle(); ps != nil {
		if t.sbSize <= 0 {
			return 0
		}
		v, _ := customThickness(ps, t.sbSize)
		return v
	}
	return t.scrollbarSize(t.Root.Style)
}

// collectGutters records overflow: auto containers that overflow without
// a reserved scrollbar gutter. It reports whether a relayout is needed.
func (t *Tree) collectGutters() bool {
	changed := false
	walkBoxes(t.Root, func(b *Box) bool {
		if b.nsub > 0 && b.sflags&subScroller == 0 {
			// no scroll container inside (subtrees the layout did not
			// change are walked too: pruneGutters may have dropped a
			// gutter of the guess that they need)
			return false
		}
		if b.Parent == nil || b.Node == nil || b.pseudo != css.PseudoNone || !b.isScrollContainer() || b.kind == kindTableWrapper {
			return true
		}
		cs := b.Style
		sv, sh := t.gutterSizes(b)
		if sv <= 0 && sh <= 0 {
			return true
		}
		cw, ch := b.clientSize()
		var need uint8
		if sv > 0 && cs.OverflowY == css.OverflowAuto && b.sbW() == 0 && b.scrollH() > ch+0.5 && ch > 0 {
			need |= 1
		}
		if sh > 0 && cs.OverflowX == css.OverflowAuto && b.sbH() == 0 && b.scrollW() > cw+0.5 && cw > 0 {
			need |= 2
		}
		if need != 0 && t.gutters[b.Node]&need != need {
			t.gutters[b.Node] |= need
			changed = true
			invalidateUp(b) // the next pass carries b: drop its layout caches
		}
		return true
	})
	return changed
}

func autoMargins(cs *css.ComputedStyle) (top, right, bottom, left bool) {
	return cs.MarginTop.IsAuto(), cs.MarginRight.IsAuto(), cs.MarginBottom.IsAuto(), cs.MarginLeft.IsAuto()
}

// Layout measures keywords as border boxes. Resolve the calculation in
// the specified sizing box before applying min/max constraints.
func calcSizeBox(v css.Length, size, bp, base float64, cs *css.ComputedStyle) float64 {
	if !v.IsCalcSize() || !v.IsKeyword() {
		return size
	}
	if cs.BoxSizing == css.BoxSizingBorderBox {
		return math.Max(bp, v.ResolveCalcSize(size, math.Max(0, base)))
	}
	return bp + v.ResolveCalcSize(math.Max(0, size-bp), math.Max(0, base))
}

// specW returns the specified border-box width of b (ok=false when auto).
func (l *lctx) specW(b *Box, cbW float64) (float64, bool) {
	cs := b.Style
	bp := b.border.H() + b.padding.H() - b.contentBoxGutterW()
	switch cs.Width.Unit {
	case css.UnitMinContent, css.UnitMaxContent, css.UnitFitContent:
		mn, mx := l.contentWidths(b, cbW)
		w := mx
		if cs.Width.Unit == css.UnitMinContent {
			w = mn
		} else if cs.Width.Unit == css.UnitFitContent && cbW >= 0 {
			w = math.Max(mn, math.Min(mx, cbW-b.margin.H()))
		}
		return calcSizeBox(cs.Width, w, bp, cbW, cs), true
	}
	if cbW < 0 && cs.Width.HasPercent() {
		return 0, false
	}
	if w, ok := ratioWidth(cs, bp, b.border.V()+b.padding.V()-b.contentBoxGutterH(), -1); ok && b.kind != kindReplaced {
		return w, true
	}
	return fc.Width(cs, cbW, bp)
}

// ratioWidth returns the border-box width transferred through
// aspect-ratio from a definite height when width is auto (CSS Sizing 4
// §5.1). bpW/bpV are the horizontal/vertical border+padding; cbH < 0
// leaves percentage heights indefinite.
func ratioWidth(cs *css.ComputedStyle, bpW, bpV, cbH float64) (float64, bool) {
	if cs.AspectRatio.Ratio <= 0 || !cs.Width.IsAuto() || cs.Height.IsAuto() {
		return 0, false
	}
	if cbH < 0 && cs.Height.HasPercent() {
		return 0, false
	}
	h, ok := fc.Height(cs, cbH, bpV)
	if !ok {
		return 0, false
	}
	lo, hi := fc.MinMaxHeight(cs, cbH, bpV)
	if cbH < 0 && cs.MinHeight.HasPercent() {
		lo = bpV
	}
	if cbH < 0 && cs.MaxHeight.HasPercent() {
		hi = math.Inf(1)
	}
	h = fc.ClampSize(h, lo, hi)
	r := cs.AspectRatio.Ratio
	if cs.BoxSizing == css.BoxSizingBorderBox {
		return clampf(math.Max(h*r, bpW)), true
	}
	return clampf(math.Max(0, h-bpV)*r + bpW), true
}

// minMaxW returns border-box min/max widths.
func (l *lctx) minMaxW(b *Box, cbW float64) (float64, float64) {
	bp := b.border.H() + b.padding.H() - b.contentBoxGutterW()
	lo, hi := fc.MinMaxWidth(b.Style, cbW, bp)
	cs := b.Style
	if cs.MinWidth.Unit == css.UnitMinContent || cs.MinWidth.Unit == css.UnitMaxContent || cs.MaxWidth.Unit == css.UnitMinContent || cs.MaxWidth.Unit == css.UnitMaxContent || cs.MaxWidth.Unit == css.UnitFitContent || cs.MinWidth.Unit == css.UnitFitContent {
		mn, mx := l.contentWidths(b, cbW)
		pick := func(u css.Unit) (float64, bool) {
			switch u {
			case css.UnitMinContent:
				return mn, true
			case css.UnitMaxContent:
				return mx, true
			case css.UnitFitContent:
				if cbW < 0 {
					return mx, true
				}
				return math.Max(mn, math.Min(mx, cbW)), true
			}
			return 0, false
		}
		if v, ok := pick(cs.MinWidth.Unit); ok {
			lo = v
		}
		if v, ok := pick(cs.MaxWidth.Unit); ok {
			hi = v
		}
	}
	if cbW >= 0 {
		// stretch (-webkit-fill-available) min/max: the containing block
		// width less the margins
		if cs.MinWidth.Unit == css.UnitStretch {
			lo = math.Max(cbW-b.margin.H(), bp)
		}
		if cs.MaxWidth.Unit == css.UnitStretch {
			hi = math.Max(cbW-b.margin.H(), bp)
		}
	}
	return lo, hi
}

func (l *lctx) specH(b *Box, cbH float64) (float64, bool) {
	cs := b.Style
	if cbH < 0 && cs.Height.HasPercent() {
		return 0, false
	}
	return fc.Height(cs, cbH, b.border.V()+b.padding.V()-b.contentBoxGutterH())
}

func (l *lctx) minMaxH(b *Box, cbH float64) (float64, float64) {
	bp := b.border.V() + b.padding.V() - b.contentBoxGutterH()
	lo, hi := fc.MinMaxHeight(b.Style, cbH, bp)
	if cbH < 0 && b.Style.MinHeight.HasPercent() {
		lo = bp
	}
	if cbH < 0 && b.Style.MaxHeight.HasPercent() {
		hi = math.Inf(1)
	}
	return lo, hi
}

// blockWidth computes the used border-box width of a block-level box in
// normal flow (CSS 2.1 §10.3.3) given the containing block width cbW and
// the width available (cbW reduced by floats for BFC roots). It also
// resolves auto horizontal margins (b.margin).
func (l *lctx) blockWidth(b *Box, cbW, avail float64) float64 {
	return l.blockWidthCB(b, cbW, avail, -1)
}

// blockWidthCB is blockWidth with the containing block height cbH (< 0:
// indefinite), which percentage (min-/max-)heights of a replaced box
// resolve against before they transfer through its ratio.
func (l *lctx) blockWidthCB(b *Box, cbW, avail, cbH float64) float64 {
	cs := b.Style
	_, autoR, _, autoL := autoMargins(cs)
	if b.kind == kindReplaced {
		w, _ := l.replacedSize(b, cbW, cbH)
		l.centerMargins(b, w, avail, autoL, autoR)
		return w
	}
	if b.kind == kindTableWrapper {
		w := l.tableWrapperWidth(b, cbW, avail)
		l.centerMargins(b, w, avail, autoL, autoR)
		return w
	}
	w, ok := l.specW(b, cbW)
	lo, hi := l.minMaxW(b, cbW)
	if !ok {
		if b.establishesBFC() && b.Parent != nil && (b.Parent.kind == kindBlock || b.Parent.kind == kindCell) && b.kind != kindBlock {
			// flex/grid containers in block flow fill like blocks
		}
		if b.Node != nil && b.Node.IsHTMLElement("button") {
			// form controls with auto width fit their content even when
			// block-level (Blink's AutoWidthShouldFitContent)
			mn, mx := l.contentWidths(b, cbW)
			w = math.Min(math.Max(mn, avail-b.margin.H()), mx)
			w = fc.ClampSize(w, lo, hi)
			l.centerMargins(b, w, avail, autoL, autoR)
			return clampf(w)
		}
		w = avail - b.margin.H()
		w = math.Max(w, b.border.H()+b.padding.H())
		w = calcSizeBox(cs.Width, w, b.border.H()+b.padding.H()-b.contentBoxGutterW(), cbW, cs)
		lo, hi = transferredMinMaxW(b, cbH, lo, hi)
		w = fc.ClampSize(w, lo, hi)
		if w != avail-b.margin.H() {
			l.centerMargins(b, w, avail, autoL, autoR)
		} else {
			if autoL {
				b.margin.Left = 0
			}
			if autoR {
				b.margin.Right = 0
			}
		}
		return clampf(w)
	}
	w = fc.ClampSize(w, lo, hi)
	l.centerMargins(b, w, avail, autoL, autoR)
	return clampf(w)
}

// centerMargins resolves auto horizontal margins for a box of border-box
// width w in avail.
func (l *lctx) centerMargins(b *Box, w, avail float64, autoL, autoR bool) {
	free := avail - w - b.margin.H()
	switch {
	case autoL && autoR:
		if free > 0 {
			b.margin.Left += free / 2
			b.margin.Right += free / 2
		}
	case autoL:
		if free > 0 {
			b.margin.Left += free
		}
	case autoR:
		if free > 0 {
			b.margin.Right += free
		}
	default:
		// over-constrained. With free space, the legacy -webkit- text-align
		// values of the containing block (<center>, align=center) align the
		// block itself, as in browsers.
		if b.Parent != nil && free > 0 {
			switch b.Parent.Style.TextAlign {
			case css.TextAlignWebkitCenter:
				b.margin.Left += free / 2
				b.margin.Right += free / 2
				return
			case css.TextAlignWebkitRight:
				b.margin.Left += free
				return
			case css.TextAlignWebkitLeft:
				return
			}
		}
		// in rtl containing blocks the left margin yields
		if b.Parent != nil && b.Parent.Style.Direction == css.DirectionRtl && free != 0 {
			b.margin.Left += free
		}
	}
}

// shrinkWidth computes the shrink-to-fit border-box width (floats,
// inline-blocks, abspos) for available width avail (margin box space).
func (l *lctx) shrinkWidth(b *Box, cbW, avail float64) float64 {
	return l.shrinkWidthCB(b, cbW, avail, -1)
}

// shrinkWidthCB is shrinkWidth with the containing block height cbH (see
// blockWidthCB).
func (l *lctx) shrinkWidthCB(b *Box, cbW, avail, cbH float64) float64 {
	if b.kind == kindReplaced {
		w, _ := l.replacedSize(b, cbW, cbH)
		return w
	}
	if b.kind == kindTableWrapper {
		return l.tableWrapperWidth(b, cbW, avail)
	}
	w, ok := l.specW(b, cbW)
	lo, hi := l.minMaxW(b, cbW)
	if !ok && b.Style.Width.Unit == css.UnitStretch && avail >= 0 {
		// width: stretch (-webkit-fill-available) fills the available space
		w, ok = math.Max(avail-b.margin.H(), b.border.H()+b.padding.H()), true
	}
	if !ok {
		mn, mx := l.contentWidthsH(b, cbW, cbH)
		a := avail - b.margin.H()
		w = math.Min(math.Max(mn, a), mx)
		lo, hi = transferredMinMaxW(b, cbH, lo, hi)
	}
	return clampf(fc.ClampSize(w, lo, hi))
}

// transferredMinMaxW narrows border-box width bounds lo/hi of a
// non-replaced box with an aspect-ratio and auto width and height by its
// min-/max-height transferred through the ratio (CSS Sizing 4 §5.1
// transferred min/max sizes): an aspect-ratio box with max-height: 200px
// is no wider than 200px times the ratio. cbH < 0 leaves percentage
// heights out.
func transferredMinMaxW(b *Box, cbH, lo, hi float64) (float64, float64) {
	cs := b.Style
	r := cs.AspectRatio.Ratio
	if r <= 0 || !cs.Width.IsAuto() || !cs.Height.IsAuto() || b.kind == kindReplaced {
		return lo, hi
	}
	bpW := b.border.H() + b.padding.H() - b.contentBoxGutterW()
	bpV := b.border.V() + b.padding.V() - b.contentBoxGutterH()
	conv := func(h float64) float64 {
		if cs.BoxSizing == css.BoxSizingBorderBox {
			return math.Max(h*r, bpW)
		}
		return math.Max(0, h-bpV)*r + bpW
	}
	hl, hh := fc.MinMaxHeight(cs, cbH, bpV)
	if !math.IsInf(hh, 1) && !(cbH < 0 && cs.MaxHeight.HasPercent()) {
		hi = math.Min(hi, math.Max(lo, conv(hh)))
	}
	if !cs.MinHeight.IsAuto() && hl > bpV && !(cbH < 0 && cs.MinHeight.HasPercent()) {
		lo = math.Max(lo, math.Min(hi, conv(hl)))
	}
	return lo, hi
}

// replacedSize computes the used border-box size of a replaced box (CSS
// 2.1 §10.3.2 / §10.6.2 with min/max per §10.4 table). cbH < 0 means
// percentages heights are auto.
func (l *lctx) replacedSize(b *Box, cbW, cbH float64) (float64, float64) {
	return l.replacedSizeMode(b, cbW, cbH, false)
}

// replacedSizeMode is replacedSize; intrinsic computes the size for the
// min-/max-content contribution, where a box with a ratio but no natural
// size and no definite width or height is 0 wide (as in Blink and Gecko)
// instead of filling the containing block (an icon <svg viewBox> in an
// auto-width wrapper made the wrapper 300px wide).
func (l *lctx) replacedSizeMode(b *Box, cbW, cbH float64, intrinsic bool) (float64, float64) {
	r := l.natural(b)
	cs := b.Style
	bpw := b.border.H() + b.padding.H()
	bph := b.border.V() + b.padding.V()
	if isTextarea(b) {
		// its scrollbars take their room from the content box: the outer
		// size does not depend on whether the text overflows
		bpw -= b.contentBoxGutterW()
		bph -= b.contentBoxGutterH()
	}
	toContent := func(v, bp float64) float64 {
		if cs.BoxSizing == css.BoxSizingBorderBox {
			return math.Max(0, v-bp)
		}
		return v
	}
	var w, h float64
	sw, okW := fc.Length(cs.Width, cbW)
	if cbW < 0 && cs.Width.HasPercent() {
		okW = false
	}
	if cs.Width.Unit == css.UnitStretch && cbW >= 0 {
		// width: stretch fills the containing block (as a border box)
		sw, okW = math.Max(0, cbW-b.margin.H()), true
		if cs.BoxSizing != css.BoxSizingBorderBox {
			sw = math.Max(0, sw-bpw)
		}
	}
	sh, okH := fc.Length(cs.Height, cbH)
	if cbH < 0 && cs.Height.HasPercent() {
		okH = false
	}
	if okW {
		sw = toContent(math.Max(sw, 0), bpw)
	}
	if okH {
		sh = toContent(math.Max(sh, 0), bph)
	}
	ratio := r.ratio
	if cs.AspectRatio.Ratio > 0 && (!cs.AspectRatio.Auto || ratio == 0) {
		ratio = cs.AspectRatio.Ratio
	}
	switch {
	case okW && okH:
		w, h = sw, sh
	case okW:
		w = sw
		if ratio > 0 {
			h = w / ratio
		} else if r.hasH {
			h = r.natH
		} else {
			h = 150
		}
	case okH:
		h = sh
		if ratio > 0 {
			w = h * ratio
		} else if r.hasW {
			w = r.natW
		} else {
			w = 300
		}
	default:
		switch {
		case r.hasW && r.hasH:
			w, h = r.natW, r.natH
		case r.hasW && ratio > 0:
			w, h = r.natW, r.natW/ratio
		case r.hasH && ratio > 0:
			w, h = r.natH*ratio, r.natH
		case ratio > 0:
			// fill the containing block width
			if intrinsic && cs.Width.HasPercent() {
				// a percentage width (treated as auto here) contributes
				// the default object width, as in Blink: a viewBox-only
				// logo <svg style="width:100%"> sizes its shrink-to-fit
				// wrapper to 300px (clamped by max-width below)
				w = 300
			} else if intrinsic {
				w = 0
			} else if cbW >= 0 {
				w = math.Max(0, cbW-b.margin.H()-bpw)
			} else {
				w = 300
			}
			h = w / ratio
		default:
			w, h = 300, 150
			if r.hasW {
				w = r.natW
			}
			if r.hasH {
				h = r.natH
			}
		}
	}
	// min/max constraints (content box)
	loW, hiW := fc.MinMaxWidth(cs, cbW, 0)
	loH, hiH := fc.MinMaxHeight(cs, cbH, 0)
	if cs.BoxSizing == css.BoxSizingBorderBox {
		loW, hiW = math.Max(0, loW-bpw), hiW-bpw
		loH, hiH = math.Max(0, loH-bph), hiH-bph
	}
	if cbH < 0 && cs.MinHeight.HasPercent() {
		loH = 0
	}
	if cbH < 0 && cs.MaxHeight.HasPercent() {
		hiH = math.Inf(1)
	}
	if !okW && !okH && ratio > 0 && (w > hiW || w < loW || h > hiH || h < loH) {
		// §10.4 constraint table for both auto with a ratio
		w0, h0 := w, h
		cw := fc.ClampSize(w0, loW, hiW)
		ch := fc.ClampSize(h0, loH, hiH)
		switch {
		case w0 > hiW && h0 > hiH:
			if hiW/w0 <= hiH/h0 {
				w, h = hiW, math.Max(loH, hiW*h0/w0)
			} else {
				w, h = math.Max(loW, hiH*w0/h0), hiH
			}
		case w0 < loW && h0 < loH:
			if loW/w0 <= loH/h0 {
				w, h = math.Min(hiW, loH*w0/h0), loH
			} else {
				w, h = loW, math.Min(hiH, loW*h0/w0)
			}
		case w0 > hiW:
			w, h = hiW, math.Max(hiW*h0/w0, loH)
		case w0 < loW:
			w, h = loW, math.Min(loW*h0/w0, hiH)
		case h0 > hiH:
			w, h = math.Max(hiH*w0/h0, loW), hiH
		case h0 < loH:
			w, h = math.Min(loH*w0/h0, hiW), loH
		default:
			w, h = cw, ch
		}
	} else {
		nw := fc.ClampSize(w, loW, hiW)
		nh := fc.ClampSize(h, loH, hiH)
		if ratio > 0 && !okH && nw != w {
			nh = fc.ClampSize(nw/ratio, loH, hiH)
		} else if ratio > 0 && !okW && nh != h {
			nw = fc.ClampSize(nh*ratio, loW, hiW)
		}
		w, h = nw, nh
	}
	return clampf(math.Max(0, w) + bpw), clampf(math.Max(0, h) + bph)
}

// replacedFlexContentSize computes a replaced flex item's content-based
// border-box size ignoring its own width/min-width/max-width (which the flex
// algorithm applies after determining the flex base size).
func (l *lctx) replacedFlexContentSize(b *Box, cbW, cbH float64) (float64, float64) {
	orig := b.Style
	if orig != nil && (!orig.Width.IsAuto() || !orig.MinWidth.IsAuto() || !orig.MaxWidth.IsNone()) {
		s := orig.Clone()
		s.Width = css.LengthAuto
		s.MinWidth = css.LengthAuto
		s.MaxWidth = css.LengthNone
		b.Style = s
		defer func() { b.Style = orig }()
	}
	return l.replacedSizeMode(b, cbW, cbH, false)
}

// definiteContentH returns b's definite content-box height if known.
func (l *lctx) definiteContentH(b *Box, cbH, forcedH float64) (float64, bool) {
	if l.indefH == b {
		return 0, false
	}
	bp := b.border.V() + b.padding.V()
	if forcedH >= 0 {
		return math.Max(0, forcedH-bp), true
	}
	if b.abspos && b.H > 0 && b.Style.Height.IsAuto() && !b.Style.Top.IsAuto() && !b.Style.Bottom.IsAuto() {
		return math.Max(0, b.H-bp), true
	}
	// Intrinsic min-height/max-height keywords depend on content height,
	// so the container's height is indefinite until content is laid out.
	if isIntrinsicHeightKeyword(b.Style.MinHeight) || isIntrinsicHeightKeyword(b.Style.MaxHeight) {
		return 0, false
	}
	if h, ok := l.specH(b, cbH); ok {
		lo, hi := l.minMaxH(b, cbH)
		h = fc.ClampSize(h, lo, hi)
		return math.Max(0, h-bp), true
	}
	if h, ok := l.quirksFillH(b, cbH); ok {
		return math.Max(0, h-bp), true
	}
	if h, ok := ratioBorderH(b); ok {
		// a height from aspect-ratio and the used width is definite
		// (CSS Sizing 4 §5.2): percentage heights inside resolve
		// against it
		lo, hi := l.minMaxH(b, cbH)
		h = fc.ClampSize(h, lo, hi)
		return math.Max(0, h-bp), true
	}
	return 0, false
}

// ratioBorderH is the border-box height that aspect-ratio gives a
// non-replaced block, flex or grid container from its used width.
func ratioBorderH(b *Box) (float64, bool) {
	if b.Style.AspectRatio.Ratio <= 0 || (b.kind != kindBlock && b.kind != kindFlex && b.kind != kindGrid) {
		return 0, false
	}
	bp := b.border.V() + b.padding.V()
	r := b.Style.AspectRatio.Ratio
	hh := b.W / r
	if b.Style.BoxSizing != css.BoxSizingBorderBox {
		hh = math.Max(0, b.W-b.border.H()-b.padding.H())/r + bp
	}
	return math.Max(hh, bp), true
}

// quirksFillH returns the border-box height that html and body get from
// the quirks-mode "html element fills the viewport" and "body element
// fills the html element" quirks (HTML §15.3.7 / quirks spec §3.6-3.7):
// a minimum height that also serves for percentage resolution.
func (l *lctx) quirksFillH(b *Box, cbH float64) (float64, bool) {
	if !l.quirks || b.Node == nil || b.pseudo != css.PseudoNone || b.kind != kindBlock || !b.inFlow() || b.inline || b.vert != vertNone {
		return 0, false
	}
	if !b.Style.Height.IsAuto() {
		return 0, false
	}
	switch {
	case b.Parent == nil && b.Node.IsHTMLElement("html"):
		return math.Max(0, l.vp.H-b.margin.V()), true
	case b.Parent != nil && b.Parent.Parent == nil && b.Node.IsHTMLElement("body") && cbH >= 0:
		return math.Max(0, cbH-b.margin.V()), true
	}
	return 0, false
}

// quirksPercentCB reports whether, in quirks mode, block b with an auto
// height is skipped when its descendants resolve percentage heights (the
// "percentage height calculation quirk"): they use b's containing block
// height instead.
func (l *lctx) quirksPercentCB(b *Box) bool {
	if !l.quirks || b.kind != kindBlock || b.abspos || b.Parent == nil || b.vert != vertNone {
		return false
	}
	if b.Parent.kind == kindFlex || b.Parent.kind == kindGrid {
		return false
	}
	return b.Style.Height.IsAuto()
}

// usedHeight finishes the border-box height of b given its content height.
func (l *lctx) usedHeight(b *Box, contentH, cbH, forcedH float64) float64 {
	bp := b.border.V() + b.padding.V()
	b.autoH = clampf(math.Max(contentH, 0) + bp)
	if forcedH >= 0 {
		return clampf(math.Max(forcedH, bp))
	}
	if b.kind == kindCell {
		return clampf(contentH + bp) // the table algorithm applies cell heights
	}
	h, ok := l.specH(b, cbH)
	if !ok {
		h = contentH + bp
		if fh, ok := l.quirksFillH(b, cbH); ok {
			h = math.Max(h, fh)
		}
		if hh, ok := ratioBorderH(b); ok {
			// min-height: auto is content-based only for boxes whose
			// overflow is visible (CSS Sizing 4 §5.1 automatic minimum)
			if b.Style.MinHeight.IsAuto() && !b.isScrollContainer() && b.Style.OverflowY != css.OverflowClip {
				h = math.Max(h, hh)
			} else {
				h = hh
			}
		}
	}
	h = calcSizeBox(b.Style.Height, h, bp-b.contentBoxGutterH(), cbH, b.Style)
	lo, hi := l.minMaxH(b, cbH)
	if isIntrinsicHeightKeyword(b.Style.MinHeight) {
		lo = contentH + bp
	}
	if isIntrinsicHeightKeyword(b.Style.MaxHeight) {
		hi = contentH + bp
	}
	return clampf(fc.ClampSize(h, lo, hi))
}

func isIntrinsicHeightKeyword(l css.Length) bool {
	return l.Unit == css.UnitMinContent || l.Unit == css.UnitMaxContent || l.Unit == css.UnitFitContent
}
