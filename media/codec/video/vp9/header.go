// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

import (
	"browser/media"
	"browser/media/codec/video"
)

const (
	keyFrame   = 0
	interFrame = 1
)

// Colour spaces (VP9 color_space).
const (
	csUnknown  = 0
	csBT601    = 1
	csBT709    = 2
	csSMPTE170 = 3
	csSMPTE240 = 4
	csBT2020   = 5
	csReserved = 6
	csSRGB     = 7
)

// segmentation is the persistent segmentation state (libvpx struct
// segmentation).
type segmentation struct {
	enabled        bool
	updateMap      bool
	updateData     bool
	absDelta       bool
	temporalUpdate bool
	treeProbs      [7]uint8
	predProbs      [3]uint8
	featureMask    [maxSegments]uint8
	featureData    [maxSegments][segLvlMax]int16
}

func (s *segmentation) active(seg int, f int) bool {
	return s.enabled && s.featureMask[seg]&(1<<uint(f)) != 0
}

func (s *segmentation) clearFeatures() {
	s.featureMask = [maxSegments]uint8{}
	s.featureData = [maxSegments][segLvlMax]int16{}
}

// loopFilterParams is the persistent loop filter state.
type loopFilterParams struct {
	level        int
	sharpness    int
	deltaEnabled bool
	deltaUpdate  bool
	refDeltas    [4]int8
	modeDeltas   [2]int8
}

func (lf *loopFilterParams) setDefaultDeltas() {
	lf.deltaEnabled = true
	lf.deltaUpdate = true
	lf.refDeltas = [4]int8{1, 0, -1, -1}
	lf.modeDeltas = [2]int8{0, 0}
}

// frameHeader holds one frame's uncompressed header.
type frameHeader struct {
	profile      int
	showExisting bool
	existingIdx  int

	frameType    int
	showFrame    bool
	errorRes     bool
	intraOnly    bool
	resetContext int

	bitDepth   int
	colorSpace int
	colorRange int // 1 = full
	ssx, ssy   int

	refreshFlags int
	refIdx       [3]int
	signBias     [4]bool // indexed by ref frame (LAST..ALTREF)

	width, height    int
	renderW, renderH int
	sizeFromRef      int // -1 or index of the ref the size was copied from

	allowHP      bool
	interpFilter int

	refreshContext bool
	parallelMode   bool
	contextIdx     int

	baseQ                          int
	yDCDelta, uvDCDelta, uvACDelta int
	lossless                       bool

	log2TileCols, log2TileRows int
	compressedSize             int
	headerSize                 int // bytes of the uncompressed header
}

func (h *frameHeader) isIntra() bool { return h.frameType == keyFrame || h.intraOnly }

// readColorConfig is read_bitdepth_colorspace_sampling.
func (d *Decoder) readColorConfig(r *bitReader, h *frameHeader) error {
	if h.profile >= 2 {
		if r.bit() != 0 {
			h.bitDepth = 12
		} else {
			h.bitDepth = 10
		}
	} else {
		h.bitDepth = 8
	}
	h.colorSpace = r.literal(3)
	if h.colorSpace != csSRGB {
		h.colorRange = r.bit()
		if h.profile == 1 || h.profile == 3 {
			h.ssx = r.bit()
			h.ssy = r.bit()
			if h.ssx == 1 && h.ssy == 1 {
				return video.Unsupportedf("vp9: 4:2:0 in profile %d", h.profile)
			}
			if r.bit() != 0 {
				return video.Corruptf("vp9: reserved bit set")
			}
		} else {
			h.ssx, h.ssy = 1, 1
		}
	} else {
		h.colorRange = 1
		if h.profile == 1 || h.profile == 3 {
			h.ssx, h.ssy = 0, 0
			if r.bit() != 0 {
				return video.Corruptf("vp9: reserved bit set")
			}
		} else {
			return video.Unsupportedf("vp9: 4:4:4 in profile %d", h.profile)
		}
	}
	return nil
}

func (d *Decoder) checkSize(w, h int) error {
	if w <= 0 || h <= 0 {
		return video.Corruptf("vp9: invalid frame size %dx%d", w, h)
	}
	if w > d.maxW || h > d.maxH || w*h > d.maxPixels {
		return video.ErrTooLarge
	}
	return nil
}

func (d *Decoder) readFrameSize(r *bitReader, h *frameHeader) {
	h.width = r.literal(16) + 1
	h.height = r.literal(16) + 1
}

func (d *Decoder) readRenderSize(r *bitReader, h *frameHeader) {
	h.renderW, h.renderH = h.width, h.height
	if r.bit() != 0 {
		h.renderW = r.literal(16) + 1
		h.renderH = r.literal(16) + 1
	}
}

func validRefFrameSize(refW, refH, w, h int) bool {
	return 2*w >= refW && 2*h >= refH && w <= 16*refW && h <= 16*refH
}

// parseUncompressedHeader is libvpx read_uncompressed_header. It updates
// the persistent loop filter / segmentation state like libvpx.
func (d *Decoder) parseUncompressedHeader(data []byte, h *frameHeader) error {
	r := &bitReader{data: data}
	trunc := func() error { return video.Corruptf("vp9: truncated uncompressed header") }

	if r.literal(2) != 2 {
		return video.Corruptf("vp9: invalid frame marker")
	}
	h.profile = r.bit() | r.bit()<<1
	if h.profile > 2 {
		h.profile += r.bit()
	}
	if h.profile > 3 {
		return video.Unsupportedf("vp9: profile %d", h.profile)
	}
	h.showExisting = r.bit() != 0
	if h.showExisting {
		h.existingIdx = r.literal(3)
		if r.err {
			return trunc()
		}
		h.showFrame = true
		return nil
	}
	h.frameType = r.bit()
	h.showFrame = r.bit() != 0
	h.errorRes = r.bit() != 0
	h.sizeFromRef = -1

	syncCode := func() bool {
		return r.literal(8) == 0x49 && r.literal(8) == 0x83 && r.literal(8) == 0x42
	}

	if h.frameType == keyFrame {
		if !syncCode() {
			if r.err {
				return trunc()
			}
			return video.Corruptf("vp9: invalid sync code")
		}
		if err := d.readColorConfig(r, h); err != nil {
			return err
		}
		h.refreshFlags = 0xff
		d.readFrameSize(r, h)
		d.readRenderSize(r, h)
		h.intraOnly = false
	} else {
		if !h.showFrame {
			h.intraOnly = r.bit() != 0
		}
		if !h.errorRes {
			h.resetContext = r.literal(2)
		}
		if !h.intraOnly && d.needKey {
			return video.ErrNeedKeyFrame
		}
		if h.intraOnly {
			if !syncCode() {
				if r.err {
					return trunc()
				}
				return video.Corruptf("vp9: invalid sync code")
			}
			if h.profile > 0 {
				if err := d.readColorConfig(r, h); err != nil {
					return err
				}
			} else {
				h.colorSpace = csBT601
				h.colorRange = 0
				h.ssx, h.ssy = 1, 1
				h.bitDepth = 8
			}
			h.refreshFlags = r.literal(8)
			d.readFrameSize(r, h)
			d.readRenderSize(r, h)
		} else {
			h.refreshFlags = r.literal(8)
			for i := 0; i < 3; i++ {
				h.refIdx[i] = r.literal(3)
				h.signBias[refLast+i] = r.bit() != 0
			}
			if r.err {
				return trunc()
			}
			// The colour config is inherited from the references.
			for i := 0; i < 3; i++ {
				ref := d.refs[h.refIdx[i]]
				if ref == nil {
					return video.Corruptf("vp9: reference slot %d is empty", h.refIdx[i])
				}
			}
			// frame_size_with_refs
			found := false
			for i := 0; i < 3; i++ {
				if r.bit() != 0 {
					ref := d.refs[h.refIdx[i]]
					h.width, h.height = ref.w, ref.h
					h.sizeFromRef = i
					found = true
					break
				}
			}
			if !found {
				d.readFrameSize(r, h)
			}
			if r.err {
				return trunc()
			}
			hasValid := false
			for i := 0; i < 3; i++ {
				ref := d.refs[h.refIdx[i]]
				if validRefFrameSize(ref.w, ref.h, h.width, h.height) {
					hasValid = true
				}
			}
			if !hasValid {
				return video.Corruptf("vp9: referenced frames have invalid sizes")
			}
			// Colour format and profile: libvpx keeps cm->bit_depth / subsampling
			// from the last intra frame; inter frames must match the profile and
			// colour format of their references.
			if h.profile != d.profile {
				return video.Corruptf("vp9: inter frame profile %d differs from active profile %d", h.profile, d.profile)
			}
			h.bitDepth, h.ssx, h.ssy = d.bitDepth, d.ssx, d.ssy
			h.colorSpace, h.colorRange = d.colorSpace, d.colorRange
			for i := 0; i < 3; i++ {
				ref := d.refs[h.refIdx[i]]
				if ref.bitDepth != h.bitDepth || ref.ssx != h.ssx || ref.ssy != h.ssy {
					return video.Corruptf("vp9: reference has an incompatible colour format")
				}
			}
			d.readRenderSize(r, h)
			h.allowHP = r.bit() != 0
			if r.bit() != 0 {
				h.interpFilter = filterSwitchable
			} else {
				h.interpFilter = int(literalToFilter[r.literal(2)])
			}
		}
	}
	if r.err {
		return trunc()
	}
	if err := d.checkSize(h.width, h.height); err != nil {
		return err
	}
	if h.isIntra() {
		// libvpx carries the profile and colour config of intra frames forward.
		d.profile = h.profile
		d.bitDepth, d.ssx, d.ssy = h.bitDepth, h.ssx, h.ssy
		d.colorSpace, d.colorRange = h.colorSpace, h.colorRange
	}

	if !h.errorRes {
		h.refreshContext = r.bit() != 0
		h.parallelMode = r.bit() != 0
	} else {
		h.refreshContext = false
		h.parallelMode = true
	}
	h.contextIdx = r.literal(2)

	if h.isIntra() || h.errorRes {
		d.setupPastIndependence(h)
	}

	// Loop filter.
	lf := &d.lf
	lf.level = r.literal(6)
	lf.sharpness = r.literal(3)
	lf.deltaUpdate = false
	lf.deltaEnabled = r.bit() != 0
	if lf.deltaEnabled {
		lf.deltaUpdate = r.bit() != 0
		if lf.deltaUpdate {
			for i := 0; i < 4; i++ {
				if r.bit() != 0 {
					lf.refDeltas[i] = int8(r.signedLiteral(6))
				}
			}
			for i := 0; i < 2; i++ {
				if r.bit() != 0 {
					lf.modeDeltas[i] = int8(r.signedLiteral(6))
				}
			}
		}
	}

	// Quantization.
	h.baseQ = r.literal(8)
	readDeltaQ := func() int {
		if r.bit() != 0 {
			return r.signedLiteral(4)
		}
		return 0
	}
	h.yDCDelta = readDeltaQ()
	h.uvDCDelta = readDeltaQ()
	h.uvACDelta = readDeltaQ()
	h.lossless = h.baseQ == 0 && h.yDCDelta == 0 && h.uvDCDelta == 0 && h.uvACDelta == 0

	// Segmentation.
	seg := &d.seg
	seg.updateMap = false
	seg.updateData = false
	seg.enabled = r.bit() != 0
	if seg.enabled {
		seg.updateMap = r.bit() != 0
		if seg.updateMap {
			for i := 0; i < 7; i++ {
				seg.treeProbs[i] = 255
				if r.bit() != 0 {
					seg.treeProbs[i] = uint8(r.literal(8))
				}
			}
			seg.temporalUpdate = r.bit() != 0
			for i := 0; i < 3; i++ {
				seg.predProbs[i] = 255
				if seg.temporalUpdate && r.bit() != 0 {
					seg.predProbs[i] = uint8(r.literal(8))
				}
			}
		}
		seg.updateData = r.bit() != 0
		if seg.updateData {
			seg.absDelta = r.bit() != 0
			seg.clearFeatures()
			for i := 0; i < maxSegments; i++ {
				for j := 0; j < segLvlMax; j++ {
					data := 0
					if r.bit() != 0 {
						seg.featureMask[i] |= 1 << uint(j)
						mx := segFeatureDataMax[j]
						nb := 0
						for (1 << uint(nb)) <= mx {
							nb++
						}
						data = r.literal(nb)
						if data > mx {
							data = mx
						}
						if segFeatureSigned[j] && r.bit() != 0 {
							data = -data
						}
					}
					seg.featureData[i][j] = int16(data)
				}
			}
		}
	}

	// Tile info.
	miCols := (h.width + 7) >> 3
	sb64Cols := (miCols + 7) >> 3
	minLog2 := 0
	for (64 << uint(minLog2)) < sb64Cols {
		minLog2++
	}
	maxLog2 := 1
	for (sb64Cols >> uint(maxLog2)) >= 4 {
		maxLog2++
	}
	maxLog2--
	h.log2TileCols = minLog2
	for maxOnes := maxLog2 - minLog2; maxOnes > 0 && r.bit() != 0; maxOnes-- {
		h.log2TileCols++
	}
	if h.log2TileCols > 6 {
		return video.Corruptf("vp9: invalid number of tile columns")
	}
	h.log2TileRows = r.bit()
	if h.log2TileRows != 0 {
		h.log2TileRows += r.bit()
	}
	h.compressedSize = r.literal(16)
	if r.err {
		return trunc()
	}
	if h.compressedSize == 0 {
		return video.Corruptf("vp9: invalid compressed header size")
	}
	h.headerSize = r.bytesRead()
	return nil
}

// setupPastIndependence is vp9_setup_past_independence.
func (d *Decoder) setupPastIndependence(h *frameHeader) {
	d.seg.clearFeatures()
	d.seg.absDelta = false
	d.clearSegMaps = true
	d.lf.setDefaultDeltas()
	var fc frameContext
	fc.setDefaults()
	d.cur = fc
	if h.frameType == keyFrame || h.errorRes || h.resetContext == 3 {
		for i := range d.fc {
			d.fc[i] = fc
		}
	} else if h.resetContext == 2 {
		d.fc[h.contextIdx] = fc
	}
	h.signBias = [4]bool{}
	h.contextIdx = 0
}

// colorInfo maps the VP9 colour config to media.ColorInfo.
func colorInfo(cs, cr int) media.ColorInfo {
	ci := media.ColorInfo{FullRange: cr == 1}
	switch cs {
	case csBT601, csSMPTE170:
		ci.Matrix = media.MatrixBT601
		ci.Primaries, ci.Transfer = 6, 6
	case csBT709:
		ci.Matrix = media.MatrixBT709
		ci.Primaries, ci.Transfer = 1, 1
	case csSMPTE240:
		ci.Matrix = media.MatrixSMPTE240
		ci.Primaries, ci.Transfer = 7, 7
	case csBT2020:
		ci.Matrix = media.MatrixBT2020NCL
		ci.Primaries, ci.Transfer = 9, 14
	case csSRGB:
		ci.Matrix = media.MatrixIdentity
		ci.Primaries, ci.Transfer = 1, 13
		ci.FullRange = true
	default: // CS_UNKNOWN, CS_RESERVED
		ci.Matrix = media.MatrixUnspecified
		ci.Primaries, ci.Transfer = 2, 2
	}
	return ci
}

func colorSpecified(code int) bool { return code != 0 && code != 2 }

// mergeContainerColor applies the container's colour description (set by
// video.ContainerColorSetter): VP9 signals only the matrix and range, so
// the container's primaries and transfer (HDR PQ/HLG streams) win when
// specified, and its matrix is used when the bitstream says CS_UNKNOWN.
func mergeContainerColor(ci, c media.ColorInfo, cs int) media.ColorInfo {
	if cs == csUnknown || cs == csReserved {
		if c.Matrix != media.MatrixUnspecified {
			ci.Matrix = c.Matrix
		}
	}
	if colorSpecified(c.Primaries) {
		ci.Primaries = c.Primaries
	}
	if colorSpecified(c.Transfer) {
		ci.Transfer = c.Transfer
	}
	return ci
}
