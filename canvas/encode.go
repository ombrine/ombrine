package canvas

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
	"sync"
)

// pngBufferPool reuses the PNG encoder's zlib state across ToPNG calls: a
// script calling toDataURL in a loop otherwise allocates ~100 KB of
// compressor tables per call (lab fuzz finding).
type pngBufferPool struct{ p sync.Pool }

func (pp *pngBufferPool) Get() *png.EncoderBuffer {
	b, _ := pp.p.Get().(*png.EncoderBuffer)
	return b
}

func (pp *pngBufferPool) Put(b *png.EncoderBuffer) { pp.p.Put(b) }

var pngBuffers = &pngBufferPool{}

// ToPNG encodes the bitmap as PNG (nil for a 0×0 bitmap).
func (c *Context2D) ToPNG() []byte {
	if c.img.Rect.Empty() {
		return nil
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.DefaultCompression, BufferPool: pngBuffers}
	if err := enc.Encode(&buf, c.img); err != nil {
		return nil
	}
	return buf.Bytes()
}

// ToJPEG encodes the bitmap as JPEG with quality q in [0, 1] (out of range
// or NaN means the default 0.92). Transparent pixels are composited onto
// black, as the spec requires for formats without alpha.
func (c *Context2D) ToJPEG(q float64) []byte {
	if c.img.Rect.Empty() {
		return nil
	}
	if !(q >= 0 && q <= 1) {
		q = 0.92
	}
	qi := int(math.Round(q * 100))
	if qi < 1 {
		qi = 1
	}
	var buf bytes.Buffer
	// image.RGBA is premultiplied: its RGB values are exactly the colors
	// composited over black.
	if err := jpeg.Encode(&buf, c.img, &jpeg.Options{Quality: qi}); err != nil {
		return nil
	}
	return buf.Bytes()
}

// Encode implements toBlob(type, quality): it returns the encoded bytes and
// the actual MIME type ("image/png" for unsupported types). A 0×0 bitmap
// yields nil data; a tainted canvas SecurityError.
func (c *Context2D) Encode(mimeType string, quality ...float64) ([]byte, string, error) {
	if c.tainted {
		return nil, "", newErr(ErrSecurity, "canvas is tainted")
	}
	q := math.NaN()
	if len(quality) > 0 {
		q = quality[0]
	}
	switch strings.ToLower(mimeType) {
	case "image/jpeg", "image/jpg":
		return c.ToJPEG(q), "image/jpeg", nil
	}
	return c.ToPNG(), "image/png", nil
}

// DataURL implements toDataURL(type, quality). A 0×0 canvas gives "data:,".
func (c *Context2D) DataURL(mimeType string, quality ...float64) (string, error) {
	data, mt, err := c.Encode(mimeType, quality...)
	if err != nil {
		return "", err
	}
	if data == nil {
		return "data:,", nil
	}
	return "data:" + mt + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}
