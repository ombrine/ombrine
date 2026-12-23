package imagecodec

import (
	"bytes"
	"errors"
	"image"
	stdgif "image/gif"
	stdjpeg "image/jpeg"
	stdpng "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"browser/internal/fuzzcheck"
)

// corpus returns every non-reference file under testdata.
func corpus(t testing.TB) map[string][]byte {
	out := map[string][]byte{}
	filepath.Walk("testdata", func(p string, info os.FileInfo, err error) error {
		ext := strings.ToLower(filepath.Ext(p))
		if ext != ".png" && ext != ".apng" && ext != ".jpg" && ext != ".jpeg" && ext != ".gif" && ext != ".webp" && ext != ".bmp" && ext != ".ico" && ext != ".cur" {
			return nil
		}
		if err != nil || info.IsDir() || strings.HasSuffix(p, ".ref.png") || strings.Contains(p, "/ref/") ||
			strings.HasSuffix(p, ".sng") || strings.Contains(p, "README") || strings.Contains(p, ".coal.") {
			return nil
		}
		if info.Size() > 1<<20 {
			return nil
		}
		b, err := os.ReadFile(p)
		if err == nil {
			out[p] = b
		}
		return nil
	})
	return out
}

func TestSniff(t *testing.T) {
	cases := map[string]string{
		"\x89PNG\r\n\x1a\nxxxx":        FormatPNG,
		"\xff\xd8\xff\xe0":             FormatJPEG,
		"GIF89a":                       FormatGIF,
		"GIF87a":                       FormatGIF,
		"RIFF\x00\x00\x00\x00WEBPVP8 ": FormatWebP,
		"BM\x00\x00":                   FormatBMP,
		"\x00\x00\x01\x00\x01\x00":     FormatICO,
		"\x00\x00\x02\x00\x01\x00":     FormatICO,
		"GIF88a":                       "",
		"<html>":                       "",
		"":                             "",
		"RIFF\x00\x00\x00\x00WAVE":     "",
		"\x00\x00\x00\x1cftypavif\x00\x00\x00\x00mif1miaf": FormatAVIF,
		"\x00\x00\x00\x1cftypmif1\x00\x00\x00\x00miafavif": FormatAVIF,
		"\x00\x00\x00\x14ftypavis\x00\x00\x00\x00":         FormatAVIF,
		"\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1":     "",
		"\x00\x00\x01\x00ftypavif\x00\x00\x00\x00":         FormatAVIF,
	}
	for in, want := range cases {
		if got := Sniff([]byte(in)); got != want {
			t.Errorf("Sniff(%q) = %q want %q", in, got, want)
		}
	}
}

func TestCorpus(t *testing.T) {
	files := corpus(t)
	if len(files) < 50 {
		t.Fatalf("corpus too small: %d", len(files))
	}
	formats := map[string]int{}
	for name, data := range files {
		if strings.Contains(name, "invalid") || strings.Contains(name, "/bad") || strings.Contains(name, "trunc") {
			// still must not panic
			DecodeBytes(data, Options{})
			continue
		}
		m, f, err := DecodeBytes(data, Options{})
		if err != nil {
			if errors.Is(err, ErrUnsupported) {
				continue
			}
			t.Errorf("%s: %v", name, err)
			continue
		}
		formats[f]++
		// DecodeConfig through a reader that returns one byte at a time.
		cfg, f2, err := DecodeConfig(iotest.OneByteReader(bytes.NewReader(data)), Limits{})
		if err != nil || f2 != f {
			t.Errorf("%s: config: %v %q", name, err, f2)
			continue
		}
		if cfg.Width != m.Bounds().Dx() || cfg.Height != m.Bounds().Dy() {
			t.Errorf("%s: config %dx%d vs image %v", name, cfg.Width, cfg.Height, m.Bounds())
		}
		if m.Bounds().Min != (image.Point{}) {
			t.Errorf("%s: bounds %v do not start at origin", name, m.Bounds())
		}
		a, err := DecodeAll(bytes.NewReader(data), Limits{})
		if err != nil {
			t.Errorf("%s: DecodeAll: %v", name, err)
			continue
		}
		if a.Width != cfg.Width || a.Height != cfg.Height || len(a.Frames) == 0 || len(a.Frames) != len(a.Delays) {
			t.Errorf("%s: animation %dx%d frames=%d", name, a.Width, a.Height, len(a.Frames))
		}
	}
	for _, f := range []string{FormatPNG, FormatJPEG, FormatGIF, FormatBMP, FormatICO} {
		if formats[f] == 0 {
			t.Errorf("no %s files decoded", f)
		}
	}
	t.Logf("decoded per format: %v", formats)
}

func TestStdlibEncodersRoundTrip(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 61, 37))
	for i := range src.Pix {
		src.Pix[i] = byte(i * 7)
	}
	var pb, jb, gb bytes.Buffer
	stdpng.Encode(&pb, src)
	stdjpeg.Encode(&jb, src, &stdjpeg.Options{Quality: 90})
	stdgif.Encode(&gb, src, nil)
	for _, c := range []struct {
		name string
		data []byte
	}{{"png", pb.Bytes()}, {"jpeg", jb.Bytes()}, {"gif", gb.Bytes()}} {
		m, f, err := Decode(bytes.NewReader(c.data), Limits{})
		if err != nil || f != c.name || m.Bounds().Dx() != 61 {
			t.Fatalf("%s: %v %q", c.name, err, f)
		}
	}
}

func TestLimitsInput(t *testing.T) {
	var pb bytes.Buffer
	stdpng.Encode(&pb, image.NewGray(image.Rect(0, 0, 100, 100)))
	_, _, err := Decode(bytes.NewReader(pb.Bytes()), Limits{MaxInputBytes: 10})
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("want ErrLimit, got %v", err)
	}
	_, _, err = Decode(bytes.NewReader(pb.Bytes()), Limits{MaxPixels: 100})
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("want ErrLimit, got %v", err)
	}
	_, _, err = DecodeConfig(bytes.NewReader(pb.Bytes()), Limits{MaxWidth: 50})
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("want ErrLimit, got %v", err)
	}
}

func TestTruncatedAndReadErrors(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 64, 64))
	seed := uint32(1)
	for i := range src.Pix {
		seed = seed*1664525 + 1013904223
		src.Pix[i] = byte(seed >> 24)
	}
	var pb bytes.Buffer
	stdpng.Encode(&pb, src)
	data := pb.Bytes()
	m, _, err := Decode(bytes.NewReader(data[:len(data)/2]), Limits{})
	if m == nil || !errors.Is(err, ErrTruncated) {
		t.Fatalf("truncated: img=%v err=%v", m != nil, err)
	}
	r := io.MultiReader(bytes.NewReader(data[:len(data)/2]), iotest.ErrReader(errors.New("connection reset")))
	m, _, err = Decode(r, Limits{})
	if m == nil || !errors.Is(err, ErrTruncated) || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("read error: img=%v err=%v", m != nil, err)
	}
	if _, _, err := Decode(bytes.NewReader([]byte("hello world, not an image")), Limits{}); !errors.Is(err, ErrFormat) {
		t.Fatalf("garbage: %v", err)
	}
	if _, _, err := Decode(bytes.NewReader(nil), Limits{}); !errors.Is(err, ErrTruncated) {
		t.Fatalf("empty: %v", err)
	}
}

func TestOrientation(t *testing.T) {
	found := false
	for name, data := range corpus(t) {
		if strings.Contains(name, "orient") || strings.Contains(name, "exif") {
			o := Orientation(data)
			if o < 1 || o > 8 {
				t.Errorf("%s: orientation %d", name, o)
			}
			if o != 1 {
				found = true
			}
		}
	}
	if !found {
		t.Log("no orientation vectors with non-default orientation found")
	}
	if Orientation([]byte("garbage")) != 1 {
		t.Fatal("garbage orientation")
	}
}

func FuzzDecode(f *testing.F) {
	for _, d := range corpus(f) {
		if len(d) < 32<<10 {
			f.Add(d)
		}
	}
	recoverPanics = false // let panics crash the fuzzer instead of being hidden
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			o := Options{Limits: Limits{MaxPixels: 1 << 22, MaxWidth: 4096, MaxHeight: 4096, MaxFrames: 50, MaxTotalFramePixels: 1 << 23}}
			DecodeConfigOptions(bytes.NewReader(data), o)
			DecodeBytes(data, o)
			DecodeAllBytes(data, o)
			Orientation(data)
		}, data)
	})
}

func TestGuard(t *testing.T) {
	f := func() (m image.Image, err error) {
		defer guard(&err)
		var s []int
		_ = s[3] // index out of range
		return nil, nil
	}
	m, err := f()
	if m != nil || !errors.Is(err, ErrFormat) {
		t.Fatalf("guard: %v %v", m, err)
	}
}
