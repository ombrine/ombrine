package gfx

import (
	"image"
	"math"
	"math/rand"
	"testing"

	"browser/internal/geom"
)

// mapScaledCache is a MipCache that also keeps resampled images.
type mapScaledCache struct {
	mapMipCache
	sc                     map[ScaledKey]*Scaled
	sloads, sstores, shits int
	srefuse                bool
}

func newMapScaledCache() *mapScaledCache {
	return &mapScaledCache{mapMipCache: mapMipCache{m: map[MipKey]*Mip{}}, sc: map[ScaledKey]*Scaled{}}
}

func (c *mapScaledCache) LoadScaled(k ScaledKey) (*Scaled, bool) {
	c.sloads++
	if c.srefuse {
		return nil, false
	}
	e := c.sc[k]
	if e != nil {
		c.shits++
	}
	return e, true
}

func (c *mapScaledCache) StoreScaled(k ScaledKey, s *Scaled) {
	c.sstores++
	c.sc[k] = s
}

func randPremulImage(rng *rand.Rand, w, h int) *image.RGBA {
	src := image.NewRGBA(image.Rect(0, 0, w, h))
	rng.Read(src.Pix)
	for i := 0; i < len(src.Pix); i += 4 {
		a := src.Pix[i+3]
		if rng.Intn(3) == 0 {
			a = 255
		}
		src.Pix[i+3] = a
		for k := 0; k < 3; k++ {
			src.Pix[i+k] = mul255(uint32(src.Pix[i+k]), uint32(a))
		}
	}
	return src
}

// Drawing through a ScaledCache is pixel-identical to drawing without
// one, on the first (filling) and later (copying) draws, in direct mode
// and in the stripes of a parallel Flush, for random scales, offsets,
// filters, clips, alphas and transforms.
func TestScaledCacheDifferential(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	srcs := []*image.RGBA{randPremulImage(rng, 300, 200), randPremulImage(rng, 37, 91), randPremulImage(rng, 900, 700)}
	total := newMapScaledCache()
	for iter := 0; iter < 150; iter++ {
		src := srcs[rng.Intn(len(srcs))]
		sb := src.Bounds()
		srcR := geom.RectXYWH(0, 0, float64(sb.Dx()), float64(sb.Dy()))
		if rng.Intn(3) == 0 {
			x, y := rng.Float64()*float64(sb.Dx())/2, rng.Float64()*float64(sb.Dy())/2
			srcR = geom.RectXYWH(x, y, 1+rng.Float64()*float64(sb.Dx())/2, 1+rng.Float64()*float64(sb.Dy())/2)
		}
		scale := []float64{0.1, 0.3, 0.5, 0.77, 1, 1.3, 2.5}[rng.Intn(7)]
		sy := scale * (0.8 + 0.4*rng.Float64())
		dstR := geom.RectXYWH(rng.Float64()*60-20, rng.Float64()*60-20, srcR.W()*scale, srcR.H()*sy)
		f := []Filter{FilterBilinear, FilterBilinear, FilterBicubic, FilterNearest}[rng.Intn(4)]
		dpr := []float64{1, 1, 1.5, 2}[rng.Intn(4)]
		m := geom.Translate(rng.Float64()*30, float64(rng.Intn(30))).Mul(geom.Scale(dpr, dpr))
		clip := geom.RectXYWH(float64(rng.Intn(120)), float64(rng.Intn(120)), float64(10+rng.Intn(250)), float64(10+rng.Intn(250)))
		rounded := rng.Intn(4) == 0
		alpha := 1.0
		if rng.Intn(3) == 0 {
			alpha = rng.Float64()
		}
		bg := randPremulImage(rng, 320, 280)
		draw := func(mc MipCache, workers int) *image.RGBA {
			img := image.NewRGBA(bg.Rect)
			copy(img.Pix, bg.Pix)
			c := NewCanvas(img)
			if mc != nil {
				c.SetMipCache(mc)
			}
			c.BeginParallel(workers)
			c.ClipRect(clip)
			if rounded {
				p := NewPath()
				p.RoundRect(clip.Min.X, clip.Min.Y, clip.W(), clip.H(), CornerRadii{{X: 20, Y: 20}, {X: 5, Y: 9}, {X: 30, Y: 12}, {}})
				c.ClipPath(p, NonZero)
			}
			c.SetGlobalAlpha(alpha)
			c.SetTransform(m)
			c.DrawImageFilter(src, srcR, dstR, f)
			// a second draw of the same image elsewhere in the same paint
			c.DrawImageFilter(src, srcR, dstR.Translate(7.25, 31), f)
			c.Flush()
			return img
		}
		want := draw(nil, 1)
		mc := newMapScaledCache()
		for k, workers := range []int{1, 1, 8, 8, 1} {
			if k == 2 {
				mc = newMapScaledCache() // stripes fill a fresh cache
			}
			got := draw(mc, workers)
			for i := range want.Pix {
				if want.Pix[i] != got.Pix[i] {
					t.Fatalf("iter %d draw %d (workers %d, filter %d, scale %v, dpr %v): byte %d (x %d y %d) differs: %d vs %d",
						iter, k, workers, f, scale, dpr, i, (i/4)%want.Stride, i/want.Stride, want.Pix[i], got.Pix[i])
				}
			}
		}
		total.sloads += mc.sloads
		total.shits += mc.shits
	}
	if total.shits == 0 || total.shits*3 < total.sloads {
		t.Errorf("scaled cache hits %d of %d loads", total.shits, total.sloads)
	}
}

// A refusing cache stores nothing; a swapped pixel buffer is a new key;
// an entry is not used for a draw whose span starts elsewhere.
func TestScaledCacheKeys(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	src := randPremulImage(rng, 64, 64)
	mc := newMapScaledCache()
	mc.srefuse = true
	c := NewCanvas(image.NewRGBA(image.Rect(0, 0, 100, 100)))
	c.SetMipCache(mc)
	c.DrawImageFilter(src, geom.RectXYWH(0, 0, 64, 64), geom.RectXYWH(0.5, 0, 50, 50), FilterBilinear)
	if mc.sstores != 0 || mc.sloads != 1 {
		t.Errorf("refusing cache: loads %d stores %d", mc.sloads, mc.sstores)
	}
	mc = newMapScaledCache()
	c.SetMipCache(mc)
	c.DrawImageFilter(src, geom.RectXYWH(0, 0, 64, 64), geom.RectXYWH(0.5, 0, 50, 50), FilterBilinear)
	src.Pix = append([]uint8(nil), src.Pix...)
	c.DrawImageFilter(src, geom.RectXYWH(0, 0, 64, 64), geom.RectXYWH(0.5, 0, 50, 50), FilterBilinear)
	if len(mc.sc) != 2 || mc.shits != 0 {
		t.Errorf("new pixel buffer: %d entries, %d hits", len(mc.sc), mc.shits)
	}
	c.ClipRect(geom.RectXYWH(10, 0, 90, 100))
	c.DrawImageFilter(src, geom.RectXYWH(0, 0, 64, 64), geom.RectXYWH(0.5, 0, 50, 50), FilterBilinear)
	if len(mc.sc) != 3 || mc.shits != 0 {
		t.Errorf("clipped span: %d entries, %d hits", len(mc.sc), mc.shits)
	}
	// non-finite geometry is never cached
	c.DrawImageFilter(src, geom.RectXYWH(0, 0, 64, 64), geom.RectXYWH(0.5, 0, 50, math.Inf(1)), FilterBilinear)
	if len(mc.sc) != 3 {
		t.Errorf("non-finite rect cached")
	}
}

func BenchmarkDrawImageScaledCache(b *testing.B) {
	rng := rand.New(rand.NewSource(1))
	src := randPremulImage(rng, 500, 500)
	dst := image.NewRGBA(image.Rect(0, 0, 400, 400))
	for _, cached := range []bool{false, true} {
		name := "uncached"
		if cached {
			name = "cached"
		}
		b.Run(name, func(b *testing.B) {
			mc := newMapScaledCache()
			for range b.N {
				c := NewCanvas(dst)
				if cached {
					c.SetMipCache(mc)
				}
				c.DrawImageFilter(src, geom.RectXYWH(0, 0, 500, 500), geom.RectXYWH(3.3, 1.7, 380, 380), FilterBilinear)
			}
		})
	}
}

// An image drawn much taller than the canvas (a stretched page-high
// background) is cached for the rows inside the clip, pixel-identical,
// directly and in the stripes of a parallel Flush.
func TestScaledCacheTallImage(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	src := randPremulImage(rng, 13, 77)
	for _, workers := range []int{1, 8} {
		draw := func(mc MipCache) *image.RGBA {
			img := image.NewRGBA(image.Rect(0, 0, 320, 280))
			c := NewCanvas(img)
			if mc != nil {
				c.SetMipCache(mc)
			}
			c.BeginParallel(workers)
			c.DrawImageFilter(src, geom.RectXYWH(0, 0, 13, 77), geom.RectXYWH(0, -1234.5, 330.25, 40000), FilterBilinear)
			c.Flush()
			return img
		}
		want := draw(nil)
		mc := newMapScaledCache()
		for k := 0; k < 3; k++ {
			got := draw(mc)
			for i := range want.Pix {
				if want.Pix[i] != got.Pix[i] {
					t.Fatalf("workers %d draw %d: byte %d differs: %d vs %d", workers, k, i, want.Pix[i], got.Pix[i])
				}
			}
		}
		if len(mc.sc) == 0 || mc.shits == 0 {
			t.Errorf("workers %d: %d entries, %d hits of %d loads", workers, len(mc.sc), mc.shits, mc.sloads)
		}
	}
}
