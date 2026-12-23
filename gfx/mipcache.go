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

// Bytes returns the memory a reduction for k holds (what Mip.Bytes will
// report), so that a cache can decide before it is computed.
func (k MipKey) Bytes() int64 {
	w, h := k.Rect.Dx(), k.Rect.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	for l := 0; l < k.Level && (w > 1 || h > 1); l++ {
		w, h = (w+1)/2, (h+1)/2
	}
	return 4 * int64(w) * int64(h)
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
func (c *Canvas) SetMipCache(mc MipCache) { c.materialize(); c.mips = mc }

// MipCache returns the installed reduction cache (nil if none), for
// offscreen canvases that paint on behalf of this one.
func (c *Canvas) MipCache() MipCache { return c.mips }

// cachedMip returns the reduction of sr of img by 2^level from the
// canvas' cache, computing and offering it on a miss. ok is false when
// there is no cache, img may not be cached, or the work was interrupted.
func (c *Canvas) cachedMip(img *image.RGBA, sr image.Rectangle, level int) (small *image.RGBA, k mipInfo, ok bool) {
	if c.mips == nil || len(img.Pix) == 0 || img.Stride <= 0 {
		return nil, mipInfo{}, false
	}
	key := MipKey{Src: img, Pix: &img.Pix[0], Rect: sr, Level: level}
	var m *Mip
	var cacheable bool
	if sm, ok := c.mips.(*syncMips); ok {
		// stripes of a parallel Flush: one computes a missing
		// reduction, the others wait for it (instead of each reducing
		// the whole image)
		var owner bool
		m, cacheable, owner = sm.loadOrClaim(key)
		if owner {
			defer sm.release(key)
		}
	} else {
		m, cacheable = c.mips.LoadMip(key)
	}
	if !cacheable {
		return nil, mipInfo{}, false
	}
	if m == nil || m.img == nil {
		small, k := downsample(img, sr, level, c.shouldStop)
		if c.stopping {
			return nil, mipInfo{}, false
		}
		m = &Mip{img: small, k: k}
		if sm, ok := c.mips.(*syncMips); ok {
			sm.storeOwned(key, m)
		} else {
			c.mips.StoreMip(key, m)
		}
	}
	// a fresh header: callers adjust Rect
	cp := *m.img
	return &cp, m.k, true
}

// loadOrClaim returns the cached reduction for k, waiting while another
// stripe computes it. On a miss with no computation in flight, the caller
// becomes its owner (owner true): it must call release(k) when done,
// whether it stored a reduction or not.
func (s *syncMips) loadOrClaim(k MipKey) (m *Mip, cacheable, owner bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if s.refused[k] {
			// the cache did not keep it: reduce only the part needed
			return nil, false, false
		}
		m, cacheable = s.mc.LoadMip(k)
		if !cacheable || m != nil && m.img != nil {
			return m, cacheable, false
		}
		ch := s.flight[k]
		if ch == nil {
			if s.flight == nil {
				s.flight = map[MipKey]chan struct{}{}
			}
			s.flight[k] = make(chan struct{})
			return nil, true, true
		}
		s.mu.Unlock()
		<-ch
		s.mu.Lock()
	}
}

// storeOwned offers the owner's reduction for k to the cache and notes a
// refusal, so that the stripes waiting for k do not reduce the whole image
// again one after the other.
func (s *syncMips) storeOwned(k MipKey, m *Mip) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mc.StoreMip(k, m)
	if got, cacheable := s.mc.LoadMip(k); cacheable && got != m {
		s.refuse(k)
	}
}

// refuse records that the cache does not keep k in this Flush (s.mu held).
func (s *syncMips) refuse(k any) {
	if s.refused == nil {
		s.refused = map[any]bool{}
	}
	s.refused[k] = true
}

// release ends the owner's computation of k (loadOrClaim) and wakes the
// stripes waiting for it.
func (s *syncMips) release(k MipKey) {
	s.mu.Lock()
	ch := s.flight[k]
	delete(s.flight, k)
	s.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}
