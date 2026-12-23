package gfx

import (
	"image"
	"math/rand"
	"testing"

	"browser/internal/geom"
)

type mapMipCache struct {
	m             map[MipKey]*Mip
	loads, stores int
	refuse        bool
}

func (c *mapMipCache) LoadMip(k MipKey) (*Mip, bool) {
	c.loads++
	if c.refuse {
		return nil, false
	}
	return c.m[k], true
}

func (c *mapMipCache) StoreMip(k MipKey, m *Mip) {
	c.stores++
	c.m[k] = m
}

// Drawing through a MipCache is pixel-identical to drawing without one,
// and the second draw at the same scale reuses the stored reduction.
func TestMipCachePixelEquality(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	src := image.NewRGBA(image.Rect(0, 0, 800, 600))
	rng.Read(src.Pix)
	for i := 0; i < len(src.Pix); i += 4 {
		a := src.Pix[i+3]
		for k := 0; k < 3; k++ {
			src.Pix[i+k] = mul255(uint32(src.Pix[i+k]), uint32(a))
		}
	}
	mc := &mapMipCache{m: map[MipKey]*Mip{}}
	for iter := 0; iter < 60; iter++ {
		scale := 0.05 + rng.Float64()*0.4
		srcR := geom.RectXYWH(0, 0, 800, 600)
		if rng.Intn(3) == 0 {
			srcR = geom.RectXYWH(float64(rng.Intn(300)), float64(rng.Intn(200))+0.5, 400, 300)
		}
		dstR := geom.RectXYWH(rng.Float64()*20, rng.Float64()*20, srcR.W()*scale, srcR.H()*scale)
		clip := geom.RectXYWH(float64(rng.Intn(100)), float64(rng.Intn(100)), float64(10+rng.Intn(150)), float64(10+rng.Intn(150)))
		m := geom.Translate(float64(rng.Intn(20)), float64(rng.Intn(20)))
		var out [3]*image.RGBA
		for k := range out {
			img := image.NewRGBA(image.Rect(0, 0, 240, 200))
			c := NewCanvas(img)
			if k > 0 {
				c.SetMipCache(mc) // k == 1 may fill the cache, k == 2 hits it
			}
			c.ClipRect(clip)
			c.SetTransform(m)
			c.DrawImageFilter(src, srcR, dstR, FilterBilinear)
			out[k] = img
		}
		for k := 1; k < 3; k++ {
			for i := range out[0].Pix {
				if out[0].Pix[i] != out[k].Pix[i] {
					t.Fatalf("iter %d draw %d: byte %d differs: %d vs %d", iter, k, i, out[0].Pix[i], out[k].Pix[i])
				}
			}
		}
	}
	if mc.stores == 0 || mc.stores >= mc.loads {
		t.Errorf("stores %d loads %d: cache not reused", mc.stores, mc.loads)
	}
	// a swapped pixel buffer is a different key
	n := len(mc.m)
	old := src.Pix
	src.Pix = append([]uint8(nil), old...)
	c := NewCanvas(image.NewRGBA(image.Rect(0, 0, 100, 100)))
	c.SetMipCache(mc)
	c.DrawImageFilter(src, geom.RectXYWH(0, 0, 800, 600), geom.RectXYWH(0, 0, 80, 60), FilterBilinear)
	if len(mc.m) != n+1 {
		t.Errorf("new pixel buffer reused a stale reduction")
	}
	// a cache that refuses the source stores nothing
	mc2 := &mapMipCache{m: map[MipKey]*Mip{}, refuse: true}
	c.SetMipCache(mc2)
	c.DrawImageFilter(src, geom.RectXYWH(0, 0, 800, 600), geom.RectXYWH(0, 0, 80, 60), FilterBilinear)
	if mc2.stores != 0 || mc2.loads != 1 {
		t.Errorf("refusing cache: loads %d stores %d", mc2.loads, mc2.stores)
	}
}

// The stripes of a parallel Flush share one MipCache: an image drawn
// across all of them is reduced once (the others wait for it), and the
// pixels are those of a direct draw.
func TestMipCacheParallelSingleReduction(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1600, 1200))
	for i := range src.Pix {
		src.Pix[i] = uint8(i * 7)
	}
	for i := 3; i < len(src.Pix); i += 4 {
		src.Pix[i] = 0xff
	}
	draw := func(mc MipCache, workers int) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 400, 300))
		c := NewCanvas(img)
		c.SetMipCache(mc)
		c.BeginParallel(workers)
		for k := 0; k < 3; k++ {
			c.FillRect(geom.RectXYWH(0, 0, 400, 300), SolidRGBA(255, 255, 255, 255))
			c.DrawImageFilter(src, geom.RectXYWH(0, 0, 1600, 1200), geom.RectXYWH(0, 0, 400, 300), FilterBilinear)
		}
		c.Flush()
		return img
	}
	want := draw(nil, 1)
	for round := 0; round < 4; round++ {
		mc := &mapMipCache{m: map[MipKey]*Mip{}}
		got := draw(mc, 8)
		if mc.stores != 1 {
			t.Errorf("round %d: %d reductions stored, want 1", round, mc.stores)
		}
		for i := range want.Pix {
			if want.Pix[i] != got.Pix[i] {
				t.Fatalf("round %d: byte %d differs: %d vs %d", round, i, want.Pix[i], got.Pix[i])
			}
		}
	}
}

func BenchmarkDrawImageDownscaleCached(b *testing.B) {
	src := image.NewRGBA(image.Rect(0, 0, 2400, 1600))
	for i := range src.Pix {
		src.Pix[i] = uint8(i)
	}
	dst := image.NewRGBA(image.Rect(0, 0, 480, 320))
	for _, cached := range []bool{false, true} {
		name := "uncached"
		if cached {
			name = "cached"
		}
		b.Run(name, func(b *testing.B) {
			mc := &mapMipCache{m: map[MipKey]*Mip{}}
			for range b.N {
				c := NewCanvas(dst)
				if cached {
					c.SetMipCache(mc)
				}
				c.DrawImageFilter(src, geom.RectXYWH(0, 0, 2400, 1600), geom.RectXYWH(0, 0, 480, 320), FilterBilinear)
			}
		})
	}
}
