package vp8enc

import "browser/media/codec/video"

// Border widths of reference frames: luma vectors reach at most 16 pixels
// beyond the macroblock-aligned edge (plus 3 filter taps), chroma half
// of that. libvpx uses 32 and 16 as well.
const (
	borderY  = 32
	borderUV = 16
)

// frame is a macroblock-aligned picture with borders (reconstruction and
// reference frames; the padded source uses the same layout).
type frame struct {
	y, u, v plane
	aw, ah  int // macroblock-aligned size
}

func newFrame(aw, ah int) *frame {
	f := &frame{aw: aw, ah: ah}
	mk := func(w, h, b int) plane {
		s := w + 2*b
		return plane{pix: make([]byte, s*(h+2*b)), stride: s, origin: b*s + b, w: w, h: h, border: b}
	}
	f.y = mk(aw, ah, borderY)
	f.u = mk(aw/2, ah/2, borderUV)
	f.v = mk(aw/2, ah/2, borderUV)
	return f
}

func (f *frame) extend() {
	f.y.extend()
	f.u.extend()
	f.v.extend()
}

// loadSource copies the visible w x h I420 picture into f and replicates
// its right and bottom edges to the macroblock-aligned size.
func (f *frame) loadSource(src *video.Frame, w, h int) {
	cw, ch := (w+1)>>1, (h+1)>>1
	load := func(p *plane, pix []byte, stride, w, h int) {
		for y := 0; y < p.h; y++ {
			sy := min(y, h-1)
			o := p.off(0, y)
			row := p.pix[o : o+p.w]
			copy(row[:w], pix[sy*stride:sy*stride+w])
			v := row[w-1]
			for x := w; x < p.w; x++ {
				row[x] = v
			}
		}
	}
	load(&f.y, src.Y, src.YStride, w, h)
	load(&f.u, src.U, src.UVStride, cw, ch)
	load(&f.v, src.V, src.UVStride, cw, ch)
}
