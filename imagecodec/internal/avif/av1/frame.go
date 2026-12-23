package av1

import (
	"sync"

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
	IntrabcMvs        [][2]int16             // Mvs[..][0]; only when allow_intrabc
	// Written marks mode info positions already decoded (RefFrames
	// "has been written for this frame"); only when allow_intrabc.
	Written []bool

	// Inter frames only (nil in intra frames, where RefFrames[..][0] is
	// INTRA_FRAME and RefFrames[..][1] NONE everywhere).
	RefFrames     [][2]int8
	RefFrame0     []int8        // RefFrames[..][0], for the loop filter
	Mvs           [][2][2]int16 // Mvs[mi][refList][comp]
	InterpFilters [][2]uint8
	CompGroupIdxs []uint8
	CompoundIdxs  []uint8
	SkipModes     []uint8
	// MotionField[y8*(MiCols>>1)+x8] holds MotionFieldMvs (7.9) for all
	// references in factored form (see mfEntry); only when
	// use_ref_frame_mvs.
	MotionField []mfEntry
	// PrevSegmentIds (load_previous_segment_ids / setup_past_independence);
	// nil means all zero.
	PrevSegmentIds []uint8
	// buf holds the planes when they come from the video buffer pool.
	buf *frameBuf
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
	if d.vs != nil {
		buf, err := d.vs.pool.get(alignedW, alignedH, s.subsampling_x, s.subsampling_y, s.NumPlanes)
		if err != nil {
			return nil, err
		}
		fs.buf = buf
		for p := 0; p < s.NumPlanes; p++ {
			pw, ph := alignedW, alignedH
			if p > 0 {
				pw >>= uint(s.subsampling_x)
				ph >>= uint(s.subsampling_y)
			}
			fs.planes[p] = plane{pix: buf.planes[p], stride: buf.strides[p], w: pw, h: ph}
		}
	} else {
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
			var pix []uint16
			if d.still != nil {
				// Recycled (and cleared) buffer of an earlier decode.
				d.still.pix[p] = reuse(d.still.pix[p], n)
				pix = d.still.pix[p]
			} else {
				pix = make([]uint16, n)
			}
			fs.planes[p] = plane{pix: pix, stride: w, w: w, h: h}
		}
	}
	// A VideoDecoder reuses the arrays of the previous frame (cleared), a
	// still decode those of an earlier decode.
	old := &frameState{}
	if d.vs != nil && d.vs.fsCache != nil {
		old = d.vs.fsCache
		d.vs.fsCache = nil
	} else if d.still != nil {
		if d.still.fs != nil {
			old = d.still.fs
		}
		d.still.fs = fs
	}
	mis := f.MiRows * f.MiCols
	fs.MiSizes = reuse(old.MiSizes, mis)
	fs.YModes = reuse(old.YModes, mis)
	fs.UVModes = reuse(old.UVModes, mis)
	fs.IsInters = reuse(old.IsInters, mis)
	fs.Skips = reuse(old.Skips, mis)
	fs.SegmentIds = reuse(old.SegmentIds, mis)
	fs.TxSizes = reuse(old.TxSizes, mis)
	fs.InterTxSizes = reuse(old.InterTxSizes, mis)
	fs.TxTypes = reuse(old.TxTypes, mis)
	fs.PaletteSizes[0] = reuse(old.PaletteSizes[0], mis)
	fs.PaletteSizes[1] = reuse(old.PaletteSizes[1], mis)
	fs.LoopfilterTxSizes[0] = reuse(old.LoopfilterTxSizes[0], mis)
	if s.NumPlanes > 1 {
		fs.lfStride1 = f.MiCols >> uint(s.subsampling_x)
		fs.LoopfilterTxSizes[1] = reuse(old.LoopfilterTxSizes[1], fs.lfStride1*(f.MiRows>>uint(s.subsampling_y)))
	}
	if f.delta_lf_present {
		for i := range fs.DeltaLFs {
			fs.DeltaLFs[i] = reuse(old.DeltaLFs[i], mis)
		}
	}
	if f.allow_intrabc {
		fs.IntrabcMvs = reuse(old.IntrabcMvs, mis)
		fs.Written = reuse(old.Written, mis)
	}
	if !f.FrameIsIntra {
		fs.Written = reuse(old.Written, mis)
		fs.RefFrames = reuse(old.RefFrames, mis)
		fs.RefFrame0 = reuse(old.RefFrame0, mis)
		fs.Mvs = reuse(old.Mvs, mis)
		fs.InterpFilters = reuse(old.InterpFilters, mis)
		fs.CompGroupIdxs = reuse(old.CompGroupIdxs, mis)
		fs.CompoundIdxs = reuse(old.CompoundIdxs, mis)
		fs.SkipModes = reuse(old.SkipModes, mis)
		if f.use_ref_frame_mvs {
			fs.MotionField = reuse(old.MotionField, (f.MiRows>>1)*(f.MiCols>>1))
		}
	}
	fs.cdefStride = (f.MiCols + 15) >> 4
	fs.CdefIdx = reuse(old.CdefIdx, fs.cdefStride*((f.MiRows+15)>>4))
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
		fs.LrUnits[p] = reuse(old.LrUnits[p], rows*cols)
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

// reuse returns b[:n] cleared when b has the capacity, else a new slice.
func reuse[T any](b []T, n int) []T {
	if cap(b) >= n {
		b = b[:n]
		clear(b)
		return b
	}
	return make([]T, n)
}

// stillBufs are the large buffers of one still-image decode (planes, mode
// info arrays, post filter state), recycled through stillPool so that
// decoding many images does not allocate (and garbage collect) them each
// time. A Decode takes one; the returned frame's Release puts it back.
type stillBufs struct {
	pix  [3][]uint16
	fs   *frameState // its arrays are reused by the next frame (cleared)
	post post.Cache
}

var stillPool sync.Pool

// maxPooledSamples bounds the plane memory kept in stillPool per entry:
// buffers of very large images are left to the garbage collector.
const maxPooledSamples = 24 << 20

func getStillBufs() *stillBufs {
	if b, ok := stillPool.Get().(*stillBufs); ok {
		return b
	}
	return &stillBufs{}
}

func putStillBufs(b *stillBufs) {
	if b == nil {
		return
	}
	n := 0
	for _, p := range b.pix {
		n += cap(p)
	}
	if n > maxPooledSamples {
		return
	}
	stillPool.Put(b)
}
