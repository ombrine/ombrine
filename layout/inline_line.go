package layout

import (
	"math"
	"strings"

	"browser/css"
	"browser/gfx/text"
	"browser/layout/fc"
)

// maxMergedFragBytes bounds the text of one fragment made by merging the
// break segments of a text item on a line: ordinary lines (a few hundred
// bytes) still merge whole, while position queries on a fragment, which
// scan its glyphs, stay cheap on hostile very wide lines.
const maxMergedFragBytes = 256

// vnode is an inline box (or the root inline box / an atomic inline) taking
// part in vertical alignment on one line.
type vnode struct {
	item   int // open item index (-1 root), or atomic item index
	atomic bool
	parent int
	font   *fontInfo
	lh     float64
	top    float64 // layout bounds relative to own baseline
	bot    float64
	shift  float64 // baseline offset from parent baseline (positive down)
	tb     int     // 1 = top aligned, 2 = bottom aligned
	abs    float64 // baseline relative to root baseline
	x0, x1 float64 // horizontal extent on the line
	hasX   bool
	start  bool
	end    bool
	openX  float64
	closeX float64
	openW  float64
	closeW float64
}

// trimHang takes the hanging white space off the end of a line, at most
// excess wide, and reports whether it removed any. With keepPreserved it
// stops at preserved (pre-wrap) spaces and tabs, newlines aside.
func (lb *lineBreaker) trimHang(parts []part, excess float64, keepPreserved bool) bool {
	para := lb.d.para
	trimmed := false
	for k := len(parts) - 1; k >= 0; k-- {
		p := &parts[k]
		it := &lb.d.items[p.it]
		if it.kind == itClose || it.kind == itFloat || it.kind == itAbs || it.kind == itBR || it.kind == itOpen {
			continue
		}
		if it.kind != itText {
			break
		}
		preserved := it.ws == css.WhiteSpaceCollapsePreserve
		hang := it.ws == css.WhiteSpaceCollapseCollapse || it.ws == css.WhiteSpaceCollapsePreserveBreaks || (preserved && !it.nowrap)
		if !hang {
			break
		}
		for p.to > p.from && excess > eps {
			c := para[p.to-1]
			if c != ' ' && c != '\n' && !(preserved && c == '\t') || preserved && keepPreserved && c != '\n' {
				break
			}
			excess -= it.textWidth(p.to-1, p.to)
			p.to--
			trimmed = true
		}
		if p.to > p.from {
			break
		}
	}
	return trimmed
}

// measure sets the advance of every part of a line that starts x from the
// content start edge, and returns their sum.
func (lb *lineBreaker) measure(parts []part, x float64) float64 {
	d := lb.d
	items := d.items
	para := d.para
	total := 0.0
	// the run of consecutive parts of one text item being measured
	runIt, runFrom, runTo, runW := -1, 0, 0, 0.0
	for k := range parts {
		p := &parts[k]
		it := &items[p.it]
		if it.kind != itText {
			runIt = -1
		}
		switch it.kind {
		case itText:
			// Blink snaps each text item's inline size on the line up to
			// its 1/64 px layout unit (LayoutUnit::FromFloatCeil): the
			// whole run, not each word of it, as intrinsic sizes do
			// (runAcc), or an exactly fitting line overflows its
			// shrink-to-fit box by a few units (spurious ellipsis)
			if p.it != runIt || p.from != runTo {
				runIt, runFrom, runW = p.it, p.from, 0
			}
			cw := ceilLU(it.textWidth(runFrom, p.to))
			p.w = cw - runW
			runW, runTo = cw, p.to
		case itOpen, itClose:
			p.w = it.edge
		case itAtomic:
			p.w = it.w
		default:
			p.w = 0
		}
		total += p.w
	}
	// 2b. tab stops: a preserved tab advances to the next multiple of the
	// tab size from the content start edge, skipping a stop closer than
	// half a space (Blink's Font::TabWidth)
	if !d.hasBidi {
		for k := range parts {
			p := &parts[k]
			it := &items[p.it]
			p.tabs = p.tabs[:0]
			if it.kind == itText && it.ws != css.WhiteSpaceCollapseCollapse && strings.IndexByte(para[p.from:p.to], '\t') >= 0 {
				total -= p.w
				p.w = lb.tabWidths(p, it, x)
				total += p.w
			}
			x += p.w
		}
	}
	return total
}

// finish finalizes one line: trims trailing spaces, orders and positions
// the parts, computes vertical alignment, applies text-align and emits
// fragments.
func (lb *lineBreaker) finish(parts []part, left, ind, avail float64, lastLine, hasContent bool) {
	d := lb.d
	items := d.items
	para := d.para
	// 1. trim trailing hangable spaces. Preserved spaces before a forced
	// break or the end of the block hang only as far as they overflow
	// (CSS Text 3 §4.1.2), so those are trimmed after measuring.
	lb.trimHang(parts, math.Inf(1), lastLine)
	// 2. widths
	total := lb.measure(parts, left+ind)
	// (twice at most: measure rounds up, so the first trim can fall just short)
	for n := 0; n < 2 && lastLine && total > avail+eps && lb.trimHang(parts, total-avail, false); n++ {
		total = lb.measure(parts, left+ind)
	}
	// 3. visual order
	order := make([]int, len(parts))
	for k := range order {
		order[k] = k
	}
	if d.hasBidi {
		order = bidiOrder(parts, items, d.rtl)
	}
	// 4. alignment
	cs := lb.root.Style
	rtl := cs.Direction == css.DirectionRtl
	align := cs.TextAlign
	if lastLine {
		switch cs.TextAlignLast {
		case css.TextAlignLastStart:
			align = css.TextAlignStart
		case css.TextAlignLastEnd:
			align = css.TextAlignEnd
		case css.TextAlignLastLeft:
			align = css.TextAlignLeft
		case css.TextAlignLastRight:
			align = css.TextAlignRight
		case css.TextAlignLastCenter:
			align = css.TextAlignCenter
		case css.TextAlignLastJustify:
			align = css.TextAlignJustify
		default:
			if align == css.TextAlignJustify {
				align = css.TextAlignStart
			}
		}
	}
	free := avail - total
	offset := 0.0
	justify := 0.0
	switch align {
	case css.TextAlignCenter, css.TextAlignWebkitCenter:
		offset = free / 2
	case css.TextAlignRight, css.TextAlignWebkitRight:
		offset = free
	case css.TextAlignEnd:
		if !rtl {
			offset = free
		}
	case css.TextAlignStart, css.TextAlignMatchParent:
		if rtl {
			offset = free
		}
	case css.TextAlignLeft, css.TextAlignWebkitLeft:
	case css.TextAlignJustify:
		if free > 0 {
			n := 0
			for _, k := range order {
				p := parts[k]
				if items[p.it].kind == itText {
					for q := p.from; q < p.to; q++ {
						if para[q] == ' ' {
							n++
						}
					}
				}
			}
			if n > 0 {
				justify = free / float64(n)
			} else if rtl {
				offset = free
			}
		} else if rtl {
			offset = free
		}
	}
	if free < 0 && (align == css.TextAlignCenter || align == css.TextAlignRight || align == css.TextAlignEnd || (rtl && align != css.TextAlignLeft)) {
		// overflowing lines start at the start edge
		if !rtl {
			offset = 0
		}
	}
	startX := lb.cx + left + offset
	if !rtl {
		startX += ind
	} else {
		startX -= 0
	}
	// 5. x positions (visual order) with justification
	x := startX
	for _, k := range order {
		p := &parts[k]
		p.x = x
		if justify > 0 && items[p.it].kind == itText {
			n := 0
			for q := p.from; q < p.to; q++ {
				if para[q] == ' ' {
					n++
				}
			}
			p.w += justify * float64(n)
		}
		x += p.w
	}
	lineW := x - startX

	// 6. vertical alignment
	rootStyle, strut, strutH := lb.root.Style, lb.strut, lb.strutH
	if lb.firstStyle != nil && len(lb.lines) == 0 {
		// ::first-line: the root inline box takes the first-line metrics
		rootStyle = lb.firstStyle
		strut = lb.l.font(rootStyle)
		strutH = lb.l.lineHeight(rootStyle, strut)
	}
	nodes := []vnode{{item: -1, parent: -1, font: strut, lh: strutH}}
	lb.setBounds(&nodes[0], rootStyle)
	stack := []int{0}
	for _, oi := range lb.open {
		n := vnode{item: oi, parent: stack[len(stack)-1]}
		lb.initNode(&n)
		lb.setShift(&n, nodes, lb.boxStyle(items[oi].box))
		nodes = append(nodes, n)
		stack = append(stack, len(nodes)-1)
	}
	partNode := make([]int, len(parts))
	for k := range parts {
		p := parts[k]
		it := &items[p.it]
		switch it.kind {
		case itOpen:
			n := vnode{item: p.it, parent: stack[len(stack)-1], start: true}
			lb.initNode(&n)
			lb.setShift(&n, nodes, lb.boxStyle(it.box))
			nodes = append(nodes, n)
			stack = append(stack, len(nodes)-1)
			partNode[k] = len(nodes) - 1
		case itClose:
			top := stack[len(stack)-1]
			if len(stack) > 1 && nodes[top].item >= 0 && items[nodes[top].item].box == it.box {
				nodes[top].end = true
				partNode[k] = top
				stack = stack[:len(stack)-1]
			} else {
				partNode[k] = top
			}
		case itAtomic:
			n := vnode{item: p.it, atomic: true, parent: stack[len(stack)-1]}
			c := it.box
			n.top = -it.ascent
			n.bot = c.marginBoxH() - it.ascent
			n.font = nodes[n.parent].font
			lb.setShift(&n, nodes, c.Style)
			nodes = append(nodes, n)
			partNode[k] = len(nodes) - 1
		default:
			partNode[k] = stack[len(stack)-1]
			if it.kind == itText && p.to > p.from {
				lb.addUsedFonts(&nodes[partNode[k]], it, p.from, p.to)
			}
		}
	}
	// carried-open boxes for the next line
	lb.open = lb.open[:0]
	for _, ni := range stack[1:] {
		lb.open = append(lb.open, nodes[ni].item)
	}
	// absolute baselines (parents precede children)
	for k := 1; k < len(nodes); k++ {
		n := &nodes[k]
		if n.tb != 0 {
			n.abs = 0
			continue
		}
		n.abs = nodes[n.parent].abs + n.shift
	}
	inTB := func(k int) int {
		for ; k > 0; k = nodes[k].parent {
			if nodes[k].tb != 0 {
				return k
			}
		}
		return -1
	}
	lineTop, lineBot := math.Inf(1), math.Inf(-1)
	if hasContent {
		for k := range nodes {
			if inTB(k) >= 0 {
				continue
			}
			lineTop = math.Min(lineTop, nodes[k].abs+nodes[k].top)
			lineBot = math.Max(lineBot, nodes[k].abs+nodes[k].bot)
		}
	}
	if math.IsInf(lineTop, 1) {
		lineTop, lineBot = 0, 0
	}
	if hasContent && lb.hasMarker && len(lb.lines) == 0 {
		// an outside marker sits on the first line's baseline and its line
		// box takes part in the line height (as in Blink)
		lineTop = math.Min(lineTop, lb.markerTop)
		lineBot = math.Max(lineBot, lb.markerBot)
	}
	for k := range nodes {
		if nodes[k].tb == 0 {
			continue
		}
		sTop, sBot := math.Inf(1), math.Inf(-1)
		for j := range nodes {
			if j == k || isDesc(nodes, j, k) {
				rel := nodes[j].abs
				if j != k {
					rel = relTo(nodes, j, k)
				}
				sTop = math.Min(sTop, rel+nodes[j].top)
				sBot = math.Max(sBot, rel+nodes[j].bot)
			}
		}
		h := sBot - sTop
		if lineBot-lineTop < h {
			if nodes[k].tb == 1 {
				lineBot = lineTop + h
			} else {
				lineTop = lineBot - h
			}
		}
		if nodes[k].tb == 1 {
			nodes[k].abs = lineTop - sTop
		} else {
			nodes[k].abs = lineBot - sBot
		}
		for j := range nodes {
			if isDesc(nodes, j, k) {
				nodes[j].abs = nodes[k].abs + relTo(nodes, j, k)
			}
		}
	}
	if !hasContent {
		lineTop, lineBot = 0, 0
	}
	lineH := lineBot - lineTop
	// text-emphasis marks may move the line down (emphasis.go)
	annoShift, annoUnder := lb.emphasisShift(parts, partNode, nodes, lineTop, lineBot, hasContent)
	lineY := lb.cy + lb.y + annoShift // line top (IFC coords)
	baseY := lineY - lineTop          // root baseline (IFC coords)

	ln := &lineBox{x: lb.cx + left, y: lineY, w: avail + ind, h: lineH, baseline: baseY, width: lineW, hasContent: hasContent}
	// 7. fragments
	for k := range parts {
		p := parts[k]
		ni := partNode[k]
		n := &nodes[ni]
		it := &items[p.it]
		switch it.kind {
		case itOpen:
			n.openX, n.openW = p.x, p.w
		case itClose:
			n.closeX, n.closeW = p.x+p.w, p.w
		}
		// extend ranges of node and ancestors
		x0, x1 := p.x, p.x+p.w
		for j := ni; j > 0; j = nodes[j].parent {
			nd := &nodes[j]
			if !nd.hasX {
				nd.x0, nd.x1, nd.hasX = x0, x1, true
			} else {
				nd.x0 = math.Min(nd.x0, x0)
				nd.x1 = math.Max(nd.x1, x1)
			}
		}
	}
	// inline box fragments first (painted below their content)
	for k := 1; k < len(nodes); k++ {
		n := &nodes[k]
		if n.atomic || n.item < 0 {
			continue
		}
		it := &items[n.item]
		b := it.box
		x0, x1 := n.x0, n.x1
		if !n.hasX {
			x0, x1 = startX, startX
		}
		if n.start && n.end && n.closeX-n.closeW < n.openX {
			// the box's run was reversed (bidi): its end edge is on the
			// left of its start edge
			x0 = n.closeX - n.closeW + b.margin.Right
			x1 = n.openX + n.openW - b.margin.Left
		} else {
			if n.start {
				x0 = n.openX + b.margin.Left
			}
			if n.end {
				x1 = n.closeX - b.margin.Right
			}
		}
		f := n.font
		base := baseY + n.abs
		fr := &frag{kind: fragBox, box: b, x: x0, w: math.Max(0, x1-x0), font: f, style: b.Style,
			y: base - f.ascent - b.padding.Top - b.border.Top, baseline: base, startEdge: n.start, endEdge: n.end}
		fr.h = f.ascent + f.descent + b.padding.V() + b.border.V()
		ln.frags = append(ln.frags, fr)
	}
	for oi := 0; oi < len(order); {
		k := order[oi]
		p := parts[k]
		it := &items[p.it]
		n := &nodes[partNode[k]]
		if it.kind == itText {
			if p.to <= p.from {
				oi++
				continue
			}
			f := it.font
			base := baseY + n.abs
			// Consecutive break segments of one left-to-right text item
			// on this line become one fragment. Each segment's glyphs
			// are placed at their snapped x inside the fragment, so the
			// painted positions are exactly those of separate fragments;
			// neighboring segments share the fragment's style, font and
			// decoration.
			// A merged fragment covers at most maxMergedFragBytes of text:
			// caret, selection and find queries scan a fragment's glyphs,
			// so a hostile very wide line must not become one huge run.
			merge := !d.hasBidi && it.level%2 == 0 && justify == 0 && len(p.tabs) == 0 && it.symbol == 0
			lastOi := oi
			if merge {
				for lastOi+1 < len(order) {
					k2 := order[lastOi+1]
					p2 := parts[k2]
					it2 := &items[p2.it]
					if it2.kind != itText || p2.it != p.it || p2.to <= p2.from ||
						p2.from != parts[order[lastOi]].to || len(p2.tabs) != 0 || it2.symbol != 0 ||
						p2.to-p.from > maxMergedFragBytes {
						break
					}
					lastOi++
				}
			}
			if lastOi > oi {
				lastP := parts[order[lastOi]]
				g := lb.sliceGlyphs(p.it, p.from, lastP.to, false, false)
				x0 := p.x
				gi := 0
				for pi := oi; pi <= lastOi; pi++ {
					pp := parts[order[pi]]
					rel0, rel1 := pp.from-it.start, pp.to-it.start
					for gi < len(g) && int(g[gi].Cluster) < rel0 {
						gi++
					}
					g0 := gi
					for gi < len(g) && int(g[gi].Cluster) < rel1 {
						gi++
					}
					if g0 >= gi {
						continue
					}
					// sliceGlyphs laid the glyphs out continuously from 0;
					// shift this segment to its snapped line position.
					shift := (pp.x - x0) - g[g0].X
					for j := g0; j < gi; j++ {
						g[j].X += shift
					}
				}
				fr := &frag{kind: fragText, box: it.box, x: p.x, w: (lastP.x + lastP.w) - p.x, y: base - f.ascent, h: f.ascent + f.descent,
					baseline: base, glyphs: g, gfonts: it.gfonts, font: f, style: it.style, decos: it.decos, level: it.level,
					start: int32(p.from), end: int32(lastP.to), item: int32(p.it), cbase: int32(it.start), symbol: it.symbol}
				ln.frags = append(ln.frags, fr)
				oi = lastOi + 1
				continue
			}
			// (tab stops and justification change the advances: on a copy)
			g := lb.sliceGlyphs(p.it, p.from, p.to, it.level%2 == 1, len(p.tabs) > 0 || justify > 0)
			if len(p.tabs) > 0 {
				applyTabs(g, it, p.tabs)
			}
			if justify > 0 {
				g = justifyGlyphs(g, para[it.start:], justify)
			}
			fr := &frag{kind: fragText, box: it.box, x: p.x, w: p.w, y: base - f.ascent, h: f.ascent + f.descent,
				baseline: base, glyphs: g, gfonts: it.gfonts, font: f, style: it.style, decos: it.decos, level: it.level,
				start: int32(p.from), end: int32(p.to), item: int32(p.it), cbase: int32(it.start), symbol: it.symbol}
			ln.frags = append(ln.frags, fr)
			oi++
			continue
		}
		switch it.kind {
		case itAtomic:
			c := it.box
			base := baseY + n.abs
			top := base + n.top // margin-box top
			ox, oy := inlineOrigin(c.Parent, lb.root)
			c.X = p.x + c.margin.Left - ox
			c.Y = top + c.margin.Top - oy
			lb.l.applyRelative(c, lb.cw, lb.cbH)
			ln.frags = append(ln.frags, &frag{kind: fragAtomic, box: c, x: p.x, w: p.w, y: top, h: c.marginBoxH(), baseline: base})
		case itAbs:
			c := it.box
			ox, oy := inlineOrigin(c.Parent, lb.root)
			sx, sy := p.x-ox, lineY-oy
			if c.Style.Display.Outer == css.DisplayOuterBlock && lb.l.absBlockStatic(c) {
				// block-level abspos in inline content: static position is
				// at the line start, below the line when inline content
				// precedes it on the line
				sx = lb.cx - ox
				if hasContent && partsBefore(items, parts, k) {
					sy = lineY + lineH - oy
				}
			}
			c.setStatic(sx, sy)
			lb.l.registerAbs(c)
		}
		oi++
	}
	if lb.l.clamp != nil {
		lb.l.clampLine(lb.root, ln, hasContent)
	}
	// ellipsis
	if cs.TextOverflow == css.TextOverflowEllipsis && cs.OverflowX != css.OverflowVisible && lineW > avail+eps {
		if rtl {
			// the end edge is on the left: content overflows there
			lb.l.ellipsizeLineRTL(lb.root, ln, lb.cx+left)
		} else {
			lb.l.ellipsizeLine(lb.root, ln, lb.cx+left+ind+avail)
		}
	}
	lb.lines = append(lb.lines, ln)
	lb.y += annoShift + lineH + annoUnder
}

// partsBefore reports whether parts[:k] hold inline content (text or
// atomic inlines) that precedes an abspos box on its line.
func partsBefore(items []inlineItem, parts []part, k int) bool {
	for j := 0; j < k && j < len(parts); j++ {
		switch items[parts[j].it].kind {
		case itText:
			if parts[j].to > parts[j].from && parts[j].w > 0 {
				return true
			}
		case itAtomic:
			return true
		}
	}
	return false
}

func (lb *lineBreaker) initNode(n *vnode) {
	it := &lb.d.items[n.item]
	cs := lb.boxStyle(it.box)
	n.font = lb.l.font(cs)
	n.lh = lb.l.lineHeight(cs, n.font)
	lb.setBounds(n, cs)
}

// boxStyle returns the style of inline box b on the current line: the
// ::first-line derived style on the first line.
func (lb *lineBreaker) boxStyle(b *Box) *css.ComputedStyle {
	if lb.firstStyle != nil && len(lb.lines) == 0 && lb.d.firstDerive != nil {
		if ds := lb.d.firstDerive(b.Style); ds != nil {
			return ds
		}
	}
	return b.Style
}

func (lb *lineBreaker) setBounds(n *vnode, cs *css.ComputedStyle) {
	f := n.font
	// Blink floors the half-leading above the baseline (in 1/64 px
	// LayoutUnits) and gives the remainder to the descent side.
	lead := n.lh - (f.ascent + f.descent)
	hl := math.Floor(lead / 2)
	n.top = -(f.ascent + hl)
	n.bot = f.descent + lead - hl
}

// addUsedFonts widens the layout bounds of n, the inline box holding
// para[from:to] of text item it, by the fonts other than the primary one
// that render those characters (font fallback, later font-family
// entries), when the item's line-height is normal: each such font
// counts with its rounded ascent and descent and the half-leading of its
// own normal line height, as Blink does (NGInlineBoxState::
// AccumulateUsedFonts). CJK text in a Latin primary font gets the CJK
// font's taller line box, which centres it like Chromium.
func (lb *lineBreaker) addUsedFonts(n *vnode, it *inlineItem, from, to int) {
	f := it.font
	if f == nil || f.face == nil || it.style == nil || it.style.LineHeight.Kind == css.LineHeightNumber ||
		it.style.LineHeight.Kind == css.LineHeightLength {
		return
	}
	gs := it.glyphs
	// clusters are non-decreasing in logical order (sliceGlyphs)
	a, b := from-it.start, to-it.start
	lo, hi := 0, len(gs)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if int(gs[m].Cluster) < a {
			lo = m + 1
		} else {
			hi = m
		}
	}
	primary := text.BaseFace(f.face)
	var last text.Face = f.face
	for i := lo; i < len(gs) && int(gs[i].Cluster) < b; i++ {
		g := gs[i].FaceOf(it.gfonts)
		if g == last || g == nil {
			continue
		}
		last = g
		bf := text.BaseFace(g)
		if bf == primary || bf == nil {
			continue
		}
		m := text.MetricsAt(bf, f.size)
		asc, desc, gap := roundFontMetrics(m.Ascent, m.Descent, m.LineGap)
		if !finite(asc) || !finite(desc) || !finite(gap) || asc+desc <= 0 {
			continue
		}
		asc, desc, gap = clampf(asc), clampf(desc), clampf(gap)
		hl := math.Floor(gap / 2)
		n.top = math.Min(n.top, -(asc + hl))
		n.bot = math.Max(n.bot, desc+gap-hl)
	}
}

// setShift computes the baseline shift of n relative to its parent.
func (lb *lineBreaker) setShift(n *vnode, nodes []vnode, cs *css.ComputedStyle) {
	p := &nodes[n.parent]
	pf := p.font
	va := cs.VerticalAlign
	switch va.Keyword {
	case css.VerticalAlignKeywordBaseline:
		n.shift = 0
	case css.VerticalAlignKeywordSub:
		n.shift = pf.size/5 + 1
	case css.VerticalAlignKeywordSuper:
		n.shift = -(pf.size/3 + 1)
	case css.VerticalAlignKeywordTextTop:
		n.shift = -pf.ascent - n.top
	case css.VerticalAlignKeywordTextBottom:
		n.shift = pf.descent - n.bot
	case css.VerticalAlignKeywordMiddle:
		n.shift = -pf.xHeight/2 - (n.top+n.bot)/2
	case css.VerticalAlignKeywordTop:
		n.tb = 1
	case css.VerticalAlignKeywordBottom:
		n.tb = 2
	case css.VerticalAlignKeywordLength:
		base := n.lh
		if n.atomic {
			base = lb.l.lineHeight(cs, lb.l.font(cs))
		}
		n.shift = -fc.LengthOr(va.Length, base, 0)
	}
}

func isDesc(nodes []vnode, j, k int) bool {
	for x := nodes[j].parent; x >= 0; x = nodes[x].parent {
		if x == k {
			return true
		}
	}
	return false
}

// relTo returns node j's baseline relative to ancestor k's baseline.
func relTo(nodes []vnode, j, k int) float64 {
	r := 0.0
	for x := j; x != k && x > 0; x = nodes[x].parent {
		if nodes[x].tb != 0 && x != j {
			break
		}
		r += nodes[x].shift
	}
	return r
}

// sliceHint remembers where sliceGlyphs found the start of the previous
// slice of an item's glyphs (valid for the glyph slice base[:n]).
type sliceHint struct {
	base  *text.PackedGlyph
	n     int32
	a, g0 int32
}

// sliceGlyphs returns the glyphs of the text [from, to) of item k rebased
// to x=0, reversed for right-to-left runs.
//
// A left-to-right fragment shares the glyphs of its item instead of
// copying them (the copies were a quarter of what the layout of a page of
// text kept): the part is rebased in place. Nothing else reads the X of
// an item's glyphs (widths come from cum and the advances), and the parts
// of the lines of one run are disjoint. Glyphs that a fragment shares are
// never written again, since the fragments of an earlier run may still be
// read (an earlier tree's display list, a recorded paint): a later run
// over the items (ifcData.aliased) copies the glyphs of an item before it
// rebases a part of them differently (lb.cow). own asks for a copy the
// caller may change (tab stops, justification); right-to-left parts are
// reversed copies.
func (lb *lineBreaker) sliceGlyphs(k, from, to int, rtl, own bool) text.PackedGlyphs {
	it := &lb.d.items[k]
	a, b := from-it.start, to-it.start
	gs := it.glyphs
	g0 := 0
	// Lines slice an item front to back: resume the scan where the
	// previous slice of the same glyphs started (every glyph before it has
	// a cluster below the previous, smaller a). Rescanning from 0 made a
	// long paragraph quadratic (25k words: 7s, 50k: 30s).
	h := &it.slice
	if len(gs) > 0 && h.base == &gs[0] && int(h.n) == len(gs) && int(h.a) <= a {
		g0 = int(h.g0)
	}
	for g0 < len(gs) && int(gs[g0].Cluster) < a {
		g0++
	}
	if len(gs) > 0 {
		*h = sliceHint{base: &gs[0], n: int32(len(gs)), a: int32(a), g0: int32(g0)}
	}
	g1 := g0
	for g1 < len(gs) && int(gs[g1].Cluster) < b {
		g1++
	}
	if rtl || own || g1 == g0 {
		out := make(text.PackedGlyphs, g1-g0)
		copy(out, gs[g0:g1])
		if rtl {
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
		}
		x := 0.0
		for i := range out {
			out[i].X = x
			x += out[i].Advance
		}
		return out
	}
	seg := gs[g0:g1:g1]
	x := 0.0
	i := 0
	for ; i < len(seg) && math.Float64bits(seg[i].X) == math.Float64bits(x); i++ {
		x += seg[i].Advance
	}
	if i < len(seg) {
		// the part is not rebased as needed yet
		if !lb.fresh && (k >= len(lb.cow) || !lb.cow[k]) {
			// the fragments of an earlier run may share the glyphs
			ng := make(text.PackedGlyphs, len(gs))
			copy(ng, gs)
			it.glyphs, gs = ng, ng
			seg = gs[g0:g1:g1]
			h.base = &gs[0]
			if lb.cow == nil {
				lb.cow = make([]bool, len(lb.d.items))
			}
			if k < len(lb.cow) {
				lb.cow[k] = true
			}
		}
		for ; i < len(seg); i++ {
			seg[i].X = x
			x += seg[i].Advance
		}
	}
	lb.d.aliased = true
	return seg
}

// justifyGlyphs widens space glyphs by extra. s is the item text (clusters
// index into it).
func justifyGlyphs(g text.PackedGlyphs, s string, extra float64) text.PackedGlyphs {
	x := 0.0
	for i := range g {
		c := int(g[i].Cluster)
		if c >= 0 && c < len(s) && s[c] == ' ' {
			g[i].Advance += extra
		}
		g[i].X = x
		x += g[i].Advance
	}
	return g
}

// bidiOrder returns the visual order of parts (UAX #9 L2).
func bidiOrder(parts []part, items []inlineItem, rtl bool) []int {
	n := len(parts)
	order := make([]int, n)
	levels := make([]uint8, n)
	baseLevel := uint8(0)
	if rtl {
		baseLevel = 1
	}
	// Precompute nearest non-neutral levels to the right and left in O(N).
	nextLv := make([]uint8, n)
	curR := baseLevel
	for k := n - 1; k >= 0; k-- {
		jt := &items[parts[k].it]
		if jt.kind == itText || jt.kind == itAtomic {
			curR = jt.level
		}
		nextLv[k] = curR
	}
	prevLv := make([]uint8, n)
	hasPrev := make([]bool, n)
	curL, seenL := baseLevel, false
	for k := 0; k < n; k++ {
		prevLv[k] = curL
		hasPrev[k] = seenL
		jt := &items[parts[k].it]
		if jt.kind == itText || jt.kind == itAtomic {
			curL = jt.level
			seenL = true
		}
	}
	maxL, minOdd := uint8(0), uint8(255)
	for k := range parts {
		order[k] = k
		it := &items[parts[k].it]
		lv := it.level
		if it.kind == itOpen || it.kind == itClose || it.kind == itFloat || it.kind == itAbs || it.kind == itBR {
			// neutral zero-width parts take the level of a neighbour
			lv = nextLv[k]
			if it.kind == itClose && hasPrev[k] {
				lv = prevLv[k]
			}
		}
		levels[k] = lv
		if lv > maxL {
			maxL = lv
		}
		if lv%2 == 1 && lv < minOdd {
			minOdd = lv
		}
	}
	if minOdd == 255 {
		return order
	}
	for lv := maxL; lv >= minOdd && lv > 0; lv-- {
		for i := 0; i < n; {
			if levels[order[i]] < lv {
				i++
				continue
			}
			j := i
			for j < n && levels[order[j]] >= lv {
				j++
			}
			for a, b := i, j-1; a < b; a, b = a+1, b-1 {
				order[a], order[b] = order[b], order[a]
			}
			i = j
		}
	}
	// open/close edges swap roles in reversed runs; keep it simple
	return order
}

// ellipsizeLine truncates line ln of IFC root so that it ends with an
// ellipsis before limit (text-overflow, -webkit-line-clamp).
func (l *lctx) ellipsizeLine(root *Box, ln *lineBox, limit float64) {
	if len(ln.frags) == 0 || lineHasEllipsis(ln) {
		return
	}
	cs := root.Style
	f := l.font(cs)
	ell := "\u2026"
	var eg text.Glyphs
	if f.face != nil {
		eg = l.shape(cs, f, ell, false, "")
	}
	ew := eg.Width()
	cut := limit - ew
	for _, fr := range ln.frags {
		if fr.kind == fragText || fr.kind == fragBox || fr.kind == fragAtomic {
			ln.ellX1 = math.Max(ln.ellX1, fr.x+fr.w)
		}
	}
	var out []*frag
	endX := ln.x
	for _, fr := range ln.frags {
		if fr.kind == fragBox {
			if fr.x < cut {
				if fr.x+fr.w > cut {
					fr.w = cut - fr.x
					fr.endEdge = false
				}
				out = append(out, fr)
			}
			continue
		}
		if fr.x+fr.w <= cut {
			out = append(out, fr)
			endX = math.Max(endX, fr.x+fr.w)
			continue
		}
		if fr.kind == fragText && fr.x < cut {
			// keep whole clusters (a letter with its marks)
			var g text.PackedGlyphs
			w := 0.0
			for i := 0; i < len(fr.glyphs); {
				j, cw := i+1, fr.glyphs[i].Advance
				for ; j < len(fr.glyphs) && fr.glyphs[j].Cluster == fr.glyphs[i].Cluster; j++ {
					cw += fr.glyphs[j].Advance
				}
				if fr.x+w+cw > cut {
					break
				}
				g = append(g, fr.glyphs[i:j]...)
				w += cw
				i = j
			}
			if len(g) > 0 {
				nf := *fr
				nf.glyphs = g
				nf.w = w
				out = append(out, &nf)
				endX = math.Max(endX, fr.x+w)
			}
		}
	}
	base := ln.baseline
	ep, ef := text.PackGlyphs(eg)
	out = append(out, &frag{kind: fragText, box: root, x: endX, w: ew, y: base - f.ascent, h: f.ascent + f.descent,
		baseline: base, glyphs: ep, gfonts: ef, font: f, style: cs, gen: ell})
	ln.frags = out
}

// ellipsizeLineRTL is ellipsizeLine for right-to-left lines: content left
// of limit is cut and the ellipsis is drawn at the left end.
func (l *lctx) ellipsizeLineRTL(root *Box, ln *lineBox, limit float64) {
	if len(ln.frags) == 0 || lineHasEllipsis(ln) {
		return
	}
	cs := root.Style
	f := l.font(cs)
	var eg text.Glyphs
	if f.face != nil {
		eg = l.shape(cs, f, "\u2026", true, "")
	}
	ew := eg.Width()
	cut := limit + ew
	var out []*frag
	startX := math.Inf(1)
	for _, fr := range ln.frags {
		if fr.kind == fragBox {
			if fr.x+fr.w > cut {
				if fr.x < cut {
					fr.w = fr.x + fr.w - cut
					fr.x = cut
					fr.startEdge = false
				}
				out = append(out, fr)
			}
			continue
		}
		if fr.x >= cut || fr.kind == fragMarker {
			out = append(out, fr)
			if fr.kind != fragMarker {
				startX = math.Min(startX, fr.x)
			}
			continue
		}
		if fr.kind == fragText && fr.x+fr.w > cut {
			// keep the whole clusters right of the cut (the start of the text)
			k := len(fr.glyphs)
			w := 0.0
			for k > 0 {
				i, cw := k-1, fr.glyphs[k-1].Advance
				for i > 0 && fr.glyphs[i-1].Cluster == fr.glyphs[k-1].Cluster {
					i--
					cw += fr.glyphs[i].Advance
				}
				if fr.x+fr.w-w-cw < cut {
					break
				}
				k, w = i, w+cw
			}
			if k < len(fr.glyphs) {
				g := make(text.PackedGlyphs, len(fr.glyphs)-k)
				copy(g, fr.glyphs[k:])
				x0 := g[0].X
				for i := range g {
					g[i].X -= x0
				}
				nf := *fr
				nf.glyphs = g
				nf.x = fr.x + fr.w - w
				nf.w = w
				out = append(out, &nf)
				startX = math.Min(startX, nf.x)
			}
		}
	}
	if math.IsInf(startX, 1) {
		startX = cut
	}
	base := ln.baseline
	ep, ef := text.PackGlyphs(eg)
	out = append(out, &frag{kind: fragText, box: root, x: startX - ew, w: ew, y: base - f.ascent, h: f.ascent + f.descent,
		baseline: base, glyphs: ep, gfonts: ef, font: f, style: cs, gen: "\u2026", level: 1})
	ln.frags = out
}

// tabWidths resolves the tabs of text part p, which starts at x (from the
// content start edge), and returns the part's width.
func (lb *lineBreaker) tabWidths(p *part, it *inlineItem, x float64) float64 {
	para := lb.d.para
	space := it.font.space
	ls := 0.0
	if !it.style.LetterSpacing.IsNormal() {
		ls = clampf(it.style.LetterSpacing.ResolvePx(fontSizeOf(it.style)))
	}
	T := 8 * (space + ls)
	if it.style.TabSize.Unit == css.UnitNumber {
		T = it.style.TabSize.Value * (space + ls)
	} else if v, ok := fc.Length(it.style.TabSize, 0); ok {
		T = v
	}
	p.tabs = p.tabs[:0]
	w := 0.0
	a := p.from
	for q := p.from; q < p.to; q++ {
		if para[q] != '\t' {
			continue
		}
		w += it.textWidth(a, q)
		tw := space
		if T > 0 && !math.IsInf(T, 0) {
			cur := x + w
			tw = T - math.Mod(cur, T)
			if cur < 0 {
				tw = math.Mod(-cur, T)
			}
			if tw < space/2 {
				tw += T
			}
		}
		p.tabs = append(p.tabs, tabStop{q, tw})
		w += tw
		a = q + 1
	}
	return ceilLU(w + it.textWidth(a, p.to))
}

// ceilLU rounds a width up to Blink's layout unit (1/64 px).
func ceilLU(w float64) float64 {
	if !(w > 0) || w > 1e7 {
		return w
	}
	return math.Ceil(w*64-1e-6) / 64
}

// applyTabs sets the advances of the tab glyphs of a sliced run.
func applyTabs(g text.PackedGlyphs, it *inlineItem, tabs []tabStop) {
	rtl := it.level%2 == 1 || (len(g) > 1 && g[0].Cluster > g[len(g)-1].Cluster)
	if rtl {
		// RTL glyph slices are reversed into visual order (non-increasing
		// Cluster) while tabs are populated in ascending byte order.
		i := len(g) - 1
		for _, t := range tabs {
			for i >= 0 && it.start+int(g[i].Cluster) < t.pos {
				i--
			}
			if i >= 0 && it.start+int(g[i].Cluster) == t.pos {
				g[i].Advance = t.w
				i--
			}
		}
	} else {
		i := 0
		for _, t := range tabs {
			for i < len(g) && it.start+int(g[i].Cluster) < t.pos {
				i++
			}
			if i < len(g) && it.start+int(g[i].Cluster) == t.pos {
				g[i].Advance = t.w
				i++
			}
		}
	}
	x := 0.0
	for i := range g {
		g[i].X = x
		x += g[i].Advance
	}
}
