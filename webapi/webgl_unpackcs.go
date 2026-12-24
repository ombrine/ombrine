package webapi

import (
	"image"
	"image/color"
	"math"
	"sync"

	"browser/webgl"
)

// WebGL unpackColorSpace: TexImageSource uploads (images, video frames,
// canvases, ImageBitmaps, ImageData) are converted from their colour
// space to the context's unpackColorSpace ("srgb" or "display-p3").
// Every source is sRGB except an ImageData created with colorSpace
// "display-p3". ArrayBufferView uploads are never converted.

// glSource resolves a TexImageSource argument (glSourceSRGB) and converts
// it to the context's unpackColorSpace.
func (w *Window) glSource(c *Call, i int) *webgl.Source {
	src := w.glSourceSRGB(c, i)
	h, ok := c.Host().(*glHost)
	if !ok || src == nil || src.Img == nil || src.Img.Bounds().Empty() {
		return src
	}
	from := "srgb"
	if o := c.Arg(i).Object(); o != nil {
		if id, ok := o.Host().(*imageDataHost); ok && id.cs == "display-p3" {
			from = "display-p3"
		}
	}
	if from == h.unpackCS {
		return src
	}
	if img := convertColorSpace(src.Img, from == "srgb"); img != nil {
		src.Img = img
	}
	return src
}

// sRGB <-> Display P3 (both D65, sRGB transfer function), linear matrices.
var (
	srgbToP3 = [9]float64{
		0.8224621, 0.1775380, 0,
		0.0331941, 0.9668058, 0,
		0.0170827, 0.0723974, 0.9105199,
	}
	p3ToSRGB = [9]float64{
		1.2249401, -0.2249404, 0,
		-0.0420569, 1.0420571, 0,
		-0.0196376, -0.0786361, 1.0982735,
	}
)

var csLUT struct {
	once sync.Once
	dec  [256]float64  // 8-bit sRGB-encoded -> linear
	enc  [4097]float64 // linear (index/4096) -> encoded, 0..1
}

func srgbDecode(v float64) float64 {
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

func srgbEncode(v float64) float64 {
	if v <= 0.0031308 {
		return 12.92 * v
	}
	return 1.055*math.Pow(v, 1/2.4) - 0.055
}

func csTables() {
	csLUT.once.Do(func() {
		for i := range csLUT.dec {
			csLUT.dec[i] = srgbDecode(float64(i) / 255)
		}
		for i := range csLUT.enc {
			csLUT.enc[i] = srgbEncode(float64(i) / 4096)
		}
	})
}

// encLUT encodes a linear value with the table (linear interpolation).
func encLUT(v float64) float64 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	f := v * 4096
	i := int(f)
	t := f - float64(i)
	return csLUT.enc[i] + (csLUT.enc[i+1]-csLUT.enc[i])*t
}

// convertColorSpace converts m from sRGB to Display P3 (toP3) or back,
// keeping alpha straight: an 8-bit result (*image.NRGBA) for 8-bit
// sources, 16-bit (*image.NRGBA64) for the others. nil when m is too
// large to copy.
func convertColorSpace(m image.Image, toP3 bool) image.Image {
	b := m.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || int64(w)*int64(h) > 1<<26 {
		return nil
	}
	csTables()
	mat := &p3ToSRGB
	if toP3 {
		mat = &srgbToP3
	}
	conv8 := func(r, g, bl uint8) (uint8, uint8, uint8) {
		lr, lg, lb := csLUT.dec[r], csLUT.dec[g], csLUT.dec[bl]
		q := func(v float64) uint8 { return uint8(encLUT(v)*255 + 0.5) }
		return q(mat[0]*lr + mat[1]*lg + mat[2]*lb), q(mat[3]*lr + mat[4]*lg + mat[5]*lb), q(mat[6]*lr + mat[7]*lg + mat[8]*lb)
	}
	switch s := m.(type) {
	case *image.NRGBA:
		d := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			sp := s.Pix[s.PixOffset(b.Min.X, b.Min.Y+y):]
			dp := d.Pix[y*d.Stride:]
			for x := 0; x < w; x++ {
				i := 4 * x
				dp[i], dp[i+1], dp[i+2] = conv8(sp[i], sp[i+1], sp[i+2])
				dp[i+3] = sp[i+3]
			}
		}
		return d
	case *image.RGBA:
		d := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			sp := s.Pix[s.PixOffset(b.Min.X, b.Min.Y+y):]
			dp := d.Pix[y*d.Stride:]
			for x := 0; x < w; x++ {
				i := 4 * x
				r, g, bl, a := sp[i], sp[i+1], sp[i+2], sp[i+3]
				if a == 0 {
					continue
				}
				if a != 255 {
					c := color.NRGBAModel.Convert(color.RGBA{r, g, bl, a}).(color.NRGBA)
					r, g, bl = c.R, c.G, c.B
				}
				dp[i], dp[i+1], dp[i+2] = conv8(r, g, bl)
				dp[i+3] = a
			}
		}
		return d
	}
	// other models: 16-bit straight, exact transfer functions
	d := image.NewNRGBA64(image.Rect(0, 0, w, h))
	q := func(v float64) uint16 {
		v = srgbEncode(min(max(v, 0), 1))
		return uint16(v*65535 + 0.5)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA64Model.Convert(m.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA64)
			lr, lg, lb := srgbDecode(float64(c.R)/65535), srgbDecode(float64(c.G)/65535), srgbDecode(float64(c.B)/65535)
			d.SetNRGBA64(x, y, color.NRGBA64{
				R: q(mat[0]*lr + mat[1]*lg + mat[2]*lb),
				G: q(mat[3]*lr + mat[4]*lg + mat[5]*lb),
				B: q(mat[6]*lr + mat[7]*lg + mat[8]*lb),
				A: c.A,
			})
		}
	}
	return d
}
