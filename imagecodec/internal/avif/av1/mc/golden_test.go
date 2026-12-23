package mc

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Golden test against dav1d.
//
// testdata/dav1d_golden.txt holds one FNV-1a hash per group of cases; each
// hash covers the FINAL pixels (or warp parameters) dav1d's C code produces
// for the cases of that group: put_8tap / put_bilin (unscaled and scaled,
// with edge emulation for blocks reaching outside the reference plane),
// prep + avg / w_avg / mask, w_mask_444/422/420 followed by mask for the
// chroma planes, blend_h / blend_v (OBMC), blend with the inter-intra and
// wedge inter-intra masks of wedge.c, wedge compound with the luma and
// chroma wedge masks, warp_affine_8x8 / 8x8t driven like recon_tmpl.c's
// warp_affine (emu_edge at the frame edges), and dav1d_find_affine_int +
// dav1d_get_shear_params. dav1d's intermediate formats differ from the
// spec's (prep output = spec compound prediction - PREP_BIAS), so only final
// values are compared.
//
// The cases are generated here (fixed seeds). With MC_DUMP_DIR set, the
// test writes each group's cases to MC_DUMP_DIR/<group>.bin (a stream of
// little-endian int32: an op code and its parameters and arrays, see the
// gen* functions) and prints this package's hashes; a small C program
// built from dav1d's src/mc_tmpl.c (8 and 16 bpc), src/warpmv.c,
// src/wedge.c and src/tables.c reads those files and prints the dav1d
// hashes, which were stored in testdata/dav1d_golden.txt (dev tool, not in
// the repository; dav1d commit ef5e10c2).

const (
	opPut = 1 + iota
	opPutScaled
	opCompound
	opWMask
	opOBMC
	opInterIntra
	opWedgeCompound
	opWarp
	opAffine
)

type goldenCase struct {
	vals []int32 // serialized case for the C harness
	out  []int32 // our result
}

type goldenGroup struct {
	name  string
	cases []goldenCase
}

type ser struct{ v []int32 }

func (s *ser) put(xs ...int) {
	for _, x := range xs {
		s.v = append(s.v, int32(x))
	}
}

func (s *ser) put16(xs []uint16) {
	for _, x := range xs {
		s.v = append(s.v, int32(x))
	}
}

func (s *ser) put32(xs []int32) { s.v = append(s.v, xs...) }

func (s *ser) put8(xs []uint8) {
	for _, x := range xs {
		s.v = append(s.v, int32(x))
	}
}

func specRounding(bd int, compound bool) (r0, r1, post int) {
	r0, r1 = 3, 11
	if compound {
		r1 = 7
	}
	if bd == 12 {
		r0 += 2
		if !compound {
			r1 -= 2
		}
	}
	return r0, r1, 2*FILTER_BITS - r0 - r1
}

func pix16(p []uint16) []int32 {
	out := make([]int32, len(p))
	for i, v := range p {
		out[i] = int32(v)
	}
	return out
}

// goldenPlane returns a plane with natural-ish content: gradients, noise and
// extremes, so that clipping and the filter overshoot are exercised.
func goldenPlane(rng *rand.Rand, pw, ph, bd int) *Plane {
	pix := make([]uint16, pw*ph)
	maxV := 1<<bd - 1
	mode := rng.IntN(3)
	for y := 0; y < ph; y++ {
		for x := 0; x < pw; x++ {
			var v int
			switch mode {
			case 0:
				v = rng.IntN(maxV + 1)
			case 1:
				if (x/3+y/2)%2 == 0 {
					v = maxV
				}
			default:
				v = (x*maxV/(pw+1) + y*maxV/(ph+1)) / 2
				v += rng.IntN(maxV/8+1) - maxV/16
			}
			pix[y*pw+x] = uint16(min(max(v, 0), maxV))
		}
	}
	return &Plane{Pix: pix, Stride: pw, LastX: pw - 1, LastY: ph - 1, BitDepth: bd}
}

var goldenSizes = []int{2, 4, 8, 16, 32, 64, 128}

func goldenFilters(rng *rand.Rand) (int, int) {
	if rng.IntN(10) == 0 {
		return Bilinear, Bilinear
	}
	return rng.IntN(3), rng.IntN(3)
}

func genPut(rng *rand.Rand, bd int, scaled bool) goldenCase {
	w := goldenSizes[rng.IntN(len(goldenSizes))]
	h := goldenSizes[rng.IntN(len(goldenSizes))]
	if scaled && w == 128 && h == 128 && rng.IntN(2) == 0 {
		h = 64
	}
	fh, fv := goldenFilters(rng)
	pw, ph := w+1+rng.IntN(40), h+1+rng.IntN(40)
	p := goldenPlane(rng, pw, ph, bd)
	r0, r1, post := specRounding(bd, false)
	var s ser
	dst := make([]uint16, w*h)
	if !scaled {
		ix, iy := rng.IntN(pw+16)-8-w/2, rng.IntN(ph+16)-8-h/2
		mx, my := rng.IntN(16), rng.IntN(16)
		if rng.IntN(4) == 0 {
			mx = 0
		}
		if rng.IntN(4) == 0 {
			my = 0
		}
		s.put(opPut, bd, w, h, fh, fv, ix, iy, mx, my, pw, ph)
		BlockInterPixels(dst, w, p, ix<<10+mx<<6, iy<<10+my<<6, 1024, 1024, w, h, fh, fv, r0, r1, post, bd)
	} else {
		dx, dy := 512+rng.IntN(1537), 512+rng.IntN(1537)
		posx := rng.IntN((pw+16)<<10) - 8<<10 - w*dx/2
		posy := rng.IntN((ph+16)<<10) - 8<<10 - h*dy/2
		s.put(opPutScaled, bd, w, h, fh, fv, posx, posy, dx, dy, pw, ph)
		BlockInterPixels(dst, w, p, posx, posy, dx, dy, w, h, fh, fv, r0, r1, post, bd)
	}
	s.put16(p.Pix)
	return goldenCase{vals: s.v, out: pix16(dst)}
}

func genCompound(rng *rand.Rand, bd int) goldenCase {
	w := goldenSizes[1+rng.IntN(len(goldenSizes)-1)]
	h := goldenSizes[1+rng.IntN(len(goldenSizes)-1)]
	kind := rng.IntN(3)
	weight := []int{9, 11, 12, 13, 7, 5, 4, 3}[rng.IntN(8)]
	pw, ph := w+8+rng.IntN(40), h+8+rng.IntN(40)
	p := goldenPlane(rng, pw, ph, bd)
	r0, r1, post := specRounding(bd, true)
	fh, fv := goldenFilters(rng)
	var s ser
	s.put(opCompound, bd, w, h, kind, weight)
	preds := [2][]int32{make([]int32, w*h), make([]int32, w*h)}
	for i := 0; i < 2; i++ {
		dx, dy := 1024, 1024
		var posx, posy int
		if rng.IntN(4) == 0 {
			dx, dy = 600+rng.IntN(1449), 600+rng.IntN(1449)
			posx = rng.IntN((pw+8)<<10) - 4<<10 - w*dx/2
			posy = rng.IntN((ph+8)<<10) - 4<<10 - h*dy/2
		} else {
			posx = (rng.IntN(pw+8)-4-w/2)<<10 + rng.IntN(16)<<6
			posy = (rng.IntN(ph+8)-4-h/2)<<10 + rng.IntN(16)<<6
		}
		s.put(fh, fv, posx, posy, dx, dy)
		BlockInter(preds[i], w, p, posx, posy, dx, dy, w, h, fh, fv, r0, r1)
	}
	s.put(pw, ph)
	s.put16(p.Pix)
	dst := make([]uint16, w*h)
	switch kind {
	case 0:
		Average(dst, w, preds[0], preds[1], w, w, h, post, bd)
	case 1:
		DistWeighted(dst, w, preds[0], preds[1], w, w, h, weight, 16-weight, post, bd)
	case 2:
		mask := make([]uint8, w*h)
		for i := range mask {
			mask[i] = uint8(rng.IntN(65))
		}
		s.put8(mask)
		MaskBlendCompound(dst, w, preds[0], preds[1], w, mask, w, w, h, 0, 0, post, bd)
	}
	return goldenCase{vals: s.v, out: pix16(dst)}
}

// compoundPreds returns n random compound predictions in the spec format
// (pixel << (14 - r0 - r1) plus filter overshoot).
func compoundPreds(rng *rand.Rand, n, bd int) []int32 {
	_, _, post := specRounding(bd, true)
	maxV := 1<<bd - 1
	p := make([]int32, n)
	base := rng.IntN(maxV + 1)
	for i := range p {
		v := base + rng.IntN(maxV/4+1) - maxV/8
		if rng.IntN(4) == 0 {
			v = rng.IntN(maxV + 1)
		}
		v = v<<post + rng.IntN(1<<post)
		if rng.IntN(50) == 0 {
			v = -rng.IntN(1 << (post + 4)) // overshoot below 0
		}
		if rng.IntN(50) == 0 {
			v = (maxV+1)<<post + rng.IntN(1<<(post+4))
		}
		p[i] = int32(v)
	}
	return p
}

func genWMask(rng *rand.Rand, bd int) goldenCase {
	w := goldenSizes[2+rng.IntN(len(goldenSizes)-2)] // >= 8
	h := goldenSizes[2+rng.IntN(len(goldenSizes)-2)]
	ss := rng.IntN(3) // 0 = 444, 1 = 422, 2 = 420
	subX, subY := 0, 0
	if ss > 0 {
		subX = 1
	}
	if ss == 2 {
		subY = 1
	}
	sign := rng.IntN(2)
	p0 := compoundPreds(rng, w*h, bd)
	p1 := compoundPreds(rng, w*h, bd)
	cw, ch := w>>subX, h>>subY
	c0 := compoundPreds(rng, cw*ch, bd)
	c1 := compoundPreds(rng, cw*ch, bd)
	var s ser
	s.put(opWMask, bd, w, h, ss, sign)
	s.put32(p0)
	s.put32(p1)
	s.put(cw, ch)
	s.put32(c0)
	s.put32(c1)
	_, _, post := specRounding(bd, true)
	mask := make([]uint8, w*h)
	DifferenceWeightMask(mask, w, p0, p1, w, w, h, sign, bd, post)
	dst := make([]uint16, w*h)
	MaskBlendCompound(dst, w, p0, p1, w, mask, w, w, h, 0, 0, post, bd)
	cdst := make([]uint16, cw*ch)
	MaskBlendCompound(cdst, cw, c0, c1, cw, mask, w, cw, ch, subX, subY, post, bd)
	return goldenCase{vals: s.v, out: append(pix16(dst), pix16(cdst)...)}
}

func randPixels(rng *rand.Rand, n, bd int) []uint16 {
	p := make([]uint16, n)
	for i := range p {
		p[i] = uint16(rng.IntN(1 << bd))
	}
	return p
}

func genOBMC(rng *rand.Rand, bd int) goldenCase {
	above := rng.IntN(2)
	var w, h int
	if above == 1 {
		w = goldenSizes[rng.IntN(len(goldenSizes))]
		h = []int{2, 4, 8, 16, 32}[rng.IntN(5)]
	} else {
		w = []int{2, 4, 8, 16, 32}[rng.IntN(5)]
		h = goldenSizes[rng.IntN(len(goldenSizes))]
	}
	dst := randPixels(rng, w*h, bd)
	tmp := randPixels(rng, w*h, bd)
	var s ser
	s.put(opOBMC, bd, w, h, above)
	s.put16(dst)
	s.put16(tmp)
	OverlapBlend(dst, w, tmp, w, w, h, above == 1)
	return goldenCase{vals: s.v, out: pix16(dst)}
}

var interIntraSizes = []int{BLOCK_8X8, BLOCK_8X16, BLOCK_16X8, BLOCK_16X16, BLOCK_16X32, BLOCK_32X16, BLOCK_32X32}

func genInterIntra(rng *rand.Rand, bd int) goldenCase {
	bsize := interIntraSizes[rng.IntN(len(interIntraSizes))]
	ss := rng.IntN(3)
	plane := rng.IntN(2)
	subX, subY := 0, 0
	if plane == 1 && ss > 0 {
		subX = 1
	}
	if plane == 1 && ss == 2 {
		subY = 1
	}
	lw, lh := 4*Num_4x4_Blocks_Wide[bsize], 4*Num_4x4_Blocks_High[bsize]
	w, h := lw>>subX, lh>>subY
	wedge := rng.IntN(2)
	mode := rng.IntN(4)
	idx := rng.IntN(16)
	inter := randPixels(rng, w*h, bd)
	intra := randPixels(rng, w*h, bd)
	var s ser
	s.put(opInterIntra, bd, bsize, ss, plane, wedge, mode, idx)
	s.put16(inter)
	s.put16(intra)
	dst := append([]uint16(nil), intra...)
	if wedge == 1 {
		MaskBlendInterIntraSub(dst, w, pix16(inter), w, WedgeMask(bsize, 0, idx), lw, w, h, subX, subY, 0, bd)
	} else {
		mask := make([]uint8, w*h)
		IntraModeVariantMask(mask, w, w, h, mode)
		MaskBlendInterIntra(dst, w, pix16(inter), w, mask, w, w, h, 0, bd)
	}
	return goldenCase{vals: s.v, out: pix16(dst)}
}

var wedgeSizes = []int{BLOCK_8X8, BLOCK_8X16, BLOCK_16X8, BLOCK_16X16, BLOCK_16X32, BLOCK_32X16, BLOCK_32X32, BLOCK_8X32, BLOCK_32X8}

func genWedgeCompound(rng *rand.Rand, bd int) goldenCase {
	bsize := wedgeSizes[rng.IntN(len(wedgeSizes))]
	ss := rng.IntN(3)
	plane := rng.IntN(2)
	subX, subY := 0, 0
	if plane == 1 && ss > 0 {
		subX = 1
	}
	if plane == 1 && ss == 2 {
		subY = 1
	}
	lw, lh := 4*Num_4x4_Blocks_Wide[bsize], 4*Num_4x4_Blocks_High[bsize]
	w, h := lw>>subX, lh>>subY
	sign, idx := rng.IntN(2), rng.IntN(16)
	p0 := compoundPreds(rng, w*h, bd)
	p1 := compoundPreds(rng, w*h, bd)
	var s ser
	s.put(opWedgeCompound, bd, bsize, ss, plane, sign, idx)
	s.put32(p0)
	s.put32(p1)
	_, _, post := specRounding(bd, true)
	dst := make([]uint16, w*h)
	MaskBlendCompound(dst, w, p0, p1, w, WedgeMask(bsize, sign, idx), lw, w, h, subX, subY, post, bd)
	return goldenCase{vals: s.v, out: pix16(dst)}
}

func genWarp(rng *rand.Rand, bd int) goldenCase {
	compound := rng.IntN(2)
	ss := rng.IntN(3)
	plane := rng.IntN(2)
	subX, subY := 0, 0
	if plane == 1 && ss > 0 {
		subX = 1
	}
	if plane == 1 && ss == 2 {
		subY = 1
	}
	// Luma block size with chroma dimensions that are multiples of 8.
	bw := []int{16, 32, 64}[rng.IntN(3)]
	bh := []int{16, 32, 64}[rng.IntN(3)]
	W, H := 40+rng.IntN(120), 40+rng.IntN(120)
	bx4, by4 := rng.IntN(W/4+1), rng.IntN(H/4+1)
	bx4 &^= 3 // keep chroma positions on whole samples
	by4 &^= 3
	var params [6]int
	ok := false
	for !ok {
		spread := []int{256, 2048, 6000}[rng.IntN(3)]
		params[2] = 1<<16 + rng.IntN(2*spread+1) - spread
		params[3] = rng.IntN(2*spread+1) - spread
		params[4] = rng.IntN(2*spread+1) - spread
		params[5] = 1<<16 + rng.IntN(2*spread+1) - spread
		params[0] = (rng.IntN(64) - 32) << 16
		params[1] = (rng.IntN(64) - 32) << 16
		params[0] += rng.IntN(1 << 16)
		params[1] += rng.IntN(1 << 16)
		_, _, _, _, ok = SetupShear(&params)
	}
	pw, ph := (W+subX)>>subX, (H+subY)>>subY
	p := goldenPlane(rng, pw, ph, bd)
	var s ser
	s.put(opWarp, bd, compound, subX, subY, bx4, by4, bw, bh)
	s.put(params[:]...)
	s.put(W, H)
	s.put16(p.Pix)
	w, h := bw>>subX, bh>>subY
	dst := make([]uint16, w*h)
	r0, r1, post := specRounding(bd, compound == 1)
	tmp := make([]int32, 64)
	for y8 := 0; y8 < h; y8 += 8 {
		for x8 := 0; x8 < w; x8 += 8 {
			x, y := (bx4*4)>>subX+x8, (by4*4)>>subY+y8
			if compound == 1 {
				BlockWarp(tmp, 8, p, &params, x, y, subX, subY, r0, r1, bd)
				Average(dst[y8*w+x8:], w, tmp, tmp, 8, 8, 8, post, bd)
			} else {
				BlockWarpPixels(dst[y8*w+x8:], w, p, &params, x, y, subX, subY, r0, r1, post, bd)
			}
		}
	}
	return goldenCase{vals: s.v, out: pix16(dst)}
}

func genAffine(rng *rand.Rand) goldenCase {
	bsize := rng.IntN(BLOCK_SIZES)
	bw4, bh4 := Num_4x4_Blocks_Wide[bsize], Num_4x4_Blocks_High[bsize]
	bx4, by4 := rng.IntN(400), rng.IntN(400)
	mv := [2]int{rng.IntN(2049) - 1024, rng.IntN(2049) - 1024}
	np := 1 + rng.IntN(LEAST_SQUARES_SAMPLES_MAX)
	midY := by4*4 + bh4*2 - 1
	midX := bx4*4 + bw4*2 - 1
	cand := make([][4]int, np)
	// A smooth motion field (affine-ish) with noise.
	a := [4]int{rng.IntN(129) - 64, rng.IntN(129) - 64, rng.IntN(129) - 64, rng.IntN(129) - 64}
	for i := range cand {
		dy := (rng.IntN(2*bh4+3) - bh4 - 1) * 4 * 8
		dx := (rng.IntN(2*bw4+3) - bw4 - 1) * 4 * 8
		sy, sx := midY*8+dy, midX*8+dx
		ty := sy + mv[0] + (a[0]*dy+a[1]*dx)/512 + rng.IntN(9) - 4
		tx := sx + mv[1] + (a[2]*dy+a[3]*dx)/512 + rng.IntN(9) - 4
		if rng.IntN(10) == 0 {
			tx += rng.IntN(600) - 300 // outlier, dropped by LS_MV_MAX
		}
		cand[i] = [4]int{sy, sx, ty, tx}
	}
	var s ser
	s.put(opAffine, bw4, bh4, bx4, by4, mv[0], mv[1], np)
	for _, c := range cand {
		s.put(c[:]...)
	}
	params, valid := WarpEstimation(cand, bw4*4, bh4*4, by4, bx4, mv)
	out := make([]int32, 12)
	if valid {
		out[0] = 1
		for i := range params {
			out[1+i] = int32(params[i])
		}
		al, be, ga, de, ok := SetupShear(&params)
		if ok {
			out[7] = 1
			out[8], out[9], out[10], out[11] = int32(al), int32(be), int32(ga), int32(de)
		}
	}
	return goldenCase{vals: s.v, out: out}
}

func goldenGroups() []goldenGroup {
	var groups []goldenGroup
	add := func(name string, n int, seed uint64, gen func(*rand.Rand) goldenCase) {
		rng := rand.New(rand.NewPCG(seed, 0x6d63))
		g := goldenGroup{name: name}
		for i := 0; i < n; i++ {
			g.cases = append(g.cases, gen(rng))
		}
		groups = append(groups, g)
	}
	for i, bd := range []int{8, 10, 12} {
		bd := bd
		s := uint64(100 * (i + 1))
		add(fmt.Sprintf("put-%d", bd), 400, s+1, func(r *rand.Rand) goldenCase { return genPut(r, bd, false) })
		add(fmt.Sprintf("putscaled-%d", bd), 200, s+2, func(r *rand.Rand) goldenCase { return genPut(r, bd, true) })
		add(fmt.Sprintf("compound-%d", bd), 300, s+3, func(r *rand.Rand) goldenCase { return genCompound(r, bd) })
		add(fmt.Sprintf("wmask-%d", bd), 200, s+4, func(r *rand.Rand) goldenCase { return genWMask(r, bd) })
		add(fmt.Sprintf("obmc-%d", bd), 200, s+5, func(r *rand.Rand) goldenCase { return genOBMC(r, bd) })
		add(fmt.Sprintf("interintra-%d", bd), 300, s+6, func(r *rand.Rand) goldenCase { return genInterIntra(r, bd) })
		add(fmt.Sprintf("wedge-%d", bd), 300, s+7, func(r *rand.Rand) goldenCase { return genWedgeCompound(r, bd) })
		add(fmt.Sprintf("warp-%d", bd), 300, s+8, func(r *rand.Rand) goldenCase { return genWarp(r, bd) })
	}
	add("affine", 3000, 999, genAffine)
	return groups
}

func fnv32s(h uint64, vals []int32) uint64 {
	for _, v := range vals {
		u := uint32(v)
		for k := 0; k < 4; k++ {
			h ^= uint64(u & 0xff)
			h *= 0x100000001b3
			u >>= 8
		}
	}
	return h
}

func TestMatchesDav1d(t *testing.T) {
	groups := goldenGroups()
	dump := os.Getenv("MC_DUMP_DIR")
	got := map[string]uint64{}
	for _, g := range groups {
		h := uint64(0xcbf29ce484222325)
		var buf []byte
		for _, c := range g.cases {
			h = fnv32s(h, c.out)
			if dump != "" {
				for _, v := range c.vals {
					buf = binary.LittleEndian.AppendUint32(buf, uint32(v))
				}
			}
		}
		got[g.name] = h
		// Guard against degenerate generators (e.g. every block clamped to
		// one edge sample): the outputs must be varied.
		distinct := map[int32]bool{}
		for _, c := range g.cases {
			for _, v := range c.out {
				if len(distinct) < 200 {
					distinct[v] = true
				}
			}
		}
		if len(distinct) < 200 {
			t.Errorf("group %s: only %d distinct output values", g.name, len(distinct))
		}
		if dump != "" {
			if err := os.WriteFile(filepath.Join(dump, g.name+".bin"), buf, 0o644); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("%s %016x\n", g.name, h)
		}
	}
	f, err := os.Open("testdata/dav1d_golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	seen := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var name string
		var want uint64
		if _, err := fmt.Sscanf(line, "%s %x", &name, &want); err != nil {
			t.Fatalf("bad line %q", line)
		}
		h, ok := got[name]
		if !ok {
			t.Errorf("unknown group %s", name)
			continue
		}
		seen++
		if h != want {
			t.Errorf("group %s: hash %016x, dav1d %016x", name, h, want)
		}
	}
	if seen != len(groups) {
		t.Errorf("%d of %d groups have golden hashes", seen, len(groups))
	}
}
