package xcursor

import (
	"encoding/binary"
	"errors"
	"testing"
)

func solid(w, h, xhot, yhot, delay int, p uint32) Image {
	pix := make([]uint32, w*h)
	for i := range pix {
		pix[i] = p + uint32(i)
	}
	return Image{Width: w, Height: h, XHot: xhot, YHot: yhot, Delay: delay, Pix: pix}
}

func TestDecodeBestSize(t *testing.T) {
	imgs := []Image{solid(16, 16, 1, 2, 0, 0x10000000), solid(24, 24, 3, 4, 0, 0x20000000),
		solid(48, 48, 6, 8, 0, 0x30000000), solid(32, 32, 4, 4, 0, 0x40000000)}
	file := Encode(imgs, []int{16, 24, 48, 32})
	for _, tc := range []struct{ want, size, w int }{
		{24, 24, 24}, {1, 16, 16}, {20, 16, 16} /* tie 16/24: first in table */, {21, 24, 24},
		{30, 32, 32}, {40, 48, 48} /* tie 32/48: 48 comes first in the table */, {39, 32, 32},
		{1000, 48, 48},
	} {
		c, err := DecodeBytes(file, tc.want)
		if err != nil {
			t.Fatalf("want %d: %v", tc.want, err)
		}
		if c.Size != tc.size || len(c.Frames) != 1 || c.Frames[0].Width != tc.w {
			t.Errorf("want %d: got size %d frames %d width %d, expected size %d", tc.want, c.Size, len(c.Frames), c.Frames[0].Width, tc.size)
		}
	}
	c, _ := DecodeBytes(file, 24)
	f := c.Frames[0]
	if f.XHot != 3 || f.YHot != 4 || f.Pix[0] != 0x20000000 || f.Pix[len(f.Pix)-1] != 0x20000000+24*24-1 {
		t.Errorf("frame %+v", f.Pix[:2])
	}
	sizes, err := Sizes(file)
	if err != nil || len(sizes) != 4 || sizes[2] != 48 {
		t.Errorf("Sizes %v %v", sizes, err)
	}
}

func TestDecodeTieFirstInTable(t *testing.T) {
	// libXcursor keeps the first of two equally distant sizes in table
	// order (strict <): 48 before 36 for a request of 42.
	file := Encode([]Image{solid(48, 48, 0, 0, 0, 1), solid(36, 36, 0, 0, 0, 2)}, []int{48, 36})
	c, err := DecodeBytes(file, 42)
	if err != nil || c.Size != 48 {
		t.Fatalf("got %+v %v", c, err)
	}
	file = Encode([]Image{solid(36, 36, 0, 0, 0, 2), solid(48, 48, 0, 0, 0, 1)}, []int{36, 48})
	if c, _ := DecodeBytes(file, 42); c.Size != 36 {
		t.Fatalf("got size %d", c.Size)
	}
}

func TestDecodeAnimated(t *testing.T) {
	var imgs []Image
	var sizes []int
	for i := 0; i < 5; i++ {
		imgs = append(imgs, solid(24, 24, 12, 12, 30+i, uint32(i)<<24), solid(32, 32, 16, 16, 40, 0))
		sizes = append(sizes, 24, 32)
	}
	c, err := DecodeBytes(Encode(imgs, sizes), 24)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Animated() || len(c.Frames) != 5 {
		t.Fatalf("frames %d", len(c.Frames))
	}
	for i, f := range c.Frames {
		if f.Delay != 30+i || f.Pix[0] != uint32(i)<<24 {
			t.Errorf("frame %d: delay %d pix %#x", i, f.Delay, f.Pix[0])
		}
	}
}

func TestDecodeFrameCap(t *testing.T) {
	var imgs []Image
	var sizes []int
	for i := 0; i < MaxFrames+10; i++ {
		imgs = append(imgs, solid(2, 2, 0, 0, 10, 0))
		sizes = append(sizes, 2)
	}
	c, err := DecodeBytes(Encode(imgs, sizes), 2)
	if err != nil || len(c.Frames) != MaxFrames {
		t.Fatalf("frames %d err %v", len(c.Frames), err)
	}
}

func TestDecodeRejects(t *testing.T) {
	good := Encode([]Image{solid(4, 4, 1, 1, 0, 0xff000000)}, []int{4})
	le := binary.LittleEndian
	patch := func(off int, v uint32) []byte {
		b := append([]byte(nil), good...)
		le.PutUint32(b[off:], v)
		return b
	}
	img := fileHeaderLen + tocEntryLen // first image chunk
	cases := map[string][]byte{
		"empty":         nil,
		"short":         good[:10],
		"magic":         patch(0, 0x12345678),
		"header small":  patch(4, 8),
		"header huge":   patch(4, 1<<30),
		"no toc":        patch(12, 0),
		"toc too long":  patch(12, MaxTOC+1),
		"toc past end":  patch(12, 50),
		"pos past end":  patch(fileHeaderLen+8, uint32(len(good))),
		"pos wrap":      patch(fileHeaderLen+8, 0xfffffff0),
		"chunk type":    patch(img+4, 7),
		"chunk subtype": patch(img+8, 99),
		"chunk header":  patch(img, 4),
		"version 0":     patch(img+12, 0),
		"width 0":       patch(img+16, 0),
		"width big":     patch(img+16, MaxDim+1),
		"height huge":   patch(img+20, 0xffffffff),
		"xhot":          patch(img+24, 5),
		"yhot":          patch(img+28, 1<<31),
		"truncated":     good[:len(good)-4],
	}
	for name, b := range cases {
		if c, err := DecodeBytes(b, 24); err == nil {
			t.Errorf("%s: accepted (%d frames)", name, len(c.Frames))
		}
	}
	// A table with only non-image entries.
	if _, err := DecodeBytes(patch(fileHeaderLen, 0xfffe0001), 24); !errors.Is(err, ErrNoImage) {
		t.Errorf("comment-only file: %v", err)
	}
	// The hotspot may sit on the far edge; it is moved inside.
	c, err := DecodeBytes(patch(img+24, 4), 24)
	if err != nil || c.Frames[0].XHot != 3 {
		t.Errorf("edge hotspot: %+v %v", c, err)
	}
	// A larger chunk header is skipped.
	b := Encode([]Image{solid(2, 2, 0, 0, 0, 0x01020304)}, []int{2})
	b = append(b, 0, 0, 0, 0)
	le.PutUint32(b[img:], imageHeadLen+4)
	c, err = DecodeBytes(b, 2)
	if err != nil || c.Frames[0].Pix[0] != 0x01020305 {
		t.Errorf("long chunk header: %+v %v", c, err)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(Encode([]Image{solid(4, 4, 1, 1, 0, 0xff000000)}, []int{4}), 24)
	f.Add(Encode([]Image{solid(3, 2, 2, 1, 10, 1), solid(3, 2, 0, 0, 20, 2), solid(5, 5, 0, 0, 0, 3)}, []int{24, 24, 32}), 30)
	f.Add([]byte("Xcur\x10\x00\x00\x00\x00\x00\x01\x00\x01\x00\x00\x00"), 0)
	f.Fuzz(func(t *testing.T, b []byte, size int) {
		c, err := DecodeBytes(b, size)
		if err != nil {
			return
		}
		if len(c.Frames) == 0 || len(c.Frames) > MaxFrames {
			t.Fatalf("frames %d", len(c.Frames))
		}
		for _, fr := range c.Frames {
			if fr.Width < 1 || fr.Height < 1 || fr.Width > MaxDim || fr.Height > MaxDim ||
				len(fr.Pix) != fr.Width*fr.Height || fr.XHot < 0 || fr.YHot < 0 ||
				fr.XHot >= fr.Width || fr.YHot >= fr.Height {
				t.Fatalf("bad frame %dx%d hot %d,%d pix %d", fr.Width, fr.Height, fr.XHot, fr.YHot, len(fr.Pix))
			}
		}
		Sizes(b)
	})
}
