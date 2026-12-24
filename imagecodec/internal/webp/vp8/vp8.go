// Derived from libwebp, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

// Package vp8 implements a decoder for VP8 key frames as used by lossy WebP
// (RFC 6386). The arithmetic follows libwebp's reference decoder so that
// output is bit-exact with it for valid streams. All reads past the end of
// a partition yield zeros and set an EOF flag that is reported as
// truncation; nothing is indexed without a bounds guarantee.
package vp8

import (
	"math/bits"

	"browser/imagecodec/internal/common"
)

const (
	numBModes = 10
	numTypes  = 4
	numBands  = 8
	numCtx    = 3
	numProbas = 11
)

// Intra prediction modes (libwebp numbering; the 16x16 and chroma modes
// share the first four values).
const (
	bDC = iota
	bTM
	bVE
	bHE
	bRD
	bVR
	bLD
	bVL
	bHD
	bHU
	// Internal DC variants for missing edges.
	dcNoTop
	dcNoLeft
	dcNoTopLeft
)

var kBands = [16 + 1]uint8{0, 1, 2, 3, 6, 4, 5, 6, 6, 6, 6, 6, 6, 6, 6, 7, 0}

var kZigzag = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}

var kCat3456 = [4][]uint8{
	{173, 148, 140},
	{176, 155, 140, 135},
	{180, 157, 141, 134, 130},
	{254, 254, 243, 230, 196, 177, 153, 140, 133, 130, 129},
}

var kYModesIntra4 = [18]int8{
	-bDC, 1,
	-bTM, 2,
	-bVE, 3,
	4, 6,
	-bHE, 5,
	-bRD, -bVR,
	-bLD, 7,
	-bVL, 8,
	-bHD, -bHU,
}

// ---------------------------------------------------------------------------
// Boolean entropy decoder (bit-exact with libwebp's VP8BitReader).

type boolDec struct {
	data  []byte
	pos   int
	value uint64
	bits  int    // number of valid bits left below the 8-bit window
	rng   uint32 // range - 1, in [126, 254]
	eof   bool
}

func (b *boolDec) init(data []byte) {
	*b = boolDec{data: data, rng: 255 - 1, bits: -8}
	b.load()
}

func (b *boolDec) load() {
	if b.pos+8 <= len(b.data) {
		d := b.data[b.pos : b.pos+7]
		v := uint64(d[0])<<48 | uint64(d[1])<<40 | uint64(d[2])<<32 | uint64(d[3])<<24 |
			uint64(d[4])<<16 | uint64(d[5])<<8 | uint64(d[6])
		b.pos += 7
		b.value = b.value<<56 | v
		b.bits += 56
		return
	}
	if b.pos < len(b.data) {
		b.value = b.value<<8 | uint64(b.data[b.pos])
		b.pos++
		b.bits += 8
		return
	}
	if !b.eof {
		b.value <<= 8
		b.bits += 8
		b.eof = true
		return
	}
	b.bits = 0 // keep decoding (garbage) safely; eof is already flagged
}

func (b *boolDec) getBit(prob uint8) int {
	rng := b.rng
	if b.bits < 0 {
		b.load()
	}
	pos := uint(b.bits)
	split := (rng * uint32(prob)) >> 8
	value := uint32(b.value >> pos)
	bit := 0
	if value > split {
		rng -= split
		b.value -= uint64(split+1) << pos
		bit = 1
	} else {
		rng = split + 1
	}
	shift := 7 ^ (bits.Len32(rng) - 1)
	rng <<= uint(shift)
	b.bits -= shift
	b.rng = rng - 1
	return bit
}

func (b *boolDec) getValue(n int) int {
	v := 0
	for n > 0 {
		n--
		v |= b.getBit(0x80) << uint(n)
	}
	return v
}

func (b *boolDec) getSignedValue(n int) int {
	v := b.getValue(n)
	if b.getBit(0x80) == 1 {
		return -v
	}
	return v
}

// ---------------------------------------------------------------------------
// Decoder state.

type quantMatrix struct {
	y1, y2, uv [2]int
}

type mbInfo struct {
	nz, nzDC uint8
}

type mbData struct {
	coeffs   [384]int16
	isI4x4   bool
	imodes   [16]uint8
	uvmode   uint8
	segment  uint8
	skip     bool
	nonZero  bool // any non-zero coefficient (after dequantization)
	nzBlocks uint32
}

type fInfo struct {
	limit, ilevel, hevThresh uint8
	inner                    bool
}

type decoder struct {
	br       boolDec
	parts    [8]boolDec
	partMask int
	mbW, mbH int

	useSegment, updateMap, absDelta bool
	quantizer, filterStrength       [4]int
	segProbs                        [3]uint8

	simple                  bool
	level, sharpness        int
	useLfDelta              bool
	refLfDelta, modeLfDelta [4]int
	filterType              int

	dqm     [4]quantMatrix
	proba   [numTypes][numBands][numCtx][numProbas]uint8
	useSkip bool
	skipP   uint8

	intraT     []uint8
	intraL     [4]uint8
	mbInfo     []mbInfo // index 0 is the left context, 1+x is column x
	fstrengths [4][2]fInfo
	finfo      []fInfo
	mbData     []mbData

	f     *Frame
	stats *stats // test-only instrumentation

	ywork [17 * bps]byte
	uwork [9 * bps]byte
	vwork [9 * bps]byte
}

// Frame is a decoded YUV 4:2:0 picture. Planes are padded to whole
// macroblocks.
type Frame struct {
	Width, Height     int
	Y, U, V           []byte
	YStride, UVStride int
	// Rows is the number of valid luma rows (Height unless truncated).
	Rows int
}

// Header holds the frame dimensions from a VP8 key frame header.
type Header struct {
	Width, Height int
	partLen       int
}

// DecodeHeader parses the 10-byte key frame header.
func DecodeHeader(data []byte) (Header, error) {
	if len(data) < 10 {
		return Header{}, common.Errorf(common.ErrTruncated, "vp8: short header")
	}
	b := uint32(data[0]) | uint32(data[1])<<8 | uint32(data[2])<<16
	keyFrame := b&1 == 0
	profile := b >> 1 & 7
	show := b >> 4 & 1
	partLen := int(b >> 5)
	if !keyFrame {
		return Header{}, common.Errorf(common.ErrUnsupported, "vp8: not a key frame")
	}
	if profile > 3 {
		return Header{}, common.Errorf(common.ErrFormat, "vp8: bad profile %d", profile)
	}
	if show == 0 {
		return Header{}, common.Errorf(common.ErrFormat, "vp8: frame not displayable")
	}
	if data[3] != 0x9d || data[4] != 0x01 || data[5] != 0x2a {
		return Header{}, common.Errorf(common.ErrFormat, "vp8: bad start code")
	}
	w := int(uint16(data[6])|uint16(data[7])<<8) & 0x3fff
	h := int(uint16(data[8])|uint16(data[9])<<8) & 0x3fff
	if w == 0 || h == 0 {
		return Header{}, common.Errorf(common.ErrFormat, "vp8: zero dimension")
	}
	return Header{Width: w, Height: h, partLen: partLen}, nil
}

// Decode decodes a VP8 key frame. On truncation it returns the frame with
// the macroblock rows decoded so far (Rows < Height) and an error wrapping
// common.ErrTruncated. A nil frame is returned if nothing was decoded.
func Decode(data []byte, l common.Limits) (*Frame, error) {
	f, _, err := decode(data, l, nil)
	return f, err
}

func decode(data []byte, l common.Limits, st *stats) (*Frame, *decoder, error) {
	hdr, err := DecodeHeader(data)
	if err != nil {
		return nil, nil, err
	}
	if err := common.CheckDims(hdr.Width, hdr.Height, l); err != nil {
		return nil, nil, err
	}
	d := &decoder{stats: st}
	if err := d.parseHeaders(data, hdr); err != nil {
		return nil, nil, err
	}
	d.mbW = (hdr.Width + 15) >> 4
	d.mbH = (hdr.Height + 15) >> 4
	// Every macroblock costs at least ~3.4 bits in partition 0 (the intra
	// mode probabilities are fixed), so a partition 0 that cannot describe
	// all macroblocks is invalid. Reject it before allocating the planes.
	if int64(d.mbW)*int64(d.mbH) > 8*int64(hdr.partLen)+256 {
		return nil, nil, common.Errorf(common.ErrFormat, "vp8: partition 0 too small for %dx%d", hdr.Width, hdr.Height)
	}
	ys := d.mbW * 16
	uvs := d.mbW * 8
	f := &Frame{
		Width:    hdr.Width,
		Height:   hdr.Height,
		YStride:  ys,
		UVStride: uvs,
		Y:        make([]byte, ys*d.mbH*16),
		U:        make([]byte, uvs*d.mbH*8),
		V:        make([]byte, uvs*d.mbH*8),
	}
	d.f = f
	d.intraT = make([]uint8, 4*d.mbW)
	d.mbInfo = make([]mbInfo, d.mbW+1)
	d.mbData = make([]mbData, d.mbW)
	if d.filterType > 0 {
		d.finfo = make([]fInfo, d.mbW*d.mbH)
		d.precomputeFilterStrengths()
	}
	rows := 0
	var perr error
	for mby := 0; mby < d.mbH; mby++ {
		tbr := &d.parts[mby&d.partMask]
		if !d.parseIntraModeRow(mby) {
			perr = common.Errorf(common.ErrTruncated, "vp8: premature end of partition 0")
			break
		}
		ok := true
		for mbx := 0; mbx < d.mbW; mbx++ {
			if !d.decodeMB(mbx, mby, tbr) {
				ok = false
				break
			}
		}
		if !ok {
			perr = common.Errorf(common.ErrTruncated, "vp8: premature end of token partition")
			break
		}
		for mbx := 0; mbx < d.mbW; mbx++ {
			if d.stats != nil {
				d.stats.record(&d.mbData[mbx])
			}
			d.reconstruct(mbx, mby)
		}
		// Reset the left context for the next row.
		d.mbInfo[0] = mbInfo{}
		d.intraL = [4]uint8{}
		rows = mby + 1
	}
	if rows == 0 {
		return nil, d, perr
	}
	if d.filterType > 0 {
		for mby := 0; mby < rows; mby++ {
			for mbx := 0; mbx < d.mbW; mbx++ {
				d.doFilter(mbx, mby)
			}
		}
	}
	f.Rows = rows * 16
	if f.Rows > f.Height {
		f.Rows = f.Height
	}
	return f, d, perr
}

func (d *decoder) parseHeaders(data []byte, hdr Header) error {
	buf := data[10:]
	if hdr.partLen > len(buf) {
		return common.Errorf(common.ErrTruncated, "vp8: bad partition length")
	}
	// Reset probabilities to defaults (key frame).
	d.proba = defaultCoeffProb
	d.segProbs = [3]uint8{255, 255, 255}
	d.absDelta = true

	br := &d.br
	br.init(buf[:hdr.partLen])
	buf = buf[hdr.partLen:]
	br.getBit(0x80) // color space
	br.getBit(0x80) // clamping type

	// Segment header.
	d.useSegment = br.getBit(0x80) == 1
	if d.useSegment {
		d.updateMap = br.getBit(0x80) == 1
		if br.getBit(0x80) == 1 {
			d.absDelta = br.getBit(0x80) == 1
			for s := 0; s < 4; s++ {
				d.quantizer[s] = 0
				if br.getBit(0x80) == 1 {
					d.quantizer[s] = br.getSignedValue(7)
				}
			}
			for s := 0; s < 4; s++ {
				d.filterStrength[s] = 0
				if br.getBit(0x80) == 1 {
					d.filterStrength[s] = br.getSignedValue(6)
				}
			}
		}
		if d.updateMap {
			for s := 0; s < 3; s++ {
				d.segProbs[s] = 255
				if br.getBit(0x80) == 1 {
					d.segProbs[s] = uint8(br.getValue(8))
				}
			}
		}
	}

	// Filter header.
	d.simple = br.getBit(0x80) == 1
	d.level = br.getValue(6)
	d.sharpness = br.getValue(3)
	d.useLfDelta = br.getBit(0x80) == 1
	if d.useLfDelta {
		if br.getBit(0x80) == 1 {
			for i := 0; i < 4; i++ {
				if br.getBit(0x80) == 1 {
					d.refLfDelta[i] = br.getSignedValue(6)
				}
			}
			for i := 0; i < 4; i++ {
				if br.getBit(0x80) == 1 {
					d.modeLfDelta[i] = br.getSignedValue(6)
				}
			}
		}
	}
	switch {
	case d.level == 0:
		d.filterType = 0
	case d.simple:
		d.filterType = 1
	default:
		d.filterType = 2
	}
	if br.eof {
		return common.Errorf(common.ErrTruncated, "vp8: header")
	}

	// Partitions.
	lastPart := 1<<uint(br.getValue(2)) - 1
	d.partMask = lastPart
	if len(buf) < 3*lastPart {
		return common.Errorf(common.ErrTruncated, "vp8: partition sizes")
	}
	sz := buf
	left := len(buf) - 3*lastPart
	start := 3 * lastPart
	for p := 0; p < lastPart; p++ {
		psize := int(sz[0]) | int(sz[1])<<8 | int(sz[2])<<16
		sz = sz[3:]
		if psize > left {
			psize = left
		}
		d.parts[p].init(buf[start : start+psize])
		start += psize
		left -= psize
	}
	d.parts[lastPart].init(buf[start:])
	if start >= len(buf) {
		return common.Errorf(common.ErrTruncated, "vp8: missing partition data")
	}

	// Quantizers.
	baseQ := br.getValue(7)
	var dq [5]int
	for i := range dq {
		if br.getBit(0x80) == 1 {
			dq[i] = br.getSignedValue(4)
		}
	}
	dqy1DC, dqy2DC, dqy2AC, dquvDC, dquvAC := dq[0], dq[1], dq[2], dq[3], dq[4]
	for i := 0; i < 4; i++ {
		var q int
		if d.useSegment {
			q = d.quantizer[i]
			if !d.absDelta {
				q += baseQ
			}
		} else {
			if i > 0 {
				d.dqm[i] = d.dqm[0]
				continue
			}
			q = baseQ
		}
		m := &d.dqm[i]
		m.y1[0] = int(dcTable[clip(q+dqy1DC, 127)])
		m.y1[1] = int(acTable[clip(q, 127)])
		m.y2[0] = int(dcTable[clip(q+dqy2DC, 127)]) * 2
		m.y2[1] = int(acTable[clip(q+dqy2AC, 127)]) * 101581 >> 16
		if m.y2[1] < 8 {
			m.y2[1] = 8
		}
		m.uv[0] = int(dcTable[clip(q+dquvDC, 117)])
		m.uv[1] = int(acTable[clip(q+dquvAC, 127)])
	}

	br.getBit(0x80) // refresh entropy probs (ignored)
	for t := 0; t < numTypes; t++ {
		for b := 0; b < numBands; b++ {
			for c := 0; c < numCtx; c++ {
				for p := 0; p < numProbas; p++ {
					if br.getBit(coeffUpdateProb[t][b][c][p]) == 1 {
						d.proba[t][b][c][p] = uint8(br.getValue(8))
					}
				}
			}
		}
	}
	d.useSkip = br.getBit(0x80) == 1
	if d.useSkip {
		d.skipP = uint8(br.getValue(8))
	}
	if br.eof {
		return common.Errorf(common.ErrTruncated, "vp8: header")
	}
	return nil
}

func clip(v, m int) int {
	if v < 0 {
		return 0
	}
	if v > m {
		return m
	}
	return v
}

func (d *decoder) parseIntraModeRow(mby int) bool {
	br := &d.br
	for mbx := 0; mbx < d.mbW; mbx++ {
		blk := &d.mbData[mbx]
		top := d.intraT[4*mbx : 4*mbx+4]
		left := &d.intraL
		if d.updateMap {
			if br.getBit(d.segProbs[0]) == 0 {
				blk.segment = uint8(br.getBit(d.segProbs[1]))
			} else {
				blk.segment = uint8(br.getBit(d.segProbs[2]) + 2)
			}
		} else {
			blk.segment = 0
		}
		blk.skip = false
		if d.useSkip {
			blk.skip = br.getBit(d.skipP) == 1
		}
		blk.isI4x4 = br.getBit(145) == 0
		if !blk.isI4x4 {
			var ymode uint8
			if br.getBit(156) == 1 {
				if br.getBit(128) == 1 {
					ymode = bTM
				} else {
					ymode = bHE
				}
			} else {
				if br.getBit(163) == 1 {
					ymode = bVE
				} else {
					ymode = bDC
				}
			}
			blk.imodes[0] = ymode
			for i := 0; i < 4; i++ {
				top[i] = ymode
				left[i] = ymode
			}
		} else {
			for y := 0; y < 4; y++ {
				ymode := left[y]
				for x := 0; x < 4; x++ {
					prob := &bmodeProb[top[x]][ymode]
					i := int(kYModesIntra4[br.getBit(prob[0])])
					for i > 0 {
						i = int(kYModesIntra4[2*i+br.getBit(prob[i])])
					}
					ymode = uint8(-i)
					top[x] = ymode
				}
				copy(blk.imodes[4*y:4*y+4], top)
				left[y] = ymode
			}
		}
		if br.getBit(142) == 0 {
			blk.uvmode = bDC
		} else if br.getBit(114) == 0 {
			blk.uvmode = bVE
		} else if br.getBit(183) == 1 {
			blk.uvmode = bTM
		} else {
			blk.uvmode = bHE
		}
	}
	return !br.eof
}

// ---------------------------------------------------------------------------
// Residual (coefficient) parsing.

func getLargeValue(br *boolDec, p *[numProbas]uint8) int {
	var v int
	if br.getBit(p[3]) == 0 {
		if br.getBit(p[4]) == 0 {
			v = 2
		} else {
			v = 3 + br.getBit(p[5])
		}
	} else {
		if br.getBit(p[6]) == 0 {
			if br.getBit(p[7]) == 0 {
				v = 5 + br.getBit(159)
			} else {
				v = 7 + 2*br.getBit(165)
				v += br.getBit(145)
			}
		} else {
			bit1 := br.getBit(p[8])
			bit0 := br.getBit(p[9+bit1])
			cat := 2*bit1 + bit0
			v = 0
			for _, t := range kCat3456[cat] {
				v += v + br.getBit(t)
			}
			v += 3 + (8 << uint(cat))
		}
	}
	return v
}

// getCoeffs parses the tokens of one 4x4 block starting at coefficient n
// and returns the index after the last non-zero coefficient.
func (d *decoder) getCoeffs(br *boolDec, t int, ctx int, dq *[2]int, n int, out []int16) int {
	prob := &d.proba[t]
	p := &prob[kBands[n]][ctx]
	for ; n < 16; n++ {
		if br.getBit(p[0]) == 0 {
			return n
		}
		for br.getBit(p[1]) == 0 {
			n++
			if n == 16 {
				return 16
			}
			p = &prob[kBands[n]][0]
		}
		pctx := &prob[kBands[n+1]]
		var v int
		if br.getBit(p[2]) == 0 {
			v = 1
			p = &pctx[1]
		} else {
			v = getLargeValue(br, p)
			p = &pctx[2]
		}
		if br.getBit(0x80) == 1 {
			v = -v
		}
		q := dq[1]
		if n == 0 {
			q = dq[0]
		}
		out[kZigzag[n]] = int16(v * q)
	}
	return 16
}

func transformWHT(in *[16]int16, out []int16) {
	var tmp [16]int
	for i := 0; i < 4; i++ {
		a0 := int(in[0+i]) + int(in[12+i])
		a1 := int(in[4+i]) + int(in[8+i])
		a2 := int(in[4+i]) - int(in[8+i])
		a3 := int(in[0+i]) - int(in[12+i])
		tmp[0+i] = a0 + a1
		tmp[8+i] = a0 - a1
		tmp[4+i] = a3 + a2
		tmp[12+i] = a3 - a2
	}
	for i := 0; i < 4; i++ {
		dc := tmp[0+i*4] + 3
		a0 := dc + tmp[3+i*4]
		a1 := tmp[1+i*4] + tmp[2+i*4]
		a2 := tmp[1+i*4] - tmp[2+i*4]
		a3 := dc - tmp[3+i*4]
		o := out[64*i:]
		o[0] = int16((a0 + a1) >> 3)
		o[16] = int16((a3 + a2) >> 3)
		o[32] = int16((a0 - a1) >> 3)
		o[48] = int16((a3 - a2) >> 3)
	}
}

// parseResiduals parses all coefficients of a macroblock. It returns true
// if every coefficient is zero.
func (d *decoder) parseResiduals(mbx int, br *boolDec) bool {
	blk := &d.mbData[mbx]
	q := &d.dqm[blk.segment&3]
	mb := &d.mbInfo[1+mbx]
	leftMB := &d.mbInfo[0]
	coeffs := blk.coeffs[:]
	for i := range coeffs {
		coeffs[i] = 0
	}
	var first int
	var acType int
	if !blk.isI4x4 {
		var dc [16]int16
		ctx := int(mb.nzDC + leftMB.nzDC)
		nz := d.getCoeffs(br, 1, ctx, &q.y2, 0, dc[:])
		v := uint8(0)
		if nz > 0 {
			v = 1
		}
		mb.nzDC, leftMB.nzDC = v, v
		if nz > 1 {
			transformWHT(&dc, coeffs)
		} else {
			dc0 := int16((int(dc[0]) + 3) >> 3)
			for i := 0; i < 16*16; i += 16 {
				coeffs[i] = dc0
			}
		}
		first = 1
		acType = 0
	} else {
		first = 0
		acType = 3
	}

	tnz := mb.nz & 0x0f
	lnz := leftMB.nz & 0x0f
	off := 0
	var blocks uint32
	for y := 0; y < 4; y++ {
		l := lnz & 1
		for x := 0; x < 4; x++ {
			ctx := int(l + tnz&1)
			nz := d.getCoeffs(br, acType, ctx, &q.y1, first, coeffs[off:off+16])
			l = 0
			if nz > first {
				l = 1
			}
			tnz = tnz>>1 | l<<7
			off += 16
		}
		tnz >>= 4
		lnz = lnz>>1 | l<<7
	}
	outTnz := uint32(tnz)
	outLnz := uint32(lnz >> 4)

	for ch := 0; ch < 4; ch += 2 {
		tnz = mb.nz >> uint(4+ch)
		lnz = leftMB.nz >> uint(4+ch)
		for y := 0; y < 2; y++ {
			l := lnz & 1
			for x := 0; x < 2; x++ {
				ctx := int(l + tnz&1)
				nz := d.getCoeffs(br, 2, ctx, &q.uv, 0, coeffs[off:off+16])
				l = 0
				if nz > 0 {
					l = 1
				}
				tnz = tnz>>1 | l<<3
				off += 16
			}
			tnz >>= 2
			lnz = lnz>>1 | l<<5
		}
		outTnz |= uint32(tnz<<4) << uint(ch)
		outLnz |= uint32(lnz&0xf0) << uint(ch)
	}
	mb.nz = uint8(outTnz)
	leftMB.nz = uint8(outLnz)

	// Record which 4x4 blocks have any non-zero coefficient.
	for b := 0; b < 24; b++ {
		for _, c := range coeffs[16*b : 16*b+16] {
			if c != 0 {
				blocks |= 1 << uint(b)
				break
			}
		}
	}
	blk.nzBlocks = blocks
	blk.nonZero = blocks != 0
	return blocks == 0
}

func (d *decoder) decodeMB(mbx, mby int, tbr *boolDec) bool {
	blk := &d.mbData[mbx]
	skip := d.useSkip && blk.skip
	if !skip {
		skip = d.parseResiduals(mbx, tbr)
	} else {
		d.mbInfo[0].nz = 0
		d.mbInfo[1+mbx].nz = 0
		if !blk.isI4x4 {
			d.mbInfo[0].nzDC = 0
			d.mbInfo[1+mbx].nzDC = 0
		}
		blk.nzBlocks = 0
		blk.nonZero = false
	}
	if d.filterType > 0 {
		fi := d.fstrengths[blk.segment&3][b2i(blk.isI4x4)]
		fi.inner = fi.inner || !skip
		d.finfo[mby*d.mbW+mbx] = fi
	}
	return !tbr.eof
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (d *decoder) precomputeFilterStrengths() {
	for s := 0; s < 4; s++ {
		var base int
		if d.useSegment {
			base = d.filterStrength[s]
			if !d.absDelta {
				base += d.level
			}
		} else {
			base = d.level
		}
		for i4 := 0; i4 <= 1; i4++ {
			info := &d.fstrengths[s][i4]
			level := base
			if d.useLfDelta {
				level += d.refLfDelta[0]
				if i4 == 1 {
					level += d.modeLfDelta[0]
				}
			}
			level = clip(level, 63)
			if level > 0 {
				ilevel := level
				if d.sharpness > 0 {
					if d.sharpness > 4 {
						ilevel >>= 2
					} else {
						ilevel >>= 1
					}
					if ilevel > 9-d.sharpness {
						ilevel = 9 - d.sharpness
					}
				}
				if ilevel < 1 {
					ilevel = 1
				}
				info.ilevel = uint8(ilevel)
				info.limit = uint8(2*level + ilevel)
				switch {
				case level >= 40:
					info.hevThresh = 2
				case level >= 15:
					info.hevThresh = 1
				default:
					info.hevThresh = 0
				}
			} else {
				info.limit = 0
			}
			info.inner = i4 == 1
		}
	}
}

// stats is optional instrumentation used by tests to verify that the test
// corpus exercises every prediction mode.
type stats struct {
	ymodes, bmodes, uvmodes [numBModes]int
	skips, i4               int
}

func (s *stats) record(b *mbData) {
	if b.isI4x4 {
		s.i4++
		for _, m := range b.imodes {
			s.bmodes[m]++
		}
	} else {
		s.ymodes[b.imodes[0]]++
	}
	s.uvmodes[b.uvmode]++
	if b.skip {
		s.skips++
	}
}
