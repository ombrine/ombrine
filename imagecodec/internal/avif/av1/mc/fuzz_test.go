package mc

import (
	"encoding/binary"
	"math/rand/v2"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// fuzzReader hands out integers from the fuzz input (zero when exhausted).
type fuzzReader struct{ b []byte }

func (r *fuzzReader) u32() uint32 {
	if len(r.b) < 4 {
		var t [4]byte
		copy(t[:], r.b)
		r.b = nil
		return binary.LittleEndian.Uint32(t[:])
	}
	v := binary.LittleEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *fuzzReader) n(n int) int { return int(r.u32() % uint32(n)) }

// signed returns a value in [-lim, lim].
func (r *fuzzReader) signed(lim int) int { return r.n(2*lim+1) - lim }

func (r *fuzzReader) rng() *rand.Rand { return rand.New(rand.NewPCG(uint64(r.u32()), 7)) }

// FuzzBlockInter compares BlockInter/BlockInterPixels with the literal spec
// transcription for arbitrary (valid) arguments, scaled and unscaled, and
// calls them with raw (possibly invalid) arguments too.
func FuzzBlockInter(f *testing.F) {
	f.Add([]byte{0})
	f.Add([]byte("\x10\x00\x00\x00\x10\x00\x00\x00\xff\xff\x00\x00\x00\x04\x00\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		r := &fuzzReader{b: data}
		bd := []int{8, 10, 12}[r.n(3)]
		pw, ph := 1+r.n(200), 1+r.n(200)
		rng := r.rng()
		p := testPlane(rng, pw, ph, bd)
		var c interCase
		c.ref, c.bd = p, bd
		c.w, c.h = 1+r.n(maxBlock), 1+r.n(maxBlock)
		if r.n(2) == 0 {
			c.w, c.h = blockSizes[r.n(len(blockSizes))], blockSizes[r.n(len(blockSizes))]
		}
		c.xStep, c.yStep = 1024, 1024
		if r.n(3) == 0 {
			c.xStep, c.yStep = 1+r.n(maxStep), 1+r.n(maxStep)
		}
		c.x = r.signed((pw + 300) << 10)
		c.y = r.signed((ph + 300) << 10)
		if r.n(8) == 0 {
			c.x, c.y = int(int32(r.u32())), int(int32(r.u32()))
		}
		c.fh, c.fv = r.n(6), r.n(6)
		c.compound = r.n(2) == 0
		c.r0, c.r1, c.post = pickRounding(rng, bd, c.compound)
		checkInterCase(t, c)

		// Raw arguments: must not panic.
		d32 := make([]int32, r.n(2000))
		d16 := make([]uint16, r.n(2000))
		raw := func() int { return int(int32(r.u32())) }
		BlockInter(d32, raw(), p, raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw())
		BlockInterPixels(d16, raw(), p, raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw())
	})
}

// FuzzBlockWarp compares BlockWarp/BlockWarpPixels with the spec
// transcription for valid warp parameters, and runs raw ones.
func FuzzBlockWarp(f *testing.F) {
	f.Add([]byte{0})
	f.Add([]byte("\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\x12\x13\x14"))
	f.Fuzz(func(t *testing.T, data []byte) {
		skip32(t)
		r := &fuzzReader{b: data}
		bd := []int{8, 10, 12}[r.n(3)]
		pw, ph := 1+r.n(150), 1+r.n(150)
		rng := r.rng()
		p := testPlane(rng, pw, ph, bd)
		var params [6]int
		spread := []int{64, 1024, 8192, 1 << 15}[r.n(4)]
		params[2] = 1<<16 + r.signed(spread)
		params[3] = r.signed(spread)
		params[4] = r.signed(spread)
		params[5] = 1<<16 + r.signed(spread)
		params[0] = r.signed(1 << 24)
		params[1] = r.signed(1 << 24)
		subX, subY := r.n(2), r.n(2)
		x, y := r.signed(pw+64), r.signed(ph+64)
		compound := r.n(2) == 0
		r0, r1, post := pickRounding(rng, bd, compound)
		stride := 8 + r.n(4)
		d := make([]int32, stride*8)
		d16 := make([]uint16, stride*8)
		BlockWarp(d, stride, p, &params, x, y, subX, subY, r0, r1, bd)
		BlockWarpPixels(d16, stride, p, &params, x, y, subX, subY, r0, r1, post, bd)
		if valid, _, _, _, _ := refSetupShear(&params); valid {
			want := refBlockWarp(p, &params, x, y, subX, subY, r0, r1)
			for i := 0; i < 8; i++ {
				for j := 0; j < 8; j++ {
					if int(d[i*stride+j]) != want[i][j] {
						t.Fatalf("params %v (%d,%d) sub %d,%d round %d,%d: (%d,%d) = %d, spec %d", params, x, y, subX, subY, r0, r1, j, i, d[i*stride+j], want[i][j])
					}
					if w := clip1(sRound2(want[i][j], post), bd); int(d16[i*stride+j]) != w {
						t.Fatalf("pixels (%d,%d) = %d, spec %d", j, i, d16[i*stride+j], w)
					}
				}
			}
		}
		raw := func() int { return int(int32(r.u32())) }
		rp := [6]int{raw(), raw(), raw(), raw(), raw(), raw()}
		SetupShear(&rp)
		BlockWarp(d, raw(), p, &rp, raw(), raw(), raw(), raw(), raw(), raw(), raw())
		BlockWarpPixels(d16, raw(), p, &rp, raw(), raw(), raw(), raw(), raw(), raw(), raw(), raw())
	})
}

// FuzzWarpEstimation compares WarpEstimation and SetupShear with the
// arbitrary-precision spec transcription.
func FuzzWarpEstimation(f *testing.F) {
	f.Add([]byte{0})
	f.Add([]byte("\x05\x00\x00\x00\x03\x00\x00\x00\x10\x00\x00\x00\x20\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		skip32(t)
		r := &fuzzReader{b: data}
		bsize := r.n(BLOCK_SIZES)
		w4, h4 := Num_4x4_Blocks_Wide[bsize], Num_4x4_Blocks_High[bsize]
		miRow, miCol := r.n(1<<14), r.n(1<<14)
		mv := [2]int{r.signed(1 << 14), r.signed(1 << 14)}
		n := r.n(LEAST_SQUARES_SAMPLES_MAX + 1)
		midY := miRow*4 + h4*2 - 1
		midX := miCol*4 + w4*2 - 1
		spread := []int{16, 256, 2048, maxLSCoord - 1}[r.n(4)]
		cand := make([][4]int, n)
		for i := range cand {
			sy := midY*8 + r.signed(spread)
			sx := midX*8 + r.signed(spread)
			jit := []int{8, 64, 300}[r.n(3)]
			cand[i] = [4]int{sy, sx, sy + mv[0] + r.signed(jit), sx + mv[1] + r.signed(jit)}
		}
		wp, wv := refWarpEstimation(cand, w4, h4, miRow, miCol, mv)
		gp, gv := WarpEstimation(cand, w4*4, h4*4, miRow, miCol, mv)
		if wv != gv || (wv && wp != gp) {
			t.Fatalf("%v (bsize %d, mi %d,%d, mv %v): got %v %v, spec %v %v", cand, bsize, miRow, miCol, mv, gp, gv, wp, wv)
		}
		if wv {
			v1, a1, b1, g1, d1 := refSetupShear(&wp)
			a2, b2, g2, d2, v2 := SetupShear(&gp)
			if v1 != v2 || a1 != a2 || b1 != b2 || g1 != g2 || d1 != d2 {
				t.Fatalf("SetupShear(%v) mismatch", wp)
			}
		}
		raw := func() int { return int(int32(r.u32())) }
		rc := make([][4]int, r.n(12))
		for i := range rc {
			rc[i] = [4]int{raw(), raw(), raw(), raw()}
		}
		WarpEstimation(rc, raw(), raw(), raw(), raw(), [2]int{raw(), raw()})
	})
}

// FuzzMaskBlend compares the masks and blends with the spec for random
// sizes, values and roundings, and runs raw arguments.
func FuzzMaskBlend(f *testing.F) {
	f.Add([]byte{0})
	f.Add([]byte("\x07\x00\x00\x00\x09\x00\x00\x00\x01\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		r := &fuzzReader{b: data}
		bd := []int{8, 10, 12}[r.n(3)]
		w, h := 1+r.n(maxBlock), 1+r.n(maxBlock)
		subX, subY := r.n(2), r.n(2)
		post := r.n(8)
		maskType := r.n(2)
		mode := r.n(5)
		rng := r.rng()
		stride := w + r.n(3)
		p0 := randPred(rng, stride*h, bd, true)
		p1 := randPred(rng, stride*h, bd, true)
		P0, P1 := to2D(p0, stride, w, h), to2D(p1, stride, w, h)
		dst := make([]uint16, stride*h)
		fail := func(name string, i, j int) {
			t.Fatalf("%s %dx%d bd %d post %d sub %d,%d (%d,%d)", name, w, h, bd, post, subX, subY, j, i)
		}
		mask := make([]uint8, stride*h)
		DifferenceWeightMask(mask, stride, p0, p1, stride, w, h, maskType, bd, post)
		dm := refDiffWeight(P0, P1, w, h, maskType, bd, post)
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				if int(mask[i*stride+j]) != dm[i][j] {
					fail("DifferenceWeightMask", i, j)
				}
			}
		}
		if w <= 64 && h <= 64 {
			IntraModeVariantMask(mask, stride, w, h, mode)
			im := refIntraVariant(w, h, mode)
			for i := 0; i < h; i++ {
				for j := 0; j < w; j++ {
					if int(mask[i*stride+j]) != im[i][j] {
						fail("IntraModeVariantMask", i, j)
					}
				}
			}
		}
		// The spec's 2x2 branch also covers subX = 0, subY = 1 (no AV1
		// layout), which reads two mask columns per sample.
		mw, mh := w<<(subX|subY), h<<subY
		lm := make([]uint8, mw*mh)
		LM := make([][]int, mh)
		for i := range LM {
			LM[i] = make([]int, mw)
			for j := range LM[i] {
				v := rng.IntN(65)
				lm[i*mw+j] = uint8(v)
				LM[i][j] = v
			}
		}
		MaskBlendCompound(dst, stride, p0, p1, stride, lm, mw, w, h, subX, subY, post, bd)
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				m := refMaskValue(LM, j, i, subX, subY, false)
				if int(dst[i*stride+j]) != clip1(sRound2(m*P0[i][j]+(64-m)*P1[i][j], 6+post), bd) {
					fail("MaskBlendCompound", i, j)
				}
			}
		}
		intra := randPixels(rng, stride*h, bd)
		copy(dst, intra)
		MaskBlendInterIntraSub(dst, stride, p0, stride, lm, mw, w, h, subX, subY, post, bd)
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				m := refMaskValue(LM, j, i, subX, subY, false)
				pred0 := clip1(sRound2(P0[i][j], post), bd)
				if int(dst[i*stride+j]) != sRound2(m*int(intra[i*stride+j])+(64-m)*pred0, 6) {
					fail("MaskBlendInterIntraSub", i, j)
				}
			}
		}
		Average(dst, stride, p0, p1, stride, w, h, post, bd)
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				if int(dst[i*stride+j]) != clip1(sRound2(P0[i][j]+P1[i][j], 1+post), bd) {
					fail("Average", i, j)
				}
			}
		}
		fwd := r.n(17)
		DistWeighted(dst, stride, p0, p1, stride, w, h, fwd, 16-fwd, post, bd)
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				if int(dst[i*stride+j]) != clip1(sRound2(fwd*P0[i][j]+(16-fwd)*P1[i][j], 4+post), bd) {
					fail("DistWeighted", i, j)
				}
			}
		}

		raw := func() int { return int(int32(r.u32())) }
		s1, s2, s3 := r.n(3000), r.n(3000), r.n(3000)
		d16 := make([]uint16, s1)
		a32, b32 := make([]int32, s2), make([]int32, s3)
		m8 := make([]uint8, r.n(3000))
		MaskBlendCompound(d16, raw(), a32, b32, raw(), m8, raw(), raw(), raw(), raw(), raw(), raw(), raw())
		MaskBlendInterIntraSub(d16, raw(), a32, raw(), m8, raw(), raw(), raw(), raw(), raw(), raw(), raw())
		DifferenceWeightMask(m8, raw(), a32, b32, raw(), raw(), raw(), raw(), raw(), raw())
		IntraModeVariantMask(m8, raw(), raw(), raw(), raw())
		OverlapBlend(d16, raw(), d16, raw(), raw(), raw(), raw()&1 == 0)
		Round(d16, raw(), a32, raw(), raw(), raw(), raw(), raw())
		Average(d16, raw(), a32, b32, raw(), raw(), raw(), raw(), raw())
		DistWeighted(d16, raw(), a32, b32, raw(), raw(), raw(), raw(), raw(), raw(), raw())
		WedgeMask(raw(), raw(), raw())
	})
}
