package mjpeg

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"browser/internal/fuzzcheck"
)

// testJPEG encodes a w x h gradient with the standard library (which
// writes the Annex K tables, 4:2:0).
func testJPEG(t testing.TB, w, h int) []byte {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			m.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), uint8((x + y) & 0xff), 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// stripDHT removes every DHT segment before the first scan.
func stripDHT(b []byte) []byte {
	out := append([]byte{}, b[:2]...)
	pos := 2
	for pos+4 <= len(b) && b[pos] == 0xFF {
		m := b[pos+1]
		l := int(b[pos+2])<<8 | int(b[pos+3])
		if m == 0xDA {
			break
		}
		if m != 0xC4 {
			out = append(out, b[pos:pos+2+l]...)
		}
		pos += 2 + l
	}
	return append(out, b[pos:]...)
}

func TestScan(t *testing.T) {
	j := testJPEG(t, 64, 48)
	in, err := Scan(j)
	if err != nil || in.Width != 64 || in.Height != 48 || in.Components != 3 || !in.HasDHT || in.Scans != 1 || in.End != len(j) {
		t.Fatalf("Scan = %+v, %v", in, err)
	}
	s := stripDHT(j)
	if in, err := Scan(s); err != nil || in.HasDHT {
		t.Fatalf("stripped: %+v, %v", in, err)
	}
	// Trailing padding after EOI is cut.
	padded := append(append([]byte{}, j...), make([]byte, 100)...)
	if in, err := Scan(padded); err != nil || in.End != len(j) {
		t.Fatalf("padded: %+v, %v", in, err)
	}
	for name, bad := range map[string][]byte{
		"empty":     nil,
		"truncated": j[:len(j)/2],
		"noEOI":     j[:len(j)-2],
		"notJPEG":   []byte("hello world, not a jpeg"),
	} {
		if _, err := Scan(bad); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// Progressive is refused.
	prog := append([]byte{}, j...)
	for i := 2; i+1 < len(prog); i++ {
		if prog[i] == 0xFF && prog[i+1] == 0xC0 {
			prog[i+1] = 0xC2
			break
		}
	}
	if _, err := Scan(prog); err != ErrUnsupported {
		t.Errorf("progressive: %v", err)
	}
}

func TestInjectDHT(t *testing.T) {
	j := testJPEG(t, 32, 32)
	if got := InjectDHT(j, nil); !bytes.Equal(got, j) {
		t.Error("frame with DHT changed")
	}
	s := stripDHT(j)
	if _, err := jpeg.Decode(bytes.NewReader(s)); err == nil {
		t.Fatal("stdlib decoded a frame without DHT: test premise wrong")
	}
	scratch := make([]byte, 0, 1<<16)
	inj := InjectDHT(s, scratch)
	if &inj[0] != &scratch[:1][0] {
		t.Error("scratch not used")
	}
	a, err := jpeg.Decode(bytes.NewReader(inj))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := jpeg.Decode(bytes.NewReader(j))
	ay, by := a.(*image.YCbCr), b.(*image.YCbCr)
	if !bytes.Equal(ay.Y, by.Y) || !bytes.Equal(ay.Cb, by.Cb) || !bytes.Equal(ay.Cr, by.Cr) {
		t.Error("decode with injected tables differs from the original")
	}
}

func TestDecodeI420(t *testing.T) {
	for _, sz := range [][2]int{{640, 480}, {1280, 720}, {33, 17}} {
		w, h := sz[0], sz[1]
		j := testJPEG(t, w, h)
		var want, got Frame
		if err := DecodeI420(j, w, h, &want); err != nil {
			t.Fatalf("%dx%d: %v", w, h, err)
		}
		if err := DecodeI420(stripDHT(j), w, h, &got); err != nil {
			t.Fatalf("%dx%d no DHT: %v", w, h, err)
		}
		if !bytes.Equal(want.Y, got.Y) || !bytes.Equal(want.U, got.U) || !bytes.Equal(want.V, got.V) {
			t.Errorf("%dx%d: planes differ", w, h)
		}
		if len(got.Y) != w*h || len(got.U) != (w+1)/2*((h+1)/2) || got.CStride != (w+1)/2 {
			t.Errorf("%dx%d: plane sizes %d %d", w, h, len(got.Y), len(got.U))
		}
		if err := DecodeI420(j, w+16, h, &got); err != ErrSize {
			t.Errorf("size mismatch: %v", err)
		}
	}
	var f Frame
	j := testJPEG(t, 64, 64)
	for i := 0; i < len(j); i += 7 {
		c := append([]byte{}, j...)
		c[i] ^= 0x5a
		_ = DecodeI420(c, 64, 64, &f) // must not panic
		_ = DecodeI420(j[:i], 64, 64, &f)
	}
}

func TestYCbCrRatios(t *testing.T) {
	const w, h = 7, 5
	for _, r := range []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422,
		image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411,
		image.YCbCrSubsampleRatio410} {
		m := image.NewYCbCr(image.Rect(0, 0, w, h), r)
		for i := range m.Y {
			m.Y[i] = 50
		}
		for i := range m.Cb {
			m.Cb[i], m.Cr[i] = 100, 200
		}
		cw, ch := (w+1)/2, (h+1)/2
		f := &Frame{Width: w, Height: h, YStride: w, CStride: cw, Y: make([]byte, w*h), U: make([]byte, cw*ch), V: make([]byte, cw*ch)}
		if err := ycbcrToI420(m, f); err != nil {
			t.Fatalf("%v: %v", r, err)
		}
		for i := range f.U {
			if f.U[i] != 100 || f.V[i] != 200 {
				t.Fatalf("%v: chroma[%d] = %d,%d", r, i, f.U[i], f.V[i])
			}
		}
		for i := range f.Y {
			if f.Y[i] != 50 {
				t.Fatalf("%v: luma", r)
			}
		}
	}
}

func FuzzMJPEGNoDHT(f *testing.F) {
	j := testJPEG(f, 16, 16)
	f.Add(stripDHT(j), uint16(16), uint16(16))
	f.Add(j, uint16(16), uint16(16))
	f.Add(stripDHT(testJPEG(f, 24, 8)), uint16(24), uint16(8))
	f.Add([]byte{0xFF, 0xD8, 0xFF, 0xD9}, uint16(1), uint16(1))
	var fr Frame
	f.Fuzz(func(t *testing.T, data []byte, w, h uint16) {
		fuzzcheck.Run(t, func() {
			// Keep frames small so iterations stay fast; the size bound
			// itself is tested above.
			ww, hh := int(w%512)+1, int(h%512)+1
			inj := InjectDHT(data, nil)
			if in, err := Scan(inj); err == nil && !in.HasDHT {
				t.Fatalf("InjectDHT left a scan-able frame without DHT")
			}
			if err := DecodeI420(data, ww, hh, &fr); err == nil {
				if fr.Width != ww || fr.Height != hh || len(fr.Y) != ww*hh || len(fr.U) != (ww+1)/2*((hh+1)/2) || len(fr.V) != len(fr.U) {
					t.Fatalf("inconsistent frame %dx%d %d %d %d", fr.Width, fr.Height, len(fr.Y), len(fr.U), len(fr.V))
				}
			}
		}, data, w, h)
	})
}
