package itx

import (
	"encoding/binary"
	"slices"
	"testing"
)

// FuzzAdd compares Add/AddWHT with the specification reference on
// fuzzer-chosen blocks (coefficients at the first eob scan positions, any
// int32 values) and, with the top header bit set, calls them with arbitrary
// addressing to check that they never panic or write out of bounds.
func FuzzAdd(f *testing.F) {
	s := uint64(7)
	for i := 0; i < 32; i++ {
		b := make([]byte, 8+4*64)
		for j := range b {
			b[j] = byte(splitMix64(&s))
		}
		f.Add(b)
	}
	f.Add([]byte{0x03, 0, 1, 0})
	f.Add([]byte{0x8f, 0xff, 0xff, 0xff, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 {
			return
		}
		h := data[0]
		txSz := int(h & 3)
		txType := int(h>>2) & 3
		lossless := h>>4&1 != 0
		bd := [4]int{8, 10, 12, 8}[h>>5&3]
		eob := int(binary.LittleEndian.Uint16(data[1:3]))
		shift := uint(data[3] & 31)
		rest := data[4:]
		if h&0x80 != 0 {
			fuzzArgs(t, data)
			return
		}
		if lossless {
			txSz, txType = 0, 0
		}
		n := 4 << txSz
		eob = 1 + eob%(n*n)
		coef := make([]int32, n*n)
		scan := scanFor(txSz, txType)
		for i := 0; i < eob && len(rest) >= 4; i++ {
			coef[scan[i]] = int32(binary.LittleEndian.Uint32(rest)) >> shift
			rest = rest[4:]
		}
		base := make([]int, n*n)
		for i := range base {
			if len(rest) >= 2 {
				base[i] = int(binary.LittleEndian.Uint16(rest)) & (1<<bd - 1)
				rest = rest[2:]
			} else {
				base[i] = i * 37 & (1<<bd - 1)
			}
		}
		want := slices.Clone(base)
		refAdd(want, coef, txSz, txType, eob, bd, lossless)
		got := runFast[uint16](t, base, coef, txSz, txType, eob, bd, lossless)
		if !slices.Equal(got, want) {
			t.Fatalf("txSz %d txType %d bd %d eob %d lossless %v: mismatch\ncoef %v\ngot  %v\nwant %v",
				txSz, txType, bd, eob, lossless, coef, got, want)
		}
		if bd == 8 {
			got8 := runFast[uint8](t, base, coef, txSz, txType, eob, bd, lossless)
			if !slices.Equal(got8, want) {
				t.Fatalf("uint8 txSz %d txType %d eob %d: mismatch", txSz, txType, eob)
			}
		}
	})
}

// fuzzArgs calls Add/AddWHT with arbitrary addressing on small buffers.
func fuzzArgs(t *testing.T, data []byte) {
	for len(data) >= 16 {
		off := int(int32(binary.LittleEndian.Uint32(data[0:])))
		stride := int(int32(binary.LittleEndian.Uint32(data[4:])))
		l := int(binary.LittleEndian.Uint16(data[8:])) % 5000
		nc := int(binary.LittleEndian.Uint16(data[10:])) % 1100
		txSz := int(int8(data[12]))
		txType := int(int8(data[13]))
		eob := int(int8(data[14])) * 9
		bd := int(data[15]&15) + 4
		data = data[16:]
		coef := make([]int32, nc)
		for i := range coef {
			coef[i] = int32(i*7919) - 3000
		}
		d8 := make([]uint8, l)
		d16 := make([]uint16, l)
		Add(d8, off, stride, coef, txSz, txType, eob, bd)
		Add(d16, off, stride, coef, txSz, txType, eob, bd)
		AddWHT(d8, off, stride, coef, eob, bd)
		AddWHT(d16, off, stride, coef, eob, bd)
	}
}
