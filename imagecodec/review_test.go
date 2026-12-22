package imagecodec

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"hash/fnv"
	"image"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
)

// Security review regression tests and fuzzers for the public entry
// points. Format-specific crafted inputs live in the internal packages'
// review_test.go files.

// reviewCheckImage verifies that a decoded image is internally consistent:
// at the origin, within the limits, and with a pixel buffer that covers its
// bounds, so that callers indexing Pix by Stride cannot go out of range.
func reviewCheckImage(t testing.TB, what string, m image.Image, l Limits) {
	t.Helper()
	b := m.Bounds()
	if b.Min != (image.Point{}) || b.Dx() <= 0 || b.Dy() <= 0 {
		t.Fatalf("%s: bad bounds %v", what, b)
	}
	if b.Dx() > l.MaxWidth || b.Dy() > l.MaxHeight || int64(b.Dx())*int64(b.Dy()) > l.MaxPixels {
		t.Fatalf("%s: image %v exceeds limits", what, b)
	}
	var pix, stride, bpp int
	switch p := m.(type) {
	case *image.NRGBA:
		pix, stride, bpp = len(p.Pix), p.Stride, 4
	case *image.RGBA:
		pix, stride, bpp = len(p.Pix), p.Stride, 4
		for i := 0; i+3 < len(p.Pix) && i < 4*b.Dx(); i += 4 {
			if a := p.Pix[i+3]; p.Pix[i] > a || p.Pix[i+1] > a || p.Pix[i+2] > a {
				t.Fatalf("%s: RGBA pixel %v is not premultiplied", what, p.Pix[i:i+4])
			}
		}
	case *image.NRGBA64:
		pix, stride, bpp = len(p.Pix), p.Stride, 8
	case *image.RGBA64:
		pix, stride, bpp = len(p.Pix), p.Stride, 8
	case *image.Gray:
		pix, stride, bpp = len(p.Pix), p.Stride, 1
	case *image.Gray16:
		pix, stride, bpp = len(p.Pix), p.Stride, 2
	case *image.Paletted:
		pix, stride, bpp = len(p.Pix), p.Stride, 1
		if len(p.Palette) == 0 || len(p.Palette) > 256 {
			t.Fatalf("%s: palette of %d colors", what, len(p.Palette))
		}
		for y := 0; y < b.Dy(); y++ {
			for _, v := range p.Pix[y*p.Stride : y*p.Stride+b.Dx()] {
				if int(v) >= len(p.Palette) {
					t.Fatalf("%s: palette index %d out of range (%d colors)", what, v, len(p.Palette))
				}
			}
		}
	default:
		t.Fatalf("%s: unexpected image type %T", what, m)
	}
	if stride < bpp*b.Dx() || pix < (b.Dy()-1)*stride+bpp*b.Dx() {
		t.Fatalf("%s: %T has %d pixel bytes, stride %d, for %v", what, m, pix, stride, b)
	}
}

// reviewCheckAnimation verifies an Animation against the limits it was
// decoded with.
func reviewCheckAnimation(t testing.TB, what string, a *Animation, l Limits) {
	t.Helper()
	if len(a.Frames) == 0 || len(a.Frames) != len(a.Delays) {
		t.Fatalf("%s: %d frames, %d delays", what, len(a.Frames), len(a.Delays))
	}
	if len(a.Frames) > l.MaxFrames {
		t.Fatalf("%s: %d frames exceed MaxFrames %d", what, len(a.Frames), l.MaxFrames)
	}
	if a.Width <= 0 || a.Height <= 0 || a.Width > l.MaxWidth || a.Height > l.MaxHeight || int64(a.Width)*int64(a.Height) > l.MaxPixels {
		t.Fatalf("%s: canvas %dx%d exceeds limits", what, a.Width, a.Height)
	}
	if px := int64(len(a.Frames)) * int64(a.Width) * int64(a.Height); px > l.MaxTotalFramePixels {
		t.Fatalf("%s: %d frames of %dx%d = %d pixels exceed MaxTotalFramePixels %d", what, len(a.Frames), a.Width, a.Height, px, l.MaxTotalFramePixels)
	}
	want := image.Rect(0, 0, a.Width, a.Height)
	for i, f := range a.Frames {
		if f == nil || f.Rect != want || f.Stride != 4*a.Width || len(f.Pix) != 4*a.Width*a.Height {
			t.Fatalf("%s: frame %d is not a full %v canvas", what, i, want)
		}
		if a.Delays[i] < 0 {
			t.Fatalf("%s: frame %d has negative delay", what, i)
		}
	}
}

// FuzzReviewInvariants checks what callers rely on rather than only the
// absence of panics: every returned image and animation is internally
// consistent and within the limits, partial results included.
func FuzzReviewInvariants(f *testing.F) {
	for _, d := range corpus(f) {
		if len(d) < 32<<10 {
			f.Add(d)
		}
	}
	f.Add(reviewGIF(4, 4, []reviewGIFFrame{{0, 0, 4, 4, 1}, {60000, 60000, 2, 2, 2}, {2, 2, 9, 9, 3}}))
	f.Add(reviewAPNG(5, 4, []reviewFcTL{{0, 5, 4, 0, 0, 0, 0}, {1, 2, 2, 3, 2, 1, 1}, {3, 5, 4, 0, 0, 2, 0}}))
	recoverPanics = false
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			o := Options{Limits: Limits{MaxPixels: 1 << 20, MaxWidth: 2048, MaxHeight: 2048, MaxFrames: 20, MaxTotalFramePixels: 1 << 22}}
			l := o.Limits.Normalize()
			cfg, cf, cerr := DecodeConfigOptions(bytes.NewReader(data), o)
			if cerr == nil && (cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > l.MaxWidth || cfg.Height > l.MaxHeight ||
				int64(cfg.Width)*int64(cfg.Height) > l.MaxPixels || cfg.ColorModel == nil) {
				t.Fatalf("config %dx%d (%s) violates limits", cfg.Width, cfg.Height, cf)
			}
			m, mf, err := DecodeBytes(data, o)
			if err == nil && m == nil {
				t.Fatal("DecodeBytes: nil image without error")
			}
			if m != nil {
				reviewCheckImage(t, "DecodeBytes "+mf, m, l)
				if cerr == nil && mf != FormatICO && (m.Bounds().Dx() != cfg.Width || m.Bounds().Dy() != cfg.Height) {
					t.Fatalf("%s: image %v vs config %dx%d", mf, m.Bounds(), cfg.Width, cfg.Height)
				}
			}
			a, af, aerr := DecodeAllBytes(data, o)
			if aerr == nil && a == nil {
				t.Fatal("DecodeAllBytes: nil animation without error")
			}
			if a != nil {
				reviewCheckAnimation(t, "DecodeAllBytes "+af, a, l)
			}
			if o := Orientation(data); o < 1 || o > 8 {
				t.Fatalf("orientation %d", o)
			}
		}, data)
	})
}

// TestReviewConcurrentDecode decodes the whole corpus from several
// goroutines at once and compares every result with a sequential decode.
// Run with -race: the decoders must not share mutable state.
func TestReviewConcurrentDecode(t *testing.T) {
	files := corpus(t)
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	digest := func(data []byte) uint64 {
		h := fnv.New64a()
		m, f, err := DecodeBytes(data, Options{})
		h.Write([]byte(f))
		if err != nil {
			h.Write([]byte(err.Error()))
		}
		if m != nil {
			h.Write(reviewFlatten(m).Pix)
		}
		a, _, err := DecodeAllBytes(data, Options{})
		if err != nil {
			h.Write([]byte(err.Error()))
		}
		if a != nil {
			for _, fr := range a.Frames {
				h.Write(fr.Pix)
			}
		}
		cfg, _, _ := DecodeConfig(bytes.NewReader(data), Limits{})
		binary.Write(h, binary.LittleEndian, [3]int64{int64(cfg.Width), int64(cfg.Height), int64(Orientation(data))})
		return h.Sum64()
	}
	want := make([]uint64, len(names))
	for i, n := range names {
		want[i] = digest(files[n])
	}
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan string, workers*len(names))
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for k := range names {
				i := (k*7 + w*13) % len(names) // different order per worker
				if got := digest(files[names[i]]); got != want[i] {
					errs <- names[i]
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for n := range errs {
		t.Errorf("%s: concurrent decode differs from sequential decode", n)
	}
}

// reviewFlatten converts any decoded image to RGBA bytes for comparison.
func reviewFlatten(m image.Image) *image.RGBA {
	b := m.Bounds()
	out := image.NewRGBA(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			out.Set(x, y, m.At(x, y))
		}
	}
	return out
}

// --- crafted animations -------------------------------------------------

type reviewGIFFrame struct{ x, y, w, h, disposal int }

// reviewGIF builds a GIF with a 4-color global table whose frames are
// filled with color 1 (LZW: clear, w*h literals, end).
func reviewGIF(sw, sh int, frames []reviewGIFFrame) []byte {
	le := func(v int) []byte { return []byte{byte(v), byte(v >> 8)} }
	out := []byte("GIF89a")
	out = append(out, le(sw)...)
	out = append(out, le(sh)...)
	out = append(out, 0x81, 0, 0) // global table, 4 entries
	out = append(out, 0, 0, 0, 255, 0, 0, 0, 255, 0, 0, 0, 255)
	for _, fr := range frames {
		out = append(out, 0x21, 0xf9, 4, byte(fr.disposal<<2), 1, 0, 0, 0)
		out = append(out, 0x2c)
		out = append(out, le(fr.x)...)
		out = append(out, le(fr.y)...)
		out = append(out, le(fr.w)...)
		out = append(out, le(fr.h)...)
		out = append(out, 0, 2) // no local table; LZW code size 2
		// 3-bit codes; a clear code before every literal keeps the width
		// fixed.
		var bits []byte
		var acc uint32
		var n uint
		put := func(c uint32) {
			acc |= c << n
			n += 3
			for n >= 8 {
				bits = append(bits, byte(acc))
				acc >>= 8
				n -= 8
			}
		}
		for i := 0; i < fr.w*fr.h && i < 4096; i++ {
			put(4)
			put(1)
		}
		put(5)
		if n > 0 {
			bits = append(bits, byte(acc))
		}
		for len(bits) > 0 {
			k := len(bits)
			if k > 255 {
				k = 255
			}
			out = append(out, byte(k))
			out = append(out, bits[:k]...)
			bits = bits[k:]
		}
		out = append(out, 0)
	}
	return append(out, 0x3b)
}

type reviewFcTL struct{ x, w, h, y, dispose, blend, skipSeq int }

func reviewPNGChunk(typ string, body []byte) []byte {
	out := make([]byte, 8, 12+len(body))
	binary.BigEndian.PutUint32(out, uint32(len(body)))
	copy(out[4:], typ)
	out = append(out, body...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[4:]))
}

// reviewZlibStored wraps raw in a stored-block zlib stream.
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

// reviewAPNG builds an 8-bit gray APNG of w×h whose frames are described by
// fcs (the first one is carried by IDAT). skipSeq adds to the sequence
// number to produce out-of-order streams.
func reviewAPNG(w, h int, fcs []reviewFcTL) []byte {
	out := []byte("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr, uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8] = 8
	out = append(out, reviewPNGChunk("IHDR", ihdr)...)
	actl := make([]byte, 8)
	binary.BigEndian.PutUint32(actl, uint32(len(fcs)))
	out = append(out, reviewPNGChunk("acTL", actl)...)
	seq := 0
	pixels := func(fw, fh int) []byte {
		if fw <= 0 || fh <= 0 || fw*fh > 4096 {
			fw, fh = 1, 1
		}
		raw := make([]byte, fh*(fw+1))
		for i := range raw {
			raw[i] = byte(40 * (i % (fw + 1)))
		}
		for y := 0; y < fh; y++ {
			raw[y*(fw+1)] = 0
		}
		return reviewZlibStored(raw)
	}
	for i, fc := range fcs {
		b := make([]byte, 26)
		binary.BigEndian.PutUint32(b, uint32(seq+fc.skipSeq))
		seq++
		binary.BigEndian.PutUint32(b[4:], uint32(fc.w))
		binary.BigEndian.PutUint32(b[8:], uint32(fc.h))
		binary.BigEndian.PutUint32(b[12:], uint32(fc.x))
		binary.BigEndian.PutUint32(b[16:], uint32(fc.y))
		binary.BigEndian.PutUint16(b[20:], 1)
		binary.BigEndian.PutUint16(b[22:], 10)
		b[24], b[25] = byte(fc.dispose), byte(fc.blend)
		out = append(out, reviewPNGChunk("fcTL", b)...)
		if i == 0 {
			out = append(out, reviewPNGChunk("IDAT", pixels(w, h))...)
			continue
		}
		fd := binary.BigEndian.AppendUint32(nil, uint32(seq))
		seq++
		out = append(out, reviewPNGChunk("fdAT", append(fd, pixels(fc.w, fc.h)...))...)
	}
	return append(out, reviewPNGChunk("IEND", nil)...)
}

// TestReviewAnimationLimits exercises the DecodeAll limits with crafted
// GIF and APNG streams: frame count, total composed pixels, and frames
// placed (partly) outside the canvas.
func TestReviewAnimationLimits(t *testing.T) {
	norm := func(l Limits) Limits { return l.Normalize() }

	// Frame count: frames within the limit are returned with ErrLimit.
	var many []reviewGIFFrame
	for i := 0; i < 40; i++ {
		many = append(many, reviewGIFFrame{i % 3, i % 2, 2, 2, i % 4})
	}
	l := Limits{MaxFrames: 7}
	a, _, err := DecodeAllBytes(reviewGIF(4, 4, many), Options{Limits: l})
	if a == nil || len(a.Frames) != 7 || !errors.Is(err, ErrLimit) {
		t.Fatalf("frame limit: %v frames, err %v", a, err)
	}
	reviewCheckAnimation(t, "gif frame limit", a, norm(l))

	// Total composed pixels: 40 frames on a 64x64 canvas with room for 5.
	l = Limits{MaxTotalFramePixels: 5*64*64 + 100}
	a, _, err = DecodeAllBytes(reviewGIF(64, 64, many), Options{Limits: l})
	if a == nil || len(a.Frames) != 5 || !errors.Is(err, ErrLimit) {
		t.Fatalf("pixel budget: err %v", err)
	}
	reviewCheckAnimation(t, "gif pixel budget", a, norm(l))

	// Frames outside / larger than the canvas are clipped, with every
	// disposal method.
	var wild []reviewGIFFrame
	for d := 0; d < 4; d++ {
		wild = append(wild,
			reviewGIFFrame{0, 0, 8, 8, d},
			reviewGIFFrame{7, 7, 60, 60, d},       // overhangs
			reviewGIFFrame{65535, 65535, 3, 3, d}, // entirely outside
			reviewGIFFrame{8, 0, 1, 1, d},         // just outside
			reviewGIFFrame{0, 0, 64, 64, d},       // larger than the canvas
			reviewGIFFrame{3, 3, 0, 5, d},         // empty
			reviewGIFFrame{0, 65535, 65535, 1, d}) // wider than MaxWidth
	}
	a, _, err = DecodeAllBytes(reviewGIF(8, 8, wild), Options{})
	if a == nil {
		t.Fatalf("clipped frames: %v", err)
	}
	reviewCheckAnimation(t, "gif clipped", a, DefaultLimits())
	if len(a.Frames) < 6 || !errors.Is(err, ErrLimit) {
		// The 7th frame is 65535 wide: over MaxWidth, reported as a limit.
		t.Fatalf("clipped frames: %d frames, err %v", len(a.Frames), err)
	}
	// A first frame far outside the screen would enlarge the canvas beyond
	// the limits: rejected before any allocation.
	if a, _, err := DecodeAllBytes(reviewGIF(8, 8, []reviewGIFFrame{{60000, 60000, 3, 3, 0}}), Options{}); a != nil || !errors.Is(err, ErrLimit) {
		t.Fatalf("first frame outside: %v, %v", a, err)
	}

	// APNG: frames whose rectangles leave the canvas, zero-sized frames and
	// out-of-order sequence numbers end the animation; nothing is drawn
	// outside the canvas.
	for i, fcs := range [][]reviewFcTL{
		{{0, 6, 5, 0, 0, 0, 0}, {1, 6, 5, 0, 0, 1, 0}},           // x+w > canvas
		{{0, 6, 5, 0, 0, 0, 0}, {0, 6, 5, 1, 1, 1, 0}},           // y+h > canvas
		{{0, 6, 5, 0, 0, 0, 0}, {0xfffffff0, 32, 1, 0, 0, 0, 0}}, // 32-bit wrap of x+w
		{{0, 6, 5, 0, 0, 0, 0}, {0, 0, 5, 0, 0, 0, 0}},           // zero width
		{{0, 6, 5, 0, 0, 0, 0}, {2, 2, 2, 2, 2, 1, 5}},           // sequence gap
		{{0, 6, 5, 0, 2, 0, 0}, {5, 1, 1, 4, 2, 1, 0}, {0, 6, 5, 0, 1, 1, 0}, {3, 3, 3, 2, 2, 0, 0}},
	} {
		data := reviewAPNG(6, 5, fcs)
		a, _, err := DecodeAllBytes(data, Options{})
		if a == nil {
			t.Fatalf("apng %d: %v", i, err)
		}
		reviewCheckAnimation(t, "apng", a, DefaultLimits())
		if i < 5 && len(a.Frames) != 1 {
			t.Errorf("apng %d: %d frames, want 1 (invalid second fcTL)", i, len(a.Frames))
		}
		if i == 5 && (len(a.Frames) != 4 || err != nil) {
			t.Errorf("apng %d: %d frames, err %v", i, len(a.Frames), err)
		}
		l := Limits{MaxTotalFramePixels: 2 * 6 * 5}
		if a, _, err := DecodeAllBytes(data, Options{Limits: l}); a != nil {
			reviewCheckAnimation(t, "apng budget", a, norm(l))
			if i == 5 && !errors.Is(err, ErrLimit) {
				t.Errorf("apng %d: budget not reported: %v", i, err)
			}
		}
	}
}

// TestReviewStillImageFrameBudget: MaxTotalFramePixels bounds the pixels of
// the frames DecodeAll returns. Animated formats enforced it, but a still
// image (any format) was wrapped into a one-frame Animation without
// consulting it, so a caller that lowered MaxTotalFramePixels below
// MaxPixels got frames larger than the limit it had set.
func TestReviewStillImageFrameBudget(t *testing.T) {
	still := reviewAPNG(40, 30, nil)[:0]
	still = append(still, "\x89PNG\r\n\x1a\n"...)
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr, 40)
	binary.BigEndian.PutUint32(ihdr[4:], 30)
	ihdr[8] = 8
	still = append(still, reviewPNGChunk("IHDR", ihdr)...)
	still = append(still, reviewPNGChunk("IDAT", reviewZlibStored(make([]byte, 30*41)))...)
	still = append(still, reviewPNGChunk("IEND", nil)...)

	if a, _, err := DecodeAllBytes(still, Options{}); err != nil || a == nil || len(a.Frames) != 1 {
		t.Fatalf("still png: %v", err)
	}
	inputs := map[string][]byte{"png": still, "gif": reviewGIF(40, 30, []reviewGIFFrame{{0, 0, 40, 30, 0}})}
	files := corpus(t)
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		d := files[n]
		key := Sniff(d)
		if a, _, err := DecodeAllBytes(d, Options{}); err != nil || a == nil || a.Width*a.Height <= 64 {
			continue
		} else if len(a.Frames) > 1 {
			key += "-animated"
		}
		if _, ok := inputs[key]; !ok {
			inputs[key] = d
		}
	}
	for _, key := range []string{"jpeg", "bmp", "ico", "webp", "webp-animated", "png-animated", "gif-animated"} {
		if inputs[key] == nil {
			t.Errorf("no %s file in the corpus", key)
		}
	}
	for name, d := range inputs {
		l := Limits{MaxTotalFramePixels: 64}
		a, _, err := DecodeAllBytes(d, Options{Limits: l})
		if a != nil {
			t.Errorf("%s: DecodeAll returned %d frame(s) of %dx%d with MaxTotalFramePixels=64", name, len(a.Frames), a.Width, a.Height)
		}
		if !errors.Is(err, ErrLimit) {
			t.Errorf("%s: err %v, want ErrLimit", name, err)
		}
		// The first-frame API is not subject to the animation budget.
		if m, _, err := DecodeBytes(d, Options{Limits: l}); m == nil || err != nil {
			t.Errorf("%s: DecodeBytes: %v", name, err)
		}
	}
}

// reviewPNG16 builds a w×h 16-bit PNG of the given color type whose IDAT
// holds only the first row (the rest is missing: a partial image).
func reviewPNG16(w, h int, ct byte, channels int) []byte {
	out := []byte("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr, uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8], ihdr[9] = 16, ct
	out = append(out, reviewPNGChunk("IHDR", ihdr)...)
	row := make([]byte, 1+2*channels*w)
	for i := 1; i < len(row); i++ {
		row[i] = byte(i * 7)
	}
	out = append(out, reviewPNGChunk("IDAT", reviewZlibStored(row))...)
	return append(out, reviewPNGChunk("IEND", nil)...)
}

// TestReviewDecodeAll16BitCost: DecodeAll converts still images to RGBA
// frames. The 16-bit PNG types had no fast path and went through
// image.Image.At for every pixel, so a few kilobytes of 16-bit PNG at the
// maximum canvas size cost seconds in DecodeAll (set REVIEW_SLOW=1 to time
// it at the default limits). The conversion itself is checked against the
// generic path in internal/common.
func TestReviewDecodeAll16BitCost(t *testing.T) {
	w, h := 1000, 1000
	if os.Getenv("REVIEW_SLOW") != "" {
		w, h = 8000, 8000
	}
	for _, c := range []struct {
		name string
		ct   byte
		ch   int
	}{{"gray16", 0, 1}, {"rgb16", 2, 3}, {"rgba16", 6, 4}} {
		data := reviewPNG16(w, h, c.ct, c.ch)
		st := time.Now()
		a, _, err := DecodeAllBytes(data, Options{})
		el := time.Since(st)
		if a == nil || !errors.Is(err, ErrTruncated) {
			t.Fatalf("%s: %v", c.name, err)
		}
		reviewCheckAnimation(t, c.name, a, DefaultLimits())
		t.Logf("%s %dx%d, %d input bytes: DecodeAll %v (%.1f ns/pixel)", c.name, w, h, len(data), el, float64(el.Nanoseconds())/float64(w*h))
	}
}
