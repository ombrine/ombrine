package post

import (
	"encoding/binary"
	"math/rand"
	"testing"
)

// corruptFrame overwrites the per-block arrays and parameters of f with
// arbitrary values, as a broken core decoder fed a corrupt stream might
// produce, keeping only the geometry and array lengths consistent.
func corruptFrame(rng *rand.Rand, f *Frame) {
	fill := func(b []uint8) {
		for i := range b {
			b[i] = uint8(rng.Intn(256))
		}
	}
	fill8 := func(b []int8) {
		for i := range b {
			b[i] = int8(rng.Intn(256))
		}
	}
	fill(f.MiSizes)
	fill(f.Skips)
	fill(f.LoopfilterTxSizes[0])
	fill(f.LoopfilterTxSizes[1])
	n := f.MiRows * f.MiCols
	f.RefFrame0 = make([]int8, n)
	f.YModes = make([]uint8, n)
	f.SegmentIds = make([]uint8, n)
	fill8(f.RefFrame0)
	fill(f.YModes)
	fill(f.SegmentIds)
	for i := range f.DeltaLFs {
		f.DeltaLFs[i] = make([]int8, n)
		fill8(f.DeltaLFs[i])
	}
	f.DeltaLfPresent = rng.Intn(2) == 0
	f.DeltaLfMulti = rng.Intn(2) == 0
	f.SegmentationEnabled = true
	for s := range f.FeatureData {
		for k := range f.FeatureData[s] {
			f.FeatureEnabled[s][k] = rng.Intn(2) == 0
			f.FeatureData[s][k] = rng.Intn(1<<20) - 1<<19
		}
	}
	for i := range f.LoopFilterLevel {
		f.LoopFilterLevel[i] = rng.Intn(300) - 100
	}
	f.LoopFilterSharpness = rng.Intn(40) - 10
	f.LoopFilterDeltaEnabled = true
	for i := range f.LoopFilterRefDeltas {
		f.LoopFilterRefDeltas[i] = rng.Intn(1<<16) - 1<<15
	}
	f.LoopFilterModeDeltas = [2]int{rng.Intn(1<<16) - 1<<15, rng.Intn(1<<16) - 1<<15}
	f.CdefEnabled = true
	f.CdefDamping = rng.Intn(40) - 10
	f.CdefBits = rng.Intn(4)
	for i := 0; i < 8; i++ {
		f.CdefYPriStrength[i] = rng.Intn(5000) - 100
		f.CdefYSecStrength[i] = rng.Intn(5000) - 100
		f.CdefUVPriStrength[i] = rng.Intn(5000) - 100
		f.CdefUVSecStrength[i] = rng.Intn(5000) - 100
	}
	f.CdefIdx = make([]int8, CdefRows(f.MiRows)*CdefCols(f.MiCols))
	fill8(f.CdefIdx)
	for p := 0; p < f.NumPlanes; p++ {
		for i := range f.LrUnits[p] {
			u := &f.LrUnits[p][i]
			u.Type = uint8(rng.Intn(256))
			u.SgrSet = uint8(rng.Intn(256))
			for k := 0; k < 3; k++ {
				u.Wiener[0][k] = int8(rng.Intn(256))
				u.Wiener[1][k] = int8(rng.Intn(256))
			}
			u.SgrXqd = [2]int8{int8(rng.Intn(256)), int8(rng.Intn(256))}
		}
	}
	for p := 0; p < f.NumPlanes; p++ {
		for i := range f.CurrFrame[p] {
			if rng.Intn(20) == 0 {
				f.CurrFrame[p][i] = uint16(rng.Intn(65536))
			}
		}
	}
}

func TestCorruptInputsDoNotPanic(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	iters := 300
	if testing.Short() {
		iters = 60
	}
	for it := 0; it < iters; it++ {
		o := genOpts{
			w: 1 + rng.Intn(150), h: 1 + rng.Intn(150), bitDepth: []int{8, 10, 12}[rng.Intn(3)],
			lf: true, cdef: true, lr: true,
		}
		switch rng.Intn(4) {
		case 0:
			o.subX, o.subY = 1, 1
		case 1:
			o.subX = 1
		case 2:
			o.mono = true
		}
		if rng.Intn(3) == 0 {
			o.upW = o.w + rng.Intn(o.w+1)
		}
		f := genFrame(rng, o)
		corruptFrame(rng, f)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("iteration %d (%dx%d up %d bd %d sub %d,%d mono %v): panic: %v",
						it, o.w, o.h, o.upW, o.bitDepth, o.subX, o.subY, o.mono, r)
				}
			}()
			Apply(f)
		}()
	}
}

func TestInvalidGeometryIsRejected(t *testing.T) {
	rng := rand.New(rand.NewSource(12))
	base := genFrame(rng, genOpts{w: 40, h: 30, bitDepth: 8, subX: 1, subY: 1, lf: true, cdef: true, lr: true})
	bad := []func(f *Frame){
		func(f *Frame) { f.BitDepth = 9 },
		func(f *Frame) { f.NumPlanes = 2 },
		func(f *Frame) { f.SubsamplingX, f.SubsamplingY = 0, 1 },
		func(f *Frame) { f.FrameWidth = 0 },
		func(f *Frame) { f.MiCols += 2 },
		func(f *Frame) { f.MiRows = 1 },
		func(f *Frame) { f.UpscaledWidth = 41 },
		func(f *Frame) { f.UseSuperres, f.UpscaledWidth = true, 39 },
		func(f *Frame) { f.UseSuperres, f.UpscaledWidth = true, 1000 },
		func(f *Frame) { f.Stride[0] = 10 },
		func(f *Frame) { f.CurrFrame[1] = f.CurrFrame[1][:10] },
		func(f *Frame) { f.MiSizes = f.MiSizes[:3] },
		func(f *Frame) { f.Skips = nil },
		func(f *Frame) { f.RefFrame0 = make([]int8, 2) },
		func(f *Frame) { f.SegmentIds = make([]uint8, 2) },
		func(f *Frame) { f.LoopFilterLevel[0] = 10; f.LoopfilterTxSizes[1] = nil },
		func(f *Frame) { f.LoopFilterLevel[0] = 10; f.DeltaLfPresent = true },
		func(f *Frame) { f.CdefBits = 4 },
		func(f *Frame) { f.CdefIdx = nil },
		func(f *Frame) { f.FrameRestorationType[0] = 7 },
		func(f *Frame) { f.LoopRestorationSize[0] = 48 },
		func(f *Frame) { f.LrUnits[2] = nil },
	}
	for i, mut := range bad {
		f := cloneFrame(base)
		mut(f)
		if _, _, err := Apply(f); err == nil {
			t.Errorf("case %d: invalid frame accepted", i)
		}
	}
	if _, _, err := Apply(nil); err == nil {
		t.Errorf("nil frame accepted")
	}
}

// FuzzApply builds a frame from the fuzzer's bytes: a small header picks the
// geometry and tools, the rest fills every per-block array and parameter.
func FuzzApply(f *testing.F) {
	f.Add([]byte{40, 30, 0, 0, 7, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add([]byte{3, 200, 1, 2, 255, 0, 0, 0, 0})
	f.Add([]byte{150, 4, 2, 3, 1, 9, 9, 9})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 6 {
			return
		}
		seed := int64(binary.LittleEndian.Uint16(data[4:6]))
		rng := rand.New(rand.NewSource(seed))
		o := genOpts{w: 1 + int(data[0]), h: 1 + int(data[1]), bitDepth: []int{8, 10, 12}[int(data[2])%3],
			lf: data[3]&1 != 0, cdef: data[3]&2 != 0, lr: data[3]&4 != 0}
		switch data[2] / 3 % 4 {
		case 0:
			o.subX, o.subY = 1, 1
		case 1:
			o.subX = 1
		case 2:
			o.mono = true
		}
		if data[3]&8 != 0 {
			o.upW = o.w + int(data[3]>>4)*o.w/16
		}
		fr := genFrame(rng, o)
		if data[3]&16 != 0 {
			corruptFrame(rng, fr)
		}
		rest := data[6:]
		over := func(b []uint8) {
			for i := range b {
				if len(rest) == 0 {
					return
				}
				b[i], rest = rest[0], rest[1:]
			}
		}
		over(fr.MiSizes)
		over(fr.LoopfilterTxSizes[0])
		over(fr.Skips)
		Apply(fr)
	})
}
