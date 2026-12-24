// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

import (
	"errors"
	"math"
)

// Parsing of sbr_extension_data() (ISO/IEC 14496-3 4.4.2.8, semantics in
// 4.5.2.8) and decoding of the envelope and noise floor scalefactors
// (4.6.18.3.3 to 4.6.18.3.5).

const (
	sbrSlots  = 16 // numTimeSlots for 1024-sample frames
	sbrCols   = 32 // numTimeSlots * RATE: QMF subsamples per frame
	sbrMaxEnv = 5  // LE limit (4.6.18.3.6)
	sbrHFGen  = 8  // tHFGen
	sbrHFAdj  = 2  // tHFAdj

	// bs_frame_class (Table 4.114).
	sbrFixFix = 0
	sbrFixVar = 1
	sbrVarFix = 2
	sbrVarVar = 3

	sbrExtPS = 2 // EXTENSION_ID_PS (Table 4.112)
)

var (
	errSBRCRC     = errors.New("aac: SBR CRC mismatch")
	errSBRSyntax  = errors.New("aac: invalid SBR data")
	errSBRNoHdr   = errors.New("aac: SBR data before a usable SBR header")
	errSBRPayload = errors.New("aac: bad SBR payload length")
)

// SBR Huffman decoders (Annex 4.A.6.1), built once from sbr_huff.go.
var (
	sbrVLCTEnv15, sbrVLCFEnv15, sbrVLCTBal15, sbrVLCFBal15 *vlc
	sbrVLCTEnv30, sbrVLCFEnv30, sbrVLCTBal30, sbrVLCFBal30 *vlc
	sbrVLCTNoise30, sbrVLCTNoiseBal30                      *vlc
)

// huffVLC builds a decoder for an index-ordered table of packed
// length<<24|codeword entries whose decoded values start at lo.
func huffVLC(tab []uint32, lo int) *vlc {
	codes := make([]vlcCode, len(tab))
	for i, e := range tab {
		codes[i] = vlcCode{code: e & 0xffffff, len: int(e >> 24), sym: i + lo}
	}
	return buildVLC(8, codes)
}

func lavVLC(tab []uint32) *vlc { return huffVLC(tab, -(len(tab)-1)/2) }

func initSBRHuffman() {
	sbrVLCTEnv15 = lavVLC(sbrHuffTEnv15[:])
	sbrVLCFEnv15 = lavVLC(sbrHuffFEnv15[:])
	sbrVLCTBal15 = lavVLC(sbrHuffTBal15[:])
	sbrVLCFBal15 = lavVLC(sbrHuffFBal15[:])
	sbrVLCTEnv30 = lavVLC(sbrHuffTEnv30[:])
	sbrVLCFEnv30 = lavVLC(sbrHuffFEnv30[:])
	sbrVLCTBal30 = lavVLC(sbrHuffTBal30[:])
	sbrVLCFBal30 = lavVLC(sbrHuffFBal30[:])
	sbrVLCTNoise30 = lavVLC(sbrHuffTNoise30[:])
	sbrVLCTNoiseBal30 = lavVLC(sbrHuffTNoiseBal30[:])
}

// sbrGrid is the time/frequency grid of one channel in one frame
// (4.6.18.3.3).
type sbrGrid struct {
	class    int // bs_frame_class
	ampRes   int // bs_amp_res in effect: 0 for a FIXFIX frame with one envelope
	numEnv   int // LE
	numNoise int // LQ
	pointer  int // bs_pointer
	freqRes  [sbrMaxEnv]int
	tE       [sbrMaxEnv + 1]int // envelope borders in time slots
	tQ       [3]int             // noise floor borders
	lA       int                // l_A of Table 4.176, -1 for none
}

// sbrFrameData is the parsed and decoded SBR data of one channel.
type sbrFrameData struct {
	grid     sbrGrid
	dfEnv    [sbrMaxEnv]int
	dfNoise  [2]int
	invf     [sbrMaxNoise]int
	harmonic [sbrMaxBands]bool // bs_add_harmonic per fTableHigh band
	// Raw Huffman-decoded deltas.
	dEnv   [sbrMaxEnv][sbrMaxBands]int
	dNoise [2][sbrMaxNoise]int
	// Decoded scalefactors E and Q and their dequantized forms.
	env   [sbrMaxEnv][sbrMaxBands]int
	noise [2][sbrMaxNoise]int
	eOrig [sbrMaxEnv][sbrMaxBands]float32
	qOrig [2][sbrMaxNoise]float32
}

// Parse implements sbrTool: it reads one sbr_extension_data() (Table
// 4.62). On error the frame is treated as missing and Synthesize
// conceals it.
func (t *sbrElem) Parse(payload []byte, bits int, crc bool) error {
	t.fresh = false
	if bits <= 0 || bits > 8*len(payload) {
		return errSBRPayload
	}
	r := newBitReader(payload)
	r.n = bits
	if crc {
		if bits < 11 {
			return errSBRPayload
		}
		want := r.read(10)
		if sbrCRC(payload, 10, bits) != want {
			return errSBRCRC
		}
	}
	if r.bit() { // bs_header_flag
		var h sbrHeader
		parseSBRHeader(&r, &h)
		if r.overrun() {
			return errSBRSyntax
		}
		t.setHeader(&h)
	}
	if !t.freqOK {
		return errSBRNoHdr
	}
	// Parse into the channels' frame data; restore the previous frame on
	// error so that concealment repeats valid data.
	t.saved = [2]sbrFrameData{t.ch[0].fd, t.ch[1].fd}
	err := t.parseData(&r)
	if err == nil && r.overrun() {
		err = errSBRSyntax
	}
	if err != nil {
		t.ch[0].fd, t.ch[1].fd = t.saved[0], t.saved[1]
		return err
	}
	t.decodeScalefactors()
	t.fresh = true
	return nil
}

// sbrCRC computes the 10-bit CRC of bits [from, to) of b with generator
// x^10 + x^9 + x^5 + x^4 + x + 1 and initial value zero (4.5.2.8.1).
func sbrCRC(b []byte, from, to int) uint32 {
	var crc uint32
	for i := from; i < to; i++ {
		bit := uint32(b[i>>3]>>(7-uint(i&7))) & 1
		top := crc >> 9 & 1
		crc = crc << 1 & 0x3ff
		if top^bit != 0 {
			crc ^= 0x233
		}
	}
	return crc
}

// parseSBRHeader reads sbr_header() (Table 4.63).
func parseSBRHeader(r *bitReader, h *sbrHeader) {
	h.ampRes = r.readInt(1)
	h.startFreq = r.readInt(4)
	h.stopFreq = r.readInt(4)
	h.xoverBand = r.readInt(3)
	r.skip(2) // bs_reserved
	extra1 := r.bit()
	extra2 := r.bit()
	h.freqScale, h.alterScale, h.noiseBands = 2, 1, 2
	if extra1 {
		h.freqScale = r.readInt(2)
		h.alterScale = r.readInt(1)
		h.noiseBands = r.readInt(2)
	}
	h.limiterBands, h.limiterGains, h.interpolFreq, h.smoothing = 2, 2, 1, 1
	if extra2 {
		h.limiterBands = r.readInt(2)
		h.limiterGains = r.readInt(2)
		h.interpolFreq = r.readInt(1)
		h.smoothing = r.readInt(1)
	}
}

// setHeader installs a new header, recomputing the frequency tables when
// a field they depend on changed. A header that changes one of the reset
// fields of 4.6.18.3.1 resets the SBR state at the next Synthesize.
func (t *sbrElem) setHeader(h *sbrHeader) {
	if t.haveHdr && *h == t.hdr {
		return
	}
	reset := !t.haveHdr || h.needsReset(&t.hdr)
	if reset || h.limiterBands != t.hdr.limiterBands || !t.freqOK {
		t.freqOK = t.freq.compute(h, 2*t.p.CoreRate) == nil
	}
	t.hdr, t.haveHdr = *h, true
	if reset {
		t.reset = true
		for c := range t.ch {
			t.ch[c].resetDelta()
		}
	}
}

// parseData reads sbr_data() for a non-scalable core: an
// sbr_single_channel_element() (Table 4.65) or an
// sbr_channel_pair_element() (Table 4.66).
func (t *sbrElem) parseData(r *bitReader) error {
	c0, c1 := &t.ch[0].fd, &t.ch[1].fd
	if t.nch == 1 {
		if r.bit() { // bs_data_extra
			r.skip(4)
		}
		t.coupling = false
		if err := t.parseGrid(r, c0); err != nil {
			return err
		}
		t.parseDtdf(r, c0)
		t.parseInvf(r, c0)
		if err := t.parseEnvelope(r, c0, false); err != nil {
			return err
		}
		if err := t.parseNoise(r, c0, false); err != nil {
			return err
		}
		t.parseHarmonics(r, c0)
		return t.parseExtended(r)
	}
	if r.bit() { // bs_data_extra
		r.skip(8)
	}
	t.coupling = r.bit()
	if t.coupling {
		if err := t.parseGrid(r, c0); err != nil {
			return err
		}
		c1.grid = c0.grid
		t.parseDtdf(r, c0)
		t.parseDtdf(r, c1)
		t.parseInvf(r, c0)
		c1.invf = c0.invf
		if err := t.parseEnvelope(r, c0, false); err != nil {
			return err
		}
		if err := t.parseNoise(r, c0, false); err != nil {
			return err
		}
		if err := t.parseEnvelope(r, c1, true); err != nil {
			return err
		}
		if err := t.parseNoise(r, c1, true); err != nil {
			return err
		}
	} else {
		if err := t.parseGrid(r, c0); err != nil {
			return err
		}
		if err := t.parseGrid(r, c1); err != nil {
			return err
		}
		t.parseDtdf(r, c0)
		t.parseDtdf(r, c1)
		t.parseInvf(r, c0)
		t.parseInvf(r, c1)
		for _, c := range []*sbrFrameData{c0, c1} {
			if err := t.parseEnvelope(r, c, false); err != nil {
				return err
			}
		}
		for _, c := range []*sbrFrameData{c0, c1} {
			if err := t.parseNoise(r, c, false); err != nil {
				return err
			}
		}
	}
	t.parseHarmonics(r, c0)
	t.parseHarmonics(r, c1)
	return t.parseExtended(r)
}

// parseGrid reads sbr_grid() (Table 4.69) and derives tE, tQ and l_A
// (4.6.18.3.3, Tables 4.174 and 4.176), checking the limits of
// 4.6.18.3.6.
func (t *sbrElem) parseGrid(r *bitReader, d *sbrFrameData) error {
	g := &d.grid
	*g = sbrGrid{class: r.readInt(2), ampRes: t.hdr.ampRes}
	var relLead, relTrail [8]int
	var nRelLead, nRelTrail, bordLead, bordTrail int
	switch g.class {
	case sbrFixFix:
		g.numEnv = 1 << r.read(2)
		if g.numEnv > 4 {
			return errSBRSyntax
		}
		if g.numEnv == 1 {
			g.ampRes = 0
		}
		res := r.readInt(1)
		for e := 0; e < g.numEnv; e++ {
			g.freqRes[e] = res
		}
		bordLead, bordTrail = 0, sbrSlots
		nRelLead = g.numEnv - 1
		for i := 0; i < nRelLead; i++ {
			relLead[i] = nint(float64(sbrSlots) / float64(g.numEnv))
		}
	case sbrFixVar:
		bordTrail = r.readInt(2) + sbrSlots
		nRelTrail = r.readInt(2)
		g.numEnv = nRelTrail + 1
		for i := 0; i < nRelTrail; i++ {
			relTrail[i] = 2*r.readInt(2) + 2
		}
		g.pointer = r.readInt(ptrBits(g.numEnv))
		for e := 0; e < g.numEnv; e++ {
			g.freqRes[g.numEnv-1-e] = r.readInt(1)
		}
	case sbrVarFix:
		bordLead = r.readInt(2)
		bordTrail = sbrSlots
		nRelLead = r.readInt(2)
		g.numEnv = nRelLead + 1
		for i := 0; i < nRelLead; i++ {
			relLead[i] = 2*r.readInt(2) + 2
		}
		g.pointer = r.readInt(ptrBits(g.numEnv))
		for e := 0; e < g.numEnv; e++ {
			g.freqRes[e] = r.readInt(1)
		}
	case sbrVarVar:
		bordLead = r.readInt(2)
		bordTrail = r.readInt(2) + sbrSlots
		nRelLead = r.readInt(2)
		nRelTrail = r.readInt(2)
		g.numEnv = nRelLead + nRelTrail + 1
		if g.numEnv > sbrMaxEnv {
			return errSBRSyntax
		}
		for i := 0; i < nRelLead; i++ {
			relLead[i] = 2*r.readInt(2) + 2
		}
		for i := 0; i < nRelTrail; i++ {
			relTrail[i] = 2*r.readInt(2) + 2
		}
		g.pointer = r.readInt(ptrBits(g.numEnv))
		for e := 0; e < g.numEnv; e++ {
			g.freqRes[e] = r.readInt(1)
		}
	}
	le := g.numEnv
	g.numNoise = 1
	if le > 1 {
		g.numNoise = 2
	}
	// Envelope borders tE (4.6.18.3.3).
	g.tE[0], g.tE[le] = bordLead, bordTrail
	for l := 1; l <= nRelLead && l < le; l++ {
		g.tE[l] = g.tE[l-1] + relLead[l-1]
	}
	for l := nRelLead + 1; l < le; l++ {
		v := bordTrail
		for i := 0; i < le-l; i++ {
			v -= relTrail[i]
		}
		g.tE[l] = v
	}
	for l := 0; l < le; l++ {
		if g.tE[l] >= g.tE[l+1] || g.tE[l] < 0 {
			return errSBRSyntax
		}
	}
	// middleBorder (Table 4.174) and noise floor borders tQ.
	mid := 0
	switch g.class {
	case sbrFixFix:
		mid = le / 2
	case sbrVarFix:
		switch g.pointer {
		case 0:
			mid = 1
		case 1:
			mid = le - 1
		default:
			mid = g.pointer - 1
		}
	default:
		if g.pointer <= 1 {
			mid = le - 1
		} else {
			mid = le + 1 - g.pointer
		}
	}
	g.tQ[0] = g.tE[0]
	if le == 1 {
		g.tQ[1] = g.tE[1]
	} else {
		if mid <= 0 || mid >= le {
			return errSBRSyntax
		}
		g.tQ[1], g.tQ[2] = g.tE[mid], g.tE[le]
	}
	// l_A (Table 4.176).
	g.lA = -1
	switch g.class {
	case sbrFixVar, sbrVarVar:
		if g.pointer > 0 {
			g.lA = le + 1 - g.pointer
		}
	case sbrVarFix:
		if g.pointer > 1 {
			g.lA = g.pointer - 1
		}
	}
	if g.lA < -1 || g.lA > le {
		return errSBRSyntax
	}
	return nil
}

// ptrBits is the width of bs_pointer: ceil(log2(numEnv+1)).
func ptrBits(numEnv int) uint {
	n := uint(0)
	for 1<<n < numEnv+1 {
		n++
	}
	return n
}

// parseDtdf reads sbr_dtdf() (Table 4.70).
func (t *sbrElem) parseDtdf(r *bitReader, d *sbrFrameData) {
	for e := 0; e < d.grid.numEnv; e++ {
		d.dfEnv[e] = r.readInt(1)
	}
	for n := 0; n < d.grid.numNoise; n++ {
		d.dfNoise[n] = r.readInt(1)
	}
}

// parseInvf reads sbr_invf() (Table 4.71).
func (t *sbrElem) parseInvf(r *bitReader, d *sbrFrameData) {
	for n := 0; n < t.freq.nQ; n++ {
		d.invf[n] = r.readInt(2)
	}
}

// parseEnvelope reads sbr_envelope() (Table 4.72); bal selects the
// balance tables of the second channel of a coupled pair.
func (t *sbrElem) parseEnvelope(r *bitReader, d *sbrFrameData, bal bool) error {
	var tv, fv *vlc
	var startBits uint
	switch {
	case bal && d.grid.ampRes == 1:
		tv, fv, startBits = sbrVLCTBal30, sbrVLCFBal30, 5
	case bal:
		tv, fv, startBits = sbrVLCTBal15, sbrVLCFBal15, 6
	case d.grid.ampRes == 1:
		tv, fv, startBits = sbrVLCTEnv30, sbrVLCFEnv30, 6
	default:
		tv, fv, startBits = sbrVLCTEnv15, sbrVLCFEnv15, 7
	}
	for e := 0; e < d.grid.numEnv; e++ {
		n := t.freq.n[d.grid.freqRes[e]]
		band := 0
		v := tv
		if d.dfEnv[e] == 0 {
			d.dEnv[e][0] = r.readInt(startBits)
			band, v = 1, fv
		}
		for ; band < n; band++ {
			x, ok := v.decode(r)
			if !ok {
				return errSBRSyntax
			}
			d.dEnv[e][band] = x
		}
		if r.overrun() {
			return errSBRSyntax
		}
	}
	return nil
}

// parseNoise reads sbr_noise() (Table 4.73). The frequency-direction
// noise tables are the envelope tables of Table 4.A.78, Note 2.
func (t *sbrElem) parseNoise(r *bitReader, d *sbrFrameData, bal bool) error {
	tv, fv := sbrVLCTNoise30, sbrVLCFEnv30
	if bal {
		tv, fv = sbrVLCTNoiseBal30, sbrVLCFBal30
	}
	for n := 0; n < d.grid.numNoise; n++ {
		band := 0
		v := tv
		if d.dfNoise[n] == 0 {
			d.dNoise[n][0] = r.readInt(5)
			band, v = 1, fv
		}
		for ; band < t.freq.nQ; band++ {
			x, ok := v.decode(r)
			if !ok {
				return errSBRSyntax
			}
			d.dNoise[n][band] = x
		}
	}
	return nil
}

// parseHarmonics reads bs_add_harmonic_flag and sbr_sinusoidal_coding()
// (Table 4.74).
func (t *sbrElem) parseHarmonics(r *bitReader, d *sbrFrameData) {
	d.harmonic = [sbrMaxBands]bool{}
	if !r.bit() {
		return
	}
	for n := 0; n < t.freq.n[1]; n++ {
		d.harmonic[n] = r.bit()
	}
}

// parseExtended reads bs_extended_data and the sbr_extension() elements
// (Tables 4.65/4.66, 8.A.1): ps_data() goes to the PS tool when the
// element renders stereo, everything else is skipped.
func (t *sbrElem) parseExtended(r *bitReader) error {
	if !r.bit() {
		return nil
	}
	cnt := r.readInt(4)
	if cnt == 15 {
		cnt += r.readInt(8)
	}
	left := 8 * cnt
	if left > r.left() {
		return errSBRSyntax
	}
	end := r.pos + left
	for left > 7 {
		id := r.readInt(2)
		left -= 2
		if id == sbrExtPS && t.nch == 1 && t.ps != nil {
			start := r.pos
			sub := *r
			sub.n = r.pos + left // ps_data() may not read past the extension
			if t.ps.parse(&sub) {
				t.psFrame = true
			}
			used := sub.pos - start
			if sub.overrun() || used > left {
				t.ps.invalidate()
				break
			}
			r.pos = sub.pos
			left -= used
			continue
		}
		break // other extensions: the rest is skipped below
	}
	r.pos = end
	return nil
}

// resetDelta forgets the previous frame's scalefactors used by
// time-differential decoding (after a reset the encoder codes the first
// frame in the frequency direction).
func (c *sbrChan) resetDelta() {
	c.prevEnv = [sbrMaxBands]int{}
	c.prevNoise = [sbrMaxNoise]int{}
	c.prevRes = 0
}

// decodeScalefactors turns the parsed deltas into E and Q (4.6.18.3.4)
// and dequantizes them (4.6.18.3.5) for every channel of the element.
func (t *sbrElem) decodeScalefactors() {
	for c := 0; c < t.nch; c++ {
		bal := t.coupling && c == 1
		t.ch[c].decodeDelta(&t.freq, bal, t.ch[c].fd.grid.ampRes)
	}
	if !t.coupling {
		for c := 0; c < t.nch; c++ {
			d := &t.ch[c].fd
			a := 2.0 // bs_amp_res = 0: 1.5 dB steps
			if d.grid.ampRes == 1 {
				a = 1
			}
			for l := 0; l < d.grid.numEnv; l++ {
				for k := 0; k < t.freq.n[d.grid.freqRes[l]]; k++ {
					d.eOrig[l][k] = float32(64 * pow2(float64(d.env[l][k])/a))
				}
			}
			for l := 0; l < d.grid.numNoise; l++ {
				for k := 0; k < t.freq.nQ; k++ {
					d.qOrig[l][k] = float32(pow2(float64(6 - d.noise[l][k])))
				}
			}
		}
		return
	}
	// Coupled pair: channel 0 carries the level, channel 1 the balance.
	d0, d1 := &t.ch[0].fd, &t.ch[1].fd
	a, pan := 1.0, 12.0
	if d0.grid.ampRes == 0 {
		a, pan = 2, 24
	}
	for l := 0; l < d0.grid.numEnv; l++ {
		for k := 0; k < t.freq.n[d0.grid.freqRes[l]]; k++ {
			lev := 64 * pow2(float64(d0.env[l][k])/a+1)
			b := float64(d1.env[l][k])
			d0.eOrig[l][k] = float32(lev / (1 + pow2((pan-b)/a)))
			d1.eOrig[l][k] = float32(lev / (1 + pow2((b-pan)/a)))
		}
	}
	for l := 0; l < d0.grid.numNoise; l++ {
		for k := 0; k < t.freq.nQ; k++ {
			lev := pow2(float64(6 - d0.noise[l][k] + 1))
			b := float64(d1.noise[l][k])
			d0.qOrig[l][k] = float32(lev / (1 + pow2(12-b)))
			d1.qOrig[l][k] = float32(lev / (1 + pow2(b-12)))
		}
	}
}

func pow2(x float64) float64 { return math.Exp2(x) }

// decodeDelta undoes the delta coding of the envelope and noise floor
// scalefactors of one channel (4.6.18.3.4). The results are clamped to
// the ranges of 4.6.18.3.6 so that corrupt data cannot drift without
// bound; the last envelope and noise floor become the reference for the
// next frame.
func (c *sbrChan) decodeDelta(f *sbrFreq, bal bool, ampRes int) {
	d := &c.fd
	delta := 1
	if bal {
		delta = 2
	}
	eMax := 127 // level: 7-bit start values at 1.5 dB steps
	if ampRes == 1 {
		eMax = 63
	}
	if bal {
		eMax = 48 // 2*panOffset(0)
		if ampRes == 1 {
			eMax = 24
		}
	}
	prev := c.prevEnv
	prevRes := c.prevRes
	for l := 0; l < d.grid.numEnv; l++ {
		r := d.grid.freqRes[l]
		n := f.n[r]
		e := &d.env[l]
		if d.dfEnv[l] == 0 {
			acc := 0
			for k := 0; k < n; k++ {
				acc += delta * d.dEnv[l][k]
				e[k] = acc
			}
		} else {
			for k := 0; k < n; k++ {
				var g int
				switch {
				case r == prevRes:
					g = prev[k]
				case r == 0: // previous envelope at high resolution
					g = prev[f.lowHi[k]]
				default: // previous envelope at low resolution
					g = prev[f.hiLow[k]]
				}
				e[k] = g + delta*d.dEnv[l][k]
			}
		}
		for k := 0; k < n; k++ {
			e[k] = min(max(e[k], 0), eMax)
		}
		prev, prevRes = *e, r
	}
	c.prevEnv, c.prevRes = prev, prevRes

	qMax := 30
	if bal {
		qMax = 24 // 2*panOffset(1)
	}
	prevQ := c.prevNoise
	for l := 0; l < d.grid.numNoise; l++ {
		q := &d.noise[l]
		if d.dfNoise[l] == 0 {
			acc := 0
			for k := 0; k < f.nQ; k++ {
				acc += delta * d.dNoise[l][k]
				q[k] = acc
			}
		} else {
			for k := 0; k < f.nQ; k++ {
				q[k] = prevQ[k] + delta*d.dNoise[l][k]
			}
		}
		for k := 0; k < f.nQ; k++ {
			q[k] = min(max(q[k], 0), qMax)
		}
		prevQ = *q
	}
	c.prevNoise = prevQ
	c.haveData = true
}
