package ipred

import "encoding/binary"

// 8-bit fast paths (SIMD within a register on uint64 words).

const (
	lanes1 = 0x0001000100010001
	mEven  = 0x00FF * lanes1
)

// predH8 fills row i with left[i], 8 bytes per store.
func predH8(dst []byte, stride, n int, left []byte) {
	left = left[:n]
	for i, v := range left {
		d := dst[i*stride : i*stride+n]
		if n == 4 {
			binary.LittleEndian.PutUint32(d, uint32(v)*0x01010101)
			continue
		}
		w := uint64(v) * 0x0101010101010101
		for x := 0; x < n; x += 8 {
			binary.LittleEndian.PutUint64(d[x:x+8], w)
		}
	}
}

// predTM8 is TM_PRED for n >= 8: clip(above[j] + left[i] - tl, 0, 255) on
// 16-bit lanes (even and odd columns of each 8-column group).
// u = above + (left - tl) + 0x8000 lies in [0x8000-255, 0x8000+510]: bit 15
// is set iff the sum is >= 0, and u & 0xff00 == 0x8000 iff it is in
// [0, 255].
func predTM8(dst []byte, stride, n int, above, left []byte, tl int) {
	var ae, ao [4]uint64
	g := n >> 3
	for j := 0; j < g; j++ {
		l := binary.LittleEndian.Uint64(above[8*j : 8*j+8])
		ae[j&3], ao[j&3] = l&mEven, l>>8&mEven
	}
	left = left[:n]
	for i, lv := range left {
		off := uint64(int64(lv)-int64(tl)+0x8000) * lanes1
		d := dst[i*stride : i*stride+n]
		for j := 0; j < g; j++ {
			e, o := tmClamp(ae[j&3]+off), tmClamp(ao[j&3]+off)
			binary.LittleEndian.PutUint64(d[8*j:8*j+8], e|o<<8)
		}
	}
}

func tmClamp(u uint64) uint64 {
	if u&(0xFF00*lanes1) == 0x8000*lanes1 {
		return u & mEven
	}
	low := u >> 15 & lanes1                     // 1 where the sum is >= 0
	v := u & (0x01FF * lanes1) & (low<<9 - low) // sum where >= 0, else 0; <= 510
	hi := v >> 8 & lanes1                       // 1 where the sum is > 255
	return (v | (hi<<8 - hi)) & mEven
}
