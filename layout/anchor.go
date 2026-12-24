package layout

import (
	"math"
	"sort"

	"browser/css"
	"browser/dom"
	"browser/layout/fc"
)

// CSS Anchor Positioning (css-anchor-position-1).
//
// An absolutely positioned box that refers to anchors (anchor() /
// anchor-size() in its insets, margins or sizes, position-area,
// anchor-center, position-try-fallbacks) is placed by layoutAnchored
// instead of plain layoutAbs. Anchors are found by name among the boxes of
// the current tree (anchorIndex, built once per layout pass on first use)
// and must be acceptable (acceptableAnchor): laid out before the
// positioned box, which the containing-block rule guarantees (an abspos
// box is laid out after its containing block's content, and abspos boxes
// of one containing block in tree order), so anchoring never creates a
// layout cycle and never needs another pass.
//
// The anchor functions resolve against the anchor's border box in the
// containing block's coordinates (anchorRect), at the scroll position the
// box was laid out at (scroll 0 for a fresh layout): instead of a
// remembered scroll offset, the positioned box is painted in the spatial
// node of the default anchor's nearest scroll container (anchorState.scroll;
// the document for fixed boxes anchored in the scrolling document,
// anchorState.docX/docY), which is the default scroll shift of §3.3 applied on
// every scroll, without relayout.
//
// position-try-fallbacks lays the box out once per option, up to
// maxTryAttempts (bounded work), and keeps the first that does not
// overflow its inset-modified containing block (or the last successful
// one, Tree.anchorMem). Try tactics are applied to physical sides
// (anchorTactic): insets, margins and sizes are swapped, and the anchor
// references of a moved value are resolved for the property they were
// written in, then mirrored.

// anchorState is the anchor positioning state of an abspos box, set by
// its last layout.
type anchorState struct {
	hidden bool               // position-visibility hides the box (and its subtree)
	docX   bool               // fixed box anchored in the scrolling document: follows its horizontal scroll
	docY   bool               // ... and its vertical scroll
	scroll *Box               // the default anchor's scroll container, whose scrolling the box follows
	eff    *css.ComputedStyle // the style the box was placed with: chosen position option, anchor functions resolved
	// AnchoredStyle's last answer and what it was made from
	gcsBase, gcsEff, gcs *css.ComputedStyle
	gcsCustom            *css.CustomProps
}

// maxTryAttempts bounds the position options tried per box layout.
const maxTryAttempts = 16

// maxAnchorChain bounds position-anchor: match-parent chains.
const maxAnchorChain = 32

// anchorIndex lists the boxes of the layout pass in tree order and the
// boxes of each anchor name.
type anchorIndex struct {
	order map[*Box]int32
	names map[string][]*Box // tree order
	// cands memoizes the candidate filter of anchorTarget per name,
	// containing block and tree scope; work counts the box steps of
	// anchor lookups against budget (beyond it lookups find nothing:
	// a hostile page degrades instead of making layout quadratic)
	cands  map[anchorCandKey]*anchorCands
	work   int
	budget int
}

// anchorCandKey identifies a filtered candidate list (anchorCands).
type anchorCandKey struct {
	name  string
	qcb   *Box
	scope *dom.Node // tree scope of the candidates (when !any)
	any   bool      // candidates of every tree scope
}

// anchorCands are the boxes with an anchor name that can anchor some
// abspos box of containing block qcb, in tree order, with thr[i] the
// largest tree order of an abspos box on the path from boxes[i] up to qcb
// that qcb lays out (-1: none): boxes[i] can anchor q only if
// thr[i] < order(q), since it is laid out from the same queue
// (acceptableAnchor). sufMin[i] = min(thr[i:]).
type anchorCands struct {
	boxes  []*Box
	thr    []int32
	sufMin []int32
}

// anchorSpend charges n steps to the anchor lookup budget of the pass and
// reports whether it is still available.
func (ix *anchorIndex) anchorSpend(n int) bool {
	ix.work += n
	return ix.work <= ix.budget
}

func (l *lctx) anchorIdx() *anchorIndex {
	if l.anchors != nil {
		return l.anchors
	}
	ix := &anchorIndex{order: map[*Box]int32{}, names: map[string][]*Box{}}
	n := int32(0)
	walkBoxes(l.icb, func(b *Box) bool {
		ix.order[b] = n
		n++
		if b.Style != nil && len(b.Style.AnchorName) > 0 && b.Node != nil && b.kind != kindText && !b.anon {
			principal := b.pseudo == css.PseudoNone && l.t.boxOf[b.Node] == b
			if principal || b.pseudo == css.PseudoBefore || b.pseudo == css.PseudoAfter {
				for _, nm := range b.Style.AnchorName {
					if len(ix.names[nm]) < 1<<16 {
						ix.names[nm] = append(ix.names[nm], b)
					}
				}
			}
		}
		return true
	})
	ix.budget = 32*int(n) + 1<<20
	l.anchors = ix
	return ix
}

// anchorThreshold is the q-independent part of acceptableAnchor(a, q,
// qcb): ok reports whether a lies inside qcb and no abspos box on its path
// is laid out after qcb's abspos boxes; thr is the largest tree order of
// the abspos boxes on the path that qcb lays out (-1: none).
func (l *lctx) anchorThreshold(ix *anchorIndex, a, qcb *Box) (thr int32, ok bool) {
	thr = -1
	if a == nil || a == qcb || a.Style == nil {
		return thr, false
	}
	n := 0
	for p := a; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p == qcb {
			ix.anchorSpend(n)
			return thr, true
		}
		if p.abspos {
			pc := absCB(p)
			switch {
			case pc == qcb:
				if o := ix.order[p]; o > thr {
					thr = o
				}
			case qcb != nil && !isDescendant(pc, qcb):
				ix.anchorSpend(n + maxBoxDepth)
				return thr, false
			}
			n += 8 // absCB / isDescendant walks
		}
	}
	ix.anchorSpend(n)
	return thr, qcb == nil
}

// anchorCandsFor returns the memoized candidate list of key k.
func (l *lctx) anchorCandsFor(ix *anchorIndex, k anchorCandKey) *anchorCands {
	if c := ix.cands[k]; c != nil {
		return c
	}
	c := &anchorCands{}
	all := ix.names[k.name]
	if qcb := k.qcb; qcb != nil {
		// only boxes inside qcb can be acceptable: a range of the
		// tree-ordered list, between qcb and its last descendant
		lo, ok := ix.order[qcb]
		last, n := qcb, 0
		for ; n < maxBoxDepth+64; n++ {
			if len(last.Kids) > 0 {
				last = last.Kids[len(last.Kids)-1]
			} else if last.marker() != nil {
				last = last.marker()
			} else {
				break
			}
		}
		ix.anchorSpend(n)
		hi, ok2 := ix.order[last]
		if ok && ok2 {
			i := sort.Search(len(all), func(i int) bool { return ix.order[all[i]] > lo })
			j := sort.Search(len(all), func(i int) bool { return ix.order[all[i]] > hi })
			all = all[i:max(i, j)]
		}
	}
	for _, a := range all {
		if !ix.anchorSpend(1) {
			break
		}
		if !k.any && anchorScope(a) != k.scope {
			continue
		}
		thr, ok := l.anchorThreshold(ix, a, k.qcb)
		if !ok {
			continue
		}
		c.boxes = append(c.boxes, a)
		c.thr = append(c.thr, thr)
	}
	c.sufMin = make([]int32, len(c.thr))
	m := int32(math.MaxInt32)
	for i := len(c.thr) - 1; i >= 0; i-- {
		m = min(m, c.thr[i])
		c.sufMin[i] = m
	}
	if ix.cands == nil {
		ix.cands = map[anchorCandKey]*anchorCands{}
	}
	ix.cands[k] = c
	return c
}

// anchorScope is the tree scope (shadow root, nil: the document) of b.
func anchorScope(b *Box) *dom.Node {
	if b.Node == nil {
		return nil
	}
	return b.Node.ContainingShadowRoot()
}

// anchorRelevant reports whether the placement of abspos box c depends on
// anchors.
func anchorRelevant(cs *css.ComputedStyle) bool {
	if cs == nil {
		return false
	}
	if cs.RareResetStyle != nil {
		if !cs.PositionArea.IsNone() || len(cs.PositionTryFallbacks) > 0 {
			return true
		}
		switch cs.PositionAnchor.Kind {
		case css.PositionAnchorAuto, css.PositionAnchorName, css.PositionAnchorMatchParent:
			return true
		}
	}
	return cs.JustifySelf.Keyword == css.AlignKeywordAnchorCenter || cs.AlignSelf.Keyword == css.AlignKeywordAnchorCenter ||
		cs.HasAnchorFunctions()
}

// acceptableAnchor reports whether box a may anchor abspos box q whose
// containing block is qcb (nil: the initial containing block or the
// viewport): a lies inside qcb, outside q, and is laid out before q.
func (l *lctx) acceptableAnchor(a, q, qcb *Box) bool {
	if a == nil || a == q || a == qcb || a.Style == nil {
		return false
	}
	ix := l.anchorIdx()
	inCB := qcb == nil
	n := 0
	defer func() { ix.anchorSpend(n) }()
	for p := a; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p == q {
			return false // a descendant of q
		}
		if p == qcb {
			inCB = true
			break
		}
		if p.abspos {
			pc := absCB(p)
			switch {
			case pc == qcb:
				// laid out from the same queue as q: only if before it
				if ix.order[p] >= ix.order[q] {
					return false
				}
			case qcb != nil && !isDescendant(pc, qcb):
				return false // laid out after qcb's abspos boxes
			}
		}
	}
	return inCB
}

// scopedOut reports whether an anchor-scope on a or an ancestor limits
// name to a subtree q is not in.
func scopedOut(a, q *Box, name string) bool {
	for s, n := a, 0; s != nil && n < maxBoxDepth+64; s, n = s.Parent, n+1 {
		if s.Style == nil || s.Style.RareResetStyle == nil || len(s.Style.AnchorScope) == 0 {
			continue
		}
		sc := s.Style.AnchorScope
		match := sc[0] == "all"
		for _, x := range sc {
			if x == name {
				match = true
			}
		}
		if match {
			return q != s && !isDescendant(q, s)
		}
	}
	return false
}

func hasAnchorName(b *Box, name string) bool {
	if b.Style == nil || b.Style.RareResetStyle == nil {
		return false
	}
	for _, n := range b.Style.AnchorName {
		if n == name {
			return true
		}
	}
	return false
}

// anchorTarget returns the target anchor of name for q: the nearest
// acceptable ancestor with the name, else the last acceptable box with it
// in tree order.
//
// The candidates are filtered once per name, containing block and scope
// (anchorCandsFor) and searched by tree order, so that N anchors and N
// boxes anchored to them are not O(N^2) per pass; every answer is checked
// with acceptableAnchor itself.
func (l *lctx) anchorTarget(name string, q, qcb *Box) *Box {
	ix := l.anchorIdx()
	if len(ix.names[name]) == 0 || !ix.anchorSpend(1) {
		return nil
	}
	// names are tree-scoped: prefer anchors in q's tree (document or
	// shadow tree); an anchor in another tree is used only when none is
	// (styles from ::part / ::slotted rules name across trees)
	qs := anchorScope(q)
	qo, hasQ := ix.order[q]
	if !hasQ {
		qo = math.MaxInt32
	}
	for pass := 0; pass < 2; pass++ {
		// an ancestor at or above qcb is never acceptable
		for p, n := q.Parent, 0; p != nil && p != qcb && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
			if !ix.anchorSpend(1) {
				return nil
			}
			if hasAnchorName(p, name) && !p.anon && (pass == 1 || anchorScope(p) == qs) {
				if l.acceptableAnchor(p, q, qcb) && !scopedOut(p, q, name) {
					return p
				}
			}
		}
		c := l.anchorCandsFor(ix, anchorCandKey{name: name, qcb: qcb, scope: qs, any: pass == 1})
		// the last candidate i with thr[i] < qo, then the ones before it
		hi := len(c.boxes)
		for hi > 0 {
			// largest i < hi with sufMin[i] < qo: sufMin is non-decreasing
			i := sort.Search(hi, func(j int) bool { return c.sufMin[j] >= qo }) - 1
			if i < 0 {
				break
			}
			// sufMin[i] < qo and sufMin[i+1] >= qo (or i+1 == hi, whose
			// own suffix minimum may be lower: find the real one)
			for i >= 0 && c.thr[i] >= qo {
				if !ix.anchorSpend(1) {
					return nil
				}
				i--
			}
			if i < 0 || !ix.anchorSpend(1) {
				break
			}
			a := c.boxes[i]
			if l.acceptableAnchor(a, q, qcb) && !scopedOut(a, q, name) {
				return a
			}
			hi = i
		}
	}
	return nil
}

// implicitAnchor returns q's implicit anchor element's box: the
// originating element of a ::before / ::after box (popovers have no
// invoker relationship here yet).
func (l *lctx) implicitAnchor(q *Box) *Box {
	if q.pseudo == css.PseudoBefore || q.pseudo == css.PseudoAfter {
		if q.Node != nil {
			return l.t.boxOf[q.Node]
		}
	}
	return nil
}

// defaultAnchor returns the default anchor box of q with style cs
// (position-anchor), or nil.
func (l *lctx) defaultAnchor(q, qcb *Box, cs *css.ComputedStyle) *Box {
	for depth := 0; depth < maxAnchorChain && cs != nil && cs.RareResetStyle != nil; depth++ {
		pa := cs.PositionAnchor
		switch pa.Kind {
		case css.PositionAnchorNormal:
			if cs.PositionArea.IsNone() {
				return nil
			}
			fallthrough
		case css.PositionAnchorAuto:
			if a := l.implicitAnchor(q); a != nil && l.acceptableAnchor(a, q, qcb) {
				return a
			}
			return nil
		case css.PositionAnchorName:
			return l.anchorTarget(pa.Name, q, qcb)
		case css.PositionAnchorMatchParent:
			// the parent element's default anchor, if acceptable for q
			p := q.Parent
			for p != nil && p.anon {
				p = p.Parent
			}
			if p == nil || p.Style == nil {
				return nil
			}
			pcb := absCB(p)
			var a *Box
			if p.abspos {
				a = l.defaultAnchorOf(p, pcb, p.Style, depth+1)
			}
			if a != nil && l.acceptableAnchor(a, q, qcb) {
				return a
			}
			return nil
		}
		return nil
	}
	return nil
}

func (l *lctx) defaultAnchorOf(q, qcb *Box, cs *css.ComputedStyle, depth int) *Box {
	if depth >= maxAnchorChain {
		return nil
	}
	if cs.PositionAnchor.Kind == css.PositionAnchorMatchParent {
		p := q.Parent
		for p != nil && p.anon {
			p = p.Parent
		}
		if p == nil || p.Style == nil || !p.abspos {
			return nil
		}
		a := l.defaultAnchorOf(p, absCB(p), p.Style, depth+1)
		if a != nil && l.acceptableAnchor(a, q, qcb) {
			return a
		}
		return nil
	}
	return l.defaultAnchor(q, qcb, cs)
}

// inFixedSubtree reports whether b is (inside) a fixed-position box laid
// out against the viewport: its layout coordinates are viewport ones.
func inFixedSubtree(b *Box) bool {
	for p, n := b, 0; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p.fixed && absCB(p) == nil {
			return true
		}
	}
	return false
}

// anchorBox returns a's border box relative to qcb's border-box origin
// (layout coordinates, unscrolled).
func anchorBox(a, qcb *Box) geom4 {
	ox, oy := offsetTo(a, qcb)
	if a.kind == kindInline {
		var g geom4
		got := false
		if root := a.ifcRoot; root != nil {
			for _, ln := range root.lines {
				for _, fr := range ln.frags {
					if fr.kind == fragBox && fr.box == a {
						r := geom4{fr.x, fr.y, fr.x + fr.w, fr.y + fr.h}
						if !got {
							g, got = r, true
						} else {
							g = geom4{math.Min(g.x0, r.x0), math.Min(g.y0, r.y0), math.Max(g.x1, r.x1), math.Max(g.y1, r.y1)}
						}
					}
				}
			}
		}
		return geom4{ox + g.x0, oy + g.y0, ox + g.x1, oy + g.y1}
	}
	w, h := a.W, a.H
	if a.kind == kindTableWrapper {
		if g := tableGrid(a); g != nil {
			gx, gy := g.X, g.Y
			return geom4{ox + gx, oy + gy, ox + gx + g.W, oy + gy + g.H}
		}
	}
	return geom4{ox, oy, ox + w, oy + h}
}

// ---------------------------------------------------------------------------
// sides, writing modes and try tactics

const (
	sTop = iota
	sRight
	sBottom
	sLeft
)

func sideHorizontal(s int) bool { return s == sLeft || s == sRight }
func sideLow(s int) bool        { return s == sLeft || s == sTop }

// wmSides returns the physical block-start and inline-start sides.
func wmSides(wm css.WritingMode, dir css.Direction) (blockStart, inlineStart int) {
	rtl := dir == css.DirectionRtl
	switch wm {
	case css.WritingModeVerticalRl, css.WritingModeSidewaysRl:
		blockStart = sRight
	case css.WritingModeVerticalLr, css.WritingModeSidewaysLr:
		blockStart = sLeft
	default:
		blockStart = sTop
		if rtl {
			return blockStart, sRight
		}
		return blockStart, sLeft
	}
	if rtl != (wm == css.WritingModeSidewaysLr) {
		return blockStart, sBottom
	}
	return blockStart, sTop
}

func opposite(s int) int { return (s + 2) % 4 }

// startLow reports whether the start side of the given physical axis is
// its low (left / top) side in writing mode wm / dir.
func startLow(horizontal bool, wm css.WritingMode, dir css.Direction) bool {
	bs, is := wmSides(wm, dir)
	for _, s := range []int{bs, is} {
		if sideHorizontal(s) == horizontal {
			return sideLow(s)
		}
	}
	return true
}

// anchorTactic is a composition of try tactics as a map of physical
// sides: the value of side s moves to side perm[s].
type anchorTactic struct{ perm [4]int }

var identityTactic = anchorTactic{[4]int{0, 1, 2, 3}}

func (t anchorTactic) identity() bool { return t == identityTactic }

func (t anchorTactic) swapsAxes() bool { return sideHorizontal(t.perm[sTop]) }

func (t anchorTactic) inverse() anchorTactic {
	var r anchorTactic
	for s, d := range t.perm {
		r.perm[d] = s
	}
	return r
}

// then composes t followed by u.
func (t anchorTactic) then(u anchorTactic) anchorTactic {
	var r anchorTactic
	for s := range t.perm {
		r.perm[s] = u.perm[t.perm[s]]
	}
	return r
}

func swapTactic(a, b, c, d int) anchorTactic {
	t := identityTactic
	t.perm[a], t.perm[b] = b, a
	if c >= 0 {
		t.perm[c], t.perm[d] = d, c
	}
	return t
}

// tacticFor composes try tactics; logical ones resolve against the
// containing block's writing mode, physical ones go through v (the map of
// physical sides into the logical space of a vertical root).
func tacticFor(ts []css.TryTactic, wm css.WritingMode, dir css.Direction, v anchorTactic) anchorTactic {
	bs, is := wmSides(wm, dir)
	r := identityTactic
	for _, tt := range ts {
		var u anchorTactic
		switch tt {
		case css.TryFlipX:
			u = swapTactic(v.perm[sLeft], v.perm[sRight], -1, -1)
		case css.TryFlipY:
			u = swapTactic(v.perm[sTop], v.perm[sBottom], -1, -1)
		case css.TryFlipBlock:
			u = swapTactic(bs, opposite(bs), -1, -1)
		case css.TryFlipInline:
			u = swapTactic(is, opposite(is), -1, -1)
		case css.TryFlipStart:
			u = swapTactic(bs, is, opposite(bs), opposite(is))
		default:
			continue
		}
		r = r.then(u)
	}
	return r
}

// vertTactic maps the physical sides of a vertical root of kind k to the
// sides of its logical space (logicalStyle).
func vertTactic(k uint8) anchorTactic {
	switch k {
	case vertRL:
		return anchorTactic{[4]int{sLeft, sTop, sRight, sBottom}}
	case vertLR:
		return anchorTactic{[4]int{sLeft, sBottom, sRight, sTop}}
	case vertSLR:
		return anchorTactic{[4]int{sRight, sBottom, sLeft, sTop}}
	}
	return identityTactic
}

// anchorSpace returns the vertical root whose logical space q is laid
// out in (its containing block is the root or inside it), or nil, the
// kind of that space and the map of physical sides into it. Abspos boxes
// are not mirrored by vertical-lr roots (mirrorBlockAxis): their space
// is vertical-rl's.
func anchorSpace(q, qcb *Box) (*Box, uint8, anchorTactic) {
	for p, n := q.Parent, 0; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p.vert != vertNone {
			if qcb == p || qcb != nil && isDescendant(qcb, p) {
				k := p.vert
				if k == vertLR {
					k = vertRL
				}
				return p, k, vertTactic(k)
			}
			break
		}
	}
	return nil, vertNone, identityTactic
}

// mapPlacement moves position-area tracks and physical alignments
// through side map t.
func mapPlacement(area areaTracks, ax, ay axisAlign, t anchorTactic) (areaTracks, axisAlign, axisAlign) {
	if t.identity() {
		return area, ax, ay
	}
	ax = mapAlign(ax, sLeft, t)
	ay = mapAlign(ay, sTop, t)
	if t.swapsAxes() {
		ax, ay = ay, ax
	}
	if area.on {
		nx0, nx1, ny0, ny1 := area.x0, area.x1, area.y0, area.y1
		if !sideLow(t.perm[sLeft]) {
			nx0, nx1 = 2-area.x1, 2-area.x0
		}
		if !sideLow(t.perm[sTop]) {
			ny0, ny1 = 2-area.y1, 2-area.y0
		}
		if t.swapsAxes() {
			nx0, nx1, ny0, ny1 = ny0, ny1, nx0, nx1
		}
		area.x0, area.x1, area.y0, area.y1 = nx0, nx1, ny0, ny1
	}
	return area, ax, ay
}

// insetProp, marginProp map a physical side to the AnchorProp.
var insetProp = [4]css.AnchorProp{css.AnchorPropTop, css.AnchorPropRight, css.AnchorPropBottom, css.AnchorPropLeft}
var marginProp = [4]css.AnchorProp{css.AnchorPropMarginTop, css.AnchorPropMarginRight, css.AnchorPropMarginBottom, css.AnchorPropMarginLeft}

// propSide returns the side of an inset or margin property (-1 for sizes).
func propSide(p css.AnchorProp) int {
	for s := 0; s < 4; s++ {
		if insetProp[s] == p || marginProp[s] == p {
			return s
		}
	}
	return -1
}

// applyTactic returns cs with its insets, margins and sizes moved by t
// (cs itself for the identity).
func applyTactic(cs *css.ComputedStyle, t anchorTactic) *css.ComputedStyle {
	if t.identity() {
		return cs
	}
	c := cs.Clone()
	in := [4]css.Length{cs.Top, cs.Right, cs.Bottom, cs.Left}
	mg := [4]css.Length{cs.MarginTop, cs.MarginRight, cs.MarginBottom, cs.MarginLeft}
	var nin, nmg [4]css.Length
	for s := 0; s < 4; s++ {
		nin[t.perm[s]] = in[s]
		nmg[t.perm[s]] = mg[s]
	}
	c.Top, c.Right, c.Bottom, c.Left = nin[0], nin[1], nin[2], nin[3]
	c.MarginTop, c.MarginRight, c.MarginBottom, c.MarginLeft = nmg[0], nmg[1], nmg[2], nmg[3]
	if t.swapsAxes() {
		c.Width, c.Height = cs.Height, cs.Width
		c.MinWidth, c.MinHeight = cs.MinHeight, cs.MinWidth
		c.MaxWidth, c.MaxHeight = cs.MaxHeight, cs.MaxWidth
	}
	return c
}

// ---------------------------------------------------------------------------
// alignment

// alignKind is the resolved self-alignment of an anchored box on one
// physical axis.
type alignKind uint8

const (
	alignLegacy alignKind = iota // normal without position-area: CSS 2 behaviour
	alignStretch
	alignFactor // at factor (0 low edge, 1 high edge) of the free space
	alignAnchorCenter
)

type axisAlign struct {
	kind   alignKind
	f      float64
	unsafe bool
}

// physAlign resolves a justify-self / align-self value on its physical
// axis (horizontal: whether that axis is the horizontal one).
func physAlign(a css.Alignment, horizontal bool, cbWM css.WritingMode, cbDir css.Direction, selfWM css.WritingMode, selfDir css.Direction) axisAlign {
	low := startLow(horizontal, cbWM, cbDir)
	at := func(start bool) axisAlign {
		if start == low {
			return axisAlign{kind: alignFactor, f: 0, unsafe: a.Unsafe}
		}
		return axisAlign{kind: alignFactor, f: 1, unsafe: a.Unsafe}
	}
	switch a.Keyword {
	case css.AlignKeywordNormal, css.AlignKeywordAuto:
		return axisAlign{kind: alignLegacy}
	case css.AlignKeywordStretch:
		return axisAlign{kind: alignStretch}
	case css.AlignKeywordCenter:
		return axisAlign{kind: alignFactor, f: 0.5, unsafe: a.Unsafe}
	case css.AlignKeywordAnchorCenter:
		return axisAlign{kind: alignAnchorCenter}
	case css.AlignKeywordEnd, css.AlignKeywordFlexEnd, css.AlignKeywordLastBaseline:
		return at(false)
	case css.AlignKeywordSelfStart, css.AlignKeywordSelfEnd:
		sl := startLow(horizontal, selfWM, selfDir)
		if (a.Keyword == css.AlignKeywordSelfStart) == sl {
			return axisAlign{kind: alignFactor, f: 0, unsafe: a.Unsafe}
		}
		return axisAlign{kind: alignFactor, f: 1, unsafe: a.Unsafe}
	case css.AlignKeywordLeft:
		if horizontal {
			return axisAlign{kind: alignFactor, f: 0, unsafe: a.Unsafe}
		}
		return at(true)
	case css.AlignKeywordRight:
		if horizontal {
			return axisAlign{kind: alignFactor, f: 1, unsafe: a.Unsafe}
		}
		return at(true)
	}
	return at(true)
}

// areaTracks is a position-area resolved to physical track ranges
// (0 left / top track, 1 the anchor, 2 right / bottom).
type areaTracks struct {
	on             bool
	x0, x1, y0, y1 int
}

// resolveArea maps a position-area to physical tracks.
func resolveArea(a css.PositionArea, cbWM css.WritingMode, cbDir css.Direction, selfWM css.WritingMode, selfDir css.Direction) areaTracks {
	if a.IsNone() {
		return areaTracks{}
	}
	r := areaTracks{on: true, x0: 0, x1: 2, y0: 0, y1: 2}
	t1, t2 := a.Tracks()
	for _, t := range []css.PositionAreaTracks{t1, t2} {
		var horizontal, low bool
		switch t.Axis {
		case css.PAAxisX:
			horizontal, low = true, true
		case css.PAAxisY:
			horizontal, low = false, true
		case css.PAAxisXLogical:
			horizontal, low = true, startLow(true, cbWM, cbDir)
		case css.PAAxisYLogical:
			horizontal, low = false, startLow(false, cbWM, cbDir)
		case css.PAAxisXSelf:
			horizontal, low = true, startLow(true, selfWM, selfDir)
		case css.PAAxisYSelf:
			horizontal, low = false, startLow(false, selfWM, selfDir)
		case css.PAAxisBlock, css.PAAxisInline, css.PAAxisSelfBlock, css.PAAxisSelfInline:
			wm, dir := cbWM, cbDir
			if t.Axis == css.PAAxisSelfBlock || t.Axis == css.PAAxisSelfInline {
				wm, dir = selfWM, selfDir
			}
			bs, is := wmSides(wm, dir)
			s := bs
			if t.Axis == css.PAAxisInline || t.Axis == css.PAAxisSelfInline {
				s = is
			}
			horizontal, low = sideHorizontal(s), sideLow(s)
		default:
			continue
		}
		f, l := int(t.First), int(t.Last)
		if !low {
			f, l = 2-l, 2-f
		}
		if horizontal {
			r.x0, r.x1 = f, l
		} else {
			r.y0, r.y1 = f, l
		}
	}
	return r
}

// areaDefaultAlign is the alignment normal resolves to in a position-area
// (§4.1) on an axis with tracks f..l: toward the anchor, centered for the
// center track, anchor-center for all three.
func areaDefaultAlign(f, l int) axisAlign {
	switch {
	case f == 1 && l == 1:
		return axisAlign{kind: alignFactor, f: 0.5}
	case f == 0 && l == 2:
		return axisAlign{kind: alignAnchorCenter}
	case f == 0:
		return axisAlign{kind: alignFactor, f: 1}
	}
	return axisAlign{kind: alignFactor, f: 0}
}

// mapAlign moves the alignment of an axis through tactic t: from the
// axis whose low side is low to the axis of t.perm[low], mirrored when
// that is a high side.
func mapAlign(a axisAlign, low int, t anchorTactic) axisAlign {
	if a.kind == alignFactor && !sideLow(t.perm[low]) {
		a.f = 1 - a.f
	}
	return a
}

// ---------------------------------------------------------------------------
// placement

// anchorPlace carries the anchoring data of one layout of an anchored box
// (layoutAbsBox).
type anchorPlace struct {
	l       *lctx
	q, qcb  *Box
	base    *css.ComputedStyle // the style before the tactic (rule styles included)
	t       anchorTactic
	vroot   *Box         // the vertical root whose logical space the box is laid out in, or nil
	v       anchorTactic // physical sides into that space
	def     *Box         // default anchor
	area    areaTracks
	alignX  axisAlign
	alignY  axisAlign
	invalid bool // a reference to the default anchor did not resolve (anchor-valid)
	// specified insets that are auto (after the tactic), for the
	// position-area alignment exception
	autoIn [4]bool

	cbX, cbY, cbW, cbH float64 // final containing block (padding box, qcb coordinates)
	rects              map[*Box]geom4

	applied *css.ComputedStyle // the style after the tactic, before resolving anchor functions

	// results
	eff      *css.ComputedStyle // the style the box was laid out with
	overflow bool
	imcbW    float64
	imcbH    float64
}

func (ap *anchorPlace) rect(a *Box) geom4 {
	if r, ok := ap.rects[a]; ok {
		return r
	}
	r := anchorBox(a, ap.qcb)
	if ap.rects == nil {
		ap.rects = map[*Box]geom4{}
	}
	ap.rects[a] = r
	return r
}

// newAnchorPlace prepares the placement of q with style cs (base or rule
// style) and tactic t.
func (l *lctx) newAnchorPlace(q, qcb *Box, cs *css.ComputedStyle, t anchorTactic) *anchorPlace {
	ap := &anchorPlace{l: l, q: q, qcb: qcb, base: cs, t: t}
	ap.def = l.defaultAnchor(q, qcb, cs)
	cbWM, cbDir := css.WritingModeHorizontalTb, css.DirectionLtr
	if qcb != nil && qcb.Style != nil {
		cbWM, cbDir = qcb.Style.WritingMode, qcb.Style.Direction
	} else if l.icb != nil && l.icb.Style != nil {
		cbWM, cbDir = l.icb.Style.WritingMode, l.icb.Style.Direction
	}
	selfWM, selfDir := cs.WritingMode, cs.Direction
	vroot, _, v := anchorSpace(q, qcb)
	ap.vroot, ap.v = vroot, v
	if vroot != nil {
		// the style is logical: alignment and position-area resolve in
		// physical terms, then move into the logical space
		cbWM = vroot.Style.WritingMode
		selfWM = cbWM
		if q.src != nil {
			selfWM = q.src.WritingMode
		}
	}
	// alignment on the physical axes of the untransformed style
	inlineH := sideHorizontal(func() int { _, is := wmSides(cbWM, cbDir); return is }())
	jx := physAlign(cs.JustifySelf, inlineH, cbWM, cbDir, selfWM, selfDir)
	ay := physAlign(cs.AlignSelf, !inlineH, cbWM, cbDir, selfWM, selfDir)
	ax, ayy := jx, ay
	if !inlineH {
		ax, ayy = ay, jx
	}
	var area areaTracks
	if ap.def != nil {
		area = resolveArea(cs.PositionArea, cbWM, cbDir, selfWM, selfDir)
	}
	area, ax, ayy = mapPlacement(area, ax, ayy, v)
	if area.on {
		insets := [4]css.Length{cs.Top, cs.Right, cs.Bottom, cs.Left}
		if ax.kind == alignLegacy {
			ax = areaDefaultAlign(area.x0, area.x1)
			if insets[sLeft].IsAuto() != insets[sRight].IsAuto() {
				ax = axisAlign{kind: alignFactor, f: 0, unsafe: true}
				if insets[sLeft].IsAuto() {
					ax.f = 1
				}
			}
		}
		if ayy.kind == alignLegacy {
			ayy = areaDefaultAlign(area.y0, area.y1)
			if insets[sTop].IsAuto() != insets[sBottom].IsAuto() {
				ayy = axisAlign{kind: alignFactor, f: 0, unsafe: true}
				if insets[sTop].IsAuto() {
					ayy.f = 1
				}
			}
		}
	}
	if ap.def == nil {
		// anchor-center without a default anchor behaves as center
		if ax.kind == alignAnchorCenter {
			ax = axisAlign{kind: alignFactor, f: 0.5}
		}
		if ayy.kind == alignAnchorCenter {
			ayy = axisAlign{kind: alignFactor, f: 0.5}
		}
	}
	// through the tactic
	area, ax, ayy = mapPlacement(area, ax, ayy, t)
	ap.area, ap.alignX, ap.alignY = area, ax, ayy
	return ap
}

// setCB applies position-area to the containing block (padding box at
// x, y of size w × h in qcb coordinates) and records the result.
func (ap *anchorPlace) setCB(x, y, w, h float64) (float64, float64, float64, float64) {
	if ap.area.on && ap.def != nil {
		r := ap.rect(ap.def)
		lines := func(lo, hi, a0, a1 float64) [4]float64 {
			return [4]float64{math.Min(lo, a0), a0, a1, math.Max(hi, a1)}
		}
		xs := lines(x, x+w, r.x0, r.x1)
		ys := lines(y, y+h, r.y0, r.y1)
		nx0, nx1 := xs[ap.area.x0], xs[ap.area.x1+1]
		ny0, ny1 := ys[ap.area.y0], ys[ap.area.y1+1]
		x, y, w, h = nx0, ny0, math.Max(0, nx1-nx0), math.Max(0, ny1-ny0)
	}
	ap.cbX, ap.cbY, ap.cbW, ap.cbH = x, y, w, h
	return x, y, w, h
}

// resolveStyle returns the box style with its anchor functions resolved
// against the containing block set by setCB.
func (ap *anchorPlace) resolveStyle(cs *css.ComputedStyle) *css.ComputedStyle {
	inv := ap.t.inverse()
	cbWM, cbDir := css.WritingModeHorizontalTb, css.DirectionLtr
	if ap.qcb != nil && ap.qcb.Style != nil {
		cbWM, cbDir = ap.qcb.Style.WritingMode, ap.qcb.Style.Direction
	} else if ap.l.icb != nil && ap.l.icb.Style != nil {
		cbWM, cbDir = ap.l.icb.Style.WritingMode, ap.l.icb.Style.Direction
	}
	selfWM, selfDir := ap.base.WritingMode, ap.base.Direction
	if ap.vroot != nil {
		cbWM, selfWM = css.WritingModeHorizontalTb, css.WritingModeHorizontalTb // the logical space
	}
	return cs.ResolveAnchorFunctions(func(p css.AnchorProp, q css.AnchorQuery) (float64, bool) {
		if ap.vroot != nil {
			q = vertQuery(q, ap.v)
		}
		var a *Box
		if q.Name == "" {
			a = ap.def
		} else {
			a = ap.l.anchorTarget(q.Name, ap.q, ap.qcb)
		}
		if a == nil {
			pa := ap.base.PositionAnchor
			if q.Name == "" || pa.Kind == css.PositionAnchorName && pa.Name == q.Name {
				ap.invalid = true // a reference to the default anchor
			}
			return 0, false
		}
		r := ap.rect(a)
		// the property the value was written in (before the tactic)
		side := propSide(p)
		oldSide := -1
		if side >= 0 {
			oldSide = inv.perm[side]
		}
		if q.Size {
			var horizontal bool
			switch q.SizeKind {
			case css.AnchorSizeWidth:
				horizontal = true
			case css.AnchorSizeHeight:
				horizontal = false
			case css.AnchorSizeBlock, css.AnchorSizeInline, css.AnchorSizeSelfBlock, css.AnchorSizeSelfInline:
				wm, dir := cbWM, cbDir
				if q.SizeKind == css.AnchorSizeSelfBlock || q.SizeKind == css.AnchorSizeSelfInline {
					wm, dir = selfWM, selfDir
				}
				bs, is := wmSides(wm, dir)
				s := bs
				if q.SizeKind == css.AnchorSizeInline || q.SizeKind == css.AnchorSizeSelfInline {
					s = is
				}
				horizontal = sideHorizontal(s)
			default:
				// the axis of the property as written
				if oldSide >= 0 {
					horizontal = sideHorizontal(oldSide)
				} else {
					horizontal = p.Horizontal() != ap.t.swapsAxes()
				}
			}
			if ap.t.swapsAxes() {
				horizontal = !horizontal
			}
			if horizontal {
				return r.x1 - r.x0, true
			}
			return r.y1 - r.y0, true
		}
		if !p.IsInset() || oldSide < 0 {
			return 0, false
		}
		h0 := sideHorizontal(oldSide)
		var f0 float64 // fraction from the low edge of the old axis
		switch q.Side {
		case css.AnchorSideInside, css.AnchorSideOutside:
			s := oldSide
			if q.Side == css.AnchorSideOutside {
				s = opposite(s)
			}
			if !sideLow(s) {
				f0 = 1
			}
		case css.AnchorSideTop, css.AnchorSideBottom:
			if h0 {
				return 0, false
			}
			if q.Side == css.AnchorSideBottom {
				f0 = 1
			}
		case css.AnchorSideLeft, css.AnchorSideRight:
			if !h0 {
				return 0, false
			}
			if q.Side == css.AnchorSideRight {
				f0 = 1
			}
		case css.AnchorSideStart, css.AnchorSideEnd:
			low := startLow(h0, cbWM, cbDir)
			if (q.Side == css.AnchorSideStart) != low {
				f0 = 1
			}
		case css.AnchorSideSelfStart, css.AnchorSideSelfEnd:
			low := startLow(h0, selfWM, selfDir)
			if (q.Side == css.AnchorSideSelfStart) != low {
				f0 = 1
			}
		default: // percentage / center: from the start side
			f0 = q.Percent / 100
			if !startLow(h0, cbWM, cbDir) {
				f0 = 1 - f0
			}
		}
		// into the new axis
		lowOld := sTop
		if h0 {
			lowOld = sLeft
		}
		if !sideLow(ap.t.perm[lowOld]) {
			f0 = 1 - f0
		}
		var pos float64
		if sideHorizontal(side) {
			pos = r.x0 + f0*(r.x1-r.x0) - ap.cbX
		} else {
			pos = r.y0 + f0*(r.y1-r.y0) - ap.cbY
		}
		switch side {
		case sLeft, sTop:
			return pos, true
		case sRight:
			return ap.cbW - pos, true
		}
		return ap.cbH - pos, true
	})
}

// zeroAutos returns cs with the auto insets and margins of the axes that
// position-area or anchor-center align on set to 0 (their used values,
// which getComputedStyle reports).
func (ap *anchorPlace) zeroAutos(cs *css.ComputedStyle) *css.ComputedStyle {
	x := ap.area.on || ap.alignX.kind == alignAnchorCenter
	y := ap.area.on || ap.alignY.kind == alignAnchorCenter
	if !x && !y {
		return cs
	}
	var c *css.ComputedStyle
	zero := func(l *css.Length) {
		if l.IsAuto() {
			*l = css.Length{Unit: css.UnitPx}
		}
	}
	auto := x && (cs.Left.IsAuto() || cs.Right.IsAuto() || cs.MarginLeft.IsAuto() || cs.MarginRight.IsAuto()) ||
		y && (cs.Top.IsAuto() || cs.Bottom.IsAuto() || cs.MarginTop.IsAuto() || cs.MarginBottom.IsAuto())
	if !auto {
		return cs
	}
	c = cs.Clone()
	if x {
		zero(&c.Left)
		zero(&c.Right)
		zero(&c.MarginLeft)
		zero(&c.MarginRight)
	}
	if y {
		zero(&c.Top)
		zero(&c.Bottom)
		zero(&c.MarginTop)
		zero(&c.MarginBottom)
	}
	return c
}

// vertQuery moves the physical sides and sizes of an anchor query into the
// logical space of a vertical root (side map v).
func vertQuery(q css.AnchorQuery, v anchorTactic) css.AnchorQuery {
	sides := [4]css.AnchorSide{css.AnchorSideTop, css.AnchorSideRight, css.AnchorSideBottom, css.AnchorSideLeft}
	for s, as := range sides {
		if !q.Size && q.Side == as {
			q.Side = sides[v.perm[s]]
			break
		}
	}
	if q.Size && v.swapsAxes() {
		switch q.SizeKind {
		case css.AnchorSizeWidth:
			q.SizeKind = css.AnchorSizeHeight
		case css.AnchorSizeHeight:
			q.SizeKind = css.AnchorSizeWidth
		}
	}
	return q
}

// anchorCenter returns the anchor's center on an axis relative to the
// containing block origin.
func (ap *anchorPlace) anchorCenter(horizontal bool) float64 {
	r := ap.rect(ap.def)
	if horizontal {
		return (r.x0+r.x1)/2 - ap.cbX
	}
	return (r.y0+r.y1)/2 - ap.cbY
}

// anchorVisible reports whether the default anchor is visible: not
// visibility: hidden and not fully clipped by an overflow-clipping box
// between it and the containing block (position-visibility:
// anchor-visible).
func (ap *anchorPlace) anchorVisible() bool {
	a := ap.def
	if a == nil {
		return true
	}
	if a.Style != nil && a.Style.Visibility != css.VisibilityVisible {
		return false
	}
	r := ap.rect(a)
	for p, n := a.Parent, 0; p != nil && p != ap.qcb && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p.Style == nil || !p.clipsOverflow() {
			continue
		}
		ox, oy := offsetTo(p, ap.qcb)
		cx0, cy0 := ox+p.border.Left, oy+p.border.Top
		cx1, cy1 := ox+p.W-p.border.Right, oy+p.H-p.border.Bottom
		// the anchor's position in the scroller's current scroll state
		sx, sy := 0.0, 0.0
		for s, m := a.Parent, 0; s != nil && s != p && m < maxBoxDepth+64; s, m = s.Parent, m+1 {
			if s.isScrollContainer() {
				sx += s.scrollX()
				sy += s.scrollY()
			}
		}
		if p.isScrollContainer() {
			sx += p.scrollX()
			sy += p.scrollY()
		}
		x0, y0, x1, y1 := r.x0-sx, r.y0-sy, r.x1-sx, r.y1-sy
		if x1 <= cx0 || x0 >= cx1 || y1 <= cy0 || y0 >= cy1 {
			if !(x0 == x1 && y0 == y1) || x0 < cx0 || x0 > cx1 || y0 < cy0 || y0 > cy1 {
				return false
			}
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// the fallback loop

// layoutAnchored lays out abspos box c whose placement depends on anchors.
func (l *lctx) layoutAnchored(c, cb *Box) {
	orig := c.Style
	if orig.RareResetStyle == nil { // only hand-made styles
		c.setAnc(nil)
		l.layoutAbsBox(c, cb, nil)
		return
	}
	if l.t != nil {
		l.t.anchored = true // RestylePaint: anchors' visibility is layout input
	}
	defer func() { c.Style = orig }()
	base := orig
	vroot, vk, v := anchorSpace(c, cb)
	logical := func(cs *css.ComputedStyle) *css.ComputedStyle { return cs }
	if vroot != nil {
		// inside a vertical root: styles in its logical space (the
		// builder logicalized only boxes of the root's writing mode, and
		// as if mirrored for vertical-lr)
		logical = func(cs *css.ComputedStyle) *css.ComputedStyle { return logicalStyle(cs, vk) }
		if c.src != nil && (vertKind(c.src.WritingMode) != vroot.vert || vk != vroot.vert) {
			base = logical(c.src)
		}
	}
	st := c.anc()
	if st == nil {
		st = &anchorState{}
		c.setAnc(st)
	}
	st.hidden, st.docX, st.docY, st.scroll, st.eff = false, false, false, nil, nil

	type option struct {
		cs *css.ComputedStyle
		t  anchorTactic
	}
	cbWM, cbDir := css.WritingModeHorizontalTb, css.DirectionLtr
	if cb != nil && cb.Style != nil {
		cbWM, cbDir = cb.Style.WritingMode, cb.Style.Direction
	} else if l.icb != nil && l.icb.Style != nil {
		cbWM, cbDir = l.icb.Style.WritingMode, l.icb.Style.Direction
	}
	if vroot != nil {
		cbWM = css.WritingModeHorizontalTb // the logical space
	}
	opts := []option{{cs: base, t: identityTactic}}
	for i, o := range base.PositionTryFallbacks {
		if i >= maxTryAttempts-1 {
			break
		}
		cs := base
		switch {
		case !o.Area.IsNone():
			cs = base.Clone()
			cs.PositionArea = o.Area
		case o.Name != "":
			if l.r == nil || c.Node == nil {
				continue
			}
			ts := l.r.PositionTryStyle(c.Node, c.pseudo, o.Name)
			if ts == nil {
				continue // no such rule: the option is skipped
			}
			cs = logical(ts)
		}
		opts = append(opts, option{cs: cs, t: tacticFor(o.Tactics, cbWM, cbDir, v)})
	}

	run := func(o option) *anchorPlace {
		ap := l.newAnchorPlace(c, cb, o.cs, o.t)
		c.Style = applyTactic(o.cs, o.t)
		ap.applied = c.Style
		l.layoutAbsBox(c, cb, ap)
		c.Style = orig
		return ap
	}

	order := make([]int, len(opts))
	for i := range order {
		order[i] = i
	}
	if len(opts) > 1 && base.PositionTryOrder != css.PositionTryOrderNormal {
		// position-try-order: the options (the base style included) by
		// the size of their inset-modified containing block, largest
		// first (stable)
		size := make([]float64, len(opts))
		for i := range opts {
			ap := l.newAnchorPlace(c, cb, opts[i].cs, opts[i].t)
			ap.measureOnly(l, c, cb, applyTactic(opts[i].cs, opts[i].t))
			size[i] = tryOrderSize(base.PositionTryOrder, ap, cbWM)
		}
		sort.SliceStable(order, func(i, j int) bool { return size[order[i]] > size[order[j]] })
	}
	mem := l.t.anchorMemory()
	key := anchorKey{c.Node, c.pseudo}
	if m, ok := mem.last[key]; ok && !sameTryOptions(m.opts, base.PositionTryFallbacks) {
		delete(mem.last, key) // position-try-fallbacks changed: forgotten
	}
	if k := int(mem.last[key].idx) - 1; k >= 0 && k < len(opts) {
		// the last successful option is tried first
		seq := []int{k}
		for _, i := range order {
			if i != k {
				seq = append(seq, i)
			}
		}
		order = seq
	}

	var chosen *anchorPlace
	chosenIdx := -1
	for n, i := range order {
		if n >= maxTryAttempts {
			break
		}
		ap := run(opts[i])
		if !ap.overflow || len(opts) == 1 {
			chosen, chosenIdx = ap, i
			break
		}
	}
	if chosen == nil {
		// nothing fits: the first option stays
		chosen = run(opts[order[0]])
	} else if len(opts) > 1 && c.Node != nil {
		if len(mem.pend) >= maxAnchorMem {
			clear(mem.pend)
		}
		mem.pend[key] = tryMem{idx: int8(chosenIdx + 1), opts: base.PositionTryFallbacks}
	}
	st.eff = chosen.eff

	// position-visibility
	vis := base.PositionVisibility
	if vis&css.PositionVisibilityAnchorValid != 0 && (chosen.invalid || chosen.def == nil && refsDefault(base)) {
		st.hidden = true
	}
	if vis&css.PositionVisibilityAnchorVisible != 0 && chosen.def != nil && (!chosen.anchorVisible() || chosen.def.anc() != nil && chosen.def.anc().hidden) {
		st.hidden = true
	}
	if vis&css.PositionVisibilityNoOverflow != 0 && chosen.overflow {
		st.hidden = true
	}

	// scroll compensation: paint in the default anchor's scroller, when
	// the box's position depends on its anchor (on the scroll axes: the
	// vertical one for the document)
	cx, cy := chosen.anchoredAxes()
	if d := chosen.def; d != nil && (cx || cy) {
		ix := l.anchorIdx()
		for p, n := d.Parent, 0; p != nil && p != cb && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
			if p.isScrollContainer() {
				if ix.order[p] < ix.order[c] && p != c && !isDescendant(p, c) {
					st.scroll = p
				}
				break
			}
		}
		if c.fixed && cb == nil && !inFixedSubtree(d) {
			st.docX, st.docY = cx, cy
		}
	}
}

// anchoredAxes reports on which physical axes the box's position depends
// on anchors.
func (ap *anchorPlace) anchoredAxes() (x, y bool) {
	cs := ap.applied
	if cs == nil {
		return false, false
	}
	x = ap.area.on || ap.alignX.kind == alignAnchorCenter || cs.Left.HasAnchor() || cs.Right.HasAnchor()
	y = ap.area.on || ap.alignY.kind == alignAnchorCenter || cs.Top.HasAnchor() || cs.Bottom.HasAnchor()
	return x, y
}

// refsDefault reports whether the style refers to the default anchor
// (position-area or anchor-center; anchor functions without a name are
// recorded while resolving).
func refsDefault(cs *css.ComputedStyle) bool {
	return !cs.PositionArea.IsNone() || cs.JustifySelf.Keyword == css.AlignKeywordAnchorCenter ||
		cs.AlignSelf.Keyword == css.AlignKeywordAnchorCenter
}

// tryOrderSize is the size position-try-order sorts by.
func tryOrderSize(o css.PositionTryOrder, ap *anchorPlace, wm css.WritingMode) float64 {
	vertical := wm != css.WritingModeHorizontalTb
	switch o {
	case css.PositionTryOrderMostWidth:
		return ap.imcbW
	case css.PositionTryOrderMostHeight:
		return ap.imcbH
	case css.PositionTryOrderMostBlockSize:
		if vertical {
			return ap.imcbW
		}
		return ap.imcbH
	case css.PositionTryOrderMostInlineSize:
		if vertical {
			return ap.imcbH
		}
		return ap.imcbW
	}
	return 0
}

// measureOnly computes the inset-modified containing block of the option
// without laying the box out.
func (ap *anchorPlace) measureOnly(l *lctx, c, cb *Box, cs *css.ComputedStyle) {
	rx, ry, cbW, cbH := l.cbRect(cb)
	rx, ry, cbW, cbH = ap.setCB(rx, ry, cbW, cbH)
	_, _ = rx, ry
	eff := ap.resolveStyle(cs)
	in := func(v css.Length, base float64) float64 {
		if x, ok := fc.Length(v, base); ok {
			return x
		}
		return 0
	}
	ap.imcbW = math.Max(0, cbW-in(eff.Left, cbW)-in(eff.Right, cbW))
	ap.imcbH = math.Max(0, cbH-in(eff.Top, cbH)-in(eff.Bottom, cbH))
}

// sortAnchored puts the abspos boxes of one containing block in tree
// order when some of them are anchored: an abspos anchor must be laid out
// before the boxes anchored to it.
func (l *lctx) sortAnchored(q []*Box) {
	any := false
	for _, c := range q {
		if anchorRelevant(c.Style) {
			any = true
			break
		}
	}
	if !any || len(q) < 2 {
		return
	}
	ix := l.anchorIdx()
	sort.SliceStable(q, func(i, j int) bool { return ix.order[q[i]] < ix.order[q[j]] })
}

// AnchoredStyle returns the style abspos box of element n (or of its
// pseudo-element) was placed with when anchor positioning applies to it:
// the chosen position-try option with its anchor functions resolved
// (invalid ones at their initial value), as getComputedStyle reports it;
// nil otherwise.
func (t *Tree) AnchoredStyle(n *dom.Node, pseudo css.PseudoElement) *css.ComputedStyle {
	if t == nil || n == nil {
		return nil
	}
	b := t.boxOf[n]
	if b == nil {
		return nil
	}
	if pseudo != css.PseudoNone {
		var pb *Box
		for _, k := range b.Kids {
			if k.Node == n && k.pseudo == pseudo {
				pb = k
				break
			}
		}
		b = pb
		if b == nil {
			return nil
		}
	}
	st := b.anc()
	if st == nil || st.eff == nil || t.r == nil {
		return nil
	}
	var cur *css.ComputedStyle
	if pseudo == css.PseudoNone {
		cur = t.r.Style(n)
	} else {
		cur = t.r.PseudoStyle(n, pseudo)
	}
	if cur == nil {
		return nil
	}
	// eff is a copy taken at layout: the resolver's current style with
	// only the values the placement decided (position option and anchor
	// functions: the properties @position-try may set). Paint-level
	// changes since (swapStyles) and custom properties rebased in place
	// (css RebaseCustom) are the current style's.
	if st.gcs != nil && st.gcsBase == cur && st.gcsCustom == cur.Custom && st.gcsEff == st.eff {
		return st.gcs
	}
	e := st.eff
	c := cur.Clone()
	c.Top, c.Right, c.Bottom, c.Left = e.Top, e.Right, e.Bottom, e.Left
	c.MarginTop, c.MarginRight, c.MarginBottom, c.MarginLeft = e.MarginTop, e.MarginRight, e.MarginBottom, e.MarginLeft
	c.Width, c.Height, c.MinWidth, c.MinHeight, c.MaxWidth, c.MaxHeight = e.Width, e.Height, e.MinWidth, e.MinHeight, e.MaxWidth, e.MaxHeight
	c.JustifySelf, c.AlignSelf = e.JustifySelf, e.AlignSelf
	if c.RareResetStyle != nil && e.RareResetStyle != nil {
		c.PositionAnchor, c.PositionArea = e.PositionAnchor, e.PositionArea
	}
	st.gcsBase, st.gcsCustom, st.gcsEff, st.gcs = cur, cur.Custom, st.eff, c
	return c
}

// AnchoredInDocument reports whether element n's box is fixed-positioned
// but anchored to a box of the scrolling document, so that it moves with
// the document's scroll position (painted in document coordinates).
func (t *Tree) AnchoredInDocument(n *dom.Node) bool {
	if t == nil || n == nil {
		return false
	}
	b := t.boxOf[n]
	return b != nil && b.anc() != nil && (b.anc().docX || b.anc().docY)
}

// anchorMem remembers the last successful position option of anchored
// boxes across the layouts of a document (carried along the tree
// lineage).
type anchorMem struct {
	last map[anchorKey]tryMem // remembered at the last rendering update
	pend map[anchorKey]tryMem // chosen by layouts since
}

type anchorKey struct {
	n      *dom.Node
	pseudo css.PseudoElement
}

type tryMem struct {
	idx  int8                    // 1 + the option index
	opts []css.PositionTryOption // the position-try-fallbacks it belongs to
}

// maxAnchorMem bounds the entries of anchorMem's maps.
const maxAnchorMem = 1 << 12

func (t *Tree) anchorMemory() *anchorMem {
	if t.anchorMem == nil {
		t.anchorMem = &anchorMem{last: map[anchorKey]tryMem{}, pend: map[anchorKey]tryMem{}}
	}
	return t.anchorMem
}

func sameTryOptions(a, b []css.PositionTryOption) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Name != y.Name || x.Area != y.Area || len(x.Tactics) != len(y.Tactics) {
			return false
		}
		for j := range x.Tactics {
			if x.Tactics[j] != y.Tactics[j] {
				return false
			}
		}
	}
	return true
}

// RememberPositionOptions makes the position option each anchored box was
// last laid out with its last successful one. The engine calls it once per
// rendering update, where ResizeObserver runs (css-anchor-position: the
// option is remembered then, not at layouts forced by scripts).
func (t *Tree) RememberPositionOptions() {
	if t == nil {
		return
	}
	m := t.anchorMem
	if m == nil || len(m.pend) == 0 {
		return
	}
	for k, v := range m.pend {
		if len(m.last) >= maxAnchorMem {
			clear(m.last)
		}
		m.last[k] = v
	}
	clear(m.pend)
}

// anchorDocSp returns the spatial node of a fixed box anchored in the
// document: the root's (both axes) or one cancelling the viewport scroll
// on the axis that is not anchored.
func (db *dlBuilder) anchorDocSp(st *anchorState) *spatial {
	env := db.t.env
	switch {
	case st.docX && st.docY:
		return db.rootSp
	case st.docY:
		if env.fixedX == nil {
			env.fixedX = &spatial{kind: spFixedX, parent: db.rootSp, env: env}
		}
		return env.fixedX
	}
	if env.fixedY == nil {
		env.fixedY = &spatial{kind: spFixedY, parent: db.rootSp, env: env}
	}
	return env.fixedY
}
