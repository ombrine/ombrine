package layout

import (
	"fmt"
	"math"
	"runtime/debug"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/filter"
	"browser/internal/geom"
	"browser/layout/fc"
)

// Compositor-driven CSS transform animation support.
//
// The engine's compositor goroutine can keep CSS transform animations
// moving while the event loop is blocked in long JavaScript tasks, by
// snapshotting the animated element's untransformed sprite and the
// backdrop behind it. The helpers here inspect box eligibility, paint
// the untransformed sprite, paint the document without the animated
// elements, and check whether later items overlap the sweep region.

// maxCompAnimBoxSide caps the border box / ink size (CSS px) eligible
// for compositor-side sprite capture.
const maxCompAnimBoxSide = 512

// TransformLayer describes the untransformed geometry and clipping of an
// element eligible for compositor-side transform animation.
type TransformLayer struct {
	BoxW, BoxH     float64     // border box size (CSS px)
	OriginX        float64     // transform-origin X in parent spatial coords (b.ax + ox)
	OriginY        float64     // transform-origin Y in parent spatial coords (b.ay + oy)
	InkRect        geom.Rect   // untransformed ink bounds in parent spatial coords
	ParentWorld    geom.Matrix // ancestor spatial world matrix before b's own CSS transform
	Clip           geom.Rect   // axis-aligned clip rect in document coordinates (when HasClip)
	HasClip        bool
	RoundedInner   geom.Rect // intersection of non-rounded inner rects of rounded ancestor clips
	HasRoundedClip bool
	PaintIndex     int // first display-list item index of b or its subtree (paint order)
}

// FrameTransform describes an iframe element's document-space transform
// and clipping, for mapping nested document coordinates into its parent.
type FrameTransform struct {
	Content        geom.Rect
	World          geom.Matrix
	Clip           geom.Rect
	HasClip        bool
	RoundedInner   geom.Rect
	HasRoundedClip bool
	PaintIndex     int // first display-list item index of the iframe box
}

// TransformLayerInfo reports whether n is eligible for compositor-side
// transform animation and returns its untransformed geometry.
func (t *Tree) TransformLayerInfo(n *dom.Node) (TransformLayer, bool) {
	if t == nil || n == nil || t.displayList() == nil {
		return TransformLayer{}, false
	}
	b := t.boxOf[n]
	if b == nil || b.anon || b.pseudo != css.PseudoNone || b.Parent == nil {
		return TransformLayer{}, false
	}
	if b.kind == kindInline || b.kind == kindText {
		return TransformLayer{}, false
	}
	if !(b.W > 0 && b.H > 0) || b.W > maxCompAnimBoxSide || b.H > maxCompAnimBoxSide {
		return TransformLayer{}, false
	}
	cs := b.Style
	if cs == nil || cs.Visibility != css.VisibilityVisible || !(cs.Opacity > 0) {
		return TransformLayer{}, false
	}
	if len(cs.Filter) > 0 || len(cs.BackdropFilter) > 0 || cs.MixBlendMode != css.BlendModeNormal ||
		cs.MaskLayers() != nil || cs.ClipPath.Kind != css.ShapeNone || cs.Position == css.PositionSticky ||
		(b.abspos && !cs.Clip.Auto) {
		return TransformLayer{}, false
	}
	// Reject <body> when its background propagated to the root dCanvas item:
	// excluding/sprite-painting b would either erase the canvas background or
	// rotate the whole viewport background into the sprite.
	if len(t.dl.items) > 0 && t.dl.items[0].kind == dCanvas && t.dl.items[0].box == b {
		return TransformLayer{}, false
	}
	if t.hasContinuation(b) {
		return TransformLayer{}, false
	}
	// Reject boxes inside an ancestor effect layer (including opacity < 1)
	// whose group wraps the animated element: PaintSubtreeSprite does not
	// replay ancestor effect groups.
	for a, d := b.Parent, 0; a != nil && d < maxBoxDepth+64; a, d = a.Parent, d+1 {
		acs := a.Style
		if acs == nil {
			continue
		}
		if acs.Opacity < 1 || len(acs.Filter) > 0 || len(acs.BackdropFilter) > 0 ||
			acs.MixBlendMode != css.BlendModeNormal || acs.MaskLayers() != nil ||
			acs.ClipPath.Kind != css.ShapeNone {
			return TransformLayer{}, false
		}
	}
	// Reject subtrees with nested replaced/effect content that updates
	// independently or requires its own isolation.
	if !subtreeEligible(b) {
		return TransformLayer{}, false
	}
	gen := t.nextGen()
	parentSp := b.sp
	if parentSp != nil && parentSp.box == b && parentSp.kind == spTransform {
		parentSp = parentSp.parent
	}
	parentWorld := parentSp.worldMatrix(gen)
	if !finiteMatrix(parentWorld) {
		return TransformLayer{}, false
	}
	ox := fc.LengthOr(cs.TransformOrigin.X, b.W, b.W/2)
	oy := fc.LengthOr(cs.TransformOrigin.Y, b.H, b.H/2)
	if !finite(ox) || !finite(oy) {
		return TransformLayer{}, false
	}

	// Compute untransformed ink bounds of b's subtree in parent spatial coords.
	ink := geom.RectXYWH(b.ax, b.ay, b.W, b.H)
	t.dl.indexItems()
	var subSet map[*Box]bool
	if len(b.Kids) > 0 || b.marker() != nil {
		subSet = collectSubtreeBoxes(b)
	}
	items := t.dl.items
	firstIdx := -1
	for i := range items {
		it := &items[i]
		if it.kind == dPush || it.kind == dPop || it.kind == dHit || it.box == nil {
			continue
		}
		if it.box != b && !subSet[it.box] {
			continue
		}
		if firstIdx < 0 {
			firstIdx = i
		}
		m := inkMargin(it)
		r := geom.Rect{
			Min: geom.Pt(it.rect.Min.X-m, it.rect.Min.Y-m),
			Max: geom.Pt(it.rect.Max.X+m, it.rect.Max.Y+m),
		}
		rel, ok := spatialRelative(it.sp, b.sp)
		if !ok {
			// Descendant escaped b's spatial chain (e.g. abspos before transform applied).
			return TransformLayer{}, false
		}
		r = xformRect(rel, r)
		if !finiteRect(r) {
			return TransformLayer{}, false
		}
		ink = ink.Union(r)
	}
	if firstIdx < 0 || !finiteRect(ink) || ink.W() > maxCompAnimBoxSide || ink.H() > maxCompAnimBoxSide {
		return TransformLayer{}, false
	}

	// Intersect ancestor clips into an axis-aligned document clip rect,
	// tracking the inner non-rounded rect of any rounded ancestor clip so
	// callers can verify the full animation sweep avoids rounded corners.
	clip, hasClip, roundedInner, hasRounded, ok := collectAncestorClips(b.clip, gen)
	if !ok {
		return TransformLayer{}, false
	}
	if hasRounded {
		docInk := xformRect(parentWorld, ink)
		if roundedInner.Empty() || docInk.Min.X < roundedInner.Min.X || docInk.Min.Y < roundedInner.Min.Y ||
			docInk.Max.X > roundedInner.Max.X || docInk.Max.Y > roundedInner.Max.Y {
			return TransformLayer{}, false
		}
	}

	return TransformLayer{
		BoxW:           b.W,
		BoxH:           b.H,
		OriginX:        b.ax + ox,
		OriginY:        b.ay + oy,
		InkRect:        ink,
		ParentWorld:    parentWorld,
		Clip:           clip,
		HasClip:        hasClip,
		RoundedInner:   roundedInner,
		HasRoundedClip: hasRounded,
		PaintIndex:     firstIdx,
	}, true
}

// FrameContentTransform returns the document-space transform and clipping
// of an iframe element, for mapping nested document coordinates into the
// parent document's space.
func (t *Tree) FrameContentTransform(el *dom.Node) (FrameTransform, bool) {
	if t == nil || el == nil || t.displayList() == nil {
		return FrameTransform{}, false
	}
	b := t.boxOf[el]
	if b == nil || b.Style == nil || b.Style.Visibility != css.VisibilityVisible || b.Style.Opacity < 1 {
		return FrameTransform{}, false
	}
	if len(b.Style.Filter) > 0 || len(b.Style.BackdropFilter) > 0 || b.Style.MixBlendMode != css.BlendModeNormal ||
		b.Style.MaskLayers() != nil || b.Style.ClipPath.Kind != css.ShapeNone {
		return FrameTransform{}, false
	}
	for a, d := b.Parent, 0; a != nil && d < maxBoxDepth+64; a, d = a.Parent, d+1 {
		if a.Style != nil && (a.Style.Opacity < 1 || len(a.Style.Filter) > 0 || len(a.Style.BackdropFilter) > 0 ||
			a.Style.MixBlendMode != css.BlendModeNormal || a.Style.MaskLayers() != nil ||
			a.Style.ClipPath.Kind != css.ShapeNone) {
			return FrameTransform{}, false
		}
	}
	gen := t.nextGen()
	world := b.sp.worldMatrix(gen)
	if !finiteMatrix(world) || !axisAligned(world) {
		return FrameTransform{}, false
	}
	g := makeGeom(b.Style, borderRect(b), b.border, b.padding)
	content := g.content
	if !(content.W() > 0 && content.H() > 0) {
		return FrameTransform{}, false
	}
	clip, hasClip, roundedInner, hasRounded, ok := collectAncestorClips(b.clip, gen)
	if !ok {
		return FrameTransform{}, false
	}
	// Include the iframe's own border-radius content clip if present.
	if _, cr := contentBoxClip(b); !cr.IsZero() {
		inner := roundedInnerRect(xformRect(world, content), cr, world)
		if inner.Empty() {
			return FrameTransform{}, false
		}
		if !hasRounded {
			roundedInner, hasRounded = inner, true
		} else {
			roundedInner = rectIntersect(roundedInner, inner)
			if roundedInner.Empty() {
				return FrameTransform{}, false
			}
		}
	}
	frameIdx := -1
	for i := range t.dl.items {
		it := &t.dl.items[i]
		if it.box == b && it.kind != dPush && it.kind != dPop && it.kind != dHit {
			frameIdx = i
			break
		}
	}
	if frameIdx < 0 {
		return FrameTransform{}, false
	}
	return FrameTransform{
		Content:        content,
		World:          world,
		Clip:           clip,
		HasClip:        hasClip,
		RoundedInner:   roundedInner,
		HasRoundedClip: hasRounded,
		PaintIndex:     frameIdx,
	}, true
}

func collectAncestorClips(head *clipNode, gen int) (clip geom.Rect, hasClip bool, roundedInner geom.Rect, hasRounded bool, ok bool) {
	for cn, d := head, 0; cn != nil && d < 256; cn, d = cn.parent, d+1 {
		if cn.path != nil {
			return geom.Rect{}, false, geom.Rect{}, false, false
		}
		cm := cn.sp.worldMatrix(gen)
		if !axisAligned(cm) {
			return geom.Rect{}, false, geom.Rect{}, false, false
		}
		cr := xformRect(cm, cn.rect)
		if !finiteRect(cr) {
			return geom.Rect{}, false, geom.Rect{}, false, false
		}
		if !cn.radii.IsZero() {
			inner := roundedInnerRect(cr, cn.radii, cm)
			if inner.Empty() {
				return geom.Rect{}, false, geom.Rect{}, false, false
			}
			if !hasRounded {
				roundedInner, hasRounded = inner, true
			} else {
				roundedInner = rectIntersect(roundedInner, inner)
				if roundedInner.Empty() {
					return geom.Rect{}, false, geom.Rect{}, false, false
				}
			}
		}
		if !hasClip {
			clip, hasClip = cr, true
		} else {
			clip = rectIntersect(clip, cr)
		}
	}
	if hasClip && clip.Empty() {
		return geom.Rect{}, false, geom.Rect{}, false, false
	}
	return clip, hasClip, roundedInner, hasRounded, true
}

func roundedInnerRect(cr geom.Rect, radii gfx.CornerRadii, m geom.Matrix) geom.Rect {
	var rx, ry float64
	for _, pt := range radii {
		if pt.X > rx {
			rx = pt.X
		}
		if pt.Y > ry {
			ry = pt.Y
		}
	}
	dx := rx*math.Abs(m.A) + ry*math.Abs(m.C)
	dy := rx*math.Abs(m.B) + ry*math.Abs(m.D)
	inner := geom.Rect{
		Min: geom.Pt(cr.Min.X+dx, cr.Min.Y+dy),
		Max: geom.Pt(cr.Max.X-dx, cr.Max.Y-dy),
	}
	if inner.Min.X >= inner.Max.X || inner.Min.Y >= inner.Max.Y {
		return geom.Rect{}
	}
	return inner
}

// PaintSubtreeSprite paints only n's box subtree onto c with n's own
// spatial transform neutralized (identity at n's box, preserving any
// descendant transforms). The caller configures c's transform to map
// TransformLayer.InkRect into the sprite image.
func (t *Tree) PaintSubtreeSprite(c *gfx.Canvas, n *dom.Node, dirty geom.Rect) bool {
	if t == nil || c == nil || n == nil || t.displayList() == nil {
		return false
	}
	b := t.boxOf[n]
	if b == nil {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			t.err = fmt.Errorf("sprite paint panic: %v\n%s", r, debug.Stack())
		}
	}()
	subSet := collectSubtreeBoxes(b)
	p := &painter{
		t:        t,
		c:        c,
		base:     c.Transform(),
		gen:      t.nextGen(),
		dirty:    dirty,
		relStop:  b.sp,
		clipStop: b.clip,
	}
	if !finiteRect(dirty) || dirty.Empty() {
		p.dirty = geom.Rect{Min: geom.Pt(-1e7, -1e7), Max: geom.Pt(1e7, 1e7)}
	}
	c.Save()
	depth := c.SaveDepth()
	items := t.dl.items
	p.items, p.lo = items, 0
	// Track every dPush so its matching dPop (which has it.box == nil) pops
	// only effect groups that belong to subSet.
	var pushStack []bool
	for i := range items {
		it := &items[i]
		switch it.kind {
		case dPush:
			in := it.box != nil && subSet[it.box]
			pushStack = append(pushStack, in)
			if in {
				p.push(it, i)
			}
		case dPop:
			if n := len(pushStack); n > 0 {
				in := pushStack[n-1]
				pushStack = pushStack[:n-1]
				if in {
					p.pop()
				}
			}
		case dHit:
		default:
			if it.box == nil || !subSet[it.box] || p.skipping > 0 {
				continue
			}
			p.apply(it.sp, it.clip)
			p.draw(it)
		}
	}
	p.unapply()
	for len(p.effects) > 0 {
		p.pop()
	}
	for c.SaveDepth() > depth {
		c.Restore()
	}
	c.Restore()
	c.SetTransform(p.base)
	return true
}

// PaintExcluding paints the document intersecting dirty onto c while
// skipping the box subtrees of every element in exclude.
func (t *Tree) PaintExcluding(c *gfx.Canvas, dirty geom.Rect, exclude map[*dom.Node]bool) {
	if t == nil || c == nil || t.displayList() == nil {
		return
	}
	if len(exclude) == 0 {
		t.Paint(c, dirty)
		return
	}
	exclBoxes := t.excludedBoxes(exclude)
	if len(exclBoxes) == 0 {
		t.Paint(c, dirty)
		return
	}
	defer func() {
		if r := recover(); r != nil {
			t.err = fmt.Errorf("paint excluding panic: %v\n%s", r, debug.Stack())
		}
	}()
	p := &painter{t: t, c: c, base: c.Transform(), gen: t.nextGen(), dirty: dirty, excluding: true}
	if s := t.Selection; s != nil {
		p.sel = t.resolveRange(s.StartNode, s.StartOffset, s.EndNode, s.EndOffset)
	}
	p.hl = t.highlights()
	if !finiteRect(dirty) || dirty.Empty() {
		p.dirty = geom.Rect{Min: geom.Pt(-1e7, -1e7), Max: geom.Pt(1e7, 1e7)}
	}
	c.Save()
	depth := c.SaveDepth()
	items := t.dl.items
	p.items, p.lo = items, 0
	for i := range items {
		it := &items[i]
		skip := it.box != nil && exclBoxes[it.box]
		switch it.kind {
		case dPush:
			if skip {
				if p.skipping > 0 {
					p.skipping++
				} else {
					p.unapply()
					p.skipping = 1
					p.effects = append(p.effects, effect{it: it})
				}
				continue
			}
			p.push(it, i)
		case dPop:
			p.pop()
		case dHit:
		default:
			if skip || p.skipping > 0 {
				continue
			}
			if !p.visibleItem(it) {
				continue
			}
			p.apply(it.sp, it.clip)
			p.draw(it)
		}
	}
	p.unapply()
	for len(p.effects) > 0 {
		p.pop()
	}
	for c.SaveDepth() > depth {
		c.Restore()
	}
	c.Restore()
	c.SetTransform(p.base)
}

// HasPaintedItemsAfter reports whether any drawable item painted after
// the first item of any element in nodes (and not belonging to nodes or
// their descendants) intersects dirty in document coordinates.
func (t *Tree) HasPaintedItemsAfter(nodes map[*dom.Node]bool, dirty geom.Rect) bool {
	if t == nil || len(nodes) == 0 || t.displayList() == nil {
		return false
	}
	excl := t.excludedBoxes(nodes)
	if len(excl) == 0 {
		return false
	}
	gen := t.nextGen()
	var parts [4]geom.Rect
	seen := false
	type filterFrame struct {
		spread  float64
		unknown bool
	}
	var fstack []filterFrame
	curSpread := 0.0
	curUnknown := false
	grow := func(r geom.Rect) geom.Rect {
		if curSpread == 0 {
			return r
		}
		return geom.Rect{
			Min: geom.Pt(r.Min.X-curSpread, r.Min.Y-curSpread),
			Max: geom.Pt(r.Max.X+curSpread, r.Max.Y+curSpread),
		}
	}
	items := t.dl.items
	for i := range items {
		it := &items[i]
		inSet := it.box != nil && excl[it.box]
		switch it.kind {
		case dPush:
			sp, ok := docFilterSpread(it, gen)
			fstack = append(fstack, filterFrame{spread: curSpread, unknown: curUnknown})
			curSpread += sp
			curUnknown = curUnknown || !ok
			if inSet {
				seen = true
				continue
			}
			if seen && it.opacity > 0 && itemBackdrop(it) {
				bd := xformRect(it.sp.worldMatrix(gen), it.rect)
				if !finiteRect(bd) || rectsIntersect(grow(bd), dirty) {
					return true
				}
			}
			continue
		case dPop:
			if n := len(fstack); n > 0 {
				prev := fstack[n-1]
				fstack = fstack[:n-1]
				curSpread, curUnknown = prev.spread, prev.unknown
			}
			continue
		case dHit:
			continue
		}
		if inSet {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		if curUnknown {
			return true
		}
		if it.kind == dScrollbars {
			var strips [2]geom.Rect
			ns := t.scrollbarStrips(it, &strips)
			wm := it.sp.worldMatrix(gen)
			for j := 0; j < ns; j++ {
				if rectsIntersect(grow(xformRect(wm, strips[j])), dirty) {
					return true
				}
			}
			continue
		}
		if !itemMayPaint(it, &parts) {
			continue
		}
		if it.kind == dBox {
			if n, ok := boxInkParts(it, &parts); ok {
				wm := it.sp.worldMatrix(gen)
				for j := 0; j < n; j++ {
					if rectsIntersect(grow(xformRect(wm, parts[j])), dirty) {
						return true
					}
				}
				continue
			}
		}
		m := inkMargin(it)
		r := geom.Rect{
			Min: geom.Pt(it.rect.Min.X-m, it.rect.Min.Y-m),
			Max: geom.Pt(it.rect.Max.X+m, it.rect.Max.Y+m),
		}
		d := grow(xformRect(it.sp.worldMatrix(gen), r))
		if !finiteRect(d) || rectsIntersect(d, dirty) {
			return true
		}
	}
	return false
}

// docFilterSpread returns how far a dPush item's CSS filters (blur,
// drop-shadow) can spread ink in document coordinates. Mirrors growFilters.
func docFilterSpread(it *ditem, gen int) (float64, bool) {
	if len(it.filters) == 0 {
		return 0, true
	}
	m := it.sp.worldMatrix(gen)
	if !finiteMatrix(m) {
		return 0, false
	}
	scale := math.Sqrt(math.Abs(m.A*m.D - m.B*m.C))
	if !(scale > 0) {
		scale = 1
	}
	total := 0.0
	for _, f := range it.filters {
		switch f.Kind {
		case css.FilterBlur:
			if f.Amount > 0 {
				s := f.Amount * scale
				if !(s < 1e4) {
					return 0, false
				}
				total += float64(filter.BlurMargin(s)) + 2
			}
		case css.FilterDropShadow:
			s := f.Shadow
			dx := m.A*s.OffsetX + m.C*s.OffsetY
			dy := m.B*s.OffsetX + m.D*s.OffsetY
			sd := s.Blur / 2 * scale
			off := math.Abs(dx) + math.Abs(dy)
			if !(sd < 1e4) || !(off < 1e6) {
				return 0, false
			}
			total += float64(filter.BlurMargin(sd)) + off + 2
		}
	}
	return total, true
}

// VolatileHashExcluding hashes every volatile display item intersecting
// dirty that does not belong to exclude or its descendants. It returns
// ok=false when any intersecting item has an unknown signature (0, such
// as <canvas>, live <video>, or an uncacheable nested frame).
func (t *Tree) VolatileHashExcluding(dirty geom.Rect, exclude map[*dom.Node]bool) (uint64, bool) {
	if t == nil || t.displayList() == nil {
		return 1, true
	}
	var excl map[*Box]bool
	if len(exclude) > 0 {
		excl = t.excludedBoxes(exclude)
	}
	gen := t.nextGen()
	h := uint64(14695981039346656037)
	mix := func(v uint64) {
		h ^= v
		h *= 1099511628211
	}
	for _, i := range t.dl.volatileIdx() {
		it := &t.dl.items[i]
		if it.box != nil && excl[it.box] {
			continue
		}
		m := inkMargin(it)
		r := xformRect(it.sp.worldMatrix(gen), geom.Rect{
			Min: geom.Pt(it.rect.Min.X-m, it.rect.Min.Y-m),
			Max: geom.Pt(it.rect.Max.X+m, it.rect.Max.Y+m),
		})
		if finiteRect(r) && !rectsIntersect(r, dirty) {
			continue
		}
		sig := t.volatileSig(it, gen)
		if sig == 0 {
			return 0, false
		}
		mix(sig)
		mix(math.Float64bits(r.Min.X))
		mix(math.Float64bits(r.Min.Y))
		mix(math.Float64bits(r.Max.X))
		mix(math.Float64bits(r.Max.Y))
	}
	if h == 0 {
		h = 1
	}
	return h, true
}

// scrollbarStrips writes the 0..2 edge strips that a dScrollbars item
// actually paints (in it.sp's coordinate space) into out and returns how
// many were written.
func (t *Tree) scrollbarStrips(it *ditem, out *[2]geom.Rect) int {
	n := 0
	if it.box == nil {
		if t.Root == nil || t.Root.Style == nil || t.Root.Style.ScrollbarWidth == css.ScrollbarWidthNone || t.vp.NoScrollbars {
			return 0
		}
		cs := t.Root.Style
		cvw, cvh := t.clientVP()
		showY := t.vsb > 0 || cs.OverflowY == css.OverflowScroll ||
			(t.docH > cvh+0.5 && cs.OverflowY != css.OverflowHidden && cs.OverflowY != css.OverflowClip)
		showX := t.docW > cvw+0.5 && cs.OverflowX != css.OverflowHidden && cs.OverflowX != css.OverflowClip
		vw := math.Max(t.vsb, scrollbarW)
		hh := scrollbarW
		if t.vsbp != nil {
			if t.vsbp.v > vw {
				vw = t.vsbp.v
			}
			if t.vsbp.h > hh {
				hh = t.vsbp.h
			}
			if t.vsb == 0 && t.vsbp.v <= 0 {
				showY = false
			}
			if t.vsbp.h <= 0 {
				showX = false
			}
		}
		if showY {
			out[n] = geom.Rect{Min: geom.Pt(t.vp.W-vw-1, 0), Max: geom.Pt(t.vp.W+1, t.vp.H)}
			n++
		}
		if showX {
			out[n] = geom.Rect{Min: geom.Pt(0, t.vp.H-hh-1), Max: geom.Pt(t.vp.W, t.vp.H+1)}
			n++
		}
		return n
	}
	b := it.box
	cs := b.Style
	if cs == nil || !visible(b) || cs.ScrollbarWidth == css.ScrollbarWidthNone || t.vp.OverlayScrollbars {
		return 0
	}
	pad, _ := paddingBoxClip(b)
	cw, ch := b.clientSize()
	sw, sh := math.Max(b.scrollW(), cw), math.Max(b.scrollH(), ch)
	showY := b.sbW() > 0 || cs.OverflowY == css.OverflowScroll || (cs.OverflowY == css.OverflowAuto && sh > ch+0.5)
	showX := b.sbH() > 0 || cs.OverflowX == css.OverflowScroll || (cs.OverflowX == css.OverflowAuto && sw > cw+0.5)
	vw := math.Max(b.sbW(), scrollbarW)
	hh := math.Max(b.sbH(), scrollbarW)
	if sp := b.customSB(); sp != nil {
		if sp.v > vw {
			vw = sp.v
		}
		if sp.h > hh {
			hh = sp.h
		}
	}
	if showY {
		out[n] = geom.Rect{Min: geom.Pt(pad.Max.X-vw-1, pad.Min.Y), Max: geom.Pt(pad.Max.X+1, pad.Max.Y)}
		n++
	}
	if showX {
		out[n] = geom.Rect{Min: geom.Pt(pad.Min.X, pad.Max.Y-hh-1), Max: geom.Pt(pad.Max.X, pad.Max.Y+1)}
		n++
	}
	return n
}

func (t *Tree) excludedBoxes(nodes map[*dom.Node]bool) map[*Box]bool {
	out := make(map[*Box]bool, len(nodes)*2)
	limit := len(nodes) * 1024
	if limit < 4096 {
		limit = 4096
	}
	if limit > 32768 {
		limit = 32768
	}
	for n := range nodes {
		if b := t.boxOf[n]; b != nil {
			collectSubtreeBoxesInto(b, out, limit)
		}
	}
	return out
}

func collectSubtreeBoxes(root *Box) map[*Box]bool {
	out := make(map[*Box]bool, 4)
	collectSubtreeBoxesInto(root, out, 4096)
	return out
}

func collectSubtreeBoxesInto(root *Box, out map[*Box]bool, limit int) {
	stack := []*Box{root}
	for len(stack) > 0 && len(out) < limit {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if out[b] {
			continue
		}
		out[b] = true
		if m := b.marker(); m != nil {
			stack = append(stack, m)
		}
		for _, k := range b.Kids {
			stack = append(stack, k)
		}
	}
}

func subtreeEligible(root *Box) bool {
	stack := []*Box{root}
	count := 0
	for len(stack) > 0 {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		count++
		if count > 1024 {
			return false
		}
		if b.repl != nil {
			switch b.repl.kind {
			case replIframe, replEmbed, replVideo, replCanvas:
				return false
			}
		}
		if b != root && b.Style != nil {
			cs := b.Style
			if cs.Position == css.PositionFixed || cs.Position == css.PositionSticky ||
				len(cs.Filter) > 0 || len(cs.BackdropFilter) > 0 || cs.MixBlendMode != css.BlendModeNormal {
				return false
			}
		}
		if m := b.marker(); m != nil {
			stack = append(stack, m)
		}
		for _, k := range b.Kids {
			stack = append(stack, k)
		}
	}
	return true
}

// spatialRelative returns the matrix of sp relative to ancestor spatial
// node stop (Identity when sp == stop or sp is nil). Never inverts stop,
// so singular transforms on stop (such as scale(0)) are handled safely.
// Reports ok=false when stop != nil is not an ancestor of sp.
func spatialRelative(sp, stop *spatial) (geom.Matrix, bool) {
	if sp == nil || sp == stop {
		return geom.Identity, true
	}
	var chain []*spatial
	reached := false
	for s := sp; s != nil; s = s.parent {
		if s == stop {
			reached = true
			break
		}
		chain = append(chain, s)
		if len(chain) > 256 {
			return geom.Identity, false
		}
	}
	if stop != nil && !reached {
		return geom.Identity, false
	}
	m := geom.Identity
	for i := len(chain) - 1; i >= 0; i-- {
		s := chain[i]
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
		m = m.Mul(local)
	}
	return m, true
}

func finiteMatrix(m geom.Matrix) bool {
	return finite(m.A) && finite(m.B) && finite(m.C) && finite(m.D) && finite(m.E) && finite(m.F)
}

func rectIntersect(a, b geom.Rect) geom.Rect {
	r := geom.Rect{
		Min: geom.Pt(math.Max(a.Min.X, b.Min.X), math.Max(a.Min.Y, b.Min.Y)),
		Max: geom.Pt(math.Min(a.Max.X, b.Max.X), math.Min(a.Max.Y, b.Max.Y)),
	}
	if r.Min.X >= r.Max.X || r.Min.Y >= r.Max.Y {
		return geom.Rect{}
	}
	return r
}
