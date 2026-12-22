package bmp

import (
	"encoding/binary"
	"errors"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

// icoDIB32 returns an ICO payload: a 40-byte BITMAPINFOHEADER for a w×h
// 32-bit icon (stored height doubled for the AND mask) followed by `rows`
// rows of opaque pixels.
func icoDIB32(w, h, rows int) []byte {
	b := make([]byte, 40, 40+4*w*rows)
	binary.LittleEndian.PutUint32(b[0:], 40)
	binary.LittleEndian.PutUint32(b[4:], uint32(w))
	binary.LittleEndian.PutUint32(b[8:], uint32(2*h))
	binary.LittleEndian.PutUint16(b[12:], 1)
	binary.LittleEndian.PutUint16(b[14:], 32)
	for i := 0; i < 4*w*rows; i++ {
		b = append(b, 0xff)
	}
	return b
}

// icoSharing builds an ICO whose n directory entries all reference the
// same payload.
func icoSharing(n int, payload []byte) []byte {
	out := []byte{0, 0, 1, 0, byte(n), byte(n >> 8)}
	off := 6 + 16*n
	for i := 0; i < n; i++ {
		e := make([]byte, 16)
		binary.LittleEndian.PutUint16(e[4:], 1)
		binary.LittleEndian.PutUint16(e[6:], 32)
		binary.LittleEndian.PutUint32(e[8:], uint32(len(payload)))
		binary.LittleEndian.PutUint32(e[12:], uint32(off))
		out = append(out, e...)
	}
	return append(out, payload...)
}

// TestReviewICOFallbackAmplification: directory entries may alias the same
// payload, and DecodeICO falls back to the next entry whenever one yields
// only a partial image. Before the fix a file with 16 entries pointing at
// one truncated large bitmap was decoded 16 times in full (16 canvas
// allocations plus the per-pixel passes), i.e. a 16x multiplier on the
// per-image pixel limit from a few hundred bytes. Fallback work is now
// bounded by Limits.MaxPixels in total.
func TestReviewICOFallbackAmplification(t *testing.T) {
	const w, h = 2000, 2000
	data := icoSharing(maxICOAttempts, icoDIB32(w, h, 1))
	o := common.Options{Limits: common.Limits{MaxPixels: w * h}}.Norm()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	m, err := DecodeICO(data, o)
	runtime.ReadMemStats(&after)
	if m == nil || !errors.Is(err, common.ErrTruncated) {
		t.Fatalf("want partial image + ErrTruncated, got %v, %v", m != nil, err)
	}
	if m.Bounds() != image.Rect(0, 0, w, h) {
		t.Fatalf("bounds %v", m.Bounds())
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	canvas := uint64(4 * w * h)
	t.Logf("%d input bytes, %d MiB allocated (%.1f canvases)", len(data), alloc>>20, float64(alloc)/float64(canvas))
	if alloc > 3*canvas {
		t.Fatalf("allocated %d bytes = %.1f canvases: every aliased entry was decoded", alloc, float64(alloc)/float64(canvas))
	}

	// Fallback itself must keep working: a broken preferred entry followed
	// by a good smaller one yields the good one.
	good := icoDIB32(4, 4, 4)
	good = append(good, make([]byte, 4*4)...) // AND mask
	bad := icoDIB32(8, 8, 1)                  // truncated
	file := []byte{0, 0, 1, 0, 2, 0}
	dir := func(wh byte, size, off int) []byte {
		e := make([]byte, 16)
		e[0], e[1] = wh, wh
		binary.LittleEndian.PutUint16(e[4:], 1)
		binary.LittleEndian.PutUint16(e[6:], 32)
		binary.LittleEndian.PutUint32(e[8:], uint32(size))
		binary.LittleEndian.PutUint32(e[12:], uint32(off))
		return e
	}
	file = append(file, dir(8, len(bad), 6+32)...)
	file = append(file, dir(4, len(good), 6+32+len(bad))...)
	file = append(file, bad...)
	file = append(file, good...)
	m, err = DecodeICO(file, opts())
	if err != nil || m == nil || m.Bounds().Dx() != 4 {
		t.Fatalf("fallback: %v, %v", m, err)
	}
}

// FuzzICODir targets the ICO directory: the fuzzer controls raw directory
// entries (sizes, offsets, depths; offsets are folded into the file so
// that entries alias, overlap and truncate payloads) and one payload that
// follows the directory.
func FuzzICODir(f *testing.F) {
	f.Add([]byte{16, 16, 0, 0, 1, 0, 32, 0, 0xff, 0xff, 0, 0, 0, 0, 0, 0}, icoDIB32(4, 4, 4), false)
	f.Add([]byte{0, 0, 0, 0, 1, 0, 32, 0, 60, 0, 0, 0, 0, 0, 0, 0, 2, 2, 0, 0, 1, 0, 8, 0, 44, 0, 0, 0, 3, 0, 0, 0}, icoDIB32(2, 3, 1), true)
	if d, err := os.ReadFile(filepath.Join(testdata, "pil_bmp.ico")); err == nil && len(d) > 6+16 {
		n := int(binary.LittleEndian.Uint16(d[4:]))
		if 6+16*n < len(d) {
			f.Add(d[6:6+16*n], d[6+16*n:], false)
		}
	}
	files, _ := filepath.Glob(filepath.Join(testdata, "*.bmp"))
	for i, fn := range files {
		if d, err := os.ReadFile(fn); err == nil && len(d) > 14 && len(d) < 8<<10 && i < 12 {
			// A BMP minus its file header is close to an ICO payload.
			f.Add([]byte{0, 0, 0, 0, 1, 0, 0, 0, 0xff, 0xff, 0xff, 0x7f, 0, 0, 0, 0}, d[14:], false)
		}
	}
	f.Add([]byte{1, 1, 0, 0, 1, 0, 32, 0, 0xff, 0xff, 0, 0, 0, 0, 0, 0}, []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), true)
	f.Fuzz(func(t *testing.T, dir, payload []byte, cur bool) {
		fuzzcheck.Run(t, func() {
			n := len(dir) / 16
			if n == 0 || n > 64 || len(payload) > 64<<10 {
				return
			}
			typ := byte(1)
			if cur {
				typ = 2
			}
			data := []byte{0, 0, typ, 0, byte(n), 0}
			total := 6 + 16*n + len(payload)
			for i := 0; i < n; i++ {
				e := append([]byte(nil), dir[16*i:16*i+16]...)
				// Fold most offsets into the file (keep some out of range).
				if off := binary.LittleEndian.Uint32(e[12:]); off&0x80000000 == 0 {
					binary.LittleEndian.PutUint32(e[12:], uint32(6+16*n)+off%uint32(len(payload)+1))
				}
				data = append(data, e...)
			}
			data = append(data, payload...)
			if len(data) != total {
				t.Fatal("builder")
			}
			o := fuzzOpts()
			cfg, cerr := DecodeICOConfig(data, o)
			if cerr == nil && (cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > o.Limits.MaxWidth || cfg.Height > o.Limits.MaxHeight ||
				int64(cfg.Width)*int64(cfg.Height) > o.Limits.MaxPixels) {
				t.Fatalf("config %dx%d violates limits", cfg.Width, cfg.Height)
			}
			m, err := DecodeICO(data, o)
			if err == nil && m == nil {
				t.Fatal("nil image without error")
			}
			if m != nil {
				checkImage(t, m, o.Limits)
			}
			a, aerr := DecodeICOAll(data, o)
			if (a == nil) != (m == nil) {
				t.Fatalf("DecodeICOAll %v (%v) vs DecodeICO %v (%v)", a != nil, aerr, m != nil, err)
			}
			if a != nil && (len(a.Frames) != 1 || a.Frames[0].Rect != image.Rect(0, 0, a.Width, a.Height) || a.Frames[0].Rect != m.Bounds()) {
				t.Fatalf("animation frame inconsistent with image %v", m.Bounds())
			}
		}, dir, payload, cur)
	})
}

// checkImage verifies that a decoded image is internally consistent: at
// the origin, within the limits, and with a pixel buffer that covers its
// bounds (so that callers indexing Pix by Stride cannot go out of range).
func checkImage(t *testing.T, m image.Image, l common.Limits) {
	t.Helper()
	b := m.Bounds()
	if b.Min != (image.Point{}) || b.Dx() <= 0 || b.Dy() <= 0 {
		t.Fatalf("bad bounds %v", b)
	}
	if b.Dx() > l.MaxWidth || b.Dy() > l.MaxHeight || int64(b.Dx())*int64(b.Dy()) > l.MaxPixels {
		t.Fatalf("image %v exceeds limits", b)
	}
	var pix, stride, bpp int
	switch p := m.(type) {
	case *image.NRGBA:
		pix, stride, bpp = len(p.Pix), p.Stride, 4
	case *image.RGBA:
		pix, stride, bpp = len(p.Pix), p.Stride, 4
	case *image.Paletted:
		pix, stride, bpp = len(p.Pix), p.Stride, 1
		for _, v := range p.Pix {
			if int(v) >= len(p.Palette) {
				t.Fatalf("palette index %d out of range (%d colors)", v, len(p.Palette))
			}
		}
	case *image.Gray:
		pix, stride, bpp = len(p.Pix), p.Stride, 1
	default:
		t.Fatalf("unexpected image type %T", m)
	}
	if stride < bpp*b.Dx() || pix < (b.Dy()-1)*stride+bpp*b.Dx() {
		t.Fatalf("%T: %d pixel bytes, stride %d, for %v", m, pix, stride, b)
	}
}

// rleBMP builds a bottom-up BMP with a 40-byte header, the given
// compression (biRLE8 or biRLE4), a full palette and RLE data.
func rleBMP(w, h, compression int, rle []byte) []byte {
	bpp := 8
	if compression == biRLE4 {
		bpp = 4
	}
	ncol := 1 << uint(bpp)
	off := 14 + 40 + 4*ncol
	b := make([]byte, off, off+len(rle))
	b[0], b[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(b[10:], uint32(off))
	binary.LittleEndian.PutUint32(b[14:], 40)
	binary.LittleEndian.PutUint32(b[18:], uint32(w))
	binary.LittleEndian.PutUint32(b[22:], uint32(h))
	binary.LittleEndian.PutUint16(b[26:], 1)
	binary.LittleEndian.PutUint16(b[28:], uint16(bpp))
	binary.LittleEndian.PutUint32(b[30:], uint32(compression))
	for i := 0; i < ncol; i++ {
		b[54+4*i], b[54+4*i+1], b[54+4*i+2] = byte(16*i+1), byte(16*i+2), byte(16*i+3)
	}
	return append(b, rle...)
}

// TestReviewRLE4TruncatedAbsoluteRun: an RLE4 absolute run whose pixel
// bytes are cut short by the end of the file is drawn as far as it goes.
// The loop for that case indexed src[p+i] with i counting pixels (two per
// byte) before taking the nibble, so it read up to twice the remaining
// bytes: an index-out-of-range panic for any RLE4 bitmap truncated inside
// an absolute run (found by FuzzDecode once coverage guidance was on; the
// crasher is kept in testdata/fuzz/FuzzDecode).
func TestReviewRLE4TruncatedAbsoluteRun(t *testing.T) {
	// Absolute run of 250 pixels (125 bytes), cut at every length.
	run := []byte{0x00, 250}
	for i := 0; i < 125; i++ {
		run = append(run, byte(i*37))
	}
	for _, compression := range []int{biRLE4, biRLE8} {
		for cut := 2; cut <= len(run); cut++ {
			data := rleBMP(300, 2, compression, run[:cut])
			m, err := Decode(data, opts())
			if m == nil || !errors.Is(err, common.ErrTruncated) {
				t.Fatalf("compression %d cut %d: image %v, err %v", compression, cut, m != nil, err)
			}
			checkImage(t, m, opts().Limits)
			// Exactly the pixels present in the file are drawn (bottom row).
			avail := cut - 2
			if compression == biRLE4 {
				avail *= 2
			}
			n := m.(*image.NRGBA)
			for x := 0; x < 300; x++ {
				a := n.Pix[n.PixOffset(x, 1)+3]
				if want := x < avail; (a != 0) != want {
					t.Fatalf("compression %d cut %d: pixel %d alpha %d, drawn should be %v", compression, cut, x, a, want)
				}
			}
			// The same payload inside an ICO (headerless DIB).
			dib := append([]byte(nil), data[14:]...)
			binary.LittleEndian.PutUint32(dib[8:], 4) // XOR + AND height
			if m, err := DecodeICO(icoSharing(1, dib), opts()); m == nil || !errors.Is(err, common.ErrTruncated) {
				t.Fatalf("ico compression %d cut %d: image %v, err %v", compression, cut, m != nil, err)
			}
		}
	}
}
