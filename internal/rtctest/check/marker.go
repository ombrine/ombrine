package check

import (
	"image"
	"image/color"
	"image/draw"
	"math"
)

// Layout is the geometry of a frame-marker block code: 16 square blocks
// of Block pixels in a row starting at (X0, Y0), bit 15 first, white = 1.
// With Sync a second row of 16 blocks below alternates white, black,
// white, ... and lets the decoder pick its threshold and reject frames
// that carry no marker.
type Layout struct {
	Block  float64
	X0, Y0 float64
	Sync   bool
}

// PageLayout is the encoding of the signal test pages (common.js) for a
// frame of the given width: block = width/40 with a sync row.
func PageLayout(width int) Layout {
	return Layout{Block: float64(width) / 40, Sync: true}
}

// FakeLayout is the encoding of internal/rtctest/fake (WriteMarker):
// 8-pixel blocks, no sync row.
func FakeLayout() Layout { return Layout{Block: 8} }

// maxBlock bounds the geometry so that coordinate arithmetic stays exact.
const maxBlock = 1 << 16

// valid reports whether l can be sampled inside a w x h frame.
func (l Layout) valid(w, h int) bool {
	b := l.Block
	if !(b >= 2 && b <= maxBlock) || !(l.X0 >= 0 && l.X0 <= maxBlock*16) || !(l.Y0 >= 0 && l.Y0 <= maxBlock*16) {
		return false // also rejects NaN
	}
	rows := 1.0
	if l.Sync {
		rows = 2
	}
	return l.X0+16*b <= float64(w) && l.Y0+rows*b <= float64(h)
}

// blockMean averages the luma of the central half of block (col, row),
// sampling at most 5x5 points.
func (l Layout) blockMean(col, row int, lum func(x, y int) int) int {
	b := l.Block
	x0 := l.X0 + float64(col)*b + b/4
	y0 := l.Y0 + float64(row)*b + b/4
	span := b / 2
	n := int(span)
	if n < 1 {
		n = 1
	}
	if n > 5 {
		n = 5
	}
	sum, cnt := 0, 0
	for j := 0; j < n; j++ {
		for i := 0; i < n; i++ {
			fx, fy := x0, y0
			if n > 1 {
				fx += span * float64(i) / float64(n-1) * 0.999
				fy += span * float64(j) / float64(n-1) * 0.999
			} else {
				fx, fy = x0+span/2, y0+span/2
			}
			sum += lum(int(fx), int(fy))
			cnt++
		}
	}
	return sum / cnt
}

// decode reads the code with lum (0..255, coordinates already checked to
// lie inside the frame by Layout.valid).
func (l Layout) decode(lum func(x, y int) int) (uint16, bool) {
	thr := 128
	if l.Sync {
		white, black := 0, 0
		var sync [16]int
		for i := 0; i < 16; i++ {
			sync[i] = l.blockMean(i, 1, lum)
			if i&1 == 0 {
				white += sync[i]
			} else {
				black += sync[i]
			}
		}
		white /= 8
		black /= 8
		if white-black < 40 {
			return 0, false
		}
		thr = (white + black) / 2
		for i := 0; i < 16; i++ {
			if (sync[i] > thr) != (i&1 == 0) {
				return 0, false
			}
		}
	}
	var v uint16
	for i := 0; i < 16; i++ {
		v <<= 1
		if l.blockMean(i, 0, lum) > thr {
			v |= 1
		}
	}
	return v, true
}

// Decode reads a page-encoded marker (PageLayout of the image width) from
// img. ok is false when the image is too small or the sync row is absent.
func Decode(img image.Image) (counter uint16, ok bool) {
	if img == nil {
		return 0, false
	}
	return DecodeLayout(img, PageLayout(img.Bounds().Dx()))
}

// DecodeLayout reads a marker of layout l (relative to img.Bounds().Min).
func DecodeLayout(img image.Image, l Layout) (counter uint16, ok bool) {
	if img == nil {
		return 0, false
	}
	r := img.Bounds()
	if !l.valid(r.Dx(), r.Dy()) {
		return 0, false
	}
	return l.decode(lumaFunc(img))
}

// lumaFunc returns a luma reader (0..255, (3R+6G+B)/10 like common.js)
// for coordinates relative to img.Bounds().Min.
func lumaFunc(img image.Image) func(x, y int) int {
	r := img.Bounds()
	switch m := img.(type) {
	case *image.RGBA:
		return func(x, y int) int {
			i := m.PixOffset(r.Min.X+x, r.Min.Y+y)
			if i < 0 || i+2 >= len(m.Pix) {
				return 0
			}
			return (int(m.Pix[i])*3 + int(m.Pix[i+1])*6 + int(m.Pix[i+2])) / 10
		}
	case *image.NRGBA:
		return func(x, y int) int {
			i := m.PixOffset(r.Min.X+x, r.Min.Y+y)
			if i < 0 || i+3 >= len(m.Pix) {
				return 0
			}
			a := int(m.Pix[i+3])
			return (int(m.Pix[i])*3 + int(m.Pix[i+1])*6 + int(m.Pix[i+2])) * a / 2550
		}
	case *image.Gray:
		return func(x, y int) int {
			i := m.PixOffset(r.Min.X+x, r.Min.Y+y)
			if i < 0 || i >= len(m.Pix) {
				return 0
			}
			return int(m.Pix[i])
		}
	case *image.YCbCr:
		return func(x, y int) int {
			i := m.YOffset(r.Min.X+x, r.Min.Y+y)
			if i < 0 || i >= len(m.Y) {
				return 0
			}
			return int(m.Y[i])
		}
	}
	return func(x, y int) int {
		cr, cg, cb, _ := img.At(r.Min.X+x, r.Min.Y+y).RGBA()
		return int((cr>>8)*3+(cg>>8)*6+(cb>>8)) / 10
	}
}

// DecodeY reads a marker of layout l from an 8-bit luma plane (I420 Y)
// of w x h pixels with the given stride. Inconsistent arguments (short
// plane, stride < w) give ok = false.
func DecodeY(y []byte, stride, w, h int, l Layout) (counter uint16, ok bool) {
	if !planeOK(len(y), stride, w, h) || !l.valid(w, h) {
		return 0, false
	}
	return l.decode(func(px, py int) int { return int(y[py*stride+px]) })
}

func planeOK(n, stride, w, h int) bool {
	if w <= 0 || h <= 0 || stride < w || w > 1<<20 || h > 1<<20 || stride > 1<<22 {
		return false
	}
	return int64(stride)*int64(h-1)+int64(w) <= int64(n)
}

// blockRect is the pixel rectangle of block (col, row), relative.
func (l Layout) blockRect(col, row int) image.Rectangle {
	x0 := int(math.Round(l.X0 + float64(col)*l.Block))
	x1 := int(math.Round(l.X0 + float64(col+1)*l.Block))
	y0 := int(math.Round(l.Y0 + float64(row)*l.Block))
	y1 := int(math.Round(l.Y0 + float64(row+1)*l.Block))
	return image.Rect(x0, y0, x1, y1)
}

// Encode draws counter n into img with layout l (relative to
// img.Bounds().Min); pixels outside the image are skipped. It reports
// false when l does not fit.
func Encode(img draw.Image, n uint16, l Layout) bool {
	if img == nil {
		return false
	}
	b := img.Bounds()
	if !l.valid(b.Dx(), b.Dy()) {
		return false
	}
	white := image.NewUniform(color.White)
	black := image.NewUniform(color.Black)
	for i := 0; i < 16; i++ {
		src := black
		if n>>(15-i)&1 == 1 {
			src = white
		}
		draw.Draw(img, l.blockRect(i, 0).Add(b.Min).Intersect(b), src, image.Point{}, draw.Src)
		if l.Sync {
			src = black
			if i&1 == 0 {
				src = white
			}
			draw.Draw(img, l.blockRect(i, 1).Add(b.Min).Intersect(b), src, image.Point{}, draw.Src)
		}
	}
	return true
}

// EncodeY draws counter n into an 8-bit luma plane with limited-range
// levels (white 235, black 16). It reports false on inconsistent
// arguments or when l does not fit.
func EncodeY(y []byte, stride, w, h int, n uint16, l Layout) bool {
	if !planeOK(len(y), stride, w, h) || !l.valid(w, h) {
		return false
	}
	fill := func(r image.Rectangle, v byte) {
		r = r.Intersect(image.Rect(0, 0, w, h))
		for py := r.Min.Y; py < r.Max.Y; py++ {
			row := y[py*stride:]
			for px := r.Min.X; px < r.Max.X; px++ {
				row[px] = v
			}
		}
	}
	for i := 0; i < 16; i++ {
		v := byte(16)
		if n>>(15-i)&1 == 1 {
			v = 235
		}
		fill(l.blockRect(i, 0), v)
		if l.Sync {
			v = 16
			if i&1 == 0 {
				v = 235
			}
			fill(l.blockRect(i, 1), v)
		}
	}
	return true
}
