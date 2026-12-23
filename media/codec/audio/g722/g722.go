// Package g722 implements ITU-T G.722 sub-band ADPCM (7 kHz audio at
// 64 kbit/s): the 24-tap transmit and receive QMFs, the 6-bit lower and
// 2-bit higher sub-band ADPCM encoders, and decoders for modes 1, 2 and 3
// (64, 56 and 48 kbit/s). The ADPCM part follows the bit-exact
// specification of clause 6 (16-bit saturating arithmetic, Method 2
// log-to-linear conversion) and reproduces the Appendix II digital test
// sequences. audio.Encoder and audio.Decoder adapters are registered as
// "g722" (16 kHz mono PCM; one byte per two samples on the wire, RTP
// clock 8000 per RFC 3551).
package g722

import "math"

// Mode is the G.722 mode of operation (Table 1): the number of lower
// sub-band bits the decoder uses.
type Mode int

// Modes of operation.
const (
	Mode1 Mode = 1 // 64 kbit/s, 6-bit lower band
	Mode2 Mode = 2 // 56 kbit/s, 5-bit lower band
	Mode3 Mode = 3 // 48 kbit/s, 4-bit lower band
)

// QMF coefficients H0..H23 (Table 11, scaled by 2^13).
var qmfH = [24]int{3, -11, -11, 53, 12, -156, 32, 362, -210, -805, 951, 3876,
	3876, 951, -805, -210, 362, 32, -156, 12, 53, -11, -11, 3}

// Table 14: quantizer decision levels and inverse quantizer outputs.
var (
	q6 = [30]int{0, 35, 72, 110, 150, 190, 233, 276, 323, 370, 422, 473, 530, 587,
		650, 714, 786, 858, 940, 1023, 1121, 1219, 1339, 1458, 1612, 1765, 1980, 2195, 2557, 2919}
	qq6 = [31]int{0, 17, 54, 91, 130, 170, 211, 254, 300, 347, 396, 447, 501, 558, 618,
		682, 750, 822, 899, 982, 1072, 1170, 1279, 1399, 1535, 1689, 1873, 2088, 2376, 2738, 3101}
	qq5 = [16]int{0, 35, 110, 190, 276, 370, 473, 587, 714, 858, 1023, 1219, 1458, 1765, 2195, 2919}
	qq4 = [8]int{0, 150, 323, 530, 786, 1121, 1612, 2557}
	wl  = [8]int{-60, -30, 58, 172, 334, 538, 1198, 3042}
	qq2 = [3]int{0, 202, 926}
	wh  = [3]int{0, -214, 798}
)

// ilb is the 32-entry log-to-linear table (Table 15, Method 2).
var ilb = [32]int{2048, 2093, 2139, 2186, 2233, 2282, 2332, 2383, 2435, 2489, 2543,
	2599, 2656, 2714, 2774, 2834, 2896, 2960, 3025, 3091, 3158, 3228, 3298, 3371,
	3444, 3520, 3597, 3676, 3756, 3838, 3922, 4008}

// sat limits x to the 16-bit two's complement range.
func sat(x int) int {
	if x > 32767 {
		return 32767
	}
	if x < -32768 {
		return -32768
	}
	return x
}

// mul is the clause 6.2 multiplication A * B = (A times B) >> 15.
func mul(a, b int) int { return sat((a * b) >> 15) }

// shr is ">> n" of clause 6.2 (a negative n shifts left).
func shr(x, n int) int {
	if n < 0 {
		return x << uint(-n)
	}
	return x >> uint(n)
}

func limit15(x int) int {
	if x > 16383 {
		return 16383
	}
	if x < -16384 {
		return -16384
	}
	return x
}

// il4From4 is Table 17: 4-bit codeword to (negative, IL4).
func il4From4(ril int) (neg bool, il4 int) {
	switch {
	case ril == 0:
		return false, 0
	case ril < 8:
		return true, 8 - ril
	default:
		return false, 15 - ril
	}
}

// il6From6 is Table 18: 6-bit codeword to (negative, IL6).
func il6From6(ril int) (neg bool, il6 int) {
	switch {
	case ril < 4:
		return true, 1
	case ril < 32:
		return true, 34 - ril
	case ril >= 62:
		return true, 64 - ril
	default:
		return false, 62 - ril
	}
}

// il5From5 is Table 19: 5-bit codeword to (negative, IL5).
func il5From5(ril int) (neg bool, il5 int) {
	switch {
	case ril < 2:
		return true, 1
	case ril < 16:
		return true, 17 - ril
	case ril == 31:
		return true, 1
	default:
		return false, 31 - ril
	}
}

// ih2From2 is Table 21: 2-bit codeword to (negative, IH2).
func ih2From2(ih int) (neg bool, ih2 int) {
	switch ih & 3 {
	case 0:
		return true, 2
	case 1:
		return true, 1
	case 3:
		return false, 1
	}
	return false, 2
}

func signed(neg bool, v int) int {
	if neg {
		return -v
	}
	return v
}

// band is the state of one sub-band ADPCM coder (the variables marked *
// in Table 13).
type band struct {
	a   [3]int // a[1], a[2]: pole section coefficients
	b   [7]int // b[1..6]: zero section coefficients
	d   [7]int // d[1..6]: delayed quantized difference signal
	p   [3]int // p[1], p[2]: delayed partially reconstructed signal
	r   [3]int // r[1], r[2]: delayed reconstructed signal
	det int    // quantizer scale factor
	nb  int    // logarithmic quantizer scale factor

	s, sz int // predictor outputs for the current sample
}

func (bd *band) reset(det int) {
	*bd = band{det: det}
}

// predict computes SZ (FILTEZ), SP (FILTEP) and S (PREDIC).
func (bd *band) predict() {
	sz := 0
	for i := 6; i >= 1; i-- {
		wd := mul(bd.b[i], sat(bd.d[i]+bd.d[i]))
		if i == 6 {
			sz = wd
		} else {
			sz = sat(sz + wd)
		}
	}
	wd1 := mul(bd.a[1], sat(bd.r[1]+bd.r[1]))
	wd2 := mul(bd.a[2], sat(bd.r[2]+bd.r[2]))
	sp := sat(wd1 + wd2)
	bd.sz = sz
	bd.s = sat(sp + sz)
}

// update runs PARREC, RECONS, UPZERO, UPPOL2, UPPOL1 and the delays with
// the quantized difference signal dt of the current sample.
func (bd *band) update(dt int) {
	p := sat(dt + bd.sz)
	r := sat(bd.s + dt)

	// UPZERO
	wd1 := 0
	if dt != 0 {
		wd1 = 128
	}
	neg0 := dt < 0
	for i := 1; i <= 6; i++ {
		wd2 := wd1
		if neg0 != (bd.d[i] < 0) {
			wd2 = -wd1
		}
		bd.b[i] = sat(wd2 + mul(bd.b[i], 32640))
	}

	// UPPOL2
	sg0, sg1, sg2 := p < 0, bd.p[1] < 0, bd.p[2] < 0
	w := sat(bd.a[1] + bd.a[1])
	w = sat(w + w)
	if sg0 == sg1 {
		w = sat(-w)
	}
	w >>= 7
	w3 := 128
	if sg0 != sg2 {
		w3 = -128
	}
	apl2 := sat(sat(w+w3) + mul(bd.a[2], 32512))
	apl2 = max(-12288, min(12288, apl2))

	// UPPOL1
	w1 := 192
	if sg0 != sg1 {
		w1 = -192
	}
	apl1 := sat(w1 + mul(bd.a[1], 32640))
	lim := sat(15360 - apl2)
	apl1 = max(-lim, min(lim, apl1))

	bd.a[1], bd.a[2] = apl1, apl2
	copy(bd.d[2:7], bd.d[1:6])
	bd.d[1] = dt
	bd.p[2], bd.p[1] = bd.p[1], p
	bd.r[2], bd.r[1] = bd.r[1], r
}

// Lower sub-band blocks.

func quantL(el, det int) int {
	wd := el
	if el < 0 {
		wd = 32767 - (el & 32767)
	}
	mil := 1
	for mil < 30 && wd >= mul(q6[mil]<<3, det) {
		mil++
	}
	if el < 0 {
		if mil <= 2 {
			return 64 - mil
		}
		return 34 - mil
	}
	return 62 - mil
}

func invqAL(il, det int) int {
	neg, il4 := il4From4(il >> 2)
	return mul(det, signed(neg, qq4[il4]<<3))
}

func invqBL(ilr, det int, mode Mode) int {
	var wd int
	var neg bool
	switch mode {
	case Mode2:
		var il5 int
		neg, il5 = il5From5(ilr >> 1)
		wd = qq5[il5] << 3
	case Mode3:
		var il4 int
		neg, il4 = il4From4(ilr >> 2)
		wd = qq4[il4] << 3
	default:
		var il6 int
		neg, il6 = il6From6(ilr)
		wd = qq6[il6] << 3
	}
	return mul(det, signed(neg, wd))
}

func logsclL(il, nb int) int {
	_, il4 := il4From4(il >> 2)
	return max(0, min(18432, sat(mul(nb, 32512)+wl[il4])))
}

func scaleL(nbpl int) int {
	return shr(ilb[(nbpl>>6)&31], 8-(nbpl>>11)) << 2
}

// Higher sub-band blocks.

func quantH(eh, det int) int {
	wd := eh
	if eh < 0 {
		wd = 32767 - (eh & 32767)
	}
	big := wd >= mul(564<<3, det)
	switch {
	case eh < 0 && big:
		return 0
	case eh < 0:
		return 1
	case big:
		return 2
	}
	return 3
}

func invqAH(ih, det int) int {
	neg, ih2 := ih2From2(ih)
	return mul(det, signed(neg, qq2[ih2]<<3))
}

func logsclH(ih, nb int) int {
	_, ih2 := ih2From2(ih)
	return max(0, min(22528, sat(mul(nb, 32512)+wh[ih2])))
}

func scaleH(nbph int) int {
	return shr(ilb[(nbph>>6)&31], 10-(nbph>>11)) << 2
}

// adpcmEnc is the pair of sub-band ADPCM encoders.
type adpcmEnc struct{ lo, hi band }

func (e *adpcmEnc) reset() {
	e.lo.reset(32)
	e.hi.reset(8)
}

// encodeLow codes one 15-bit lower sub-band sample, returning IL.
func (e *adpcmEnc) encodeLow(xl int) int {
	lo := &e.lo
	lo.predict()
	il := quantL(sat(xl-lo.s), lo.det)
	dlt := invqAL(il, lo.det)
	nb := logsclL(il, lo.nb)
	lo.update(dlt)
	lo.nb, lo.det = nb, scaleL(nb)
	return il
}

// encodeHigh codes one 15-bit higher sub-band sample, returning IH.
func (e *adpcmEnc) encodeHigh(xh int) int {
	hi := &e.hi
	hi.predict()
	ih := quantH(sat(xh-hi.s), hi.det)
	dh := invqAH(ih, hi.det)
	nb := logsclH(ih, hi.nb)
	hi.update(dh)
	hi.nb, hi.det = nb, scaleH(nb)
	return ih
}

// adpcmDec is the pair of sub-band ADPCM decoders.
type adpcmDec struct{ lo, hi band }

func (d *adpcmDec) reset() {
	d.lo.reset(32)
	d.hi.reset(8)
}

// decodeLow decodes ILR (6 bits) in mode, returning RL.
func (d *adpcmDec) decodeLow(ilr int, mode Mode) int {
	lo := &d.lo
	lo.predict()
	dl := invqBL(ilr, lo.det, mode)
	dlt := invqAL(ilr, lo.det)
	rl := limit15(sat(lo.s + dl))
	nb := logsclL(ilr, lo.nb)
	lo.update(dlt)
	lo.nb, lo.det = nb, scaleL(nb)
	return rl
}

// decodeHigh decodes IH (2 bits), returning RH.
func (d *adpcmDec) decodeHigh(ih int) int {
	hi := &d.hi
	hi.predict()
	dh := invqAH(ih, hi.det)
	rh := limit15(sat(hi.s + dh))
	nb := logsclH(ih, hi.nb)
	hi.update(dh)
	hi.nb, hi.det = nb, scaleH(nb)
	return rh
}

// Encoder is a G.722 encoder (64 kbit/s): 16 kHz 16-bit PCM in, one
// byte (IH << 6 | IL) per two input samples out.
type Encoder struct {
	adpcm adpcmEnc
	x     [24]int // transmit QMF delay line, x[23] newest
	odd   bool    // a sample is pending in pend
	pend  int
}

// NewEncoder returns an encoder in the reset state.
func NewEncoder() *Encoder {
	e := &Encoder{}
	e.Reset()
	return e
}

// Reset restores the initial state.
func (e *Encoder) Reset() {
	e.adpcm.reset()
	e.x = [24]int{}
	e.odd = false
	e.pend = 0
}

// encodePair runs the transmit QMF on two 15-bit samples (s0 first) and
// codes the sub-band samples.
func (e *Encoder) encodePair(s0, s1 int) byte {
	copy(e.x[:22], e.x[2:])
	e.x[22] = s0
	e.x[23] = s1
	var xa, xb int
	for i := 0; i < 12; i++ {
		xa += e.x[23-2*i] * qmfH[2*i]
		xb += e.x[22-2*i] * qmfH[2*i+1]
	}
	xl := limit15((xa + xb) >> 13)
	xh := limit15((xa - xb) >> 13)
	il := e.adpcm.encodeLow(xl)
	ih := e.adpcm.encodeHigh(xh)
	return byte(ih<<6 | il)
}

// Encode codes pcm (16 kHz) into dst and returns the number of bytes
// written. An odd trailing sample is kept for the next call. dst must
// hold (len(pcm)+1)/2 bytes.
func (e *Encoder) Encode(dst []byte, pcm []int16) int {
	n := 0
	for _, v := range pcm {
		s := int(v) >> 1
		if !e.odd {
			e.pend, e.odd = s, true
			continue
		}
		if n >= len(dst) {
			break
		}
		dst[n] = e.encodePair(e.pend, s)
		n++
		e.odd = false
	}
	return n
}

// EncodeFloat codes float32 PCM in [-1, 1] (saturating; NaN-safe).
func (e *Encoder) EncodeFloat(dst []byte, pcm []float32) int {
	n := 0
	for _, f := range pcm {
		s := int(floatToInt16(f)) >> 1
		if !e.odd {
			e.pend, e.odd = s, true
			continue
		}
		if n >= len(dst) {
			break
		}
		dst[n] = e.encodePair(e.pend, s)
		n++
		e.odd = false
	}
	return n
}

// Decoder is a G.722 decoder: one byte in, two 16 kHz samples out.
type Decoder struct {
	adpcm  adpcmDec
	xd, xs [12]int // receive QMF delay lines, index 0 newest
	mode   Mode
}

// NewDecoder returns a decoder in the reset state for mode (Mode1 for
// RTP).
func NewDecoder(mode Mode) *Decoder {
	d := &Decoder{}
	d.Reset()
	d.SetMode(mode)
	return d
}

// SetMode selects the mode of operation; invalid values select Mode1.
func (d *Decoder) SetMode(m Mode) {
	if m < Mode1 || m > Mode3 {
		m = Mode1
	}
	d.mode = m
}

// Reset restores the initial state (the mode is kept).
func (d *Decoder) Reset() {
	d.adpcm.reset()
	d.xd = [12]int{}
	d.xs = [12]int{}
}

func (d *Decoder) decodeByte(c byte) (int, int) {
	rl := d.adpcm.decodeLow(int(c&63), d.mode)
	rh := d.adpcm.decodeHigh(int(c >> 6))
	copy(d.xd[1:], d.xd[:11])
	copy(d.xs[1:], d.xs[:11])
	d.xd[0] = rl - rh
	d.xs[0] = rl + rh
	var w1, w2 int
	for i := 0; i < 12; i++ {
		w1 += d.xd[i] * qmfH[2*i]
		w2 += d.xs[i] * qmfH[2*i+1]
	}
	return limit15(w1>>12) << 1, limit15(w2>>12) << 1
}

// Decode decodes src into dst (len(dst) >= 2*len(src)) and returns the
// number of samples written.
func (d *Decoder) Decode(dst []int16, src []byte) int {
	n := 0
	for _, c := range src {
		if n+2 > len(dst) {
			break
		}
		a, b := d.decodeByte(c)
		dst[n], dst[n+1] = int16(a), int16(b)
		n += 2
	}
	return n
}

// DecodeFloat decodes src into float32 PCM (sample/32768).
func (d *Decoder) DecodeFloat(dst []float32, src []byte) int {
	n := 0
	for _, c := range src {
		if n+2 > len(dst) {
			break
		}
		a, b := d.decodeByte(c)
		dst[n], dst[n+1] = float32(a)*(1.0/32768), float32(b)*(1.0/32768)
		n += 2
	}
	return n
}

// floatToInt16 is FLOAT2INT16: x*32768 rounded to nearest even and
// saturated; NaN maps to -32768.
func floatToInt16(x float32) int16 {
	x *= 32768
	if !(x > -32768) {
		x = -32768
	}
	if !(x < 32767) {
		x = 32767
	}
	return int16(math.RoundToEven(float64(x)))
}
