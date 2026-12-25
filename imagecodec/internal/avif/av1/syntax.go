package av1

import (
	"browser/imagecodec/internal/avif/av1/grain"
	"browser/imagecodec/internal/avif/av1/mc"
	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Header-only parsing for hardware decoders (media/codec/video/hw and
// platform/vaapi, through imagecodec/av1video): the VideoDecoder's own
// OBU walk, sequence header and uncompressed_header() parsers, run
// without decoding tiles. The reference frame state the headers read
// (sizes, order hints, frame types, loop filter deltas, segmentation
// features, global motion and film grain parameters) is updated by the
// reference update process (7.20) like a decode would. Additive: the
// decoding paths do not use this file.

// SeqHeader is the active sequence header's values a hardware decoder
// needs.
type SeqHeader struct {
	Profile                  int
	StillPicture             bool
	ReducedStillPicture      bool
	Use128x128Superblock     bool
	EnableFilterIntra        bool
	EnableIntraEdgeFilter    bool
	EnableInterintraCompound bool
	EnableMaskedCompound     bool
	EnableDualFilter         bool
	EnableOrderHint          bool
	EnableJntComp            bool
	EnableCdef               bool
	EnableRestoration        bool
	EnableSuperres           bool
	OrderHintBits            int
	BitDepth                 int
	MonoChrome               bool
	SubX, SubY               int
	ColorRange               bool
	ChromaSamplePosition     int
	ColorPrimaries           int
	TransferCharacteristics  int
	MatrixCoefficients       int
	FilmGrainParamsPresent   bool
	MaxFrameWidth            int
	MaxFrameHeight           int
	OperatingPointIdc        int
}

// FilmGrain is film_grain_params() after load_grain_params (the values
// to apply to this frame).
type FilmGrain struct {
	ApplyGrain            bool
	GrainSeed             int
	NumYPoints            int
	PointYValue           [14]int
	PointYScaling         [14]int
	ChromaScalingFromLuma bool
	NumCbPoints           int
	PointCbValue          [10]int
	PointCbScaling        [10]int
	NumCrPoints           int
	PointCrValue          [10]int
	PointCrScaling        [10]int
	GrainScalingMinus8    int
	ArCoeffLag            int
	ArCoeffsYPlus128      [24]int
	ArCoeffsCbPlus128     [25]int
	ArCoeffsCrPlus128     [25]int
	ArCoeffShiftMinus6    int
	GrainScaleShift       int
	CbMult, CbLumaMult    int
	CbOffset              int
	CrMult, CrLumaMult    int
	CrOffset              int
	OverlapFlag           bool
	ClipToRestricted      bool
}

// FrameHeader is one frame's uncompressed header with the state it
// loads resolved (spec variable names in Go case). Arrays indexed by
// reference frame use the spec's indices (LAST_FRAME = 1 .. ALTREF_FRAME
// = 7).
type FrameHeader struct {
	ShowExistingFrame bool
	FrameToShowMapIdx int

	FrameType                int // KEY_FRAME 0, INTER 1, INTRA_ONLY 2, SWITCH 3
	ShowFrame                bool
	ShowableFrame            bool
	ErrorResilientMode       bool
	DisableCdfUpdate         bool
	AllowScreenContentTools  bool
	ForceIntegerMV           bool
	AllowIntrabc             bool
	UseSuperres              bool
	AllowHighPrecisionMV     bool
	IsMotionModeSwitchable   bool
	UseRefFrameMvs           bool
	DisableFrameEndUpdateCdf bool
	AllowWarpedMotion        bool
	ReducedTxSet             bool
	ReferenceSelect          bool
	SkipModePresent          bool

	OrderHint         int
	PrimaryRefFrame   int // 7 = PRIMARY_REF_NONE
	RefreshFrameFlags int
	RefFrameIdx       [7]int

	FrameWidth, FrameHeight   int // FrameWidth is the coded (downscaled) width
	UpscaledWidth             int
	RenderWidth, RenderHeight int
	SuperresDenom             int

	InterpolationFilter int // 0..3, 4 = switchable

	TileCols, TileRows         int
	TileColsLog2, TileRowsLog2 int
	// TileWidthSb / TileHeightSb are each tile column's width and each
	// tile row's height in superblocks.
	TileWidthSb, TileHeightSb []int
	UniformTileSpacing        bool // the layout equals the uniform one
	ContextUpdateTileID       int

	BaseQIdx                                              int
	DeltaQYDc, DeltaQUDc, DeltaQUAc, DeltaQVDc, DeltaQVAc int
	UsingQmatrix                                          bool
	QmY, QmU, QmV                                         int
	DeltaQPresent                                         bool
	DeltaQRes                                             int // log2
	DeltaLfPresent                                        bool
	DeltaLfRes                                            int // log2
	DeltaLfMulti                                          bool
	CodedLossless, AllLossless                            bool

	SegmentationEnabled        bool
	SegmentationUpdateMap      bool
	SegmentationTemporalUpdate bool
	SegmentationUpdateData     bool
	FeatureEnabled             [8][8]bool
	FeatureData                [8][8]int

	LoopFilterLevel        [4]int
	LoopFilterSharpness    int
	LoopFilterDeltaEnabled bool
	LoopFilterRefDeltas    [8]int
	LoopFilterModeDeltas   [2]int

	CdefDamping                          int // 3..6
	CdefBits                             int
	CdefYPriStrength, CdefYSecStrength   [8]int // sec 0, 1, 2, 4
	CdefUVPriStrength, CdefUVSecStrength [8]int

	FrameRestorationType [3]int // RESTORE_NONE 0, WIENER 1, SGRPROJ 2, SWITCHABLE 3
	LoopRestorationSize  [3]int

	TxMode int // ONLY_4X4 0, TX_MODE_LARGEST 1, TX_MODE_SELECT 2

	GmType   [8]int
	GmParams [8][6]int
	GmValid  [8]bool // the shear parameters are valid (warpValid)

	FilmGrain FilmGrain
}

// Tile is one tile's data inside the parsed temporal unit.
type Tile struct {
	Offset, Size int // bytes, relative to the temporal unit passed to Parse
	Row, Col     int
}

// ParsedFrame is one frame of a temporal unit.
type ParsedFrame struct {
	Header FrameHeader
	Tiles  []Tile // empty for show_existing_frame
}

// TemporalUnit is the parse result of one temporal unit. Its slices are
// reused by the next Parse.
type TemporalUnit struct {
	Seq    *SeqHeader // active sequence header (nil before the first)
	Frames []ParsedFrame
	// NewSequence: a sequence header different from the previous one
	// arrived in this unit.
	NewSequence bool
}

// HeaderParser parses the headers of one AV1 stream. Not safe for
// concurrent use.
type HeaderParser struct {
	v       *VideoDecoder
	seq     SeqHeader
	haveSeq bool
	tu      TemporalUnit
	tiles   []Tile
	frames  []ParsedFrame
}

// placeholderBuf marks a reference slot as holding a frame (the header
// parser checks buf != nil); never pooled, never read.
var placeholderBuf = &frameBuf{}

// NewHeaderParser returns a parser; o.Limits bounds the frame size.
func NewHeaderParser(o Options) *HeaderParser {
	return &HeaderParser{v: NewVideoDecoder(VideoOptions{Options: o})}
}

// SetSequenceHeader takes the OBUs of a configuration record (av1C
// configOBUs) and makes their sequence header active.
func (p *HeaderParser) SetSequenceHeader(data []byte) (err error) {
	defer p.recoverErr(&err)
	return p.v.SetSequenceHeader(data)
}

// Reset drops the reference state (seek): the next frame must be a key
// frame. The sequence header is kept.
func (p *HeaderParser) Reset() {
	for i := range p.v.vs.refs {
		p.v.vs.refs[i] = refSlot{}
	}
	p.v.keySeen = false
}

// NeedKey reports whether the parser waits for a key frame.
func (p *HeaderParser) NeedKey() bool { return !p.v.keySeen }

func (p *HeaderParser) recoverErr(err *error) {
	if r := recover(); r != nil {
		if de, ok := r.(decodeError); ok {
			*err = de.err
		} else {
			*err = common.Errorf(common.ErrFormat, "av1: internal error in header parser: %v", r)
		}
		p.Reset()
	}
}

// Parse parses one temporal unit (low-overhead OBU format). The result
// is valid until the next call. On error the reference state may be
// partly updated: wait for a key frame (Reset).
func (p *HeaderParser) Parse(tu []byte) (res *TemporalUnit, err error) {
	defer p.recoverErr(&err)
	v := p.v
	d := &v.d
	p.tiles = p.tiles[:0]
	p.frames = p.frames[:0]
	p.tu = TemporalUnit{}
	type tileRange struct{ first, n int }
	var ranges []tileRange
	seenFrameHeader := false
	nextTile := 0
	hasExt := false
	frames := 0
	const maxFramesPerTU = 2 * NUM_REF_FRAMES
	limits := d.opt.Limits.Normalize()
	offsetOf := func(b []byte) int { return cap(tu) - cap(b) }
	finish := func() {
		seenFrameHeader = false
		p.updateRefs()
	}
	tileGroup := func(data []byte) (bool, error) {
		f := &d.fh
		numTiles := f.TileCols * f.TileRows
		b := &bitReader{data: data}
		startEnd := false
		if numTiles > 1 {
			startEnd = b.flag()
		}
		tgStart, tgEnd := 0, numTiles-1
		if numTiles > 1 && startEnd {
			tileBits := f.TileColsLog2 + f.TileRowsLog2
			tgStart = b.f(tileBits)
			tgEnd = b.f(tileBits)
		}
		b.byteAlign()
		if b.overrun {
			return false, common.Errorf(common.ErrTruncated, "av1: truncated tile group")
		}
		if tgStart != nextTile || tgEnd < tgStart || tgEnd >= numTiles {
			return false, errFormat("invalid tile group %d..%d", tgStart, tgEnd)
		}
		pos := b.bytePos()
		for tileNum := tgStart; tileNum <= tgEnd; tileNum++ {
			var size int
			if tileNum == tgEnd {
				size = len(data) - pos
			} else {
				if pos+f.TileSizeBytes > len(data) {
					return false, common.Errorf(common.ErrTruncated, "av1: truncated tile size")
				}
				var size64 uint64
				for i := 0; i < f.TileSizeBytes; i++ {
					size64 |= uint64(data[pos+i]) << uint(8*i)
				}
				size64++
				pos += f.TileSizeBytes
				if size64 > uint64(len(data)-pos) {
					return false, common.Errorf(common.ErrTruncated, "av1: truncated tile")
				}
				size = int(size64)
			}
			if size <= 0 || pos > len(data) {
				return false, errFormat("empty tile")
			}
			p.tiles = append(p.tiles, Tile{Offset: offsetOf(data[pos:]), Size: size,
				Row: tileNum / f.TileCols, Col: tileNum % f.TileCols})
			ranges[len(ranges)-1].n++
			pos += size
		}
		nextTile = tgEnd + 1
		return tgEnd == numTiles-1, nil
	}
	err = walkOBUs(tu, func(obuType int, payload []byte, truncated bool) (bool, error) {
		if truncated {
			return false, common.Errorf(common.ErrTruncated, "av1: data ends inside an OBU")
		}
		if obuType != OBU_SEQUENCE_HEADER && obuType != OBU_TEMPORAL_DELIMITER && d.seq != nil &&
			d.seq.OperatingPointIdc != 0 && hasExt {
			inTemporalLayer := (d.seq.OperatingPointIdc>>uint(d.temporal_id))&1 != 0
			inSpatialLayer := (d.seq.OperatingPointIdc>>uint(d.spatial_id+8))&1 != 0
			if !inTemporalLayer || !inSpatialLayer {
				return true, nil // drop_obu()
			}
		}
		switch obuType {
		case OBU_SEQUENCE_HEADER:
			if seenFrameHeader {
				if string(payload) == string(v.seqPayload) {
					return true, nil
				}
				return false, errFormat("sequence header changes inside a frame")
			}
			s, err := parseSequenceHeader(&bitReader{data: payload})
			if err != nil {
				return false, err
			}
			if d.seq == nil || string(payload) != string(v.seqPayload) {
				p.tu.NewSequence = true
			}
			v.setSeq(s, payload)
		case OBU_TEMPORAL_DELIMITER:
			if seenFrameHeader {
				return false, errFormat("temporal delimiter inside a frame")
			}
		case OBU_FRAME_HEADER, OBU_REDUNDANT_FRAME_HEADER, OBU_FRAME:
			if d.seq == nil {
				return false, errFormat("frame before sequence header")
			}
			if seenFrameHeader {
				if obuType == OBU_FRAME {
					return false, errFormat("unexpected frame OBU")
				}
				return true, nil // frame_header_copy()
			}
			if obuType == OBU_REDUNDANT_FRAME_HEADER {
				return true, nil
			}
			if frames >= maxFramesPerTU {
				return false, errFormat("too many frames in a temporal unit")
			}
			frames++
			b := &bitReader{data: payload}
			if err := d.parseFrameHeader(b); err != nil {
				if !v.keySeen && (!d.fh.frameTypeKnown || d.fh.frame_type != KEY_FRAME) {
					return false, ErrNeedKeyFrame
				}
				return false, err
			}
			f := &d.fh
			if f.show_existing_frame {
				if err := p.showExisting(); err != nil {
					return false, err
				}
				return true, nil
			}
			if !f.FrameIsIntra && !v.keySeen {
				return false, ErrNeedKeyFrame
			}
			if f.frame_type == INTRA_ONLY_FRAME && !v.keySeen {
				return false, ErrNeedKeyFrame
			}
			if f.UpscaledWidth > limits.MaxWidth || f.FrameHeight > limits.MaxHeight ||
				int64(f.UpscaledWidth)*int64(f.FrameHeight) > limits.MaxPixels {
				return false, common.Errorf(common.ErrLimit, "av1: frame %dx%d exceeds the limits", f.UpscaledWidth, f.FrameHeight)
			}
			// Validate film grain parameters before exporting them to hardware
			// decoders (point counts, strictly increasing point values, 4:2:0 rule).
			if f.grainParams.ApplyGrain {
				if err := f.grainParams.Validate(); err != nil {
					return false, errFormat("invalid film grain parameters")
				}
				if d.seq != nil && !d.seq.mono_chrome && d.seq.subsampling_x == 1 && d.seq.subsampling_y == 1 &&
					(f.grainParams.NumCbPoints == 0) != (f.grainParams.NumCrPoints == 0) {
					return false, errFormat("invalid 4:2:0 film grain chroma points")
				}
			}
			p.frames = append(p.frames, ParsedFrame{Header: p.export()})
			ranges = append(ranges, tileRange{first: len(p.tiles)})
			seenFrameHeader = true
			nextTile = 0
			if obuType == OBU_FRAME {
				b.byteAlign()
				pos := b.bytePos()
				if pos > len(payload) {
					return false, common.Errorf(common.ErrTruncated, "av1: truncated frame OBU")
				}
				done, err := tileGroup(payload[pos:])
				if err != nil {
					return false, err
				}
				if done {
					finish()
				}
			}
		case OBU_TILE_GROUP:
			if !seenFrameHeader {
				return false, errFormat("tile group without frame header")
			}
			done, err := tileGroup(payload)
			if err != nil {
				return false, err
			}
			if done {
				finish()
			}
		case OBU_TILE_LIST:
			return false, errUnsupported("large scale tile")
		}
		return true, nil
	}, func(tid, sid int, ext bool) {
		d.temporal_id, d.spatial_id, hasExt = tid, sid, ext
	})
	if err == nil && seenFrameHeader {
		err = common.Errorf(common.ErrTruncated, "av1: temporal unit ends inside a frame")
	}
	if err != nil {
		return nil, err
	}
	ri := 0
	for i := range p.frames {
		if p.frames[i].Header.ShowExistingFrame {
			continue
		}
		r := ranges[ri]
		ri++
		p.frames[i].Tiles = p.tiles[r.first : r.first+r.n : r.first+r.n]
	}
	if d.seq != nil {
		p.seq = exportSeq(d.seq)
		p.tu.Seq = &p.seq
	}
	p.tu.Frames = p.frames
	return &p.tu, nil
}

// showExisting runs the checks and state updates of a
// show_existing_frame header (VideoDecoder.showExisting without the
// output).
func (p *HeaderParser) showExisting() error {
	v := p.v
	d := &v.d
	f := &d.fh
	r := &v.vs.refs[f.frame_to_show_map_idx]
	if r.buf == nil {
		return errFormat("show_existing_frame of an empty slot")
	}
	if r.frameType != KEY_FRAME && !v.keySeen {
		return ErrNeedKeyFrame
	}
	if r.bitDepth != d.seq.BitDepth || r.subX != d.seq.subsampling_x || r.subY != d.seq.subsampling_y ||
		r.numPlanes != d.seq.NumPlanes {
		return errFormat("shown frame format differs from the sequence")
	}
	h := FrameHeader{ShowExistingFrame: true, FrameToShowMapIdx: f.frame_to_show_map_idx,
		FrameType: r.frameType, ShowFrame: true, FrameWidth: r.frameWidth, FrameHeight: r.frameHeight,
		UpscaledWidth: r.upscaledWidth, RenderWidth: r.renderWidth, RenderHeight: r.renderHeight,
		OrderHint: r.orderHint}
	if d.seq.film_grain_params_present {
		h.FilmGrain = exportGrain(&f.grainParams)
	}
	if r.frameType == KEY_FRAME {
		h.RefreshFrameFlags = (1 << NUM_REF_FRAMES) - 1
		src := *r
		src.grain = f.grainParams
		for i := range v.vs.refs {
			v.vs.refs[i] = src
		}
		v.keySeen = true
	}
	p.frames = append(p.frames, ParsedFrame{Header: h})
	return nil
}

// updateRefs is the reference update process (7.20) for the header state.
func (p *HeaderParser) updateRefs() {
	v := p.v
	d := &v.d
	f := &d.fh
	s := d.seq
	if f.refresh_frame_flags != 0 {
		slot := refSlot{
			valid:           true,
			frameID:         f.current_frame_id,
			upscaledWidth:   f.UpscaledWidth,
			frameWidth:      f.FrameWidth,
			frameHeight:     f.FrameHeight,
			renderWidth:     f.RenderWidth,
			renderHeight:    f.RenderHeight,
			miCols:          f.MiCols,
			miRows:          f.MiRows,
			frameType:       f.frame_type,
			showableFrame:   f.showable_frame,
			bitDepth:        s.BitDepth,
			subX:            s.subsampling_x,
			subY:            s.subsampling_y,
			numPlanes:       s.NumPlanes,
			orderHint:       f.OrderHint,
			savedOrderHints: f.OrderHints,
			buf:             placeholderBuf,
			gmParams:        f.gm_params,
			grain:           f.grainParams,
			lfRefDeltas:     f.loop_filter_ref_deltas,
			lfModeDeltas:    f.loop_filter_mode_deltas,
			featureEnabled:  f.FeatureEnabled,
			featureData:     f.FeatureData,
		}
		for i := 0; i < NUM_REF_FRAMES; i++ {
			if (f.refresh_frame_flags>>uint(i))&1 != 0 {
				v.vs.refs[i] = slot
			}
		}
	}
	if f.frame_type == KEY_FRAME {
		v.keySeen = true
	}
}

func exportSeq(s *sequenceHeader) SeqHeader {
	return SeqHeader{
		Profile:                  s.seq_profile,
		StillPicture:             s.still_picture,
		ReducedStillPicture:      s.reduced_still_picture_header,
		Use128x128Superblock:     s.use_128x128_superblock,
		EnableFilterIntra:        s.enable_filter_intra,
		EnableIntraEdgeFilter:    s.enable_intra_edge_filter,
		EnableInterintraCompound: s.enable_interintra_compound,
		EnableMaskedCompound:     s.enable_masked_compound,
		EnableDualFilter:         s.enable_dual_filter,
		EnableOrderHint:          s.enable_order_hint,
		EnableJntComp:            s.enable_jnt_comp,
		EnableCdef:               s.enable_cdef,
		EnableRestoration:        s.enable_restoration,
		EnableSuperres:           s.enable_superres,
		OrderHintBits:            s.OrderHintBits,
		BitDepth:                 s.BitDepth,
		MonoChrome:               s.mono_chrome,
		SubX:                     s.subsampling_x,
		SubY:                     s.subsampling_y,
		ColorRange:               s.color_range,
		ChromaSamplePosition:     s.chroma_sample_position,
		ColorPrimaries:           s.color_primaries,
		TransferCharacteristics:  s.transfer_characteristics,
		MatrixCoefficients:       s.matrix_coefficients,
		FilmGrainParamsPresent:   s.film_grain_params_present,
		MaxFrameWidth:            s.max_frame_width_minus_1 + 1,
		MaxFrameHeight:           s.max_frame_height_minus_1 + 1,
		OperatingPointIdc:        s.OperatingPointIdc,
	}
}

func exportGrain(g *grain.Params) FilmGrain {
	out := FilmGrain{
		ApplyGrain: g.ApplyGrain, GrainSeed: g.GrainSeed,
		NumYPoints: g.NumYPoints, ChromaScalingFromLuma: g.ChromaScalingFromLuma,
		NumCbPoints: g.NumCbPoints, NumCrPoints: g.NumCrPoints,
		GrainScalingMinus8: g.GrainScalingMinus8, ArCoeffLag: g.ArCoeffLag,
		ArCoeffsYPlus128: g.ArCoeffsYPlus128, ArCoeffsCbPlus128: g.ArCoeffsCbPlus128, ArCoeffsCrPlus128: g.ArCoeffsCrPlus128,
		ArCoeffShiftMinus6: g.ArCoeffShiftMinus6, GrainScaleShift: g.GrainScaleShift,
		CbMult: g.CbMult, CbLumaMult: g.CbLumaMult, CbOffset: g.CbOffset,
		CrMult: g.CrMult, CrLumaMult: g.CrLumaMult, CrOffset: g.CrOffset,
		OverlapFlag: g.OverlapFlag, ClipToRestricted: g.ClipToRestrictedRange,
	}
	copy(out.PointYValue[:], g.PointYValue[:])
	copy(out.PointYScaling[:], g.PointYScaling[:])
	copy(out.PointCbValue[:], g.PointCbValue[:])
	copy(out.PointCbScaling[:], g.PointCbScaling[:])
	copy(out.PointCrValue[:], g.PointCrValue[:])
	copy(out.PointCrScaling[:], g.PointCrScaling[:])
	return out
}

// export copies the current frame header.
func (p *HeaderParser) export() FrameHeader {
	d := &p.v.d
	f := &d.fh
	s := d.seq
	h := FrameHeader{
		FrameType:                  f.frame_type,
		ShowFrame:                  f.show_frame,
		ShowableFrame:              f.showable_frame,
		ErrorResilientMode:         f.error_resilient_mode,
		DisableCdfUpdate:           f.disable_cdf_update,
		AllowScreenContentTools:    f.allow_screen_content_tools,
		ForceIntegerMV:             f.force_integer_mv,
		AllowIntrabc:               f.allow_intrabc,
		UseSuperres:                f.use_superres,
		AllowHighPrecisionMV:       f.allow_high_precision_mv,
		IsMotionModeSwitchable:     f.is_motion_mode_switchable,
		UseRefFrameMvs:             f.use_ref_frame_mvs,
		DisableFrameEndUpdateCdf:   f.disable_frame_end_update_cdf,
		AllowWarpedMotion:          f.allow_warped_motion,
		ReducedTxSet:               f.reduced_tx_set,
		ReferenceSelect:            f.reference_select,
		SkipModePresent:            f.skip_mode_present,
		OrderHint:                  f.OrderHint,
		PrimaryRefFrame:            f.primary_ref_frame,
		RefreshFrameFlags:          f.refresh_frame_flags,
		RefFrameIdx:                f.ref_frame_idx,
		FrameWidth:                 f.FrameWidth,
		FrameHeight:                f.FrameHeight,
		UpscaledWidth:              f.UpscaledWidth,
		RenderWidth:                f.RenderWidth,
		RenderHeight:               f.RenderHeight,
		SuperresDenom:              f.SuperresDenom,
		InterpolationFilter:        f.interpolation_filter,
		TileCols:                   f.TileCols,
		TileRows:                   f.TileRows,
		TileColsLog2:               f.TileColsLog2,
		TileRowsLog2:               f.TileRowsLog2,
		ContextUpdateTileID:        f.context_update_tile_id,
		BaseQIdx:                   f.base_q_idx,
		DeltaQYDc:                  f.DeltaQYDc,
		DeltaQUDc:                  f.DeltaQUDc,
		DeltaQUAc:                  f.DeltaQUAc,
		DeltaQVDc:                  f.DeltaQVDc,
		DeltaQVAc:                  f.DeltaQVAc,
		UsingQmatrix:               f.using_qmatrix,
		QmY:                        f.qm_y,
		QmU:                        f.qm_u,
		QmV:                        f.qm_v,
		DeltaQPresent:              f.delta_q_present,
		DeltaQRes:                  f.delta_q_res,
		DeltaLfPresent:             f.delta_lf_present,
		DeltaLfRes:                 f.delta_lf_res,
		DeltaLfMulti:               f.delta_lf_multi,
		CodedLossless:              f.CodedLossless,
		AllLossless:                f.AllLossless,
		SegmentationEnabled:        f.segmentation_enabled,
		SegmentationUpdateMap:      f.segmentation_update_map,
		SegmentationTemporalUpdate: f.segmentation_temporal_update,
		SegmentationUpdateData:     f.segmentation_update_data,
		FeatureEnabled:             f.FeatureEnabled,
		FeatureData:                f.FeatureData,
		LoopFilterLevel:            f.loop_filter_level,
		LoopFilterSharpness:        f.loop_filter_sharpness,
		LoopFilterDeltaEnabled:     f.loop_filter_delta_enabled,
		LoopFilterRefDeltas:        f.loop_filter_ref_deltas,
		LoopFilterModeDeltas:       f.loop_filter_mode_deltas,
		CdefDamping:                f.CdefDamping,
		CdefBits:                   f.cdef_bits,
		CdefYPriStrength:           f.cdef_y_pri_strength,
		CdefYSecStrength:           f.cdef_y_sec_strength,
		CdefUVPriStrength:          f.cdef_uv_pri_strength,
		CdefUVSecStrength:          f.cdef_uv_sec_strength,
		FrameRestorationType:       f.FrameRestorationType,
		LoopRestorationSize:        f.LoopRestorationSize,
		TxMode:                     f.TxMode,
		GmType:                     f.GmType,
		GmParams:                   f.gm_params,
	}
	for ref := LAST_FRAME; ref <= ALTREF_FRAME; ref++ {
		params := f.gm_params[ref]
		_, _, _, _, h.GmValid[ref] = mc.SetupShear(&params)
	}
	if s.film_grain_params_present {
		h.FilmGrain = exportGrain(&f.grainParams)
	}
	// Tile layout in superblocks.
	sbShift := 4
	if s.use_128x128_superblock {
		sbShift = 5
	}
	h.TileWidthSb = make([]int, f.TileCols)
	h.TileHeightSb = make([]int, f.TileRows)
	for i := 0; i < f.TileCols; i++ {
		h.TileWidthSb[i] = (f.MiColStarts[i+1] - f.MiColStarts[i] + (1 << uint(sbShift)) - 1) >> uint(sbShift)
	}
	for i := 0; i < f.TileRows; i++ {
		h.TileHeightSb[i] = (f.MiRowStarts[i+1] - f.MiRowStarts[i] + (1 << uint(sbShift)) - 1) >> uint(sbShift)
	}
	h.UniformTileSpacing = uniformLayout(f.MiColStarts[:f.TileCols+1], f.TileColsLog2, f.MiCols, sbShift) &&
		uniformLayout(f.MiRowStarts[:f.TileRows+1], f.TileRowsLog2, f.MiRows, sbShift)
	return h
}

// uniformLayout reports whether starts is the uniform tile layout for
// log2 tiles over mis mode info units (tile_info, uniform_tile_spacing).
func uniformLayout(starts []int, log2, mis, sbShift int) bool {
	sbs := (mis + (1 << uint(sbShift)) - 1) >> uint(sbShift)
	size := (sbs + (1 << uint(log2)) - 1) >> uint(log2)
	i := 0
	for startSb := 0; startSb < sbs; startSb += size {
		if i >= len(starts) || starts[i] != startSb<<uint(sbShift) {
			return false
		}
		i++
	}
	return i == len(starts)-1 && starts[i] == mis
}

// ApplyFilmGrain synthesises film grain (7.18.3) on a decoded picture:
// the software decoder's grain process, for hardware decoders whose
// driver does not apply it. planes are not modified; the grained planes
// are new.
func ApplyFilmGrain(fg *FilmGrain, planes [3][]uint16, strides [3]int, w, h, subX, subY, bitDepth int,
	mono bool, matrix int) (out [3][]uint16, outStrides [3]int, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = common.Errorf(common.ErrFormat, "av1: film grain: internal error: %v", r)
		}
	}()
	g := grain.Params{
		ApplyGrain: fg.ApplyGrain, GrainSeed: fg.GrainSeed,
		NumYPoints: fg.NumYPoints, ChromaScalingFromLuma: fg.ChromaScalingFromLuma,
		NumCbPoints: fg.NumCbPoints, NumCrPoints: fg.NumCrPoints,
		GrainScalingMinus8: fg.GrainScalingMinus8, ArCoeffLag: fg.ArCoeffLag,
		ArCoeffsYPlus128: fg.ArCoeffsYPlus128, ArCoeffsCbPlus128: fg.ArCoeffsCbPlus128, ArCoeffsCrPlus128: fg.ArCoeffsCrPlus128,
		ArCoeffShiftMinus6: fg.ArCoeffShiftMinus6, GrainScaleShift: fg.GrainScaleShift,
		CbMult: fg.CbMult, CbLumaMult: fg.CbLumaMult, CbOffset: fg.CbOffset,
		CrMult: fg.CrMult, CrLumaMult: fg.CrLumaMult, CrOffset: fg.CrOffset,
		OverlapFlag: fg.OverlapFlag, ClipToRestrictedRange: fg.ClipToRestricted,
	}
	copy(g.PointYValue[:], fg.PointYValue[:])
	copy(g.PointYScaling[:], fg.PointYScaling[:])
	copy(g.PointCbValue[:], fg.PointCbValue[:])
	copy(g.PointCbScaling[:], fg.PointCbScaling[:])
	copy(g.PointCrValue[:], fg.PointCrValue[:])
	copy(g.PointCrScaling[:], fg.PointCrScaling[:])
	if err := g.Validate(); err != nil {
		return out, outStrides, common.Errorf(common.ErrFormat, "av1: %v", err)
	}
	return grain.Apply(&g, planes, strides, w, h, subX, subY, bitDepth, mono, matrix)
}
