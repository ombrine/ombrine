package png

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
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

const testdata = "../../testdata/png"

func opts() common.Options { return common.Options{}.Norm() }

// sameImage compares two images pixel-by-pixel via their 16-bit
// premultiplied RGBA values.
func sameImage(t *testing.T, name string, got, want image.Image) {
	t.Helper()
	gb, wb := got.Bounds(), want.Bounds()
	if gb.Dx() != wb.Dx() || gb.Dy() != wb.Dy() {
		t.Fatalf("%s: bounds %v, want %v", name, gb, wb)
	}
	for y := 0; y < gb.Dy(); y++ {
		for x := 0; x < gb.Dx(); x++ {
			r1, g1, b1, a1 := got.At(gb.Min.X+x, gb.Min.Y+y).RGBA()
			r2, g2, b2, a2 := want.At(wb.Min.X+x, wb.Min.Y+y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				t.Fatalf("%s: pixel (%d,%d) = %04x %04x %04x %04x, want %04x %04x %04x %04x",
					name, x, y, r1, g1, b1, a1, r2, g2, b2, a2)
			}
		}
	}
}

func TestPNGSuite(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(testdata, "pngsuite", "*.png"))
	more, _ := filepath.Glob(filepath.Join(testdata, "*.png"))
	files = append(files, more...)
	if len(files) < 20 {
		t.Fatalf("missing testdata: %d files", len(files))
	}
	for _, fn := range files {
		data, err := os.ReadFile(fn)
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Base(fn)
		want, werr := stdpng.Decode(bytes.NewReader(data))
		got, gerr := Decode(data, opts())
		if strings.HasPrefix(base, "invalid-") {
			continue // see TestInvalidFiles
		}
		if werr != nil {
			t.Fatalf("%s: stdlib: %v", base, werr)
		}
		if gerr != nil {
			t.Fatalf("%s: %v", base, gerr)
		}
		sameImage(t, base, got, want)
		cfg, err := DecodeConfig(data, opts())
		if err != nil {
			t.Fatalf("%s: config: %v", base, err)
		}
		if cfg.Width != got.Bounds().Dx() || cfg.Height != got.Bounds().Dy() {
			t.Fatalf("%s: config size mismatch", base)
		}
		if _, ok := got.(*image.Paletted); !ok {
			if cfg.ColorModel != got.ColorModel() {
				t.Errorf("%s: config model %T vs image model %T", base, cfg.ColorModel, got.ColorModel())
			}
		}
	}
}

func randImage(r *rand.Rand, kind string, w, h int) image.Image {
	rect := image.Rect(0, 0, w, h)
	fill := func(pix []byte) {
		// mix of noise and smooth gradients so that all filters get used
		for i := range pix {
			if r.Intn(4) == 0 {
				pix[i] = byte(r.Intn(256))
			} else {
				pix[i] = byte(i / 3)
			}
		}
	}
	switch kind {
	case "gray":
		m := image.NewGray(rect)
		fill(m.Pix)
		return m
	case "gray16":
		m := image.NewGray16(rect)
		fill(m.Pix)
		return m
	case "rgba":
		m := image.NewRGBA(rect)
		fill(m.Pix)
		for i := 3; i < len(m.Pix); i += 4 {
			m.Pix[i] = 255
		}
		return m
	case "nrgba":
		m := image.NewNRGBA(rect)
		fill(m.Pix)
		return m
	case "rgba64":
		m := image.NewRGBA64(rect)
		fill(m.Pix)
		for i := 6; i < len(m.Pix); i += 8 {
			m.Pix[i], m.Pix[i+1] = 255, 255
		}
		return m
	case "nrgba64":
		m := image.NewNRGBA64(rect)
		fill(m.Pix)
		return m
	default: // paletted with n colors
		var n int
		fmt.Sscanf(kind, "pal%d", &n)
		pal := make(color.Palette, n)
		for i := range pal {
			a := uint8(255)
			if i%3 == 1 {
				a = uint8(r.Intn(256))
			}
			pal[i] = color.NRGBA{uint8(r.Intn(256)), uint8(r.Intn(256)), uint8(r.Intn(256)), a}
		}
		m := image.NewPaletted(rect, pal)
		for i := range m.Pix {
			m.Pix[i] = uint8(r.Intn(n))
		}
		return m
	}
}

func TestRoundTripStdlibEncoder(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	kinds := []string{"gray", "gray16", "rgba", "nrgba", "rgba64", "nrgba64", "pal2", "pal4", "pal16", "pal200", "pal256"}
	sizes := [][2]int{{1, 1}, {1, 7}, {7, 1}, {3, 3}, {8, 8}, {9, 13}, {31, 17}, {64, 64}, {127, 5}, {300, 200}}
	levels := []stdpng.CompressionLevel{stdpng.DefaultCompression, stdpng.NoCompression, stdpng.BestSpeed, stdpng.BestCompression}
	for _, k := range kinds {
		for si, s := range sizes {
			src := randImage(r, k, s[0], s[1])
			var buf bytes.Buffer
			enc := stdpng.Encoder{CompressionLevel: levels[si%len(levels)]}
			if err := enc.Encode(&buf, src); err != nil {
				t.Fatal(err)
			}
			name := fmt.Sprintf("%s-%dx%d", k, s[0], s[1])
			got, err := Decode(buf.Bytes(), opts())
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			sameImage(t, name, got, src)
		}
	}
}

// ---- hand-crafted PNG writer for features the stdlib encoder lacks ----

type chunkWriter struct{ buf bytes.Buffer }

func (c *chunkWriter) chunk(typ string, data []byte) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(len(data)))
	c.buf.Write(b[:])
	c.buf.WriteString(typ)
	c.buf.Write(data)
	crc := crc32.Update(crc32.ChecksumIEEE([]byte(typ)), crc32.IEEETable, data)
	binary.BigEndian.PutUint32(b[:], crc)
	c.buf.Write(b[:])
}

func ihdr(w, h, depth, ct int, interlace bool) []byte {
	b := make([]byte, 13)
	binary.BigEndian.PutUint32(b, uint32(w))
	binary.BigEndian.PutUint32(b[4:], uint32(h))
	b[8], b[9] = byte(depth), byte(ct)
	if interlace {
		b[12] = 1
	}
	return b
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := abs(p-int(a)), abs(p-int(b)), abs(p-int(c))
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

// filterRow applies filter ft to row (given previous raw row) and returns
// the filtered bytes.
func filterRow(ft byte, row, prev []byte, bpp int) []byte {
	out := make([]byte, len(row))
	for i := range row {
		var a, b, c byte
		if i >= bpp {
			a = row[i-bpp]
			c = prev[i-bpp]
		}
		b = prev[i]
		switch ft {
		case 0:
			out[i] = row[i]
		case 1:
			out[i] = row[i] - a
		case 2:
			out[i] = row[i] - b
		case 3:
			out[i] = row[i] - byte((int(a)+int(b))/2)
		case 4:
			out[i] = row[i] - paeth(a, b, c)
		}
	}
	return out
}

type craft struct {
	w, h, depth, ct int
	interlace       bool
	plte            []byte
	trns            []byte
	extra           func(c *chunkWriter) // chunks before IDAT
}

// build produces a PNG with random raw samples and random filters.
func (cr craft) build(r *rand.Rand) []byte {
	hd := header{w: cr.w, h: cr.h, depth: cr.depth, ct: cr.ct, interlace: cr.interlace}
	ps, _ := passes(&hd, cr.w, cr.h)
	bpp := (hd.bitsPerPixel() + 7) / 8
	var raw bytes.Buffer
	npal := len(cr.plte) / 3
	for _, p := range ps {
		prev := make([]byte, p.rowBytes)
		for y := 0; y < p.h; y++ {
			row := make([]byte, p.rowBytes)
			for i := range row {
				row[i] = byte(r.Intn(256))
				if r.Intn(3) > 0 && i > 0 {
					row[i] = row[i-1] + byte(r.Intn(3))
				}
			}
			if cr.ct == ctPalette {
				// keep indices within the palette
				for i := 0; i < p.w; i++ {
					v := r.Intn(npal)
					bit := i * cr.depth
					shift := 8 - cr.depth - bit%8
					row[bit/8] &^= byte((1<<cr.depth - 1) << shift)
					row[bit/8] |= byte(v << shift)
				}
			}
			ft := byte(r.Intn(5))
			raw.WriteByte(ft)
			raw.Write(filterRow(ft, row, prev, bpp))
			prev = row
		}
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(raw.Bytes())
	zw.Close()
	var c chunkWriter
	c.buf.WriteString(signature)
	c.chunk("IHDR", ihdr(cr.w, cr.h, cr.depth, cr.ct, cr.interlace))
	c.chunk("gAMA", []byte{0, 0, 0xb1, 0x8f})
	c.chunk("sRGB", []byte{0})
	if cr.plte != nil {
		c.chunk("PLTE", cr.plte)
	}
	if cr.trns != nil {
		c.chunk("tRNS", cr.trns)
	}
	if cr.extra != nil {
		cr.extra(&c)
	}
	// split IDAT into several chunks
	zb := z.Bytes()
	for len(zb) > 0 {
		n := 1 + r.Intn(len(zb))
		c.chunk("IDAT", zb[:n])
		zb = zb[n:]
	}
	c.chunk("tEXt", []byte("Comment\x00hello"))
	c.chunk("IEND", nil)
	return c.buf.Bytes()
}

func TestHandcrafted(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	pal := make([]byte, 3*256)
	r.Read(pal)
	type combo struct{ ct, depth int }
	combos := []combo{{0, 1}, {0, 2}, {0, 4}, {0, 8}, {0, 16}, {2, 8}, {2, 16}, {3, 1}, {3, 2}, {3, 4}, {3, 8}, {4, 8}, {4, 16}, {6, 8}, {6, 16}}
	sizes := [][2]int{{1, 1}, {2, 3}, {5, 5}, {8, 8}, {9, 9}, {17, 3}, {3, 17}, {33, 31}, {100, 61}}
	n := 0
	for _, cb := range combos {
		for _, s := range sizes {
			for _, il := range []bool{false, true} {
				for _, withTRNS := range []bool{false, true} {
					cr := craft{w: s[0], h: s[1], depth: cb.depth, ct: cb.ct, interlace: il}
					if cb.ct == ctPalette {
						np := 1 << cb.depth
						if np > 256 {
							np = 256
						}
						cr.plte = pal[:3*np]
						if withTRNS {
							cr.trns = pal[:np/2+1]
						}
					} else if withTRNS {
						switch cb.ct {
						case ctGray:
							v := r.Intn(1 << cb.depth)
							cr.trns = []byte{byte(v >> 8), byte(v)}
						case ctRGB:
							cr.trns = make([]byte, 6)
							for i := range cr.trns {
								if cb.depth == 8 && i%2 == 0 {
									continue
								}
								cr.trns[i] = byte(r.Intn(256))
							}
						default:
							continue
						}
					}
					data := cr.build(r)
					name := fmt.Sprintf("ct%d-d%d-%dx%d-il%v-trns%v", cb.ct, cb.depth, s[0], s[1], il, withTRNS)
					want, err := stdpng.Decode(bytes.NewReader(data))
					if err != nil {
						t.Fatalf("%s: stdlib: %v", name, err)
					}
					got, err := Decode(data, opts())
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					sameImage(t, name, got, want)
					cfg, err := DecodeConfig(data, opts())
					if err != nil || cfg.Width != s[0] || cfg.Height != s[1] {
						t.Fatalf("%s: config %v %v", name, cfg, err)
					}
					n++
				}
			}
		}
	}
	t.Logf("%d handcrafted images", n)
}

func TestPaletteOutOfRange(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	cr := craft{w: 16, h: 4, depth: 8, ct: ctPalette, plte: []byte{255, 0, 0, 0, 255, 0}}
	data := cr.build(r)
	// Re-build with raw indices up to 255 by crafting a 2-entry palette
	// over 8-bit random data.
	cr2 := craft{w: 16, h: 4, depth: 8, ct: ctGray}
	g := cr2.build(r)
	// Swap IHDR color type to palette and insert PLTE: easiest is to
	// decode the gray image and re-encode the pixels as palette indices.
	gm, err := Decode(g, opts())
	if err != nil {
		t.Fatal(err)
	}
	_ = data
	var raw bytes.Buffer
	gr := gm.(*image.Gray)
	for y := 0; y < 4; y++ {
		raw.WriteByte(0)
		raw.Write(gr.Pix[y*gr.Stride : y*gr.Stride+16])
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(raw.Bytes())
	zw.Close()
	var c chunkWriter
	c.buf.WriteString(signature)
	c.chunk("IHDR", ihdr(16, 4, 8, ctPalette, false))
	c.chunk("PLTE", []byte{255, 0, 0, 0, 255, 0})
	c.chunk("IDAT", z.Bytes())
	c.chunk("IEND", nil)
	m, err := Decode(c.buf.Bytes(), opts())
	if err != nil {
		t.Fatal(err)
	}
	p := m.(*image.Paletted)
	for i, v := range p.Pix {
		if int(v) >= len(p.Palette) {
			t.Fatalf("pixel %d index %d outside palette %d", i, v, len(p.Palette))
		}
		if v >= 2 {
			if c := p.Palette[v].(color.NRGBA); c != (color.NRGBA{0, 0, 0, 255}) {
				t.Fatalf("out-of-range index should be opaque black, got %v", c)
			}
		}
	}
}

func TestTruncation(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	for _, il := range []bool{false, true} {
		cr := craft{w: 64, h: 48, depth: 8, ct: ctRGBA, interlace: il}
		data := cr.build(r)
		full, err := Decode(data, opts())
		if err != nil {
			t.Fatal(err)
		}
		partials := 0
		for cut := 0; cut < len(data); cut++ {
			m, err := Decode(data[:cut], opts())
			if err == nil {
				// Cutting only the zlib trailer / trailing chunks is fine
				// as long as the image is complete.
				sameImage(t, fmt.Sprintf("cut %d", cut), m, full)
				continue
			}
			if m != nil {
				if !errors.Is(err, common.ErrTruncated) {
					t.Fatalf("cut %d: partial image with non-truncation error %v", cut, err)
				}
				partials++
				// Decoded prefix rows must match (non-interlaced).
				if !il {
					fm, pm := full.(*image.NRGBA), m.(*image.NRGBA)
					if pm.Rect != fm.Rect {
						t.Fatalf("cut %d: bounds %v", cut, pm.Rect)
					}
					if !bytes.Equal(pm.Pix[:fm.Stride], fm.Pix[:fm.Stride]) {
						t.Fatalf("cut %d: first row differs", cut)
					}
				}
			} else if !errors.Is(err, common.ErrTruncated) && !errors.Is(err, common.ErrFormat) {
				t.Fatalf("cut %d: unexpected error %v", cut, err)
			}
			DecodeConfig(data[:cut], opts())
			DecodeAll(data[:cut], opts())
		}
		if partials == 0 {
			t.Fatal("no partial images produced")
		}
	}
}

func TestCRC(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	cr := craft{w: 8, h: 8, depth: 8, ct: ctRGB}
	data := cr.build(r)
	// Find the gAMA chunk (ancillary) and corrupt its CRC.
	i := bytes.Index(data, []byte("gAMA"))
	bad := append([]byte(nil), data...)
	bad[i+4+4] ^= 0xff // CRC follows 4 bytes of data
	if _, err := Decode(bad, opts()); err != nil {
		t.Fatalf("lenient: %v", err)
	}
	strict := opts()
	strict.StrictCRC = true
	if _, err := Decode(bad, strict); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("strict: %v", err)
	}
	// Corrupt IHDR CRC: always an error.
	bad2 := append([]byte(nil), data...)
	bad2[8+8+13] ^= 1
	if _, err := Decode(bad2, opts()); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("critical: %v", err)
	}
}

func TestLimits(t *testing.T) {
	var c chunkWriter
	c.buf.WriteString(signature)
	c.chunk("IHDR", ihdr(100000, 100000, 8, ctRGBA, false))
	c.chunk("IDAT", []byte{0x78, 0x9c, 0x03, 0x00})
	c.chunk("IEND", nil)
	if _, err := Decode(c.buf.Bytes(), opts()); !errors.Is(err, common.ErrLimit) {
		t.Fatalf("want limit error, got %v", err)
	}
	if _, err := DecodeConfig(c.buf.Bytes(), opts()); !errors.Is(err, common.ErrLimit) {
		t.Fatalf("config: want limit error, got %v", err)
	}
	// A tiny file claiming a large-but-allowed size must not allocate the
	// full image: there is no image data, so it fails before allocation.
	var c2 chunkWriter
	c2.buf.WriteString(signature)
	c2.chunk("IHDR", ihdr(8000, 8000, 8, ctRGBA, false))
	c2.chunk("IDAT", []byte{0x78, 0x9c, 0x03, 0x00})
	c2.chunk("IEND", nil)
	allocs := testing.AllocsPerRun(1, func() { Decode(c2.buf.Bytes(), opts()) })
	_ = allocs
	m, err := Decode(c2.buf.Bytes(), opts())
	if m != nil || err == nil {
		t.Fatalf("expected no image, got %v %v", m != nil, err)
	}
}

func readRef(t *testing.T, fn string) image.Image {
	f, err := os.ReadFile(fn)
	if err != nil {
		t.Fatal(err)
	}
	m, err := stdpng.Decode(bytes.NewReader(f))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// closeEnough compares a premultiplied canvas with a non-premultiplied
// reference, allowing small rounding differences in translucent pixels.
func closeEnough(t *testing.T, name string, got *image.RGBA, want image.Image) {
	t.Helper()
	if got.Rect.Dx() != want.Bounds().Dx() || got.Rect.Dy() != want.Bounds().Dy() {
		t.Fatalf("%s: size %v vs %v", name, got.Rect, want.Bounds())
	}
	for y := 0; y < got.Rect.Dy(); y++ {
		for x := 0; x < got.Rect.Dx(); x++ {
			r1, g1, b1, a1 := got.At(x, y).RGBA()
			r2, g2, b2, a2 := want.At(x, y).RGBA()
			d := func(a, b uint32) uint32 {
				if a > b {
					return (a - b) >> 8
				}
				return (b - a) >> 8
			}
			if d(r1, r2) > 3 || d(g1, g2) > 3 || d(b1, b2) > 3 || d(a1, a2) > 3 {
				t.Fatalf("%s: pixel (%d,%d) = %v,%v,%v,%v want %v,%v,%v,%v", name, x, y, r1>>8, g1>>8, b1>>8, a1>>8, r2>>8, g2>>8, b2>>8, a2>>8)
			}
		}
	}
}

func TestAPNG(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(testdata, "apng", "*.png"))
	n := 0
	for _, fn := range files {
		if strings.HasSuffix(fn, ".ref.png") {
			continue
		}
		data, _ := os.ReadFile(fn)
		base := strings.TrimSuffix(filepath.Base(fn), ".png")
		anim, err := DecodeAll(data, opts())
		if err != nil {
			t.Fatalf("%s: %v", base, err)
		}
		refs, _ := filepath.Glob(filepath.Join(testdata, "apng", base+".f*.ref.png"))
		skip := 0
		if base == "anim_hidden_default" {
			// Pillow reports the hidden default image as frame 0;
			// browsers (and we) do not show it as part of the animation.
			skip = 1
		}
		if len(refs)-skip != len(anim.Frames) {
			t.Fatalf("%s: %d frames, want %d", base, len(anim.Frames), len(refs))
		}
		for i := range anim.Frames {
			ref := readRef(t, filepath.Join(testdata, "apng", fmt.Sprintf("%s.f%d.ref.png", base, i+skip)))
			closeEnough(t, fmt.Sprintf("%s frame %d", base, i), anim.Frames[i], ref)
			if anim.Delays[i] <= 0 {
				t.Errorf("%s frame %d: delay %v", base, i, anim.Delays[i])
			}
		}
		if base == "anim_rgb" && anim.LoopCount != 3 {
			t.Errorf("%s: loop count %d", base, anim.LoopCount)
		}
		// Decode returns the default image.
		m, err := Decode(data, opts())
		if err != nil || m == nil {
			t.Fatalf("%s: Decode: %v", base, err)
		}
		n++
	}
	if n < 5 {
		t.Fatalf("only %d APNG test files", n)
	}
	// Truncated APNG: frames so far + ErrTruncated.
	data, _ := os.ReadFile(filepath.Join(testdata, "apng", "anim_mixed.png"))
	fullAnim, _ := DecodeAll(data, opts())
	for cut := 100; cut < len(data); cut += 13 {
		anim, err := DecodeAll(data[:cut], opts())
		if err == nil && len(anim.Frames) != len(fullAnim.Frames) {
			t.Fatalf("cut %d: no error", cut)
		}
		if anim != nil && len(anim.Frames) == 0 {
			t.Fatalf("cut %d: empty animation", cut)
		}
	}
	// Frame budget.
	l := opts()
	l.Limits.MaxFrames = 2
	anim, err := DecodeAll(data, l)
	if !errors.Is(err, common.ErrLimit) || anim == nil || len(anim.Frames) != 2 {
		t.Fatalf("frame limit: %v", err)
	}
}

func TestOrientation(t *testing.T) {
	r := rand.New(rand.NewSource(6))
	exif := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	cr := craft{w: 4, h: 4, depth: 8, ct: ctGray, extra: func(c *chunkWriter) { c.chunk("eXIf", exif) }}
	data := cr.build(r)
	if o := Orientation(data); o != 6 {
		t.Fatalf("orientation %d", o)
	}
	cr.extra = nil
	if o := Orientation(cr.build(r)); o != 1 {
		t.Fatalf("orientation %d", o)
	}
}

func fuzzOpts() common.Options {
	o := common.Options{Limits: common.Limits{MaxPixels: 1 << 22, MaxWidth: 4096, MaxHeight: 4096, MaxFrames: 50, MaxTotalFramePixels: 1 << 23}}
	return o.Norm()
}

func FuzzPNG(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join(testdata, "*", "*.png"))
	more, _ := filepath.Glob(filepath.Join(testdata, "*.png"))
	files = append(files, more...)
	for _, fn := range files {
		if strings.HasSuffix(fn, ".ref.png") {
			continue
		}
		if d, err := os.ReadFile(fn); err == nil && len(d) < 20000 {
			f.Add(d)
		}
	}
	r := rand.New(rand.NewSource(7))
	f.Add(craft{w: 9, h: 7, depth: 2, ct: ctGray, interlace: true}.build(r))
	f.Add(craft{w: 9, h: 7, depth: 16, ct: ctRGBA, interlace: true}.build(r))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			fuzzOne(t, data)
			// Most mutations break chunk CRCs; also try with CRCs repaired so
			// that the fuzzer reaches the image decoding paths.
			fuzzOne(t, fixCRCs(data))
		}, data)
	})
}

// fixCRCs returns a copy of data with every complete chunk's CRC
// recomputed.
func fixCRCs(data []byte) []byte {
	d := append([]byte(nil), data...)
	p := 8
	for p+12 <= len(d) {
		n := int(binary.BigEndian.Uint32(d[p:]))
		if n < 0 || n > len(d)-p-12 {
			break
		}
		crc := crc32.ChecksumIEEE(d[p+4 : p+8+n])
		binary.BigEndian.PutUint32(d[p+8+n:], crc)
		p += 12 + n
	}
	return d
}

func fuzzOne(t *testing.T, data []byte) {
	{
		o := fuzzOpts()
		cfg, cerr := DecodeConfig(data, o)
		m, err := Decode(data, o)
		if m != nil && cerr == nil {
			if m.Bounds().Dx() != cfg.Width || m.Bounds().Dy() != cfg.Height {
				t.Fatalf("config %dx%d vs image %v", cfg.Width, cfg.Height, m.Bounds())
			}
		}
		if err == nil && m == nil {
			t.Fatal("nil image without error")
		}
		a, _ := DecodeAll(data, o)
		if a != nil {
			for _, fr := range a.Frames {
				if fr.Rect.Dx() != a.Width || fr.Rect.Dy() != a.Height {
					t.Fatal("frame size mismatch")
				}
			}
			if len(a.Frames) != len(a.Delays) {
				t.Fatal("delays mismatch")
			}
		}
		Orientation(data)
	}
}

func benchImage(b *testing.B, interlace bool) []byte {
	m := image.NewNRGBA(image.Rect(0, 0, 2000, 2000))
	r := rand.New(rand.NewSource(8))
	for y := 0; y < 2000; y++ {
		for x := 0; x < 2000; x++ {
			i := m.PixOffset(x, y)
			m.Pix[i] = byte(x)
			m.Pix[i+1] = byte(y)
			m.Pix[i+2] = byte(x+y) ^ byte(r.Intn(8))
			m.Pix[i+3] = 255 - byte(r.Intn(4))
		}
	}
	var buf bytes.Buffer
	if err := stdpng.Encode(&buf, m); err != nil {
		b.Fatal(err)
	}
	return buf.Bytes()
}

func BenchmarkDecode2000(b *testing.B) {
	data := benchImage(b, false)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(data, opts()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStdlibDecode2000(b *testing.B) {
	data := benchImage(b, false)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := stdpng.Decode(bytes.NewReader(data)); err != nil {
			b.Fatal(err)
		}
	}
}

func zl(b []byte) []byte {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(b)
	zw.Close()
	return z.Bytes()
}

func fctl(seq, w, h, x, y, dispose, blend int) []byte {
	b := make([]byte, 26)
	binary.BigEndian.PutUint32(b, uint32(seq))
	binary.BigEndian.PutUint32(b[4:], uint32(w))
	binary.BigEndian.PutUint32(b[8:], uint32(h))
	binary.BigEndian.PutUint32(b[12:], uint32(x))
	binary.BigEndian.PutUint32(b[16:], uint32(y))
	binary.BigEndian.PutUint16(b[20:], 1)
	binary.BigEndian.PutUint16(b[22:], 10)
	b[24], b[25] = byte(dispose), byte(blend)
	return b
}

func TestAPNGCompose(t *testing.T) {
	var c chunkWriter
	c.buf.WriteString(signature)
	c.chunk("IHDR", ihdr(2, 1, 8, ctRGBA, false))
	c.chunk("acTL", []byte{0, 0, 0, 3, 0, 0, 0, 0})
	c.chunk("fcTL", fctl(0, 2, 1, 0, 0, 0, 0))
	c.chunk("IDAT", zl([]byte{0, 255, 0, 0, 200, 0, 0, 255, 255}))
	c.chunk("fcTL", fctl(1, 1, 1, 0, 0, 2, 1)) // over, dispose previous
	c.chunk("fdAT", append([]byte{0, 0, 0, 2}, zl([]byte{0, 255, 0, 0, 200})...))
	c.chunk("fcTL", fctl(3, 1, 1, 1, 0, 0, 0)) // source onto pixel 1
	c.chunk("fdAT", append([]byte{0, 0, 0, 4}, zl([]byte{0, 0, 255, 0, 0})...))
	c.chunk("IEND", nil)
	anim, err := DecodeAll(c.buf.Bytes(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if len(anim.Frames) != 3 || anim.LoopCount != 0 || anim.Delays[0].Milliseconds() != 100 {
		t.Fatalf("frames=%d loop=%d delay=%v", len(anim.Frames), anim.LoopCount, anim.Delays[0])
	}
	px := func(f, x int) [4]uint8 {
		p := anim.Frames[f].Pix[4*x:]
		return [4]uint8{p[0], p[1], p[2], p[3]}
	}
	if got := px(0, 0); got != [4]uint8{200, 0, 0, 200} {
		t.Errorf("frame0 px0 %v", got)
	}
	if got := px(1, 0); got != [4]uint8{243, 0, 0, 243} {
		t.Errorf("frame1 px0 %v (proper over operator)", got)
	}
	// frame 1 disposed to previous: pixel 0 back to frame-0 value.
	if got := px(2, 0); got != [4]uint8{200, 0, 0, 200} {
		t.Errorf("frame2 px0 %v (dispose previous)", got)
	}
	if got := px(2, 1); got != [4]uint8{0, 0, 0, 0} {
		t.Errorf("frame2 px1 %v (blend source)", got)
	}
}

func TestInterlacedProgressiveFill(t *testing.T) {
	r := rand.New(rand.NewSource(9))
	cr := craft{w: 40, h: 40, depth: 8, ct: ctRGB, interlace: true}
	data := cr.build(r)
	full, _ := Decode(data, opts())
	filled := 0
	for cut := len(data) / 4; cut < len(data)-30; cut += 50 {
		m, err := Decode(data[:cut], opts())
		if m == nil || !errors.Is(err, common.ErrTruncated) {
			continue
		}
		rgba := m.(*image.RGBA)
		ok := true
		for i := 3; i < len(rgba.Pix); i += 4 {
			if rgba.Pix[i] != 255 {
				ok = false
				break
			}
		}
		if ok {
			filled++
			// Pass-1 pixels are exact.
			if rgba.RGBAAt(8, 8) != full.(*image.RGBA).RGBAAt(8, 8) {
				t.Fatalf("cut %d: grid pixel differs", cut)
			}
		}
	}
	if filled == 0 {
		t.Fatal("no progressively filled partial images")
	}
}
