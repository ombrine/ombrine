package layout

import (
	"container/list"
	"image"
	"math"
	"sync"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
)

// Blurred box-shadow mask cache.
//
// An outer box-shadow is a blurred rounded rectangle. Rasterizing and
// blurring its mask is the most expensive part of painting a large shadowed
// box, and frames repaint the same shadow over and over (a fixed panel around
// a scroller is repainted on every scroll frame; tile bands paint the same
// shadow once per band with a different clip). The mask depends only on the
// device-space size of the rectangle, its sub-pixel offset, the device radii
// and the device blur deviation, so it is cached per document under those
// values and painted at any integer device offset with FillMask.
//
// The cached mask covers the whole shadow (not the current clip), so it is
// the same whatever the clip: inside the clip, the uncached path reads only
// mask pixels within the blur reach (< pad) of the clip, which it rasterizes
// too. Masks are immutable once cached (deferred raster replays read them
// later, possibly after eviction, which only drops the cache's reference).
// Only axis-aligned transforms with positive scales use the cache; anything
// else, and masks over shadowMaskMaxPx, take the uncached path.

var (
	// useShadowCache turns the cache off (tests compare both paths).
	useShadowCache = true
	// shadowMaskMaxPx bounds one cached mask (device pixels = bytes).
	shadowMaskMaxPx = 6 << 20
	// paintCacheBudget bounds the shadow masks and filtered layers cached
	// per document (bytes).
	paintCacheBudget = 32 << 20
)

// shadowKey identifies a blurred rounded-rectangle mask. All values are in
// device pixels, relative to the mask's top-left pixel.
type shadowKey struct {
	w, h   float64 // shadow rectangle size
	fx, fy float64 // rectangle origin inside the mask
	radii  gfx.CornerRadii
	sigma  float64 // blur deviation
}

type paintCacheEntry struct {
	key any
	val any
	n   int // bytes
}

// paintCacheT is a per-document LRU of paint results (shadow masks,
// filtered layers) bounded by paintCacheBudget. Values are immutable once
// stored. It also remembers shadow keys seen once whose mask would mostly
// lie outside the clip (a huge shadowed box painted through a small clip):
// those are cached on their second use only.
type paintCacheT struct {
	mu    sync.Mutex
	lru   list.List // of *paintCacheEntry, most recent first
	m     map[any]*list.Element
	bytes int
	seen  map[shadowKey]struct{}
}

type paintCacheID struct{}

var noDocPaintCache paintCacheT // trees without a document

func paintCacheOf(d *dom.Document) *paintCacheT {
	if d == nil {
		return &noDocPaintCache
	}
	return d.Attached(paintCacheID{}, func() any { return &paintCacheT{} }).(*paintCacheT)
}

func (c *paintCacheT) get(k any) any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok {
		c.lru.MoveToFront(e)
		return e.Value.(*paintCacheEntry).val
	}
	return nil
}

// seenBefore reports whether k was noted before, noting it otherwise.
func (c *paintCacheT) seenBefore(k shadowKey) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.seen[k]; ok {
		delete(c.seen, k)
		return true
	}
	if c.seen == nil || len(c.seen) >= 256 {
		c.seen = map[shadowKey]struct{}{}
	}
	c.seen[k] = struct{}{}
	return false
}

// put stores v (n bytes) under k, evicting the least recently used
// entries over the budget. Values over half the budget are not stored.
func (c *paintCacheT) put(k, v any, n int) {
	if n > paintCacheBudget/2 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[any]*list.Element{}
	}
	if _, ok := c.m[k]; ok {
		return
	}
	for c.bytes+n > paintCacheBudget && c.lru.Len() > 0 {
		e := c.lru.Back()
		old := c.lru.Remove(e).(*paintCacheEntry)
		delete(c.m, old.key)
		c.bytes -= old.n
	}
	c.m[k] = c.lru.PushFront(&paintCacheEntry{key: k, val: v, n: n})
	c.bytes += n
}

// blurredRRect fills the rounded rectangle r (user space) blurred by sigma
// (CSS px) with col, through the shadow mask cache when it can.
func (p *painter) blurredRRect(r geom.Rect, radii gfx.CornerRadii, sigma float64, col css.Color) {
	if sigma > 0.01 && useShadowCache && p.cachedShadow(r, radii, sigma, col) {
		return
	}
	p.blurredFill(roundRectPath(r, radii), gfx.NonZero, sigma, col)
}

// cachedShadow paints blurredFill's result for a rounded rectangle from the
// cache. It returns false when the caller must take the uncached path.
func (p *painter) cachedShadow(r geom.Rect, radii gfx.CornerRadii, sigma float64, col css.Color) bool {
	m := p.c.Transform()
	if m.B != 0 || m.C != 0 || !(m.A > 0) || !(m.D > 0) {
		return false
	}
	ds := sigma * p.deviceScale()
	if !(ds < 1e4) {
		return false
	}
	pad := int(math.Ceil(ds*3)) + 2
	dr := m.TransformRect(r)
	if !finiteIn(dr.Min.X, 1e7) || !finiteIn(dr.Min.Y, 1e7) || !finiteIn(dr.Max.X, 1e7) || !finiteIn(dr.Max.Y, 1e7) {
		return false
	}
	ox, oy := int(math.Floor(dr.Min.X))-pad, int(math.Floor(dr.Min.Y))-pad
	full := image.Rect(ox, oy, int(math.Ceil(dr.Max.X))+pad, int(math.Ceil(dr.Max.Y))+pad)
	area := full.Dx() * full.Dy()
	if full.Empty() || area > shadowMaskMaxPx {
		return false
	}
	cb := p.c.ClipBounds()
	clipI := image.Rect(int(math.Floor(cb.Min.X)), int(math.Floor(cb.Min.Y)), int(math.Ceil(cb.Max.X)), int(math.Ceil(cb.Max.Y)))
	vis := clipI.Inset(-pad).Intersect(full)
	if vis.Empty() {
		return true // the uncached path paints nothing either
	}
	k := shadowKey{w: dr.W(), h: dr.H(), fx: dr.Min.X - float64(ox), fy: dr.Min.Y - float64(oy), sigma: ds}
	for i, c := range radii {
		k.radii[i] = geom.Pt(c.X*m.A, c.Y*m.D)
		if !finiteIn(k.radii[i].X, 1e7) || !finiteIn(k.radii[i].Y, 1e7) {
			return false
		}
	}
	sc := paintCacheOf(p.t.doc)
	mask, _ := sc.get(k).(*image.Alpha)
	if mask == nil {
		// Mostly clipped away: blur only the visible part unless the same
		// shadow comes back.
		if vis.Dx()*vis.Dy()*4 < area && !sc.seenBefore(k) {
			return false
		}
		mask = shadowMask(k, full.Dx(), full.Dy())
		sc.put(k, mask, len(mask.Pix))
	}
	p.c.FillMask(mask, ox, oy, solid(col))
	return true
}

// shadowMask rasterizes and blurs the mask of k (w × h device pixels, at the
// origin).
func shadowMask(k shadowKey, w, h int) *image.Alpha {
	path := roundRectPath(geom.RectXYWH(k.fx, k.fy, k.w, k.h), k.radii)
	mask := gfx.RasterizeMask(path, geom.Identity, gfx.NonZero, image.Rect(0, 0, w, h))
	gfx.BlurAlpha(mask, k.sigma)
	return mask
}

func finiteIn(v, lim float64) bool { return v >= -lim && v <= lim }
