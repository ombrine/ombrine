package woff

// Regression tests for the independent (Neon) review findings; see the
// "font parsers: independent review (Neon)" section of gfx/TODO.md.
// NEON_WRITE_SEEDS=1 regenerates the matching fuzz corpus files in
// testdata/fuzz.

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func writeSeed(t *testing.T, fuzz, name string, data []byte) {
	t.Helper()
	if os.Getenv("NEON_WRITE_SEEDS") != "1" {
		return
	}
	dir := filepath.Join("testdata", "fuzz", fuzz)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := "go test fuzz v1\n[]byte(" + strconv.Quote(string(data)) + ")\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// allocDuring returns the bytes allocated while running f.
func allocDuring(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func withMaxDecoded(t *testing.T, n int) {
	old := MaxDecodedSize
	MaxDecodedSize = n
	t.Cleanup(func() { MaxDecodedSize = old })
}

// --- minimal Brotli writer: uncompressed meta-blocks and zero runs ---

type bitWriter struct {
	buf   []byte
	acc   uint64
	nbits uint
}

func (w *bitWriter) write(v uint64, n uint) {
	w.acc |= (v & (1<<n - 1)) << w.nbits
	w.nbits += n
	for w.nbits >= 8 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc >>= 8
		w.nbits -= 8
	}
}

func (w *bitWriter) align() {
	if r := w.nbits % 8; r != 0 {
		w.write(0, 8-r)
	}
}

func newBrotli() *bitWriter {
	w := &bitWriter{}
	w.write(0, 1) // WBITS 16
	return w
}

func (w *bitWriter) raw(data []byte) {
	for len(data) > 0 {
		chunk := data[:min(len(data), 65536)]
		data = data[len(chunk):]
		w.write(0, 1) // ISLAST
		w.write(0, 2) // MNIBBLES 4
		w.write(uint64(len(chunk)-1), 16)
		w.write(1, 1) // ISUNCOMPRESSED
		w.align()
		w.buf = append(w.buf, chunk...)
	}
}

// zeros emits n (>= 2119 per 16 MiB chunk) zero bytes: one literal then a
// distance-1 copy, with single-symbol prefix codes.
func (w *bitWriter) zeros(n int) {
	for n > 0 {
		chunk := min(n, 1<<24)
		n -= chunk
		w.write(0, 1)
		mlen := uint64(chunk - 1)
		switch {
		case mlen < 1<<16:
			w.write(0, 2)
			w.write(mlen, 16)
		case mlen < 1<<20:
			w.write(1, 2)
			w.write(mlen, 20)
		default:
			w.write(2, 2)
			w.write(mlen, 24)
		}
		w.write(0, 1)    // compressed
		w.write(0, 3)    // one block type each for L, I, D
		w.write(0, 6)    // NPOSTFIX, NDIRECT
		w.write(0, 2)    // context mode
		w.write(0, 2)    // one tree each for L and D
		w.write(1, 2)    // literal code: simple
		w.write(0, 2)    // 1 symbol
		w.write(0, 8)    // 0x00
		w.write(1, 2)    // command code: simple
		w.write(0, 2)    // 1 symbol
		w.write(399, 10) // insert 1, copy 2118+24 bits
		w.write(1, 2)    // distance code: simple
		w.write(0, 2)    // 1 symbol
		w.write(16, 6)   // distance code 16 -> distance 1
		w.write(mlen-2118, 24)
		w.write(0, 1)
	}
}

func (w *bitWriter) finish() []byte {
	w.write(1, 1) // ISLAST
	w.write(1, 1) // ISLASTEMPTY
	w.align()
	return w.buf
}

func appendBase128(b []byte, v uint32) []byte {
	var tmp [5]byte
	n := 0
	for {
		tmp[n] = byte(v & 0x7f)
		n++
		if v >>= 7; v == 0 {
			break
		}
	}
	for i := n - 1; i >= 0; i-- {
		c := tmp[i]
		if i > 0 {
			c |= 0x80
		}
		b = append(b, c)
	}
	return b
}

func append255(b []byte, v uint16) []byte {
	if v < 253 {
		return append(b, byte(v))
	}
	return append(b, 253, byte(v>>8), byte(v))
}

type w2dir []byte

func (d *w2dir) add(known, ver byte, origLen uint32, streamLen ...uint32) {
	*d = append(*d, ver<<6|known)
	*d = appendBase128(*d, origLen)
	for _, s := range streamLen {
		*d = appendBase128(*d, s)
	}
}

func woff2File(flavor string, numTables int, dir, ttc, comp []byte) []byte {
	hdr := make([]byte, 48)
	copy(hdr, "wOF2")
	if flavor == "ttcf" {
		copy(hdr[4:], "ttcf")
	} else {
		binary.BigEndian.PutUint32(hdr[4:], 0x00010000)
	}
	binary.BigEndian.PutUint32(hdr[8:], uint32(48+len(dir)+len(ttc)+len(comp)))
	binary.BigEndian.PutUint16(hdr[12:], uint16(numTables))
	binary.BigEndian.PutUint32(hdr[16:], 1<<20)
	binary.BigEndian.PutUint32(hdr[20:], uint32(len(comp)))
	return append(append(append(hdr, dir...), ttc...), comp...)
}

// hmtxCollection: nFonts fonts sharing plain head/hhea/maxp/glyf/loca for
// 65535 glyphs, each with its own transformed hmtx that is 3 bytes in the
// stream and 128 KiB once rebuilt (finding 2 variant A).
func hmtxCollection(nFonts int) []byte {
	const ng = 65535
	head := make([]byte, 54)
	binary.BigEndian.PutUint16(head[18:], 1000)
	binary.BigEndian.PutUint16(head[50:], 1)
	hhea := make([]byte, 36)
	binary.BigEndian.PutUint16(hhea[34:], 1)
	maxp := make([]byte, 6)
	binary.BigEndian.PutUint32(maxp, 0x00010000)
	binary.BigEndian.PutUint16(maxp[4:], ng)
	glyf := make([]byte, 12)
	locaLen := 4 * (ng + 1)
	hm := make([]byte, 0, 3*nFonts)
	for i := 0; i < nFonts; i++ {
		hm = append(hm, 3, 0x01, 0xF4)
	}
	w := newBrotli()
	w.raw(append(append(append(append([]byte{}, head...), hhea...), maxp...), glyf...))
	w.zeros(locaLen)
	w.raw(hm)
	var d w2dir
	d.add(1, 0, uint32(len(head)))
	d.add(2, 0, uint32(len(hhea)))
	d.add(4, 0, uint32(len(maxp)))
	d.add(10, 3, uint32(len(glyf)))
	d.add(11, 3, uint32(locaLen))
	for i := 0; i < nFonts; i++ {
		d.add(3, 1, 1, 3)
	}
	ttc := []byte{0, 1, 0, 0}
	ttc = append255(ttc, uint16(nFonts))
	for i := 0; i < nFonts; i++ {
		ttc = append255(ttc, 6)
		ttc = append(ttc, 0, 1, 0, 0)
		for k := uint16(0); k < 5; k++ {
			ttc = append255(ttc, k)
		}
		ttc = append255(ttc, uint16(5+i))
	}
	return woff2File("ttcf", 5+nFonts, d, ttc, w.finish())
}

// Finding 2 variant A: reconstructed hmtx tables were not charged against
// MaxDecodedSize until buildFonts, and xMins were recomputed per font.
func TestNeonWOFF2CollectionHmtxBudget(t *testing.T) {
	withMaxDecoded(t, 4<<20)
	data := hmtxCollection(64) // 64 × 128 KiB rebuilt > 4 MiB
	writeSeed(t, "FuzzDecode", "neon-woff2-hmtx-collection", data)
	var err error
	n := allocDuring(func() { _, err = Decode(data) })
	t.Logf("%d-byte input: err=%v, allocated %d KiB", len(data), err, n>>10)
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
	if n > 6<<20 {
		t.Errorf("allocated %d MiB decoding a %d-byte file (limit 4 MiB)", n>>20, len(data))
	}
}

// Supplementary finding 1: numFonts was uncapped (sfnt rejects > 512).
func TestNeonWOFF2CollectionFontCap(t *testing.T) {
	data := hmtxCollection(maxCollectionFonts + 1)
	var err error
	n := allocDuring(func() { _, err = Decode(data) })
	t.Logf("%d-byte input: err=%v, allocated %d KiB", len(data), err, n>>10)
	if err == nil || errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want a collection header error", err)
	}
	if n > 4<<20 {
		t.Errorf("allocated %d MiB before rejecting", n>>20)
	}
}

// Finding 2 variant B: a 0-glyph transformed glyf preallocated 2× its
// (huge, unused) stream.
func TestNeonWOFF2GlyfPrealloc(t *testing.T) {
	const max = 8 << 20
	withMaxDecoded(t, max)
	glyfHdr := make([]byte, 36)
	pad := max - 100 - len(glyfHdr)
	w := newBrotli()
	w.raw(glyfHdr)
	w.zeros(pad)
	var d w2dir
	d.add(10, 0, 1, uint32(len(glyfHdr)+pad))
	d.add(11, 0, 4, 0)
	data := woff2File("", 2, d, nil, w.finish())
	writeSeed(t, "FuzzDecode", "neon-woff2-glyf-prealloc", data)
	var err error
	n := allocDuring(func() { _, err = Decode(data) })
	t.Logf("%d-byte input: err=%v, allocated %d KiB", len(data), err, n>>10)
	if err != nil {
		t.Fatal(err)
	}
	// The Brotli stream itself is ~max; before the fix glyf added 2×max.
	if n > 2*max+max/2 {
		t.Errorf("allocated %d MiB for a %d MiB stream", n>>20, max>>20)
	}
}

// Finding 2 variant C: many transformed glyf/loca pairs, each a few
// hundred KiB once rebuilt, were all reconstructed before the size check.
func TestNeonWOFF2TransformedGlyfBudget(t *testing.T) {
	withMaxDecoded(t, 8<<20)
	const ng, pairs = 65535, 40
	hdr := make([]byte, 36)
	binary.BigEndian.PutUint16(hdr[4:], ng)
	binary.BigEndian.PutUint16(hdr[6:], 1)
	binary.BigEndian.PutUint32(hdr[8:], 2*ng)
	binary.BigEndian.PutUint32(hdr[28:], 8192)
	streamLen := 36 + 2*ng + 8192
	w := newBrotli()
	var d w2dir
	ttc := []byte{0, 1, 0, 0}
	ttc = append255(ttc, pairs)
	for i := 0; i < pairs; i++ {
		w.raw(hdr)
		w.zeros(2*ng + 8192)
		d.add(10, 0, 1, uint32(streamLen))
		d.add(11, 0, 1, 0)
		ttc = append255(ttc, 2)
		ttc = append(ttc, 0, 1, 0, 0)
		ttc = append255(ttc, uint16(2*i))
		ttc = append255(ttc, uint16(2*i+1))
	}
	data := woff2File("ttcf", 2*pairs, d, ttc, w.finish())
	writeSeed(t, "FuzzDecode", "neon-woff2-glyf-collection", data)
	var err error
	n := allocDuring(func() { _, err = Decode(data) })
	t.Logf("%d-byte input: err=%v, allocated %d KiB", len(data), err, n>>10)
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
	// Bounded by the 8 MiB budget plus Brotli's growth of the ~5.5 MiB
	// stream (under 2×); before the fix all 40 reconstructions ran (~36
	// MiB) before buildFonts rejected the total.
	if n > 26<<20 {
		t.Errorf("allocated %d MiB", n>>20)
	}
}

func woff1Corrupt(comp int, orig uint32) []byte {
	b := make([]byte, 44+20+comp)
	copy(b, "wOFF")
	binary.BigEndian.PutUint32(b[4:], 0x00010000)
	binary.BigEndian.PutUint32(b[8:], uint32(len(b)))
	binary.BigEndian.PutUint16(b[12:], 1)
	binary.BigEndian.PutUint32(b[16:], orig)
	copy(b[44:], "head")
	binary.BigEndian.PutUint32(b[48:], 64)
	binary.BigEndian.PutUint32(b[52:], uint32(comp))
	binary.BigEndian.PutUint32(b[56:], orig)
	b[64], b[65], b[66] = 0x78, 0x9c, 0xff // zlib header, then an invalid block
	return b
}

// Finding 5: WOFF 1.0 allocated origLength bytes before inflating anything.
func TestNeonWOFF1EagerAlloc(t *testing.T) {
	for _, c := range []struct {
		comp int
		orig uint32
	}{
		{10, 64<<20 - 3}, // reviewer's 74-byte file: impossible deflate ratio
		{16 << 10, 16 << 20},
	} {
		data := woff1Corrupt(c.comp, c.orig)
		if c.comp == 10 {
			writeSeed(t, "FuzzDecode", "neon-woff1-eager", data)
		}
		var err error
		n := allocDuring(func() { _, err = Decode(data) })
		t.Logf("%d-byte input: err=%v, allocated %d KiB", len(data), err, n>>10)
		if err == nil {
			t.Errorf("comp %d: corrupt input accepted", c.comp)
		}
		if n > 1<<20 {
			t.Errorf("comp %d orig %d: allocated %d KiB", c.comp, c.orig, n>>10)
		}
	}
}

// Finding 7: long loca offsets >= 2^31 are negative ints on 32-bit, and
// xMinsFromGlyf sliced glyf[a+2:] with a < 0 (a recovered panic).
func TestNeonWOFF2NegativeLoca(t *testing.T) {
	head := make([]byte, 54)
	binary.BigEndian.PutUint16(head[50:], 1)
	hhea := make([]byte, 36)
	binary.BigEndian.PutUint16(hhea[34:], 1)
	maxp := make([]byte, 6)
	binary.BigEndian.PutUint16(maxp[4:], 1)
	glyf := make([]byte, 12)
	loca := make([]byte, 8)
	binary.BigEndian.PutUint32(loca[0:], 0xFFFFFFF0)
	binary.BigEndian.PutUint32(loca[4:], 0xFFFFFFF8)
	hm := []byte{3, 0x01, 0xF4}
	w := newBrotli()
	w.raw(append(append(append(append(append(append([]byte{}, head...), hhea...), maxp...), glyf...), loca...), hm...))
	var d w2dir
	d.add(1, 0, uint32(len(head)))
	d.add(2, 0, uint32(len(hhea)))
	d.add(4, 0, uint32(len(maxp)))
	d.add(10, 3, uint32(len(glyf)))
	d.add(11, 3, uint32(len(loca)))
	d.add(3, 1, 4, uint32(len(hm)))
	data := woff2File("", 6, d, nil, w.finish())
	writeSeed(t, "FuzzDecode", "neon-woff2-negative-loca", data)
	if _, err := Decode(data); err != nil && strings.Contains(err.Error(), "internal:") {
		t.Errorf("recovered panic: %v", err)
	}
	if mins := xMinsFromGlyf(glyf, loca, head, 1<<20); len(mins) != 1 || mins[0] != 0 {
		t.Errorf("xMins = %v", mins)
	}
}
