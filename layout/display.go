package layout

import (
	"cmp"
	"math"
	"slices"
	"sync/atomic"

	"browser/css"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout/fc"
)

// spatial is a node of the spatial tree: transforms, scroll offsets, fixed
// positioning and sticky offsets. Box rectangles are in absolute layout
// coordinates; a node's world matrix maps them to document coordinates.
type spatial struct {
	parent *spatial
	kind   spKind
	role   uint8       // which of its box's own nodes it is (0: root, fixed)
	m      geom.Matrix // spTransform: full matrix in parent space
	box    *Box        // the box that created it (spScroll / spSticky: the scroller / sticky box)
	env    *spEnv
	gen    int
	world  geom.Matrix
}

// spEnv gives spatial nodes their tree. Nodes outlive the tree that
// created them (incremental layout carries boxes and their nodes into the
// next tree), so they reach the current tree through an env shared by the
// trees of one document lineage (assign points it at the newest one).
type spEnv struct {
	t     *Tree
	items int    // length of the lineage's last display list (presizes the next)
	cands [2]int // viewItems candidates of the lineage's last pass per slot (same)
	// clipMemo is the clip bound memo of the passes over display lists
	// (clipMemoMap)
	clipMemo map[*clipNode]clipBound

	// fixed boxes anchored in the document on one axis (anchor.go):
	// cancel the viewport scroll on the other axis only
	fixedX, fixedY *spatial
}

type spKind uint8

const (
	spRoot spKind = iota
	spTransform
	spScroll
	spFixed
	spSticky
	spFixedX // spFixed for the horizontal scroll offset only
	spFixedY
)

func (s *spatial) worldMatrix(gen int) geom.Matrix {
	if s == nil {
		return geom.Identity
	}
	if s.gen == gen {
		return s.world
	}
	var local geom.Matrix
	switch s.kind {
	case spRoot:
		local = geom.Identity
	case spTransform:
		local = s.m
	case spScroll:
		local = geom.Translate(-s.box.scrollX(), -s.box.scrollY())
	case spFixed:
		local = geom.Translate(s.env.t.scrollX, s.env.t.scrollY)
	case spFixedX:
		local = geom.Translate(s.env.t.scrollX, 0)
	case spFixedY:
		local = geom.Translate(0, s.env.t.scrollY)
	case spSticky:
		dx, dy := s.env.t.stickyOffset(s.box)
		local = geom.Translate(dx, dy)
	}
	w := local
	if s.parent != nil {
		w = s.parent.worldMatrix(gen).Mul(local)
	}
	s.world, s.gen = w, gen
	return w
}

// clipNode is a clip rectangle (optionally rounded) in a spatial node's
// space.
type clipNode struct {
	parent *clipNode
	sp     *spatial
	rect   geom.Rect
	radii  gfx.CornerRadii
	depth  int
	path   *gfx.Path // clip-path shape (absolute layout coords); rect is its bounds
	rule   gfx.FillRule
	owner  *Box  // the box that created it
	role   uint8 // which of its owner's clips it is
}

func newClip(parent *clipNode, sp *spatial, r geom.Rect, radii gfx.CornerRadii) *clipNode {
	c := &clipNode{parent: parent, sp: sp, rect: r, radii: radii}
	if parent != nil {
		c.depth = parent.depth + 1
	}
	return c
}

type dkind uint8

const (
	dCanvas    dkind = iota // root background over the whole canvas
	dBox                    // box decorations: shadows, background, border
	dInlineBox              // inline box fragment decorations
	dText                   // text fragment
	dReplaced               // replaced content
	dOutline
	dTableBorders
	dScrollbars
	dPush // begin effect group
	dPop  // end effect group
	dHit  // hit-test-only rectangle (pointer events on boxes without paint)
)

// ditem is a display item.
type ditem struct {
	kind dkind
	hit  bool
	mask bool // dPush: apply mask-image / clip-path: url() at the group
	// blend: dPush blend mode (a gfx.CompositeOp; uint8 to fit the
	// header padding: items are rebuilt per layout and frame)
	blend uint8
	next  int32 // the box's next item (displayList.indexItems; -1: none)
	box   *Box
	sp    *spatial
	clip  *clipNode
	rect  geom.Rect // border box / fragment rect in absolute layout coords
	fr    *frag
	ox    float64 // frag origin (absolute) for inline fragments
	oy    float64
	// effects
	opacity float64
	filters []css.FilterFunc
	inkP1   float64 // inkMargin + 1 (0: not computed yet)
}

// bgBox is the box whose background a dCanvas item paints (its box;
// nil for other kinds).
func (it *ditem) bgBox() *Box {
	if it.kind == dCanvas {
		return it.box
	}
	return nil
}

type displayList struct {
	items []ditem
	gen   int
	vpGen int    // the gen the viewport layer's items last changed at (ViewportGen)
	id    uint32 // indexItems (0: not indexed)

	// geoGen is the gen at which item geometry last changed (the build,
	// or a RestylePaint patch that changed spatial or clip node values:
	// GeometryGen). patchLog lists the items patched in place since gen
	// logBase (viewItems memo: the others kept their hash and ink).
	geoGen   int
	logBase  int
	patchLog []int32
	// vol lists the volatile items (volatileItem; volOK: computed)
	vol   []int32
	volOK bool
}

// maxPatchLog bounds displayList.patchLog (past it the log restarts and
// older memos are dropped).
const maxPatchLog = 1 << 14

// volatileIdx returns the indices of the volatile items (volatileItem
// depends on item kinds and replaced content, which patches keep).
func (dl *displayList) volatileIdx() []int32 {
	if !dl.volOK {
		dl.volOK = true
		for i := range dl.items {
			if volatileItem(&dl.items[i]) {
				dl.vol = append(dl.vol, int32(i))
			}
		}
	}
	return dl.vol
}

// ---------------------------------------------------------------------------

type dlBuilder struct {
	t        *Tree
	items    []ditem
	rootSp   *spatial
	fixedSp  *spatial
	outlines []*Box
	outlined map[*Box]bool // non-layer inline boxes whose outline is recorded
	canvasBg *Box          // box whose background was propagated to the canvas
	top      map[*Box]bool // top-layer stacking contexts, painted last (toplayer.go)
	// patchSeq, when set, is the markSwaps stamp of the style swaps of a
	// RestylePaint that moved nothing (patchDisplayList): assign skips
	// the subtrees without a swap whose root kept its outputs
	patchSeq uint64
}

func (t *Tree) buildDisplayList() {
	if t.Root == nil {
		t.dl = &displayList{}
		return
	}
	db := t.newDLBuilder()
	if n := t.env.items; n > 0 {
		// rebuilds (every new layout, animation frames) used to grow the
		// list from nil, allocating several times its final size
		db.items = make([]ditem, 0, n+n/16+8)
	}
	db.assign()
	db.canvasBg = db.findCanvasBg()
	if db.canvasBg != nil {
		db.items = append(db.items, ditem{kind: dCanvas, box: db.canvasBg, sp: db.rootSp,
			rect: geom.RectXYWH(t.Root.ax, t.Root.ay, t.Root.W, t.Root.H)})
	}
	top, topSet := t.topLayerBoxes() // toplayer.go
	db.top = topSet
	db.paintSC(t.Root)
	db.paintTopLayer(top)
	t.vsbp = t.viewportParts() // ::-webkit-scrollbar (webkitscrollbar.go)
	db.items = append(db.items, ditem{kind: dScrollbars, sp: db.fixedSp, rect: geom.RectXYWH(0, 0, t.vp.W, t.vp.H)})
	gen := 1
	if t.dl != nil {
		gen = t.dl.gen + 1
	}
	t.dl = &displayList{items: db.items, gen: gen, vpGen: gen, geoGen: gen, logBase: gen}
	t.env.items = len(db.items)
}

// newDLBuilder returns a display list builder for t, with the tree's
// root and fixed spatial nodes (created once per document lineage: the
// nodes of carried boxes point at them).
func (t *Tree) newDLBuilder() *dlBuilder {
	if t.env == nil {
		t.env = &spEnv{t: t}
	}
	if t.rootSp == nil {
		t.rootSp = &spatial{kind: spRoot, env: t.env}
		t.fixedSp = &spatial{kind: spFixed, parent: t.rootSp, env: t.env}
	}
	return &dlBuilder{t: t, rootSp: t.rootSp, fixedSp: t.fixedSp}
}

// findCanvasBg returns the box whose background paints the canvas (root, or
// body when the root has no background).
func (db *dlBuilder) findCanvasBg() *Box {
	root := db.t.Root
	if hasBackground(root.Style) {
		return root
	}
	if root.Node != nil && root.Node.IsHTMLElement("html") {
		for _, c := range root.Kids {
			if c.Node != nil && c.Node.IsHTMLElement("body") && c.pseudo == css.PseudoNone {
				if hasBackground(c.Style) {
					return c
				}
				break
			}
		}
	}
	if db.t.usedDark(root.Style) {
		return root // no background, but a dark canvas (colorscheme.go)
	}
	return nil
}

func hasBackground(cs *css.ComputedStyle) bool {
	if !cs.BackgroundColor.IsTransparent() {
		return true
	}
	for _, im := range cs.BackgroundImage {
		if im != nil {
			return true
		}
	}
	return false
}

// isStackingContext reports whether b establishes a stacking context.
func isStackingContext(b *Box) bool {
	if b.Parent == nil {
		return true
	}
	cs := b.Style
	if b.kind == kindText || b.kind == kindBR || b.kind == kindWBR {
		return false
	}
	if cs.Position != css.PositionStatic && !cs.ZIndex.Auto {
		return true
	}
	if cs.Position == css.PositionFixed || cs.Position == css.PositionSticky {
		return true
	}
	inline := b.kind == kindInline
	if cs.Opacity < 1 || (!inline && hasTransform(cs)) || len(cs.Filter) > 0 || len(cs.BackdropFilter) > 0 || cs.Isolation == css.IsolationIsolate ||
		cs.MixBlendMode != css.BlendModeNormal || cs.ClipPath.Kind != css.ShapeNone || hasMaskLayer(cs) {
		return true
	}
	if !inline && cs.Perspective.Unit != 0 && cs.Perspective.Unit != css.UnitNone {
		return true
	}
	if !cs.ZIndex.Auto && b.Parent != nil && (b.Parent.kind == kindFlex || b.Parent.kind == kindGrid) {
		return true
	}
	if (cs.Contain&(css.ContainPaint|css.ContainLayout) != 0 || cs.ContentVisibility != css.ContentVisibilityVisible) && !inline {
		return true
	}
	for _, w := range cs.WillChange {
		switch w {
		case "opacity", "filter", "backdrop-filter", "isolation",
			"clip-path", "mask", "mask-image", "mix-blend-mode":
			return true
		case "transform", "translate", "rotate", "scale", "perspective", "contain":
			if !inline {
				return true
			}
		case "z-index":
			if cs.Position != css.PositionStatic {
				return true
			}
		}
	}
	return false
}

// hasMaskLayer reports a mask-image list with at least one image (a
// "none, url(...)" list masks too).
func hasMaskLayer(cs *css.ComputedStyle) bool {
	for _, im := range cs.MaskImage {
		if im != nil {
			return true
		}
	}
	return false
}

func hasTransform(cs *css.ComputedStyle) bool {
	return len(cs.Transform) > 0 || !cs.Translate.None || !cs.Rotate.None || !cs.Scale.None
}

func zOf(b *Box) int {
	if b.Style.ZIndex.Auto {
		return 0
	}
	return b.Style.ZIndex.Value
}

// isLayer reports boxes painted from their stacking context's z-order
// lists (positioned boxes and stacking contexts).
func isLayer(b *Box) bool {
	return b.sc || (b.Style.Position != css.PositionStatic && b.kind != kindText)
}

// assign computes absolute positions and spatial/clip nodes for every box.
//
// It is incremental: the spatial and clip nodes a box creates (its own
// nodes: sticky, transform, scroll, vertical writing mode, clip, clip-path
// and overflow clips) are reused across calls and layouts, updated in
// place, so the nodes of boxes below keep pointing at valid parents. A box
// whose outputs (absolute position, stacking context flag, node pointers
// and own node structure) are what they were at its previous assign and
// whose subtree did not change since then (assignClean) keeps its
// descendants' values without visiting them.
func (db *dlBuilder) assign() {
	t := db.t
	root := t.Root
	t.env.t = t
	seq := assignSeq.Add(1)
	stack := []*Box{root}
	scs := []*Box{nil} // nearest ancestor stacking context of each stack entry
	for len(stack) > 0 {
		t.tick()
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		scAnc := scs[len(scs)-1]
		scs = scs[:len(scs)-1]
		var baseSp *spatial
		var baseClip *clipNode
		px, py := 0.0, 0.0
		if b.Parent != nil {
			px, py = b.Parent.ax, b.Parent.ay
			if b.abspos {
				cb := absCB(b)
				if cb == nil {
					if b.fixed {
						baseSp = db.fixedSp
						if b.anc() != nil && (b.anc().docX || b.anc().docY) {
							baseSp = db.anchorDocSp(b.anc()) // follows its anchor in the document (anchor.go)
						}
					} else {
						baseSp = db.rootSp
					}
					baseClip = nil
				} else {
					baseSp, baseClip = cb.csp, cb.cclip
				}
				if b.anc() != nil && b.anc().scroll != nil && b.anc().scroll.csp != nil {
					baseSp = b.anc().scroll.csp // follows its anchor's scroller (anchor.go)
				}
			} else if b.kind == kindMarker {
				baseSp, baseClip = b.Parent.sp, b.Parent.clip
			} else {
				baseSp, baseClip = b.Parent.csp, b.Parent.cclip
			}
		} else {
			baseSp = db.rootSp
		}
		// the previous outputs and own nodes
		oax, oay, osc := b.ax, b.ay, b.sc
		osp, oclip, ocsp, occlip := b.sp, b.clip, b.csp, b.cclip
		var own ownNodes
		own.collect(b)
		changed := false // an own node's structure (parent pointers) changed

		b.ax, b.ay = px+b.X, py+b.Y
		b.sc = isStackingContext(b)
		if b.Style.MixBlendMode != css.BlendModeNormal && b.kind != kindText {
			// CSS Compositing 1 §3: every stacking context is an isolated
			// group, so a blend mode only mixes with the content of the
			// nearest ancestor stacking context (the root's group is the
			// canvas itself)
			if scAnc != nil && scAnc.Parent != nil {
				scAnc.isoGroup = true
			}
		}
		b.sp, b.clip = baseSp, baseClip
		if b.Style.Position == css.PositionSticky {
			b.sp = own.spatial(b, spRoleSticky, spSticky, b.sp, geom.Matrix{}, &changed)
		}
		if hasTransform(b.Style) && b.kind != kindInline && b.kind != kindText {
			b.sp = own.spatial(b, spRoleTransform, spTransform, b.sp, transformMatrix(b), &changed)
		}
		b.csp, b.cclip = b.sp, b.clip
		if b.abspos && !b.Style.Clip.Auto {
			b.clip = own.clip(b, clipRoleProp, newClip(b.clip, b.sp, clipRectProp(b), gfx.CornerRadii{}), &changed)
			b.cclip = b.clip
		}
		if b.Style.ClipPath.Kind != css.ShapeNone {
			if cn := clipPathNode(b, b.clip, b.sp); cn != nil {
				cn = own.clip(b, clipRolePath, cn, &changed)
				b.clip = cn
				b.cclip = cn
			}
		}
		if b.Parent != nil && b.clipsOverflow() && b.kind != kindTableWrapper {
			r, radii := paddingBoxClip(b)
			cx, cy := b.clipAxes()
			if !cx {
				r.Min.X, r.Max.X = -1e7, 1e7
				radii = gfx.CornerRadii{}
			}
			if !cy {
				r.Min.Y, r.Max.Y = -1e7, 1e7
				radii = gfx.CornerRadii{}
			}
			if b.kind == kindReplaced {
				r, radii = contentBoxClip(b)
			}
			b.cclip = own.clip(b, clipRoleOverflow, newClip(b.cclip, b.sp, r, radii), &changed)
		}
		if b.Parent != nil && b.isScrollContainer() {
			b.csp = own.spatial(b, spRoleScroll, spScroll, b.sp, geom.Matrix{}, &changed)
		}
		if b.vert != vertNone {
			// vertical writing mode: the logical content space rotates
			m := geom.Translate(b.ax, b.ay).Mul(b.vmat()).Mul(geom.Translate(-b.ax, -b.ay))
			b.csp = own.spatial(b, spRoleVertical, spTransform, b.csp, m, &changed)
		}
		prev := b.aseq
		b.aseq = seq
		same := prev != 0 && !changed && b.ax == oax && b.ay == oay && b.sc == osc && b.sp == osp && b.clip == oclip &&
			b.csp == ocsp && b.cclip == occlip
		if same && db.assignClean(b, prev) {
			// nothing below can come out differently: keep it, but
			// for the abspos boxes that escape to a containing block
			// outside (their base nodes and positions come from it):
			// assigned again from their kept parents
			for _, c := range b.lc.esc {
				stack = append(stack, c)
				scs = append(scs, scAncestor(c))
			}
			continue
		}
		if same && db.patchKeeps(b) {
			continue
		}
		b.amade = 0
		if b.lc != nil && b.lc.valid {
			b.amade = b.lc.made
		}
		b.isoGroup = false // set again by blending descendants
		kidSC := scAnc
		if b.sc {
			kidSC = b
		}
		// (patch: the children that keep their outputs, as b kept its
		// own, are not visited)
		skip := same && db.patchSeq != 0
		for i := len(b.Kids) - 1; i >= 0; i-- {
			if k := b.Kids[i]; !skip || k.aseq == 0 || !db.patchKeeps(k) {
				stack = append(stack, k)
				scs = append(scs, kidSC)
			}
		}
		if m := b.marker(); m != nil && (!skip || m.aseq == 0 || !db.patchKeeps(m)) {
			stack = append(stack, m)
			scs = append(scs, kidSC)
		}
	}
}

// patchKeeps reports, in a patch assign (patchSeq), whether nothing in
// b's subtree took a new style, so that when b's base nodes did not
// change its own and its descendants' outputs are those of its previous
// assign. Nothing moved, and the spatial and clip nodes keep their
// identity unless a swapped box's own nodes change (patchDisplayList then
// rebuilds the list): a change of node identity reaches every box below
// through its base nodes, abspos boxes included (their containing block
// is an ancestor). Blending is excluded (it sets an ancestor's isoGroup),
// and so are trees with anchored boxes (patchDisplayList: their nodes
// follow other boxes).
func (db *dlBuilder) patchKeeps(b *Box) bool {
	return db.patchSeq != 0 && b.swapAt != db.patchSeq && b.nsub > 0 && b.sflags&subBlend == 0
}

// assignSeq numbers assign calls (Box.aseq; swapSeq shares the counter).
var assignSeq atomic.Uint64

// assignClean reports whether nothing in b's subtree changed since its
// previous assign (number prev), so its descendants' positions and nodes
// are still those computed then: its recorded layout is the one it had
// then and is valid (touchUp invalidates it when a descendant is laid
// out or moved), at most maxEscReplay absolutely positioned descendants
// escape to a containing block outside (assign visits them again: their
// base nodes and positions are not b's), no style in it
// was swapped since (paint-level changes such as transforms alter nodes),
// and nothing in it blends with a stacking context outside (isoGroup).
func (db *dlBuilder) assignClean(b *Box, prev uint64) bool {
	e := b.lc
	if e == nil || !e.valid || e.made != b.amade || b.amade == 0 || len(e.esc) > maxEscReplay || b.inLay != 0 {
		return false
	}
	if b.swapAt > prev || b.sflags&(subBlend|subVert) != 0 || b.nsub <= 0 {
		return false // (vertical writing modes: logicalizeVertical moves boxes after layout)
	}
	return true
}

// scAncestor returns the nearest ancestor of b that establishes a
// stacking context (as of its last assign), nil for none.
func scAncestor(b *Box) *Box {
	for p, n := b.Parent, 0; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p.sc {
			return p
		}
	}
	return nil
}

// assignDirty records that the boxes below b moved after their layout
// was recorded (table cell vertical alignment, column fragmentation):
// assign must visit b and its ancestors again.
func assignDirty(b *Box) {
	for n := 0; b != nil && n < maxBoxDepth+64; b, n = b.Parent, n+1 {
		b.amade = 0
	}
}

// Spatial and clip node roles (the own nodes of a box).
const (
	spRoleSticky uint8 = 1 + iota
	spRoleTransform
	spRoleScroll
	spRoleVertical
)

const (
	clipRoleProp uint8 = 1 + iota
	clipRolePath
	clipRoleOverflow
)

// ownNodes are the nodes a box created at its previous assign.
type ownNodes struct {
	sps   [5]*spatial
	clips [4]*clipNode
}

func (o *ownNodes) collect(b *Box) {
	for x, n := b.csp, 0; x != nil && x.box == b && x.role != 0 && n < 8; x, n = x.parent, n+1 {
		o.sps[x.role] = x
	}
	for x, n := b.cclip, 0; x != nil && x.owner == b && x.role != 0 && n < 8; x, n = x.parent, n+1 {
		o.clips[x.role] = x
	}
}

// spatial returns b's own spatial node of the given role, reused when b
// had one, with the given parent and matrix.
func (o *ownNodes) spatial(b *Box, role uint8, kind spKind, parent *spatial, m geom.Matrix, changed *bool) *spatial {
	s := o.sps[role]
	if s == nil || s.kind != kind {
		*changed = true
		return &spatial{kind: kind, parent: parent, m: m, box: b, env: parent.env, role: role}
	}
	if s.parent != parent {
		*changed = true
		s.parent = parent
	}
	s.m, s.env, s.gen = m, parent.env, 0
	return s
}

// clip returns n as b's own clip node of the given role: b's previous
// node, updated to n's values, when it had one.
func (o *ownNodes) clip(b *Box, role uint8, n *clipNode, changed *bool) *clipNode {
	n.owner, n.role = b, role
	c := o.clips[role]
	if c == nil {
		*changed = true
		return n
	}
	if c.parent != n.parent || c.sp != n.sp {
		*changed = true
	}
	*c = *n
	return c
}

// transformMatrix returns b's transform in absolute layout coordinates.
func transformMatrix(b *Box) geom.Matrix {
	cs := b.Style
	w, h := b.W, b.H
	ox := fc.LengthOr(cs.TransformOrigin.X, w, w/2)
	oy := fc.LengthOr(cs.TransformOrigin.Y, h, h/2)
	m := cs.EffectiveTransform().Matrix(w, h)
	if !finite(m.A) || !finite(m.B) || !finite(m.C) || !finite(m.D) || !finite(m.E) || !finite(m.F) {
		m = geom.Identity
	}
	cx, cy := b.ax+ox, b.ay+oy
	return geom.Translate(cx, cy).Mul(m).Mul(geom.Translate(-cx, -cy))
}

func clipRectProp(b *Box) geom.Rect {
	c := b.Style.Clip
	x0, y0, x1, y1 := b.ax, b.ay, b.ax+b.W, b.ay+b.H
	if !c.Top.IsAuto() {
		y0 = b.ay + fc.LengthOr(c.Top, 0, 0)
	}
	if !c.Left.IsAuto() {
		x0 = b.ax + fc.LengthOr(c.Left, 0, 0)
	}
	if !c.Right.IsAuto() {
		x1 = b.ax + fc.LengthOr(c.Right, 0, 0)
	}
	if !c.Bottom.IsAuto() {
		y1 = b.ay + fc.LengthOr(c.Bottom, 0, 0)
	}
	return geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(math.Max(x0, x1), math.Max(y0, y1))}
}

// borderRadii returns b's outer border radii (normalized).
func borderRadii(cs *css.ComputedStyle, w, h float64) gfx.CornerRadii {
	r := func(rr css.Radius) geom.Point {
		return geom.Pt(math.Max(0, fc.LengthOr(rr.H, w, 0)), math.Max(0, fc.LengthOr(rr.V, h, 0)))
	}
	cr := gfx.CornerRadii{r(cs.BorderTopLeftRadius), r(cs.BorderTopRightRadius), r(cs.BorderBottomRightRadius), r(cs.BorderBottomLeftRadius)}
	if cr.IsZero() {
		return gfx.CornerRadii{}
	}
	return cr.Normalized(w, h)
}

// insetRadii shrinks radii by the given edge insets (inner border edge).
func insetRadii(cr gfx.CornerRadii, e fc.Edges) gfx.CornerRadii {
	if cr.IsZero() {
		return cr
	}
	f := func(p geom.Point, dx, dy float64) geom.Point {
		return geom.Pt(math.Max(0, p.X-dx), math.Max(0, p.Y-dy))
	}
	return gfx.CornerRadii{f(cr[0], e.Left, e.Top), f(cr[1], e.Right, e.Top), f(cr[2], e.Right, e.Bottom), f(cr[3], e.Left, e.Bottom)}
}

func paddingBoxClip(b *Box) (geom.Rect, gfx.CornerRadii) {
	r := geom.RectXYWH(b.ax+b.border.Left, b.ay+b.border.Top, math.Max(0, b.W-b.border.H()), math.Max(0, b.H-b.border.V()))
	cr := insetRadii(borderRadii(b.Style, b.W, b.H), b.border)
	return r, cr
}

func contentBoxClip(b *Box) (geom.Rect, gfx.CornerRadii) {
	e := b.border.Add(b.padding)
	r := geom.RectXYWH(b.ax+e.Left, b.ay+e.Top, math.Max(0, b.W-e.H()), math.Max(0, b.H-e.V()))
	cr := insetRadii(borderRadii(b.Style, b.W, b.H), e)
	return r, cr
}

func borderRect(b *Box) geom.Rect { return geom.RectXYWH(b.ax, b.ay, b.W, b.H) }

func hasOutline(b *Box) bool {
	return b.Style.OutlineWidth > 0 && b.Style.OutlineStyle != css.BorderStyleNone
}

// outlineRect is the rect an outline item is culled by: the border box, or
// for an inline box the union of its fragments (painted per fragment).
func outlineRect(b *Box) geom.Rect {
	if b.kind != kindInline {
		return borderRect(b)
	}
	rs := inlineRects(b)
	if len(rs) == 0 {
		return borderRect(b)
	}
	u := rs[0]
	for _, r := range rs[1:] {
		u = u.Union(r)
	}
	return u
}

// ---------------------------------------------------------------------------
// painting order

func (db *dlBuilder) emit(it ditem) { db.items = append(db.items, it) }

func visible(b *Box) bool { return b.Style.Visibility == css.VisibilityVisible }

// paintOrderKids returns b's children in painting order: flex and grid
// items paint in order-modified document order (css-flexbox §5.4,
// css-grid §9.3).
func paintOrderKids(b *Box) []*Box {
	if b.kind != kindFlex && b.kind != kindGrid {
		return b.Kids
	}
	// The initial order need not be zero. Each display list walk can
	// use the original slice until it encounters an inversion.
	prev := 0
	for i, child := range b.Kids {
		order := itemOrder(child)
		if i > 0 && order < prev {
			kids := slices.Clone(b.Kids)
			slices.SortStableFunc(kids, func(a, b *Box) int {
				return cmp.Compare(itemOrder(a), itemOrder(b))
			})
			return kids
		}
		prev = order
	}
	return b.Kids
}

func itemOrder(b *Box) int {
	if b.abspos {
		return 0 // abspos children do not take part in reordering
	}
	return int(b.Style.Order)
}

func hittable(b *Box) bool {
	return visible(b) && b.Style.PointerEvents != css.PointerEventsNone
}

// collect gathers the z-ordered descendants of stacking context sc.
func (db *dlBuilder) collect(sc *Box) (neg, zero, pos []*Box) {
	stack := make([]*Box, 0, 16)
	push := func(b *Box) {
		kids := paintOrderKids(b)
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, kids[i])
		}
	}
	push(sc)
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if x.anc() != nil && x.anc().hidden {
			continue // position-visibility (anchor.go)
		}
		if x.sc {
			if db.top[x] {
				continue // painted in the top layer
			}
			z := zOf(x)
			switch {
			case z < 0:
				neg = append(neg, x)
			case z > 0:
				pos = append(pos, x)
			default:
				zero = append(zero, x)
			}
			continue
		}
		if x.Style.Position != css.PositionStatic && x.kind != kindText {
			zero = append(zero, x)
		}
		push(x)
	}
	byZ := func(a, b *Box) int { return cmp.Compare(zOf(a), zOf(b)) }
	slices.SortStableFunc(neg, byZ)
	slices.SortStableFunc(pos, byZ)
	return
}

// paintSC emits the items of stacking context sc.
func (db *dlBuilder) paintSC(sc *Box) {
	effect := db.pushEffects(sc)
	savedOutlines := db.outlines
	db.outlines = nil
	db.decorations(sc)
	neg, zero, pos := db.collect(sc)
	for _, b := range neg {
		db.paintSC(b)
	}
	db.content(sc)
	for _, b := range zero {
		if b.sc {
			db.paintSC(b)
		} else {
			db.paintPseudo(b)
		}
	}
	for _, b := range pos {
		db.paintSC(b)
	}
	for _, b := range db.outlines {
		db.emit(ditem{kind: dOutline, box: b, sp: b.sp, clip: b.clip, rect: outlineRect(b)})
	}
	db.outlines = savedOutlines
	if effect {
		db.emit(ditem{kind: dPop})
	}
}

func (db *dlBuilder) pushEffects(b *Box) bool {
	cs := b.Style
	op := cs.Opacity
	if !(op >= 0) {
		op = 0
	}
	blend := blendOp(cs.MixBlendMode)
	masked := b.kind != kindInline && b.kind != kindText && (cs.ClipPath.Kind == css.ShapeURL || cs.MaskLayers() != nil)
	clipped := cs.ClipPath.Kind != css.ShapeNone && b.kind != kindInline && b.kind != kindText
	// isolation: isolate needs a group only when something inside blends
	// (isoGroup, set for every stacking context with blending
	// descendants): an opaque source-over group of content that does not
	// blend paints what its content paints (and as a layer it would keep
	// the tile cache from moving fixed content in it to the viewport
	// layer: Tree.ScrollLayerSplitIn)
	// backdrop-filter: the group's push filters what is painted below it
	// (painter.applyBackdrop reads Box.Style.BackdropFilter)
	if op >= 1 && blend == gfx.SourceOver && len(cs.Filter) == 0 && !masked && !clipped && !b.isoGroup && !hasBackdrop(b) {
		return false
	}
	db.emit(ditem{kind: dPush, box: b, sp: b.sp, clip: b.clip, opacity: math.Min(op, 1), blend: uint8(blend), filters: cs.Filter, rect: borderRect(b), mask: masked})
	return true
}

// paintPseudo paints a box that is painted atomically but whose positioned
// descendants belong to the enclosing stacking context (floats, inline
// blocks, positioned boxes with z-index: auto).
func (db *dlBuilder) paintPseudo(b *Box) {
	db.decorations(b)
	db.content(b)
}

// decorations emits the background/border item of b (or its inline
// fragments for inline boxes) and records outlines.
func (db *dlBuilder) decorations(b *Box) {
	switch b.kind {
	case kindInline:
		db.inlineLayer(b)
		return
	case kindText, kindBR, kindWBR:
		return
	}
	db.boxItem(b)
}

func (db *dlBuilder) boxItem(b *Box) {
	if b.kind == kindMarker {
		return
	}
	if b.Style.OutlineWidth > 0 && b.Style.OutlineStyle != css.BorderStyleNone && visible(b) {
		db.outlines = append(db.outlines, b)
	}
	if b == db.t.Root && db.canvasBg == b {
		// background painted by the canvas item; border still painted
		db.emit(ditem{kind: dBox, box: b, sp: b.sp, clip: b.clip, rect: borderRect(b), hit: hittable(b), opacity: -1})
		return
	}
	if b == db.canvasBg {
		db.emit(ditem{kind: dBox, box: b, sp: b.sp, clip: b.clip, rect: borderRect(b), hit: hittable(b), opacity: -1})
		return
	}
	if b.kind == kindCol || b.kind == kindColGroup || b.kind == kindRow || b.kind == kindRowGroup {
		if !hasBackground(b.Style) {
			return
		}
	}
	db.emit(ditem{kind: dBox, box: b, sp: b.sp, clip: b.clip, rect: borderRect(b), hit: hittable(b)})
}

// content emits steps 3–5 of Appendix E for the descendants of root that
// are not layers: block backgrounds, floats, then inline content.
func (db *dlBuilder) content(root *Box) {
	// step 3: block-level backgrounds (including blocks inside inline
	// boxes: block-in-inline)
	db.walk(root, func(x *Box) bool {
		if x.kind == kindInline {
			return true
		}
		if x.kind == kindText || x.inline {
			return false
		}
		db.boxItem(x)
		return true
	})
	// step 4: floats
	db.walkFloats(root)
	// step 5: inline content and replaced content
	if root.kind == kindReplaced && root.inline {
		// an atomic inline painted as its own layer (positioned or
		// transformed img/iframe/canvas): its content is not in a line
		db.replacedItem(root)
	}
	db.inlineContent(root)
	db.walk(root, func(x *Box) bool {
		if x.kind == kindInline {
			return true
		}
		if x.kind == kindText || x.inline {
			return false
		}
		db.inlineContent(x)
		return true
	})
}

// walk visits the descendants of root in tree order, skipping layers,
// floats and atomic inlines (and their subtrees). fn returns false to skip
// a box's children.
func (db *dlBuilder) walk(root *Box, fn func(*Box) bool) {
	stack := make([]*Box, 0, 16)
	rk := paintOrderKids(root)
	for i := len(rk) - 1; i >= 0; i-- {
		stack = append(stack, rk[i])
	}
	for len(stack) > 0 {
		db.t.tick()
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if isLayer(x) || x.float != css.FloatNone || (x.inline && x.kind != kindInline && x.kind != kindText) {
			continue
		}
		if !fn(x) {
			continue
		}
		xk := paintOrderKids(x)
		for i := len(xk) - 1; i >= 0; i-- {
			stack = append(stack, xk[i])
		}
	}
}

func (db *dlBuilder) walkFloats(root *Box) {
	stack := make([]*Box, 0, 16)
	rk := paintOrderKids(root)
	for i := len(rk) - 1; i >= 0; i-- {
		stack = append(stack, rk[i])
	}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if isLayer(x) || (x.inline && x.kind != kindInline && x.kind != kindText) {
			continue
		}
		if x.float != css.FloatNone {
			db.paintPseudo(x)
			continue
		}
		xk := paintOrderKids(x)
		for i := len(xk) - 1; i >= 0; i-- {
			stack = append(stack, xk[i])
		}
	}
}

// inlineContent emits the line fragments of b (if it is an IFC root), its
// replaced content, outside marker, table borders and scrollbars.
func (db *dlBuilder) inlineContent(b *Box) {
	if b.kind == kindReplaced && !b.inline {
		db.replacedItem(b)
	}
	if b.kind == kindTable && b.tableRes() != nil && len(b.tableRes().res.Borders) > 0 {
		db.emit(ditem{kind: dTableBorders, box: b, sp: b.sp, clip: b.clip, rect: borderRect(b)})
	}
	if b.marker() != nil && visible(b) {
		db.lineFrags(b.marker(), nil, b.marker().sp, b.marker().clip)
	}
	if len(b.lines) > 0 {
		db.lineFrags(b, nil, b.csp, b.cclip)
	}
	db.scrollbarsItem(b)
}

// scrollbarsItem emits the scrollbars of b if it is a scroll container.
func (db *dlBuilder) scrollbarsItem(b *Box) {
	if b.isScrollContainer() && b.Parent != nil {
		b.setCustomSB(db.t.customParts(b)) // ::-webkit-scrollbar (webkitscrollbar.go)
		db.emit(ditem{kind: dScrollbars, box: b, sp: b.sp, clip: b.clip, rect: borderRect(b)})
	}
}

func (db *dlBuilder) replacedItem(b *Box) {
	db.emit(ditem{kind: dReplaced, box: b, sp: b.sp, clip: b.clip, rect: borderRect(b), hit: hittable(b)})
}

// fragOwner returns the nearest layer box (positioned / stacking context)
// between the fragment's box and the IFC root, or nil.
func fragOwner(fr *frag, root *Box) *Box {
	start := fr.box
	if start == root {
		return nil
	}
	if fr.kind == fragText && start != nil {
		start = start.Parent
	}
	for x := start; x != nil && x != root; x = x.Parent {
		if isLayer(x) {
			return x
		}
	}
	return nil
}

// lineFrags emits the fragments of IFC root's lines owned by layer owner
// (nil = not owned by any inline layer).
func (db *dlBuilder) lineFrags(root *Box, owner *Box, sp *spatial, clip *clipNode) {
	for _, ln := range root.lines {
		for _, fr := range ln.frags {
			if fragOwner(fr, root) != owner {
				continue
			}
			switch fr.kind {
			case fragAtomic:
				c := fr.box
				if isLayer(c) {
					continue // painted from the z-order lists
				}
				if c.kind == kindReplaced {
					db.boxItem(c)
					db.replacedItem(c)
					if isTextarea(c) {
						db.scrollbarsItem(c)
					}
					continue
				}
				db.paintPseudo(c)
			case fragBox:
				b := fr.box
				if !isLayer(b) && hasOutline(b) && visible(b) && !db.outlined[b] {
					// plain inline boxes paint with their lines: record
					// the outline once, around all of its fragments
					if db.outlined == nil {
						db.outlined = map[*Box]bool{}
					}
					db.outlined[b] = true
					db.outlines = append(db.outlines, b)
				}
				ox, oy := b.ax, b.ay
				db.emit(ditem{kind: dInlineBox, box: b, sp: b.csp, clip: b.cclip, fr: fr, ox: ox, oy: oy,
					rect: geom.RectXYWH(ox+fr.x, oy+fr.y, fr.w, fr.h), hit: hittable(b)})
			case fragText:
				b := fr.box
				ox, oy := b.ax, b.ay
				if fr.gen != "" {
					ox, oy = root.ax, root.ay
				}
				if b.kind == kindText {
					ox, oy = b.Parent.ax+b.X, b.Parent.ay+b.Y
				}
				db.emit(ditem{kind: dText, box: b, sp: sp, clip: clip, fr: fr, ox: ox, oy: oy,
					rect: geom.RectXYWH(ox+fr.x, oy+fr.y, fr.w, fr.h), hit: true})
			}
		}
	}
}

// inlineLayer paints a positioned / stacking inline box: its fragments and
// its content (fragments owned by it).
func (db *dlBuilder) inlineLayer(b *Box) {
	root := b.ifcRoot
	if root == nil {
		return
	}
	if b.Style.OutlineWidth > 0 && b.Style.OutlineStyle != css.BorderStyleNone {
		db.outlines = append(db.outlines, b)
	}
	db.lineFrags(root, b, b.csp, b.cclip)
}
