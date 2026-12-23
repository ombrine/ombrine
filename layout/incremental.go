package layout

import (
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/layout/fc"
	"browser/resource"
	"browser/style"
)

// Incremental layout.
//
// Relayout lays out a document again after DOM or style changes, reusing
// what the previous tree computed for the parts that did not change. It
// produces exactly the tree that a from-scratch layout would (the
// differential tests in incremental_test.go check this after random DOM
// and style mutations), only faster:
//
//  1. Box tree reuse ("carry-over"). The box tree is built anew from the
//     DOM and the resolver's (incrementally invalidated) styles, which is
//     cheap compared to layout. Each new box is then matched with the old
//     box for the same node; a new subtree that equals the old one in
//     every build-time input (node, style, kind, generated text, replaced
//     content, attribute signature, ...) is replaced by the old subtree,
//     which keeps its layout results and caches. A subtree is only
//     carried when its layout context matches as well (parent kind and
//     the parent properties a child's layout reads, text decorations
//     propagated from ancestors, ::first-line from ancestors). Fresh
//     boxes are exactly the changed boxes and their ancestors: that is
//     the "needs layout / child needs layout" marking of other engines,
//     derived from the data rather than maintained by hand.
//
//  2. Constraint-keyed layout caching. layoutInside records its inputs
//     (border-box width, edges, containing block size, forced height,
//     scrollbar gutters) and result on the box. A carried box laid out
//     again with the same inputs returns the recorded result without
//     touching its subtree, like Blink's LayoutNG layout result cache.
//     Boxes that do not establish a block formatting context are cached
//     only when no float of the enclosing BFC is present and their layout
//     added none (floats are the only outside state block layout reads).
//     The flex/grid/table item memo (fcglue lcache) and intrinsic sizes
//     (contentWidths, keyed by the containing block width) survive across
//     layouts on carried boxes in the same way. Absolutely positioned
//     descendants whose containing block lies outside a cached subtree
//     are queued again for their containing block on a cache hit.
//
//  3. Relayout boundaries fall out of 1 and 2: a subtree whose inputs do
//     not change (fixed-size or overflow-clipped boxes, contain: layout /
//     size / strict, independent formatting contexts, abspos boxes) stops
//     the relayout at its root.
//
// Scrolling never relays out: scroll offsets and sticky / fixed positions
// are applied by spatial nodes at paint time (display.go).
//
// Not cached (always laid out when an ancestor is): boxes inside
// multi-column containers and vertical writing-mode roots (their layout
// moves content after the fact), and cells of border-collapse tables
// (their borders are table state); such boxes are never carried. A
// layout that hit the depth limit or the work budget is never reused.

// layoutEntry records the inputs and result of a box's last layoutInside.
type layoutEntry struct {
	valid   bool
	w       float64
	cbH     float64
	forcedH float64
	cbW     float64 // lastCBW
	margin  fc.Edges
	border  fc.Edges
	padding fc.Edges
	sbW     float64
	sbH     float64
	res     blockResult
	h       float64 // outputs restored on a hit (callers may reset them)
	base    float64
	hasBase bool
	// esc are the absolutely positioned descendants whose containing
	// block is outside the box, queued during that layout (replayed on a
	// cache hit, and by fc item memo hits)
	esc []*Box
}

// Relayout lays out doc like Layout, reusing the boxes and layout results
// of prev, the previous layout of the same document with the same
// resolver. prev must not be used after the call (its boxes may move to
// the new tree), except when Relayout returns nil (interrupted), in which
// case prev stays usable for painting and queries but is not reused.
// prev may be nil.
func Relayout(prev *Tree, doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport) *Tree {
	return layoutWith(doc, r, res, vp, prev, nil, false)
}

// NoteMutation records a DOM mutation of the tree's document for the next
// Relayout. Optional: Relayout compares the rebuilt box tree with the old
// one, so records only make it notice changes that leave no trace in the
// box tree (lang attributes inherited by descendants).
func (t *Tree) NoteMutation(rec dom.MutationRecord) {
	if t == nil {
		return
	}
	if rec.Type == dom.MutationAttributes && (rec.AttributeName == "lang") {
		t.langDirty = true
	}
	if rec.Type == dom.MutationChildList {
		for _, n := range rec.AddedNodes {
			if n.Type == dom.ElementNode && (n.HasAttribute("lang") || n.HasAttributeNS(dom.NamespaceXML, "lang")) {
				t.langDirty = true
			}
		}
	}
}

// layoutGuess is the initial scrollbar guess of a layout: the viewport
// scrollbar and the overflow: auto boxes that get a gutter.
type layoutGuess struct {
	vsb     float64
	gutters map[*dom.Node]uint8
}

// guess returns the scrollbar state of t as the starting guess of the
// next layout of the same document.
func (t *Tree) guess() *layoutGuess {
	if t == nil || t.Root == nil {
		return nil
	}
	g := &layoutGuess{vsb: t.vsb, gutters: make(map[*dom.Node]uint8, len(t.gutters))}
	for n, v := range t.gutters {
		if v != 0 && n.IsConnected() {
			g.gutters[n] = v
		}
	}
	return g
}

// reusable reports whether t's boxes may be carried into a new layout of
// doc with resolver r and viewport vp.
func (t *Tree) reusable(doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport) bool {
	if t == nil || t.Root == nil || t.consumed || t.noReuse || t.langDirty || t.err != nil || t.buildRoot != nil {
		return false
	}
	if t.doc != doc || t.r != r || t.vp != vp || t.lc == nil {
		return false
	}
	if t.quirks != (doc.Mode == dom.Quirks) || t.sbSize != ScrollbarSize || t.sbThin != ThinScrollbarSize {
		return false
	}
	fonts := res.Fonts()
	if fonts == nil || fonts != t.lc.fonts || fonts.Generation() != t.lc.fontGen {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// carry-over

// carrier matches a freshly built box tree against the previous one.
type carrier struct {
	t      *Tree
	oldIdx map[*dom.Node]*Box
	pass   uint32
	n      int // boxes carried (roots of carried subtrees)
	// lang marks that a lang attribute changed above: nothing below the
	// changed element is carried
	lang int
	// up memoizes the ancestor context of boxes (decorations)
	up map[*Box][]*css.ComputedStyle
	// swap maps old styles of carried boxes to their new (paint-level
	// different) styles; roots are the line box owners to patch
	swap  map[*css.ComputedStyle]*css.ComputedStyle
	roots map[*Box]bool
}

var carryPass atomic.Uint32

// carry replaces subtrees of the new tree nroot by equal subtrees of the
// old tree oroot and returns the root to use.
func (t *Tree) carry(nroot, oroot *Box, oldIdx map[*dom.Node]*Box) *Box {
	pass := carryPass.Add(1)
	if pass == 0 {
		pass = carryPass.Add(1)
	}
	c := &carrier{t: t, oldIdx: oldIdx, pass: pass, up: map[*Box][]*css.ComputedStyle{}}
	c.match(nroot, oroot, 0)
	r := c.apply(nroot, false)
	c.patch()
	t.carried += c.n
	return r
}

// sameKey reports whether nb and ob are boxes of the same origin.
func sameKey(nb, ob *Box) bool {
	return nb.Node == ob.Node && nb.kind == ob.kind && nb.pseudo == ob.pseudo && nb.anon == ob.anon && nb.domOff == ob.domOff
}

// match records in nb.reuse the old box whose subtree equals nb's subtree
// (nil when none) and reports whether nb's subtree equals ob's.
func (c *carrier) match(nb, ob *Box, depth int) bool {
	c.t.tick()
	nb.reuse, nb.sdiff = nil, false
	if depth > maxBoxDepth+16 {
		return false
	}
	eq := ob != nil && c.shallowEq(nb, ob)
	sdiff := eq && nb.Style != ob.Style
	lang := false
	if ob != nil && nb.lsig != ob.lsig {
		c.lang++
		lang = true
	}
	if ob != nil && len(nb.Kids) == len(ob.Kids) {
		for i, k := range nb.Kids {
			ok := ob.Kids[i]
			if !sameKey(k, ok) {
				ok = c.find(k, ob)
				eq = false
			}
			if !c.match(k, ok, depth+1) || ok != ob.Kids[i] {
				eq = false
			}
			sdiff = sdiff || k.sdiff
		}
	} else {
		eq = false
		for _, k := range nb.Kids {
			c.match(k, c.find(k, ob), depth+1)
		}
	}
	if nb.marker != nil || (ob != nil && ob.marker != nil) {
		var om *Box
		if ob != nil {
			om = ob.marker
		}
		if nb.marker == nil || om == nil || !sameKey(nb.marker, om) || !c.match(nb.marker, om, depth+1) {
			eq = false
		} else {
			sdiff = sdiff || nb.marker.sdiff
		}
	}
	if lang {
		c.lang--
	}
	if c.lang > 0 || noLayoutKids(nb) {
		eq = false
	}
	if eq {
		nb.reuse, nb.sdiff = ob, sdiff
	}
	return eq
}

// find returns the old box that k (a child of the new box whose old
// counterpart is op, possibly nil) corresponds to, or nil.
func (c *carrier) find(k *Box, op *Box) *Box {
	if op != nil && len(op.Kids) <= 32 {
		for _, ok := range op.Kids {
			if sameKey(k, ok) {
				return ok
			}
		}
	}
	if k.Node != nil && !k.anon {
		if ob := c.oldIdx[k.Node]; ob != nil && sameKey(k, ob) {
			return ob
		}
		if op != nil {
			for _, ok := range op.Kids {
				if sameKey(k, ok) {
					return ok
				}
			}
		}
		return nil
	}
	// anonymous box: locate the old box of its first non-anonymous
	// descendant and go up as many levels
	d, levels := k, 0
	for d != nil && (d.anon || d.Node == nil) && levels < 16 {
		if len(d.Kids) == 0 {
			return nil
		}
		d = d.Kids[0]
		levels++
	}
	if d == nil || d.anon || d.Node == nil {
		return nil
	}
	od := c.oldIdx[d.Node]
	if od == nil || !sameKey(d, od) {
		return nil
	}
	for ; levels > 0 && od != nil; levels-- {
		od = od.Parent
	}
	if od != nil && sameKey(k, od) {
		return od
	}
	return nil
}

// shallowEq compares the build-time inputs of nb and ob (not their
// children).
func (c *carrier) shallowEq(nb, ob *Box) bool {
	if nb == ob || ob.cpass == c.pass || !sameKey(nb, ob) {
		return false
	}
	if nb.inline != ob.inline || nb.float != ob.float || nb.abspos != ob.abspos || nb.fixed != ob.fixed ||
		nb.text != ob.text || nb.symbol != ob.symbol || nb.colSpan != ob.colSpan || nb.rowSpan != ob.rowSpan ||
		nb.asig != ob.asig || nb.lsig != ob.lsig {
		return false
	}
	if ob.vert != vertNone || ob.collapsedBorder || ob.mirrored {
		return false
	}
	if (nb.repl == nil) != (ob.repl == nil) || nb.repl != nil && !replEq(nb.repl, ob.repl) {
		return false
	}
	if nb.Style != ob.Style && !paintCompatible(ob.Style, nb.Style) {
		return false
	}
	return true
}

// paintCompatible reports whether a box laid out with style a has the
// same layout with style b: they differ at most in paint-level properties
// (css.DiffStyles) that layout does not read either (text decorations are
// copied into line fragments, transforms and filters make containing
// blocks for fixed descendants).
func paintCompatible(a, b *css.ComputedStyle) bool {
	if a == nil || b == nil {
		return false
	}
	d := css.DiffStyles(a, b)
	if d == 0 {
		return true
	}
	if d&css.StyleLayout != 0 {
		return false
	}
	if a.TextDecorationLine != b.TextDecorationLine || a.TextDecorationStyle != b.TextDecorationStyle ||
		a.TextDecorationColor != b.TextDecorationColor || a.TextDecorationThickness != b.TextDecorationThickness ||
		a.TextUnderlineOffset != b.TextUnderlineOffset || a.TextUnderlinePosition != b.TextUnderlinePosition ||
		a.TextDecorationSkipInk != b.TextDecorationSkipInk {
		return false
	}
	if (a.TextDecorationLine != 0 || b.TextDecorationLine != 0) && a.Color != b.Color {
		return false // decoration color (currentColor)
	}
	if a.Visibility != b.Visibility && (a.Visibility == css.VisibilityCollapse || b.Visibility == css.VisibilityCollapse) {
		return false // collapsed table rows and columns take no space
	}
	return fixedCBStyle(a) == fixedCBStyle(b)
}

// fixedCBStyle is establishesFixedCB for a style.
func fixedCBStyle(cs *css.ComputedStyle) bool {
	return establishesFixedCB(&Box{Style: cs})
}

func replEq(a, b *replaced) bool {
	return a.kind == b.kind && a.url == b.url && a.img == b.img && a.svgDoc == b.svgDoc && a.broken == b.broken &&
		a.alt == b.alt && a.label == b.label && a.isPlace == b.isPlace && a.dsig == b.dsig
}

// apply performs the replacements decided by match, top-down, checking
// the layout context of each carried subtree.
func (c *carrier) apply(nb *Box, unlaid bool) *Box {
	if ob := nb.reuse; ob != nil {
		nb.reuse = nil
		if !unlaid && ob.cpass != c.pass && c.ctxEq(nb, ob) {
			ob.cpass = c.pass
			ob.Parent = nb.Parent
			ob.depth = nb.depth
			if nb.sdiff {
				c.swapStyles(nb, ob, 0)
			}
			c.n++
			return ob
		}
	}
	for i, k := range nb.Kids {
		// children of table columns are never laid out: a carried box
		// would keep geometry a fresh one does not have
		u := unlaid || nb.kind == kindCol || nb.kind == kindColGroup && k.kind != kindCol
		if r := c.apply(k, u); r != k {
			nb.Kids[i] = r
			r.Parent = nb
		}
	}
	if m := nb.marker; m != nil {
		if r := c.apply(m, unlaid); r != m {
			nb.marker = r
			r.Parent = nb
		}
	}
	return nb
}

// ctxEq reports whether old box ob, carried to nb's place, has the same
// layout context: what the layout of its subtree reads from outside it.
func (c *carrier) ctxEq(nb, ob *Box) bool {
	np, op := nb.Parent, ob.Parent
	if (np == nil) != (op == nil) {
		return false
	}
	if np == nil {
		return true
	}
	if np.kind != op.kind || (np.Parent == nil) != (op.Parent == nil) {
		return false
	}
	if !ctxStyleEq(np.Style, op.Style) {
		return false
	}
	if vertKind(np.Style.WritingMode) != vertNone || vertKind(nb.Style.WritingMode) != vertNone {
		return false
	}
	// text decorations propagated from block ancestors (inheritedDecos)
	if !decoStops(nb) {
		if !sameStyles(c.upChain(np), c.upChain(op)) {
			return false
		}
	}
	// ::first-line from ancestors (firstLineStyle)
	return sameWalk(firstLineWalk(nb), firstLineWalk(ob))
}

// ctxStyleEq compares the parent style properties read by a child's
// layout.
func ctxStyleEq(a, b *css.ComputedStyle) bool {
	if a == b {
		return true
	}
	return a.WritingMode == b.WritingMode && a.Direction == b.Direction && a.TextAlign == b.TextAlign &&
		a.TextWrapMode == b.TextWrapMode && a.ColumnCount == b.ColumnCount && a.ColumnWidth == b.ColumnWidth &&
		a.Display == b.Display
}

// decoStops reports whether text decoration propagation stops at b
// (inheritedDecos).
func decoStops(b *Box) bool {
	return b.Parent == nil || b.abspos || b.float != css.FloatNone || b.inline || b.kind == kindMarker
}

// upChain returns the styles of p and its ancestors that propagate text
// decorations to a child of p (in inheritedDecos order, innermost first).
func (c *carrier) upChain(p *Box) []*css.ComputedStyle {
	if s, ok := c.up[p]; ok {
		return s
	}
	var out []*css.ComputedStyle
	for b, n := p, 0; b != nil && n < maxBoxDepth+16; b, n = b.Parent, n+1 {
		if b.Style.TextDecorationLine != 0 && b.kind != kindMarker {
			out = append(out, b.Style)
		}
		if decoStops(b) {
			break
		}
	}
	c.up[p] = out
	return out
}

func sameStyles(a, b []*css.ComputedStyle) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// firstLineWalk returns the ancestors of b that firstLineStyle visits when
// it walks up from a box inside b (nil when the walk stops at b).
func firstLineWalk(b *Box) []*Box {
	var out []*Box
	for depth := 0; b != nil && depth < 32; depth++ {
		p := b.Parent
		if p == nil || !p.isBlockContainer() || b.inline || !b.inFlow() {
			return out
		}
		for _, c := range p.Kids {
			if c == b {
				break
			}
			if c.inFlow() && !isCollapsibleWS(c) {
				return out
			}
		}
		out = append(out, p)
		b = p
	}
	return out
}

func sameWalk(a, b []*Box) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Node != b[i].Node || a[i].Style != b[i].Style || a[i].anon != b[i].anon || a[i].pseudo != b[i].pseudo {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// layout result cache

// cacheable reports whether b's layoutInside result may be recorded and
// reused in the current state of the layout.
func (l *lctx) cacheable(b *Box) bool {
	return l.noCache == 0 && b.vert == vertNone && !isMulticol(b) && b.Style != nil &&
		vertKind(b.Style.WritingMode) == vertNone
}

// cachedLayout returns b's recorded result when b is laid out again with
// the same inputs.
func (l *lctx) cachedLayout(b *Box, f *bfc, cbH, forcedH float64) (blockResult, bool) {
	e := b.lc
	if e == nil || !e.valid || !l.cacheable(b) {
		return blockResult{}, false
	}
	if f != nil && len(f.floats) > 0 && !b.establishesBFC() {
		return blockResult{}, false
	}
	if e.w != b.W || e.cbH != cbH || e.forcedH != forcedH || e.cbW != b.lastCBW || e.margin != b.margin ||
		e.border != b.border || e.padding != b.padding || e.sbW != b.sbW || e.sbH != b.sbH {
		return blockResult{}, false
	}
	l.hits++
	b.H, b.baseline, b.hasBase = e.h, e.base, e.hasBase
	b.ipass = l.pass
	l.replayEsc(b)
	return e.res, true
}

// freshKids gives the children of b (and the boxes inside its inline
// boxes) the geometry of freshly built boxes when b is laid out for the
// first time in this pass and they still hold geometry from an earlier
// layout: layout code reads a child's previous size before laying it out
// again (block.go: the float band of a BFC root), which a fresh box has
// as zero. A box whose layout completed in this pass (ipass), or that
// lies inside such a box or a reused subtree, holds current geometry.
func (l *lctx) freshKids(b *Box) {
	for x, n := b, 0; x != nil && n < maxBoxDepth+64; x, n = x.Parent, n+1 {
		if x.ipass == l.pass {
			return
		}
	}
	var reset func(p *Box, depth int)
	reset = func(p *Box, depth int) {
		for _, k := range p.Kids {
			if k.ipass == l.pass {
				continue
			}
			k.X, k.Y, k.W, k.H = 0, 0, 0, 0
			if k.kind == kindInline && depth < maxBoxDepth {
				reset(k, depth+1)
			}
		}
	}
	reset(b, 0)
	if m := b.marker; m != nil && m.ipass != l.pass {
		m.X, m.Y, m.W, m.H = 0, 0, 0, 0
	}
}

// replayEsc queues again the absolutely positioned descendants of b whose
// containing block is outside b (b's layout is reused).
func (l *lctx) replayEsc(b *Box) {
	if b.lc == nil {
		return
	}
	for _, c := range b.lc.esc {
		l.registerAbs(c)
	}
}

// layoutStart is called by layoutInside before laying out b; layoutDone
// records the result.
type layoutMark struct {
	log      int
	pend     int
	degraded int
	floats   int
}

func (l *lctx) layoutStart(b *Box, f *bfc) layoutMark {
	if b.lc != nil {
		b.lc.valid = false
	}
	touchUp(b.Parent)
	l.freshKids(b)
	b.inLay++
	m := layoutMark{log: len(l.absLog), degraded: l.degraded, floats: -1, pend: len(l.pend)}
	if f != nil {
		m.floats = len(f.floats)
	}
	return m
}

func (l *lctx) layoutDone(b *Box, f *bfc, cbH, forcedH float64, res blockResult, m layoutMark) {
	l.settlePending(m.pend)
	b.inLay--
	b.ipass = l.pass
	e := b.lc
	if e == nil {
		e = &layoutEntry{}
		b.lc = e
	}
	e.esc = e.esc[:0]
	for _, c := range l.absLog[m.log:] {
		if cb := absCB(c); cb != b && !isDescendant(cb, b) {
			dup := false
			for _, x := range e.esc {
				if x == c {
					dup = true
					break
				}
			}
			if !dup {
				e.esc = append(e.esc, c)
			}
		}
	}
	e.valid = l.degraded == m.degraded && l.cacheable(b)
	if e.valid && m.floats >= 0 && !b.establishesBFC() && (m.floats > 0 || len(f.floats) != m.floats) {
		e.valid = false // floats of the enclosing BFC took part
	}
	if !e.valid {
		return
	}
	e.w, e.cbH, e.forcedH, e.cbW = b.W, cbH, forcedH, b.lastCBW
	e.margin, e.border, e.padding, e.sbW, e.sbH = b.margin, b.border, b.padding, b.sbW, b.sbH
	e.res = res
	e.h, e.base, e.hasBase = b.H, b.baseline, b.hasBase
}

// settlePending lays out the boxes whose measurement (item.Layout) was
// answered from an earlier layout since l.pend[from:] and that no later
// call laid out: a fresh layout leaves them in that state.
func (l *lctx) settlePending(from int) {
	if from > len(l.pend) {
		from = len(l.pend)
	}
	for i := from; i < len(l.pend); i++ {
		b := l.pend[i]
		if !b.pend || b.lcur == 0 {
			b.pend = false
			continue
		}
		b.pend = false
		e := b.lcache[b.lcur-1]
		cur := b.lcur
		x, y := b.X, b.Y
		(&item{l: l, b: b}).layout(e.w, e.h, e.cbW, b.pendCBH)
		b.X, b.Y = x, y
		b.lcur = cur
	}
	l.pend = l.pend[:from]
}

// touchUp records that the subtree of b changed outside b's own layout
// (a measurement laid out or moved a descendant): the recorded layouts
// of b and its ancestors no longer describe their subtrees. Ancestors
// being laid out stop the walk; they record their layout when done.
func touchUp(b *Box) {
	for n := 0; b != nil && b.inLay == 0 && n < maxBoxDepth+64; b, n = b.Parent, n+1 {
		if b.lc != nil {
			b.lc.valid = false
		}
	}
}

// isDescendant reports whether x is a proper descendant of b (x nil: no).
func isDescendant(x, b *Box) bool {
	if x == nil {
		return false
	}
	for p, n := x.Parent, 0; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p == b {
			return true
		}
	}
	return false
}

// invalidateUp drops the layout caches of b and its ancestors (a layout
// input of b changed outside the box tree comparison, e.g. its scrollbar
// gutter).
func invalidateUp(b *Box) {
	for x, n := b, 0; x != nil && n < maxBoxDepth+64; x, n = x.Parent, n+1 {
		if x.lc != nil {
			x.lc.valid = false
		}
		x.lcache = [6]layoutCacheEntry{}
		x.lcur = 0
	}
}

// pruneGutters drops the guessed scrollbar gutters (taken over from the
// previous layout) of boxes that do not overflow even with the gutter. It
// reports whether the layout must run again.
func (t *Tree) pruneGutters() bool {
	changed := false
	for n, g := range t.guessed {
		keep := t.gutters[n] & g
		if keep == 0 {
			delete(t.guessed, n)
			continue
		}
		b := t.boxOf[n]
		if b == nil {
			continue // unused
		}
		cw, ch := b.clientSize()
		var need uint8
		if keep&1 != 0 && b.sbW > 0 && b.scrollH > ch+0.5 && ch > 0 {
			need |= 1
		}
		if keep&2 != 0 && b.sbH > 0 && b.scrollW > cw+0.5 && cw > 0 {
			need |= 2
		}
		if drop := keep &^ need; drop != 0 {
			if b.isScrollContainer() && (drop&1 != 0 && b.sbW > 0 || drop&2 != 0 && b.sbH > 0) {
				changed = true
				invalidateUp(b)
			}
			t.gutters[n] &^= drop
		}
		delete(t.guessed, n) // decided
	}
	return changed
}

// ---------------------------------------------------------------------------
// build-time signatures

const (
	fnvOffset = 2166136261
	fnvPrime  = 16777619
)

func fnvString(h uint32, s string) uint32 {
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= fnvPrime
	}
	h ^= 0xff
	h *= fnvPrime
	return h
}

// attrSigs returns signatures of element n's attributes: asig covers the
// attributes layout may read (all but class, style and id, which only
// matter through the computed style), lsig its lang / xml:lang.
func attrSigs(n *dom.Node) (asig, lsig uint32) {
	asig, lsig = fnvOffset, fnvOffset
	for i := range n.Attrs {
		a := &n.Attrs[i]
		if a.Namespace == "" {
			switch a.Name {
			case "class", "style", "id":
				continue
			case "lang":
				lsig = fnvString(fnvString(lsig, a.Name), a.Value)
				continue
			}
		} else if a.Name == "lang" && a.Namespace == dom.NamespaceXML {
			lsig = fnvString(fnvString(lsig, "xml:lang"), a.Value)
			continue
		}
		asig = fnvString(fnvString(fnvString(asig, a.Namespace), a.Name), a.Value)
	}
	return asig, lsig
}

// replSig hashes the DOM content (other than the element's attributes) a
// replaced element's natural size depends on: the option labels of a
// select.
func replSig(n *dom.Node, k replKind) uint32 {
	if k != replSelect {
		return 0
	}
	h := uint32(fnvOffset)
	for i, o := range n.Options() {
		if i > 4096 {
			break
		}
		h = fnvString(h, o.OptionText())
	}
	return h
}

// anonKey identifies an anonymous box style: anonStyle(parent, d).
type anonKey struct {
	parent *css.ComputedStyle
	d      css.Display
}

// anonStyle is anonStyle memoized per tree (and carried over from the
// previous tree), so that anonymous boxes of an unchanged parent keep
// their style pointer and compare equal cheaply. The result must not be
// modified.
func (bd *builder) anonStyle(parent *css.ComputedStyle, d css.Display) *css.ComputedStyle {
	t := bd.t
	if t == nil || parent == nil {
		return anonStyle(parent, d)
	}
	k := anonKey{parent, d}
	if s := t.anon[k]; s != nil {
		return s
	}
	s := t.prevAnon[k]
	if s == nil {
		s = anonStyle(parent, d)
	}
	if t.anon == nil {
		t.anon = map[anonKey]*css.ComputedStyle{}
	}
	if len(t.anon) < 1<<20 {
		t.anon[k] = s
	}
	return s
}

// noLayoutKids reports boxes with children that layout never positions
// (they must not keep geometry from an earlier layout).
func noLayoutKids(b *Box) bool {
	switch b.kind {
	case kindCol:
		return len(b.Kids) > 0
	case kindColGroup:
		for _, k := range b.Kids {
			if k.kind != kindCol {
				return true
			}
		}
	}
	return false
}

// swapStyles gives the boxes of carried subtree ob the styles of the
// equal new subtree nb where they differ (paint level only), and records
// the owners of the line boxes whose fragments refer to the old styles.
func (c *carrier) swapStyles(nb, ob *Box, depth int) {
	if nb.Style != ob.Style {
		if c.swap == nil {
			c.swap = map[*css.ComputedStyle]*css.ComputedStyle{}
			c.roots = map[*Box]bool{}
		}
		c.swap[ob.Style] = nb.Style
		ob.Style = nb.Style
		// the fragments of ob are in the lines of its IFC root (inline
		// boxes, text, atomic inlines), and in its own (block
		// containers, outside markers)
		r := ob.Parent
		for n := 0; r != nil && n < maxBoxDepth+16 && r.kind == kindInline; n++ {
			r = r.Parent
		}
		if r != nil {
			c.roots[r] = true
		}
		c.roots[ob] = true
	}
	if !nb.sdiff || depth > maxBoxDepth+16 {
		return
	}
	for i, k := range nb.Kids {
		if i < len(ob.Kids) {
			c.swapStyles(k, ob.Kids[i], depth+1)
		}
	}
	if nb.marker != nil && ob.marker != nil {
		c.swapStyles(nb.marker, ob.marker, depth+1)
	}
}

// patch replaces the swapped styles in the line fragments and inline
// items of the recorded roots. Fragments styled for ::first-line hold
// derived styles: such roots are laid out again instead.
func (c *carrier) patch() {
	for r := range c.roots {
		if r.ifc != nil && c.t.r != nil {
			if fl, _ := (&lctx{r: c.t.r}).firstLineStyle(r); fl != nil {
				invalidateUp(r)
			}
		}
		for _, ln := range r.lines {
			for _, fr := range ln.frags {
				if s := c.swap[fr.style]; s != nil {
					fr.style = s
				}
			}
		}
		if d := r.ifc; d != nil {
			for i := range d.items {
				if s := c.swap[d.items[i].style]; s != nil {
					d.items[i].style = s
				}
			}
			for i := range d.base {
				if s := c.swap[d.base[i].style]; s != nil {
					d.base[i].style = s
				}
			}
		}
	}
}
