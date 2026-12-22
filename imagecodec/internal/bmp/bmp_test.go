package bmp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	stdpng "image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

const testdata = "../../testdata/bmp"

func opts() common.Options { return common.Options{}.Norm() }

// sameNRGBA compares non-premultiplied colors; fully transparent pixels
// only need matching alpha.
func sameNRGBA(t *testing.T, name string, got, want image.Image, tol int) {
	t.Helper()
	if got.Bounds().Size() != want.Bounds().Size() {
		t.Fatalf("%s: size %v want %v", name, got.Bounds(), want.Bounds())
	}
	gb, wb := got.Bounds(), want.Bounds()
	d := func(a, b uint8) int {
		if a > b {
			return int(a - b)
		}
		return int(b - a)
	}
	for y := 0; y < gb.Dy(); y++ {
		for x := 0; x < gb.Dx(); x++ {
			g := color.NRGBAModel.Convert(got.At(gb.Min.X+x, gb.Min.Y+y)).(color.NRGBA)
			w := color.NRGBAModel.Convert(want.At(wb.Min.X+x, wb.Min.Y+y)).(color.NRGBA)
			if g.A == 0 && w.A == 0 {
				continue
			}
			if d(g.R, w.R) > tol || d(g.G, w.G) > tol || d(g.B, w.B) > tol || d(g.A, w.A) > tol {
				t.Fatalf("%s: (%d,%d) = %v want %v", name, x, y, g, w)
			}
		}
	}
}

func TestVectors(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(testdata, "*.ref.png"))
	if len(files) < 15 {
		t.Fatalf("missing vectors (%d)", len(files))
	}
	for _, ref := range files {
		fn := strings.TrimSuffix(ref, ".ref.png")
		base := filepath.Base(fn)
		data, err := os.ReadFile(fn)
		if err != nil {
			t.Fatal(err)
		}
		rd, _ := os.ReadFile(ref)
		want, err := stdpng.Decode(bytes.NewReader(rd))
		if err != nil {
			t.Fatal(err)
		}
		var got image.Image
		var cfg image.Config
		var cerr error
		if strings.HasSuffix(base, ".bmp") {
			got, err = Decode(data, opts())
			cfg, cerr = DecodeConfig(data, opts())
		} else {
			got, err = DecodeICO(data, opts())
			cfg, cerr = DecodeICOConfig(data, opts())
		}
		if err != nil {
			t.Fatalf("%s: %v", base, err)
		}
		if cerr != nil || cfg.Width != got.Bounds().Dx() || cfg.Height != got.Bounds().Dy() {
			t.Fatalf("%s: config %+v %v", base, cfg, cerr)
		}
		tol := 0
		if strings.Contains(base, "4444") || strings.Contains(base, "1555") || strings.Contains(base, "565") || strings.Contains(base, "555") {
			tol = 4 // bit replication vs. ImageMagick's scaling
		}
		if strings.Contains(base, "4444") {
			tol = 15 // ImageMagick shifts 4-bit values (0xF -> 240); we replicate (-> 255)
		}
		if strings.Contains(base, "1555") {
			// ImageMagick reads its own 1-bit alpha back as 128; the
			// file's alpha bit is set, so the pixel is opaque.
			n := image.NewNRGBA(want.Bounds())
			for y := 0; y < n.Rect.Dy(); y++ {
				for x := 0; x < n.Rect.Dx(); x++ {
					c := color.NRGBAModel.Convert(want.At(x, y)).(color.NRGBA)
					if c.A >= 128 {
						c.A = 255
					}
					n.SetNRGBA(x, y, c)
				}
			}
			want = n
		}
		sameNRGBA(t, base, got, want, tol)
	}
}

// ---- hand-built BMPs ----

type bmpSpec struct {
	w, h        int
	topDown     bool
	bpp         int
	compression int
	hdrSize     int
	masks       []uint32
	palette     [][3]byte
	pixels      []byte // raw pixel data (already in BMP row layout)
}

func (s bmpSpec) build() []byte {
	var hdr bytes.Buffer
	le := binary.LittleEndian
	hs := s.hdrSize
	if hs == 0 {
		hs = 40
	}
	h := int32(s.h)
	if s.topDown {
		h = -h
	}
	dibh := make([]byte, hs)
	le.PutUint32(dibh, uint32(hs))
	le.PutUint32(dibh[4:], uint32(s.w))
	le.PutUint32(dibh[8:], uint32(h))
	le.PutUint16(dibh[12:], 1)
	le.PutUint16(dibh[14:], uint16(s.bpp))
	le.PutUint32(dibh[16:], uint32(s.compression))
	le.PutUint32(dibh[32:], uint32(len(s.palette)))
	extra := []byte{}
	if len(s.masks) > 0 {
		if hs >= 52 {
			for i, m := range s.masks {
				le.PutUint32(dibh[40+4*i:], m)
			}
		} else {
			for _, m := range s.masks {
				extra = le.AppendUint32(extra, m)
			}
		}
	}
	var pal []byte
	for _, c := range s.palette {
		pal = append(pal, c[2], c[1], c[0], 0)
	}
	off := 14 + hs + len(extra) + len(pal)
	hdr.WriteString("BM")
	binary.Write(&hdr, le, uint32(off+len(s.pixels)))
	binary.Write(&hdr, le, uint32(0))
	binary.Write(&hdr, le, uint32(off))
	hdr.Write(dibh)
	hdr.Write(extra)
	hdr.Write(pal)
	hdr.Write(s.pixels)
	return hdr.Bytes()
}

func TestTopDownAndBitfields(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	w, h := 5, 3
	// 32-bit bitfields with alpha (ALPHABITFIELDS in a 40-byte header).
	px := make([]byte, 4*w*h)
	r.Read(px)
	for _, topDown := range []bool{false, true} {
		for _, hs := range []int{40, 56, 108, 124} {
			comp := biBitfields
			if hs == 40 {
				comp = biAlphaBitfields
			}
			s := bmpSpec{w: w, h: h, topDown: topDown, bpp: 32, compression: comp, hdrSize: hs,
				masks: []uint32{0x0000ff00, 0x00ff0000, 0xff000000, 0x000000ff}, pixels: px}
			m, err := Decode(s.build(), opts())
			if err != nil {
				t.Fatalf("hs %d: %v", hs, err)
			}
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					row := y
					if !topDown {
						row = h - 1 - y
					}
					p := px[4*(row*w+x):]
					want := color.NRGBA{p[1], p[2], p[3], p[0]}
					got := color.NRGBAModel.Convert(m.At(x, y)).(color.NRGBA)
					if got != want {
						t.Fatalf("hs %d topdown %v: (%d,%d) %v want %v", hs, topDown, x, y, got, want)
					}
				}
			}
		}
	}
	// 32-bit BI_RGB with all-zero alpha byte: opaque.
	px0 := make([]byte, 4*w*h)
	for i := range px0 {
		if i%4 != 3 {
			px0[i] = byte(r.Intn(256))
		}
	}
	m, err := Decode(bmpSpec{w: w, h: h, bpp: 32, pixels: px0}.build(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := m.At(2, 1).RGBA(); a != 0xffff {
		t.Fatalf("zero alpha not treated as opaque")
	}
}

func TestRLE(t *testing.T) {
	pal := [][3]byte{{0, 0, 0}, {255, 0, 0}, {0, 255, 0}, {0, 0, 255}}
	// 6x3 RLE8: row0: 3x idx1, absolute [2,3,2]; row1: delta(2,0) then 2x idx3;
	// then end-of-line; row 2 skipped by end of bitmap.
	data := []byte{
		3, 1, 0, 3, 2, 3, 2, 0, // abs 3 pixels + pad byte
		0, 0, // EOL
		0, 2, 2, 0, 2, 3, // delta +2,0 then run
		0, 0,
		0, 1, // EOB
	}
	s := bmpSpec{w: 6, h: 3, bpp: 8, compression: biRLE8, palette: pal, pixels: data}
	m, err := Decode(s.build(), opts())
	if err != nil {
		t.Fatal(err)
	}
	n := m.(*image.NRGBA)
	at := func(x, y int) color.NRGBA { return n.NRGBAAt(x, y) }
	red, green, blue := color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 255, 0, 255}, color.NRGBA{0, 0, 255, 255}
	// Bottom-up: row 0 is the last image row.
	checks := []struct {
		x, y int
		c    color.NRGBA
	}{{0, 2, red}, {2, 2, red}, {3, 2, green}, {4, 2, blue}, {5, 2, green}, {0, 1, color.NRGBA{}}, {2, 1, blue}, {3, 1, blue}, {4, 1, color.NRGBA{}}, {0, 0, color.NRGBA{}}}
	for _, c := range checks {
		if got := at(c.x, c.y); got != c.c {
			t.Errorf("(%d,%d) = %v want %v", c.x, c.y, got, c.c)
		}
	}
	// RLE4: 4x1: run of 4 alternating 1,2 then EOB.
	s4 := bmpSpec{w: 4, h: 1, bpp: 4, compression: biRLE4, palette: pal, pixels: []byte{4, 0x12, 0, 1}}
	m4, err := Decode(s4.build(), opts())
	if err != nil {
		t.Fatal(err)
	}
	n4 := m4.(*image.NRGBA)
	if n4.NRGBAAt(0, 0) != red || n4.NRGBAAt(1, 0) != green || n4.NRGBAAt(2, 0) != red {
		t.Errorf("rle4: %v %v %v", n4.NRGBAAt(0, 0), n4.NRGBAAt(1, 0), n4.NRGBAAt(2, 0))
	}
	// Truncated RLE: partial + ErrTruncated.
	tr := bmpSpec{w: 6, h: 3, bpp: 8, compression: biRLE8, palette: pal, pixels: data[:5]}
	mt, err := Decode(tr.build(), opts())
	if mt == nil || !errors.Is(err, common.ErrTruncated) {
		t.Fatalf("truncated rle: %v", err)
	}
}

func TestTruncation(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(testdata, "*.bmp"))
	for _, fn := range files {
		data, _ := os.ReadFile(fn)
		for cut := 0; cut < len(data); cut += 1 + len(data)/200 {
			m, err := Decode(data[:cut], opts())
			if err == nil {
				t.Fatalf("%s cut %d: no error", fn, cut)
			}
			if m != nil && !errors.Is(err, common.ErrTruncated) {
				t.Fatalf("%s cut %d: %v", fn, cut, err)
			}
			DecodeConfig(data[:cut], opts())
		}
	}
	files, _ = filepath.Glob(filepath.Join(testdata, "*.ico"))
	for _, fn := range files {
		data, _ := os.ReadFile(fn)
		for cut := 0; cut < len(data); cut += 1 + len(data)/200 {
			DecodeICO(data[:cut], opts())
			DecodeICOConfig(data[:cut], opts())
		}
	}
}

func TestLimits(t *testing.T) {
	s := bmpSpec{w: 100000, h: 100000, bpp: 24}
	if _, err := Decode(s.build(), opts()); !errors.Is(err, common.ErrLimit) {
		t.Fatalf("want limit, got %v", err)
	}
	s = bmpSpec{w: 1, h: 1, bpp: 24, hdrSize: 40}
	b := s.build()
	binary.LittleEndian.PutUint32(b[22:], 0x80000000) // height = INT32_MIN
	if _, err := Decode(b, opts()); err == nil {
		t.Fatal("INT32_MIN height accepted")
	}
}

func TestICOChoice(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(testdata, "pil_bmp.ico"))
	if err != nil {
		t.Skip()
	}
	m, err := DecodeICO(data, opts())
	if err != nil {
		t.Fatal(err)
	}
	if m.Bounds().Dx() != 48 {
		t.Fatalf("picked %v, want the 48x48 entry", m.Bounds())
	}
}

func fuzzOpts() common.Options {
	return common.Options{Limits: common.Limits{MaxPixels: 1 << 22, MaxWidth: 4096, MaxHeight: 4096}}.Norm()
}

func FuzzBMP(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join(testdata, "*"))
	for _, fn := range files {
		if strings.HasSuffix(fn, ".png") {
			continue
		}
		if d, err := os.ReadFile(fn); err == nil {
			f.Add(d)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			o := fuzzOpts()
			for _, ico := range []bool{false, true} {
				var cfg image.Config
				var cerr, err error
				var m image.Image
				if ico {
					cfg, cerr = DecodeICOConfig(data, o)
					m, err = DecodeICO(data, o)
				} else {
					cfg, cerr = DecodeConfig(data, o)
					m, err = Decode(data, o)
				}
				if err == nil && m == nil {
					t.Fatal("nil image without error")
				}
				if !ico && m != nil && cerr == nil && (cfg.Width != m.Bounds().Dx() || cfg.Height != m.Bounds().Dy()) {
					t.Fatalf("config %v vs %v", cfg, m.Bounds())
				}
			}
		}, data)
	})
}

func BenchmarkDecode24(b *testing.B) {
	w, h := 2000, 2000
	rb := (3*w + 3) &^ 3
	px := make([]byte, rb*h)
	s := bmpSpec{w: w, h: h, bpp: 24, pixels: px}
	data := s.build()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(data, opts()); err != nil {
			b.Fatal(err)
		}
	}
	_ = fmt.Sprint
}
