package av1

import (
	"browser/imagecodec/internal/avif/av1/ipred"
	"browser/imagecodec/internal/avif/av1/itx"
	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Block_Width / Block_Height (4.7: Num_4x4_Blocks_* * 4).
var Block_Width, Block_Height [BLOCK_SIZES]int

func init() {
	for i := 0; i < BLOCK_SIZES; i++ {
		Block_Width[i] = Num_4x4_Blocks_Wide[i] * 4
		Block_Height[i] = Num_4x4_Blocks_High[i] * 4
	}
}

// tileState holds the tile-level and block-level syntax state.
type tileState struct {
	sd  symbolDecoder
	cdf cdfContext

	MiRowStart, MiRowEnd, MiColStart, MiColEnd int

	CurrentQIndex int
	DeltaLF       [FRAME_LF_COUNT]int
	ReadDeltas    bool
	RefSgrXqd     [3][2]int
	RefLrWiener   [3][2][3]int

	AboveLevelContext, AboveDcContext [3][]uint8
	LeftLevelContext, LeftDcContext   [3][]uint8
	// BlockDecoded[plane][y+1][x+1] for x, y in -1..32.
	BlockDecoded [3][34][34]bool

	// Palette colors of the most recently decoded block covering each
	// column (above context) / row (left context).
	abovePalColors [2][][PALETTE_COLORS]uint16
	leftPalColors  [2][][PALETTE_COLORS]uint16

	// Current block.
	MiRow, MiCol, MiSize                       int
	bw4, bh4                                   int
	HasChroma                                  bool
	AvailU, AvailL, AvailUChroma, AvailLChroma bool
	skip                                       bool
	segment_id                                 int
	Lossless                                   bool
	use_intrabc, is_inter                      bool
	YMode, UVMode                              int
	AngleDeltaY, AngleDeltaUV                  int
	CflAlphaU, CflAlphaV                       int
	use_filter_intra                           bool
	filter_intra_mode                          int
	PaletteSizeY, PaletteSizeUV                int
	palette_colors_y                           [PALETTE_COLORS]uint16
	palette_colors_u                           [PALETTE_COLORS]uint16
	palette_colors_v                           [PALETTE_COLORS]uint16
	ColorMapY                                  [64 * 64]uint8 // stride 64
	ColorMapUV                                 [64 * 64]uint8 // stride 64
	TxSize                                     int
	Mv                                         [2][2]int // Mv[refList] (row, col) in 1/8 pel
	MaxLumaW, MaxLumaH                         int

	// Inter frame block state (spec names).
	skip_mode                                      bool
	RefFrame                                       [2]int
	PredMv                                         [2][2]int
	RefMvIdx                                       int
	interp_filter                                  [2]int
	motion_mode                                    int
	interintra                                     bool
	interintra_mode                                int
	wedge_interintra                               bool
	wedge_index, wedge_sign                        int
	mask_type                                      int
	comp_group_idx, compound_idx                   int
	compound_type                                  int
	IsInterIntra                                   bool
	LeftRefFrame, AboveRefFrame                    [2]int
	LeftIntra, AboveIntra, LeftSingle, AboveSingle bool
	LocalWarpParams                                [6]int
	LocalValid                                     bool
	AboveSegPredContext, LeftSegPredContext        []uint8
	// scratch holds the inter prediction buffers (allocated on first use;
	// per worker).
	scratch *interScratch

	Quant [1024]int32
	// levels is coeffs()'s context copy of the levels of the current
	// transform block: levels[row*(width+4)+col] (adjusted size, so at most
	// 32x32), with four zero rows and columns of margin so that the
	// neighbour lookups of the coefficient contexts need no range checks.
	// coeffs clears what it wrote; initTile clears it all (a failed block
	// may leave it dirty).
	levels [levelsSize]uint8
	// nzRows and nzCols bound the non-zero coefficients coeffs() left in
	// Quant: rows (columns) at or past them are zero.
	nzRows, nzCols int
	planeTxType    int
	predictor   ipred.Predictor
	itx         itx.Scratch
	iprm        ipred.Params
}

// initTile prepares the tile state for tile (tileRow, tileCol) and data.
func (d *decoder) initTile(tileRow, tileCol int, data []byte) {
	f := &d.fh
	t := &d.tile
	t.MiRowStart = f.MiRowStarts[tileRow]
	t.MiRowEnd = f.MiRowStarts[tileRow+1]
	t.MiColStart = f.MiColStarts[tileCol]
	t.MiColEnd = f.MiColStarts[tileCol+1]
	t.CurrentQIndex = f.base_q_idx
	t.sd.init(data, f.disable_cdf_update)
	clear(t.levels[:])
	if d.frameCdf != nil {
		t.cdf = *d.frameCdf
		t.cdf.IntraFrameYMode = Default_Intra_Frame_Y_Mode_Cdf
	} else {
		t.cdf = *defaultCDFs[coeffCdfIdx(f.base_q_idx)]
	}
}

// allocTileContexts allocates the above/left context arrays for the frame
// (reusing the previous ones when the size is unchanged).
func (d *decoder) allocTileContexts() {
	f := &d.fh
	t := &d.tile
	// Transform blocks may extend up to 64 samples (16 4x4 units) past the
	// frame edge and superblocks up to 32 units.
	cols := f.MiCols + 64
	rows := f.MiRows + 64
	re := func(b []uint8, n int) []uint8 {
		if len(b) == n {
			return b
		}
		return make([]uint8, n)
	}
	for p := 0; p < d.seq.NumPlanes; p++ {
		t.AboveLevelContext[p] = re(t.AboveLevelContext[p], cols)
		t.AboveDcContext[p] = re(t.AboveDcContext[p], cols)
		t.LeftLevelContext[p] = re(t.LeftLevelContext[p], rows)
		t.LeftDcContext[p] = re(t.LeftDcContext[p], rows)
	}
	for i := 0; i < 2; i++ {
		if len(t.abovePalColors[i]) != cols {
			t.abovePalColors[i] = make([][PALETTE_COLORS]uint16, cols)
		}
		if len(t.leftPalColors[i]) != rows {
			t.leftPalColors[i] = make([][PALETTE_COLORS]uint16, rows)
		}
	}
	if !f.FrameIsIntra {
		t.AboveSegPredContext = re(t.AboveSegPredContext, cols)
		t.LeftSegPredContext = re(t.LeftSegPredContext, rows)
	}
}

// decodeTile implements decode_tile() (5.11.2).
func (d *decoder) decodeTile() {
	f := &d.fh
	s := d.seq
	t := &d.tile
	// clear_above_context()
	for p := 0; p < s.NumPlanes; p++ {
		clear(t.AboveLevelContext[p])
		clear(t.AboveDcContext[p])
	}
	clear(t.AboveSegPredContext)
	t.DeltaLF = [FRAME_LF_COUNT]int{}
	for p := 0; p < s.NumPlanes; p++ {
		for pass := 0; pass < 2; pass++ {
			t.RefSgrXqd[p][pass] = Sgrproj_Xqd_Mid[pass]
			for i := 0; i < WIENER_COEFFS; i++ {
				t.RefLrWiener[p][pass][i] = Wiener_Taps_Mid[i]
			}
		}
	}
	sbSize := BLOCK_64X64
	if s.use_128x128_superblock {
		sbSize = BLOCK_128X128
	}
	sbSize4 := Num_4x4_Blocks_Wide[sbSize]
	for r := t.MiRowStart; r < t.MiRowEnd; r += sbSize4 {
		if d.opt.Stop != nil && d.opt.Stop() {
			d.fail(common.ErrStopped)
		}
		if d.abort != nil && d.abort.Load() {
			d.fail(errFormat("aborted"))
		}
		if d.mode == modeParse {
			d.beginParseRow((r - t.MiRowStart) / sbSize4)
		}
		// clear_left_context()
		for p := 0; p < s.NumPlanes; p++ {
			clear(t.LeftLevelContext[p])
			clear(t.LeftDcContext[p])
		}
		clear(t.LeftSegPredContext)
		for c := t.MiColStart; c < t.MiColEnd; c += sbSize4 {
			t.ReadDeltas = f.delta_q_present
			// clear_cdef(r, c): CdefIdx starts at -1 and each 64x64 is
			// written at most once per frame, so nothing to do.
			if d.mode != modeParse {
				d.clearBlockDecodedFlags(r, c, sbSize4)
			}
			d.readLr(r, c, sbSize)
			d.decodePartition(r, c, sbSize)
			if t.sd.overflowed() {
				// Truncated or corrupt tile data: the rest of the tile
				// would decode from zero padding.
				d.fail(common.Errorf(common.ErrTruncated, "av1: tile data overrun"))
			}
			if d.mode == modeParse {
				d.endParseSB((c - t.MiColStart) / sbSize4)
			}
		}
	}
}

// clearBlockDecodedFlags implements clear_block_decoded_flags (5.11.3).
func (d *decoder) clearBlockDecodedFlags(r, c, sbSize4 int) {
	s := d.seq
	t := &d.tile
	for p := 0; p < s.NumPlanes; p++ {
		subX, subY := 0, 0
		if p > 0 {
			subX, subY = s.subsampling_x, s.subsampling_y
		}
		sbWidth4 := (t.MiColEnd - c) >> uint(subX)
		sbHeight4 := (t.MiRowEnd - r) >> uint(subY)
		bd := &t.BlockDecoded[p]
		nx := (sbSize4 >> uint(subX)) + 2 // x = -1 .. sbSize4>>subX
		ny := (sbSize4 >> uint(subY)) + 2
		// Row y = -1: decoded for x < sbWidth4 (x = -1 included).
		top := bd[0][:nx]
		k := min(max(sbWidth4+1, 0), nx)
		for i := range top[:k] {
			top[i] = true
		}
		clear(top[k:])
		// Rows y >= 0: only x = -1, for y < sbHeight4.
		for y := 0; y < ny-1; y++ {
			row := bd[y+1][:nx]
			clear(row)
			row[0] = y < sbHeight4
		}
		bd[ny-1][0] = false
	}
}

func (d *decoder) isInside(candR, candC int) bool {
	t := &d.tile
	return candC >= t.MiColStart && candC < t.MiColEnd && candR >= t.MiRowStart && candR < t.MiRowEnd
}

// decodePartition implements decode_partition() (5.11.4).
func (d *decoder) decodePartition(r, c, bSize int) {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	if r >= f.MiRows || c >= f.MiCols {
		return
	}
	availU := d.isInside(r-1, c)
	availL := d.isInside(r, c-1)
	num4x4 := Num_4x4_Blocks_Wide[bSize]
	halfBlock4x4 := num4x4 >> 1
	quarterBlock4x4 := halfBlock4x4 >> 1
	hasRows := (r + halfBlock4x4) < f.MiRows
	hasCols := (c + halfBlock4x4) < f.MiCols
	partition := PARTITION_SPLIT
	if bSize < BLOCK_8X8 {
		partition = PARTITION_NONE
	} else {
		// CDF selection for partition (8.3.2).
		var pcdf []uint16
		bsl := Mi_Width_Log2[bSize]
		ctx := 0
		if availU && Mi_Width_Log2[fs.MiSizes[(r-1)*f.MiCols+c]] < bsl {
			ctx++
		}
		if availL && Mi_Height_Log2[fs.MiSizes[r*f.MiCols+c-1]] < bsl {
			ctx += 2
		}
		switch bsl {
		case 1:
			pcdf = t.cdf.PartitionW8[ctx][:]
		case 2:
			pcdf = t.cdf.PartitionW16[ctx][:]
		case 3:
			pcdf = t.cdf.PartitionW32[ctx][:]
		case 4:
			pcdf = t.cdf.PartitionW64[ctx][:]
		default:
			pcdf = t.cdf.PartitionW128[ctx][:]
		}
		switch {
		case hasRows && hasCols:
			partition = t.sd.symbol(pcdf)
		case hasCols:
			// split_or_horz
			p := func(i int) int { return int(pcdf[i]) - int(pcdfPrev(pcdf, i)) }
			psum := p(PARTITION_VERT) + p(PARTITION_SPLIT) + p(PARTITION_HORZ_A) +
				p(PARTITION_VERT_A) + p(PARTITION_VERT_B)
			if bSize != BLOCK_128X128 {
				psum += p(PARTITION_VERT_4)
			}
			if d.readBoolCdf(psum) {
				partition = PARTITION_SPLIT
			} else {
				partition = PARTITION_HORZ
			}
		case hasRows:
			p := func(i int) int { return int(pcdf[i]) - int(pcdfPrev(pcdf, i)) }
			psum := p(PARTITION_HORZ) + p(PARTITION_SPLIT) + p(PARTITION_HORZ_A) +
				p(PARTITION_HORZ_B) + p(PARTITION_VERT_A)
			if bSize != BLOCK_128X128 {
				psum += p(PARTITION_HORZ_4)
			}
			if d.readBoolCdf(psum) {
				partition = PARTITION_SPLIT
			} else {
				partition = PARTITION_VERT
			}
		}
	}
	subSize := Partition_Subsize[partition][bSize]
	splitSize := Partition_Subsize[PARTITION_SPLIT][bSize]
	if subSize == BLOCK_INVALID {
		d.fail(errFormat("invalid partition"))
	}
	switch partition {
	case PARTITION_NONE:
		d.decodeBlock(r, c, subSize)
	case PARTITION_HORZ:
		d.decodeBlock(r, c, subSize)
		if hasRows {
			d.decodeBlock(r+halfBlock4x4, c, subSize)
		}
	case PARTITION_VERT:
		d.decodeBlock(r, c, subSize)
		if hasCols {
			d.decodeBlock(r, c+halfBlock4x4, subSize)
		}
	case PARTITION_SPLIT:
		d.decodePartition(r, c, subSize)
		d.decodePartition(r, c+halfBlock4x4, subSize)
		d.decodePartition(r+halfBlock4x4, c, subSize)
		d.decodePartition(r+halfBlock4x4, c+halfBlock4x4, subSize)
	case PARTITION_HORZ_A:
		d.decodeBlock(r, c, splitSize)
		d.decodeBlock(r, c+halfBlock4x4, splitSize)
		d.decodeBlock(r+halfBlock4x4, c, subSize)
	case PARTITION_HORZ_B:
		d.decodeBlock(r, c, subSize)
		d.decodeBlock(r+halfBlock4x4, c, splitSize)
		d.decodeBlock(r+halfBlock4x4, c+halfBlock4x4, splitSize)
	case PARTITION_VERT_A:
		d.decodeBlock(r, c, splitSize)
		d.decodeBlock(r+halfBlock4x4, c, splitSize)
		d.decodeBlock(r, c+halfBlock4x4, subSize)
	case PARTITION_VERT_B:
		d.decodeBlock(r, c, subSize)
		d.decodeBlock(r, c+halfBlock4x4, splitSize)
		d.decodeBlock(r+halfBlock4x4, c+halfBlock4x4, splitSize)
	case PARTITION_HORZ_4:
		d.decodeBlock(r+quarterBlock4x4*0, c, subSize)
		d.decodeBlock(r+quarterBlock4x4*1, c, subSize)
		d.decodeBlock(r+quarterBlock4x4*2, c, subSize)
		if r+quarterBlock4x4*3 < f.MiRows {
			d.decodeBlock(r+quarterBlock4x4*3, c, subSize)
		}
	default: // PARTITION_VERT_4
		d.decodeBlock(r, c+quarterBlock4x4*0, subSize)
		d.decodeBlock(r, c+quarterBlock4x4*1, subSize)
		d.decodeBlock(r, c+quarterBlock4x4*2, subSize)
		if c+quarterBlock4x4*3 < f.MiCols {
			d.decodeBlock(r, c+quarterBlock4x4*3, subSize)
		}
	}
}

func pcdfPrev(cdf []uint16, i int) uint16 {
	if i == 0 {
		return 0
	}
	return cdf[i-1]
}

// readBoolCdf reads a binary symbol whose CDF is {32768-psum, 32768, 0}
// (constructed afresh, so not adapted); it returns true for symbol 1.
func (d *decoder) readBoolCdf(psum int) bool {
	var cdf [3]uint16
	cdf[0] = uint16(32768 - psum)
	cdf[1] = 32768
	sd := &d.tile.sd
	save := sd.disableUpdate
	sd.disableUpdate = true
	v := sd.symbol(cdf[:])
	sd.disableUpdate = save
	return v == 1
}
