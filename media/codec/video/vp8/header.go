// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

import (
	"browser/media/codec/video"
)

// entropyContext holds the probabilities that persist between frames
// (libvpx FRAME_CONTEXT, saved/restored around refresh_entropy_probs=0).
type entropyContext struct {
	coef   [4][8][3][11]uint8
	ymode  [4]uint8
	uvMode [3]uint8
	mv     [2][mvpCount]uint8
}

func (e *entropyContext) setDefaults() {
	e.coef = defaultCoefProbs
	e.ymode = defaultYmodeProbs
	e.uvMode = defaultUVModeProbs
	e.mv = defaultMVProbs
}

// segmentation is the persistent segmentation state.
type segmentation struct {
	enabled    bool
	updateMap  bool
	updateData bool
	absDelta   bool
	data       [2][4]int8 // [quant, lf][segment]
	treeProbs  [3]uint8
}

// frameHeader is everything parsed before the macroblock data.
type frameHeader struct {
	keyFrame      bool
	version       int
	showFrame     bool
	firstPartSize int

	width, height  int // key frames only
	hscale, vscale int

	filterType  int // 0 normal, 1 simple
	filterLevel int
	sharpness   int

	numPartitions int

	qIndex                        int
	y1dc, y2dc, y2ac, uvdc, uvac  int
	refreshGolden, refreshAlt     bool
	copyToGolden, copyToAlt       int
	signBias                      [4]bool
	refreshEntropy, refreshLast   bool
	mbNoCoeffSkip                 bool
	probSkip, probIntra, probLast uint8
	probGolden                    uint8
	bilinear, fullPixel           bool
	partitionData                 [8][]byte
	firstPart                     []byte // bool data of the first partition (to the end of the sample, as libvpx)
}

// parseFrameTag parses the 3-byte frame tag and, for key frames, the
// start code and dimensions (RFC 6386 section 9.1). It returns the
// offset of the first partition.
func parseFrameTag(data []byte, h *frameHeader) (int, error) {
	if len(data) < 3 {
		return 0, video.Corruptf("vp8: truncated frame tag")
	}
	tag := int(data[0]) | int(data[1])<<8 | int(data[2])<<16
	h.keyFrame = tag&1 == 0
	h.version = (tag >> 1) & 7
	h.showFrame = (tag>>4)&1 != 0
	h.firstPartSize = tag >> 5
	switch h.version {
	case 1, 2:
		h.bilinear = true
	case 3:
		h.bilinear = true
		h.fullPixel = true
	}
	off := 3
	if h.keyFrame {
		if len(data) < 10 {
			return 0, video.Corruptf("vp8: truncated key frame header")
		}
		if data[3] != 0x9d || data[4] != 0x01 || data[5] != 0x2a {
			return 0, video.Corruptf("vp8: invalid start code")
		}
		h.width = (int(data[6]) | int(data[7])<<8) & 0x3fff
		h.hscale = int(data[7]) >> 6
		h.height = (int(data[8]) | int(data[9])<<8) & 0x3fff
		h.vscale = int(data[9]) >> 6
		off = 10
	}
	if h.firstPartSize > len(data)-off {
		return 0, video.Corruptf("vp8: truncated packet or corrupt partition 0 length")
	}
	return off, nil
}

// parseHeader reads the frame header from the first partition (RFC 6386
// section 9.2-9.11, in libvpx vp8_decode_frame order). It updates the
// decoder's persistent state; br is left positioned at the per-macroblock
// data.
func (d *Decoder) parseHeader(data []byte, off int, h *frameHeader, br *boolDecoder) error {
	if h.keyFrame {
		d.fc.setDefaults()
		d.seg.data = [2][4]int8{}
		d.seg.absDelta = false
		d.refLFDeltas = [4]int8{}
		d.modeLFDeltas = [4]int8{}
	}
	// libvpx starts the first bool decoder over the rest of the sample.
	h.firstPart = data[off:]
	br.init(h.firstPart)
	if h.keyFrame {
		br.readBit() // color space (0 = BT.601; 1 reserved)
		br.readBit() // clamping type (the decoder always clamps)
	}
	s := &d.seg
	s.enabled = br.readBit() != 0
	if s.enabled {
		s.updateMap = br.readBit() != 0
		s.updateData = br.readBit() != 0
		if s.updateData {
			s.absDelta = br.readBit() != 0
			for i := 0; i < 2; i++ {
				for j := 0; j < 4; j++ {
					s.data[i][j] = int8(br.readOptionalSigned(segFeatureBits[i]))
				}
			}
		}
		if s.updateMap {
			for i := 0; i < 3; i++ {
				s.treeProbs[i] = 255
				if br.readBit() != 0 {
					s.treeProbs[i] = uint8(br.readLiteral(8))
				}
			}
		}
	} else {
		s.updateMap = false
		s.updateData = false
	}
	h.filterType = br.readBit()
	h.filterLevel = br.readLiteral(6)
	h.sharpness = br.readLiteral(3)
	d.lfDeltaEnabled = br.readBit() != 0
	if d.lfDeltaEnabled {
		if br.readBit() != 0 { // update
			for i := 0; i < 4; i++ {
				if br.readBit() != 0 {
					d.refLFDeltas[i] = int8(br.readSigned(6))
				}
			}
			for i := 0; i < 4; i++ {
				if br.readBit() != 0 {
					d.modeLFDeltas[i] = int8(br.readSigned(6))
				}
			}
		}
	}
	// Token partitions (libvpx setup_token_decoder).
	h.numPartitions = 1 << uint(br.readLiteral(2))
	if err := setupPartitions(data, off+h.firstPartSize, h); err != nil {
		return err
	}
	h.qIndex = br.readLiteral(7)
	h.y1dc = br.readOptionalSigned(4)
	h.y2dc = br.readOptionalSigned(4)
	h.y2ac = br.readOptionalSigned(4)
	h.uvdc = br.readOptionalSigned(4)
	h.uvac = br.readOptionalSigned(4)
	if !h.keyFrame {
		h.refreshGolden = br.readBit() != 0
		h.refreshAlt = br.readBit() != 0
		if !h.refreshGolden {
			h.copyToGolden = br.readLiteral(2)
		}
		if !h.refreshAlt {
			h.copyToAlt = br.readLiteral(2)
		}
		h.signBias[refGolden] = br.readBit() != 0
		h.signBias[refAltRef] = br.readBit() != 0
	} else {
		h.refreshGolden, h.refreshAlt = true, true
	}
	h.refreshEntropy = br.readBit() != 0
	if !h.refreshEntropy {
		d.savedFC = d.fc
	}
	h.refreshLast = h.keyFrame || br.readBit() != 0
	// Coefficient probability updates.
	for i := 0; i < 4; i++ {
		for j := 0; j < 8; j++ {
			for k := 0; k < 3; k++ {
				for l := 0; l < 11; l++ {
					if br.readBool(coefUpdateProbs[i][j][k][l]) {
						d.fc.coef[i][j][k][l] = uint8(br.readLiteral(8))
					}
				}
			}
		}
	}
	// mb_mode_mv_init.
	h.mbNoCoeffSkip = br.readBit() != 0
	if h.mbNoCoeffSkip {
		h.probSkip = uint8(br.readLiteral(8))
	}
	if !h.keyFrame {
		h.probIntra = uint8(br.readLiteral(8))
		h.probLast = uint8(br.readLiteral(8))
		h.probGolden = uint8(br.readLiteral(8))
		if br.readBit() != 0 {
			for i := 0; i < 4; i++ {
				d.fc.ymode[i] = uint8(br.readLiteral(8))
			}
		}
		if br.readBit() != 0 {
			for i := 0; i < 3; i++ {
				d.fc.uvMode[i] = uint8(br.readLiteral(8))
			}
		}
		for i := 0; i < 2; i++ {
			for j := 0; j < mvpCount; j++ {
				if br.readBool(mvUpdateProbs[i][j]) {
					x := uint8(br.readLiteral(7))
					if x != 0 {
						d.fc.mv[i][j] = x << 1
					} else {
						d.fc.mv[i][j] = 1
					}
				}
			}
		}
	}
	return nil
}

// setupPartitions splits the token partitions (libvpx
// setup_token_decoder / read_available_partition_size without error
// concealment). sizesAt is the offset of the partition size table.
func setupPartitions(data []byte, sizesAt int, h *frameHeader) error {
	n := h.numPartitions
	for i := range h.partitionData {
		h.partitionData[i] = nil
	}
	start := sizesAt + 3*(n-1)
	if start > len(data) {
		return video.Corruptf("vp8: truncated partition size table")
	}
	rest := data[start:]
	for i := 0; i < n && len(rest) > 0; i++ {
		size := len(rest)
		if i < n-1 {
			p := sizesAt + 3*i
			size = int(data[p]) | int(data[p+1])<<8 | int(data[p+2])<<16
			if size == 0 || size > len(rest) {
				return video.Corruptf("vp8: truncated packet or corrupt partition %d length", i+1)
			}
		}
		h.partitionData[i] = rest[:size:size]
		rest = rest[size:]
	}
	return nil
}
