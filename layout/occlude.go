package layout

import (
	"image"
	"math"
	"sync/atomic"

	"browser/dom"
	"browser/internal/geom"
)

// Video occlusion.
//
// A playing <video> repaints its rect on every frame. On YouTube-like
// pages the player sits on a blurred copy of the thumbnail and its own
// black background, and is clipped to rounded corners, so a frame used to
// redraw the blur, fill the background and composite the frame through a
// rounded coverage mask: three full-area passes for pixels the frame
// covers anyway.
//
// When the canvas clip of a paint lies where the video's opaque frame
// covers it, paintLayer paints that part with every item before the
// video skipped (they are hidden under it), and rounded clips whose
// corners do not reach into the part are applied as rectangles (no
// mask). The rest of the clip (the rows near rounded corners, the
// margins around the video) is painted as usual in up to four passes. Only plain cases qualify: an axis-aligned video
// with an opaque current frame (MediaFrameOpaquer), no rounded corners
// of its own, no clip-path, and no effect group around it that changes
// pixels (opacity, filters, blend modes, masks, backdrop filters).

// MediaFrameOpaquer is optionally implemented by a MediaProvider: whether
// n currently paints an opaque frame over its whole object-fit rectangle
// (a decoded frame, not a poster or nothing).
type MediaFrameOpaquer interface {
	MediaFrameOpaque(n *dom.Node) bool
}

// CanvasOpaquer is optionally implemented by a resource.Provider:
// whether canvas element n currently paints an opaque bitmap over its
// whole object-fit rectangle, along with its pixel dimensions, without
// triggering a GPU readback.
type CanvasOpaquer interface {
	CanvasOpaque(n *dom.Node) (opaque bool, w, h int)
}

// occlusionMinRows: a covered part lower than this is not worth the
// extra passes.
const occlusionMinRows = 32

// occludedPaints counts paintOccluded calls (tests).
var occludedPaints atomic.Int64

// occlusion is the plan of an occluded paint: items before idx are
// hidden inside interior, except the pushes of encl (effect groups
// around the video, which do not change its pixels).
type occlusion struct {
	idx      int
	interior geom.Rect   // device pixels, whole numbers
	rest     []geom.Rect // the rest of the canvas clip, painted as usual
	encl     map[int]bool
}

// planOcclusion looks for an opaque video or canvas covering the canvas
// clip among items (the items of one paintLayer call; vp/want as there).
func (p *painter) planOcclusion(items []ditem, vp []bool, want bool) (occlusion, bool) {
	if p.c.VectorSink() != nil {
		return occlusion{}, false
	}
	mp, hasVideo := p.t.res.(MediaFrameOpaquer)
	cp, hasCanvas := p.t.res.(CanvasOpaquer)
	if !hasVideo && !hasCanvas {
		return occlusion{}, false
	}
	cb := p.c.ClipBounds()
	if cb.W() < 1 || cb.H() < occlusionMinRows {
		return occlusion{}, false
	}
	// the open pushes at each candidate (effect groups around it)
	var stack []int
	best := -1
	var bestEncl []int
	var bestCov geom.Rect
	for i := range items {
		it := &items[i]
		if vp != nil && vp[i] != want {
			continue
		}
		switch it.kind {
		case dPush:
			stack = append(stack, i)
			continue
		case dPop:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		case dReplaced:
		default:
			continue
		}
		b := it.box
		if b == nil || b.repl == nil || b.Node == nil || !visible(b) {
			continue
		}
		var cov geom.Rect
		var ok bool
		switch b.repl.kind {
		case replVideo:
			if !hasVideo || b.repl.vidW <= 0 || b.repl.vidH <= 0 {
				continue
			}
			cov, ok = p.replacedCover(it, cb, b.repl.vidW, b.repl.vidH)
			if !ok || !mp.MediaFrameOpaque(b.Node) {
				continue
			}
		case replCanvas:
			if !hasCanvas {
				continue
			}
			opaque, cw, ch := cp.CanvasOpaque(b.Node)
			if !opaque || cw <= 0 || ch <= 0 {
				continue
			}
			cov, ok = p.replacedCover(it, cb, float64(cw), float64(ch))
			if !ok {
				continue
			}
		default:
			continue
		}
		clean := true
		for _, k := range stack {
			e := &items[k]
			if e.opacity < 1 || len(e.filters) > 0 || e.mask || e.blend != 0 || itemBackdrop(e) {
				clean = false
				break
			}
		}
		if !clean {
			continue
		}
		best, bestCov = i, cov
		bestEncl = append(bestEncl[:0], stack...)
	}
	if best < 0 {
		return occlusion{}, false
	}
	o := occlusion{idx: best, encl: map[int]bool{}}
	for _, k := range bestEncl {
		o.encl[k] = true
	}
	in := bestCov
	o.interior = in
	add := func(r geom.Rect) {
		if r.W() > 0 && r.H() > 0 {
			o.rest = append(o.rest, r)
		}
	}
	add(geom.Rect{Min: cb.Min, Max: geom.Pt(cb.Max.X, in.Min.Y)})                      // above
	add(geom.Rect{Min: geom.Pt(cb.Min.X, in.Max.Y), Max: cb.Max})                      // below
	add(geom.Rect{Min: geom.Pt(cb.Min.X, in.Min.Y), Max: geom.Pt(in.Min.X, in.Max.Y)}) // left
	add(geom.Rect{Min: geom.Pt(in.Max.X, in.Min.Y), Max: geom.Pt(cb.Max.X, in.Max.Y)}) // right
	return o, true
}

// replacedCover returns the part of cb (device pixels, whole numbers)
// where the frame (natW x natH) of replaced item it covers every pixel:
// inside its object-fit rectangle, its content box and its clip chain,
// in the rows away from the rounded corners of the clips.
func (p *painter) replacedCover(it *ditem, cb geom.Rect, natW, natH float64) (geom.Rect, bool) {
	b := it.box
	cs := b.Style
	m := p.world(it.sp)
	if !axisAligned(m) {
		return geom.Rect{}, false
	}
	g := makeGeom(cs, borderRect(b), b.border, b.padding)
	if !g.rContent.IsZero() {
		return geom.Rect{}, false
	}
	fr := objectRect(cs, g.content, natW, natH).Intersect(g.content)
	cov := m.TransformRect(fr)
	y0, y1 := cov.Min.Y, cov.Max.Y
	for c, n := it.clip, 0; c != nil; c, n = c.parent, n+1 {
		if c.path != nil || n > 256 {
			return geom.Rect{}, false
		}
		mc := p.world(c.sp)
		if !axisAligned(mc) {
			return geom.Rect{}, false
		}
		r := mc.TransformRect(c.rect)
		cov = cov.Intersect(r)
		if !c.radii.IsZero() {
			top := math.Max(c.radii[0].Y, c.radii[1].Y) * mc.D
			bot := math.Max(c.radii[2].Y, c.radii[3].Y) * mc.D
			y0 = math.Max(y0, r.Min.Y+top)
			y1 = math.Min(y1, r.Max.Y-bot)
		}
	}
	// whole covered pixels only, one more in from a fractional edge (the
	// frame drawn there is filtered across it)
	in := func(v float64, up bool) float64 {
		if up {
			if c := math.Ceil(v); c != v {
				return c + 1
			}
			return v
		}
		if f := math.Floor(v); f != v {
			return f - 1
		}
		return v
	}
	x0, x1 := in(cov.Min.X, true), in(cov.Max.X, false)
	y0, y1 = in(math.Max(y0, cov.Min.Y), true), in(math.Min(y1, cov.Max.Y), false)
	r := geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x1, y1)}.Intersect(cb)
	if !(r.H() >= occlusionMinRows && r.W() >= occlusionMinRows) {
		return geom.Rect{}, false
	}
	return r, true
}

func axisAligned(m geom.Matrix) bool {
	return m.B == 0 && m.C == 0 && m.A > 0 && m.D > 0 && !math.IsInf(m.A, 0) && !math.IsInf(m.D, 0)
}

// paintOccluded paints items in the passes of o: the covered interior
// without the hidden items, then the other rows as usual.
func (p *painter) paintOccluded(items []ditem, vp []bool, want bool, o occlusion) {
	occludedPaints.Add(1)
	p.isoMemo = map[int]*image.RGBA{} // each pass would filter the same groups again
	defer func() { p.isoMemo = nil }()
	c := p.c
	pass := func(r geom.Rect, occ *occlusion) {
		c.Save()
		m := c.Transform()
		c.SetTransform(geom.Identity)
		c.ClipRect(r)
		c.SetTransform(m)
		p.paintItems(items, vp, want, occ)
		c.Restore()
	}
	pass(o.interior, &o)
	for _, r := range o.rest {
		pass(r, nil)
	}
}

// roundedClipRects enables roundedClipIsRect (tests turn it off).
var roundedClipRects = true

// roundedClipIsRect reports whether rounded clip node cn, under device
// matrix m, cuts nothing inside the current canvas clip but its straight
// edges: the clip box lies in rows (or columns) its corners do not reach,
// where ClipRect gives the same pixels without a coverage mask.
func (p *painter) roundedClipIsRect(cn *clipNode, m geom.Matrix) bool {
	if !roundedClipRects || !axisAligned(m) {
		return false
	}
	cb := p.c.ClipBounds()
	r := m.TransformRect(cn.rect)
	rd := cn.radii
	top := math.Max(rd[0].Y, rd[1].Y) * m.D
	bot := math.Max(rd[2].Y, rd[3].Y) * m.D
	left := math.Max(rd[0].X, rd[3].X) * m.A
	right := math.Max(rd[1].X, rd[2].X) * m.A
	return cb.Min.Y >= r.Min.Y+top && cb.Max.Y <= r.Max.Y-bot ||
		cb.Min.X >= r.Min.X+left && cb.Max.X <= r.Max.X-right
}
