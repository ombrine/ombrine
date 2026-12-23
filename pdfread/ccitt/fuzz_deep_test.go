package ccitt

import (
	"bytes"
	"runtime/metrics"
	"strings"
	"testing"
	"time"
)

func ccittHeapAllocs() uint64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/heap/allocs:bytes"
	metrics.Read(s[:])
	return s[0].Value.Uint64()
}

// FuzzCCITTDeep tests Decode and DecodeMMR across extreme parameter ranges
// (including Columns up to maxColumns+10, Rows=0 and huge Rows, tight maxOut,
// negative params), checking for recovered panics, output invariants, and
// memory/time bounds.
func FuzzCCITTDeep(f *testing.F) {
	f.Add([]byte{0x00, 0x10, 0x01, 0x00, 0x10, 0x01}, []byte{0xff, 0, 0, 10, 0, 0, 0, 0, 0x10, 0})
	f.Add([]byte{0x02, 0xf0, 0x55, 0xaa, 0x00, 0x00}, []byte{0, 0x10, 0x00, 0, 0, 0, 0, 7, 0x04, 1})
	f.Add([]byte{0x00, 0x00, 0x00, 0x00}, []byte{2, 0x00, 0x06, 0xc0, 0x00, 0x10, 0, 3, 0x01, 0})

	f.Fuzz(func(t *testing.T, data, pb []byte) {
		if len(data) > 16384 {
			return
		}
		get := func(i int) int {
			if i < len(pb) {
				return int(pb[i])
			}
			return 0
		}
		k := int(int8(get(0)))
		// Cover small, typical, huge, zero, and negative Columns
		var cols int
		switch get(1) % 6 {
		case 0:
			cols = get(2)<<8 | get(3)
		case 1:
			cols = (get(2)<<12 | get(3)<<4) % (maxColumns + 64)
		case 2:
			cols = 0
		case 3:
			cols = -get(2) - 1
		case 4:
			cols = get(2)%32 + 1
		default:
			cols = 1728
		}
		rows := get(4)<<8 | get(5)
		if get(6)&1 != 0 {
			rows = 0 // unknown rows
		}
		flags := get(7)
		p := Params{
			K:                      k,
			Columns:                cols,
			Rows:                   rows,
			EncodedByteAlign:       flags&1 != 0,
			EndOfLine:              flags&2 != 0,
			EndOfBlock:             flags&4 == 0,
			DamagedRowsBeforeError: (flags >> 3) & 7,
		}
		maxOut := (get(8) + 1) * 2048 // 2 KiB .. 512 KiB

		start := time.Now()
		before := ccittHeapAllocs()

		out, err := Decode(data, p, maxOut)
		if err != nil && strings.Contains(err.Error(), "internal error") {
			t.Fatalf("Decode recovered panic: %v", err)
		}
		effCols := cols
		if effCols <= 0 {
			effCols = defaultColumns
		}
		if effCols <= maxColumns {
			stride := (effCols + 7) / 8
			if len(out) > maxOut {
				t.Fatalf("Decode output %d > maxOut %d", len(out), maxOut)
			}
			if len(out)%stride != 0 {
				t.Fatalf("Decode output %d not multiple of stride %d", len(out), stride)
			}
			if rows > 0 && len(out) > rows*stride {
				t.Fatalf("Decode output %d > rows*stride %d", len(out), rows*stride)
			}
		}

		// Test DecodeMMR with bounded total output
		mw := (get(2)<<8|get(3))%16384 + 1
		if get(9)&1 != 0 {
			mw = maxMMRColumns // 1<<24 width with height 1 -> 2 MiB
		}
		mh := get(4)%64 + 1
		if int64((mw+7)/8)*int64(mh) > 2<<20 {
			mh = 1
		}
		bits, n, merr := DecodeMMR(data, mw, mh)
		if merr != nil && strings.Contains(merr.Error(), "internal error") {
			t.Fatalf("DecodeMMR recovered panic: %v", merr)
		}
		want := (mw + 7) / 8 * mh
		if len(bits) != want {
			t.Fatalf("DecodeMMR len %d != %d for %dx%d", len(bits), want, mw, mh)
		}
		if n < 0 || n > len(data) {
			t.Fatalf("DecodeMMR consumed %d out of %d", n, len(data))
		}

		allocDelta := ccittHeapAllocs() - before
		if allocDelta > 32<<20 {
			t.Fatalf("excessive allocation %d bytes (maxOut=%d, cols=%d)", allocDelta, maxOut, cols)
		}
		if el := time.Since(start); el > time.Second {
			t.Fatalf("slow input: %v", el)
		}
	})
}

// FuzzCCITTRoundTrip encodes fuzzed bitmaps with G3-1D, G3-2D, and G4/MMR
// under all option combinations and asserts bit-for-bit identical decoding.
func FuzzCCITTRoundTrip(f *testing.F) {
	f.Add(uint16(17), uint8(5), int8(-1), uint8(4), []byte{0xaa, 0x55, 0x0f, 0xf0, 0x00, 0xff})
	f.Add(uint16(1728), uint8(3), int8(0), uint8(7), []byte{0x12, 0x34, 0x56, 0x78})
	f.Add(uint16(64), uint8(8), int8(4), uint8(3), []byte{0xff, 0x00, 0x81, 0x42, 0x24, 0x18})

	f.Fuzz(func(t *testing.T, colsRaw uint16, rowsRaw uint8, kRaw int8, flags uint8, pix []byte) {
		cols := int(colsRaw%2048) + 1
		rows := int(rowsRaw%32) + 1
		k := int(kRaw) % 8
		if len(pix) == 0 {
			return
		}
		img := make([][]bool, rows)
		for y := 0; y < rows; y++ {
			row := make([]bool, cols)
			for x := 0; x < cols; x++ {
				bi := (y*cols + x) % (len(pix) * 8)
				row[x] = pix[bi>>3]&(0x80>>uint(bi&7)) != 0
			}
			img[y] = row
		}
		opts := encOpts{
			K:         k,
			EOL:       flags&1 != 0,
			ByteAlign: flags&2 != 0,
			EOB:       flags&4 != 0,
		}
		// K > 0 without EOL has no row-boundary sync for mixed 1D/2D unless byte-aligned or EOL.
		if opts.K > 0 && !opts.EOL {
			opts.EOL = true
		}
		encoded := encode(img, cols, opts)
		want := pack(img, cols)

		p := Params{
			K:                opts.K,
			Columns:          cols,
			Rows:             rows,
			EndOfLine:        opts.EOL,
			EncodedByteAlign: opts.ByteAlign,
			EndOfBlock:       opts.EOB,
		}
		got, err := Decode(encoded, p, len(want)+1024)
		if err != nil {
			t.Fatalf("round-trip Decode failed (cols=%d rows=%d opts=%+v): %v", cols, rows, opts, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("round-trip Decode mismatch (cols=%d rows=%d opts=%+v): got %d bytes, want %d bytes", cols, rows, opts, len(got), len(want))
		}
		// Also test Rows=0 when EOB is set
		if opts.EOB {
			p0 := p
			p0.Rows = 0
			got0, err0 := Decode(encoded, p0, len(want)+1024)
			if err0 != nil {
				t.Fatalf("round-trip Decode(Rows=0) failed (cols=%d rows=%d opts=%+v): %v", cols, rows, opts, err0)
			}
			if !bytes.Equal(got0, want) {
				t.Fatalf("round-trip Decode(Rows=0) mismatch (cols=%d rows=%d opts=%+v)", cols, rows, opts)
			}
		}
		// Also test DecodeMMR for pure G4 without byte-align/EOL
		if opts.K < 0 && !opts.ByteAlign && !opts.EOL {
			gotM, n, errM := DecodeMMR(encoded, cols, rows)
			if errM != nil {
				t.Fatalf("round-trip DecodeMMR failed (cols=%d rows=%d): %v", cols, rows, errM)
			}
			if !bytes.Equal(gotM, want) {
				t.Fatalf("round-trip DecodeMMR mismatch (cols=%d rows=%d)", cols, rows)
			}
			if n < 0 || n > len(encoded) {
				t.Fatalf("DecodeMMR n=%d out of [0,%d]", n, len(encoded))
			}
		}
	})
}
