//go:build goexperiment.simd && amd64

package video

import (
	"bytes"
	"fmt"
	"image"
	"math/rand"
	"simd/archsimd"
	"testing"

	"browser/media"
)

// The AVX2 paths must give exactly the scalar bytes. Each check converts
// the same frame with useAVX2 on and off and compares whole buffers
// (including the untouched margins).

func scalarToo(t testing.TB, fn func(*image.RGBA), mk func() *image.RGBA) (simd, scalar *image.RGBA) {
	t.Helper()
	if !archsimd.X86.AVX2() {
		t.Skip("no AVX2")
	}
	simd, scalar = mk(), mk()
	fn(simd)
	useAVX2 = false
	defer func() { useAVX2 = archsimd.X86.AVX2() }()
	fn(scalar)
	return simd, scalar
}

func firstDiff(a, b []byte) int {
	for i := range a {
		if a[i] != b[i] {
			return i
		}
	}
	return -1
}

// simdFill returns random content; for high bit depths it sometimes uses
// the whole uint16 range (samples above the maximum are clamped).
func simdFill(rng *rand.Rand, bd int, wild bool) func(p, x, y int) int {
	mx := 1<<max(bd, 8) - 1
	if wild && bd > 8 {
		mx = 0xffff
	}
	switch rng.Intn(3) {
	case 0:
		return smoothFill(rng, bd)
	case 1: // extremes
		return func(p, x, y int) int {
			if rng.Intn(2) == 0 {
				return 0
			}
			return mx
		}
	}
	return func(p, x, y int) int { return rng.Intn(mx + 1) }
}

var simdMatrices = []media.MatrixCoefficients{0, 1, 2, 4, 5, 6, 7, 8, 9, 10, 12, 13, 99}

func randSpec(rng *rand.Rand, maxW, maxH int) frameSpec {
	bd := []int{8, 10, 12}[rng.Intn(3)]
	return frameSpec{
		w: 1 + rng.Intn(maxW), h: 1 + rng.Intn(maxH), bd: bd,
		sx: rng.Intn(2), sy: rng.Intn(2), ypad: rng.Intn(20), cpad: rng.Intn(20),
		matrix: simdMatrices[rng.Intn(len(simdMatrices))], full: rng.Intn(2) == 0,
		mono: rng.Intn(10) == 0, primaries: []int{1, 4, 5, 7, 9, 2}[rng.Intn(6)],
	}
}

func checkSame(t testing.TB, name string, fn func(*image.RGBA), mk func() *image.RGBA) {
	t.Helper()
	a, b := scalarToo(t, fn, mk)
	if i := firstDiff(a.Pix, b.Pix); i >= 0 {
		t.Fatalf("%s: byte %d (pixel %d, channel %d): simd %d, scalar %d", name, i, i/4, i%4, a.Pix[i], b.Pix[i])
	}
}

func TestYUVSIMDMatchesScalar1to1(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for i := 0; i < 600; i++ {
		sp := randSpec(rng, 90, 24)
		f := newFrame(sp, simdFill(rng, sp.bd, rng.Intn(3) == 0))
		ox, oy := rng.Intn(7)-3, rng.Intn(5)-2
		cw, ch := sp.w+rng.Intn(6)-3, sp.h+rng.Intn(4)-2
		mk := func() *image.RGBA {
			img := image.NewRGBA(image.Rect(0, 0, max(cw, 1), max(ch, 1)))
			for j := range img.Pix {
				img.Pix[j] = 0x5a
			}
			return img
		}
		name := fmt.Sprintf("case %d %+v off %d,%d", i, sp, ox, oy)
		checkSame(t, name+" ToRGBA", func(img *image.RGBA) { ToRGBA(img, f) }, mk)
		// Frame placed at an offset: odd first columns, clipped edges.
		checkSame(t, name+" offset", func(img *image.RGBA) {
			ToRGBAScaled(img, image.Rect(ox, oy, ox+sp.w, oy+sp.h), f)
		}, mk)
	}
}

func TestYUVSIMDMatchesScalarScaled(t *testing.T) {
	rng := rand.New(rand.NewSource(12))
	for i := 0; i < 500; i++ {
		sp := randSpec(rng, 120, 40)
		f := newFrame(sp, simdFill(rng, sp.bd, rng.Intn(3) == 0))
		var rw, rh int
		switch rng.Intn(3) {
		case 0: // upscale
			rw, rh = sp.w+rng.Intn(3*sp.w+1), sp.h+rng.Intn(2*sp.h+1)
		case 1: // mild downscale (bilinear)
			rw, rh = max(1, sp.w-rng.Intn(sp.w/2+1)), max(1, sp.h-rng.Intn(sp.h/2+1))
		default: // anything, box filters included
			rw, rh = 1+rng.Intn(2*sp.w), 1+rng.Intn(2*sp.h)
		}
		ox, oy := rng.Intn(9)-4, rng.Intn(5)-2
		dw, dh := rw+rng.Intn(3), rh+rng.Intn(3)
		mk2 := func() *image.RGBA {
			img := image.NewRGBA(image.Rect(0, 0, dw, dh))
			for j := range img.Pix {
				img.Pix[j] = 0xa5
			}
			return img
		}
		checkSame(t, fmt.Sprintf("case %d %+v -> %dx%d at %d,%d", i, sp, rw, rh, ox, oy), func(img *image.RGBA) {
			ToRGBAScaled(img, image.Rect(ox, oy, ox+rw, oy+rh), f)
		}, mk2)
	}
}

// TestYUVSIMDLarge covers the parallel bands and long rows.
func TestYUVSIMDLarge(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	for _, bd := range []int{8, 10} {
		for _, ss := range [][2]int{{1, 1}, {1, 0}, {0, 0}} {
			sp := frameSpec{w: 1920, h: 1080, bd: bd, sx: ss[0], sy: ss[1], ypad: 64, cpad: 32, matrix: 1}
			f := newFrame(sp, simdFill(rng, bd, true))
			for _, sz := range [][2]int{{1920, 1080}, {1280, 720}, {2560, 1440}, {1366, 768}, {640, 360}} {
				w, h := sz[0], sz[1]
				mk := func() *image.RGBA { return image.NewRGBA(image.Rect(0, 0, w, h)) }
				checkSame(t, fmt.Sprintf("%d-bit %v -> %dx%d", bd, ss, w, h), func(img *image.RGBA) {
					ToRGBAScaled(img, img.Rect, f)
				}, mk)
			}
		}
	}
}

// FuzzYUVSIMD converts a frame built from the fuzz input with and without
// the AVX2 paths and requires identical bytes.
func FuzzYUVSIMD(f *testing.F) {
	f.Add([]byte("\x00\x10\x08\x01\x01\x01\x00\x20\x10seed data for the planes"))
	f.Add(bytes.Repeat([]byte{0xff, 0x00, 0x7f, 0x80}, 200))
	f.Add(bytes.Repeat([]byte{0x13, 0x37, 0xc0, 0xde, 0x42}, 300))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 10 {
			return
		}
		h := data[:10]
		data = data[10:]
		sp := frameSpec{
			w: 1 + int(h[0])%80, h: 1 + int(h[1])%24, bd: []int{8, 10, 12, 8}[h[2]&3],
			sx: int(h[2] >> 2 & 1), sy: int(h[2] >> 3 & 1), mono: h[2]&0x30 == 0x30,
			ypad: int(h[3] & 7), cpad: int(h[3] >> 3 & 7), full: h[3]&0x40 != 0,
			matrix: simdMatrices[int(h[4])%len(simdMatrices)], primaries: int(h[4] >> 4),
		}
		k := 0
		fill := func(p, x, y int) int {
			if len(data) == 0 {
				return 0
			}
			v := int(data[k%len(data)])
			if sp.bd > 8 {
				v = v<<8 | int(data[(k+1)%len(data)])
				if h[5]&1 == 0 {
					v &= 1<<sp.bd - 1
				}
			}
			k += 2
			return v
		}
		fr := newFrame(sp, fill)
		ox, oy := int(h[6]%9)-4, int(h[7]%5)-2
		rw, rh := 1+int(h[8])%(3*sp.w+2), 1+int(h[9])%(3*sp.h+2)
		if h[5]&2 == 0 {
			rw, rh = sp.w, sp.h
		}
		mk := func() *image.RGBA { return image.NewRGBA(image.Rect(0, 0, rw+1, rh+1)) }
		checkSame(t, fmt.Sprintf("%+v -> %dx%d at %d,%d", sp, rw, rh, ox, oy), func(img *image.RGBA) {
			ToRGBAScaled(img, image.Rect(ox, oy, ox+rw, oy+rh), fr)
		}, mk)
	})
}

func benchBoth(b *testing.B, fn func(*testing.B)) {
	b.Run("avx2", fn)
	b.Run("scalar", func(b *testing.B) {
		useAVX2 = false
		defer func() { useAVX2 = archsimd.X86.AVX2() }()
		fn(b)
	})
}

func BenchmarkSIMDToRGBA1080p420(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchToRGBA(b, 1920, 1080, 8, 1, 1) })
}
func BenchmarkSIMDToRGBA1080p420b10(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchToRGBA(b, 1920, 1080, 10, 1, 1) })
}
func BenchmarkSIMDToRGBA1440p420(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchToRGBA(b, 2560, 1440, 8, 1, 1) })
}
func BenchmarkSIMDToRGBA1080p444(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchToRGBA(b, 1920, 1080, 8, 0, 0) })
}
func BenchmarkSIMDScaled1080pTo720p(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchScaled(b, 1920, 1080, 8, 1280, 720) })
}
func BenchmarkSIMDScaled1080pTo720pb10(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchScaled(b, 1920, 1080, 10, 1280, 720) })
}
func BenchmarkSIMDScaled720pTo1080p(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchScaled(b, 1280, 720, 8, 1920, 1080) })
}
func BenchmarkSIMDScaled1080pTo1440p(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchScaled(b, 1920, 1080, 8, 2560, 1440) })
}
func BenchmarkSIMDScaled1080pTo360p(b *testing.B) {
	benchBoth(b, func(b *testing.B) { benchScaled(b, 1920, 1080, 8, 640, 360) })
}
