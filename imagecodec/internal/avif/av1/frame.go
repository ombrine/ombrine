package av1

import (
	"browser/imagecodec/internal/avif/av1/post"
	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// plane is one plane of CurrFrame: sample (x, y) is pix[y*stride+x]. The
// buffer is padded (see newFrameState) so that every block the syntax may
// predict or reconstruct, including the parts beyond the frame edge, is
// addressable.
type plane struct {
	pix    []uint16
	stride int
	w, h   int // allocated size in samples
}

// frameState holds the frame-sized arrays of the spec: CurrFrame and the
// per-4x4 (mode info) arrays, all indexed [row*MiCols+col].
type frameState struct {
	MiRows, MiCols int
	planes         [3]plane

	MiSizes      []uint8
	YModes       []uint8
	UVModes      []uint8
	IsInters     []uint8
	Skips        []uint8
	SegmentIds   []uint8
	TxSizes      []uint8
	InterTxSizes []uint8
	TxTypes      []uint8
	PaletteSizes [2][]uint8
	// LoopfilterTxSizes[0] is luma ([row*MiCols+col]); [1] is shared by
	// both chroma planes, at chroma 4x4 resolution with stride lfStride1.
	LoopfilterTxSizes [2][]uint8
	lfStride1         int
	DeltaLFs          [FRAME_LF_COUNT][]int8 // only when delta_lf_present
	Mvs               [][2]int16             // only when allow_intrabc
	// Written marks mode info positions already decoded (RefFrames
	// "has been written for this frame"); only when allow_intrabc.
	Written []bool
	// cdef_idx per 64x64 luma block: [(row>>4)*cdefStride + (col>>4)].
	CdefIdx    []int8
	cdefStride int

	// Loop restoration units per plane: [unitRow*unitCols[p]+unitCol].
	lrUnitRows, lrUnitCols [3]int
	LrUnits                [3][]post.LrUnit
}

// newFrameState validates the frame size against the limits and allocates
// all frame arrays.
func (d *decoder) newFrameState() (*frameState, error) {
	f := &d.fh
	s := d.seq
	l := d.opt.Limits.Normalize()
	if err := common.CheckDims(f.UpscaledWidth, f.FrameHeight, l); err != nil {
		return nil, err
	}
	fs := &frameState{MiRows: f.MiRows, MiCols: f.MiCols}
	// Planes: width/height rounded up to a whole number of 128x128
	// superblocks plus a 160-sample margin (blocks may extend up to one
	// superblock past MiCols*4; the post filters read a few more samples).
	alignedW := ((f.MiCols*MI_SIZE+127)&^127 + 160)
	alignedH := ((f.MiRows*MI_SIZE+127)&^127 + 160)
	if f.UpscaledWidth+160 > alignedW {
		alignedW = (f.UpscaledWidth+127)&^127 + 160
	}
	for p := 0; p < s.NumPlanes; p++ {
		w, h := alignedW, alignedH
		if p > 0 {
			w >>= uint(s.subsampling_x)
			h >>= uint(s.subsampling_y)
		}
		n, ok := common.MulSize(w, h)
		if !ok {
			return nil, common.Errorf(common.ErrLimit, "av1: frame too large")
		}
		fs.planes[p] = plane{pix: make([]uint16, n), stride: w, w: w, h: h}
	}
	mis := f.MiRows * f.MiCols
	alloc := func() []uint8 { return make([]uint8, mis) }
	fs.MiSizes = alloc()
	fs.YModes = alloc()
	fs.UVModes = alloc()
	fs.IsInters = alloc()
	fs.Skips = alloc()
	fs.SegmentIds = alloc()
	fs.TxSizes = alloc()
	fs.InterTxSizes = alloc()
	fs.TxTypes = alloc()
	fs.PaletteSizes[0] = alloc()
	fs.PaletteSizes[1] = alloc()
	fs.LoopfilterTxSizes[0] = alloc()
	if s.NumPlanes > 1 {
		fs.lfStride1 = f.MiCols >> uint(s.subsampling_x)
		fs.LoopfilterTxSizes[1] = make([]uint8, fs.lfStride1*(f.MiRows>>uint(s.subsampling_y)))
	}
	if f.delta_lf_present {
		for i := range fs.DeltaLFs {
			fs.DeltaLFs[i] = make([]int8, mis)
		}
	}
	if f.allow_intrabc {
		fs.Mvs = make([][2]int16, mis)
		fs.Written = make([]bool, mis)
	}
	fs.cdefStride = (f.MiCols + 15) >> 4
	fs.CdefIdx = make([]int8, fs.cdefStride*((f.MiRows+15)>>4))
	for i := range fs.CdefIdx {
		fs.CdefIdx[i] = -1
	}
	for p := 0; p < s.NumPlanes; p++ {
		if f.FrameRestorationType[p] == RESTORE_NONE {
			continue
		}
		subX, subY := 0, 0
		if p > 0 {
			subX, subY = s.subsampling_x, s.subsampling_y
		}
		unitSize := f.LoopRestorationSize[p]
		rows := countUnitsInFrame(unitSize, round2(f.FrameHeight, subY))
		cols := countUnitsInFrame(unitSize, round2(f.UpscaledWidth, subX))
		fs.lrUnitRows[p], fs.lrUnitCols[p] = rows, cols
		fs.LrUnits[p] = make([]post.LrUnit, rows*cols)
	}
	return fs, nil
}

func countUnitsInFrame(unitSize, frameSize int) int {
	return max((frameSize+(unitSize>>1))/unitSize, 1)
}

func round2(x, n int) int {
	if n == 0 {
		return x
	}
	return (x + (1 << uint(n-1))) >> uint(n)
}
