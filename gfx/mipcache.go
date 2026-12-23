package gfx

import "image"

// MipCache keeps the box-filtered reductions that DrawImage builds for
// large smoothed downscales, so that drawing the same image at the same
// scale again (every repaint of a scrolled page) does not reduce it from
// scratch. The canvas owner implements it (SetMipCache) and decides which
// images may be cached and how much memory the cache may hold: a key
// names its source by pointer and pixel buffer, so only sources whose
// pixels are never changed in place may be cached.
type MipCache interface {
	// LoadMip returns the cached reduction for key. cacheable reports
	// whether key's source may be cached at all; when it is false the
	// canvas reduces only the part it needs, as without a cache.
	LoadMip(key MipKey) (m *Mip, cacheable bool)
	// StoreMip offers a reduction of a cacheable source; the cache may
	// keep it or not.
	StoreMip(key MipKey, m *Mip)
}

// MipKey identifies a reduction: region Rect of the source image, reduced
// by 2^Level per axis (limited so that it stays at least one pixel).
type MipKey struct {
	Src   *image.RGBA
	Pix   *uint8 // &Src.Pix[0] when the reduction was made
	Rect  image.Rectangle
	Level int
}

// Mip is a cached reduction. It is read-only.
type Mip struct {
	img *image.RGBA
	k   mipInfo
}

// Bytes returns the memory held by m.
func (m *Mip) Bytes() int64 {
	if m == nil || m.img == nil {
		return 0
	}
	return int64(len(m.img.Pix))
}

// SetMipCache installs a reduction cache (nil removes it).
func (c *Canvas) SetMipCache(mc MipCache) { c.mips = mc }

// cachedMip returns the reduction of sr of img by 2^level from the
// canvas' cache, computing and offering it on a miss. ok is false when
// there is no cache, img may not be cached, or the work was interrupted.
func (c *Canvas) cachedMip(img *image.RGBA, sr image.Rectangle, level int) (small *image.RGBA, k mipInfo, ok bool) {
	if c.mips == nil || len(img.Pix) == 0 || img.Stride <= 0 {
		return nil, mipInfo{}, false
	}
	key := MipKey{Src: img, Pix: &img.Pix[0], Rect: sr, Level: level}
	m, cacheable := c.mips.LoadMip(key)
	if !cacheable {
		return nil, mipInfo{}, false
	}
	if m == nil || m.img == nil {
		small, k := downsample(img, sr, level, c.shouldStop)
		if c.stopping {
			return nil, mipInfo{}, false
		}
		m = &Mip{img: small, k: k}
		c.mips.StoreMip(key, m)
	}
	// a fresh header: callers adjust Rect
	cp := *m.img
	return &cp, m.k, true
}
