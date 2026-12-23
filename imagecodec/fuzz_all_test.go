package imagecodec

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/iotest"

	"browser/internal/fuzzcheck"
)

// fuzzSeeds returns the test corpus (files up to 256 KiB) in a stable
// order, animations first.
func fuzzSeeds(t testing.TB) [][]byte {
	var anim, rest []string
	files := map[string][]byte{}
	filepath.Walk("testdata", func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || strings.Contains(p, string(filepath.Separator)+"fuzz"+string(filepath.Separator)) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		switch ext {
		case ".png", ".apng", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".ico", ".cur", ".avif":
		default:
			return nil
		}
		if strings.HasSuffix(p, ".ref.png") || strings.Contains(p, ".coal.") || strings.Contains(p, "/ref/") ||
			strings.Contains(p, ".reference.") || info.Size() > 256<<10 {
			return nil
		}
		// Decoded reference frames (name.fN.png) are plain PNGs.
		if b := filepath.Base(p); len(b) > 7 && strings.Contains(b, ".f") && ext == ".png" && strings.Count(b, ".") >= 2 {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		files[p] = b
		if ext == ".gif" || ext == ".apng" || strings.Contains(p, "anim") || bytes.Contains(b, []byte("acTL")) || bytes.Contains(b, []byte("ANMF")) {
			anim = append(anim, p)
		} else {
			rest = append(rest, p)
		}
		return nil
	})
	sort.Strings(anim)
	sort.Strings(rest)
	var out [][]byte
	for _, p := range append(anim, rest...) {
		out = append(out, files[p])
	}
	out = append(out,
		reviewGIF(4, 4, []reviewGIFFrame{{0, 0, 4, 4, 1}, {60000, 60000, 2, 2, 2}, {2, 2, 9, 9, 3}}),
		reviewGIF(8, 8, []reviewGIFFrame{{0, 0, 8, 8, 0}, {1, 1, 3, 3, 1}, {2, 2, 4, 4, 2}, {0, 0, 2, 2, 3}}),
		reviewAPNG(5, 4, []reviewFcTL{{0, 5, 4, 0, 0, 0, 0}, {1, 2, 2, 3, 2, 1, 1}, {3, 5, 4, 0, 0, 2, 0}}),
	)
	return out
}

// fuzzAllLimits are the limit profiles FuzzDecodeAll picks from: tight
// enough that the fuzzer hits the frame and pixel budgets often.
var fuzzAllLimits = []Limits{
	{MaxPixels: 1 << 20, MaxWidth: 2048, MaxHeight: 2048, MaxFrames: 20, MaxTotalFramePixels: 1 << 22},
	{MaxPixels: 1 << 12, MaxWidth: 256, MaxHeight: 256, MaxFrames: 4, MaxTotalFramePixels: 1 << 13},
	{MaxPixels: 1 << 16, MaxWidth: 1 << 16, MaxHeight: 1 << 16, MaxFrames: 64, MaxTotalFramePixels: 1 << 18},
	{MaxPixels: 1 << 20, MaxWidth: 4096, MaxHeight: 64, MaxFrames: 2, MaxTotalFramePixels: 1 << 21, MaxInputBytes: 1 << 12},
}

// FuzzDecodeAll targets the animation paths (APNG, GIF, animated WebP; still
// images as one frame) and checks the limit invariants on every result,
// partial ones included. The streaming entry point must agree with the
// in-memory one. sel picks the limit profile and decode options.
func FuzzDecodeAll(f *testing.F) {
	for i, d := range fuzzSeeds(f) {
		f.Add(byte(i%len(fuzzAllLimits)), d)
	}
	recoverPanics = false
	f.Fuzz(func(t *testing.T, sel byte, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		// Memory use must stay proportional to the limits (at most 16 MiB of
		// composed frames for the largest profile).
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Alloc: 160 << 20}, func() {
			o := Options{
				Limits:            fuzzAllLimits[int(sel)%len(fuzzAllLimits)],
				StrictCRC:         sel&0x10 != 0,
				NoFancyUpsampling: sel&0x20 != 0,
			}
			l := o.Limits.Normalize()
			a, af, aerr := DecodeAllBytes(data, o)
			if aerr == nil && a == nil {
				t.Fatal("DecodeAllBytes: nil animation without error")
			}
			if a != nil {
				reviewCheckAnimation(t, "DecodeAllBytes "+af, a, l)
				if a.LoopCount < -1 {
					t.Fatalf("%s: loop count %d", af, a.LoopCount)
				}
			}
			if int64(len(data)) > l.MaxInputBytes && (a != nil || !errors.Is(aerr, ErrLimit)) {
				t.Fatalf("input of %d bytes over MaxInputBytes %d accepted (%v)", len(data), l.MaxInputBytes, aerr)
			}
			if aerr == nil && af != FormatICO {
				cfg, _, cerr := DecodeConfigOptions(bytes.NewReader(data), o)
				if cerr != nil {
					t.Fatalf("%s: DecodeAll succeeded but DecodeConfig failed: %v", af, cerr)
				}
				if cfg.Width != a.Width || cfg.Height != a.Height {
					t.Fatalf("%s: animation %dx%d vs config %dx%d", af, a.Width, a.Height, cfg.Width, cfg.Height)
				}
			}
			// Streaming entry point, with short reads.
			var r = iotest.HalfReader(bytes.NewReader(data))
			b, berr := DecodeAllOptions(r, o)
			if (a == nil) != (b == nil) || (aerr == nil) != (berr == nil) {
				t.Fatalf("DecodeAllOptions (%v, %v) disagrees with DecodeAllBytes (%v, %v)", b != nil, berr, a != nil, aerr)
			}
			if b != nil {
				reviewCheckAnimation(t, "DecodeAllOptions", b, l)
				if len(b.Frames) != len(a.Frames) || b.Width != a.Width || b.Height != a.Height || b.LoopCount != a.LoopCount {
					t.Fatalf("DecodeAllOptions %d frames %dx%d loop %d vs DecodeAllBytes %d frames %dx%d loop %d",
						len(b.Frames), b.Width, b.Height, b.LoopCount, len(a.Frames), a.Width, a.Height, a.LoopCount)
				}
				for i := range b.Frames {
					if !bytes.Equal(b.Frames[i].Pix, a.Frames[i].Pix) || b.Delays[i] != a.Delays[i] {
						t.Fatalf("frame %d differs between DecodeAllOptions and DecodeAllBytes (not deterministic)", i)
					}
				}
			}
		}, sel, data)
	})
}

var fuzzFormats = []string{FormatPNG, FormatJPEG, FormatGIF, FormatWebP, FormatBMP, FormatICO, FormatAVIF}

// FuzzFormatEntryPoints calls one format decoder's config/decode/all/
// orientation entry points directly (no sniffing, no panic recovery), so
// each decoder also sees inputs that do not carry its signature, and checks
// the same invariants as FuzzReviewInvariants.
func FuzzFormatEntryPoints(f *testing.F) {
	for _, d := range fuzzSeeds(f) {
		if len(d) > 64<<10 {
			continue
		}
		k := 0
		for i, n := range fuzzFormats {
			if n == Sniff(d) {
				k = i
			}
		}
		f.Add(byte(k), d)
	}
	f.Fuzz(func(t *testing.T, sel byte, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Alloc: 160 << 20}, func() {
			name := fuzzFormats[int(sel)%len(fuzzFormats)]
			c := codecs[name]
			o := Options{Limits: fuzzAllLimits[int(sel>>4)%len(fuzzAllLimits)]}.Norm()
			o.StrictCRC = sel&0x08 != 0
			l := o.Limits
			cfg, cerr := c.config(data, o)
			if cerr == nil && (cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > l.MaxWidth || cfg.Height > l.MaxHeight ||
				int64(cfg.Width)*int64(cfg.Height) > l.MaxPixels || cfg.ColorModel == nil) {
				t.Fatalf("%s config %dx%d violates limits", name, cfg.Width, cfg.Height)
			}
			m, err := c.decode(data, o)
			if err == nil && m == nil {
				t.Fatalf("%s decode: nil image without error", name)
			}
			if m != nil {
				reviewCheckImage(t, name+" decode", m, l)
			}
			a, aerr := c.all(data, o)
			if aerr == nil && a == nil {
				t.Fatalf("%s all: nil animation without error", name)
			}
			if a != nil {
				// Still-image decoders are not charged against
				// MaxTotalFramePixels (DecodeAllBytes enforces it), so check
				// the per-frame limits only.
				ll := l
				ll.MaxTotalFramePixels = int64(len(a.Frames)) * int64(l.MaxPixels)
				reviewCheckAnimation(t, name+" all", a, ll)
			}
			if o := c.orient(data); o < 1 || o > 8 {
				t.Fatalf("%s orientation %d", name, o)
			}
		}, sel, data)
	})
}
