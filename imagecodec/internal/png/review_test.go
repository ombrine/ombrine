package png

import (
	"encoding/binary"
	"hash/crc32"
	"image"
	"testing"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

// Security review: structured fuzzer for the APNG control chunks. Random
// mutation of real files rarely produces a valid fcTL/fdAT sequence (every
// chunk needs a CRC and consecutive sequence numbers), so this target
// builds the chunk stream from a small script instead: the fuzzer picks
// chunk types, frame rectangles, sequence-number errors, dispose/blend
// modes and where the file is cut, and every chunk gets a correct CRC and
// (mostly) correctly sized image data.

func reviewChunk(typ string, body []byte) []byte {
	out := make([]byte, 8, 12+len(body))
	binary.BigEndian.PutUint32(out, uint32(len(body)))
	copy(out[4:], typ)
	out = append(out, body...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[4:]))
}

// reviewZlibStored wraps raw (< 64 KiB) in a stored-block zlib stream.
func reviewZlibStored(raw []byte) []byte {
	out := []byte{0x78, 0x01, 0x01, byte(len(raw)), byte(len(raw) >> 8), ^byte(len(raw)), ^byte(len(raw) >> 8)}
	out = append(out, raw...)
	a, b := uint32(1), uint32(0)
	for _, c := range raw {
		a = (a + uint32(c)) % 65521
		b = (b + a) % 65521
	}
	return binary.BigEndian.AppendUint32(out, b<<16|a)
}

type reviewScript struct {
	b []byte
	p int
}

func (s *reviewScript) byte() byte {
	if s.p >= len(s.b) {
		return 0
	}
	c := s.b[s.p]
	s.p++
	return c
}

func (s *reviewScript) done() bool { return s.p >= len(s.b) }

// coord returns a small value most of the time and an extreme one
// otherwise.
func (s *reviewScript) coord() uint32 {
	c := s.byte()
	switch {
	case c < 0xe0:
		return uint32(c & 0x1f)
	case c < 0xf0:
		return 0xffffffff - uint32(c&0x0f)
	case c < 0xf8:
		return 0x7fffffff - uint32(c&0x07)
	}
	return 0x80000000 + uint32(c&0x07)
}

// pixels returns zlib data for a w×h image in the format of hd, with
// filter bytes and samples taken from the script. bad selects a deliberate
// defect.
func (s *reviewScript) pixels(hd *header, w, h int, bad byte) []byte {
	if w <= 0 || h <= 0 || w > 64 || h > 64 {
		w, h = 1, 1
	}
	_, total := passes(hd, w, h)
	if total > 60000 {
		total = 60000
	}
	raw := make([]byte, total)
	seed := s.byte()
	for i := range raw {
		raw[i] = seed*byte(i) + byte(i>>3)
	}
	// Valid filter types at the start of each row of each pass.
	ps, _ := passes(hd, w, h)
	pos := 0
	for _, p := range ps {
		for r := 0; r < p.h && pos < len(raw); r++ {
			raw[pos] = (seed + byte(r)) % 5
			pos += p.rowBytes + 1
		}
	}
	switch bad & 7 {
	case 1:
		raw = raw[:len(raw)/2] // short
	case 2:
		raw = append(raw, 1, 2, 3) // long
	case 3:
		if len(raw) > 0 {
			raw[0] = 9 // invalid filter
		}
	}
	z := reviewZlibStored(raw)
	switch bad & 7 {
	case 4:
		z = z[:len(z)-2] // truncated checksum
	case 5:
		z[len(z)-1] ^= 1 // wrong checksum
	case 6:
		z = z[:len(z)/2]
	}
	return z
}

func reviewBuildAPNG(script []byte) []byte {
	s := &reviewScript{b: script}
	hd := header{w: int(s.byte()%12) + 1, h: int(s.byte()%12) + 1}
	switch s.byte() % 6 {
	case 0:
		hd.ct, hd.depth = ctGray, []int{1, 2, 4, 8, 16}[s.byte()%5]
	case 1:
		hd.ct, hd.depth = ctRGB, []int{8, 16}[s.byte()%2]
	case 2:
		hd.ct, hd.depth = ctPalette, []int{1, 2, 4, 8}[s.byte()%4]
	case 3:
		hd.ct, hd.depth = ctGrayAlpha, []int{8, 16}[s.byte()%2]
	default:
		hd.ct, hd.depth = ctRGBA, []int{8, 16}[s.byte()%2]
	}
	hd.interlace = s.byte()&1 == 1
	out := []byte(signature)
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr, uint32(hd.w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(hd.h))
	ihdr[8], ihdr[9] = byte(hd.depth), byte(hd.ct)
	if hd.interlace {
		ihdr[12] = 1
	}
	out = append(out, reviewChunk("IHDR", ihdr)...)
	if hd.ct == ctPalette {
		n := int(s.byte()%8) + 1
		plte := make([]byte, 3*n)
		for i := range plte {
			plte[i] = byte(i * 37)
		}
		out = append(out, reviewChunk("PLTE", plte)...)
	}
	seq := uint32(0)
	fw, fh := hd.w, hd.h // size of the frame the next fdAT belongs to
	for ops := 0; !s.done() && ops < 64; ops++ {
		op := s.byte()
		switch op % 10 {
		case 0: // acTL
			b := make([]byte, 8)
			binary.BigEndian.PutUint32(b, uint32(s.byte()))
			binary.BigEndian.PutUint32(b[4:], uint32(s.byte()))
			if op&0x80 != 0 {
				binary.BigEndian.PutUint32(b, 0xffffffff-uint32(s.byte()))
			}
			out = append(out, reviewChunk("acTL", b)...)
		case 1, 2, 3: // fcTL
			b := make([]byte, 26)
			if op&0x40 != 0 {
				seq += uint32(s.byte() % 3) // sequence error
			}
			binary.BigEndian.PutUint32(b, seq)
			seq++
			w, h, x, y := s.coord(), s.coord(), s.coord(), s.coord()
			if op&0x80 == 0 { // usually a rectangle inside the canvas
				x %= uint32(hd.w)
				y %= uint32(hd.h)
				w = w%(uint32(hd.w)-x) + 1
				h = h%(uint32(hd.h)-y) + 1
			}
			binary.BigEndian.PutUint32(b[4:], w)
			binary.BigEndian.PutUint32(b[8:], h)
			binary.BigEndian.PutUint32(b[12:], x)
			binary.BigEndian.PutUint32(b[16:], y)
			binary.BigEndian.PutUint16(b[20:], uint16(s.byte()))
			binary.BigEndian.PutUint16(b[22:], uint16(s.byte()))
			db := s.byte()
			b[24], b[25] = db%4, db>>4%3
			if op&0x20 != 0 {
				b = b[:25] // wrong length
			}
			out = append(out, reviewChunk("fcTL", b)...)
			fw, fh = int(int32(w)), int(int32(h))
		case 4, 5: // IDAT
			out = append(out, reviewChunk("IDAT", s.pixels(&hd, hd.w, hd.h, op>>4))...)
		case 6, 7: // fdAT
			if op&0x40 != 0 {
				seq += uint32(s.byte() % 3)
			}
			b := binary.BigEndian.AppendUint32(nil, seq)
			seq++
			b = append(b, s.pixels(&hd, fw, fh, op>>4)...)
			if op>>4 == 7 {
				b = b[:int(s.byte())%5] // shorter than its sequence number
			}
			out = append(out, reviewChunk("fdAT", b)...)
		case 8: // tRNS / ancillary noise
			n := int(s.byte() % 8)
			out = append(out, reviewChunk([]string{"tRNS", "gAMA", "eXIf", "tEXt"}[op>>4%4], make([]byte, n))...)
		case 9:
			out = append(out, reviewChunk("IEND", nil)...)
		}
	}
	if cut := int(s.byte()); cut&1 == 1 && cut < len(out) {
		out = out[:len(out)-cut/2]
	}
	return out
}

func reviewCheckAnim(t *testing.T, a *common.Animation, l common.Limits) {
	t.Helper()
	if len(a.Frames) == 0 || len(a.Frames) != len(a.Delays) || len(a.Frames) > l.MaxFrames {
		t.Fatalf("%d frames, %d delays (max %d)", len(a.Frames), len(a.Delays), l.MaxFrames)
	}
	if int64(len(a.Frames))*int64(a.Width)*int64(a.Height) > l.MaxTotalFramePixels {
		t.Fatalf("%d frames of %dx%d exceed the pixel budget", len(a.Frames), a.Width, a.Height)
	}
	for i, f := range a.Frames {
		if f.Rect != image.Rect(0, 0, a.Width, a.Height) || len(f.Pix) != 4*a.Width*a.Height {
			t.Fatalf("frame %d: %v for canvas %dx%d", i, f.Rect, a.Width, a.Height)
		}
		for j := 0; j+3 < len(f.Pix); j += 4 {
			if al := f.Pix[j+3]; f.Pix[j] > al || f.Pix[j+1] > al || f.Pix[j+2] > al {
				t.Fatalf("frame %d: pixel %v not premultiplied", i, f.Pix[j:j+4])
			}
		}
		if a.Delays[i] < 0 {
			t.Fatalf("frame %d: negative delay", i)
		}
	}
}

// Seed scripts for FuzzAPNGSequence (see reviewBuildAPNG for the encoding).
var reviewAPNGSeeds = [][]byte{
	// 6x5 RGBA8: acTL(3), fcTL(full), IDAT, fcTL(3x3+1+1, over, dispose
	// previous), fdAT, fcTL(4x4, over), fdAT, IEND.
	{5, 4, 4, 0, 0, 0, 3, 0, 1, 5, 4, 0, 0, 5, 10, 0x00, 4, 9, 1, 2, 2, 1, 1, 5, 10, 0x12, 6, 7, 1, 3, 3, 0, 0, 1, 2, 0x10, 6, 3, 9},
	// 9x9 RGBA16 interlaced with a hidden default image: acTL(2), IDAT,
	// fcTL(full), fdAT, fcTL(4x4+2+2), fdAT, IEND.
	{8, 8, 4, 1, 1, 0, 2, 0, 4, 9, 1, 8, 8, 0, 0, 1, 1, 0, 6, 5, 1, 3, 3, 2, 2, 1, 1, 0x12, 6, 1, 9},
	// 4x4 palette: acTL, fcTL(full), IDAT, fcTL far outside the canvas,
	// fcTL with a sequence gap, fdAT with a sequence gap, IEND, truncation.
	{3, 3, 2, 3, 0, 4, 0, 2, 1, 1, 3, 3, 0, 0, 1, 1, 0, 4, 9, 0x83, 0xff, 0xe3, 0xf9, 0x01, 1, 1, 0, 0x47, 1, 2, 2, 1, 1, 3, 3, 0x10, 0x4c, 1, 7, 9, 33},
}

func FuzzAPNGSequence(f *testing.F) {
	for _, s := range reviewAPNGSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, script []byte) {
		fuzzcheck.Run(t, func() {
			if len(script) > 512 {
				return
			}
			data := reviewBuildAPNG(script)
			o := common.Options{Limits: common.Limits{MaxPixels: 1 << 16, MaxWidth: 1024, MaxHeight: 1024, MaxFrames: 12, MaxTotalFramePixels: 1500}}.Norm()
			cfg, cerr := DecodeConfig(data, o)
			m, err := Decode(data, o)
			if err == nil && m == nil {
				t.Fatal("nil image without error")
			}
			if m != nil && (cerr != nil || m.Bounds() != image.Rect(0, 0, cfg.Width, cfg.Height)) {
				t.Fatalf("image %v vs config %dx%d (%v)", m.Bounds(), cfg.Width, cfg.Height, cerr)
			}
			a, aerr := DecodeAll(data, o)
			if aerr == nil && a == nil {
				t.Fatal("nil animation without error")
			}
			if a != nil {
				reviewCheckAnim(t, a, o.Limits)
				if cerr != nil || a.Width != cfg.Width || a.Height != cfg.Height {
					t.Fatalf("animation %dx%d vs config %dx%d (%v)", a.Width, a.Height, cfg.Width, cfg.Height, cerr)
				}
			}
			Orientation(data)
		}, script)
	})
}

// TestReviewAPNGBuilder makes sure the script builder reaches the
// animation code (otherwise FuzzAPNGSequence would fuzz nothing).
func TestReviewAPNGBuilder(t *testing.T) {
	want := []int{3, 2, 1}
	for i, script := range reviewAPNGSeeds {
		data := reviewBuildAPNG(script)
		f := scan(data, &common.Options{}, false)
		a, err := DecodeAll(data, common.Options{}.Norm())
		if a == nil {
			t.Fatalf("seed %d: no animation: %v (scan: acTL=%v frames=%d err=%v)", i, err, f.hasACTL, len(f.frames), f.err)
		}
		t.Logf("seed %d: %d bytes, acTL=%v frames=%d, fcTL kept=%d, decoded frames=%d, err=%v", i, len(data), f.hasACTL, f.numFrames, len(f.frames), len(a.Frames), err)
		if len(a.Frames) != want[i] {
			t.Errorf("seed %d decodes to %d frame(s), want %d", i, len(a.Frames), want[i])
		}
	}
}
