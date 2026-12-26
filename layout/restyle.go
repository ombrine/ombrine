package layout

import (
	"math"
	"slices"
	"sync/atomic"

	"browser/css"
	"browser/dom"
)

// RestylePaint updates the tree in place after style changes that affect
// paint only (style.Resolver.PaintChanges lists the elements whose
// computed style changed in paint-level properties). The boxes of each
// element are built again from the resolver's styles and compared with
// the current ones (incremental.go carry-over rules): when they are equal
// but for paint-level properties, the boxes and line fragments take the
// new styles and the display list is rebuilt; geometry is kept. It
// reports false, possibly after updating some boxes, when the change
// needs a layout (Relayout then lays out what is needed).
func (t *Tree) RestylePaint(nodes []*dom.Node) bool {
	if t == nil || t.Root == nil || t.r == nil || t.doc == nil || t.consumed || t.noReuse || t.err != nil ||
		t.buildRoot != nil || t.langDirty || t.lc == nil {
		return false
	}
	if len(nodes) > 4096 {
		return false
	}
	pass := carryPass.Add(1)
	if pass == 0 {
		pass = carryPass.Add(1)
	}
	c := &carrier{t: t, oldIdx: t.boxOf, pass: pass, up: map[*Box][]*css.ComputedStyle{}}
	bd := &builder{t: t, r: t.r}
	root := t.doc.DocumentElement()
	done := map[*dom.Node]bool{}
	// matched are the boxes whose subtrees were built again and matched:
	// their descendants' restyles are covered (an inherited paint change
	// lists every element of the subtree)
	matched := map[*Box]bool{}
	transform := false
	// fail keeps the tree consistent for Relayout: the boxes updated so
	// far get their fragments patched (Relayout carries them)
	fail := func() bool {
		c.patch()
		c.markSwaps()
		return false
	}
	for _, n := range nodes {
		if n == nil || done[n] || n.Type != dom.ElementNode || !n.IsConnected() {
			continue
		}
		done[n] = true
		ob := t.boxOf[n]
		if ob == nil {
			// not rendered: nothing to update unless it is now, or its
			// style is used by the boxes of its contents (display:
			// contents: text children take it)
			if cs := t.r.Style(n); cs != nil && !cs.Display.IsNone() && t.rendered(n) {
				return fail()
			}
			continue
		}
		if n == root || n.IsHTMLElement("body") || ob.Parent == nil || ob.anon || ob.pseudo != css.PseudoNone {
			return fail() // overflow propagation, the root's canvas
		}
		cs := t.r.Style(n)
		if cs == nil || cs.Display.IsNone() || cs.Display.IsContents() {
			return fail()
		}
		if t.hasContinuation(ob) {
			return fail()
		}
		if len(matched) > 0 && matchedAbove(ob, matched) {
			continue
		}
		nb := bd.elementBox(n, cs, ob.Parent)
		if nb == nil || !c.match(nb, ob, int(ob.depth)) {
			return fail()
		}
		matched[ob] = true
		if nb.sdiff {
			c.swapStyles(nb, ob, 0)
		}
	}
	if len(c.swap) == 0 {
		return true
	}
	for r := range c.roots {
		if r.ifc != nil {
			if fl, _ := (&lctx{r: t.r}).firstLineStyle(r); fl != nil {
				return fail() // fragments hold derived styles (patch invalidates)
			}
		}
	}
	c.patch()
	only := make([]*Box, 0, len(c.swapped))
	for _, sw := range c.swapped {
		only = append(only, sw.b)
	}
	recs := append([]swapRec(nil), c.swapped...)
	c.markSwaps()
	for o, n := range c.swap {
		if transformChanged(o, n) {
			transform = true // (also of descendants: the swap covers subtrees)
			break
		}
	}
	if transform {
		// transforms count in scrollable overflow: a layout decides
		// scrollbars when the document or a scroller's size changes
		// only the swapped boxes and their ancestors are visited
		// (markSwaps stamped them): every other subtree keeps the
		// overflow its last computation gave it (cleanRoot)
		docW, docH := t.docW, t.docH
		t.ovScroll = false
		t.geo = noPass
		t.computeOverflow()
		t.geo = 0
		if t.docW != docW || t.docH != docH || t.ovScroll {
			return false
		}
		if sb := t.viewportScrollbarSize(); sb > 0 {
			// the viewport scrollbar a layout would choose now (layoutWith)
			oy := t.Root.Style.OverflowY
			need := t.docH > t.vp.H+0.5 && oy != css.OverflowHidden && oy != css.OverflowClip || oy == css.OverflowScroll
			if need != (t.vsb > 0) {
				return false
			}
		}
	}
	t.prefetchImages(only)
	t.patchDisplayList(recs, c.swap)
	return true
}

// matchedAbove reports whether an ancestor box of b is in matched.
func matchedAbove(b *Box, matched map[*Box]bool) bool {
	for a, d := b.Parent, 0; a != nil && d <= maxBoxDepth+64; a, d = a.Parent, d+1 {
		if matched[a] {
			return true
		}
	}
	return false
}

// nodes are a box's stacking context and spatial and clip nodes
// (patchDisplayList).
type nodes struct {
	sc          bool
	sp, csp     *spatial
	clip, cclip *clipNode
	iso         bool
}

// patchDisplayList brings the display list up to date after the style
// swaps recs (swap: old style -> new style) of RestylePaint. When no swap
// changes what the builder emits (dlStyleEq: stacking contexts, paint
// order, item kinds and their spatial and clip nodes), the items are kept
// and patched in place: the effect values of the swapped boxes' groups,
// and their ink margins (shadows, outlines) are computed again. Otherwise
// the list is rebuilt on first use (lazyDisplayList). A CSS animation of
// a few boxes (a skeleton shimmer, an opacity fade) then costs a pass
// over the items instead of a rebuild of the list.
func (t *Tree) patchDisplayList(recs []swapRec, swap map[*css.ComputedStyle]*css.ComputedStyle) {
	if t.dlLazy || t.dl == nil || len(t.dl.items) == 0 || t.Root == nil || len(recs) == 0 || len(recs) > 1<<16 {
		t.lazyDisplayList()
		return
	}
	before := make(map[*Box]nodes, len(recs))
	// geo: a swap may move or reshape what items paint (transforms, clip
	// shapes and radii): the viewItems memos start again (GeometryGen)
	geo := false
	keepSplit := t.split.gen == t.dl.gen && t.split.gen != 0
	geoBefore := make(map[*Box]uint64, len(recs))
	for _, sw := range recs {
		b := sw.b
		if !dlStyleEq(sw.old, b.Style) {
			t.lazyDisplayList()
			return
		}
		if keepSplit && !splitStyleEq(sw.old, b.Style) {
			keepSplit = false
		}
		before[b] = nodes{sc: b.sc, sp: b.sp, csp: b.csp, clip: b.clip, cclip: b.cclip, iso: b.isoGroup}
		geoBefore[b] = ownNodesHash(b)
		if transformChanged(sw.old, b.Style) {
			geo = true
		}
	}
	// positions, spatial and clip nodes (transform matrices, clip-path
	// shapes) are updated in place by assign
	db := t.newDLBuilder()
	if !t.anchored {
		db.patchSeq = recs[0].b.swapAt // (display.go patchKeeps)
	}
	db.assign()
	for b, n := range before {
		if b.sc != n.sc || b.sp != n.sp || b.csp != n.csp || b.clip != n.clip || b.cclip != n.cclip || b.isoGroup != n.iso {
			t.dlLazy = true // the structure changed: build it again
			return
		}
		if !geo && ownNodesHash(b) != geoBefore[b] {
			geo = true
		}
	}
	fresh := make(map[*css.ComputedStyle]bool, len(swap))
	for _, s := range swap {
		fresh[s] = true
	}
	// only the items of the swapped boxes and their ancestors are looked
	// at (fragments are items of their box or of an ancestor of it),
	// through the per-box item chains
	t.dl.indexItems()
	items := t.dl.items
	seen := make(map[*Box]bool, 4*len(recs))
	for _, sw := range recs {
		for b, n := sw.b, 0; b != nil && !seen[b] && n < maxBoxDepth+64; b, n = b.Parent, n+1 {
			seen[b] = true
			t.patchItems(b, items, before, fresh)
		}
	}
	// the viewport layer's items stay as they were when no patched box
	// has one (ViewportGen; the layer split before the patch tells: a
	// box's items are in one layer, and a patch keeps their spatial and
	// clip nodes)
	vpTouched := true
	if t.split.gen == t.dl.gen && t.split.gen != 0 && t.split.ok {
		vpTouched = false
		for b := range seen {
			if t.viewportLayerBox(b, items) {
				vpTouched = true
				break
			}
		}
	}
	// a new generation: band hashes update from patchLog; keep the layer
	// split and its memoized plan when no patched box changed geometry or
	// any split-affecting property (filters, fixed backgrounds, inks)
	oldGen := t.dl.gen
	t.dl.gen++
	if vpTouched {
		t.dl.vpGen = t.dl.gen
	}
	if geo {
		t.dl.geoGen = t.dl.gen
		keepSplit = false
	}
	if keepSplit && t.split.gen == oldGen && oldGen != 0 {
		t.split.gen = t.dl.gen
	}
	if len(t.dl.patchLog) > maxPatchLog {
		t.dl.patchLog, t.dl.logBase = t.dl.patchLog[:0], t.dl.gen
	}
}

// ownNodesHash hashes the values of the spatial and clip nodes box b
// created (transform matrices, clip rectangles and radii; a clip-path
// shape counts as always changed), which a patch's assign may update in
// place.
func ownNodesHash(b *Box) uint64 {
	var h hasher
	h.reset()
	for _, s := range [...]*spatial{b.sp, b.csp} {
		for x, n := s, 0; x != nil && x.box == b && n < 8; x, n = x.parent, n+1 {
			h.wb(byte(x.kind))
			writeMatrix(&h, x.m)
		}
	}
	for _, c := range [...]*clipNode{b.clip, b.cclip} {
		for x, n := c, 0; x != nil && x.owner == b && n < 8; x, n = x.parent, n+1 {
			writeRect(&h, x.rect)
			for _, p := range x.radii {
				writeF(&h, p.X)
				writeF(&h, p.Y)
			}
			if x.path != nil {
				h.wu(hashNonce.Add(1))
			}
		}
	}
	return h.Sum64()
}

// viewportLayerBox reports whether an item of box b is in the viewport
// layer of the current split (t.split valid; per-box item chains).
func (t *Tree) viewportLayerBox(b *Box, items []ditem) bool {
	if b.dlID != t.dl.id {
		return false // no item
	}
	vp, k := t.split.vp, t.split.k
	for i, n := b.dlFirst, 0; i >= 0 && int(i) < len(items) && n <= len(items); i, n = items[i].next, n+1 {
		if items[i].box != b {
			return true // (a stale chain: unknown)
		}
		if vp != nil && int(i) < len(vp) && vp[i] || vp == nil && int(i) >= k {
			return true
		}
	}
	return false
}

// patchItems updates the display items of box b (indexItems chain)
// after the style swaps of patchDisplayList (before: the swapped boxes;
// fresh: the new styles).
func (t *Tree) patchItems(b *Box, items []ditem, before map[*Box]nodes, fresh map[*css.ComputedStyle]bool) {
	if b.dlID != t.dl.id {
		return // no item
	}
	_, sw := before[b]
	for i, n := b.dlFirst, 0; i >= 0 && int(i) < len(items) && n <= len(items); i, n = items[i].next, n+1 {
		it := &items[i]
		if it.box != b {
			return // (a stale chain: cannot happen)
		}
		if !sw && (it.fr == nil || !fresh[it.fr.style]) {
			continue
		}
		it.inkP1 = 0
		t.dl.patchLog = append(t.dl.patchLog, int32(i))
		if it.kind == dPush && sw {
			cs := b.Style
			op := cs.Opacity
			if !(op >= 0) {
				op = 0
			}
			it.opacity = math.Min(op, 1)
			it.blend = uint8(blendOp(cs.MixBlendMode))
			it.filters = cs.Filter
			it.mask = b.kind != kindInline && b.kind != kindText && (cs.ClipPath.Kind == css.ShapeURL || cs.MaskLayers() != nil)
		}
	}
}

// dlSeq numbers display lists (displayList.id, Box.dlID).
var dlSeq atomic.Uint32

// indexItems chains the items of each box (Box.dlFirst, ditem.next) on
// first use, for patchDisplayList: a list patched in place frame after
// frame (animations) is scanned once.
func (dl *displayList) indexItems() {
	if dl.id != 0 {
		return
	}
	dl.id = dlSeq.Add(1)
	for dl.id == 0 {
		dl.id = dlSeq.Add(1)
	}
	for i := len(dl.items) - 1; i >= 0; i-- {
		it := &dl.items[i]
		it.next = -1
		b := it.box
		if b == nil {
			continue
		}
		if b.dlID != dl.id {
			b.dlID, b.dlFirst = dl.id, -1
		}
		it.next, b.dlFirst = b.dlFirst, int32(i)
	}
}

// splitStyleEq reports whether swapping style a to b (with dlStyleEq(a, b)
// already true and unchanged spatial/clip geometry) leaves every input to
// layerSplit, computePlan, isolated, boxInkParts, hoistMargins and inkMargin
// unchanged so the cached split and layer plan stay valid.
func splitStyleEq(a, b *css.ComputedStyle) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if len(a.Filter) > 0 || len(a.BackdropFilter) > 0 {
		return false
	}
	if fixedBgStyle(a) != fixedBgStyle(b) || (a.Opacity <= 0) != (b.Opacity <= 0) {
		return false
	}
	if a.Appearance != b.Appearance || (a.BorderImageSource == nil) != (b.BorderImageSource == nil) {
		return false
	}
	if (a.BackgroundColor.A == 0) != (b.BackgroundColor.A == 0) || hasBgImageStyle(a) != hasBgImageStyle(b) {
		return false
	}
	if a.ScrollbarWidth != b.ScrollbarWidth || a.OverflowX != b.OverflowX || a.OverflowY != b.OverflowY {
		return false
	}
	if a.OutlineWidth != b.OutlineWidth || a.OutlineOffset != b.OutlineOffset || a.WebkitTextStrokeWidth != b.WebkitTextStrokeWidth {
		return false
	}
	if hasEmphasis(a) != hasEmphasis(b) {
		return false
	}
	if !slices.Equal(a.BoxShadow, b.BoxShadow) || !slices.Equal(a.TextShadow, b.TextShadow) {
		return false
	}
	bvis := func(st css.BorderStyle, c css.Color) bool {
		return st != css.BorderStyleNone && st != css.BorderStyleHidden && c.A != 0
	}
	if bvis(a.BorderTopStyle, a.BorderTopColor) != bvis(b.BorderTopStyle, b.BorderTopColor) ||
		bvis(a.BorderRightStyle, a.BorderRightColor) != bvis(b.BorderRightStyle, b.BorderRightColor) ||
		bvis(a.BorderBottomStyle, a.BorderBottomColor) != bvis(b.BorderBottomStyle, b.BorderBottomColor) ||
		bvis(a.BorderLeftStyle, a.BorderLeftColor) != bvis(b.BorderLeftStyle, b.BorderLeftColor) {
		return false
	}
	return a.BorderTopLeftRadius == b.BorderTopLeftRadius &&
		a.BorderTopRightRadius == b.BorderTopRightRadius &&
		a.BorderBottomRightRadius == b.BorderBottomRightRadius &&
		a.BorderBottomLeftRadius == b.BorderBottomLeftRadius
}

func fixedBgStyle(cs *css.ComputedStyle) bool {
	for _, att := range cs.BackgroundAttachment {
		if att == css.BackgroundAttachmentFixed {
			return true
		}
	}
	return false
}

func hasBgImageStyle(cs *css.ComputedStyle) bool {
	for _, im := range cs.BackgroundImage {
		if im != nil {
			return true
		}
	}
	return false
}

// dlStyleEq reports whether boxes with styles a and b emit the same
// display items (pushEffects, boxItem, outlines, paint order, hit
// testing), given the same stacking context and spatial/clip node
// structure (patchDisplayList checks those after assign).
func dlStyleEq(a, b *css.ComputedStyle) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.ZIndex == b.ZIndex && a.Order == b.Order && a.Visibility == b.Visibility &&
		a.PointerEvents == b.PointerEvents && a.Position == b.Position &&
		(a.Opacity >= 1) == (b.Opacity >= 1) && a.MixBlendMode == b.MixBlendMode &&
		(len(a.Filter) > 0) == (len(b.Filter) > 0) && (len(a.BackdropFilter) > 0) == (len(b.BackdropFilter) > 0) && a.ClipPath.Kind == b.ClipPath.Kind &&
		(a.MaskLayers() != nil) == (b.MaskLayers() != nil) && a.Isolation == b.Isolation &&
		hasTransform(a) == hasTransform(b) && a.Clip.Auto == b.Clip.Auto &&
		(a.OutlineWidth > 0 && a.OutlineStyle != css.BorderStyleNone) == (b.OutlineWidth > 0 && b.OutlineStyle != css.BorderStyleNone) &&
		hasBackground(a) == hasBackground(b)
}

// rendered reports whether element n lies under an element with a box
// (an unrendered element whose ancestors are display: none stays so).
func (t *Tree) rendered(n *dom.Node) bool {
	for p, d := n.StyleParent(), 0; p != nil && d < maxBoxDepth+64; p, d = p.StyleParent(), d+1 {
		if t.boxOf[p] != nil {
			return true
		}
		if cs := t.r.Style(p); cs == nil || cs.Display.IsNone() {
			return false
		}
	}
	return false
}

// hasContinuation reports whether the element of box b has other boxes
// beside its principal box (an inline split around blocks).
func (t *Tree) hasContinuation(b *Box) bool {
	p := b.Parent
	if p == nil {
		return false
	}
	for _, k := range p.Kids {
		if k != b && k.Node == b.Node && k.pseudo == css.PseudoNone {
			return true
		}
	}
	if b.inline {
		// continuations of an inline box live in anonymous blocks
		// beside the one holding it
		if gp := p.Parent; gp != nil && p.anon {
			for _, a := range gp.Kids {
				if a == p || !a.anon {
					continue
				}
				for _, k := range a.Kids {
					if k.Node == b.Node && k.pseudo == css.PseudoNone {
						return true
					}
				}
			}
		}
	}
	return false
}

// transformChanged reports whether the transform-related properties
// (they count in scrollable overflow) differ. Lengths with calc() compare
// by node pointer: equal expressions in different nodes count as a
// change (the caller then recomputes overflow, which is only slower).
func transformChanged(a, b *css.ComputedStyle) bool {
	if a == b || a.RareResetStyle == b.RareResetStyle {
		return false
	}
	if a.RareResetStyle == nil || b.RareResetStyle == nil {
		return true
	}
	return !sameTransformList(a.Transform, b.Transform) || a.TransformOrigin != b.TransformOrigin ||
		a.Translate != b.Translate || a.Rotate != b.Rotate || a.Scale != b.Scale || a.TransformBox != b.TransformBox ||
		a.Perspective != b.Perspective || a.PerspectiveOrigin != b.PerspectiveOrigin
}

func sameTransformList(a, b css.TransformList) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := &a[i], &b[i]
		if x.Kind != y.Kind || x.L != y.L || x.Interp != y.Interp || len(x.N) != len(y.N) {
			return false
		}
		for j := range x.N {
			if x.N[j] != y.N[j] {
				return false
			}
		}
	}
	return true
}
