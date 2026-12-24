package mjpeg

import (
	"bytes"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"browser/internal/fuzzcheck"
)

// Sampling modes of synthFrame (fastDec.mode).
const (
	modeGrey = iota
	mode444
	mode422
	mode420
)

// bitWriter writes entropy-coded data with 0xFF stuffing.
type bitWriter struct {
	out  []byte
	acc  uint32
	nacc uint
}

func (b *bitWriter) put(v uint32, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		b.acc = b.acc<<1 | (v>>uint(i))&1
		b.nacc++
		if b.nacc == 8 {
			c := byte(b.acc)
			b.out = append(b.out, c)
			if c == 0xFF {
				b.out = append(b.out, 0)
			}
			b.acc, b.nacc = 0, 0
		}
	}
}

// flush pads the last byte with 1 bits.
func (b *bitWriter) flush() {
	for b.nacc != 0 {
		b.put(1, 1)
	}
}

type hcode struct {
	code uint32
	n    uint
}

// annexKCodes returns the canonical codes of the Annex K tables
// (index: 0 luma DC, 1 luma AC, 2 chroma DC, 3 chroma AC).
func annexKCodes() [4][256]hcode {
	var out [4][256]hcode
	for t, s := range annexK {
		code, k := uint32(0), 0
		for l := 1; l <= 16; l++ {
			for i := 0; i < int(s.counts[l-1]); i++ {
				out[t][s.vals[k]] = hcode{code, uint(l)}
				code++
				k++
			}
			code <<= 1
		}
	}
	return out
}

func magnitude(v int) (size uint, bits uint32) {
	a := v
	if a < 0 {
		a = -a
	}
	for a > 0 {
		size++
		a >>= 1
	}
	if v < 0 {
		v += 1<<size - 1
	}
	return size, uint32(v)
}

// synthFrame builds a baseline JPEG of random quantized coefficients
// (sparse ACs, some DC-only blocks, a few large values) with the Annex K
// tables, sampling mode and restart interval ri (0: none).
func synthFrame(w, h, mode, ri int, seed uint64, withDHT bool) []byte {
	rng := rand.New(rand.NewPCG(seed, 7))
	codes := annexKCodes()
	var b []byte
	b = append(b, 0xFF, 0xD8)
	// two quantization tables (zigzag order): luma fine, chroma coarser
	var qt [2][64]int
	b = append(b, 0xFF, 0xDB, 0, 2+2*65)
	for t := 0; t < 2; t++ {
		b = append(b, byte(t))
		for k := 0; k < 64; k++ {
			qt[t][k] = 1 + rng.IntN(3+9*t) + k/8
			b = append(b, byte(qt[t][k]))
		}
	}
	// limit keeps a dequantized coefficient within what 8-bit samples
	// produce (|DCT| <= 1024), where image/jpeg's IDCT cannot overflow
	limit := func(v, q int) int {
		m := 1000 / q
		return min(max(v, -m), m)
	}
	ncomp := 3
	if mode == modeGrey {
		ncomp = 1
	}
	hs, vs := 1, 1
	switch mode {
	case mode422:
		hs = 2
	case mode420:
		hs, vs = 2, 2
	}
	b = append(b, 0xFF, 0xC0, 0, byte(8+3*ncomp), 8, byte(h>>8), byte(h), byte(w>>8), byte(w), byte(ncomp))
	b = append(b, 1, byte(hs<<4|vs), 0)
	if ncomp == 3 {
		b = append(b, 2, 0x11, 1, 3, 0x11, 1)
	}
	if withDHT {
		b = append(b, dhtSegment...)
	}
	if ri > 0 {
		b = append(b, 0xFF, 0xDD, 0, 4, byte(ri>>8), byte(ri))
	}
	b = append(b, 0xFF, 0xDA, 0, byte(6+2*ncomp), byte(ncomp), 1, 0x00)
	if ncomp == 3 {
		b = append(b, 2, 0x11, 3, 0x11)
	}
	b = append(b, 0, 63, 0)
	mcux, mcuy := (w+8*hs-1)/(8*hs), (h+8*vs-1)/(8*vs)
	if ncomp == 1 {
		mcux, mcuy = (w+7)/8, (h+7)/8
	}
	var bw bitWriter
	var pred [3]int
	block := func(ci int) {
		dcT, acT, q := 0, 1, &qt[0]
		if ci > 0 {
			dcT, acT, q = 2, 3, &qt[1]
		}
		dc := rng.IntN(121) - 60
		if rng.IntN(50) == 0 {
			dc = rng.IntN(2001) - 1000
		}
		dc = limit(dc, q[0])
		s, v := magnitude(dc - pred[ci])
		pred[ci] = dc
		c := codes[dcT][s]
		bw.put(c.code, c.n)
		bw.put(v, s)
		if rng.IntN(4) == 0 {
			c := codes[acT][0x00] // EOB: DC only
			bw.put(c.code, c.n)
			return
		}
		run := 0
		last := 1 + rng.IntN(63)
		for k := 1; k < 64; k++ {
			val := 0
			if k <= last && rng.IntN(6) == 0 {
				val = rng.IntN(31) - 15
				if rng.IntN(40) == 0 {
					val = rng.IntN(1023) - 511
				}
				val = limit(val, q[k])
			}
			if val == 0 {
				run++
				continue
			}
			for run > 15 {
				c := codes[acT][0xF0]
				bw.put(c.code, c.n)
				run -= 16
			}
			s, v := magnitude(val)
			c := codes[acT][byte(run<<4)|byte(s)]
			bw.put(c.code, c.n)
			bw.put(v, s)
			run = 0
		}
		if run > 0 {
			c := codes[acT][0x00]
			bw.put(c.code, c.n)
		}
	}
	total := mcux * mcuy
	rst := 0
	for m := 0; m < total; m++ {
		if ri > 0 && m > 0 && m%ri == 0 {
			bw.flush()
			bw.out = append(bw.out, 0xFF, byte(0xD0+rst))
			rst = (rst + 1) & 7
			pred = [3]int{}
		}
		for i := 0; i < hs*vs; i++ {
			block(0)
		}
		if ncomp == 3 {
			block(1)
			block(2)
		}
	}
	bw.flush()
	b = append(b, bw.out...)
	return append(b, 0xFF, 0xD9)
}

// decodeBoth decodes j with the fast path and image/jpeg.
func decodeBoth(t *testing.T, j []byte, w, h int) (fast, std Frame) {
	t.Helper()
	in, err := Scan(j)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	data := j[:in.End]
	if !in.HasDHT {
		data = inject(data, nil)
	}
	for _, f := range []*Frame{&fast, &std} {
		cw, ch := (w+1)/2, (h+1)/2
		f.Width, f.Height, f.YStride, f.CStride = w, h, w, cw
		f.Y, f.U, f.V = make([]byte, w*h), make([]byte, cw*ch), make([]byte, cw*ch)
	}
	if err := decodeFast(data, &fast); err != nil {
		t.Fatalf("%dx%d: fast path: %v", w, h, err)
	}
	if in.Components == 1 {
		for i := range fast.U {
			fast.U[i], fast.V[i] = 128, 128
		}
	}
	if err := decodeStd(data, &std); err != nil {
		t.Fatalf("%dx%d: image/jpeg: %v", w, h, err)
	}
	return fast, std
}

// maxIDCTDiff is how far the fast path's IDCT may round differently
// from image/jpeg's.
const maxIDCTDiff = 2

// closePlanes reports whether a and b differ by at most maxIDCTDiff per
// sample, and their largest difference.
func closePlanes(a, b *Frame) (bool, int) {
	worst := 0
	for i, p := range [][2][]byte{{a.Y, b.Y}, {a.U, b.U}, {a.V, b.V}} {
		if len(p[0]) != len(p[1]) {
			return false, 1000 + i
		}
		for j := range p[0] {
			worst = max(worst, abs(int(p[0][j])-int(p[1][j])))
		}
	}
	return worst <= maxIDCTDiff, worst
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// The fast path's output matches image/jpeg's (plus ycbcrToI420) up to
// IDCT rounding for every sampling mode, odd sizes, with and without
// restart intervals.
func TestFastMatchesStdlib(t *testing.T) {
	sizes := [][2]int{{1, 1}, {7, 5}, {16, 8}, {33, 17}, {64, 48}, {100, 75}, {321, 241}}
	for mode := modeGrey; mode <= mode420; mode++ {
		for _, sz := range sizes {
			for _, ri := range []int{0, 1, 3, 10} {
				w, h := sz[0], sz[1]
				j := synthFrame(w, h, mode, ri, uint64(mode*1000+w*7+ri), ri%2 == 0)
				fast, std := decodeBoth(t, j, w, h)
				if ok, d := closePlanes(&fast, &std); !ok {
					t.Fatalf("mode %d %dx%d ri %d: fast path differs from image/jpeg by %d", mode, w, h, ri, d)
				}
				// DecodeI420 (Scan, injection, fast path) gives the same
				var got Frame
				if err := DecodeI420(j, w, h, &got); err != nil || !bytes.Equal(got.Y, fast.Y) ||
					!bytes.Equal(got.U, fast.U) || !bytes.Equal(got.V, fast.V) {
					t.Fatalf("mode %d %dx%d ri %d: DecodeI420 = %v or differs", mode, w, h, ri, err)
				}
			}
		}
	}
	// standard-library encoded frames (4:2:0, its own tables)
	for _, sz := range [][2]int{{640, 480}, {33, 17}} {
		j := testJPEG(t, sz[0], sz[1])
		fast, std := decodeBoth(t, j, sz[0], sz[1])
		if ok, d := closePlanes(&fast, &std); !ok {
			t.Fatalf("%v: stdlib-encoded frame differs by %d", sz, d)
		}
	}
}

// Frames the fast path does not take still decode (image/jpeg).
func TestFastFallback(t *testing.T) {
	j := synthFrame(32, 16, mode422, 0, 1, true)
	// Adobe APP14 segment after SOI: fast path declines
	adobe := append([]byte{0xFF, 0xD8, 0xFF, 0xEE, 0, 14, 'A', 'd', 'o', 'b', 'e', 0, 100, 0, 0, 0, 0, 1}, j[2:]...)
	var d fastDec
	if err := d.parse(adobe); err != errFallback {
		t.Fatalf("APP14: parse = %v", err)
	}
	var f Frame
	if err := DecodeI420(adobe, 32, 16, &f); err != nil {
		t.Fatalf("APP14 frame: %v", err)
	}
}

// Corrupt frames never panic, hang or write outside the planes, and a
// restart interval count that does not match the frame is rejected.
func TestFastCorrupt(t *testing.T) {
	j := synthFrame(64, 32, mode422, 2, 3, true)
	var f Frame
	f.Width, f.Height, f.YStride, f.CStride = 64, 32, 64, 32
	f.Y, f.U, f.V = make([]byte, 64*32), make([]byte, 32*16), make([]byte, 32*16)
	rng := rand.New(rand.NewPCG(5, 5))
	for i := 0; i < 3000; i++ {
		c := append([]byte{}, j...)
		for k := 0; k < 1+rng.IntN(4); k++ {
			c[rng.IntN(len(c))] = byte(rng.IntN(256))
		}
		_ = decodeFast(c, &f)
		_ = DecodeI420(c, 64, 32, &f)
		_ = DecodeI420(c[:rng.IntN(len(c))], 64, 32, &f)
	}
	// drop one RST marker: the interval split no longer matches
	i := bytes.Index(j, []byte{0xFF, 0xD1})
	if i < 0 {
		t.Fatal("no RST1")
	}
	c := append(append([]byte{}, j[:i]...), j[i+2:]...)
	if err := decodeFast(c, &f); err == nil {
		t.Fatal("missing RST accepted")
	}
}

func FuzzFastDecode(f *testing.F) {
	f.Add(synthFrame(32, 16, mode422, 2, 1, true), uint16(32), uint16(16))
	f.Add(synthFrame(17, 9, mode420, 0, 2, false), uint16(17), uint16(9))
	f.Add(synthFrame(8, 8, modeGrey, 1, 3, true), uint16(8), uint16(8))
	f.Add(synthFrame(9, 9, mode444, 0, 4, true), uint16(9), uint16(9))
	var fr Frame
	f.Fuzz(func(t *testing.T, data []byte, w, h uint16) {
		fuzzcheck.Run(t, func() {
			ww, hh := int(w%256)+1, int(h%256)+1
			if err := DecodeI420(data, ww, hh, &fr); err == nil {
				if len(fr.Y) != ww*hh || len(fr.U) != (ww+1)/2*((hh+1)/2) {
					t.Fatalf("inconsistent frame")
				}
			}
		}, data, w, h)
	})
}

// benchFrame is a 4:2:2 frame with restart intervals of 10 MCUs, like
// the 1080p MJPEG of a common UVC webcam; MJPEG_BENCH_FRAME names a
// real frame file to use instead.
func benchFrame(b *testing.B, w, h int) []byte {
	if p := os.Getenv("MJPEG_BENCH_FRAME"); p != "" {
		j, err := os.ReadFile(filepath.Clean(p))
		if err != nil {
			b.Fatal(err)
		}
		return j
	}
	return synthFrame(w, h, mode422, 10, 9, false)
}

func benchDecode(b *testing.B, w, h int, std bool) {
	j := benchFrame(b, w, h)
	in, err := Scan(j)
	if err != nil {
		b.Fatal(err)
	}
	w, h = in.Width, in.Height
	var f Frame
	if err := DecodeI420(j, w, h, &f); err != nil {
		b.Fatal(err)
	}
	data := j[:in.End]
	if !in.HasDHT {
		data = inject(data, nil)
	}
	b.SetBytes(int64(w * h))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if std {
			err = decodeStd(data, &f)
		} else {
			err = DecodeI420(j, w, h, &f)
		}
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeI420_1080p(b *testing.B)       { benchDecode(b, 1920, 1080, false) }
func BenchmarkDecodeI420Stdlib_1080p(b *testing.B) { benchDecode(b, 1920, 1080, true) }
func BenchmarkDecodeI420_720p(b *testing.B)        { benchDecode(b, 1280, 720, false) }
