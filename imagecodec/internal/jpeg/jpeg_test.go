package jpeg

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	stdjpeg "image/jpeg"
	"image/png"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

const testdataDir = "../../testdata/jpeg"

func opts() common.Options { return common.Options{}.Norm() }

// compare returns PSNR (dB, capped at 99) and the max per-channel
// difference between two images over a's bounds (8-bit RGB).
func compare(a, b image.Image) (psnr float64, maxDiff int) {
	ab, bb := a.Bounds(), b.Bounds()
	var se float64
	n := 0
	for y := 0; y < ab.Dy(); y++ {
		for x := 0; x < ab.Dx(); x++ {
			r1, g1, b1, _ := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
			r2, g2, b2, _ := b.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			for _, p := range [][2]uint32{{r1, r2}, {g1, g2}, {b1, b2}} {
				d := int(p[0]>>8) - int(p[1]>>8)
				if d < 0 {
					d = -d
				}
				if d > maxDiff {
					maxDiff = d
				}
				se += float64(d * d)
				n++
			}
		}
	}
	if se == 0 {
		return 99, 0
	}
	mse := se / float64(n)
	return 10 * math.Log10(255*255/mse), maxDiff
}

func synth(w, h int, gray bool) image.Image {
	rnd := rand.New(rand.NewSource(int64(w*131 + h)))
	var img image.Image
	if gray {
		g := image.NewGray(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				v := 128 + 100*math.Sin(float64(x)/9+float64(y)/17)
				g.Pix[y*g.Stride+x] = uint8(v + float64(rnd.Intn(9)) - 4)
			}
		}
		img = g
	} else {
		m := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				i := y*m.Stride + 4*x
				m.Pix[i] = uint8(128 + 120*math.Sin(float64(x)/11+float64(y)/23))
				m.Pix[i+1] = uint8(128 + 100*math.Cos(float64(x)/13-float64(y)/7))
				m.Pix[i+2] = uint8(128 + 90*math.Sin(float64(x+y)/17) + float64(rnd.Intn(5)))
				m.Pix[i+3] = 255
			}
		}
		img = m
	}
	return img
}

func encodeStd(t testing.TB, img image.Image, q int) []byte {
	var buf bytes.Buffer
	if err := stdjpeg.Encode(&buf, img, &stdjpeg.Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRoundTripStdlib(t *testing.T) {
	sizes := [][2]int{{1, 1}, {2, 3}, {7, 9}, {8, 8}, {16, 16}, {17, 15}, {33, 17}, {64, 1}, {1, 64}, {100, 75}, {500, 300}}
	for _, gray := range []bool{false, true} {
		for _, sz := range sizes {
			for _, q := range []int{50, 90, 100} {
				src := synth(sz[0], sz[1], gray)
				data := encodeStd(t, src, q)
				ref, err := stdjpeg.Decode(bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				got, err := Decode(data, opts())
				if err != nil {
					t.Fatalf("%v gray=%v q=%d: %v", sz, gray, q, err)
				}
				if got.Bounds() != image.Rect(0, 0, sz[0], sz[1]) {
					t.Fatalf("bounds %v", got.Bounds())
				}
				if gray {
					if _, ok := got.(*image.Gray); !ok {
						t.Fatalf("gray image decoded as %T", got)
					}
				} else if _, ok := got.(*image.RGBA); !ok {
					t.Fatalf("color image decoded as %T", got)
				}
				// Fancy upsampling differs from image/jpeg's replication
				// on chroma edges, but must be at least as faithful to the
				// original.
				p, md := compare(got, ref)
				minP := 33.0
				if gray {
					minP = 45
				}
				if p < minP {
					t.Errorf("%v gray=%v q=%d: PSNR vs stdlib %.1f dB (max diff %d)", sz, gray, q, p, md)
				}
				po, _ := compare(got, src)
				ps, _ := compare(ref, src)
				if po < ps-0.5 && ps < 50 {
					t.Errorf("%v gray=%v q=%d: PSNR vs original %.1f dB < stdlib's %.1f dB", sz, gray, q, po, ps)
				}
				// Without fancy upsampling we should match stdlib closely.
				o := opts()
				o.NoFancyUpsampling = true
				got2, err := Decode(data, o)
				if err != nil {
					t.Fatal(err)
				}
				if _, md := compare(got2, ref); md > 3 {
					t.Errorf("%v gray=%v q=%d: no-fancy max diff vs stdlib %d", sz, gray, q, md)
				}
				cfg, err := DecodeConfig(data, opts())
				if err != nil || cfg.Width != sz[0] || cfg.Height != sz[1] {
					t.Errorf("config %v %v", cfg, err)
				}
				if gray != (cfg.ColorModel == color.GrayModel) {
					t.Errorf("config color model mismatch")
				}
			}
		}
	}
}

func testFiles(t testing.TB) []string {
	files, _ := filepath.Glob(filepath.Join(testdataDir, "*.jpg"))
	if len(files) == 0 {
		t.Skip("no testdata")
	}
	return files
}

// TestVectors decodes the Pillow/ImageMagick-generated vectors and compares
// against libjpeg-turbo's output (ref/*.png, made by Pillow) and against
// image/jpeg where it can decode the file.
func TestVectors(t *testing.T) {
	for _, f := range testFiles(t) {
		name := filepath.Base(f)
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decode(data, opts())
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		rf, err := os.Open(filepath.Join(testdataDir, "ref", strings.TrimSuffix(name, ".jpg")+".png"))
		if err != nil {
			t.Errorf("%s: missing ref: %v", name, err)
			continue
		}
		ref, err := png.Decode(rf)
		rf.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got.Bounds().Size() != ref.Bounds().Size() {
			t.Errorf("%s: size %v want %v", name, got.Bounds(), ref.Bounds())
			continue
		}
		p, md := compare(got, ref)
		t.Logf("%-22s vs libjpeg-turbo: PSNR %.1f dB, max diff %d", name, p, md)
		if p < 40 {
			t.Errorf("%s: PSNR vs libjpeg-turbo %.1f dB (max diff %d)", name, p, md)
		}
		if std, err := stdjpeg.Decode(bytes.NewReader(data)); err == nil {
			// image/jpeg replicates chroma, so compare our non-fancy output.
			o := opts()
			o.NoFancyUpsampling = true
			got2, err := Decode(data, o)
			if err != nil {
				t.Fatal(err)
			}
			p2, md2 := compare(got2, std)
			t.Logf("%-22s vs image/jpeg:    PSNR %.1f dB, max diff %d (no fancy)", name, p2, md2)
			if md2 > 4 {
				t.Errorf("%s: no-fancy vs image/jpeg PSNR %.1f dB (max diff %d)", name, p2, md2)
			}
		}
	}
}

func TestOrientation(t *testing.T) {
	for _, o := range []int{3, 6, 8} {
		data, err := os.ReadFile(filepath.Join(testdataDir, "exif_orient"+string(rune('0'+o))+".jpg"))
		if err != nil {
			t.Skip(err)
		}
		if got := Orientation(data); got != o {
			t.Errorf("orientation %d, want %d", got, o)
		}
	}
	data, _ := os.ReadFile(filepath.Join(testdataDir, "base_420.jpg"))
	if got := Orientation(data); got != 1 {
		t.Errorf("orientation %d, want 1", got)
	}
}

func TestTruncation(t *testing.T) {
	files := testFiles(t)
	big := encodeStd(t, synth(120, 90, false), 85)
	type tc struct {
		name string
		data []byte
	}
	cases := []tc{{"stdlib", big}}
	for _, f := range files {
		d, _ := os.ReadFile(f)
		cases = append(cases, tc{filepath.Base(f), d})
	}
	for _, c := range cases {
		full, err := Decode(c.data, opts())
		if err != nil {
			t.Fatal(c.name, err)
		}
		sos := bytes.Index(c.data, []byte{0xFF, 0xDA})
		for cut := 0; cut < len(c.data); cut += 1 + len(c.data)/97 {
			img, err := Decode(c.data[:cut], opts())
			if err == nil {
				t.Errorf("%s cut %d: no error", c.name, cut)
				continue
			}
			if !errors.Is(err, common.ErrTruncated) {
				t.Errorf("%s cut %d: error %v not ErrTruncated", c.name, cut, err)
			}
			if cut > sos+20 && sos > 0 && img == nil {
				t.Errorf("%s cut %d: no partial image", c.name, cut)
			}
			if img != nil && img.Bounds() != full.Bounds() {
				t.Errorf("%s cut %d: partial bounds %v", c.name, cut, img.Bounds())
			}
		}
		// Missing only EOI: full image plus ErrTruncated.
		img, err := Decode(c.data[:len(c.data)-2], opts())
		if !errors.Is(err, common.ErrTruncated) || img == nil {
			t.Errorf("%s: no EOI: %v", c.name, err)
		} else if p, _ := compare(img, full); p < 99 && !strings.Contains(c.name, "prog") {
			t.Errorf("%s: image without EOI differs (PSNR %.1f)", c.name, p)
		}
	}
	// Config on a truncated header asks for more data.
	if _, err := DecodeConfig(big[:10], opts()); !errors.Is(err, common.ErrTruncated) {
		t.Errorf("config on short header: %v", err)
	}
}

func TestUnsupported(t *testing.T) {
	data := encodeStd(t, synth(16, 16, false), 80)
	i := bytes.Index(data, []byte{0xFF, 0xC0})
	for _, m := range []byte{0xC3, 0xC9, 0xCA} {
		d := append([]byte(nil), data...)
		d[i+1] = m
		if _, err := Decode(d, opts()); !errors.Is(err, common.ErrUnsupported) {
			t.Errorf("SOF %x: %v", m, err)
		}
		if _, err := DecodeConfig(d, opts()); !errors.Is(err, common.ErrUnsupported) {
			t.Errorf("config SOF %x: %v", m, err)
		}
	}
	d := append([]byte(nil), data...)
	d[i+4] = 12 // precision
	if _, err := Decode(d, opts()); !errors.Is(err, common.ErrUnsupported) {
		t.Errorf("12-bit: %v", err)
	}
}

func TestLimits(t *testing.T) {
	data := encodeStd(t, synth(300, 200, false), 80)
	o := opts()
	o.Limits.MaxPixels = 300*200 - 1
	if _, err := Decode(data, o); !errors.Is(err, common.ErrLimit) {
		t.Errorf("pixel limit: %v", err)
	}
	if _, err := DecodeConfig(data, o); !errors.Is(err, common.ErrLimit) {
		t.Errorf("config pixel limit: %v", err)
	}
	o = opts()
	o.Limits.MaxWidth = 299
	if _, err := Decode(data, o); !errors.Is(err, common.ErrLimit) {
		t.Errorf("width limit: %v", err)
	}
}

func TestGarbage(t *testing.T) {
	if _, err := Decode([]byte("not a jpeg"), opts()); !errors.Is(err, common.ErrFormat) {
		t.Errorf("garbage: %v", err)
	}
	if _, err := Decode(nil, opts()); err == nil {
		t.Errorf("empty: no error")
	}
}

// TestRestartCorruption damages data around restart markers and checks the
// decoder resynchronizes (no panic, image returned).
func TestRestartCorruption(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(testdataDir, "rst1_420.jpg"))
	if err != nil {
		t.Skip(err)
	}
	full, _ := Decode(data, opts())
	n := 0
	for i := 0; i+1 < len(data); i++ {
		if data[i] == 0xFF && data[i+1] >= 0xD0 && data[i+1] <= 0xD7 {
			n++
			d := append([]byte(nil), data...)
			d[i+1] = 0xD0 + (d[i+1]-0xD0+3)&7 // wrong RST number
			img, err := Decode(d, opts())
			if img == nil {
				t.Fatalf("rst %d: no image (%v)", n, err)
			}
			d2 := append(append([]byte(nil), data[:i]...), data[i+2:]...) // missing RST
			img, err = Decode(d2, opts())
			if img == nil {
				t.Fatalf("rst %d removed: no image (%v)", n, err)
			}
			if p, _ := compare(img, full); p < 15 {
				t.Errorf("rst %d removed: PSNR %.1f", n, p)
			}
		}
	}
	if n == 0 {
		t.Fatal("no restart markers in vector")
	}
}

// Reference float IDCT for checking idct8x8.
func refIDCT(in *[64]int32) [64]uint8 {
	var out [64]uint8
	c := func(u int) float64 {
		if u == 0 {
			return 1 / math.Sqrt2
		}
		return 1
	}
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			s := 0.0
			for v := 0; v < 8; v++ {
				for u := 0; u < 8; u++ {
					s += c(u) * c(v) * float64(in[v*8+u]) *
						math.Cos(float64(2*x+1)*float64(u)*math.Pi/16) *
						math.Cos(float64(2*y+1)*float64(v)*math.Pi/16)
				}
			}
			out[y*8+x] = clamp8(int32(math.Round(s/4)) + 128)
		}
	}
	return out
}

func TestIDCT(t *testing.T) {
	rnd := rand.New(rand.NewSource(7))
	var dst [64]byte
	for iter := 0; iter < 2000; iter++ {
		var blk [64]int32
		n := 1 + rnd.Intn(64)
		for i := 0; i < n; i++ {
			blk[rnd.Intn(64)] = int32(rnd.Intn(512) - 256)
		}
		if iter%3 == 0 {
			blk[0] = int32(rnd.Intn(2048) - 1024)
		}
		want := refIDCT(&blk)
		b := blk
		idct8x8(&b, dst[:], 8)
		for i := range dst {
			d := int(dst[i]) - int(want[i])
			if d < -1 || d > 1 {
				t.Fatalf("iter %d pos %d: got %d want %d", iter, i, dst[i], want[i])
			}
		}
	}
}

func FuzzJPEG(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join(testdataDir, "*.jpg"))
	for _, fn := range files {
		if d, err := os.ReadFile(fn); err == nil {
			f.Add(d)
		}
	}
	f.Add(encodeStd(f, synth(9, 7, false), 70))
	f.Add(encodeStd(f, synth(9, 7, true), 70))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			o := common.Options{Limits: common.Limits{MaxPixels: 1 << 22, MaxWidth: 4096, MaxHeight: 4096}}.Norm()
			cfg, cerr := DecodeConfig(data, o)
			img, err := Decode(data, o)
			Orientation(data)
			if img != nil {
				if cerr != nil {
					t.Fatalf("Decode returned image but DecodeConfig failed: %v (decode err %v)", cerr, err)
				}
				if img.Bounds() != image.Rect(0, 0, cfg.Width, cfg.Height) {
					t.Fatalf("bounds %v vs config %dx%d", img.Bounds(), cfg.Width, cfg.Height)
				}
				if _, isGray := img.(*image.Gray); isGray != (cfg.ColorModel == color.GrayModel) {
					t.Fatalf("color model mismatch")
				}
			}
			if err != nil && !errors.Is(err, common.ErrFormat) && !errors.Is(err, common.ErrTruncated) &&
				!errors.Is(err, common.ErrUnsupported) && !errors.Is(err, common.ErrLimit) {
				t.Fatalf("unexpected error kind: %v", err)
			}
		}, data)
	})
}

func benchImage(b *testing.B, w, h int) image.Image {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	rnd := rand.New(rand.NewSource(1))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*m.Stride + 4*x
			m.Pix[i] = uint8(128 + 100*math.Sin(float64(x)/37+float64(y)/53))
			m.Pix[i+1] = uint8((x ^ y) & 255)
			m.Pix[i+2] = uint8(rnd.Intn(32) + (y*200)/h)
			m.Pix[i+3] = 255
		}
	}
	return m
}

func BenchmarkDecode2000(b *testing.B) {
	data := encodeStd(b, benchImage(b, 2000, 2000), 85)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(data, opts()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStdlibDecode2000(b *testing.B) {
	data := encodeStd(b, benchImage(b, 2000, 2000), 85)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := stdjpeg.Decode(bytes.NewReader(data)); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDecodeProgressive2000 uses a progressive 2000x2000 JPEG if one
// was generated into the scratch directory (dev-time only).
func BenchmarkDecodeProgressive2000(b *testing.B) {
	data, err := os.ReadFile("/tmp/claude-1000/s/968943146601/scratchpad/jpeg/prog2000.jpg")
	if err != nil {
		b.Skip("no progressive 2000x2000 vector")
	}
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(data, opts()); err != nil {
			b.Fatal(err)
		}
	}
}
