package bmp

import (
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

// Alpha rules of 32-bit (and 16-bit) BMPs, checked against Chromium 156
// (canvas getImageData of each file): the unused 4th byte of BI_RGB
// images is alpha only with a V4/V5 header alpha mask; 40-56 byte headers
// are opaque however that byte is set ("fake alpha"); BI_BITFIELDS
// honours an alpha mask from a 56-byte or longer header and
// BI_ALPHABITFIELDS one after a 40-byte header.
func TestChromiumAlphaRules(t *testing.T) {
	const w, h = 4, 2
	px32 := func(a func(x int) byte) []byte {
		var b []byte
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				b = binary.LittleEndian.AppendUint32(b, uint32(a(x))<<24|0xff0000)
			}
		}
		return b
	}
	a40 := func(int) byte { return 0x40 }
	mixed := func(x int) byte {
		if x == 1 {
			return 0x80
		}
		return 0
	}
	rgbMasks := []uint32{0xff0000, 0xff00, 0xff, 0xff000000}
	for _, c := range []struct {
		name  string
		spec  bmpSpec
		alpha [w]uint8 // expected alpha of row 0
	}{
		{"v3 rgb fake alpha", bmpSpec{bpp: 32, pixels: px32(a40)}, [w]uint8{255, 255, 255, 255}},
		{"v3 rgb mixed", bmpSpec{bpp: 32, pixels: px32(mixed)}, [w]uint8{255, 255, 255, 255}},
		{"v3 bitfields", bmpSpec{bpp: 32, compression: biBitfields, masks: rgbMasks[:3], pixels: px32(a40)}, [w]uint8{255, 255, 255, 255}},
		{"v3 alphabitfields", bmpSpec{bpp: 32, compression: biAlphaBitfields, masks: rgbMasks, pixels: px32(a40)}, [w]uint8{64, 64, 64, 64}},
		{"52 rgb", bmpSpec{bpp: 32, hdrSize: 52, masks: rgbMasks[:3], pixels: px32(a40)}, [w]uint8{255, 255, 255, 255}},
		{"56 rgb alpha mask", bmpSpec{bpp: 32, hdrSize: 56, masks: rgbMasks, pixels: px32(a40)}, [w]uint8{255, 255, 255, 255}},
		{"56 bitfields alpha mask", bmpSpec{bpp: 32, hdrSize: 56, compression: biBitfields, masks: rgbMasks, pixels: px32(a40)}, [w]uint8{64, 64, 64, 64}},
		{"v4 rgb alpha mask", bmpSpec{bpp: 32, hdrSize: 108, masks: rgbMasks, pixels: px32(a40)}, [w]uint8{64, 64, 64, 64}},
		{"v4 rgb alpha mask mixed", bmpSpec{bpp: 32, hdrSize: 108, masks: rgbMasks, pixels: px32(mixed)}, [w]uint8{0, 128, 0, 0}},
		{"v4 rgb no alpha mask", bmpSpec{bpp: 32, hdrSize: 108, masks: rgbMasks[:3], pixels: px32(a40)}, [w]uint8{255, 255, 255, 255}},
		{"v5 rgb alpha mask only", bmpSpec{bpp: 32, hdrSize: 124, masks: []uint32{0, 0, 0, 0xff000000}, pixels: px32(a40)}, [w]uint8{64, 64, 64, 64}},
		{"v4 bitfields no alpha mask", bmpSpec{bpp: 32, hdrSize: 108, compression: biBitfields, masks: rgbMasks[:3], pixels: px32(a40)}, [w]uint8{255, 255, 255, 255}},
		{"v4 16-bit rgb alpha mask", bmpSpec{bpp: 16, hdrSize: 108, masks: []uint32{0x7c00, 0x3e0, 0x1f, 0x8000},
			pixels: []byte{0x00, 0xfc, 0x00, 0x7c, 0xe0, 0x03, 0x1f, 0x00, 0x00, 0xfc, 0x00, 0x7c, 0xe0, 0x03, 0x1f, 0x00}}, [w]uint8{255, 255, 255, 255}},
	} {
		s := c.spec
		s.w, s.h = w, h
		data := s.build()
		m, err := Decode(data, opts())
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for x := 0; x < w; x++ {
			got := color.NRGBAModel.Convert(m.At(x, 0)).(color.NRGBA)
			if got.A != c.alpha[x] {
				t.Errorf("%s: (%d,0) = %v, want alpha %d", c.name, x, got, c.alpha[x])
			}
			if got.A != 0 && (got.R != 255 || got.G != 0 || got.B != 0) && s.bpp == 32 {
				t.Errorf("%s: (%d,0) = %v, want red", c.name, x, got)
			}
		}
		cfg, err := DecodeConfig(data, opts())
		if err != nil {
			t.Fatalf("%s: config: %v", c.name, err)
		}
		opaque := c.alpha == [w]uint8{255, 255, 255, 255}
		if wantModel := color.Model(color.RGBAModel); opaque && cfg.ColorModel != wantModel {
			t.Errorf("%s: config model is not RGBA for an opaque image", c.name)
		}
	}
}

// 2-bit paletted BMPs (Windows CE) decode as Chromium does: out-of-range
// indices are opaque black; OS/2 v1 (core) headers reject 2 bits.
func TestTwoBitPaletted(t *testing.T) {
	pal := [][3]byte{{0, 0, 0}, {255, 0, 0}, {0, 255, 0}, {0, 0, 255}}
	// 5x2, indices 0 1 2 3 0 in both rows (rows padded to 4 bytes).
	row := []byte{0b00011011, 0b00000000, 0, 0}
	pixels := append(append([]byte{}, row...), row...)
	black, red, green, blue := color.NRGBA{0, 0, 0, 255}, color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 255, 0, 255}, color.NRGBA{0, 0, 255, 255}
	for _, hs := range []int{40, 64, 108} {
		for _, topDown := range []bool{false, true} {
			s := bmpSpec{w: 5, h: 2, bpp: 2, hdrSize: hs, topDown: topDown, palette: pal, pixels: pixels}
			data := s.build()
			m, err := Decode(data, opts())
			if err != nil {
				t.Fatalf("hs %d: %v", hs, err)
			}
			if _, ok := m.(*image.Paletted); !ok {
				t.Fatalf("hs %d: %T, want *image.Paletted", hs, m)
			}
			for y := 0; y < 2; y++ {
				for x, want := range []color.NRGBA{black, red, green, blue, black} {
					if got := color.NRGBAModel.Convert(m.At(x, y)).(color.NRGBA); got != want {
						t.Errorf("hs %d top-down %v: (%d,%d) = %v want %v", hs, topDown, x, y, got, want)
					}
				}
			}
			if cfg, err := DecodeConfig(data, opts()); err != nil || cfg.Width != 5 || cfg.Height != 2 {
				t.Errorf("hs %d: config %+v %v", hs, cfg, err)
			}
		}
	}
	// Two palette entries: indices 2 and 3 are opaque black.
	m, err := Decode(bmpSpec{w: 5, h: 2, bpp: 2, palette: pal[:2], pixels: pixels}.build(), opts())
	if err != nil {
		t.Fatal(err)
	}
	for x, want := range []color.NRGBA{black, red, black, black, black} {
		if got := color.NRGBAModel.Convert(m.At(x, 0)).(color.NRGBA); got != want {
			t.Errorf("short palette: (%d,0) = %v want %v", x, got, want)
		}
	}
	// Truncated (one of two bottom-up rows): the missing top row is
	// transparent.
	m, err = Decode(bmpSpec{w: 5, h: 2, bpp: 2, palette: pal, pixels: row}.build(), opts())
	if m == nil {
		t.Fatalf("truncated: %v", err)
	}
	if _, _, _, a := m.At(1, 0).RGBA(); a != 0 {
		t.Errorf("truncated: missing row not transparent")
	}
	if got := color.NRGBAModel.Convert(m.At(1, 1)).(color.NRGBA); got != red {
		t.Errorf("truncated: (1,1) = %v want red", got)
	}
	// OS/2 v1 header: 12-byte header, 3-byte palette entries.
	core := []byte{'B', 'M', 0, 0, 0, 0, 0, 0, 0, 0, 14 + 12 + 12, 0, 0, 0,
		12, 0, 0, 0, 5, 0, 2, 0, 1, 0, 2, 0}
	for _, c := range pal {
		core = append(core, c[2], c[1], c[0])
	}
	core = append(core, pixels...)
	binary.LittleEndian.PutUint32(core[2:], uint32(len(core)))
	if _, err := Decode(core, opts()); err == nil {
		t.Errorf("2-bit OS/2 v1 BMP accepted")
	}
}
