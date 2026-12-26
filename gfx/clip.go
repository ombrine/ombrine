package gfx

import (
	"image"
	"math"
	"slices"
	"sync"

	"browser/internal/geom"
)

// Clipping.
//
// A clip is an immutable clipRegion: a device rectangle plus, optionally,
// per-pixel coverage stored either densely (mask, any shape) or as bands
// of rows that share one coverage row (segs: rectangles with fractional
// edges and their intersections, which costs O(width) instead of
// O(area)).
//
// Painters such as layout re-apply the same clip chain for every run of
// display items, so the result of each clip operation is cached per
// canvas, keyed by the clip it starts from and its arguments (path
// content, transform, fill rule). Re-applying a chain is then a few map
// lookups, and the clip of every step keeps its identity, so the next
// step hits the cache too. The cache is bounded (clipCacheEntries,
// clipCacheBytes, clipCacheMaxEntry: canvas elements keep their Canvas
// for their lifetime) and cleared when full.

// clipRegion is an immutable clip: pixels outside r are clipped. Within r
// the coverage comes from mask (dense: pixel (x, y) at
// (y-r.Min.Y)*stride + x-r.Min.X), or from segs; with neither, r is fully
// covered.
type clipRegion struct {
	r      image.Rectangle
	mask   []uint8
	stride int
	segs   []clipSeg
	lazy   *lazyMask // coverage rasterized on demand (lazyclip.go)
}

// clipSeg is a band of rows of a clipRegion sharing one coverage row. The
// band ends at row y1 (exclusive) and starts where the previous band
// ends (r.Min.Y for the first); cov[i] is the coverage of column
// r.Min.X+i.
type clipSeg struct {
	y1  int
	cov []uint8
}

// masked reports whether the clip has per-pixel coverage.
func (cr *clipRegion) masked() bool {
	return cr != nil && (cr.mask != nil || cr.segs != nil || cr.lazy != nil)
}

// row returns the coverage of pixels [x0, x0+n) of row y (inside r), or
// nil when the clip has no per-pixel coverage.
func (cr *clipRegion) row(y, x0, n int) []uint8 {
	if cr == nil {
		return nil
	}
	if cr.mask != nil {
		off := (y-cr.r.Min.Y)*cr.stride + (x0 - cr.r.Min.X)
		return cr.mask[off : off+n]
	}
	if cr.lazy != nil {
		return cr.lazy.row(y, x0, n)
	}
	if cr.segs == nil {
		return nil
	}
	off := x0 - cr.r.Min.X
	return cr.seg(y).cov[off : off+n]
}

// seg returns the band containing row y.
func (cr *clipRegion) seg(y int) *clipSeg {
	s := cr.segs
	lo, hi := 0, len(s)-1
	for lo < hi {
		m := (lo + hi) / 2
		if s[m].y1 > y {
			hi = m
		} else {
			lo = m + 1
		}
	}
	return &s[lo]
}

// bytes estimates the memory held by the clip's coverage.
func (cr *clipRegion) bytes() int {
	n := 64 + len(cr.mask)
	if cr.lazy != nil {
		n += cr.lazy.bytes()
	}
	for _, s := range cr.segs {
		n += 32 + len(s.cov)
	}
	return n
}

// crop returns the clip restricted to nb (a non-empty subrectangle of
// cr.r), sharing cr's coverage.
func (cr *clipRegion) crop(nb image.Rectangle) *clipRegion {
	out := &clipRegion{r: nb}
	switch {
	case cr.lazy != nil:
		out.lazy = cr.lazy // addressed in absolute coordinates
	case cr.mask != nil:
		out.mask = cr.mask[(nb.Min.Y-cr.r.Min.Y)*cr.stride+(nb.Min.X-cr.r.Min.X):]
		out.stride = cr.stride
	case cr.segs != nil:
		off := nb.Min.X - cr.r.Min.X
		y0 := cr.r.Min.Y
		for _, s := range cr.segs {
			if s.y1 > nb.Min.Y && y0 < nb.Max.Y {
				out.segs = append(out.segs, clipSeg{y1: min(s.y1, nb.Max.Y), cov: s.cov[off:]})
			}
			y0 = s.y1
		}
	}
	return out
}

var emptyClip = &clipRegion{}

// ---- clip cache ----

const (
	clipCacheEntries  = 512
	clipCacheBytes    = 8 << 20
	clipCacheMaxEntry = 2 << 20 // larger clips are recomputed
)

const (
	clipKindRect   = iota + 1 // pixel-aligned ClipRect
	clipKindRectAA            // ClipRect with fractional edges
	clipKindPath              // ClipPath
)

// clipKey identifies a clip operation. A clip without per-pixel coverage
// is identified by its bounds (box), a masked one by identity as well.
type clipKey struct {
	box  image.Rectangle // clipBox() before the operation
	old  *clipRegion     // the clip before the operation when masked
	kind uint8
	rule FillRule
	m    geom.Matrix
	r    geom.Rect // rect kinds
	ir   image.Rectangle
	h    uint64 // path kind: hash of the path
}

type clipEntry struct {
	res   *clipRegion
	verbs []Verb       // path kind: the path, to rule out hash collisions
	pts   []geom.Point //
}

type clipCache struct {
	m     map[clipKey]*clipEntry
	bytes int
}

// ClipCache caches clip regions (including lazy path clip masks) across
// canvases, e.g. across tile-band repaints of the same document. It is safe
// for concurrent use.
type ClipCache struct {
	mu sync.Mutex
	c  clipCache
}

// NewClipCache returns an empty clip cache for Canvas.SetClipCache.
func NewClipCache() *ClipCache { return &ClipCache{} }

// Reset drops all cached clip regions.
func (cc *ClipCache) Reset() {
	cc.mu.Lock()
	cc.c = clipCache{}
	cc.mu.Unlock()
}

func (c *Canvas) clipCacheGet(k clipKey, p *Path) *clipRegion {
	if sc := c.sharedClips; sc != nil {
		sc.mu.Lock()
		res := sc.c.get(k, p)
		sc.mu.Unlock()
		return res
	}
	return c.clips.get(k, p)
}

func (c *Canvas) clipCachePut(k clipKey, p *Path, res *clipRegion) {
	if sc := c.sharedClips; sc != nil {
		sc.mu.Lock()
		sc.c.put(k, p, res)
		sc.mu.Unlock()
		return
	}
	c.clips.put(k, p, res)
}

func (c *Canvas) clipKey(kind uint8) clipKey {
	k := clipKey{box: c.clipBox(), kind: kind}
	if c.st.clip.masked() {
		k.old = c.st.clip
	}
	return k
}

func (cc *clipCache) get(k clipKey, p *Path) *clipRegion {
	e := cc.m[k]
	if e == nil {
		return nil
	}
	if p != nil && !samePath(e, p) {
		return nil
	}
	return e.res
}

func (cc *clipCache) put(k clipKey, p *Path, res *clipRegion) {
	n := res.bytes()
	if p != nil {
		n += len(p.verbs) + 16*len(p.pts)
	}
	if n > clipCacheMaxEntry {
		return
	}
	if cc.m == nil || len(cc.m) >= clipCacheEntries || cc.bytes > clipCacheBytes {
		cc.m = make(map[clipKey]*clipEntry)
		cc.bytes = 0
	}
	e := &clipEntry{res: res}
	if p != nil {
		e.verbs = append([]Verb(nil), p.verbs...)
		e.pts = append([]geom.Point(nil), p.pts...)
	}
	cc.m[k] = e
	cc.bytes += n
}

func samePath(e *clipEntry, p *Path) bool {
	if len(e.verbs) != len(p.verbs) || len(e.pts) != len(p.pts) {
		return false
	}
	for i, v := range p.verbs {
		if e.verbs[i] != v {
			return false
		}
	}
	for i, q := range p.pts {
		if e.pts[i] != q {
			return false
		}
	}
	return true
}

func hashPath(p *Path) uint64 {
	h := uint64(14695981039346656037)
	mix := func(v uint64) {
		h ^= v
		h *= 1099511628211
	}
	for _, v := range p.verbs {
		mix(uint64(v))
	}
	for _, q := range p.pts {
		mix(math.Float64bits(q.X))
		mix(math.Float64bits(q.Y))
	}
	return h
}

// ---- clip operations ----

// ClipRect intersects the clip with a user-space rectangle. Pixel-aligned
// rectangles under axis-aligned transforms only shrink the clip bounds;
// other rectangles under axis-aligned transforms get row-band coverage
// (no per-pixel mask). Both give the same pixels as ClipPath.
func (c *Canvas) ClipRect(r geom.Rect) {
	if c.vec != nil {
		p := &Path{}
		p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
		c.vecClip(p, NonZero, true)
	}
	c.clipRect(r)
	c.recClip()
}

// recClip records the clip just computed (deferred mode).
func (c *Canvas) recClip() {
	if c.rec != nil {
		// the clip is already computed: the operation is idempotent, so
		// a recording rasterized by recReserve may start with it
		res := c.st.clip
		if c.recReserve(c.rec.clipBytes(res)) {
			c.rec.ops = append(c.rec.ops, recOp{fn: func(c *Canvas) { c.st.clip = res }})
		}
	}
}

func (c *Canvas) clipRect(r geom.Rect) {
	if c.clipRectFast(r, nil, NonZero) {
		return
	}
	p := &c.rectPath
	p.Reset()
	p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	c.clipPath(p, NonZero)
}

// clipRectFast clips to r without a mask over its area when the transform
// is axis-aligned: pixel-aligned edges intersect the clip rectangle,
// others go through clipRectAA. src, when not nil, is the rectangle as a
// path (ClipPath, filled with rule), rasterized as given. It reports
// false when the caller must clip to the path.
func (c *Canvas) clipRectFast(r geom.Rect, src *Path, rule FillRule) bool {
	m := c.st.ctm
	if m.B != 0 || m.C != 0 {
		return false
	}
	d := m.TransformRect(r)
	if isInt(d.Min.X) && isInt(d.Min.Y) && isInt(d.Max.X) && isInt(d.Max.Y) {
		ir := image.Rect(int(math.Round(clampCoord(d.Min.X))), int(math.Round(clampCoord(d.Min.Y))),
			int(math.Round(clampCoord(d.Max.X))), int(math.Round(clampCoord(d.Max.Y))))
		c.intersectClipRect(ir)
		return true
	}
	return c.clipRectAA(r, src, rule)
}

// maxClipRects bounds the rectangles of a clip path that clipRectAA
// takes (a repaint's dirty regions, SVG viewports); more go the generic
// way.
const maxClipRects = 64

// pathRects reports whether p is made of n (1..maxClipRects) axis-aligned
// rectangles, each as Path.Rect builds it (four corners in either winding
// order, optionally back to the first one, then closed; a trailing move is
// ignored), and returns their bounds.
func pathRects(p *Path) (bounds geom.Rect, n int) {
	v, q := p.verbs, p.pts
	if k := len(v); k > 0 && v[k-1] == VerbMoveTo {
		v, q = v[:k-1], q[:len(q)-1]
	}
	for len(v) > 0 {
		if n == maxClipRects || len(v) < 5 || len(q) < 4 || v[0] != VerbMoveTo || v[1] != VerbLineTo || v[2] != VerbLineTo || v[3] != VerbLineTo {
			return geom.Rect{}, 0
		}
		nv, nq := 5, 4
		if v[4] == VerbLineTo && len(v) >= 6 && len(q) >= 5 && q[4] == q[0] {
			nv, nq = 6, 5
		}
		if v[nv-1] != VerbClose {
			return geom.Rect{}, 0
		}
		a, b, c, d := q[0], q[1], q[2], q[3]
		across := a.Y == b.Y && b.X == c.X && c.Y == d.Y && d.X == a.X
		down := a.X == b.X && b.Y == c.Y && c.X == d.X && d.Y == a.Y
		if !across && !down || a.X == c.X || a.Y == c.Y {
			return geom.Rect{}, 0
		}
		r := geom.Rect{Min: geom.Pt(math.Min(a.X, c.X), math.Min(a.Y, c.Y)), Max: geom.Pt(math.Max(a.X, c.X), math.Max(a.Y, c.Y))}
		if n == 0 {
			bounds = r
		} else {
			bounds = bounds.Union(r)
		}
		n++
		v, q = v[nv:], q[nq:]
		if len(v) > 0 && v[0] != VerbMoveTo {
			return geom.Rect{}, 0
		}
	}
	return bounds, n
}

func isInt(v float64) bool { return math.Abs(v-math.Round(v)) < 1e-6 }

func (c *Canvas) intersectClipRect(ir image.Rectangle) {
	old := c.st.clip
	nb := c.clipBox().Intersect(ir)
	if !old.masked() {
		c.st.clip = &clipRegion{r: nb}
		return
	}
	k := c.clipKey(clipKindRect)
	k.ir = ir
	if res := c.clipCacheGet(k, nil); res != nil {
		c.st.clip = res
		return
	}
	res := emptyClip
	if !nb.Empty() {
		res = old.crop(nb)
	}
	c.clipCachePut(k, nil, res)
	c.st.clip = res
}

// clipRectAA clips to a rectangle with fractional device edges under an
// axis-aligned transform without rasterizing it over its whole area; src,
// when not nil, is the clip as a path of up to maxClipRects such
// rectangles (pathRects) filled with rule, and r their bounds.
//
// The rasterizer's coverage of a row depends only on the edges crossing
// it; for rectangles those are their vertical edges, and the exact
// signed-area accumulation gives every row they fully span the same
// coverage (their deposits depend on the row's vertical overlap, which is
// 1, and on the edges' x positions). So between two consecutive device y
// of the horizontal edges, the path is rasterized for one row of each
// kind (a partial row holding such a y, or the whole rows between), each
// in a one-row box with the same horizontal extent as the full box
// (pixel-identical to rasterizing the whole box), and the rows are
// shared by bands. It reports false when the generic path must be used
// (a dense mask clip, degenerate transforms).
func (c *Canvas) clipRectAA(r geom.Rect, src *Path, rule FillRule) bool {
	m := c.st.ctm
	old := c.st.clip
	if old != nil && (old.mask != nil || old.lazy != nil) || m.A == 0 || m.D == 0 ||
		!finite(m.A) || !finite(m.D) || !finite(m.E) || !finite(m.F) {
		return false
	}
	k := c.clipKey(clipKindRectAA)
	k.m, k.r, k.rule = m, r, rule
	p := src
	if p != nil {
		k.h = hashPath(p) // its corners may differ from r's in the last bit
	}
	if res := c.clipCacheGet(k, p); res != nil {
		c.st.clip = res
		return true
	}
	if p == nil {
		p = &c.rectPath
		p.Reset()
		p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	}
	if p.Empty() {
		return false
	}
	box := c.clipBox()
	pb, ok := pathDeviceBounds(p, m)
	if !ok {
		return false
	}
	box = box.Intersect(pb)
	if box.Empty() {
		c.st.clip = emptyClip
		return true
	}
	// device y of the horizontal edges: the rows between two of them
	// have the same coverage
	ys := make([]float64, 0, len(p.pts))
	for _, q := range p.pts {
		ys = append(ys, m.Apply(q).Y)
	}
	slices.Sort(ys)
	ys = slices.Compact(ys)
	w := box.Dx()
	type band struct {
		y0, y1 int
		cov    []uint8 // nil: no coverage
	}
	bands := make([]band, 0, 2*len(ys)+1)
	var zero []uint8
	for y, i := box.Min.Y, 0; y < box.Max.Y; {
		fy := float64(y)
		for i < len(ys) && ys[i] <= fy {
			i++
		}
		next := box.Max.Y
		if i < len(ys) {
			next = max(y+1, int(math.Min(float64(box.Max.Y), math.Floor(ys[i]))))
		}
		b := band{y0: y, y1: next}
		if fy+1 > ys[0] && fy < ys[len(ys)-1] {
			cov := make([]uint8, w)
			hit := false
			c.ras.rasterizePath(p, m, rule, image.Rect(box.Min.X, y, box.Max.X, y+1), func(_, x int, cv []uint8) {
				copy(cov[x-box.Min.X:], cv)
				hit = true
			})
			if hit && slices.ContainsFunc(cov, func(v uint8) bool { return v != 0 }) {
				b.cov = cov
			}
		}
		if len(bands) == cap(bands) {
			return false // cannot happen: at most two bands per edge
		}
		bands = append(bands, b)
		y = next
	}
	if c.stopping {
		c.st.clip = emptyClip
		return true
	}
	// intersect with the previous clip's bands
	type piece struct {
		y0, y1 int
		cov    []uint8
	}
	var pieces []piece
	for _, b := range bands {
		if !old.masked() || b.cov == nil {
			pieces = append(pieces, piece{b.y0, b.y1, b.cov})
			continue
		}
		for y := b.y0; y < b.y1; {
			s := old.seg(y)
			e := min(s.y1, b.y1)
			om := old.row(y, box.Min.X, w)
			cov := make([]uint8, w)
			for i, v := range b.cov {
				cov[i] = mul255(uint32(v), uint32(om[i]))
			}
			pieces = append(pieces, piece{y, e, cov})
			y = e
		}
	}
	// shrink to the nonzero bounding box
	nb := image.Rectangle{}
	for _, pc := range pieces {
		if pc.cov == nil {
			continue
		}
		x0, x1 := -1, -1
		for i, v := range pc.cov {
			if v != 0 {
				if x0 < 0 {
					x0 = i
				}
				x1 = i + 1
			}
		}
		if x0 >= 0 {
			nb = nb.Union(image.Rect(box.Min.X+x0, pc.y0, box.Min.X+x1, pc.y1))
		}
	}
	res := emptyClip
	if !nb.Empty() {
		full := true
		for _, pc := range pieces {
			if pc.y1 <= nb.Min.Y || pc.y0 >= nb.Max.Y {
				continue
			}
			if pc.cov == nil {
				full = false
				break
			}
			for _, v := range pc.cov[nb.Min.X-box.Min.X : nb.Max.X-box.Min.X] {
				if v != 255 {
					full = false
					break
				}
			}
			if !full {
				break
			}
		}
		if full {
			res = &clipRegion{r: nb}
		} else {
			res = &clipRegion{r: nb}
			off := nb.Min.X - box.Min.X
			for _, pc := range pieces {
				if pc.y1 <= nb.Min.Y || pc.y0 >= nb.Max.Y {
					continue
				}
				cov := pc.cov
				if cov == nil {
					if zero == nil {
						zero = make([]uint8, w)
					}
					cov = zero
				}
				res.segs = append(res.segs, clipSeg{y1: min(pc.y1, nb.Max.Y), cov: cov[off:]})
			}
		}
	}
	c.clipCachePut(k, src, res)
	c.st.clip = res
	return true
}

// ClipPath intersects the clip with p (in user space) filled with rule,
// using an anti-aliased coverage mask.
func (c *Canvas) ClipPath(p *Path, rule FillRule) {
	c.vecClip(p, rule, false)
	c.clipPath(p, rule)
	c.recClip()
}

func (c *Canvas) clipPath(p *Path, rule FillRule) {
	if p != &c.rectPath {
		// rectangles (SVG viewports, a repaint's dirty regions): no mask
		// over their area when the transform keeps them axis-aligned
		if r, n := pathRects(p); n == 1 && c.clipRectFast(r, p, rule) ||
			n > 1 && c.st.ctm.B == 0 && c.st.ctm.C == 0 && c.clipRectAA(r, p, rule) {
			return
		}
	}
	k := c.clipKey(clipKindPath)
	k.m, k.rule = c.st.ctm, rule
	if !p.Empty() {
		k.h = hashPath(p)
		if res := c.clipCacheGet(k, p); res != nil {
			c.st.clip = res
			return
		}
	}
	box := c.clipBox()
	pb, ok := pathDeviceBounds(p, c.st.ctm)
	if ok {
		box = box.Intersect(pb)
	} else {
		box = image.Rectangle{}
	}
	if box.Empty() {
		c.st.clip = emptyClip
		return
	}
	w := box.Dx()
	n := w * box.Dy()
	if n >= lazyMinArea && c.intr == nil {
		// large: rasterize the rows drawing uses, when it uses them
		// (unless the edges would cost more than the mask: eager below)
		if lm, eager := newLazyMask(p, c.st.ctm, rule, box, c.st.clip); !eager {
			res := emptyClip
			if lm != nil {
				res = &clipRegion{r: lm.box, lazy: lm}
			}
			c.clipCachePut(k, p, res)
			c.st.clip = res
			return
		}
	}
	if cap(c.clipBuf) < n {
		c.clipBuf = make([]uint8, n)
	}
	mask := c.clipBuf[:n]
	clear(mask)
	old := c.st.clip
	c.ras.rasterizePath(p, c.st.ctm, rule, box, func(y, x int, cov []uint8) {
		row := mask[(y-box.Min.Y)*w+(x-box.Min.X):]
		copy(row, cov)
		if old.masked() {
			om := old.row(y, x, len(cov))
			for i := range cov {
				row[i] = mul255(uint32(row[i]), uint32(om[i]))
			}
		}
	})
	if c.stopping {
		// interrupted: an empty clip keeps the state consistent and makes
		// the rest of the (dying) script's drawing cheap
		c.st.clip = emptyClip
		return
	}
	// shrink to the nonzero bounding box
	nb := image.Rectangle{}
	for y := 0; y < box.Dy(); y++ {
		row := mask[y*w : y*w+w]
		for x, v := range row {
			if v != 0 {
				nb = nb.Union(image.Rect(x, y, x+1, y+1))
				break
			}
		}
		for x := w - 1; x >= 0; x-- {
			if row[x] != 0 {
				nb = nb.Union(image.Rect(x, y, x+1, y+1))
				break
			}
		}
	}
	res := emptyClip
	if !nb.Empty() {
		full := true
		for y := nb.Min.Y; y < nb.Max.Y && full; y++ {
			for _, v := range mask[y*w+nb.Min.X : y*w+nb.Max.X] {
				if v != 255 {
					full = false
					break
				}
			}
		}
		nr := nb.Add(box.Min)
		if full {
			res = &clipRegion{r: nr}
		} else {
			nm := make([]uint8, nb.Dx()*nb.Dy())
			for y := nb.Min.Y; y < nb.Max.Y; y++ {
				copy(nm[(y-nb.Min.Y)*nb.Dx():], mask[y*w+nb.Min.X:y*w+nb.Max.X])
			}
			res = &clipRegion{r: nr, mask: nm, stride: nb.Dx()}
		}
	}
	if len(mask) > clipBufKeep {
		c.clipBuf = nil // don't keep a huge scratch buffer alive
	}
	c.clipCachePut(k, p, res)
	c.st.clip = res
}

// clipBufKeep is the largest ClipPath scratch mask kept between calls.
const clipBufKeep = 1 << 20
