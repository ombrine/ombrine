package webp

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

const testdataDir = "../../testdata/webp"

func opts() common.Options { return common.Options{}.Norm() }

// premul returns the image as premultiplied 8-bit RGBA bytes (row-major).
func premul(m image.Image) []byte {
	b := m.Bounds()
	out := make([]byte, 0, 4*b.Dx()*b.Dy())
	switch t := m.(type) {
	case *image.RGBA:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			i := t.PixOffset(b.Min.X, y)
			out = append(out, t.Pix[i:i+4*b.Dx()]...)
		}
		return out
	case *image.NRGBA:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				i := t.PixOffset(x, y)
				r, g, bb, a := common.Premul(t.Pix[i], t.Pix[i+1], t.Pix[i+2], t.Pix[i+3])
				out = append(out, r, g, bb, a)
			}
		}
		return out
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bb, a := m.At(x, y).RGBA()
			out = append(out, uint8(r>>8), uint8(g>>8), uint8(bb>>8), uint8(a>>8))
		}
	}
	return out
}

func loadPNG(t testing.TB, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// compare returns the maximum per-channel difference and PSNR between two
// images (premultiplied).
func compare(a, b image.Image) (maxDiff int, psnr float64, err error) {
	if a.Bounds().Size() != b.Bounds().Size() {
		return 0, 0, fmt.Errorf("size %v vs %v", a.Bounds().Size(), b.Bounds().Size())
	}
	pa, pb := premul(a), premul(b)
	var se float64
	for i := range pa {
		d := int(pa[i]) - int(pb[i])
		if d < 0 {
			d = -d
		}
		if d > maxDiff {
			maxDiff = d
		}
		se += float64(d * d)
	}
	if se == 0 {
		return 0, math.Inf(1), nil
	}
	mse := se / float64(len(pa))
	return maxDiff, 10 * math.Log10(255*255/mse), nil
}

func isLossless(name string) bool {
	return strings.HasPrefix(name, "ll_") || name == "anim_lossless" || name == "anim_subframes"
}

func TestVectors(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(testdataDir, "*.webp"))
	if len(files) == 0 {
		t.Skip("no test vectors")
	}
	worstLossy := 0
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".webp")
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := DecodeConfig(data, opts())
			if err != nil {
				t.Fatalf("DecodeConfig: %v", err)
			}
			m, err := Decode(data, opts())
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if m.Bounds() != image.Rect(0, 0, cfg.Width, cfg.Height) {
				t.Fatalf("bounds %v vs config %dx%d", m.Bounds(), cfg.Width, cfg.Height)
			}
			if m.ColorModel() != cfg.ColorModel {
				t.Errorf("color model mismatch: %T vs config", m)
			}
			anim, err := DecodeAll(data, opts())
			if err != nil {
				t.Fatalf("DecodeAll: %v", err)
			}
			var refs []string
			if _, err := os.Stat(filepath.Join(testdataDir, name+".png")); err == nil {
				refs = []string{filepath.Join(testdataDir, name+".png")}
			} else {
				for i := 0; ; i++ {
					p := filepath.Join(testdataDir, fmt.Sprintf("%s.f%d.png", name, i))
					if _, err := os.Stat(p); err != nil {
						break
					}
					refs = append(refs, p)
				}
				checkAnimMeta(t, filepath.Join(testdataDir, name+".txt"), anim)
			}
			if len(refs) == 0 {
				t.Fatal("no reference")
			}
			if len(anim.Frames) != len(refs) {
				t.Fatalf("%d frames, want %d", len(anim.Frames), len(refs))
			}
			for i, rp := range refs {
				ref := loadPNG(t, rp)
				var got image.Image = anim.Frames[i]
				if len(refs) == 1 {
					got = m
				}
				md, psnr, err := compare(got, ref)
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				lossless := isLossless(name)
				limit := 0
				if strings.HasPrefix(name, "anim_") {
					limit = 1 // premultiplied compositing vs libwebp's non-premultiplied
				}
				if lossless && md > limit {
					t.Errorf("frame %d: max diff %d (lossless must be exact), psnr %.2f", i, md, psnr)
				}
				if !lossless {
					if md > worstLossy && len(refs) == 1 {
						worstLossy = md
					}
					if md > 1+limit || psnr < 45 {
						t.Errorf("frame %d: lossy max diff %d psnr %.2f", i, md, psnr)
					}
				}
			}
			if len(refs) == 1 {
				// The first frame of DecodeAll must match Decode.
				md, _, _ := compare(anim.Frames[0], m)
				if md > 1 {
					t.Errorf("DecodeAll frame 0 differs from Decode by %d", md)
				}
			}
		})
	}
	t.Logf("worst still-image lossy max diff vs libwebp: %d", worstLossy)
}

func checkAnimMeta(t *testing.T, path string, a *common.Animation) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var frames, loop int
	lines := strings.Split(string(b), "\n")
	fmt.Sscanf(lines[0], "frames %d", &frames)
	fmt.Sscanf(lines[1], "loop %d", &loop)
	durs := strings.Fields(strings.TrimPrefix(lines[2], "durations"))
	if a.LoopCount != loop {
		t.Errorf("loop %d, want %d", a.LoopCount, loop)
	}
	if len(a.Delays) != len(durs) {
		t.Fatalf("delays %d, want %d", len(a.Delays), len(durs))
	}
	for i, d := range durs {
		var ms int
		fmt.Sscanf(d, "%d", &ms)
		if a.Delays[i] != time.Duration(ms)*time.Millisecond {
			t.Errorf("delay %d: %v want %dms", i, a.Delays[i], ms)
		}
	}
}

func TestNoFancyUpsampling(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(testdataDir, "ly_plasma_64x48_q90.webp"))
	if err != nil {
		t.Skip(err)
	}
	o := opts()
	o.NoFancyUpsampling = true
	m, err := Decode(data, o)
	if err != nil {
		t.Fatal(err)
	}
	ref := loadPNG(t, filepath.Join(testdataDir, "ly_plasma_64x48_q90.png"))
	_, psnr, _ := compare(m, ref)
	if psnr < 25 {
		t.Errorf("point-sampled psnr %.2f too low", psnr)
	}
}

// TestTruncated decodes every vector truncated at many offsets: there must
// be no panic, and errors must be ErrTruncated/ErrFormat.
func TestTruncated(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(testdataDir, "*.webp"))
	for _, path := range files {
		data, _ := os.ReadFile(path)
		step := len(data)/37 + 1
		partial := 0
		for n := 0; n < len(data); n += step {
			d := data[:n]
			m, err := Decode(d, opts())
			if err == nil {
				// Possible when only trailing metadata was cut.
				continue
			}
			if !errors.Is(err, common.ErrTruncated) && !errors.Is(err, common.ErrFormat) {
				t.Errorf("%s[:%d]: unexpected error %v", filepath.Base(path), n, err)
			}
			if m != nil {
				partial++
				if !errors.Is(err, common.ErrTruncated) {
					t.Errorf("%s[:%d]: partial image with non-truncation error %v", filepath.Base(path), n, err)
				}
			}
			DecodeAll(d, opts())
			DecodeConfig(d, opts())
		}
		_ = partial
	}
}

func TestPartialImage(t *testing.T) {
	for _, name := range []string{"ll_plasma_80x60", "ly_300x200_q20", "ly_alpha_lossless_57x41"} {
		data, err := os.ReadFile(filepath.Join(testdataDir, name+".webp"))
		if err != nil {
			t.Skip(err)
		}
		cut := data[:len(data)*7/8]
		m, err := Decode(cut, opts())
		if !errors.Is(err, common.ErrTruncated) {
			t.Errorf("%s: err %v, want ErrTruncated", name, err)
		}
		if m == nil {
			t.Errorf("%s: no partial image", name)
			continue
		}
		cfg, _ := DecodeConfig(data, opts())
		if m.Bounds().Dx() != cfg.Width || m.Bounds().Dy() != cfg.Height {
			t.Errorf("%s: partial bounds %v", name, m.Bounds())
		}
	}
}

func TestBadInputs(t *testing.T) {
	cases := map[string][]byte{
		"empty":          {},
		"riff only":      []byte("RIFF"),
		"not webp":       []byte("RIFF\x10\x00\x00\x00WAVEfmt \x00\x00\x00\x00"),
		"tiny riff":      []byte("RIFF\x04\x00\x00\x00WEBP"),
		"vp8x short":     []byte("RIFF\x12\x00\x00\x00WEBPVP8X\x06\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
		"vp8x noimg":     []byte("RIFF\x16\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x00\x00\x00\x00\x09\x00\x00\x09\x00\x00"),
		"huge vp8x":      []byte("RIFF\x16\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x00\x00\x00\x00\xff\xff\xff\xff\xff\xff"),
		"bad chunksz":    []byte("RIFF\x14\x00\x00\x00WEBPVP8L\xff\xff\xff\x7f\x2f\x00\x00\x00\x00"),
		"vp8l bad sig":   []byte("RIFF\x14\x00\x00\x00WEBPVP8L\x05\x00\x00\x00\x2e\x00\x00\x00\x00\x00"),
		"vp8 bad":        []byte("RIFF\x18\x00\x00\x00WEBPVP8 \x0a\x00\x00\x00\x00\x00\x00\x9d\x01\x2a\x01\x00\x01\x00"),
		"vp8 interframe": []byte("RIFF\x18\x00\x00\x00WEBPVP8 \x0a\x00\x00\x00\x01\x00\x00\x9d\x01\x2a\x01\x00\x01\x00"),
	}
	for name, d := range cases {
		m, err := Decode(d, opts())
		if err == nil {
			t.Errorf("%s: expected error, got image %v", name, m.Bounds())
		}
		if _, err := DecodeAll(d, opts()); err == nil {
			t.Errorf("%s: DecodeAll: expected error", name)
		}
	}
	// Limits are enforced before allocation.
	l := common.Limits{MaxPixels: 100}
	data, _ := os.ReadFile(filepath.Join(testdataDir, "ll_gradient_64x48_m4.webp"))
	if _, err := Decode(data, common.Options{Limits: l}.Norm()); !errors.Is(err, common.ErrLimit) {
		t.Errorf("limit: got %v", err)
	}
	if _, err := DecodeConfig(data, common.Options{Limits: l}.Norm()); !errors.Is(err, common.ErrLimit) {
		t.Errorf("config limit: got %v", err)
	}
	anim, _ := os.ReadFile(filepath.Join(testdataDir, "anim_lossless.webp"))
	a, err := DecodeAll(anim, common.Options{Limits: common.Limits{MaxFrames: 2}}.Norm())
	if !errors.Is(err, common.ErrLimit) || a == nil || len(a.Frames) != 2 {
		t.Errorf("frame limit: %v", err)
	}
}

func TestOrientation(t *testing.T) {
	// VP8X with an EXIF chunk holding orientation 6.
	exif := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	base, err := os.ReadFile(filepath.Join(testdataDir, "ll_1x1.webp"))
	if err != nil {
		t.Skip(err)
	}
	img := base[12:] // VP8L chunk
	var body bytes.Buffer
	body.WriteString("WEBP")
	body.WriteString("VP8X")
	body.Write([]byte{10, 0, 0, 0, flagEXIF, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	body.Write(img)
	body.WriteString("EXIF")
	body.Write([]byte{byte(len(exif)), 0, 0, 0})
	body.Write(exif)
	if len(exif)%2 == 1 {
		body.WriteByte(0)
	}
	var file bytes.Buffer
	file.WriteString("RIFF")
	n := body.Len()
	file.Write([]byte{byte(n), byte(n >> 8), 0, 0})
	file.Write(body.Bytes())
	if o := Orientation(file.Bytes()); o != 6 {
		t.Errorf("orientation %d, want 6", o)
	}
	if _, err := Decode(file.Bytes(), opts()); err != nil {
		t.Errorf("decode with EXIF: %v", err)
	}
	if o := Orientation(base); o != 1 {
		t.Errorf("orientation without EXIF %d", o)
	}
}

// TestSystemFiles decodes WebP files found on the system (skipped if none).
func TestSystemFiles(t *testing.T) {
	var found []string
	for _, root := range []string{"/usr/share", "/usr/lib/python3/dist-packages"} {
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || len(found) >= 50 {
				if d != nil && d.IsDir() && err != nil {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() && strings.HasSuffix(strings.ToLower(p), ".webp") {
				found = append(found, p)
			}
			return nil
		})
	}
	if len(found) == 0 {
		t.Skip("no system webp files")
	}
	for _, p := range found {
		data, err := os.ReadFile(p)
		if err != nil || len(data) > 8<<20 {
			continue
		}
		_, err = Decode(data, opts())
		if err != nil && !errors.Is(err, common.ErrUnsupported) {
			t.Logf("%s: %v", p, err)
		}
	}
	t.Logf("decoded %d system files", len(found))
}

func fuzzOpts() common.Options {
	return common.Options{Limits: common.Limits{
		MaxPixels: 1 << 22, MaxWidth: 4096, MaxHeight: 4096,
		MaxFrames: 50, MaxTotalFramePixels: 1 << 23, MaxInputBytes: 1 << 24,
	}}.Norm()
}

func FuzzWebP(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join(testdataDir, "*.webp"))
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil && len(b) <= 16<<10 {
			f.Add(b)
		}
	}
	o := fuzzOpts()
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			cfg, cerr := DecodeConfig(data, o)
			m, err := Decode(data, o)
			if m == nil && err == nil {
				t.Fatal("nil image and nil error")
			}
			if m != nil {
				b := m.Bounds()
				if b.Min != (image.Point{}) {
					t.Fatalf("bounds %v not at origin", b)
				}
				if cerr == nil && (b.Dx() != cfg.Width || b.Dy() != cfg.Height) {
					t.Fatalf("decode %v vs config %dx%d", b, cfg.Width, cfg.Height)
				}
				if cerr == nil && err == nil && m.ColorModel() != cfg.ColorModel {
					t.Fatalf("color model mismatch %T", m)
				}
			}
			a, aerr := DecodeAll(data, o)
			if a == nil && aerr == nil {
				t.Fatal("nil animation and nil error")
			}
			if a != nil {
				if len(a.Frames) != len(a.Delays) || len(a.Frames) > 50 {
					t.Fatalf("frames %d delays %d", len(a.Frames), len(a.Delays))
				}
				for _, fr := range a.Frames {
					if fr.Bounds() != image.Rect(0, 0, a.Width, a.Height) {
						t.Fatalf("frame bounds %v vs %dx%d", fr.Bounds(), a.Width, a.Height)
					}
				}
			}
			Orientation(data)
		}, data)
	})
}

// Benchmarks use large images generated at dev time into the scratch
// directory (skipped when absent), or synthesized lossless content.
func benchFile(b *testing.B, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		b.Skip("benchmark input missing: ", path)
	}
	o := opts()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(data, o); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLossy2000(b *testing.B) {
	benchFile(b, filepath.Join(os.Getenv("WEBP_BENCH_DIR"), "lossy_2000.webp"))
}

func BenchmarkLossless2000(b *testing.B) {
	benchFile(b, filepath.Join(os.Getenv("WEBP_BENCH_DIR"), "lossless_2000.webp"))
}

func BenchmarkLossySmallCorpus(b *testing.B) {
	benchFile(b, filepath.Join(testdataDir, "ly_300x200_q20.webp"))
}

func BenchmarkLosslessSmallCorpus(b *testing.B) {
	benchFile(b, filepath.Join(testdataDir, "ll_big_plasma_256x192.webp"))
}

// TestRefDir compares every X.webp in $WEBP_REF_DIR with a libwebp-decoded
// reference X.png (development aid for large or third-party files).
func TestRefDir(t *testing.T) {
	dir := os.Getenv("WEBP_REF_DIR")
	if dir == "" {
		t.Skip("WEBP_REF_DIR not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.webp"))
	for _, p := range files {
		refPath := strings.TrimSuffix(p, ".webp") + ".png"
		if _, err := os.Stat(refPath); err != nil {
			continue
		}
		data, _ := os.ReadFile(p)
		m, err := Decode(data, opts())
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		md, psnr, err := compare(m, loadPNG(t, refPath))
		t.Logf("%s: max diff %d psnr %.2f %v", filepath.Base(p), md, psnr, err)
		if err != nil || md > 1 {
			t.Errorf("%s: mismatch", p)
		}
	}
}

// TestNoAmplification checks that tiny inputs claiming huge dimensions are
// rejected without large allocations.
func TestNoAmplification(t *testing.T) {
	// VP8 key frame 8000x8000 with a 4-byte partition 0 and a few bytes of
	// token data.
	vp8 := []byte{0x90, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x40, 0x1f, 0x40, 0x1f, 1, 2, 3, 4, 5, 6, 7, 8}
	file := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), byte(len(vp8)), 0, 0, 0)
	file = append(file, vp8...)
	file[4] = byte(len(file) - 8)
	// VP8L 8000x8000 with no pixel data.
	vp8l := []byte("RIFF\x15\x00\x00\x00WEBPVP8L\x09\x00\x00\x00\x2f\x3f\xdf\xcf\x07\x00\x00\x00\x00\x00")
	for name, d := range map[string][]byte{"vp8": file, "vp8l": vp8l} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := Decode(d, opts())
		runtime.ReadMemStats(&after)
		if err == nil {
			t.Errorf("%s: expected error", name)
		}
		if delta := after.TotalAlloc - before.TotalAlloc; delta > 8<<20 {
			t.Errorf("%s: allocated %d bytes for a %d-byte input (%v)", name, delta, len(d), err)
		}
	}
}
