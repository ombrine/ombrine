package lf

import (
	"encoding/binary"
	"slices"
	"testing"
)

// FuzzLoopFilter compares the filters with the specification reference on
// fuzzer-chosen edges and thresholds and, with the top header bit set,
// calls them with arbitrary addressing to check that they never panic.
func FuzzLoopFilter(f *testing.F) {
	for v := 0; v < 24; v++ {
		s := uint64(v * 977)
		b := make([]byte, 6+2*lw*lw/4)
		for j := range b {
			b[j] = byte(splitMix64(&s))
		}
		f.Add(b)
	}
	f.Add([]byte{0x80, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 6 {
			return
		}
		h := data[0]
		if h&0x80 != 0 {
			fuzzArgs(data[1:])
			return
		}
		w := [4]int{4, 8, 16, 16}[h&3]
		vertical := h>>2&1 != 0
		bd := [4]int{8, 10, 12, 8}[h>>3&3]
		n := 1 + int(data[1]&15)
		bl, li, th := data[2], data[3], data[4]
		flatness := uint(data[5] & 15) // smaller ranges make flat edges likely
		rest := data[6:]
		maxv := 1<<bd - 1
		buf := make([]int, lw*lw)
		for i := range buf {
			if len(rest) >= 2 {
				buf[i] = int(binary.LittleEndian.Uint16(rest)) & maxv
				rest = rest[2:]
			} else {
				buf[i] = (i * 37) & maxv
			}
			if flatness > 0 {
				buf[i] = 512&maxv + buf[i]>>min(flatness, uint(bd-1))
			}
		}
		off, across, along := edgeAt(vertical)
		want := slices.Clone(buf)
		refFilter(want, off, across, along, n, bl, li, th, bd, w)
		got := apply[uint16](buf, w, off, across, along, n, bl, li, th, bd)
		if !slices.Equal(got, want) {
			t.Fatalf("w %d vertical %v bd %d n %d thresholds %d %d %d: mismatch", w, vertical, bd, n, bl, li, th)
		}
		if bd == 8 {
			got8 := apply[uint8](buf, w, off, across, along, n, bl, li, th, bd)
			if !slices.Equal(got8, want) {
				t.Fatalf("uint8 w %d vertical %v n %d: mismatch", w, vertical, n)
			}
		}
	})
}

func fuzzArgs(data []byte) {
	for len(data) >= 15 {
		off := int(int32(binary.LittleEndian.Uint32(data[0:])))
		across := int(int16(binary.LittleEndian.Uint16(data[4:])))
		along := int(int16(binary.LittleEndian.Uint16(data[6:])))
		n := int(int16(binary.LittleEndian.Uint16(data[8:])))
		l := int(binary.LittleEndian.Uint16(data[10:])) % 3000
		bd := int(data[12] & 15)
		bl, li := data[13], data[14]
		data = data[15:]
		s8 := make([]uint8, l)
		s16 := make([]uint16, l)
		for i := range s8 {
			s8[i] = uint8(i * 13)
			s16[i] = uint16(i * 13 % 4096)
		}
		Filter4(s8, off, across, along, n, bl, li, 2, bd)
		Filter8(s8, off, across, along, n, bl, li, 2, bd)
		Filter16(s8, off, across, along, n, bl, li, 2, bd)
		Filter4(s16, off, across, along, n, bl, li, 2, bd)
		Filter8(s16, off, across, along, n, bl, li, 2, bd)
		Filter16(s16, off, across, along, n, bl, li, 2, bd)
	}
}
