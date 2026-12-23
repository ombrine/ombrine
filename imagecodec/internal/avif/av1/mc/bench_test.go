package mc

import (
	"fmt"
	"math/rand/v2"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Phases of the benchmarked motion vectors (1/1024 units).
var benchPhases = []struct {
	name   string
	fx, fy int
}{
	{"int", 0, 0}, {"h", 5 << 6, 0}, {"v", 0, 9 << 6}, {"hv", 5 << 6, 9 << 6},
}

func BenchmarkBlockInterPixels(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 1))
	p := testPlane(rng, 512, 512, 8)
	dst := make([]uint16, 128*128)
	for _, sz := range []int{8, 16, 64} {
		for _, ph := range benchPhases {
			b.Run(fmt.Sprintf("%dx%d/%s", sz, sz, ph.name), func(b *testing.B) {
				x, y := 100<<10+ph.fx, 120<<10+ph.fy
				b.SetBytes(int64(sz * sz))
				for b.Loop() {
					BlockInterPixels(dst, 128, p, x, y, 1024, 1024, sz, sz, EIGHTTAP, EIGHTTAP, 3, 11, 0, 8)
				}
			})
		}
	}
	b.Run("16x16/hv-sharp", func(b *testing.B) {
		b.SetBytes(256)
		for b.Loop() {
			BlockInterPixels(dst, 128, p, 100<<10+320, 120<<10+576, 1024, 1024, 16, 16, EIGHTTAP_SHARP, EIGHTTAP_SHARP, 3, 11, 0, 8)
		}
	})
	b.Run("16x16/hv-edge", func(b *testing.B) {
		b.SetBytes(256)
		for b.Loop() {
			BlockInterPixels(dst, 128, p, -6<<10+320, 120<<10+576, 1024, 1024, 16, 16, EIGHTTAP, EIGHTTAP, 3, 11, 0, 8)
		}
	})
	b.Run("16x16/scaled", func(b *testing.B) {
		b.SetBytes(256)
		for b.Loop() {
			BlockInterPixels(dst, 128, p, 100<<10+320, 120<<10+576, 1536, 1536, 16, 16, EIGHTTAP, EIGHTTAP, 3, 11, 0, 8)
		}
	})
}

func BenchmarkBlockInterCompound(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 2))
	p := testPlane(rng, 512, 512, 8)
	p0 := make([]int32, 64*64)
	p1 := make([]int32, 64*64)
	dst := make([]uint16, 64*64)
	for _, sz := range []int{8, 16, 64} {
		b.Run(fmt.Sprintf("%dx%d/hv+hv+avg", sz, sz), func(b *testing.B) {
			b.SetBytes(int64(sz * sz))
			for b.Loop() {
				BlockInter(p0, 64, p, 100<<10+320, 120<<10+576, 1024, 1024, sz, sz, EIGHTTAP, EIGHTTAP, 3, 7)
				BlockInter(p1, 64, p, 90<<10+128, 110<<10+64, 1024, 1024, sz, sz, EIGHTTAP, EIGHTTAP, 3, 7)
				Average(dst, 64, p0, p1, 64, sz, sz, 4, 8)
			}
		})
	}
}

func BenchmarkAverage(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 3))
	for _, sz := range []int{8, 16, 64} {
		p0 := randPred(rng, sz*sz, 8, true)
		p1 := randPred(rng, sz*sz, 8, true)
		dst := make([]uint16, sz*sz)
		b.Run(fmt.Sprintf("%dx%d", sz, sz), func(b *testing.B) {
			b.SetBytes(int64(sz * sz))
			for b.Loop() {
				Average(dst, sz, p0, p1, sz, sz, sz, 4, 8)
			}
		})
	}
}

func BenchmarkMaskBlendCompound(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 4))
	for _, sz := range []int{8, 16, 32} {
		p0 := randPred(rng, sz*sz, 8, true)
		p1 := randPred(rng, sz*sz, 8, true)
		dst := make([]uint16, sz*sz)
		mask := make([]uint8, 4*sz*sz)
		for i := range mask {
			mask[i] = uint8(rng.IntN(65))
		}
		b.Run(fmt.Sprintf("%dx%d/luma", sz, sz), func(b *testing.B) {
			b.SetBytes(int64(sz * sz))
			for b.Loop() {
				MaskBlendCompound(dst, sz, p0, p1, sz, mask, sz, sz, sz, 0, 0, 4, 8)
			}
		})
		b.Run(fmt.Sprintf("%dx%d/420", sz, sz), func(b *testing.B) {
			b.SetBytes(int64(sz * sz))
			for b.Loop() {
				MaskBlendCompound(dst, sz, p0, p1, sz, mask, 2*sz, sz, sz, 1, 1, 4, 8)
			}
		})
	}
}

func BenchmarkBlockWarp(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 5))
	p := testPlane(rng, 512, 512, 8)
	params := [6]int{1 << 20, 1 << 19, 1<<16 + 300, 200, -100, 1<<16 - 50}
	d32 := make([]int32, 64)
	d16 := make([]uint16, 64)
	b.Run("8x8/compound", func(b *testing.B) {
		b.SetBytes(64)
		for b.Loop() {
			BlockWarp(d32, 8, p, &params, 100, 100, 0, 0, 3, 7, 8)
		}
	})
	b.Run("8x8/pixels", func(b *testing.B) {
		b.SetBytes(64)
		for b.Loop() {
			BlockWarpPixels(d16, 8, p, &params, 100, 100, 0, 0, 3, 11, 0, 8)
		}
	})
	// A 64x64 area as 64 calls, as the core issues them; rotation+zoom
	// (all shears non-zero) and zoom only (beta = gamma = 0).
	area := func(name string, params [6]int, bd int) {
		p := testPlane(rng, 512, 512, bd)
		d := make([]uint16, 64*64)
		b.Run(name, func(b *testing.B) {
			b.SetBytes(64 * 64)
			for b.Loop() {
				for i := 0; i < 8; i++ {
					for j := 0; j < 8; j++ {
						BlockWarpPixels(d[i*8*64+j*8:], 64, p, &params, 200+j*8, 200+i*8, 0, 0, 3, 11, 0, bd)
					}
				}
			}
		})
	}
	area("64x64/rotzoom", params, 8)
	area("64x64/rotzoom-10bit", params, 10)
	area("64x64/zoom", [6]int{-(1 << 20), 1 << 19, 1<<16 + 700, 0, 0, 1<<16 + 700}, 8)
}

func BenchmarkWarpEstimation(b *testing.B) {
	cand := [][4]int{{100, 120, 110, 130}, {140, 60, 150, 72}, {20, 200, 33, 210}, {180, 180, 190, 185}}
	for b.Loop() {
		WarpEstimation(cand, 16, 16, 2, 3, [2]int{10, 12})
	}
}
