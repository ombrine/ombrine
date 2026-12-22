package common

import (
	"errors"
	"image"
	"image/color"
	"testing"

	"browser/internal/fuzzcheck"
)

func TestCheckDims(t *testing.T) {
	l := DefaultLimits()
	cases := []struct {
		w, h int
		want error
	}{
		{1, 1, nil}, {32768, 2048, nil}, {0, 5, ErrFormat}, {-1, 5, ErrFormat},
		{32769, 1, ErrLimit}, {32768, 32768, ErrLimit}, {1 << 30, 1 << 30, ErrLimit},
	}
	for _, c := range cases {
		err := CheckDims(c.w, c.h, l)
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("CheckDims(%d,%d) = %v, want %v", c.w, c.h, err, c.want)
		}
	}
	if (Limits{}).Normalize() != DefaultLimits() {
		t.Error("zero limits do not normalize to defaults")
	}
}

func TestMulSize(t *testing.T) {
	if n, ok := MulSize(1000, 1000, 4); !ok || n != 4e6 {
		t.Fatal(n, ok)
	}
	if _, ok := MulSize(1<<30, 1<<30, 4); ok {
		t.Fatal("overflow not detected")
	}
	if _, ok := MulSize(-1, 2); ok {
		t.Fatal("negative accepted")
	}
}

func TestPremulMatchesStdlib(t *testing.T) {
	for a := 0; a < 256; a += 5 {
		for v := 0; v < 256; v += 3 {
			r, _, _, _ := Premul(uint8(v), 0, 0, uint8(a))
			sr, _, _, _ := color.NRGBA{uint8(v), 0, 0, uint8(a)}.RGBA()
			if r != uint8(sr>>8) {
				t.Fatalf("Premul(%d,a=%d) = %d, stdlib %d", v, a, r, sr>>8)
			}
		}
	}
}

func TestDrawNRGBAClipping(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 4, 4))
	src := image.NewNRGBA(image.Rect(0, 0, 3, 3))
	for i := range src.Pix {
		src.Pix[i] = 255
	}
	DrawNRGBA(dst, src, 2, 2, true)   // partly outside
	DrawNRGBA(dst, src, -5, -5, true) // fully outside
	DrawNRGBA(dst, src, 10, 0, false) // fully outside
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			_, _, _, a := dst.At(x, y).RGBA()
			want := uint32(0)
			if x >= 2 && y >= 2 {
				want = 0xffff
			}
			if a != want {
				t.Fatalf("(%d,%d) alpha %x", x, y, a)
			}
		}
	}
	var b FrameBudget
	b.l = Limits{MaxFrames: 2, MaxTotalFramePixels: 100}
	if b.Take(5, 5) != nil || b.Take(5, 5) != nil || b.Take(1, 1) == nil {
		t.Fatal("frame budget")
	}
}

func TestExifOrientation(t *testing.T) {
	be := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00")
	le := []byte("II*\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x08\x00\x00\x00")
	if o := ExifOrientation(be); o != 6 {
		t.Errorf("BE: %d", o)
	}
	if o := ExifOrientation(append([]byte("Exif\x00\x00"), le...)); o != 8 {
		t.Errorf("LE: %d", o)
	}
	for i := 0; i < len(be); i++ {
		if o := ExifOrientation(be[:i]); o < 1 || o > 8 {
			t.Fatalf("truncated %d: %d", i, o)
		}
	}
	bad := append([]byte(nil), be...)
	bad[7] = 0xff // IFD offset out of range
	if ExifOrientation(bad) != 1 {
		t.Error("bad offset")
	}
}

func FuzzExif(f *testing.F) {
	f.Add([]byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			if o := ExifOrientation(b); o < 1 || o > 8 {
				t.Fatal(o)
			}
		}, b)
	})
}
