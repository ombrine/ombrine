package post

import (
	"fmt"
	"math/rand"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// genOpts selects which tools a generated test frame uses.
type genOpts struct {
	w, h         int
	upW          int // upscaled width (0: no superres)
	bitDepth     int
	subX, subY   int
	mono         bool
	lf, cdef, lr bool
	inter        bool // random inter blocks, skips and mode deltas
	deltaLF      bool
	seg          bool
	lrType       int // FrameRestorationType for all planes (0: random per plane)
	flat         bool
}

// blockSizeOf returns the BLOCK_* value with the given size in 4x4 units.
func blockSizeOf(w4, h4 int) int {
	for b := 0; b < BLOCK_SIZES; b++ {
		if Num_4x4_Blocks_Wide[b] == w4 && Num_4x4_Blocks_High[b] == h4 {
			return b
		}
	}
	return -1
}

func txSizeOf(w, h int) int {
	for t := 0; t < TX_SIZES_ALL; t++ {
		if Tx_Width[t] == w && Tx_Height[t] == h {
			return t
		}
	}
	return -1
}

// genFrame builds a random but structurally plausible frame: a random block
// partition with tiled transform blocks, a smooth picture with per-block
// offsets and noise (so that all loop filter branches are taken), and random
// filter parameters within the ranges the bitstream syntax allows.
func genFrame(rng *rand.Rand, o genOpts) *Frame {
	f := &Frame{
		FrameWidth:    o.w,
		FrameHeight:   o.h,
		UpscaledWidth: o.w,
		BitDepth:      o.bitDepth,
		SubsamplingX:  o.subX,
		SubsamplingY:  o.subY,
		NumPlanes:     3,
	}
	if o.mono {
		f.NumPlanes = 1
		f.SubsamplingX, f.SubsamplingY = 1, 1
	}
	if o.upW != 0 {
		f.UseSuperres = true
		f.UpscaledWidth = o.upW
	}
	f.MiCols = 2 * ((o.w + 7) >> 3)
	f.MiRows = 2 * ((o.h + 7) >> 3)
	n := f.MiRows * f.MiCols
	f.MiSizes = make([]uint8, n)
	f.Skips = make([]uint8, n)
	f.LoopfilterTxSizes[0] = make([]uint8, n)
	cw, ch := f.MiCols>>f.SubsamplingX, f.MiRows>>f.SubsamplingY
	f.LoopfilterTxSizes[1] = make([]uint8, cw*ch)
	if o.inter {
		f.RefFrame0 = make([]int8, n)
		f.YModes = make([]uint8, n)
	}
	if o.seg {
		f.SegmentIds = make([]uint8, n)
	}
	if o.deltaLF {
		for i := range f.DeltaLFs {
			f.DeltaLFs[i] = make([]int8, n)
		}
	}
	// Partition: recursive split of 64x64 squares.
	var place func(r, c, size4 int)
	setBlock := func(r, c, w4, h4 int) {
		bs := blockSizeOf(w4, h4)
		skip := uint8(0)
		if o.inter && rng.Intn(3) == 0 {
			skip = 1
		}
		ref := int8(0)
		mode := uint8(rng.Intn(13))
		if o.inter && rng.Intn(2) == 0 {
			ref = int8(1 + rng.Intn(7))
			mode = uint8(13 + rng.Intn(12))
		}
		seg := uint8(rng.Intn(8))
		var dl [4]int8
		for i := range dl {
			dl[i] = int8(rng.Intn(31) - 15)
		}
		// Luma transform: random size fitting the block.
		var cands []int
		for t := 0; t < TX_SIZES_ALL; t++ {
			if Tx_Width[t] <= w4*4 && Tx_Height[t] <= h4*4 && (rng.Intn(2) == 0 || len(cands) == 0) {
				cands = append(cands, t)
			}
		}
		tx := cands[rng.Intn(len(cands))]
		for y := 0; y < h4; y++ {
			for x := 0; x < w4; x++ {
				rr, cc := r+y, c+x
				if rr >= f.MiRows || cc >= f.MiCols {
					continue
				}
				mi := rr*f.MiCols + cc
				f.MiSizes[mi] = uint8(bs)
				f.Skips[mi] = skip
				if f.RefFrame0 != nil {
					f.RefFrame0[mi] = ref
					f.YModes[mi] = mode
				}
				if f.SegmentIds != nil {
					f.SegmentIds[mi] = seg
				}
				if o.deltaLF {
					for i := range dl {
						f.DeltaLFs[i][mi] = dl[i]
					}
				}
				f.LoopfilterTxSizes[0][mi] = uint8(tx)
			}
		}
		// Chroma transform: the largest size fitting the chroma block, capped
		// at 32 (as get_tx_size does).
		pw := max(4, (w4*4)>>f.SubsamplingX)
		ph := max(4, (h4*4)>>f.SubsamplingY)
		ctx := txSizeOf(min(pw, 32), min(ph, 32))
		if ctx < 0 {
			ctx = txSizeOf(min(pw, ph, 32), min(pw, ph, 32))
		}
		cr0, cc0 := r>>f.SubsamplingY, c>>f.SubsamplingX
		for y := 0; y < ph/4; y++ {
			for x := 0; x < pw/4; x++ {
				if cr0+y < ch && cc0+x < cw {
					f.LoopfilterTxSizes[1][(cr0+y)*cw+cc0+x] = uint8(ctx)
				}
			}
		}
	}
	place = func(r, c, size4 int) {
		if r >= f.MiRows || c >= f.MiCols {
			return
		}
		if size4 > 1 && (rng.Intn(3) == 0 || size4 == 16 && rng.Intn(2) == 0) {
			h := size4 / 2
			place(r, c, h)
			place(r, c+h, h)
			place(r+h, c, h)
			place(r+h, c+h, h)
			return
		}
		switch rng.Intn(4) {
		case 0:
			if size4 > 1 {
				setBlock(r, c, size4, size4/2)
				setBlock(r+size4/2, c, size4, size4/2)
				return
			}
		case 1:
			if size4 > 1 && Subsampled_Size[blockSizeOf(size4/2, size4)][f.SubsamplingX][f.SubsamplingY] != BLOCK_INVALID {
				setBlock(r, c, size4/2, size4)
				setBlock(r, c+size4/2, size4/2, size4)
				return
			}
		}
		setBlock(r, c, size4, size4)
	}
	for r := 0; r < f.MiRows; r += 16 {
		for c := 0; c < f.MiCols; c += 16 {
			place(r, c, 16)
		}
	}
	// Pixels.
	pixMax := (1 << o.bitDepth) - 1
	for p := 0; p < f.NumPlanes; p++ {
		subX, subY := f.planeSub(p)
		w, h := PlaneLayout(f.MiRows, f.MiCols, subX, subY, p)
		stride := w + rng.Intn(9)
		f.Stride[p] = stride
		f.CurrFrame[p] = make([]uint16, (h-1)*stride+w+rng.Intn(5))
		gx, gy := rng.Float64()*3, rng.Float64()*3
		base := rng.Intn(pixMax/2) + pixMax/4
		amp := 1 + rng.Intn(3)
		if !o.flat {
			amp = 1 + rng.Intn(1<<uint(o.bitDepth-5))
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				bo := ((x>>3)*7 + (y>>3)*13) % 5
				v := base + int(gx*float64(x)) + int(gy*float64(y)) + bo*amp + rng.Intn(amp+1)
				if rng.Intn(50) == 0 {
					v += rng.Intn(pixMax/4) - pixMax/8
				}
				f.CurrFrame[p][y*stride+x] = uint16(clip3(0, pixMax, v))
			}
		}
	}
	// Loop filter parameters.
	if o.lf {
		for i := range f.LoopFilterLevel {
			f.LoopFilterLevel[i] = rng.Intn(64)
		}
		if rng.Intn(4) == 0 {
			f.LoopFilterLevel[rng.Intn(2)] = 0
		}
		f.LoopFilterSharpness = rng.Intn(8)
		f.LoopFilterDeltaEnabled = rng.Intn(2) == 0
		for i := range f.LoopFilterRefDeltas {
			f.LoopFilterRefDeltas[i] = rng.Intn(127) - 63
		}
		for i := range f.LoopFilterModeDeltas {
			f.LoopFilterModeDeltas[i] = rng.Intn(127) - 63
		}
		if o.deltaLF {
			f.DeltaLfPresent = true
			f.DeltaLfMulti = rng.Intn(2) == 0
		}
		if o.seg {
			f.SegmentationEnabled = true
			for s := 0; s < MAX_SEGMENTS; s++ {
				for k := SEG_LVL_ALT_LF_Y_V; k < SEG_LVL_ALT_LF_Y_V+4; k++ {
					f.FeatureEnabled[s][k] = rng.Intn(2) == 0
					f.FeatureData[s][k] = rng.Intn(127) - 63
				}
			}
		}
	}
	if o.cdef {
		f.CdefEnabled = true
		f.CdefDamping = 3 + rng.Intn(4)
		f.CdefBits = rng.Intn(4)
		sec := func() int {
			s := rng.Intn(4)
			if s == 3 {
				s = 4
			}
			return s
		}
		for i := 0; i < 8; i++ {
			f.CdefYPriStrength[i] = rng.Intn(16)
			f.CdefYSecStrength[i] = sec()
			f.CdefUVPriStrength[i] = rng.Intn(16)
			f.CdefUVSecStrength[i] = sec()
		}
		f.CdefIdx = make([]int8, CdefRows(f.MiRows)*CdefCols(f.MiCols))
		for i := range f.CdefIdx {
			f.CdefIdx[i] = int8(rng.Intn(1<<f.CdefBits+1) - 1)
		}
	}
	if o.lr {
		lrUnitShift := rng.Intn(3)
		uvShift := 0
		if f.SubsamplingX == 1 && f.SubsamplingY == 1 {
			uvShift = rng.Intn(2)
		}
		f.LoopRestorationSize[0] = RESTORATION_TILESIZE_MAX >> (2 - lrUnitShift)
		f.LoopRestorationSize[1] = f.LoopRestorationSize[0] >> uvShift
		f.LoopRestorationSize[2] = f.LoopRestorationSize[0] >> uvShift
		for p := 0; p < f.NumPlanes; p++ {
			t := o.lrType
			if t == 0 {
				t = 1 + rng.Intn(3)
			}
			f.FrameRestorationType[p] = t
			subX, subY := f.planeSub(p)
			ur, uc := LrUnitDims(f.LoopRestorationSize[p], f.FrameHeight, f.UpscaledWidth, subX, subY)
			f.LrUnits[p] = make([]LrUnit, ur*uc)
			for i := range f.LrUnits[p] {
				u := &f.LrUnits[p][i]
				switch t {
				case RESTORE_WIENER:
					u.Type = uint8(RESTORE_WIENER * rng.Intn(2))
				case RESTORE_SGRPROJ:
					u.Type = uint8(RESTORE_SGRPROJ * rng.Intn(2))
				default:
					u.Type = uint8(rng.Intn(3))
				}
				for pass := 0; pass < 2; pass++ {
					for k := 0; k < 3; k++ {
						u.Wiener[pass][k] = int8(Wiener_Taps_Min[k] + rng.Intn(Wiener_Taps_Max[k]-Wiener_Taps_Min[k]+1))
					}
					if p > 0 {
						u.Wiener[pass][0] = 0
					}
				}
				u.SgrSet = uint8(rng.Intn(16))
				for k := 0; k < 2; k++ {
					u.SgrXqd[k] = int8(Sgrproj_Xqd_Min[k] + rng.Intn(Sgrproj_Xqd_Max[k]-Sgrproj_Xqd_Min[k]+1))
				}
			}
		}
	}
	return f
}

// cloneFrame deep-copies the sample planes (Apply modifies them in place).
func cloneFrame(f *Frame) *Frame {
	g := *f
	for p := range g.CurrFrame {
		g.CurrFrame[p] = append([]uint16(nil), f.CurrFrame[p]...)
	}
	return &g
}

// compareWithRef runs Apply and the literal reference on copies of f and
// reports the first mismatching samples.
func compareWithRef(t *testing.T, name string, f *Frame) {
	t.Helper()
	want := refApply(cloneFrame(f))
	g := cloneFrame(f)
	planes, strides, err := Apply(g)
	if err != nil {
		t.Fatalf("%s: Apply: %v", name, err)
	}
	bad := 0
	for p := 0; p < f.NumPlanes; p++ {
		subX, subY := f.planeSub(p)
		w, h := round2(f.UpscaledWidth, subX), round2(f.FrameHeight, subY)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				got := int(planes[p][y*strides[p]+x])
				if got != want[p][y][x] {
					if bad < 5 {
						t.Errorf("%s: plane %d (%d,%d): got %d want %d", name, p, x, y, got, want[p][y][x])
					}
					bad++
				}
			}
		}
	}
	if bad > 0 {
		t.Fatalf("%s: %d mismatching samples", name, bad)
	}
}

func TestMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	type cfg struct {
		name string
		o    genOpts
	}
	var cases []cfg
	sizes := [][2]int{{1, 1}, {3, 2}, {8, 8}, {17, 9}, {64, 64}, {100, 75}, {131, 70}, {200, 140}}
	layouts := [][3]int{{1, 1, 0}, {1, 0, 0}, {0, 0, 0}, {1, 1, 1}} // subX, subY, mono
	for _, bd := range []int{8, 10, 12} {
		for li, l := range layouts {
			for si, sz := range sizes {
				o := genOpts{w: sz[0], h: sz[1], bitDepth: bd, subX: l[0], subY: l[1], mono: l[2] == 1,
					lf: true, cdef: true, lr: true, flat: (si+li)%2 == 0}
				cases = append(cases, cfg{fmt.Sprintf("all-bd%d-l%d-%dx%d", bd, li, sz[0], sz[1]), o})
			}
		}
	}
	for i := 0; i < 6; i++ {
		o := genOpts{w: 40 + rng.Intn(160), h: 20 + rng.Intn(150), bitDepth: []int{8, 10, 12}[i%3], subX: 1, subY: 1,
			lf: true, cdef: true, lr: true, inter: true, deltaLF: i%2 == 0, seg: true, flat: i%3 == 0}
		cases = append(cases, cfg{fmt.Sprintf("inter-%d", i), o})
	}
	for i := 0; i < 8; i++ {
		w := 20 + rng.Intn(150)
		if i == 0 {
			w = 1 + rng.Intn(8)
		}
		denom := 9 + rng.Intn(8)
		up := w
		// Find an upscaled width that maps back to w.
		for u := w; u < 3*w; u++ {
			if (u*8+denom/2)/denom == w {
				up = u
				break
			}
		}
		l := layouts[i%len(layouts)]
		o := genOpts{w: w, h: 20 + rng.Intn(140), upW: up, bitDepth: []int{8, 10, 12}[i%3], subX: l[0], subY: l[1],
			mono: l[2] == 1, lf: i%2 == 0, cdef: i%4 != 3, lr: true}
		cases = append(cases, cfg{fmt.Sprintf("superres-%d-%dto%d", i, w, up), o})
	}
	for _, only := range []string{"lf", "cdef", "lr", "wiener", "sgr"} {
		o := genOpts{w: 150, h: 130, bitDepth: 10, subX: 1, subY: 1}
		switch only {
		case "lf":
			o.lf = true
		case "cdef":
			o.cdef = true
		case "lr":
			o.lr = true
		case "wiener":
			o.lr, o.lrType = true, RESTORE_WIENER
		case "sgr":
			o.lr, o.lrType = true, RESTORE_SGRPROJ
		}
		cases = append(cases, cfg{"only-" + only, o})
	}
	if testing.Short() {
		cases = cases[:len(cases)/3]
	}
	for _, c := range cases {
		f := genFrame(rng, c.o)
		compareWithRef(t, c.name, f)
	}
}
