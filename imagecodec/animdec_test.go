package imagecodec

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
)

// The incremental animation decoder (AnimDecoder) must hand out exactly
// what DecodeAllBytes returns: same frames, delays, loop count and final
// error, on every pass (after Rewind and after Release too).

// checkAnimDecoder compares AnimDecoder with DecodeAllBytes on data. It
// returns the number of frames compared.
func checkAnimDecoder(t testing.TB, name string, data []byte, o Options) int {
	t.Helper()
	want, _, werr := DecodeAllBytes(data, o)
	d, _, err := NewAnimDecoder(data, o)
	if d == nil {
		if err == nil {
			t.Fatalf("%s: NewAnimDecoder: nil decoder without error", name)
		}
		if want != nil {
			t.Fatalf("%s: NewAnimDecoder failed (%v) where DecodeAllBytes gives %d frames (%v)", name, err, len(want.Frames), werr)
		}
		return 0
	}
	if err != nil {
		t.Fatalf("%s: NewAnimDecoder: decoder with error %v", name, err)
	}
	errText := func(e error) string {
		if e == nil {
			return "<nil>"
		}
		return e.Error()
	}
	nwant := 0
	if want != nil {
		nwant = len(want.Frames)
	}
	for pass := 0; pass < 3; pass++ {
		n := 0
		var last error
		for {
			fr, delay, err := d.Next()
			if fr == nil {
				last = err
				break
			}
			if n >= nwant {
				t.Fatalf("%s pass %d: frame %d, DecodeAllBytes has %d (%v)", name, pass, n, nwant, werr)
			}
			w := want.Frames[n]
			if fr.Rect != w.Rect || fr.Stride != w.Stride || !bytes.Equal(fr.Pix, w.Pix) {
				t.Fatalf("%s pass %d: frame %d differs from DecodeAllBytes (%v vs %v)", name, pass, n, fr.Rect, w.Rect)
			}
			if delay != want.Delays[n] {
				t.Fatalf("%s pass %d: frame %d delay %v, want %v", name, pass, n, delay, want.Delays[n])
			}
			n++
			if err != nil {
				last = err
				if fr2, _, err2 := d.Next(); fr2 != nil || errText(err2) != errText(err) {
					t.Fatalf("%s pass %d: a frame after the frame with error %v (then %v)", name, pass, err, err2)
				}
				break
			}
		}
		if n != nwant {
			t.Fatalf("%s pass %d: %d frames (%v), DecodeAllBytes has %d (%v)", name, pass, n, last, nwant, werr)
		}
		if errText(last) != errText(werr) {
			t.Fatalf("%s pass %d: final error %v, DecodeAllBytes %v", name, pass, last, werr)
		}
		if fr, _, err := d.Next(); fr != nil || errText(err) != errText(last) {
			t.Fatalf("%s pass %d: Next after the end: frame %v, error %v (was %v)", name, pass, fr != nil, err, last)
		}
		if want != nil {
			if d.LoopCount() != want.LoopCount {
				t.Fatalf("%s pass %d: loop count %d, want %d", name, pass, d.LoopCount(), want.LoopCount)
			}
			if d.Stepwise() && (d.Width() != want.Width || d.Height() != want.Height) {
				t.Fatalf("%s: canvas %dx%d, want %dx%d", name, d.Width(), d.Height(), want.Width, want.Height)
			}
		}
		if d.CanvasBytes() < int64(d.Width())*int64(d.Height())*4 {
			t.Fatalf("%s: CanvasBytes %d", name, d.CanvasBytes())
		}
		switch pass {
		case 0:
			d.Rewind()
		case 1:
			d.Release()
		}
	}
	return nwant
}

// animTestFiles returns every image file of the test data (all formats).
func animTestFiles(t testing.TB) map[string][]byte {
	files := map[string][]byte{}
	for _, root := range []string{"testdata", "internal/bmp/testdata", "internal/jpeg/testdata"} {
		filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || strings.Contains(p, string(filepath.Separator)+"fuzz"+string(filepath.Separator)) {
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".png", ".apng", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".ico", ".cur", ".avif":
			default:
				return nil
			}
			if b, err := os.ReadFile(p); err == nil {
				files[p] = b
			}
			return nil
		})
	}
	return files
}

func isAnimFormat(b []byte) bool {
	switch Sniff(b) {
	case FormatGIF, FormatPNG, FormatWebP:
		return true
	}
	return false
}

// TestAnimDecoderMatchesDecodeAll: every file of the test data, whole.
func TestAnimDecoderMatchesDecodeAll(t *testing.T) {
	files := animTestFiles(t)
	if len(files) < 100 {
		t.Fatalf("only %d test files found", len(files))
	}
	animated, stepwise, frames := 0, 0, 0
	for name, b := range files {
		if testing.Short() && !isAnimFormat(b) {
			continue
		}
		n := checkAnimDecoder(t, name, b, Options{})
		if n > 1 {
			animated++
			frames += n
			if d, _, _ := NewAnimDecoder(b, Options{}); d != nil && d.Stepwise() {
				stepwise++
			}
		}
	}
	t.Logf("%d files, %d animated (%d stepwise), %d frames compared", len(files), animated, stepwise, frames)
	if animated < 15 || stepwise != animated {
		t.Errorf("animated files: %d, stepwise %d: the test data lost its animations or one is not decoded stepwise", animated, stepwise)
	}
}

// TestAnimDecoderTruncated: prefixes of every animated file (the partial
// frame and the error of each cut must match).
func TestAnimDecoderTruncated(t *testing.T) {
	for name, b := range animTestFiles(t) {
		if !isAnimFormat(b) || len(b) > 512<<10 {
			continue
		}
		a, _, _ := DecodeAllBytes(b, Options{})
		if a == nil || len(a.Frames) < 2 {
			continue
		}
		step := len(b)/40 + 1
		if testing.Short() {
			step = len(b)/8 + 1
		}
		for cut := 1; cut < len(b); cut += step {
			checkAnimDecoder(t, name+" cut", b[:cut], Options{})
		}
		// a damaged byte in the middle of each frame's worth of data
		for i := 1; i <= 4 && !testing.Short(); i++ {
			c := append([]byte(nil), b...)
			c[len(c)*i/5] ^= 0x55
			checkAnimDecoder(t, name+" flip", c, Options{})
		}
	}
}

// TestAnimDecoderLimits: the frame and pixel budgets end each pass where
// they end DecodeAll.
func TestAnimDecoderLimits(t *testing.T) {
	n := 0
	for name, b := range animTestFiles(t) {
		if !isAnimFormat(b) {
			continue
		}
		a, _, _ := DecodeAllBytes(b, Options{})
		if a == nil || len(a.Frames) < 3 {
			continue
		}
		n++
		px := int64(a.Width) * int64(a.Height)
		for _, l := range []Limits{
			{MaxFrames: 2},
			{MaxFrames: len(a.Frames)},
			{MaxFrames: len(a.Frames) - 1},
			{MaxTotalFramePixels: 2 * px},
			{MaxTotalFramePixels: 2*px + 1},
			{MaxTotalFramePixels: px - 1},
			{MaxPixels: px - 1},
			{MaxPixels: px},
			{MaxWidth: a.Width - 1},
			{MaxInputBytes: int64(len(b)) - 1},
		} {
			if l.MaxPixels < 0 || l.MaxTotalFramePixels < 0 || l.MaxWidth < 0 {
				continue
			}
			checkAnimDecoder(t, name+" limits", b, Options{Limits: l})
		}
		checkAnimDecoder(t, name+" strict", b, Options{StrictCRC: true})
		checkAnimDecoder(t, name+" plain", b, Options{NoFancyUpsampling: true})
	}
	if n < 15 {
		t.Errorf("only %d animations with 3 frames or more", n)
	}
}

// TestAnimDecoderSynthetic: disposal and blend sequences of the review
// generators (frames outside the canvas, every disposal method).
func TestAnimDecoderSynthetic(t *testing.T) {
	for i, b := range [][]byte{
		reviewGIF(4, 4, []reviewGIFFrame{{0, 0, 4, 4, 1}, {60000, 60000, 2, 2, 2}, {2, 2, 9, 9, 3}}),
		reviewGIF(8, 8, []reviewGIFFrame{{0, 0, 8, 8, 0}, {1, 1, 3, 3, 1}, {2, 2, 4, 4, 2}, {0, 0, 2, 2, 3}}),
		reviewGIF(8, 8, []reviewGIFFrame{{0, 0, 8, 8, 3}, {1, 1, 3, 3, 3}, {2, 2, 4, 4, 3}, {0, 0, 2, 2, 2}, {3, 3, 5, 5, 3}, {0, 0, 8, 8, 1}}),
		// (reviewFcTL: x, w, h, y, dispose, blend, skipSeq)
		reviewAPNG(5, 4, []reviewFcTL{{0, 5, 4, 0, 0, 0, 0}, {1, 2, 2, 2, 2, 1, 0}, {3, 2, 3, 1, 1, 0, 0}, {0, 5, 4, 0, 2, 1, 0}, {4, 1, 1, 3, 0, 1, 0}}),
		reviewAPNG(5, 4, []reviewFcTL{{0, 5, 4, 0, 2, 1, 0}, {1, 2, 2, 1, 2, 1, 0}, {2, 3, 3, 1, 2, 0, 0}, {0, 5, 4, 0, 1, 1, 0}, {4, 1, 1, 3, 0, 1, 0}}),
	} {
		name := "synthetic " + string(rune('0'+i))
		if n := checkAnimDecoder(t, name, b, Options{}); n < 3 {
			t.Errorf("%s: %d frames", name, n)
		}
		for cut := 1; cut < len(b); cut++ {
			checkAnimDecoder(t, name+" cut", b[:cut], Options{})
		}
		checkAnimDecoder(t, name+" 2 frames", b, Options{Limits: Limits{MaxFrames: 2}})
	}
}

// TestAnimDecoderRandomGIFs: generated GIFs with random frame rectangles,
// disposal methods, transparency and local color tables.
func TestAnimDecoderRandomGIFs(t *testing.T) {
	rng := rand.New(rand.NewSource(20261224))
	count := 300
	if testing.Short() {
		count = 40
	}
	frames, prev := 0, 0
	for k := 0; k < count; k++ {
		w, h := 1+rng.Intn(40), 1+rng.Intn(40)
		g := &gif.GIF{LoopCount: rng.Intn(4) - 1, Config: image.Config{Width: w, Height: h}}
		n := 2 + rng.Intn(12)
		for i := 0; i < n; i++ {
			pal := color.Palette{color.RGBA{}, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 255, 0, 255}, color.RGBA{0, 0, 255, 255}}
			if rng.Intn(3) == 0 {
				pal = color.Palette{color.RGBA{9, 9, 9, 255}, color.RGBA{uint8(rng.Intn(256)), 200, 0, 255}, color.RGBA{}, color.RGBA{255, 255, 255, 255}}
			}
			x0, y0 := rng.Intn(w), rng.Intn(h)
			r := image.Rect(x0, y0, x0+1+rng.Intn(w-x0), y0+1+rng.Intn(h-y0))
			if i == 0 || rng.Intn(4) == 0 {
				r = image.Rect(0, 0, w, h)
			}
			m := image.NewPaletted(r, pal)
			for j := range m.Pix {
				m.Pix[j] = uint8(rng.Intn(4))
			}
			g.Image = append(g.Image, m)
			g.Delay = append(g.Delay, rng.Intn(20))
			d := byte(rng.Intn(4))
			if d == gif.DisposalPrevious {
				prev++
			}
			g.Disposal = append(g.Disposal, d)
		}
		var buf bytes.Buffer
		if err := gif.EncodeAll(&buf, g); err != nil {
			t.Fatal(err)
		}
		b := buf.Bytes()
		if got := checkAnimDecoder(t, "random gif", b, Options{}); got != n {
			t.Fatalf("random gif %d: %d frames, want %d", k, got, n)
		}
		frames += n
		checkAnimDecoder(t, "random gif cut", b[:len(b)*(1+rng.Intn(9))/10], Options{})
		checkAnimDecoder(t, "random gif frames", b, Options{Limits: Limits{MaxFrames: 1 + rng.Intn(n)}})
		if d, _, _ := NewAnimDecoder(b, Options{}); d == nil || !d.Stepwise() {
			t.Fatalf("random gif %d: not decoded stepwise", k)
		}
	}
	if prev == 0 {
		t.Errorf("no frame disposed to the previous canvas")
	}
	t.Logf("%d frames compared, %d disposed to previous", frames, prev)
}

// TestAnimDecoderCanvasIsStable: the canvas of a frame keeps its pixels
// until the next step, and Release drops it.
func TestAnimDecoderCanvasIsStable(t *testing.T) {
	b, err := os.ReadFile("testdata/gif/pil_disp3.gif")
	if err != nil {
		t.Skip(err)
	}
	want, _, err := DecodeAllBytes(b, Options{})
	if err != nil || len(want.Frames) < 2 {
		t.Fatalf("DecodeAllBytes: %v", err)
	}
	d, _, err := NewAnimDecoder(b, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f0, _, _ := d.Next()
	f1, _, _ := d.Next()
	if f0 != f1 {
		t.Errorf("frames are not composed on one canvas")
	}
	if !bytes.Equal(f1.Pix, want.Frames[1].Pix) {
		t.Errorf("frame 1 differs")
	}
	d.Release()
	g0, _, _ := d.Next()
	if g0 == f0 {
		t.Errorf("Release kept the canvas")
	}
	if !bytes.Equal(g0.Pix, want.Frames[0].Pix) {
		t.Errorf("frame 0 after Release differs")
	}
	if !bytes.Equal(f1.Pix, want.Frames[1].Pix) {
		t.Errorf("a released canvas was written")
	}
}

// BenchmarkAnimDecoderStep measures one pass over an animation frame by
// frame (what playing one loop costs).
func BenchmarkAnimDecoderStep(b *testing.B) {
	for _, name := range []string{"testdata/gif/video-001.gif", "testdata/gif/pil_disp1.gif", "testdata/webp/anim_lossless.webp"} {
		data, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		d, _, err := NewAnimDecoder(data, Options{})
		if err != nil {
			continue
		}
		b.Run(filepath.Base(name), func(b *testing.B) {
			frames := 0
			for i := 0; i < b.N; i++ {
				d.Rewind()
				for {
					f, _, _ := d.Next()
					if f == nil {
						break
					}
					frames++
				}
			}
			if frames > 0 {
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(frames), "ns/frame")
			}
		})
	}
}

// FuzzAnimDecoder: the incremental decoder against DecodeAllBytes on
// arbitrary input, with the limit profiles of FuzzDecodeAll (no panic
// recovery: a decoder panic fails the run).
func FuzzAnimDecoder(f *testing.F) {
	for i, d := range fuzzSeeds(f) {
		f.Add(byte(i%len(fuzzAllLimits)), d)
	}
	recoverPanics = false
	f.Fuzz(func(t *testing.T, sel byte, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		// three passes over at most 16 MiB of composed frames, besides
		// the frames of DecodeAllBytes they are compared with
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Alloc: 480 << 20}, func() {
			o := Options{
				Limits:            fuzzAllLimits[int(sel)%len(fuzzAllLimits)],
				StrictCRC:         sel&0x10 != 0,
				NoFancyUpsampling: sel&0x20 != 0,
			}
			checkAnimDecoder(t, "fuzz", data, o)
		}, sel, data)
	})
}
