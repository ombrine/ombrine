package gfx

import (
	"bytes"
	"errors"
	"image"
	"os"
	"testing"

	"browser/imagecodec"
)

// TestDecodeImageAVIF: AVIF files go through the imagecodec hooks like
// every other format (still and DecodeImageAll paths, alpha
// premultiplied).
func TestDecodeImageAVIF(t *testing.T) {
	for _, name := range []string{"k23_128x96_420_8b.avif", "ff_alpha_photo_128x96.avif"} {
		data, err := os.ReadFile("../imagecodec/testdata/avif/" + name)
		if err != nil {
			t.Skip("no AVIF vectors")
		}
		if k := SniffImage(data); k != "avif" {
			t.Errorf("%s: sniffed as %q", name, k)
		}
		img, f, err := DecodeImage(bytes.NewReader(data))
		if errors.Is(err, imagecodec.ErrUnsupported) {
			t.Skipf("%s: AV1 decoder does not support it yet", name)
		}
		if err != nil || f != "avif" {
			t.Fatalf("%s: %v (format %q)", name, err, f)
		}
		rgba := img.(*image.RGBA)
		if rgba.Rect.Dx() != 128 || rgba.Rect.Dy() != 96 {
			t.Fatalf("%s: size %v", name, rgba.Rect)
		}
		for i := 0; i < len(rgba.Pix); i += 4 {
			if a := rgba.Pix[i+3]; rgba.Pix[i] > a || rgba.Pix[i+1] > a || rgba.Pix[i+2] > a {
				t.Fatalf("%s: pixel %v is not premultiplied", name, rgba.Pix[i:i+4])
			}
		}
		anim, err := DecodeImageAll(data)
		if err != nil || len(anim.Frames) != 1 || anim.Width != 128 || anim.Height != 96 {
			t.Fatalf("%s: DecodeImageAll: %v", name, err)
		}
		// The two paths premultiply with different rounding.
		for i, v := range anim.Frames[0].Image.Pix {
			if d := int(v) - int(rgba.Pix[i]); d < -1 || d > 1 {
				t.Fatalf("%s: DecodeImageAll frame differs from DecodeImage at byte %d", name, i)
			}
		}
	}
}
