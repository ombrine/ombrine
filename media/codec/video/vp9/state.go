// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

import (
	"sync"
	"sync/atomic"

	"browser/media/codec/video"
)

type mv struct{ row, col int16 }

func (m mv) eq(o mv) bool { return m == o }

// mvRef is the per-8x8 motion info kept for the next frame (libvpx MV_REF).
type mvRef struct {
	refFrame [2]int8
	mv       [2]mv
}

// blockInfo is the mode info of one coded block (libvpx MODE_INFO).
type blockInfo struct {
	miRow, miCol int32
	bsize        uint8
	txSize       uint8
	skip         bool // after the "no coefficients" adjustment of inter blocks
	isInter      bool
	segID        uint8
	segPred      bool
	yMode        uint8 // mi->mode (last sub-block mode for sub8x8)
	uvMode       uint8
	filter       uint8
	refFrame     [2]int8
	subModes     [4]uint8 // sub8x8 intra modes / inter modes
	mv           [2]mv
	bmv          [4][2]mv
}

func (b *blockInfo) hasSecondRef() bool { return b.refFrame[1] > refIntra }

// yModeAt is get_y_mode.
func (b *blockInfo) yModeAt(i int) uint8 {
	if b.bsize < block8x8 {
		return b.subModes[i]
	}
	return b.yMode
}

// scaleFactors is libvpx struct scale_factors (fixed point, 14 bits).
type scaleFactors struct {
	xScale, yScale int // REF_INVALID_SCALE = -1
	xStep, yStep   int
}

const refScaleShift = 14

func (s *scaleFactors) setup(otherW, otherH, w, h int) {
	if !validRefFrameSize(otherW, otherH, w, h) {
		s.xScale, s.yScale = -1, -1
		return
	}
	s.xScale = (otherW << refScaleShift) / w
	s.yScale = (otherH << refScaleShift) / h
	s.xStep = s.scaleX(16)
	s.yStep = s.scaleY(16)
}

func (s *scaleFactors) valid() bool { return s.xScale != -1 && s.yScale != -1 }
func (s *scaleFactors) scaled() bool {
	return s.valid() && (s.xScale != 1<<refScaleShift || s.yScale != 1<<refScaleShift)
}
func (s *scaleFactors) scaleX(v int) int { return int(int64(v) * int64(s.xScale) >> refScaleShift) }
func (s *scaleFactors) scaleY(v int) int { return int(int64(v) * int64(s.yScale) >> refScaleShift) }

// sbData is the parse output of one superblock, consumed by
// reconstruction: its blocks in decode order and the coefficient stream
// (per transform block: eob, then if eob > 0 the count n and n (raster
// position, dequantised value) pairs). The parser fills it completely
// before publishing the superblock; reconstruction reads it only after
// observing that progress, so no slice is shared while it grows.
type sbData struct {
	blocks []int32
	coefs  []int32
}

// sbRowData holds the superblocks of one superblock row of a tile column.
type sbRowData struct {
	sbs []sbData
}

// tileState is the entropy decoding state of one tile column.
type tileState struct {
	fs       *frameState
	col      int
	colStart int // MI
	colEnd   int
	bd       boolDecoder
	counts   frameCounts
	leftNz   [3][16]uint8
	leftPart [8]uint8
	next     int32 // next free index in fs.blocks
	ring     []sbRowData
	tileRow  int // tile row whose decoder bd currently reads (-1 none)
	err      error
	// scratch
	tokenCache [1024]uint8
}

// frameState is the per-frame decoding state shared by the workers.
type frameState struct {
	d   *Decoder
	h   *frameHeader
	fc  *frameContext
	buf *frameBuf

	miCols, miRows     int
	sbCols, sbRows     int
	tileCols, tileRows int
	colStart, rowStart []int // MI offsets, len tileCols+1 / tileRows+1
	tileData           [][][]byte
	tileOff            [][]int // byte offset of each tile in the frame data
	dataOff            int     // offset of the tile data in the frame

	txMode        int
	referenceMode int
	compFixedRef  int
	compVarRef    [2]int
	usePrevMvs    bool
	counting      bool

	blocks  []blockInfo
	grid    []int32
	segCur  []uint8
	segPrev []uint8
	curMvs  []mvRef
	prevMvs []mvRef

	aboveNz   [3][]uint8
	abovePart []uint8

	segDQ   [maxSegments][2][2]int32 // [seg][y/uv][dc/ac]
	lfLvl   [maxSegments][4][2]uint8
	lfLim   [64]uint8
	lfMblim [64]uint8
	lfHev   [64]uint8

	refs [3]*frameBuf
	sf   [3]scaleFactors

	tiles   []*tileState
	ringLen int

	// progress (counts of completed superblocks), indexed [t*sbRows+r] / [r]
	parseProg []atomic.Int32
	reconProg []atomic.Int32
	lfProg    []atomic.Int32
	endPos    int // bytes used by the frame (vpx_reader_find_end of the last tile)

	abort atomic.Bool
	errMu sync.Mutex
	err   error

	progMu   sync.Mutex
	progCond *sync.Cond
	waiters  atomic.Int32
}

func (fs *frameState) fail(err error) {
	fs.errMu.Lock()
	if fs.err == nil {
		fs.err = err
	}
	fs.errMu.Unlock()
	fs.abort.Store(true)
	fs.wakeAll()
}

func getTileOffset(idx, mis, log2 int) int {
	sbs := (mis + 7) >> 3
	off := ((idx * sbs) >> uint(log2)) << 3
	if off > mis {
		return mis
	}
	return off
}

func resizeU8(s []uint8, n int) []uint8 {
	if cap(s) < n {
		return make([]uint8, n)
	}
	return s[:n]
}

func clearU8(s []uint8) {
	for i := range s {
		s[i] = 0
	}
}

// prepareFrame resets the reusable per-frame storage.
func (d *Decoder) prepareFrame(h *frameHeader) *frameState {
	fs := d.fs
	if fs == nil {
		fs = &frameState{}
		d.fs = fs
	}
	tiles, blocks, grid := fs.tiles, fs.blocks, fs.grid
	an, ap := fs.aboveNz, fs.abovePart
	pp, rp, lp := fs.parseProg, fs.reconProg, fs.lfProg
	*fs = frameState{}
	fs.tiles, fs.blocks, fs.grid = tiles, blocks, grid
	fs.aboveNz, fs.abovePart = an, ap
	fs.parseProg, fs.reconProg, fs.lfProg = pp, rp, lp
	fs.progCond = sync.NewCond(&fs.progMu)
	fs.d = d
	fs.h = h
	fs.fc = &d.cur
	return fs
}

// setupFrame computes the frame geometry, tiles and tables; data holds
// the tile data (after the compressed header).
func (d *Decoder) setupFrame(fs *frameState, data []byte) error {
	h := fs.h
	fs.counting = !h.errorRes && !h.parallelMode
	fs.miCols = (h.width + 7) >> 3
	fs.miRows = (h.height + 7) >> 3
	fs.sbCols = (fs.miCols + 7) >> 3
	fs.sbRows = (fs.miRows + 7) >> 3
	fs.tileCols = 1 << uint(h.log2TileCols)
	fs.tileRows = 1 << uint(h.log2TileRows)
	fs.dataOff = h.headerSize + h.compressedSize
	fs.colStart = make([]int, fs.tileCols+1)
	for i := 0; i <= fs.tileCols; i++ {
		fs.colStart[i] = getTileOffset(i, fs.miCols, h.log2TileCols)
	}
	fs.rowStart = make([]int, fs.tileRows+1)
	for i := 0; i <= fs.tileRows; i++ {
		fs.rowStart[i] = getTileOffset(i, fs.miRows, h.log2TileRows)
	}
	// Tile buffers (get_tile_buffers).
	fs.tileData = make([][][]byte, fs.tileRows)
	fs.tileOff = make([][]int, fs.tileRows)
	pos := 0
	for r := 0; r < fs.tileRows; r++ {
		fs.tileData[r] = make([][]byte, fs.tileCols)
		fs.tileOff[r] = make([]int, fs.tileCols)
		for c := 0; c < fs.tileCols; c++ {
			last := r == fs.tileRows-1 && c == fs.tileCols-1
			var size int
			if !last {
				if len(data)-pos < 4 {
					return video.Corruptf("vp9: truncated packet or corrupt tile length")
				}
				u := uint32(data[pos])<<24 | uint32(data[pos+1])<<16 | uint32(data[pos+2])<<8 | uint32(data[pos+3])
				pos += 4
				if uint64(u) > uint64(len(data)-pos) {
					return video.Corruptf("vp9: truncated packet or corrupt tile size")
				}
				size = int(u)
			} else {
				size = len(data) - pos
			}
			if size == 0 {
				return video.Corruptf("vp9: empty tile")
			}
			fs.tileData[r][c] = data[pos : pos+size]
			fs.tileOff[r][c] = fs.dataOff + pos
			pos += size
		}
	}

	// libvpx initialises every tile's bool decoder up front: tiles of
	// empty tile rows must still carry a valid marker bit.
	for r := 0; r < fs.tileRows; r++ {
		if fs.rowStart[r] == fs.rowStart[r+1] {
			for c := 0; c < fs.tileCols; c++ {
				var bd boolDecoder
				if !bd.init(fs.tileData[r][c]) {
					return video.Corruptf("vp9: tile marker bit set")
				}
			}
		}
	}

	n := fs.miRows * fs.miCols
	if cap(fs.blocks) < n {
		fs.blocks = make([]blockInfo, n)
	}
	fs.blocks = fs.blocks[:n]
	if cap(fs.grid) < n {
		fs.grid = make([]int32, n)
	}
	fs.grid = fs.grid[:n]

	// Segmentation maps: zeroed on size change and by setup_past_independence.
	if d.segMI != n || d.lastW != h.width || d.lastH != h.height || d.segMaps[0] == nil {
		for i := range d.segMaps {
			d.segMaps[i] = resizeU8(d.segMaps[i], n)
			clearU8(d.segMaps[i])
		}
		d.segMI = n
	}
	if d.clearSegMaps {
		clearU8(d.segMaps[0])
		clearU8(d.segMaps[1])
		d.clearSegMaps = false
	}
	fs.segCur = d.segMaps[d.segCur]
	fs.segPrev = d.segMaps[d.segCur^1]

	// Motion vectors of this and the previous frame.
	if d.mvMI != n {
		d.mvs[0] = make([]mvRef, n)
		d.mvs[1] = make([]mvRef, n)
		d.mvMI = n
		fs.usePrevMvs = false
	}
	fs.curMvs = d.mvs[d.mvCur]
	if fs.usePrevMvs {
		fs.prevMvs = d.mvs[d.mvCur^1]
	}

	// Above contexts.
	ac := fs.sbCols * 16
	for p := 0; p < 3; p++ {
		ss := 0
		if p > 0 {
			ss = h.ssx
		}
		fs.aboveNz[p] = resizeU8(fs.aboveNz[p], ac>>uint(ss))
		clearU8(fs.aboveNz[p])
	}
	fs.abovePart = resizeU8(fs.abovePart, fs.sbCols*8)
	clearU8(fs.abovePart)

	// Dequantisation per segment.
	dcT, acT := &dcQLookup, &acQLookup
	switch h.bitDepth {
	case 10:
		dcT, acT = &dcQLookup10, &acQLookup10
	case 12:
		dcT, acT = &dcQLookup12, &acQLookup12
	}
	q := func(t *[256]int16, v int) int32 {
		if v < 0 {
			v = 0
		} else if v > 255 {
			v = 255
		}
		return int32(t[v])
	}
	for s := 0; s < maxSegments; s++ {
		qi := h.baseQ
		if d.seg.active(s, segLvlAltQ) {
			data := int(d.seg.featureData[s][segLvlAltQ])
			if !d.seg.absDelta {
				data += h.baseQ
			}
			qi = clampInt(data, 0, 255)
		}
		fs.segDQ[s][0][0] = q(dcT, qi+h.yDCDelta)
		fs.segDQ[s][0][1] = q(acT, qi)
		fs.segDQ[s][1][0] = q(dcT, qi+h.uvDCDelta)
		fs.segDQ[s][1][1] = q(acT, qi+h.uvACDelta)
	}

	// Loop filter levels (vp9_loop_filter_frame_init) and limits.
	if d.lf.level > 0 {
		lvl := d.lf.level
		scale := 1 << uint(lvl>>5)
		for s := 0; s < maxSegments; s++ {
			lvlSeg := lvl
			if d.seg.active(s, segLvlAltLF) {
				data := int(d.seg.featureData[s][segLvlAltLF])
				if !d.seg.absDelta {
					data += lvl
				}
				lvlSeg = clampInt(data, 0, maxLoopFilter)
			}
			if !d.lf.deltaEnabled {
				for r := 0; r < 4; r++ {
					fs.lfLvl[s][r] = [2]uint8{uint8(lvlSeg), uint8(lvlSeg)}
				}
				continue
			}
			intra := lvlSeg + int(d.lf.refDeltas[refIntra])*scale
			fs.lfLvl[s][refIntra][0] = uint8(clampInt(intra, 0, maxLoopFilter))
			for r := refLast; r <= refAltref; r++ {
				for m := 0; m < 2; m++ {
					v := lvlSeg + int(d.lf.refDeltas[r])*scale + int(d.lf.modeDeltas[m])*scale
					fs.lfLvl[s][r][m] = uint8(clampInt(v, 0, maxLoopFilter))
				}
			}
		}
		sh := d.lf.sharpness
		for l := 0; l < 64; l++ {
			lim := l >> uint(b2i(sh > 0)+b2i(sh > 4))
			if sh > 0 && lim > 9-sh {
				lim = 9 - sh
			}
			if lim < 1 {
				lim = 1
			}
			fs.lfLim[l] = uint8(lim)
			fs.lfMblim[l] = uint8(2*(l+2) + lim)
			fs.lfHev[l] = uint8(l >> 4)
		}
	}

	// References and scale factors.
	if !h.isIntra() {
		for i := 0; i < 3; i++ {
			ref := d.refs[h.refIdx[i]]
			fs.refs[i] = ref
			fs.sf[i].setup(ref.w, ref.h, h.width, h.height)
		}
	}

	// Tile column states.
	for len(fs.tiles) < fs.tileCols {
		fs.tiles = append(fs.tiles, &tileState{})
	}
	for c := 0; c < fs.tileCols; c++ {
		t := fs.tiles[c]
		ring := t.ring
		*t = tileState{}
		t.ring = ring
		t.fs = fs
		t.col = c
		t.colStart = fs.colStart[c]
		t.colEnd = fs.colStart[c+1]
		t.next = int32(fs.miRows * t.colStart)
		t.tileRow = -1
	}

	np := fs.tileCols * fs.sbRows
	if cap(fs.parseProg) < np {
		fs.parseProg = make([]atomic.Int32, np)
		fs.reconProg = make([]atomic.Int32, np)
	}
	fs.parseProg = fs.parseProg[:np]
	fs.reconProg = fs.reconProg[:np]
	for i := range fs.parseProg {
		fs.parseProg[i].Store(0)
		fs.reconProg[i].Store(0)
	}
	if cap(fs.lfProg) < fs.sbRows {
		fs.lfProg = make([]atomic.Int32, fs.sbRows)
	}
	fs.lfProg = fs.lfProg[:fs.sbRows]
	for i := range fs.lfProg {
		fs.lfProg[i].Store(0)
	}
	return nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
