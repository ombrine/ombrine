package av1

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// deepCursor consumes fuzz bytes deterministically.
type deepCursor struct {
	b []byte
	p int
}

func (c *deepCursor) u8() byte {
	if c.p >= len(c.b) {
		return 0
	}
	v := c.b[c.p]
	c.p++
	return v
}

func (c *deepCursor) bit() uint32 { return uint32(c.u8() & 1) }

func (c *deepCursor) u16() uint16 { return uint16(c.u8()) | uint16(c.u8())<<8 }

func (c *deepCursor) take(n int) []byte {
	if n <= 0 || c.p >= len(c.b) {
		return nil
	}
	if n > len(c.b)-c.p {
		n = len(c.b) - c.p
	}
	out := c.b[c.p : c.p+n]
	c.p += n
	return out
}

func (c *deepCursor) rest() []byte {
	if c.p >= len(c.b) {
		return nil
	}
	out := c.b[c.p:]
	c.p = len(c.b)
	return out
}

// av1BitW writes MSB-first bits for AV1 OBUs.
type av1BitW struct {
	buf  []byte
	nbit int
}

func (w *av1BitW) put(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.nbit%8 == 0 {
			w.buf = append(w.buf, 0)
		}
		if (v>>uint(i))&1 != 0 {
			w.buf[len(w.buf)-1] |= 0x80 >> uint(w.nbit%8)
		}
		w.nbit++
	}
}

func (w *av1BitW) su(v int, n int) {
	w.put(uint32(v)&((1<<uint(n))-1), n)
}

func (w *av1BitW) align() {
	for w.nbit%8 != 0 {
		w.put(0, 1)
	}
}

func (w *av1BitW) trailing() {
	w.put(1, 1)
	w.align()
}

func wrapOBU(obuType int, payload []byte) []byte {
	out := []byte{byte(obuType<<3 | 2)} // obu_has_size_field = 1
	out = appendLeb128(out, len(payload))
	return append(out, payload...)
}

var av1EdgeDims = [][2]int{
	{1, 1}, {1, 2}, {2, 1}, {1, 7}, {7, 1}, {1, 17}, {17, 1},
	{1, 64}, {64, 1}, {1, 65}, {65, 1}, {1, 129}, {129, 1},
	{3, 5}, {7, 9}, {8, 8}, {9, 7}, {15, 17}, {16, 16},
	{17, 15}, {31, 33}, {33, 31}, {63, 65}, {64, 64}, {65, 63},
	{65, 65}, {96, 48}, {127, 65}, {128, 128}, {129, 129},
	{255, 129}, {256, 256},
	// Extreme/limit dims:
	{65535, 1}, {1, 65535}, {65536, 1}, {1, 65536}, {65536, 65536},
}

func pickAV1Dim(c *deepCursor, allowHuge bool, maxSide int) (int, int) {
	sel := int(c.u8())
	n := len(av1EdgeDims)
	if !allowHuge {
		n -= 5
	}
	if sel < 210 {
		d := av1EdgeDims[sel%n]
		w, h := d[0], d[1]
		if !allowHuge && maxSide > 0 {
			if w > maxSide {
				w = 1 + (w % maxSide)
			}
			if h > maxSide {
				h = 1 + (h % maxSide)
			}
		}
		return w, h
	}
	w := 1 + int(c.u8())
	h := 1 + int(c.u8())
	if maxSide > 0 && !allowHuge {
		w = 1 + (w % maxSide)
		h = 1 + (h % maxSide)
	}
	return w, h
}

type av1SeqCfg struct {
	profile            int
	stillPicture       bool
	reducedStill       bool
	maxW, maxH         int
	sb128              bool
	enableFilterIntra  bool
	enableIntraEdge    bool
	enableInterIntra   bool
	enableMaskedComp   bool
	enableWarped       bool
	enableDualFilter   bool
	enableOrderHint    bool
	enableJntComp      bool
	enableRefFrameMvs  bool
	orderHintBits      int
	frameIDPresent     bool
	deltaFrameIDLenM2  int
	addFrameIDLenM1    int
	enableSuperres     bool
	enableCdef         bool
	enableRestoration  bool
	bitDepth           int
	mono               bool
	subX, subY         int
	sepUVDeltaQ        bool
	filmGrainPresent   bool
	forceScreenContent int // 0, 1, or SELECT_SCREEN_CONTENT_TOOLS (2)
	forceIntegerMV     int // 0, 1, or SELECT_INTEGER_MV (2)
}

func buildAV1SeqHeader(c *deepCursor, still bool, allowHuge bool, maxSide int) (av1SeqCfg, []byte) {
	var cfg av1SeqCfg
	cfg.profile = int(c.u8() % 3)
	cfg.stillPicture = still
	cfg.reducedStill = still && c.bit() != 0
	cfg.maxW, cfg.maxH = pickAV1Dim(c, allowHuge, maxSide)
	cfg.sb128 = c.bit() != 0
	cfg.enableFilterIntra = c.bit() != 0
	cfg.enableIntraEdge = c.bit() != 0
	cfg.enableSuperres = c.bit() != 0
	cfg.enableCdef = c.bit() != 0
	cfg.enableRestoration = c.bit() != 0
	cfg.filmGrainPresent = c.bit() != 0

	var bw av1BitW
	bw.put(uint32(cfg.profile), 3)
	if cfg.stillPicture {
		bw.put(1, 1)
	} else {
		bw.put(0, 1)
	}
	if cfg.reducedStill {
		bw.put(1, 1)
		bw.put(31, 5) // seq_level_idx[0]
		cfg.forceScreenContent = SELECT_SCREEN_CONTENT_TOOLS
		cfg.forceIntegerMV = SELECT_INTEGER_MV
	} else {
		bw.put(0, 1)
		bw.put(0, 1)  // timing_info_present_flag
		bw.put(0, 1)  // initial_display_delay_present_flag
		bw.put(0, 5)  // operating_points_cnt_minus_1 = 0
		bw.put(0, 12) // operating_point_idc[0]
		bw.put(31, 5) // seq_level_idx[0]
		bw.put(0, 1)  // seq_tier[0] (level > 7)
	}

	bw.put(15, 4) // frame_width_bits_minus_1
	bw.put(15, 4) // frame_height_bits_minus_1
	bw.put(uint32(cfg.maxW-1), 16)
	bw.put(uint32(cfg.maxH-1), 16)

	if !cfg.reducedStill {
		cfg.frameIDPresent = c.u8()&7 == 0
		if cfg.frameIDPresent {
			bw.put(1, 1)
			cfg.deltaFrameIDLenM2 = int(c.u8() & 7)
			cfg.addFrameIDLenM1 = int(c.u8() & 3)
			bw.put(uint32(cfg.deltaFrameIDLenM2), 4)
			bw.put(uint32(cfg.addFrameIDLenM1), 3)
		} else {
			bw.put(0, 1)
		}
	}
	bw.put(b2u32(cfg.sb128), 1)
	bw.put(b2u32(cfg.enableFilterIntra), 1)
	bw.put(b2u32(cfg.enableIntraEdge), 1)

	if !cfg.reducedStill {
		cfg.enableInterIntra = c.bit() != 0
		cfg.enableMaskedComp = c.bit() != 0
		cfg.enableWarped = c.bit() != 0
		cfg.enableDualFilter = c.bit() != 0
		cfg.enableOrderHint = c.bit() != 0
		bw.put(b2u32(cfg.enableInterIntra), 1)
		bw.put(b2u32(cfg.enableMaskedComp), 1)
		bw.put(b2u32(cfg.enableWarped), 1)
		bw.put(b2u32(cfg.enableDualFilter), 1)
		bw.put(b2u32(cfg.enableOrderHint), 1)
		if cfg.enableOrderHint {
			cfg.enableJntComp = c.bit() != 0
			cfg.enableRefFrameMvs = c.bit() != 0
			bw.put(b2u32(cfg.enableJntComp), 1)
			bw.put(b2u32(cfg.enableRefFrameMvs), 1)
		}
		if c.bit() != 0 {
			bw.put(1, 1) // seq_choose_screen_content_tools
			cfg.forceScreenContent = SELECT_SCREEN_CONTENT_TOOLS
		} else {
			bw.put(0, 1)
			v := int(c.bit())
			bw.put(uint32(v), 1)
			cfg.forceScreenContent = v
		}
		if cfg.forceScreenContent > 0 {
			if c.bit() != 0 {
				bw.put(1, 1)
				cfg.forceIntegerMV = SELECT_INTEGER_MV
			} else {
				bw.put(0, 1)
				v := int(c.bit())
				bw.put(uint32(v), 1)
				cfg.forceIntegerMV = v
			}
		} else {
			cfg.forceIntegerMV = SELECT_INTEGER_MV
		}
		if cfg.enableOrderHint {
			ohb := int(c.u8()&7) + 1
			cfg.orderHintBits = ohb
			bw.put(uint32(ohb-1), 3)
		}
	}

	bw.put(b2u32(cfg.enableSuperres), 1)
	bw.put(b2u32(cfg.enableCdef), 1)
	bw.put(b2u32(cfg.enableRestoration), 1)

	// color_config()
	hiBD := c.bit() != 0
	bw.put(b2u32(hiBD), 1)
	if cfg.profile == 2 && hiBD {
		twelve := c.bit() != 0
		bw.put(b2u32(twelve), 1)
		if twelve {
			cfg.bitDepth = 12
		} else {
			cfg.bitDepth = 10
		}
	} else if hiBD {
		cfg.bitDepth = 10
	} else {
		cfg.bitDepth = 8
	}
	if cfg.profile != 1 {
		cfg.mono = c.u8()&3 == 0
		bw.put(b2u32(cfg.mono), 1)
	}
	// color_description_present_flag
	if c.u8()&3 == 0 {
		bw.put(1, 1)
		mc := c.u8() % 11
		if mc == 0 && (cfg.mono || cfg.profile == 0) {
			mc = 1
		}
		bw.put(1, 8) // primaries
		bw.put(1, 8) // transfer
		bw.put(uint32(mc), 8)
	} else {
		bw.put(0, 1)
	}
	bw.put(c.bit(), 1) // color_range
	if cfg.mono {
		cfg.subX, cfg.subY = 1, 1
	} else {
		switch cfg.profile {
		case 0:
			cfg.subX, cfg.subY = 1, 1
		case 1:
			cfg.subX, cfg.subY = 0, 0
		case 2:
			if cfg.bitDepth == 12 {
				cfg.subX = int(c.bit())
				bw.put(uint32(cfg.subX), 1)
				if cfg.subX != 0 {
					cfg.subY = int(c.bit())
					bw.put(uint32(cfg.subY), 1)
				}
			} else {
				cfg.subX, cfg.subY = 1, 0 // 4:2:2
			}
		}
		if cfg.subX != 0 && cfg.subY != 0 {
			bw.put(uint32(c.u8()&3), 2) // chroma_sample_position
		}
		cfg.sepUVDeltaQ = c.bit() != 0
		bw.put(b2u32(cfg.sepUVDeltaQ), 1)
	}
	bw.put(b2u32(cfg.filmGrainPresent), 1)
	bw.trailing()
	return cfg, wrapOBU(OBU_SEQUENCE_HEADER, bw.buf)
}

func b2u32(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

type av1FrameOpts struct {
	frameType    int // KEY_FRAME, INTER_FRAME, INTRA_ONLY_FRAME, SWITCH_FRAME
	showExisting bool
	showFrame    bool
	w, h         int // if > 0 and override, use these
	overrideSize bool
	splitGroups  bool // emit OBU_FRAME_HEADER + OBU_TILE_GROUP(s) instead of OBU_FRAME
}

// buildAV1FrameOBUs writes a valid AV1 uncompressed frame header matching cfg,
// followed by tile data (uniform tile layout with 1..4 cols x 1..4 rows).
// Returns the OBUs and expected (upscaledW, frameH).
func buildAV1FrameOBUs(c *deepCursor, cfg av1SeqCfg, opt av1FrameOpts) ([]byte, int, int) {
	var bw av1BitW
	idLen := 0
	if cfg.frameIDPresent {
		idLen = cfg.addFrameIDLenM1 + cfg.deltaFrameIDLenM2 + 3
	}
	if cfg.reducedStill {
		opt.frameType = KEY_FRAME
		opt.showFrame = true
		opt.showExisting = false
	} else {
		if opt.showExisting {
			bw.put(1, 1)
			bw.put(uint32(c.u8()&7), 3)
			if cfg.frameIDPresent {
				bw.put(uint32(c.u16()), idLen)
			}
			bw.trailing()
			return wrapOBU(OBU_FRAME_HEADER, bw.buf), 0, 0
		}
		bw.put(0, 1) // show_existing_frame = 0
		bw.put(uint32(opt.frameType&3), 2)
		bw.put(b2u32(opt.showFrame), 1)
	}
	showableFrame := opt.frameType != KEY_FRAME
	if !cfg.reducedStill && !opt.showFrame {
		showableFrame = c.bit() != 0
		bw.put(b2u32(showableFrame), 1) // showable_frame
	}
	isIntra := opt.frameType == KEY_FRAME || opt.frameType == INTRA_ONLY_FRAME
	errRes := opt.frameType == SWITCH_FRAME || (opt.frameType == KEY_FRAME && opt.showFrame)
	if !cfg.reducedStill && !errRes {
		errRes = c.bit() != 0
		bw.put(b2u32(errRes), 1)
	}
	disableCdf := c.bit() != 0
	bw.put(b2u32(disableCdf), 1)

	allowSCT := false
	if cfg.forceScreenContent == SELECT_SCREEN_CONTENT_TOOLS {
		allowSCT = c.bit() != 0
		bw.put(b2u32(allowSCT), 1)
	} else {
		allowSCT = cfg.forceScreenContent != 0
	}
	forceIntMV := false
	if allowSCT {
		if cfg.forceIntegerMV == SELECT_INTEGER_MV {
			forceIntMV = c.bit() != 0
			bw.put(b2u32(forceIntMV), 1)
		} else {
			forceIntMV = cfg.forceIntegerMV != 0
		}
	}
	if isIntra {
		forceIntMV = true
	}
	if cfg.frameIDPresent {
		bw.put(uint32(c.u16()), idLen)
	}
	sizeOverride := false
	if opt.frameType == SWITCH_FRAME {
		sizeOverride = true
	} else if !cfg.reducedStill {
		sizeOverride = opt.overrideSize
		bw.put(b2u32(sizeOverride), 1)
	}
	if cfg.orderHintBits > 0 {
		bw.put(uint32(c.u8()), cfg.orderHintBits)
	}
	primaryRef := PRIMARY_REF_NONE
	if !isIntra && !errRes {
		primaryRef = int(c.u8() & 7)
		bw.put(uint32(primaryRef), 3)
	}
	refreshFlags := 0xff
	if !(opt.frameType == SWITCH_FRAME || (opt.frameType == KEY_FRAME && opt.showFrame)) {
		refreshFlags = int(c.u8())
		bw.put(uint32(refreshFlags), 8)
	}
	if (!isIntra || refreshFlags != 0xff) && errRes && cfg.enableOrderHint {
		for i := 0; i < NUM_REF_FRAMES; i++ {
			bw.put(uint32(c.u8()), cfg.orderHintBits)
		}
	}

	writeSuperres := func(w int) (upscaledW, frameW int) {
		upscaledW = w
		denom := SUPERRES_NUM
		if cfg.enableSuperres {
			if c.bit() != 0 {
				bw.put(1, 1)
				d := int(c.u8() & 7)
				bw.put(uint32(d), 3)
				denom = d + SUPERRES_DENOM_MIN
			} else {
				bw.put(0, 1)
			}
		}
		frameW = (upscaledW*SUPERRES_NUM + denom/2) / denom
		return upscaledW, frameW
	}
	writeFrameSize := func() (upscaledW, frameW, frameH int) {
		w, h := cfg.maxW, cfg.maxH
		if sizeOverride {
			if opt.w > 0 && opt.h > 0 {
				w, h = opt.w, opt.h
			}
			bw.put(uint32(w-1), 16)
			bw.put(uint32(h-1), 16)
		}
		upscaledW, frameW = writeSuperres(w)
		return upscaledW, frameW, h
	}
	writeRenderSize := func() {
		if c.u8()&7 == 0 {
			bw.put(1, 1)
			bw.put(uint32(c.u8()), 16)
			bw.put(uint32(c.u8()), 16)
		} else {
			bw.put(0, 1)
		}
	}

	var upscaledW, frameW, frameH int
	allowIntrabc := false
	allowHP := false
	if isIntra {
		upscaledW, frameW, frameH = writeFrameSize()
		writeRenderSize()
		if allowSCT && upscaledW == frameW {
			allowIntrabc = c.bit() != 0
			bw.put(b2u32(allowIntrabc), 1)
		}
	} else {
		shortSig := false
		if cfg.enableOrderHint {
			shortSig = c.bit() != 0
			bw.put(b2u32(shortSig), 1)
			if shortSig {
				bw.put(uint32(c.u8()&7), 3)
				bw.put(uint32(c.u8()&7), 3)
			}
		}
		for i := 0; i < REFS_PER_FRAME; i++ {
			if !shortSig {
				bw.put(uint32(c.u8()&7), 3)
			}
			if cfg.frameIDPresent {
				bw.put(uint32(c.u8()), cfg.deltaFrameIDLenM2+2)
			}
		}
		if sizeOverride && !errRes {
			// Emit found_ref = 0 for all 7 refs, then explicit size (or occasionally set found_ref=1)
			// Note: if found_ref=1, we don't know exact ref dims without tracking, which is fine for tile_info
			// as long as we keep 1x1 uniform tiles (0 bits when sbCols/sbRows==1 or 0-terminated).
			// To keep tile_info exact, always emit found_ref=0 here; FuzzVideoDecode raw covers found_ref=1 too,
			// and we track ref dims in FuzzAV1StructuredVideo when needed.
			for i := 0; i < REFS_PER_FRAME; i++ {
				bw.put(0, 1)
			}
			upscaledW, frameW, frameH = writeFrameSize()
			writeRenderSize()
		} else {
			upscaledW, frameW, frameH = writeFrameSize()
			writeRenderSize()
		}
		if !forceIntMV {
			allowHP = c.bit() != 0
			bw.put(b2u32(allowHP), 1)
		}
		if c.bit() != 0 {
			bw.put(1, 1) // is_filter_switchable
		} else {
			bw.put(0, 1)
			bw.put(uint32(c.u8()&3), 2)
		}
		bw.put(c.bit(), 1) // is_motion_mode_switchable
		if !errRes && cfg.enableRefFrameMvs {
			bw.put(c.bit(), 1) // use_ref_frame_mvs
		}
	}

	if !cfg.reducedStill && !disableCdf {
		bw.put(c.bit(), 1) // disable_frame_end_update_cdf
	}

	// tile_info(): uniform spacing with 1..min(4, sb) cols/rows.
	miCols := 2 * ((frameW + 7) >> 3)
	miRows := 2 * ((frameH + 7) >> 3)
	sbShift := 4
	if cfg.sb128 {
		sbShift = 5
	}
	sbCols := (miCols + (1 << uint(sbShift)) - 1) >> uint(sbShift)
	sbRows := (miRows + (1 << uint(sbShift)) - 1) >> uint(sbShift)
	sbSize := sbShift + 2
	maxTileWidthSb := MAX_TILE_WIDTH >> uint(sbSize)
	maxTileAreaSb := MAX_TILE_AREA >> uint(2*sbSize)
	minLog2Cols := tileLog2(maxTileWidthSb, sbCols)
	maxLog2Cols := tileLog2(1, min(sbCols, MAX_TILE_COLS))
	maxLog2Rows := tileLog2(1, min(sbRows, MAX_TILE_ROWS))
	minLog2Tiles := max(minLog2Cols, tileLog2(maxTileAreaSb, sbRows*sbCols))

	bw.put(1, 1) // uniform_tile_spacing_flag = 1
	tileColsLog2 := minLog2Cols
	wantCols := min(maxLog2Cols, minLog2Cols+int(c.u8()&3))
	for tileColsLog2 < wantCols {
		bw.put(1, 1)
		tileColsLog2++
	}
	if tileColsLog2 < maxLog2Cols {
		bw.put(0, 1)
	}
	tileWidthSb := (sbCols + (1 << uint(tileColsLog2)) - 1) >> uint(tileColsLog2)
	tileCols := (sbCols + tileWidthSb - 1) / tileWidthSb

	minLog2Rows := max(minLog2Tiles-tileColsLog2, 0)
	tileRowsLog2 := minLog2Rows
	wantRows := min(maxLog2Rows, minLog2Rows+int(c.u8()&3))
	for tileRowsLog2 < wantRows {
		bw.put(1, 1)
		tileRowsLog2++
	}
	if tileRowsLog2 < maxLog2Rows {
		bw.put(0, 1)
	}
	tileHeightSb := (sbRows + (1 << uint(tileRowsLog2)) - 1) >> uint(tileRowsLog2)
	tileRows := (sbRows + tileHeightSb - 1) / tileHeightSb

	numTiles := tileCols * tileRows
	tileSizeBytes := 1
	if tileColsLog2 > 0 || tileRowsLog2 > 0 {
		ctxTile := int(c.u8()) % numTiles
		bw.put(uint32(ctxTile), tileRowsLog2+tileColsLog2)
		tsb := int(c.u8() & 3)
		tileSizeBytes = tsb + 1
		bw.put(uint32(tsb), 2)
	}

	// quantization_params()
	baseQ := int(c.u8())
	if baseQ&15 == 0 {
		baseQ = 0 // hit lossless
	}
	bw.put(uint32(baseQ), 8)
	writeDeltaQ := func() int {
		if baseQ != 0 && c.u8()&3 == 0 {
			bw.put(1, 1)
			v := int(int8(c.u8())) % 32
			bw.su(v, 7)
			return v
		}
		bw.put(0, 1)
		return 0
	}
	dQY := writeDeltaQ()
	dQUD, dQUA, dQVD, dQVA := 0, 0, 0, 0
	if !cfg.mono {
		diffUV := false
		if cfg.sepUVDeltaQ {
			diffUV = c.bit() != 0
			bw.put(b2u32(diffUV), 1)
		}
		dQUD = writeDeltaQ()
		dQUA = writeDeltaQ()
		if diffUV {
			dQVD = writeDeltaQ()
			dQVA = writeDeltaQ()
		} else {
			dQVD, dQVA = dQUD, dQUA
		}
	}
	if c.u8()&3 == 0 {
		bw.put(1, 1) // using_qmatrix
		bw.put(uint32(c.u8()&15), 4)
		bw.put(uint32(c.u8()&15), 4)
		if cfg.sepUVDeltaQ {
			bw.put(uint32(c.u8()&15), 4)
		}
	} else {
		bw.put(0, 1)
	}

	// segmentation_params()
	segEnabled := c.u8()&3 == 0
	bw.put(b2u32(segEnabled), 1)
	allZeroSeg := true
	if segEnabled {
		updateMap := true
		updateData := true
		if primaryRef != PRIMARY_REF_NONE {
			updateMap = c.bit() != 0
			bw.put(b2u32(updateMap), 1)
			if updateMap {
				bw.put(c.bit(), 1) // temporal_update
			}
			updateData = c.bit() != 0
			bw.put(b2u32(updateData), 1)
		}
		if updateData {
			for i := 0; i < MAX_SEGMENTS; i++ {
				for j := 0; j < SEG_LVL_MAX; j++ {
					if c.u8()&15 == 0 {
						bw.put(1, 1)
						nb := Segmentation_Feature_Bits[j]
						if Segmentation_Feature_Signed[j] == 1 {
							bw.su(int(int8(c.u8())), 1+nb)
						} else if nb > 0 {
							bw.put(uint32(c.u8()), nb)
						}
						if j == SEG_LVL_ALT_Q {
							allZeroSeg = false
						}
					} else {
						bw.put(0, 1)
					}
				}
			}
		} else {
			allZeroSeg = false
		}
	}

	// delta_q_params & delta_lf_params
	deltaQPresent := false
	if baseQ > 0 {
		deltaQPresent = c.bit() != 0
		bw.put(b2u32(deltaQPresent), 1)
		if deltaQPresent {
			bw.put(uint32(c.u8()&3), 2)
			if !allowIntrabc {
				dlf := c.bit() != 0
				bw.put(b2u32(dlf), 1)
				if dlf {
					bw.put(uint32(c.u8()&3), 2)
					bw.put(c.bit(), 1) // delta_lf_multi
				}
			}
		}
	}

	codedLossless := baseQ == 0 && dQY == 0 && dQUD == 0 && dQUA == 0 && dQVD == 0 && dQVA == 0 && allZeroSeg
	allLossless := codedLossless && frameW == upscaledW

	// loop_filter_params()
	if !(codedLossless || allowIntrabc) {
		l0 := c.u8() & 63
		l1 := c.u8() & 63
		bw.put(uint32(l0), 6)
		bw.put(uint32(l1), 6)
		if !cfg.mono && (l0 != 0 || l1 != 0) {
			bw.put(uint32(c.u8()&63), 6)
			bw.put(uint32(c.u8()&63), 6)
		}
		bw.put(uint32(c.u8()&7), 3) // sharpness
		if c.bit() != 0 {
			bw.put(1, 1)
			if c.bit() != 0 {
				bw.put(1, 1)
				for i := 0; i < TOTAL_REFS_PER_FRAME; i++ {
					if c.bit() != 0 {
						bw.put(1, 1)
						bw.su(int(int8(c.u8())), 7)
					} else {
						bw.put(0, 1)
					}
				}
				for i := 0; i < 2; i++ {
					if c.bit() != 0 {
						bw.put(1, 1)
						bw.su(int(int8(c.u8())), 7)
					} else {
						bw.put(0, 1)
					}
				}
			} else {
				bw.put(0, 1)
			}
		} else {
			bw.put(0, 1)
		}
	}

	// cdef_params()
	if !(codedLossless || allowIntrabc || !cfg.enableCdef) {
		bw.put(uint32(c.u8()&3), 2) // damping
		cbits := int(c.u8() & 3)
		bw.put(uint32(cbits), 2)
		for i := 0; i < 1<<uint(cbits); i++ {
			bw.put(uint32(c.u8()&15), 4)
			bw.put(uint32(c.u8()&3), 2)
			if !cfg.mono {
				bw.put(uint32(c.u8()&15), 4)
				bw.put(uint32(c.u8()&3), 2)
			}
		}
	}

	// lr_params()
	if !(allLossless || allowIntrabc || !cfg.enableRestoration) {
		usesLr := false
		usesChromaLr := false
		np := 3
		if cfg.mono {
			np = 1
		}
		for i := 0; i < np; i++ {
			t := c.u8() & 3
			bw.put(uint32(t), 2)
			if t != 0 {
				usesLr = true
				if i > 0 {
					usesChromaLr = true
				}
			}
		}
		if usesLr {
			if cfg.sb128 {
				bw.put(c.bit(), 1)
			} else {
				s := c.bit()
				bw.put(s, 1)
				if s != 0 {
					bw.put(c.bit(), 1)
				}
			}
			if cfg.subX != 0 && cfg.subY != 0 && usesChromaLr {
				bw.put(c.bit(), 1)
			}
		}
	}

	// read_tx_mode()
	if !codedLossless {
		bw.put(c.bit(), 1)
	}
	// frame_reference_mode()
	if !isIntra {
		bw.put(c.bit(), 1)
	}
	// skip_mode_params(): only read if skipModeAllowed (depends on ref order hints),
	// so keep orderHint=0 or let remaining bits naturally align; note if enableOrderHint
	// and !isIntra and reference_select, decoder might read 1 bit here depending on refs.
	// allow_warped_motion
	if !isIntra && !errRes && cfg.enableWarped {
		bw.put(c.bit(), 1)
	}
	bw.put(c.bit(), 1) // reduced_tx_set

	// global_motion_params(): mix IDENTITY and TRANSLATION/ROTZOOM/AFFINE
	// so global motion and warped motion paths are heavily exercised.
	if !isIntra {
		for ref := LAST_FRAME; ref <= ALTREF_FRAME; ref++ {
			if c.u8()&7 != 0 {
				bw.put(0, 1) // IDENTITY
				continue
			}
			bw.put(1, 1) // is_global
			gmMode := c.u8() % 3
			switch gmMode {
			case 0: // TRANSLATION: is_rot_zoom=0, is_translation=1
				bw.put(0, 1)
				bw.put(1, 1)
				// 2 params via decodeSubexp: write short valid subexp codes (0 + 3 bits = 0..7)
				bw.put(0, 1)
				bw.put(uint32(c.u8()&7), 3)
				bw.put(0, 1)
				bw.put(uint32(c.u8()&7), 3)
			case 1: // ROTZOOM: is_rot_zoom=1 -> 4 params (2,3,0,1)
				bw.put(1, 1)
				for k := 0; k < 4; k++ {
					bw.put(0, 1)
					bw.put(uint32(c.u8()&7), 3)
				}
			default: // AFFINE: is_rot_zoom=0, is_translation=0 -> 6 params (2,3,4,5,0,1)
				bw.put(0, 1)
				bw.put(0, 1)
				for k := 0; k < 6; k++ {
					bw.put(0, 1)
					bw.put(uint32(c.u8()&7), 3)
				}
			}
		}
	}

	// film_grain_params()
	if cfg.filmGrainPresent && (opt.showFrame || showableFrame) {
		applyG := c.bit() != 0
		bw.put(b2u32(applyG), 1)
		if applyG {
			bw.put(uint32(c.u16()), 16) // grain_seed
			upd := true
			if opt.frameType == INTER_FRAME {
				upd = c.bit() != 0
				bw.put(b2u32(upd), 1)
			}
			if !upd {
				bw.put(uint32(c.u8()&7), 3) // film_grain_params_ref_idx
			} else {
				numY := int(c.u8() % 15) // 0..14 valid
				bw.put(uint32(numY), 4)
				curVal := 0
				for i := 0; i < numY; i++ {
					curVal += 1 + int(c.u8()&15)
					if curVal > 255-(numY-1-i) {
						curVal = 255 - (numY - 1 - i)
					}
					bw.put(uint32(curVal), 8)
					bw.put(uint32(c.u8()), 8)
				}
				chromaFromLuma := false
				if !cfg.mono {
					chromaFromLuma = c.bit() != 0
					bw.put(b2u32(chromaFromLuma), 1)
				}
				numCb, numCr := 0, 0
				if !cfg.mono && !chromaFromLuma && !(cfg.subX == 1 && cfg.subY == 1 && numY == 0) {
					numCb = int(c.u8() % 11)
					numCr = int(c.u8() % 11)
					if cfg.subX == 1 && cfg.subY == 1 && (numCb == 0) != (numCr == 0) {
						numCr = numCb
					}
					bw.put(uint32(numCb), 4)
					cv := 0
					for i := 0; i < numCb; i++ {
						cv += 1 + int(c.u8()&15)
						if cv > 255-(numCb-1-i) {
							cv = 255 - (numCb - 1 - i)
						}
						bw.put(uint32(cv), 8)
						bw.put(uint32(c.u8()), 8)
					}
					bw.put(uint32(numCr), 4)
					cv = 0
					for i := 0; i < numCr; i++ {
						cv += 1 + int(c.u8()&15)
						if cv > 255-(numCr-1-i) {
							cv = 255 - (numCr - 1 - i)
						}
						bw.put(uint32(cv), 8)
						bw.put(uint32(c.u8()), 8)
					}
				}
				bw.put(uint32(c.u8()&3), 2) // grain_scaling_minus_8
				lag := int(c.u8() & 3)
				bw.put(uint32(lag), 2) // ar_coeff_lag
				numPosLuma := 2 * lag * (lag + 1)
				numPosChroma := numPosLuma
				if numY != 0 {
					numPosChroma = numPosLuma + 1
					for i := 0; i < numPosLuma; i++ {
						bw.put(uint32(c.u8()), 8)
					}
				}
				if chromaFromLuma || numCb != 0 {
					for i := 0; i < numPosChroma; i++ {
						bw.put(uint32(c.u8()), 8)
					}
				}
				if chromaFromLuma || numCr != 0 {
					for i := 0; i < numPosChroma; i++ {
						bw.put(uint32(c.u8()), 8)
					}
				}
				bw.put(uint32(c.u8()&3), 2) // ar_coeff_shift_minus_6
				bw.put(uint32(c.u8()&3), 2) // grain_scale_shift
				if numCb != 0 {
					bw.put(uint32(c.u8()), 8)
					bw.put(uint32(c.u8()), 8)
					bw.put(uint32(c.u16()&511), 9)
				}
				if numCr != 0 {
					bw.put(uint32(c.u8()), 8)
					bw.put(uint32(c.u8()), 8)
					bw.put(uint32(c.u16()&511), 9)
				}
				bw.put(c.bit(), 1) // overlap_flag
				bw.put(c.bit(), 1) // clip_to_restricted_range
			}
		}
	}

	// Build tile group payload(s).
	tileBytes := c.rest()
	if len(tileBytes) < numTiles*2 {
		pad := make([]byte, numTiles*2)
		copy(pad, tileBytes)
		tileBytes = pad
	}

	buildTileGroup := func(start, end int, chunk []byte) []byte {
		var tg av1BitW
		if numTiles > 1 {
			if start == 0 && end == numTiles-1 && !opt.splitGroups {
				tg.put(0, 1) // tile_start_and_end_present_flag = 0
			} else {
				tg.put(1, 1)
				tb := tileColsLog2 + tileRowsLog2
				tg.put(uint32(start), tb)
				tg.put(uint32(end), tb)
			}
		}
		tg.align()
		out := append([]byte(nil), tg.buf...)
		cnt := end - start + 1
		per := len(chunk) / cnt
		if per < 1 {
			per = 1
		}
		pos := 0
		for i := 0; i < cnt; i++ {
			e := pos + per
			if i == cnt-1 || e > len(chunk) {
				e = len(chunk)
			}
			tbuf := chunk[pos:e]
			if len(tbuf) == 0 {
				tbuf = []byte{0}
			}
			pos = e
			if i < cnt-1 {
				sz := uint32(len(tbuf) - 1)
				for b := 0; b < tileSizeBytes; b++ {
					out = append(out, byte(sz>>(8*uint(b))))
				}
			}
			out = append(out, tbuf...)
		}
		return out
	}

	if opt.splitGroups && numTiles > 1 {
		bw.trailing()
		out := wrapOBU(OBU_FRAME_HEADER, bw.buf)
		mid := numTiles / 2
		splitPos := len(tileBytes) / 2
		out = append(out, wrapOBU(OBU_TILE_GROUP, buildTileGroup(0, mid-1, tileBytes[:splitPos]))...)
		out = append(out, wrapOBU(OBU_TILE_GROUP, buildTileGroup(mid, numTiles-1, tileBytes[splitPos:]))...)
		return out, upscaledW, frameH
	}

	bw.align()
	framePayload := append([]byte(nil), bw.buf...)
	framePayload = append(framePayload, buildTileGroup(0, numTiles-1, tileBytes)...)
	return wrapOBU(OBU_FRAME, framePayload), upscaledW, frameH
}

func checkNoInternalErr(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "internal error") {
		t.Fatalf("av1 caught internal panic: %v", err)
	}
}

func checkVideoFrameDeep(t *testing.T, fr *Frame, maxW, maxH int) {
	t.Helper()
	if fr == nil || fr.Width <= 0 || fr.Height <= 0 || fr.Width > maxW || fr.Height > maxH {
		t.Fatalf("bad frame dims %+v", fr)
	}
	if fr.BitDepth != 8 && fr.BitDepth != 10 && fr.BitDepth != 12 {
		t.Fatalf("bad bit depth %d", fr.BitDepth)
	}
	np := 3
	if fr.Mono {
		np = 1
	}
	maxV := uint16((1 << uint(fr.BitDepth)) - 1)
	for p := 0; p < np; p++ {
		w, h := fr.PlaneWidth(p), fr.PlaneHeight(p)
		if fr.Stride[p] < w || len(fr.Planes[p]) < (h-1)*fr.Stride[p]+w {
			t.Fatalf("plane %d too small: %dx%d stride %d len %d", p, w, h, fr.Stride[p], len(fr.Planes[p]))
		}
		for y := 0; y < h; y++ {
			for _, v := range fr.Planes[p][y*fr.Stride[p] : y*fr.Stride[p]+w] {
				if v > maxV {
					t.Fatalf("plane %d sample %d > %d-bit max %d", p, v, fr.BitDepth, maxV)
				}
			}
		}
	}
}

func av1CoreFramesEqual(a, b *Frame) bool {
	if a.Width != b.Width || a.Height != b.Height || a.BitDepth != b.BitDepth ||
		a.Mono != b.Mono || a.SubX != b.SubX || a.SubY != b.SubY ||
		a.RenderWidth != b.RenderWidth || a.RenderHeight != b.RenderHeight {
		return false
	}
	np := 3
	if a.Mono {
		np = 1
	}
	for p := 0; p < np; p++ {
		w, h := a.PlaneWidth(p), a.PlaneHeight(p)
		for y := 0; y < h; y++ {
			ra := a.Planes[p][y*a.Stride[p] : y*a.Stride[p]+w]
			rb := b.Planes[p][y*b.Stride[p] : y*b.Stride[p]+w]
			for x := 0; x < w; x++ {
				if ra[x] != rb[x] {
					return false
				}
			}
		}
	}
	return true
}

// FuzzAV1StructuredStill generates valid AV1 sequence + frame headers for
// still images (all profiles, bit depths, subsamplings, superres, CDEF, LR,
// intrabc, palette, film grain, odd and extreme dimensions, multi-tile-group)
// and verifies Decode and ParseSequenceHeader invariants and resource limits.
func FuzzAV1StructuredStill(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{2, 33, 0xff, 0xaa, 0x55, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99})
	f.Add([]byte{1, 36, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}) // 65536x65536
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 || len(data) > 64<<10 {
			return
		}
		c := &deepCursor{b: data}
		mode := c.u8()
		cfg, seqOBU := buildAV1SeqHeader(c, true, true, 256)
		frOBU, declW, declH := buildAV1FrameOBUs(c, cfg, av1FrameOpts{
			frameType:   KEY_FRAME,
			showFrame:   true,
			splitGroups: mode&1 != 0,
		})
		stream := append(seqOBU, frOBU...)

		lim := common.Limits{MaxWidth: 512, MaxHeight: 512, MaxPixels: 256 * 256}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  2 * time.Second,
			Alloc: 64 << 20,
			Hang:  15 * time.Second,
		}, func() {
			info, serr := ParseSequenceHeader(stream)
			checkNoInternalErr(t, serr)
			if serr == nil && (info.MaxFrameWidth != cfg.maxW || info.MaxFrameHeight != cfg.maxH) {
				t.Fatalf("ParseSequenceHeader dims %dx%d != %dx%d", info.MaxFrameWidth, info.MaxFrameHeight, cfg.maxW, cfg.maxH)
			}
			fr, err := Decode(stream, Options{Limits: lim, NoFilmGrain: mode&2 != 0})
			checkNoInternalErr(t, err)
			checkDecodeResult(t, fr, err)
			if err == nil && (fr.Width != declW || fr.Height != declH) {
				t.Fatalf("decoded dims %dx%d != declared %dx%d", fr.Width, fr.Height, declW, declH)
			}
		}, data)
	})
}

// FuzzAV1StructuredVideo generates valid multi-TU AV1 video sequences with
// key frames, inter frames, switch frames, intra-only frames, mid-stream size
// changes, reference frame scaling, superres, film grain, show_existing_frame,
// and mid-stream sequence header changes; verifies invariants, Threads=1 vs
// Threads=3 determinism, absence of worker panics, and resource limits.
func FuzzAV1StructuredVideo(f *testing.F) {
	f.Add([]byte{0, 2, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24})
	f.Add([]byte{2, 4, 0xff, 0xaa, 0x55, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 8 || len(data) > 64<<10 {
			return
		}
		c := &deepCursor{b: data}
		nTUs := 2 + int(c.u8()%6) // 2..7 TUs
		resetAt := int(c.u8() % 16)
		noGrain := c.bit() != 0
		cfg, seqOBU := buildAV1SeqHeader(c, false, false, 160)

		rem := c.rest()
		per := len(rem) / nTUs
		if per < 16 {
			per = 16
		}
		var tus [][]byte
		for i := 0; i < nTUs; i++ {
			s := i * per
			e := s + per
			if i == nTUs-1 || e > len(rem) {
				e = len(rem)
			}
			var slice []byte
			if s < len(rem) {
				slice = rem[s:e]
			}
			fc := &deepCursor{b: slice}
			flags := fc.u8()
			var tu []byte
			if i == 0 || flags&1 != 0 {
				if i > 0 && flags&2 != 0 {
					// Mid-stream sequence header change (may change bit depth/subsampling).
					cfg, seqOBU = buildAV1SeqHeader(fc, false, false, 160)
				}
				tu = append(tu, seqOBU...)
			}
			fopt := av1FrameOpts{
				showFrame:   flags&4 == 0,
				splitGroups: flags&8 != 0,
			}
			if i == 0 {
				if flags&0x10 != 0 {
					fopt.frameType = INTRA_ONLY_FRAME // intra-only before any key frame
				} else {
					fopt.frameType = KEY_FRAME
				}
			} else {
				switch (flags >> 4) & 7 {
				case 0:
					fopt.frameType = KEY_FRAME
				case 1:
					fopt.frameType = INTRA_ONLY_FRAME
				case 2:
					fopt.frameType = SWITCH_FRAME
				case 3:
					fopt.showExisting = true
				default:
					fopt.frameType = INTER_FRAME
				}
			}
			if flags&0x80 != 0 {
				fopt.overrideSize = true
				fopt.w, fopt.h = pickAV1Dim(fc, false, 160)
			}
			frOBU, _, _ := buildAV1FrameOBUs(fc, cfg, fopt)
			tu = append(tu, frOBU...)
			tus = append(tus, tu)
		}

		lim := common.Limits{MaxWidth: 256, MaxHeight: 256, MaxPixels: 256 * 256}
		opt1 := VideoOptions{Options: Options{Limits: lim, NoFilmGrain: noGrain}, Threads: 1}
		opt3 := VideoOptions{Options: Options{Limits: lim, NoFilmGrain: noGrain}, Threads: 3}

		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  2 * time.Second,
			Alloc: 64 << 20,
			Hang:  15 * time.Second,
		}, func() {
			v1 := NewVideoDecoder(opt1)
			defer v1.Close()
			v3 := NewVideoDecoder(opt3)
			defer v3.Close()
			for i, tu := range tus {
				fr1, e1 := v1.Decode(tu)
				checkNoInternalErr(t, e1)
				fr3, e3 := v3.Decode(tu)
				checkNoInternalErr(t, e3)
				if (e1 == nil) != (e3 == nil) || len(fr1) != len(fr3) {
					for _, x := range fr1 {
						x.Release()
					}
					for _, x := range fr3 {
						x.Release()
					}
					t.Fatalf("TU %d mismatch: T1=(%d, %v) T3=(%d, %v)", i, len(fr1), e1, len(fr3), e3)
				}
				for j := range fr1 {
					checkVideoFrameDeep(t, fr1[j], 256, 256)
					checkVideoFrameDeep(t, fr3[j], 256, 256)
					if !av1CoreFramesEqual(fr1[j], fr3[j]) {
						t.Fatalf("TU %d frame %d differs between Threads=1 and Threads=3", i, j)
					}
					fr1[j].Release()
					fr3[j].Release()
				}
				if i == resetAt {
					v1.Reset()
					v3.Reset()
				}
			}
		}, data)
	})
}

// FuzzAV1VideoRawInvariants seeds from the repository's AV1 IVF clips and
// verifies full invariants, multi-thread determinism, no internal panics, and
// resource bounds on raw mutated temporal unit sequences.
func FuzzAV1VideoRawInvariants(f *testing.F) {
	f.Add(joinFuzzTUs(1, nil))
	ivfs, _ := filepath.Glob(filepath.Join("..", "..", "..", "..", "media", "codec", "video", "av1", "testdata", "*.ivf"))
	for i, p := range ivfs {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		tus, err := readIVF(raw)
		if err != nil || len(tus) == 0 {
			continue
		}
		if len(tus) > 6 {
			tus = tus[:6]
		}
		f.Add(joinFuzzTUs(1+i%2, tus))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 128<<10 {
			return
		}
		_, tus := splitFuzzTUs(data)
		lim := common.Limits{MaxWidth: 512, MaxHeight: 512, MaxPixels: 256 * 256}
		opt1 := VideoOptions{Options: Options{Limits: lim}, Threads: 1}
		opt3 := VideoOptions{Options: Options{Limits: lim}, Threads: 3}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  2 * time.Second,
			Alloc: 64 << 20,
			Hang:  15 * time.Second,
		}, func() {
			v1 := NewVideoDecoder(opt1)
			defer v1.Close()
			v3 := NewVideoDecoder(opt3)
			defer v3.Close()
			for i, tu := range tus {
				fr1, e1 := v1.Decode(tu)
				checkNoInternalErr(t, e1)
				fr3, e3 := v3.Decode(tu)
				checkNoInternalErr(t, e3)
				if (e1 == nil) != (e3 == nil) || len(fr1) != len(fr3) {
					for _, x := range fr1 {
						x.Release()
					}
					for _, x := range fr3 {
						x.Release()
					}
					t.Fatalf("TU %d mismatch: T1=(%d, %v) T3=(%d, %v)", i, len(fr1), e1, len(fr3), e3)
				}
				for j := range fr1 {
					checkVideoFrameDeep(t, fr1[j], 512, 512)
					if !av1CoreFramesEqual(fr1[j], fr3[j]) {
						t.Fatalf("TU %d frame %d differs between Threads=1 and Threads=3", i, j)
					}
					fr1[j].Release()
					fr3[j].Release()
				}
			}
		}, data)
	})
}

var _ = binary.BigEndian
