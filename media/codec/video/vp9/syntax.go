// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

import (
	"browser/media"
	"browser/media/codec/video"
)

// Header-only parsing for hardware decoders (platform/vaapi through
// media/codec/video/hw): the same uncompressed-header parser the decoder
// uses (parseUncompressedHeader), driven by a Decoder that never decodes.
// It tracks exactly the state the headers depend on: the size and colour
// format of each reference slot, the colour config of the last intra
// frame, loop filter deltas and segmentation features. Every value a
// hardware decoder is given comes out of here already range checked.

// SegmentParams are one segment's derived parameters for this frame.
type SegmentParams struct {
	RefEnabled bool // SEG_LVL_REF_FRAME active
	Ref        int  // its reference frame (0 intra, 1 last, 2 golden, 3 altref)
	Skip       bool // SEG_LVL_SKIP active
	// Dequant is [0 luma, 1 chroma][0 DC, 1 AC] (libvpx y_dequant /
	// uv_dequant for the segment's qindex).
	Dequant [2][2]int16
	// FilterLevel is [ref frame][mode delta 0/1] (vp9_loop_filter_frame_init
	// lvl[seg]); all zero when the frame's filter level is 0.
	FilterLevel [4][2]uint8
}

// FrameHeader is one frame's uncompressed header with the persistent
// state it selects (loop filter deltas, segmentation) resolved.
type FrameHeader struct {
	Profile      int
	ShowExisting bool // show_existing_frame: only Profile, ExistingIdx, Size and the colour fields are set
	ExistingIdx  int

	KeyFrame     bool
	ShowFrame    bool
	ErrorRes     bool
	IntraOnly    bool
	ResetContext int

	BitDepth               int // 8, 10, 12
	SubX, SubY             int
	ColorSpace, ColorRange int // VP9 color_space, color_range (1 = full)

	RefreshFlags int    // refresh_frame_flags (8 slots)
	RefIdx       [3]int // slots of LAST, GOLDEN, ALTREF
	SignBias     [3]bool

	Width, Height             int
	RenderWidth, RenderHeight int

	AllowHP bool
	// InterpFilter uses libvpx INTERP_FILTER values: 0 EIGHTTAP
	// (regular), 1 smooth, 2 sharp, 3 bilinear, 4 switchable.
	InterpFilter int

	RefreshContext bool
	ParallelMode   bool
	ContextIdx     int

	FilterLevel    int
	Sharpness      int
	LFDeltaEnabled bool
	RefDeltas      [4]int8
	ModeDeltas     [2]int8

	BaseQ                          int
	YDCDelta, UVDCDelta, UVACDelta int
	Lossless                       bool

	SegEnabled        bool
	SegUpdateMap      bool
	SegTemporalUpdate bool
	SegUpdateData     bool
	SegAbsDelta       bool
	SegTreeProbs      [7]uint8
	SegPredProbs      [3]uint8 // 255 when not temporally updated
	Segments          [maxSegments]SegmentParams

	Log2TileCols, Log2TileRows int

	HeaderSize     int // bytes of the uncompressed header
	CompressedSize int // bytes of the compressed header (first_partition_size)
	Size           int // bytes of the frame
}

// Color returns the frame's colour description (container is the
// container's description, nil when none), as the software decoder
// reports it.
func (h *FrameHeader) Color(container *media.ColorInfo) media.ColorInfo {
	ci := colorInfo(h.ColorSpace, h.ColorRange)
	if container != nil {
		ci = mergeContainerColor(ci, *container, h.ColorSpace)
	}
	return ci
}

// HeaderParser parses the frame headers of one VP9 stream. Not safe for
// concurrent use.
type HeaderParser struct {
	d *Decoder
}

// NewHeaderParser returns a parser whose frame size limits come from o.
func NewHeaderParser(o video.Options) *HeaderParser {
	p := &HeaderParser{d: &Decoder{needKey: true, box: &schedBox{}}}
	p.d.SetOptions(o)
	p.d.lf.setDefaultDeltas()
	return p
}

// Reset drops the reference state (seek, decoder flush): the next frame
// must be a key frame or an intra-only frame.
func (p *HeaderParser) Reset() {
	p.d.refs = [8]*frameBuf{}
	p.d.needKey = true
}

// NeedKey reports whether the parser waits for a key frame.
func (p *HeaderParser) NeedKey() bool { return p.d.needKey }

// Frames appends the frames of one sample (superframe index aware) to
// dst. A sample without an index is one frame.
func Frames(dst [][]byte, data []byte) ([][]byte, error) {
	if len(data) == 0 {
		return dst, nil
	}
	if len(data) > media.MaxSampleSize {
		return dst, video.ErrTooLarge
	}
	sizes, err := parseSuperframeIndex(data)
	if err != nil {
		return dst, err
	}
	if sizes == nil {
		return append(dst, data), nil
	}
	off := 0
	for _, sz := range sizes {
		if sz < 0 || sz > len(data)-off {
			return dst, video.Corruptf("vp9: invalid frame size in superframe index")
		}
		if sz == 0 {
			continue // libvpx skips empty frames in an index
		}
		dst = append(dst, data[off:off+sz])
		off += sz
	}
	return dst, nil
}

// Parse parses one frame (an element of Frames) into h and advances the
// stream state as if the frame had been decoded. It checks everything a
// decoder relies on before reading the tiles: header syntax, sizes
// against the limits and the references, the compressed header's marker
// bit, and the tile size fields. On error the state may be partly
// updated; the caller should then wait for a key frame (Reset).
func (p *HeaderParser) Parse(frame []byte, h *FrameHeader) (err error) {
	defer video.Guard(&err, func() { p.Reset() })
	d := p.d
	*h = FrameHeader{Size: len(frame)}
	if len(frame) == 0 {
		return video.Corruptf("vp9: empty frame")
	}
	var fh frameHeader
	if err := d.parseUncompressedHeader(frame, &fh); err != nil {
		return err
	}
	h.Profile = fh.profile
	h.ColorSpace, h.ColorRange = d.colorSpace, d.colorRange
	h.BitDepth, h.SubX, h.SubY = d.bitDepth, d.ssx, d.ssy
	if fh.showExisting {
		h.ShowExisting, h.ExistingIdx = true, fh.existingIdx
		ref := d.refs[fh.existingIdx]
		if ref == nil {
			return video.Corruptf("vp9: show_existing_frame of an empty slot")
		}
		if d.needKey {
			return video.ErrNeedKeyFrame
		}
		h.Width, h.Height = ref.w, ref.h
		h.RenderWidth, h.RenderHeight = ref.renderW, ref.renderH
		h.BitDepth, h.SubX, h.SubY = ref.bitDepth, ref.ssx, ref.ssy
		h.ColorSpace, h.ColorRange = ref.colorSpace, ref.colorRange
		return nil
	}
	if d.needKey && !fh.isIntra() {
		return video.ErrNeedKeyFrame
	}
	if fh.headerSize+fh.compressedSize > len(frame) {
		return video.Corruptf("vp9: truncated packet or corrupt header length")
	}
	var bd boolDecoder
	if !bd.init(frame[fh.headerSize : fh.headerSize+fh.compressedSize]) {
		return video.Corruptf("vp9: compressed header marker bit set")
	}
	if err := checkTiles(&fh, frame[fh.headerSize+fh.compressedSize:]); err != nil {
		return err
	}
	if fh.isIntra() && fh.frameType != keyFrame && d.needKey {
		// libvpx need_resync: an intra-only frame resets the reference map.
		d.refs = [8]*frameBuf{}
	}

	h.KeyFrame = fh.frameType == keyFrame
	h.ShowFrame, h.ErrorRes, h.IntraOnly = fh.showFrame, fh.errorRes, fh.intraOnly
	h.ResetContext = fh.resetContext
	h.BitDepth, h.SubX, h.SubY = fh.bitDepth, fh.ssx, fh.ssy
	h.ColorSpace, h.ColorRange = fh.colorSpace, fh.colorRange
	h.RefreshFlags = fh.refreshFlags
	if !fh.isIntra() {
		h.RefIdx = fh.refIdx
		h.SignBias = [3]bool{fh.signBias[refLast], fh.signBias[refGolden], fh.signBias[refAltref]}
	}
	h.Width, h.Height = fh.width, fh.height
	h.RenderWidth, h.RenderHeight = fh.renderW, fh.renderH
	h.AllowHP = fh.allowHP
	h.InterpFilter = fh.interpFilter
	h.RefreshContext, h.ParallelMode, h.ContextIdx = fh.refreshContext, fh.parallelMode, fh.contextIdx
	h.FilterLevel, h.Sharpness = d.lf.level, d.lf.sharpness
	h.LFDeltaEnabled = d.lf.deltaEnabled
	h.RefDeltas, h.ModeDeltas = d.lf.refDeltas, d.lf.modeDeltas
	h.BaseQ, h.YDCDelta, h.UVDCDelta, h.UVACDelta = fh.baseQ, fh.yDCDelta, fh.uvDCDelta, fh.uvACDelta
	h.Lossless = fh.lossless
	seg := &d.seg
	h.SegEnabled, h.SegUpdateMap = seg.enabled, seg.enabled && seg.updateMap
	h.SegTemporalUpdate = h.SegUpdateMap && seg.temporalUpdate
	h.SegUpdateData, h.SegAbsDelta = seg.updateData, seg.absDelta
	h.SegTreeProbs = seg.treeProbs
	h.SegPredProbs = [3]uint8{255, 255, 255}
	if h.SegTemporalUpdate {
		h.SegPredProbs = seg.predProbs
	}
	p.segmentParams(&fh, h)
	h.Log2TileCols, h.Log2TileRows = fh.log2TileCols, fh.log2TileRows
	h.HeaderSize, h.CompressedSize = fh.headerSize, fh.compressedSize

	// Reference update (swap_frame_buffers): the slots keep the format
	// later headers check against.
	nb := &frameBuf{w: fh.width, h: fh.height, ssx: fh.ssx, ssy: fh.ssy, bitDepth: fh.bitDepth,
		colorSpace: fh.colorSpace, colorRange: fh.colorRange, renderW: fh.renderW, renderH: fh.renderH}
	for i := 0; i < 8; i++ {
		if fh.refreshFlags&(1<<uint(i)) != 0 {
			d.refs[i] = nb
		}
	}
	d.needKey = false
	d.lastW, d.lastH = fh.width, fh.height
	return nil
}

// checkTiles validates the tile size fields (get_tile_buffers) of the
// tile data that follows the compressed header.
func checkTiles(h *frameHeader, data []byte) error {
	cols, rows := 1<<uint(h.log2TileCols), 1<<uint(h.log2TileRows)
	pos := 0
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			last := r == rows-1 && c == cols-1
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
			var bd boolDecoder
			if !bd.init(data[pos : pos+size]) {
				return video.Corruptf("vp9: tile marker bit set")
			}
			pos += size
		}
	}
	return nil
}

// segmentParams fills h.Segments like setupFrame's dequantisation and
// loop filter level tables (vp9_init_dequantizer / vp9_loop_filter_frame_init).
func (p *HeaderParser) segmentParams(fh *frameHeader, h *FrameHeader) {
	d := p.d
	dcT, acT := &dcQLookup, &acQLookup
	switch fh.bitDepth {
	case 10:
		dcT, acT = &dcQLookup10, &acQLookup10
	case 12:
		dcT, acT = &dcQLookup12, &acQLookup12
	}
	q := func(t *[256]int16, v int) int16 { return t[clampInt(v, 0, 255)] }
	lvl := d.lf.level
	scale := 1 << uint(lvl>>5)
	for s := 0; s < maxSegments; s++ {
		sp := &h.Segments[s]
		sp.RefEnabled = d.seg.active(s, segLvlRefFrame)
		if sp.RefEnabled {
			sp.Ref = clampInt(int(d.seg.featureData[s][segLvlRefFrame]), 0, 3)
		}
		sp.Skip = d.seg.active(s, segLvlSkip)
		qi := fh.baseQ
		if d.seg.active(s, segLvlAltQ) {
			data := int(d.seg.featureData[s][segLvlAltQ])
			if !d.seg.absDelta {
				data += fh.baseQ
			}
			qi = clampInt(data, 0, 255)
		}
		sp.Dequant[0][0] = q(dcT, qi+fh.yDCDelta)
		sp.Dequant[0][1] = q(acT, qi)
		sp.Dequant[1][0] = q(dcT, qi+fh.uvDCDelta)
		sp.Dequant[1][1] = q(acT, qi+fh.uvACDelta)
		if lvl == 0 {
			continue
		}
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
				sp.FilterLevel[r] = [2]uint8{uint8(lvlSeg), uint8(lvlSeg)}
			}
			continue
		}
		intra := uint8(clampInt(lvlSeg+int(d.lf.refDeltas[refIntra])*scale, 0, maxLoopFilter))
		sp.FilterLevel[refIntra] = [2]uint8{intra, intra}
		for r := refLast; r <= refAltref; r++ {
			for m := 0; m < 2; m++ {
				v := lvlSeg + int(d.lf.refDeltas[r])*scale + int(d.lf.modeDeltas[m])*scale
				sp.FilterLevel[r][m] = uint8(clampInt(v, 0, maxLoopFilter))
			}
		}
	}
}
