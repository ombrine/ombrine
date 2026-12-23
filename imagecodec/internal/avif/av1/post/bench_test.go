package post

import (
	"math/rand"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// benchFrame is a 1024x1024 4:2:0 8-bit frame with every tool selected by
// o enabled; CDEF and LR units are all switched on so the benchmarks
// measure the full per-sample cost.
func benchFrame(o genOpts) *Frame {
	rng := rand.New(rand.NewSource(7))
	o.w, o.h, o.subX, o.subY = 1024, 1024, 1, 1
	if o.bitDepth == 0 {
		o.bitDepth = 8
	}
	f := genFrame(rng, o)
	for i := range f.CdefIdx {
		f.CdefIdx[i] = int8(rng.Intn(1 << f.CdefBits))
	}
	for i := range f.Skips {
		f.Skips[i] = 0
	}
	for p := range f.LrUnits {
		for i := range f.LrUnits[p] {
			f.LrUnits[p][i].Type = uint8(f.FrameRestorationType[p])
		}
	}
	return f
}

func runBench(b *testing.B, f *Frame) {
	orig := cloneFrame(f)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		for p := 0; p < f.NumPlanes; p++ {
			copy(f.CurrFrame[p], orig.CurrFrame[p])
		}
		b.StartTimer()
		if _, _, err := Apply(f); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLoopFilter1024(b *testing.B) { runBench(b, benchFrame(genOpts{lf: true})) }

func BenchmarkCdef1024(b *testing.B) {
	f := benchFrame(genOpts{cdef: true})
	f.CdefBits = 0
	f.CdefYPriStrength[0], f.CdefYSecStrength[0] = 8, 2
	f.CdefUVPriStrength[0], f.CdefUVSecStrength[0] = 4, 1
	for i := range f.CdefIdx {
		f.CdefIdx[i] = 0
	}
	runBench(b, f)
}

func BenchmarkWiener1024(b *testing.B) {
	runBench(b, benchFrame(genOpts{lr: true, lrType: RESTORE_WIENER}))
}

func BenchmarkSelfGuided1024(b *testing.B) {
	f := benchFrame(genOpts{lr: true, lrType: RESTORE_SGRPROJ})
	for p := range f.LrUnits {
		for i := range f.LrUnits[p] {
			f.LrUnits[p][i].SgrSet = 0 // both passes (r = 2 and r = 1)
		}
	}
	runBench(b, f)
}

func BenchmarkSuperres1024(b *testing.B) {
	rng := rand.New(rand.NewSource(8))
	f := genFrame(rng, genOpts{w: 683, h: 1024, upW: 1024, bitDepth: 8, subX: 1, subY: 1})
	runBench(b, f)
}

func BenchmarkAll1024(b *testing.B) {
	runBench(b, benchFrame(genOpts{lf: true, cdef: true, lr: true}))
}

func benchCdefBlock(b *testing.B, pri, sec int) {
	rng := rand.New(rand.NewSource(9))
	bs := 12
	band := make([]int16, bs*12)
	for i := range band {
		band[i] = int16(100 + rng.Intn(20))
	}
	dst := make([]uint16, 64)
	var c cdef
	c.lutR = 255
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.filterBlock(dst, 8, band, 2*bs+2, bs, 8, 8, pri, sec, 6, 0, i&7, false)
	}
}

func BenchmarkCdefBlockBoth(b *testing.B) { benchCdefBlock(b, 8, 2) }
func BenchmarkCdefBlockPri(b *testing.B)  { benchCdefBlock(b, 8, 0) }
func BenchmarkCdefBlockSec(b *testing.B)  { benchCdefBlock(b, 0, 2) }

func BenchmarkCdefDirection(b *testing.B) {
	rng := rand.New(rand.NewSource(10))
	src := make([]uint16, 64*8)
	for i := range src {
		src[i] = uint16(rng.Intn(256))
	}
	b.ResetTimer()
	s := 0
	for i := 0; i < b.N; i++ {
		d, v := cdefDirection(src[(i&7)*8:], 64, 8)
		s += d + v
	}
	_ = s
}
