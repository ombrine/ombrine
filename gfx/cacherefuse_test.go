package gfx

import (
	"image"
	"math/rand"
	"sync/atomic"
	"testing"

	"browser/internal/geom"
)

// refusingCache answers "cacheable" but keeps nothing (a cache whose
// budget is exhausted), counting what the canvas offers it.
type refusingCache struct {
	mipStores, scaledStores atomic.Int64
}

func (c *refusingCache) LoadMip(MipKey) (*Mip, bool)          { return nil, true }
func (c *refusingCache) StoreMip(MipKey, *Mip)                { c.mipStores.Add(1) }
func (c *refusingCache) LoadScaled(ScaledKey) (*Scaled, bool) { return nil, true }
func (c *refusingCache) StoreScaled(ScaledKey, *Scaled)       { c.scaledStores.Add(1) }

// TestParallelFlushCacheRefusal: when the cache does not keep what the
// stripes of a parallel Flush offer, the other stripes must not compute
// the whole reduction or allocate the whole resampled entry again, one
// after the other (before: about two whole-image reductions per stripe).
func TestParallelFlushCacheRefusal(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	src := randPremulImage(rng, 2000, 1500)
	srcR := geom.RectXYWH(0, 0, 2000, 1500)
	draw := func(mc MipCache, workers int, dst geom.Rect) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 400, 300))
		c := NewCanvas(img)
		if mc != nil {
			c.SetMipCache(mc)
		}
		c.BeginParallel(workers)
		c.DrawImageFilter(src, srcR, dst, FilterBilinear)
		c.Flush()
		return img
	}
	// a large downscale: one reduction offered
	down := geom.RectXYWH(0, 0, 450, 340)
	rc := &refusingCache{}
	got := draw(rc, 8, down)
	if n := rc.mipStores.Load(); n > 1 {
		t.Errorf("downscale: %d whole reductions offered by the stripes of one Flush, want at most 1", n)
	}
	if want := draw(nil, 8, down); !samePixels(got, want) {
		t.Errorf("downscale: pixels differ from an uncached draw")
	}
	// a smooth upscale: one resampled entry offered
	up := geom.RectXYWH(0, 0, 4000, 3000)
	small := src.SubImage(image.Rect(0, 0, 100, 75)).(*image.RGBA)
	rc = &refusingCache{}
	img := image.NewRGBA(image.Rect(0, 0, 400, 300))
	c := NewCanvas(img)
	c.SetMipCache(rc)
	c.BeginParallel(8)
	c.DrawImageFilter(small, geom.RectXYWH(0, 0, 100, 75), up, FilterBilinear)
	c.Flush()
	if n := rc.scaledStores.Load(); n > 1 {
		t.Errorf("upscale: %d resampled entries offered by the stripes of one Flush, want at most 1", n)
	}
	ref := image.NewRGBA(image.Rect(0, 0, 400, 300))
	c = NewCanvas(ref)
	c.BeginParallel(8)
	c.DrawImageFilter(small, geom.RectXYWH(0, 0, 100, 75), up, FilterBilinear)
	c.Flush()
	if !samePixels(img, ref) {
		t.Errorf("upscale: pixels differ from an uncached draw")
	}
}

func samePixels(a, b *image.RGBA) bool {
	if a.Rect != b.Rect {
		return false
	}
	for i := range a.Pix {
		if a.Pix[i] != b.Pix[i] {
			return false
		}
	}
	return true
}
