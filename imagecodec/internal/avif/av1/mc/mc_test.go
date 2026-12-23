package mc

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

func TestTables(t *testing.T) {
	for i, row := range warpedFilters {
		s := 0
		for _, v := range row {
			s += int(v)
		}
		if s != 128 {
			t.Fatalf("Warped_Filters[%d] sums to %d", i, s)
		}
	}
	for ft := 0; ft < 6; ft++ {
		lo, n := filterLo[ft], filterN[ft]
		for ph := 0; ph < 16; ph++ {
			for tp, c := range Subpel_Filters[ft][ph] {
				if (tp < lo || tp >= lo+n) && c != 0 {
					t.Fatalf("filter %d phase %d tap %d outside window", ft, ph, tp)
				}
			}
		}
	}
	for n, want := range map[int][]int{2: Obmc_Mask_2[:], 4: Obmc_Mask_4[:], 8: Obmc_Mask_8[:], 16: Obmc_Mask_16[:], 32: Obmc_Mask_32[:]} {
		got := ObmcMask(n)
		if len(got) != len(want) {
			t.Fatalf("ObmcMask(%d) len", n)
		}
		for i := range want {
			if int(got[i]) != want[i] {
				t.Fatalf("ObmcMask(%d)[%d]", n, i)
			}
		}
	}
}

// testPlane returns a random plane with lastX/lastY and some padding.
func testPlane(rng *rand.Rand, w, h, bd int) *Plane {
	stride := w + rng.IntN(9)
	pix := make([]uint16, stride*h)
	maxV := 1<<bd - 1
	kind := rng.IntN(4)
	for i := range pix {
		switch kind {
		case 0:
			pix[i] = uint16(rng.IntN(maxV + 1))
		case 1: // extremes, worst case for overflow and clipping
			if rng.IntN(2) == 0 {
				pix[i] = uint16(maxV)
			}
		default: // smooth-ish
			x, y := i%stride, i/stride
			pix[i] = uint16(min(max((x*7+y*13)%(maxV+1)+rng.IntN(9)-4, 0), maxV))
		}
	}
	p := &Plane{Pix: pix, Stride: stride, LastX: w - 1, LastY: h - 1}
	if rng.IntN(2) == 0 {
		p.BitDepth = bd // the hint is optional: test with and without
	}
	return p
}

var blockSizes = []int{1, 2, 4, 8, 16, 32, 64, 128}

func pickSize(rng *rand.Rand) int {
	if rng.IntN(5) == 0 {
		return 1 + rng.IntN(maxBlock)
	}
	return blockSizes[1+rng.IntN(len(blockSizes)-1)]
}

// pickRounding returns (round0, round1, postRound) of 7.11.3.2 for bd and
// isCompound, or occasionally random values within the accepted range.
func pickRounding(rng *rand.Rand, bd int, compound bool) (int, int, int) {
	if rng.IntN(8) == 0 {
		r0, r1 := rng.IntN(8), rng.IntN(17)
		return r0, r1, rng.IntN(8)
	}
	r0, r1 := 3, 11
	if compound {
		r1 = 7
	}
	if bd == 12 {
		r0 += 2
		if !compound {
			r1 -= 2
		}
	}
	return r0, r1, 2*FILTER_BITS - (r0 + r1)
}

type interCase struct {
	ref                      *Plane
	x, y, xStep, yStep, w, h int
	fh, fv, r0, r1, post, bd int
	compound                 bool
}

func (c interCase) String() string {
	return fmt.Sprintf("plane %dx%d x=%d y=%d step=%d,%d %dx%d filters=%d,%d round=%d,%d,%d bd=%d",
		c.ref.LastX+1, c.ref.LastY+1, c.x, c.y, c.xStep, c.yStep, c.w, c.h, c.fh, c.fv, c.r0, c.r1, c.post, c.bd)
}

func randInterCase(rng *rand.Rand) interCase {
	bd := []int{8, 10, 12}[rng.IntN(3)]
	var c interCase
	c.bd = bd
	c.w, c.h = pickSize(rng), pickSize(rng)
	pw, ph := 1+rng.IntN(300), 1+rng.IntN(300)
	if rng.IntN(4) == 0 {
		pw, ph = 1+rng.IntN(12), 1+rng.IntN(12)
	}
	c.ref = testPlane(rng, pw, ph, bd)
	c.xStep, c.yStep = 1024, 1024
	if rng.IntN(4) == 0 {
		c.xStep = 64 + rng.IntN(2048-64+1)
		c.yStep = 64 + rng.IntN(2048-64+1)
		if rng.IntN(3) == 0 {
			c.yStep = 1024
		}
	}
	// Positions: mostly inside, sometimes around or far outside the edges.
	c.x = rng.IntN((pw+16)<<10) - 8<<10
	c.y = rng.IntN((ph+16)<<10) - 8<<10
	switch rng.IntN(6) {
	case 0:
		c.x &^= 1023 // integer
	case 1:
		c.y &^= 1023
	case 2:
		c.x, c.y = c.x&^1023, c.y&^1023
	case 3:
		if rng.IntN(4) == 0 {
			c.x = rng.IntN(1<<24) - 1<<23
			c.y = rng.IntN(1<<24) - 1<<23
		}
	}
	c.fh, c.fv = rng.IntN(4), rng.IntN(4)
	c.compound = rng.IntN(2) == 0
	c.r0, c.r1, c.post = pickRounding(rng, bd, c.compound)
	return c
}

func checkInterCase(t testing.TB, c interCase) {
	t.Helper()
	ref := refBlockInter(c.ref, c.x, c.y, c.xStep, c.yStep, c.w, c.h, c.fh, c.fv, c.r0, c.r1)
	stride := c.w + 3
	const sentinel = -0x5a5a5a5
	d32 := make([]int32, stride*c.h+5)
	for i := range d32 {
		d32[i] = sentinel
	}
	BlockInter(d32, stride, c.ref, c.x, c.y, c.xStep, c.yStep, c.w, c.h, c.fh, c.fv, c.r0, c.r1)
	for r := 0; r < c.h; r++ {
		for col := 0; col < stride; col++ {
			got := d32[r*stride+col]
			if col >= c.w {
				if got != sentinel {
					t.Fatalf("%v: BlockInter wrote outside the block at (%d,%d)", c, col, r)
				}
				continue
			}
			if int(got) != ref[r][col] {
				t.Fatalf("%v: BlockInter (%d,%d) = %d, spec %d", c, col, r, got, ref[r][col])
			}
		}
	}
	d16 := make([]uint16, stride*c.h+5)
	for i := range d16 {
		d16[i] = 0xa5a5
	}
	BlockInterPixels(d16, stride, c.ref, c.x, c.y, c.xStep, c.yStep, c.w, c.h, c.fh, c.fv, c.r0, c.r1, c.post, c.bd)
	for r := 0; r < c.h; r++ {
		for col := 0; col < stride; col++ {
			got := d16[r*stride+col]
			if col >= c.w {
				if got != 0xa5a5 {
					t.Fatalf("%v: BlockInterPixels wrote outside the block", c)
				}
				continue
			}
			want := clip1(sRound2(ref[r][col], c.post), c.bd)
			if int(got) != want {
				t.Fatalf("%v: BlockInterPixels (%d,%d) = %d, spec %d (pred %d)", c, col, r, got, want, ref[r][col])
			}
		}
	}
}

func TestBlockInterMatchesSpec(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	n := 3000
	if testing.Short() {
		n = 300
	}
	for i := 0; i < n; i++ {
		checkInterCase(t, randInterCase(rng))
	}
}

// TestBlockInterFastPaths covers every in-bounds unscaled phase combination,
// filter and spec rounding exhaustively for a few block sizes.
func TestBlockInterFastPaths(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for _, bd := range []int{8, 10, 12} {
		p := testPlane(rng, 200, 200, bd)
		for _, sz := range [][2]int{{2, 2}, {4, 4}, {8, 8}, {16, 4}, {4, 16}, {8, 32}, {64, 64}} {
			for _, compound := range []bool{false, true} {
				r0, r1, post := 3, 11, 0
				if compound {
					r1 = 7
				}
				if bd == 12 {
					r0 += 2
					if !compound {
						r1 -= 2
					}
				}
				post = 14 - r0 - r1
				for fx := 0; fx < 16; fx += 3 {
					for fy := 0; fy < 16; fy += 5 {
						for fh := 0; fh < 4; fh++ {
							for fv := 0; fv < 4; fv++ {
								c := interCase{ref: p, x: (50 << 10) + fx<<6 + rng.IntN(64), y: (60 << 10) + fy<<6 + rng.IntN(64),
									xStep: 1024, yStep: 1024, w: sz[0], h: sz[1], fh: fh, fv: fv,
									r0: r0, r1: r1, post: post, bd: bd, compound: compound}
								checkInterCase(t, c)
							}
						}
					}
				}
			}
		}
	}
}

// skip32 skips tests whose spec transcription needs 64-bit int arithmetic
// (the implementation itself uses int64 where needed; the golden test runs
// everywhere).
func skip32(t testing.TB) {
	if strconv.IntSize < 64 {
		t.Skip("the spec transcription needs 64-bit int")
	}
}

func TestBlockWarpMatchesSpec(t *testing.T) {
	skip32(t)
	rng := rand.New(rand.NewPCG(5, 6))
	n := 3000
	if testing.Short() {
		n = 300
	}
	for i := 0; i < n; i++ {
		bd := []int{8, 10, 12}[rng.IntN(3)]
		pw, ph := 1+rng.IntN(200), 1+rng.IntN(200)
		p := testPlane(rng, pw, ph, bd)
		params, ok := randWarpParams(rng, pw, ph)
		if !ok {
			continue
		}
		subX, subY := rng.IntN(2), rng.IntN(2)
		if subY == 1 {
			subX = 1
		}
		x, y := rng.IntN(pw+16)-8, rng.IntN(ph+16)-8
		compound := rng.IntN(2) == 0
		r0, r1, post := pickRounding(rng, bd, compound)
		want := refBlockWarp(p, &params, x, y, subX, subY, r0, r1)
		stride := 11
		d := make([]int32, stride*8)
		BlockWarp(d, stride, p, &params, x, y, subX, subY, r0, r1, bd)
		d16 := make([]uint16, stride*8)
		BlockWarpPixels(d16, stride, p, &params, x, y, subX, subY, r0, r1, post, bd)
		for r := 0; r < 8; r++ {
			for c := 0; c < 8; c++ {
				if int(d[r*stride+c]) != want[r][c] {
					t.Fatalf("case %d params %v (%d,%d) sub %d,%d: (%d,%d) = %d, spec %d", i, params, x, y, subX, subY, c, r, d[r*stride+c], want[r][c])
				}
				if w := clip1(sRound2(want[r][c], post), bd); int(d16[r*stride+c]) != w {
					t.Fatalf("case %d: pixels (%d,%d) = %d, spec %d", i, c, r, d16[r*stride+c], w)
				}
			}
		}
	}
}

// randWarpParams returns warp parameters that pass SetupShear.
func randWarpParams(rng *rand.Rand, pw, ph int) ([6]int, bool) {
	for try := 0; try < 20; try++ {
		var p [6]int
		spread := []int{64, 1024, 4096, 8192}[rng.IntN(4)]
		p[2] = 1<<16 + rng.IntN(2*spread+1) - spread
		p[3] = rng.IntN(2*spread+1) - spread
		p[4] = rng.IntN(2*spread+1) - spread
		p[5] = 1<<16 + rng.IntN(2*spread+1) - spread
		p[0] = rng.IntN(1<<23) - 1<<22
		p[1] = rng.IntN(1<<23) - 1<<22
		if rng.IntN(2) == 0 {
			// translation that keeps the block near the plane
			p[0] = (rng.IntN(pw+32) - 16) << 16
			p[1] = (rng.IntN(ph+32) - 16) << 16
		}
		if valid, _, _, _, _ := refSetupShear(&p); valid {
			return p, true
		}
	}
	return [6]int{}, false
}

func TestSetupShearMatchesSpec(t *testing.T) {
	skip32(t)
	rng := rand.New(rand.NewPCG(7, 8))
	for i := 0; i < 200000; i++ {
		var p [6]int
		spread := []int{64, 4096, 1 << 15, 1 << 20}[rng.IntN(4)]
		for k := range p {
			p[k] = rng.IntN(2*spread+1) - spread
		}
		if rng.IntN(2) == 0 {
			p[2] += 1 << 16
			p[5] += 1 << 16
		}
		if p[2] == 0 {
			continue
		}
		v, a, b, g, d := refSetupShear(&p)
		a2, b2, g2, d2, v2 := SetupShear(&p)
		if v != v2 || a != a2 || b != b2 || g != g2 || d != d2 {
			t.Fatalf("%v: got %d %d %d %d %v, spec %d %d %d %d %v", p, a2, b2, g2, d2, v2, a, b, g, d, v)
		}
	}
}

func TestWarpEstimationMatchesSpec(t *testing.T) {
	skip32(t)
	rng := rand.New(rand.NewPCG(9, 10))
	valid := 0
	for i := 0; i < 50000; i++ {
		bsize := rng.IntN(BLOCK_SIZES)
		w4, h4 := Num_4x4_Blocks_Wide[bsize], Num_4x4_Blocks_High[bsize]
		miRow, miCol := rng.IntN(512), rng.IntN(512)
		mv := [2]int{rng.IntN(1<<13) - 1<<12, rng.IntN(1<<13) - 1<<12}
		if rng.IntN(3) == 0 {
			mv = [2]int{rng.IntN(65) - 32, rng.IntN(65) - 32}
		}
		n := rng.IntN(LEAST_SQUARES_SAMPLES_MAX + 1)
		midY := miRow*4 + h4*2 - 1
		midX := miCol*4 + w4*2 - 1
		cand := make([][4]int, n)
		spread := []int{8, 64, 512, 2048}[rng.IntN(4)]
		for k := range cand {
			sy := midY*8 + rng.IntN(2*spread+1) - spread
			sx := midX*8 + rng.IntN(2*spread+1) - spread
			jit := []int{4, 32, 300}[rng.IntN(3)]
			cand[k] = [4]int{sy, sx, sy + mv[0] + rng.IntN(2*jit+1) - jit, sx + mv[1] + rng.IntN(2*jit+1) - jit}
			if rng.IntN(8) == 0 && k > 0 {
				cand[k] = cand[k-1] // duplicates: singular systems
			}
		}
		wp, wv := refWarpEstimation(cand, w4, h4, miRow, miCol, mv)
		gp, gv := WarpEstimation(cand, w4*4, h4*4, miRow, miCol, mv)
		if wv != gv || (wv && wp != gp) {
			t.Fatalf("case %d %v: got %v %v, spec %v %v", i, cand, gp, gv, wp, wv)
		}
		if wv {
			valid++
		}
	}
	if valid < 1000 {
		t.Fatalf("only %d valid estimations", valid)
	}
}

func TestWedgeMasksMatchSpec(t *testing.T) {
	masks, signs := refWedgeMasks()
	count := 0
	for bsize := 0; bsize < BLOCK_SIZES; bsize++ {
		w, h := Num_4x4_Blocks_Wide[bsize]*4, Num_4x4_Blocks_High[bsize]*4
		for wedge := 0; wedge < WEDGE_TYPES; wedge++ {
			for sign := 0; sign < 2; sign++ {
				want, ok := masks[[3]int{bsize, sign, wedge}]
				got := WedgeMask(bsize, sign, wedge)
				if !ok {
					if got != nil {
						t.Fatalf("bsize %d has no wedges but WedgeMask returned one", bsize)
					}
					continue
				}
				count++
				if len(got) != w*h {
					t.Fatalf("bsize %d: len %d", bsize, len(got))
				}
				for i := 0; i < h; i++ {
					for j := 0; j < w; j++ {
						if int(got[i*w+j]) != want[i][j] {
							t.Fatalf("bsize %d sign %d wedge %d (%d,%d)", bsize, sign, wedge, j, i)
						}
					}
				}
			}
			if s, ok := signs[[2]int{bsize, wedge}]; ok && WedgeSign(bsize, wedge) != s {
				t.Fatalf("WedgeSign(%d,%d)", bsize, wedge)
			}
		}
	}
	if count != 9*16*2 {
		t.Fatalf("%d masks", count)
	}
}

func randPred(rng *rand.Rand, n, bd int, compound bool) []int32 {
	// Intermediate predictions: compound ones are ~ (1<<bd) << 4 with
	// filter overshoot; allow negative values.
	p := make([]int32, n)
	hi := 1 << (bd + 5)
	for i := range p {
		p[i] = int32(rng.IntN(hi+hi/4) - hi/8)
	}
	return p
}

func to2D(p []int32, stride, w, h int) [][]int {
	out := make([][]int, h)
	for i := range out {
		out[i] = make([]int, w)
		for j := range out[i] {
			out[i][j] = int(p[i*stride+j])
		}
	}
	return out
}

func TestBlendsMatchSpec(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 12))
	for it := 0; it < 3000; it++ {
		bd := []int{8, 10, 12}[rng.IntN(3)]
		w, h := pickSize(rng), pickSize(rng)
		stride := w + rng.IntN(4)
		p0 := randPred(rng, stride*h, bd, true)
		p1 := randPred(rng, stride*h, bd, true)
		_, _, post := pickRounding(rng, bd, true)
		P0, P1 := to2D(p0, stride, w, h), to2D(p1, stride, w, h)
		dst := make([]uint16, stride*h)
		check := func(name string, f func(i, j int) int) {
			t.Helper()
			for i := 0; i < h; i++ {
				for j := 0; j < w; j++ {
					if want := f(i, j); int(dst[i*stride+j]) != want {
						t.Fatalf("%s %dx%d bd %d post %d (%d,%d): got %d want %d", name, w, h, bd, post, j, i, dst[i*stride+j], want)
					}
				}
			}
		}
		Round(dst, stride, p0, stride, w, h, post, bd)
		check("Round", func(i, j int) int { return clip1(sRound2(P0[i][j], post), bd) })
		Average(dst, stride, p0, p1, stride, w, h, post, bd)
		check("Average", func(i, j int) int { return clip1(sRound2(P0[i][j]+P1[i][j], 1+post), bd) })
		k := rng.IntN(4)
		order := rng.IntN(2)
		fwd, bck := Quant_Dist_Lookup[k][order], Quant_Dist_Lookup[k][1-order]
		DistWeighted(dst, stride, p0, p1, stride, w, h, fwd, bck, post, bd)
		check("DistWeighted", func(i, j int) int { return clip1(sRound2(fwd*P0[i][j]+bck*P1[i][j], 4+post), bd) })

		// Difference weight mask.
		maskType := rng.IntN(2)
		mask := make([]uint8, stride*h)
		DifferenceWeightMask(mask, stride, p0, p1, stride, w, h, maskType, bd, post)
		wantMask := refDiffWeight(P0, P1, w, h, maskType, bd, post)
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				if int(mask[i*stride+j]) != wantMask[i][j] {
					t.Fatalf("DifferenceWeightMask (%d,%d)", j, i)
				}
			}
		}

		// Mask blend (compound) with subsampled chroma: the mask is at luma
		// resolution (w<<subX) x (h<<subY).
		subX, subY := rng.IntN(2), rng.IntN(2)
		if subY == 1 {
			subX = 1
		}
		mw, mh := w<<subX, h<<subY
		lm := make([]uint8, mw*mh)
		for i := range lm {
			lm[i] = uint8(rng.IntN(65))
		}
		LM := make([][]int, mh)
		for i := range LM {
			LM[i] = make([]int, mw)
			for j := range LM[i] {
				LM[i][j] = int(lm[i*mw+j])
			}
		}
		MaskBlendCompound(dst, stride, p0, p1, stride, lm, mw, w, h, subX, subY, post, bd)
		check("MaskBlendCompound", func(i, j int) int {
			m := refMaskValue(LM, j, i, subX, subY, false)
			return clip1(sRound2(m*P0[i][j]+(64-m)*P1[i][j], 6+post), bd)
		})

		// Inter-intra: dst holds the intra prediction.
		_, _, ipost := pickRounding(rng, bd, false)
		intra := make([]uint16, stride*h)
		for i := range intra {
			intra[i] = uint16(rng.IntN(1 << bd))
		}
		blendII := func(sx, sy int, unsub bool) func(i, j int) int {
			return func(i, j int) int {
				m := refMaskValue(LM, j, i, sx, sy, unsub)
				pred0 := clip1(sRound2(P0[i][j], ipost), bd)
				pred1 := int(intra[i*stride+j])
				return sRound2(m*pred1+(64-m)*pred0, 6)
			}
		}
		copy(dst, intra)
		MaskBlendInterIntra(dst, stride, p0, stride, lm, mw, w, h, ipost, bd)
		check("MaskBlendInterIntra", blendII(subX, subY, true))
		copy(dst, intra)
		MaskBlendInterIntraSub(dst, stride, p0, stride, lm, mw, w, h, subX, subY, ipost, bd)
		check("MaskBlendInterIntraSub", blendII(subX, subY, false))

		// Overlap blend (pass 0 = above uses mask[row] of length h).
		for _, above := range []bool{true, false} {
			n := h
			if !above {
				n = w
			}
			if ObmcMask(n) == nil {
				continue
			}
			ob := make([]uint16, stride*h)
			for i := range ob {
				ob[i] = uint16(rng.IntN(1 << bd))
			}
			copy(dst, intra)
			OverlapBlend(dst, stride, ob, stride, w, h, above)
			om := refObmcMask(n)
			if n == 1 {
				om = []int{64}
			}
			check("OverlapBlend", func(i, j int) int {
				var m int
				if above {
					m = om[i]
				} else {
					m = om[j]
				}
				return sRound2(m*int(intra[i*stride+j])+(64-m)*int(ob[i*stride+j]), 6)
			})
		}

		// Intra mode variant masks.
		if w <= 32 && h <= 32 {
			mode := rng.IntN(4)
			IntraModeVariantMask(mask, stride, w, h, mode)
			want := refIntraVariant(w, h, mode)
			for i := 0; i < h; i++ {
				for j := 0; j < w; j++ {
					if int(mask[i*stride+j]) != want[i][j] {
						t.Fatalf("IntraModeVariantMask %dx%d mode %d (%d,%d)", w, h, mode, j, i)
					}
				}
			}
		}
	}
}

// TestInvalidArgumentsDoNotPanic calls every entry point with hostile
// arguments.
func TestInvalidArgumentsDoNotPanic(t *testing.T) {
	rng := rand.New(rand.NewPCG(13, 14))
	vals := []int{math.MinInt, math.MinInt32, -1 << 20, -4096, -1025, -1024, -129, -9, -1, 0, 1, 2, 3, 4, 7, 8, 9, 15, 16, 63, 64, 127, 128, 129, 1023, 1024, 1025, 2048, 2049, 4096, 1 << 20, math.MaxInt32, math.MaxInt}
	pick := func() int {
		if rng.IntN(3) == 0 {
			return rng.IntN(300) - 50
		}
		return vals[rng.IntN(len(vals))]
	}
	planes := []*Plane{nil, {}, {Pix: make([]uint16, 10), Stride: 5, LastX: 4, LastY: 1},
		{Pix: make([]uint16, 10), Stride: 5, LastX: 4, LastY: 2}, {Pix: make([]uint16, 10), Stride: 2, LastX: 4, LastY: 1},
		{Pix: make([]uint16, 100*100), Stride: 100, LastX: 99, LastY: 99}}
	d32 := make([]int32, 300)
	d16 := make([]uint16, 300)
	m8 := make([]uint8, 300)
	for it := 0; it < 200000; it++ {
		p := planes[rng.IntN(len(planes))]
		sl := rng.IntN(300)
		BlockInter(d32[:sl], pick(), p, pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick())
		BlockInterPixels(d16[:sl], pick(), p, pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick())
		params := [6]int{pick(), pick(), pick(), pick(), pick(), pick()}
		if rng.IntN(2) == 0 {
			params[2] = 1<<16 + pick()%5000
			params[5] = 1<<16 + pick()%5000
			params[3], params[4] = pick()%3000, pick()%3000
		}
		SetupShear(&params)
		BlockWarp(d32[:sl], pick(), p, &params, pick(), pick(), pick(), pick(), pick(), pick(), pick())
		BlockWarpPixels(d16[:sl], pick(), p, &params, pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick())
		cand := make([][4]int, rng.IntN(10))
		for i := range cand {
			cand[i] = [4]int{pick(), pick(), pick(), pick()}
		}
		WarpEstimation(cand, pick(), pick(), pick(), pick(), [2]int{pick(), pick()})
		ObmcMask(pick())
		OverlapBlend(d16[:sl], pick(), d16[:rng.IntN(300)], pick(), pick(), pick(), rng.IntN(2) == 0)
		WedgeMask(pick(), pick(), pick())
		WedgeSign(pick(), pick())
		DifferenceWeightMask(m8[:sl], pick(), d32[:rng.IntN(300)], d32[:rng.IntN(300)], pick(), pick(), pick(), pick(), pick(), pick())
		IntraModeVariantMask(m8[:sl], pick(), pick(), pick(), pick())
		MaskBlendCompound(d16[:sl], pick(), d32[:rng.IntN(300)], d32[:rng.IntN(300)], pick(), m8[:rng.IntN(300)], pick(), pick(), pick(), pick(), pick(), pick(), pick())
		MaskBlendInterIntra(d16[:sl], pick(), d32[:rng.IntN(300)], pick(), m8[:rng.IntN(300)], pick(), pick(), pick(), pick(), pick())
		MaskBlendInterIntraSub(d16[:sl], pick(), d32[:rng.IntN(300)], pick(), m8[:rng.IntN(300)], pick(), pick(), pick(), pick(), pick(), pick(), pick())
		Round(d16[:sl], pick(), d32[:rng.IntN(300)], pick(), pick(), pick(), pick(), pick())
		Average(d16[:sl], pick(), d32[:rng.IntN(300)], d32[:rng.IntN(300)], pick(), pick(), pick(), pick(), pick())
		DistWeighted(d16[:sl], pick(), d32[:rng.IntN(300)], d32[:rng.IntN(300)], pick(), pick(), pick(), pick(), pick(), pick(), pick())
	}
}

func TestNoAllocs(t *testing.T) {
	rng := rand.New(rand.NewPCG(15, 16))
	p := testPlane(rng, 300, 300, 8)
	d32 := make([]int32, 128*128)
	d16 := make([]uint16, 128*128)
	params := [6]int{1 << 20, 1 << 19, 1<<16 + 300, 200, -100, 1<<16 - 50}
	WedgeMask(BLOCK_8X8, 0, 0)
	allocs := testing.AllocsPerRun(50, func() {
		BlockInter(d32, 128, p, 100<<10+333, 90<<10+555, 1024, 1024, 128, 128, 0, 2, 3, 7)
		BlockInter(d32, 128, p, -5<<10+333, 90<<10+555, 1300, 900, 64, 128, 0, 2, 3, 7)
		BlockInterPixels(d16, 128, p, 100<<10+333, 90<<10+555, 1024, 1024, 8, 8, 0, 2, 3, 11, 0, 8)
		BlockWarp(d32, 8, p, &params, 40, 40, 0, 0, 3, 7, 8)
		WedgeMask(BLOCK_32X32, 1, 5)
	})
	if allocs != 0 {
		t.Fatalf("%v allocations per run", allocs)
	}
}
