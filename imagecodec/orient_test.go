package imagecodec

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// The 3x2 grey image 1 2 3 / 4 5 6 and its 8 EXIF orientations, written
// out by hand from the EXIF/TIFF definitions (0th row/column positions).
var orientWant = map[int][]uint8{
	1: {1, 2, 3, 4, 5, 6},
	2: {3, 2, 1, 6, 5, 4},
	3: {6, 5, 4, 3, 2, 1},
	4: {4, 5, 6, 1, 2, 3},
	5: {1, 4, 2, 5, 3, 6}, // 2x3 from here on
	6: {4, 1, 5, 2, 6, 3},
	7: {6, 3, 5, 2, 4, 1},
	8: {3, 6, 2, 5, 1, 4},
}

func grey32() *image.Gray {
	g := image.NewGray(image.Rect(0, 0, 3, 2))
	copy(g.Pix, []uint8{1, 2, 3, 4, 5, 6})
	return g
}

func TestOrientGray(t *testing.T) {
	for o := 1; o <= 8; o++ {
		m := Orient(grey32(), o).(*image.Gray)
		w, h := OrientedSize(3, 2, o)
		if m.Rect != image.Rect(0, 0, w, h) {
			t.Fatalf("o=%d: bounds %v", o, m.Rect)
		}
		var got []uint8
		for y := 0; y < h; y++ {
			got = append(got, m.Pix[y*m.Stride:y*m.Stride+w]...)
		}
		if !bytes.Equal(got, orientWant[o]) {
			t.Errorf("o=%d: %v, want %v", o, got, orientWant[o])
		}
		// the inverse restores the original
		back := Orient(m, InverseOrientation(o)).(*image.Gray)
		if !bytes.Equal(back.Pix, grey32().Pix) {
			t.Errorf("o=%d: inverse %d gives %v", o, InverseOrientation(o), back.Pix)
		}
	}
	if m := grey32(); Orient(m, 1) != image.Image(m) || Orient(m, 0) != image.Image(m) || Orient(m, 9) != image.Image(m) {
		t.Error("orientation 1/invalid must return the image itself")
	}
}

// Every model keeps its type and pixels (compared through At), with a
// sub-image source (bounds not at the origin).
func TestOrientModels(t *testing.T) {
	full := image.Rect(0, 0, 7, 5)
	sub := image.Rect(1, 1, 6, 4)
	pal := color.Palette{color.Black, color.White, color.RGBA{255, 0, 0, 255}}
	srcs := []image.Image{
		image.NewRGBA(full), image.NewNRGBA(full), image.NewRGBA64(full), image.NewNRGBA64(full),
		image.NewGray(full), image.NewGray16(full), image.NewAlpha(full), image.NewPaletted(full, pal),
		image.NewYCbCr(full, image.YCbCrSubsampleRatio444),
	}
	for _, s := range srcs {
		// fill with position-dependent values
		for y := 0; y < 5; y++ {
			for x := 0; x < 7; x++ {
				v := uint8(x*31 + y*7)
				switch m := s.(type) {
				case *image.Paletted:
					m.SetColorIndex(x, y, uint8((x+y)%3))
				case *image.YCbCr:
					m.Y[m.YOffset(x, y)] = v
					m.Cb[m.COffset(x, y)] = 255 - v
					m.Cr[m.COffset(x, y)] = v / 2
				case interface{ Set(int, int, color.Color) }:
					m.Set(x, y, color.NRGBA{v, 255 - v, v / 2, 128 + v/2})
				}
			}
		}
		si := s.(interface {
			SubImage(image.Rectangle) image.Image
		}).SubImage(sub)
		for o := 2; o <= 8; o++ {
			m := Orient(si, o)
			_, ycc := s.(*image.YCbCr)
			if _, ok := m.(*image.NRGBA64); ycc && !ok {
				t.Fatalf("%T: got %T, want *image.NRGBA64", s, m)
			} else if !ycc && !sameType(m, s) {
				t.Fatalf("%T o=%d: got %T", s, o, m)
			}
			back := Orient(m, InverseOrientation(o))
			for y := sub.Min.Y; y < sub.Max.Y; y++ {
				for x := sub.Min.X; x < sub.Max.X; x++ {
					r1, g1, b1, a1 := si.At(x, y).RGBA()
					r2, g2, b2, a2 := back.At(x-sub.Min.X, y-sub.Min.Y).RGBA()
					if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
						t.Fatalf("%T o=%d: pixel (%d,%d) differs after the inverse", s, o, x, y)
					}
				}
			}
		}
	}
}

func sameType(a, b image.Image) bool {
	switch a.(type) {
	case *image.RGBA:
		_, ok := b.(*image.RGBA)
		return ok
	case *image.NRGBA:
		_, ok := b.(*image.NRGBA)
		return ok
	case *image.RGBA64:
		_, ok := b.(*image.RGBA64)
		return ok
	case *image.NRGBA64:
		_, ok := b.(*image.NRGBA64)
		return ok
	case *image.Gray:
		_, ok := b.(*image.Gray)
		return ok
	case *image.Gray16:
		_, ok := b.(*image.Gray16)
		return ok
	case *image.Alpha:
		_, ok := b.(*image.Alpha)
		return ok
	case *image.Paletted:
		_, ok := b.(*image.Paletted)
		return ok
	}
	return false
}

// exifJPEG encodes m as JPEG with an APP1 Exif segment holding
// orientation o (big-endian TIFF, one IFD0 entry).
func exifJPEG(t testing.TB, m image.Image, o int) []byte {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, m, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	tiff := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	binary.BigEndian.PutUint16(tiff[18:], uint16(o))
	seg := append([]byte("Exif\x00\x00"), tiff...)
	app1 := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(app1[2:], uint16(len(seg)+2))
	b := buf.Bytes()
	out := append([]byte(nil), b[:2]...)
	out = append(out, app1...)
	out = append(out, seg...)
	return append(out, b[2:]...)
}

func TestDecodeOriented(t *testing.T) {
	// 16x8: left half red, right half blue
	up := image.NewRGBA(image.Rect(0, 0, 16, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 16; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= 8 {
				c = color.RGBA{0, 0, 255, 255}
			}
			up.SetRGBA(x, y, c)
		}
	}
	for o := 1; o <= 8; o++ {
		// stored so that it displays upright after o
		data := exifJPEG(t, Orient(up, InverseOrientation(o)), o)
		if got := Orientation(data); got != o {
			t.Fatalf("Orientation %d, want %d", got, o)
		}
		m, format, applied, err := DecodeOriented(data, Options{})
		if err != nil || format != FormatJPEG || applied != o {
			t.Fatalf("o=%d: %v %s %d", o, err, format, applied)
		}
		if m.Bounds() != up.Bounds() {
			t.Fatalf("o=%d: bounds %v", o, m.Bounds())
		}
		r, _, b, _ := m.At(2, 4).RGBA()
		r2, _, b2, _ := m.At(13, 4).RGBA()
		if r>>8 < 200 || b>>8 > 60 || b2>>8 < 200 || r2>>8 > 60 {
			t.Errorf("o=%d: not upright (left %d,%d right %d,%d)", o, r>>8, b>>8, r2>>8, b2>>8)
		}
	}
}

// A PNG eXIf chunk counts only before the image data (PNG 3; WPT
// image-orientation-exif-png: late EXIF data is ignored).
func TestPNGExifPosition(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	tiff := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	ch := binary.BigEndian.AppendUint32(nil, uint32(len(tiff)))
	ch = append(append(ch, "eXIf"...), tiff...)
	ch = binary.BigEndian.AppendUint32(ch, crc32.ChecksumIEEE(ch[4:]))
	ihdrEnd := 8 + 8 + 13 + 4
	early := append(append(append([]byte(nil), b[:ihdrEnd]...), ch...), b[ihdrEnd:]...)
	iend := len(b) - 12
	late := append(append(append([]byte(nil), b[:iend]...), ch...), b[iend:]...)
	if o := Orientation(early); o != 6 {
		t.Errorf("eXIf before IDAT: orientation %d, want 6", o)
	}
	if o := Orientation(late); o != 1 {
		t.Errorf("eXIf after IDAT: orientation %d, want 1", o)
	}
	if m, _, o, err := DecodeOriented(early, Options{}); err != nil || o != 6 || m.Bounds().Dx() != 2 {
		t.Errorf("DecodeOriented: %v %d %v", err, o, m.Bounds())
	}
}

func FuzzOrient(f *testing.F) {
	f.Add(uint8(3), uint8(2), uint8(6), []byte{1, 2, 3, 4, 5, 6})
	f.Fuzz(func(t *testing.T, w, h, o uint8, pix []byte) {
		W, H := int(w%40)+1, int(h%40)+1
		m := image.NewNRGBA(image.Rect(0, 0, W, H))
		copy(m.Pix, pix)
		r := Orient(m, int(o))
		ow, oh := OrientedSize(W, H, int(o))
		if o >= 1 && o <= 8 && r.Bounds() != image.Rect(0, 0, ow, oh) {
			t.Fatalf("bounds %v for %dx%d o=%d", r.Bounds(), W, H, o)
		}
		if back := Orient(r, InverseOrientation(int(o))).(*image.NRGBA); !bytes.Equal(back.Pix, m.Pix) {
			t.Fatalf("round trip differs for %dx%d o=%d", W, H, o)
		}
	})
}
