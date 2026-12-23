package pdf

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"reflect"

	"browser/gfx"
	"browser/internal/geom"
)

// imageKey dedupes image XObjects: the same decoded image (by identity)
// with the same sub-rectangle and interpolation is written once.
type imageKey struct {
	img    any // pointer identity of the image (nil: not deduped)
	r      image.Rectangle
	smooth bool
	mask   color.NRGBA // maskImage: the paint color
	kind   byte
}

// identity returns a comparable identity for img, or nil when its
// dynamic type is not a pointer (such values are not deduped).
func identity(img any) any {
	if img == nil {
		return nil
	}
	if reflect.TypeOf(img).Kind() != reflect.Pointer {
		return nil
	}
	return img
}

// imageXObject returns an image XObject for the r part of img (r empty:
// the whole image), writing it on first use.
func (d *Document) imageXObject(img image.Image, r image.Rectangle, smooth bool) ref {
	b := img.Bounds()
	if r.Empty() {
		r = b
	}
	r = r.Intersect(b)
	if r.Empty() {
		return 0
	}
	key := imageKey{img: identity(img), r: r, smooth: smooth, kind: 'i'}
	if key.img != nil {
		if ref, ok := d.images[key]; ok {
			return ref
		}
	}
	ref := d.writeImage(img, r, smooth)
	if key.img != nil && ref != 0 {
		d.images[key] = ref
	}
	return ref
}

func (d *Document) writeImage(img image.Image, r image.Rectangle, smooth bool) ref {
	interp := ""
	if smooth {
		interp = "/Interpolate true"
	}
	// JPEG passthrough
	if d.opts.JPEGData != nil && r == img.Bounds() {
		if data := d.opts.JPEGData(img); len(data) > 0 {
			if w, h, comps, adobe, ok := jpegInfo(data); ok && w == r.Dx() && h == r.Dy() && d.imageMem+int64(len(data)) <= maxImageBytes {
				cs := "/DeviceRGB"
				dec := ""
				switch comps {
				case 1:
					cs = "/DeviceGray"
				case 4:
					cs = "/DeviceCMYK"
					if adobe {
						dec = "/Decode[1 0 1 0 1 0 1 0]"
					}
				}
				d.imageMem += int64(len(data))
				return d.newStream(fmt.Sprintf("/Type/XObject/Subtype/Image/Width %d/Height %d/ColorSpace%s/BitsPerComponent 8%s%s", w, h, cs, dec, interp), data, "DCTDecode")
			}
		}
	}
	// downsample oversized images
	w, h := r.Dx(), r.Dy()
	step := 1.0
	if px := float64(w) * float64(h); px > maxImagePixels {
		step = math.Sqrt(px / maxImagePixels)
		w = int(float64(w) / step)
		h = int(float64(h) / step)
		if w < 1 {
			w = 1
		}
		if h < 1 {
			h = 1
		}
	}
	if d.imageMem+int64(w)*int64(h)*4 > maxImageBytes {
		return 0
	}
	d.imageMem += int64(w) * int64(h) * 4
	rgb := make([]byte, 0, w*h*3)
	var alpha []byte
	gray := true
	at := pixelReader(img)
	for y := 0; y < h; y++ {
		sy := r.Min.Y + int(float64(y)*step)
		for x := 0; x < w; x++ {
			sx := r.Min.X + int(float64(x)*step)
			c := at(sx, sy)
			if c.A != 255 && alpha == nil {
				alpha = make([]byte, w*h)
				for i := range alpha[:y*w+x] {
					alpha[i] = 255
				}
			}
			if alpha != nil {
				alpha[y*w+x] = c.A
			}
			if c.R != c.G || c.G != c.B {
				gray = false
			}
			rgb = append(rgb, c.R, c.G, c.B)
		}
	}
	cs := "/DeviceRGB"
	if gray {
		for i := 0; i < w*h; i++ {
			rgb[i] = rgb[3*i]
		}
		rgb = rgb[:w*h]
		cs = "/DeviceGray"
	}
	smask := ""
	if alpha != nil {
		m := d.newStream(fmt.Sprintf("/Type/XObject/Subtype/Image/Width %d/Height %d/ColorSpace/DeviceGray/BitsPerComponent 8%s", w, h, interp), alpha, "")
		smask = "/SMask " + m.String()
	}
	return d.newStream(fmt.Sprintf("/Type/XObject/Subtype/Image/Width %d/Height %d/ColorSpace%s/BitsPerComponent 8%s%s", w, h, cs, interp, smask), rgb, "")
}

// pixelReader returns a straight-alpha pixel getter with fast paths for
// the common image types.
func pixelReader(img image.Image) func(x, y int) color.NRGBA {
	switch m := img.(type) {
	case *image.RGBA:
		return func(x, y int) color.NRGBA {
			i := m.PixOffset(x, y)
			p := m.Pix[i : i+4 : i+4]
			a := p[3]
			if a == 255 {
				return color.NRGBA{p[0], p[1], p[2], 255}
			}
			if a == 0 {
				return color.NRGBA{}
			}
			un := func(c uint8) uint8 {
				v := (uint32(c)*255 + uint32(a)/2) / uint32(a)
				if v > 255 {
					v = 255
				}
				return uint8(v)
			}
			return color.NRGBA{un(p[0]), un(p[1]), un(p[2]), a}
		}
	case *image.NRGBA:
		return func(x, y int) color.NRGBA {
			i := m.PixOffset(x, y)
			p := m.Pix[i : i+4 : i+4]
			return color.NRGBA{p[0], p[1], p[2], p[3]}
		}
	case *image.Gray:
		return func(x, y int) color.NRGBA {
			v := m.Pix[m.PixOffset(x, y)]
			return color.NRGBA{v, v, v, 255}
		}
	}
	return func(x, y int) color.NRGBA {
		return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
	}
}

// maskImage returns an image XObject painting color c through mask
// (alpha): a 1×1 color image stretched under a soft mask would be
// resampled differently by viewers, so the color image has the mask's
// size (it compresses to almost nothing).
func (d *Document) maskImage(mask *image.Alpha, c color.NRGBA) ref {
	key := imageKey{img: identity(mask), mask: c, kind: 'm'}
	if ref, ok := d.images[key]; ok && key.img != nil {
		return ref
	}
	w, h := mask.Rect.Dx(), mask.Rect.Dy()
	if int64(w)*int64(h) > maxImagePixels || d.imageMem+int64(w)*int64(h)*4 > maxImageBytes {
		return 0
	}
	d.imageMem += int64(w) * int64(h) * 4
	alpha := make([]byte, 0, w*h)
	for y := mask.Rect.Min.Y; y < mask.Rect.Max.Y; y++ {
		i := mask.PixOffset(mask.Rect.Min.X, y)
		alpha = append(alpha, mask.Pix[i:i+w]...)
	}
	sm := d.newStream(fmt.Sprintf("/Type/XObject/Subtype/Image/Width %d/Height %d/ColorSpace/DeviceGray/BitsPerComponent 8/Interpolate true", w, h), alpha, "")
	col := make([]byte, w*h*3)
	for i := 0; i < len(col); i += 3 {
		col[i], col[i+1], col[i+2] = c.R, c.G, c.B
	}
	ref := d.newStream(fmt.Sprintf("/Type/XObject/Subtype/Image/Width %d/Height %d/ColorSpace/DeviceRGB/BitsPerComponent 8/SMask %s", w, h, sm), col, "")
	if key.img != nil {
		d.images[key] = ref
	}
	return ref
}

// softMask returns a luminosity soft mask dictionary for a device-space
// alpha mask (LayerOptions.Mask): a group painting the mask as gray over
// a black backdrop.
func (d *Document) softMask(mask *image.Alpha, p *Page) ref {
	w, h := mask.Rect.Dx(), mask.Rect.Dy()
	if int64(w)*int64(h) > maxImagePixels || d.imageMem+int64(w)*int64(h) > maxImageBytes {
		return 0
	}
	d.imageMem += int64(w) * int64(h)
	gray := make([]byte, 0, w*h)
	for y := mask.Rect.Min.Y; y < mask.Rect.Max.Y; y++ {
		i := mask.PixOffset(mask.Rect.Min.X, y)
		gray = append(gray, mask.Pix[i:i+w]...)
	}
	im := d.newStream(fmt.Sprintf("/Type/XObject/Subtype/Image/Width %d/Height %d/ColorSpace/DeviceGray/BitsPerComponent 8", w, h), gray, "")
	r := mask.Rect
	content := fmt.Sprintf("q %d 0 0 %d %d %d cm /I Do Q", w, -h, r.Min.X, r.Max.Y)
	form := d.newStream(fmt.Sprintf("/Type/XObject/Subtype/Form/BBox[0 0 %s %s]/Group<</S/Transparency/CS/DeviceGray>>/Resources<</XObject<</I %s>>>>",
		fnum(p.wPx), fnum(p.hPx), im), []byte(content), "")
	return d.newObj(fmt.Sprintf("<</Type/Mask/S/Luminosity/G %s/BC[0]>>", form))
}

// patternTiles paints an image pattern over device rectangle bounds as
// individual tiles of one shared image XObject (the clip is set).
func (p *Page) patternTiles(s *stream, pt *gfx.Pattern, st *gfx.VectorState, bounds geom.Rect) bool {
	if pt.Image == nil {
		return true
	}
	r := pt.Rect
	if r.Empty() {
		r = pt.Image.Bounds()
	}
	r = r.Intersect(pt.Image.Bounds())
	if r.Empty() {
		return true
	}
	pm := pt.Transform
	if pm == (geom.Matrix{}) {
		pm = geom.Identity
	}
	m := st.CTM.Mul(pm) // pattern pixels → device
	inv, ok := m.Invert()
	if !ok || !finite(m.Det()) {
		return true
	}
	// tile range covering bounds, in pattern space
	pb := inv.TransformRect(bounds)
	tw, th := float64(r.Dx()), float64(r.Dy())
	x0, x1 := float64(r.Min.X), float64(r.Min.X)+tw
	y0, y1 := float64(r.Min.Y), float64(r.Min.Y)+th
	i0, i1, j0, j1 := 0, 0, 0, 0
	if pt.Repeat == gfx.Repeat || pt.Repeat == gfx.RepeatX {
		i0 = int(math.Floor((pb.Min.X - x0) / tw))
		i1 = int(math.Ceil((pb.Max.X - x1) / tw))
	}
	if pt.Repeat == gfx.Repeat || pt.Repeat == gfx.RepeatY {
		j0 = int(math.Floor((pb.Min.Y - y0) / th))
		j1 = int(math.Ceil((pb.Max.Y - y1) / th))
	}
	n := (float64(i1) - float64(i0) + 1) * (float64(j1) - float64(j0) + 1)
	if !(n >= 1) || n > 4000 {
		return false // too many tiles: raster fallback
	}
	im := p.d.imageXObject(pt.Image, r, pt.Filter != gfx.FilterNearest)
	if im == 0 {
		return true
	}
	s.gstate(p.d, st.Alpha, 1, blendMode(st.Op), 0)
	s.printf("%s cm\n", fmatrix(m))
	for j := j0; j <= j1; j++ {
		for i := i0; i <= i1; i++ {
			x := x0 + float64(i)*tw
			y := y0 + float64(j)*th
			s.drawXObject(im, geom.Matrix{A: tw, D: -th, E: x, F: y + th})
			if s.full {
				return true
			}
		}
	}
	return true
}

// jpegInfo reads the frame header of a JPEG file: size, components and
// whether an Adobe APP14 marker is present (inverted CMYK).
func jpegInfo(b []byte) (w, h, comps int, adobe, ok bool) {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return
	}
	i := 2
	for i+4 <= len(b) {
		if b[i] != 0xFF {
			return
		}
		m := b[i+1]
		if m == 0xFF {
			i++
			continue
		}
		if m == 0xD8 || m == 0x01 || (m >= 0xD0 && m <= 0xD7) {
			i += 2
			continue
		}
		l := int(b[i+2])<<8 | int(b[i+3])
		if l < 2 || i+2+l > len(b) {
			return
		}
		seg := b[i+4 : i+2+l]
		switch {
		case m == 0xEE && len(seg) >= 5 && string(seg[:5]) == "Adobe":
			adobe = true
		case m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC:
			// SOFn; only baseline/extended/progressive Huffman (C0-C2)
			// are universally supported
			if m > 0xC2 || len(seg) < 6 || seg[0] != 8 {
				return // (12-bit samples: not /BitsPerComponent 8)
			}
			h = int(seg[1])<<8 | int(seg[2])
			w = int(seg[3])<<8 | int(seg[4])
			comps = int(seg[5])
			ok = w > 0 && h > 0 && (comps == 1 || comps == 3 || comps == 4)
			return
		case m == 0xDA || m == 0xD9:
			return
		}
		i += 2 + l
	}
	return
}
