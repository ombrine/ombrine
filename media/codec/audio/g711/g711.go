// Package g711 implements ITU-T G.711 mu-law (PCMU) and A-law (PCMA)
// companding, both directions, plus audio.Encoder and audio.Decoder
// adapters registered as "pcmu" and "pcma" (8 kHz mono, RFC 3551).
//
// Linear values are 16-bit: the 14-bit (mu-law) or 13-bit (A-law)
// uniform codes of the Recommendation scaled to the int16 range, as the
// classic Sun reference g711.c does. Expansion is exact (table look-up);
// compression truncates the input to the companding resolution and picks
// the interval that contains it, so Encode(Decode(c)) == c for every code
// except mu-law negative zero (0x7F encodes back as 0xFF).
package g711

import "math"

// muLawTable and aLawTable expand every code to 16-bit linear.
var muLawTable, aLawTable [256]int16

// muLawEnc and aLawEnc compress int16 values by table: mu-law looks at
// the top 14 bits (index (x >> 2) & 0x3fff), A-law at the top 13 bits
// (index (x >> 3) & 0x1fff).
var (
	muLawEnc [1 << 14]uint8
	aLawEnc  [1 << 13]uint8
)

func init() {
	for i := range 256 {
		muLawTable[i] = muLawExpand(uint8(i))
		aLawTable[i] = aLawExpand(uint8(i))
	}
	for i := range muLawEnc {
		muLawEnc[i] = muLawCompress(int16(i << 2))
	}
	for i := range aLawEnc {
		aLawEnc[i] = aLawCompress(int16(i << 3))
	}
}

// muLawExpand is the G.711 mu-law expansion: the decoded magnitude is
// ((2q + 33) << seg) - 33 in 14-bit units, scaled by 4.
func muLawExpand(u uint8) int16 {
	u = ^u
	t := (int(u&0x0f) << 3) + 0x84
	t <<= (u & 0x70) >> 4
	if u&0x80 != 0 {
		return int16(0x84 - t)
	}
	return int16(t - 0x84)
}

// aLawExpand is the G.711 A-law expansion: the decoded magnitude is
// 2q + 1 (segment 0) or (2q + 33) << (seg - 1) in 12-bit units, scaled by
// 8. Even bits are inverted on the line (XOR 0x55).
func aLawExpand(a uint8) int16 {
	a ^= 0x55
	t := int(a&0x0f) << 4
	seg := int(a&0x70) >> 4
	switch seg {
	case 0:
		t += 8
	case 1:
		t += 0x108
	default:
		t += 0x108
		t <<= seg - 1
	}
	if a&0x80 != 0 {
		return int16(t)
	}
	return int16(-t)
}

const (
	muBias = 0x84 // mu-law bias (33 in 14-bit units, times 4)
	muClip = 8159 // largest 14-bit magnitude before biasing
)

// muLawCompress is the reference mu-law compressor (Sun g711.c).
func muLawCompress(pcm int16) uint8 {
	v := int(pcm) >> 2
	mask := uint8(0xff)
	if v < 0 {
		v = -v
		mask = 0x7f
	}
	if v > muClip {
		v = muClip
	}
	v += muBias >> 2
	seg := 0
	for seg < 8 && v >= 0x40<<seg { // seg_uend[seg] = (0x40 << seg) - 1
		seg++
	}
	if seg >= 8 {
		return 0x7f ^ mask
	}
	return (uint8(seg<<4) | uint8((v>>(seg+1))&0x0f)) ^ mask
}

// aLawCompress is the reference A-law compressor (Sun g711.c).
func aLawCompress(pcm int16) uint8 {
	v := int(pcm) >> 3
	mask := uint8(0xd5)
	if v < 0 {
		mask = 0x55
		v = -v - 1
	}
	seg := 0
	for seg < 8 && v >= 0x20<<seg { // seg_aend[seg] = (0x20 << seg) - 1
		seg++
	}
	if seg >= 8 {
		return 0x7f ^ mask
	}
	a := uint8(seg << 4)
	if seg < 2 {
		a |= uint8((v >> 1) & 0x0f)
	} else {
		a |= uint8((v >> seg) & 0x0f)
	}
	return a ^ mask
}

// EncodeMuLaw compresses src into dst (len(dst) >= len(src)) and returns
// the number of codes written.
func EncodeMuLaw(dst []byte, src []int16) int {
	n := min(len(dst), len(src))
	for i, x := range src[:n] {
		dst[i] = muLawEnc[(uint16(x)>>2)&0x3fff]
	}
	return n
}

// EncodeALaw compresses src into dst (len(dst) >= len(src)).
func EncodeALaw(dst []byte, src []int16) int {
	n := min(len(dst), len(src))
	for i, x := range src[:n] {
		dst[i] = aLawEnc[(uint16(x)>>3)&0x1fff]
	}
	return n
}

// DecodeMuLaw expands src into dst (len(dst) >= len(src)).
func DecodeMuLaw(dst []int16, src []byte) int {
	n := min(len(dst), len(src))
	for i, c := range src[:n] {
		dst[i] = muLawTable[c]
	}
	return n
}

// DecodeALaw expands src into dst (len(dst) >= len(src)).
func DecodeALaw(dst []int16, src []byte) int {
	n := min(len(dst), len(src))
	for i, c := range src[:n] {
		dst[i] = aLawTable[c]
	}
	return n
}

// floatToInt16 converts [-1, 1] float to int16 with rounding to nearest
// even and saturation; NaN maps to the negative limit (FLOAT2INT16).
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

// EncodeMuLawFloat compresses float32 PCM in [-1, 1].
func EncodeMuLawFloat(dst []byte, src []float32) int {
	n := min(len(dst), len(src))
	for i, x := range src[:n] {
		dst[i] = muLawEnc[(uint16(floatToInt16(x))>>2)&0x3fff]
	}
	return n
}

// EncodeALawFloat compresses float32 PCM in [-1, 1].
func EncodeALawFloat(dst []byte, src []float32) int {
	n := min(len(dst), len(src))
	for i, x := range src[:n] {
		dst[i] = aLawEnc[(uint16(floatToInt16(x))>>3)&0x1fff]
	}
	return n
}

// DecodeMuLawFloat expands src to float32 PCM (code/32768).
func DecodeMuLawFloat(dst []float32, src []byte) int {
	n := min(len(dst), len(src))
	for i, c := range src[:n] {
		dst[i] = float32(muLawTable[c]) * (1.0 / 32768)
	}
	return n
}

// DecodeALawFloat expands src to float32 PCM (code/32768).
func DecodeALawFloat(dst []float32, src []byte) int {
	n := min(len(dst), len(src))
	for i, c := range src[:n] {
		dst[i] = float32(aLawTable[c]) * (1.0 / 32768)
	}
	return n
}
