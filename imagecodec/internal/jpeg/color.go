// Derived from IJG libjpeg (IJG licence); see THIRD_PARTY_NOTICES.md.

package jpeg

import "image"

// YCbCr -> RGB fixed-point tables (libjpeg jdcolor.c, SCALEBITS=16).
var (
	crRTab [256]int32
	cbBTab [256]int32
	crGTab [256]int32
	cbGTab [256]int32
)

func init() {
	const half = 1 << 15
	fix := func(x float64) int32 { return int32(x*65536 + 0.5) }
	for i := 0; i < 256; i++ {
		x := int32(i - 128)
		crRTab[i] = (fix(1.40200)*x + half) >> 16
		cbBTab[i] = (fix(1.77200)*x + half) >> 16
		crGTab[i] = -fix(0.71414) * x
		cbGTab[i] = -fix(0.34414)*x + half
	}
}

type upKind int

const (
	upFull    upKind = iota // same resolution as the output
	upH2V1                  // fancy horizontal 2x
	upH1V2                  // fancy vertical 2x
	upH2V2                  // fancy 2x2
	upNearest               // generic replication
)

// upsampler produces full-resolution rows for one component.
type upsampler struct {
	c    *component
	kind upKind
	buf  []byte
	xmap []int32 // for upNearest: source column of each output column
	hmax int
	vmax int
}

func (d *decoder) newUpsampler(c *component) *upsampler {
	u := &upsampler{c: c, hmax: d.hmax, vmax: d.vmax}
	switch {
	case c.h == d.hmax && c.v == d.vmax:
		u.kind = upFull
		return u
	case !d.opts.NoFancyUpsampling && c.h*2 == d.hmax && c.v == d.vmax:
		u.kind = upH2V1
	case !d.opts.NoFancyUpsampling && c.h*2 == d.hmax && c.v*2 == d.vmax:
		u.kind = upH2V2
	case !d.opts.NoFancyUpsampling && c.h == d.hmax && c.v*2 == d.vmax:
		u.kind = upH1V2
	default:
		u.kind = upNearest
	}
	n := 2*c.cw + 2
	if n < d.w {
		n = d.w
	}
	u.buf = make([]byte, n)
	if u.kind == upNearest {
		u.xmap = make([]int32, d.w)
		for x := range u.xmap {
			sx := x * c.h / d.hmax
			if sx >= c.cw {
				sx = c.cw - 1
			}
			u.xmap[x] = int32(sx)
		}
	}
	return u
}

func (u *upsampler) planeRow(y int) []byte {
	c := u.c
	if y < 0 {
		y = 0
	}
	if y >= c.ch {
		y = c.ch - 1
	}
	off := y * c.stride
	return c.plane[off : off+c.cw]
}

// row returns output row y (at least w bytes valid).
func (u *upsampler) row(y int) []byte {
	c := u.c
	switch u.kind {
	case upFull:
		off := y * c.stride
		return c.plane[off : off+c.stride]
	case upNearest:
		src := u.planeRow(y * c.v / u.vmax)
		out := u.buf[:len(u.xmap)]
		for x, sx := range u.xmap {
			out[x] = src[sx]
		}
		return out
	case upH2V1:
		in := u.planeRow(y)
		h2v1(in, u.buf)
		return u.buf
	case upH1V2:
		cy := y / 2
		this := u.planeRow(cy)
		var nb []byte
		var bias int32
		if y&1 == 0 {
			nb, bias = u.planeRow(cy-1), 1
		} else {
			nb, bias = u.planeRow(cy+1), 2
		}
		out := u.buf[:len(this)]
		for x := range out {
			out[x] = uint8((int32(this[x])*3 + int32(nb[x]) + bias) >> 2)
		}
		return out
	default: // upH2V2
		cy := y / 2
		this := u.planeRow(cy)
		var nb []byte
		if y&1 == 0 {
			nb = u.planeRow(cy - 1)
		} else {
			nb = u.planeRow(cy + 1)
		}
		h2v2(this, nb, u.buf)
		return u.buf
	}
}

func h2v1(in, out []byte) {
	n := len(in)
	if n == 0 || len(out) < 2*n {
		return
	}
	if n == 1 {
		out[0], out[1] = in[0], in[0]
		return
	}
	out[0] = in[0]
	out[1] = uint8((int32(in[0])*3 + int32(in[1]) + 2) >> 2)
	for x := 1; x < n-1; x++ {
		v := int32(in[x]) * 3
		out[2*x] = uint8((v + int32(in[x-1]) + 1) >> 2)
		out[2*x+1] = uint8((v + int32(in[x+1]) + 2) >> 2)
	}
	v := int32(in[n-1])
	out[2*n-2] = uint8((v*3 + int32(in[n-2]) + 1) >> 2)
	out[2*n-1] = uint8(v)
}

func h2v2(this, nb, out []byte) {
	n := len(this)
	if n == 0 || len(nb) < n || len(out) < 2*n {
		return
	}
	cs := func(x int) int32 { return int32(this[x])*3 + int32(nb[x]) }
	if n == 1 {
		v := uint8((cs(0)*4 + 8) >> 4)
		out[0], out[1] = v, v
		return
	}
	last := cs(0)
	cur := last
	next := cs(1)
	out[0] = uint8((cur*4 + 8) >> 4)
	out[1] = uint8((cur*3 + next + 7) >> 4)
	last, cur = cur, next
	for x := 1; x < n-1; x++ {
		next = cs(x + 1)
		out[2*x] = uint8((cur*3 + last + 8) >> 4)
		out[2*x+1] = uint8((cur*3 + next + 7) >> 4)
		last, cur = cur, next
	}
	out[2*n-2] = uint8((cur*3 + last + 8) >> 4)
	out[2*n-1] = uint8((cur*4 + 7) >> 4)
}

// convert upsamples and color-converts the component planes into the
// output image.
func (d *decoder) convert() image.Image {
	w, h := d.w, d.h
	if len(d.comps) == 1 {
		c := &d.comps[0]
		return &image.Gray{Pix: c.plane, Stride: c.stride, Rect: image.Rect(0, 0, w, h)}
	}
	ups := make([]*upsampler, len(d.comps))
	for i := range d.comps {
		ups[i] = d.newUpsampler(&d.comps[i])
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	cs := d.colorSpace()
	for y := 0; y < h; y++ {
		out := img.Pix[y*img.Stride : y*img.Stride+4*w]
		r0 := ups[0].row(y)[:w]
		r1 := ups[1].row(y)[:w]
		r2 := ups[2].row(y)[:w]
		switch cs {
		case csRGB:
			for x := 0; x < w; x++ {
				o := out[4*x : 4*x+4 : 4*x+4]
				o[0], o[1], o[2], o[3] = r0[x], r1[x], r2[x], 255
			}
		case csYCbCr:
			ycc2rgb(out, r0, r1, r2)
		case csCMYK:
			r3 := ups[3].row(y)[:w]
			for x := 0; x < w; x++ {
				k := uint32(r3[x])
				o := out[4*x : 4*x+4 : 4*x+4]
				o[0] = uint8((uint32(r0[x])*k + 127) / 255)
				o[1] = uint8((uint32(r1[x])*k + 127) / 255)
				o[2] = uint8((uint32(r2[x])*k + 127) / 255)
				o[3] = 255
			}
		case csYCCK:
			r3 := ups[3].row(y)[:w]
			ycc2rgb(out, r0, r1, r2)
			for x := 0; x < w; x++ {
				k := uint32(r3[x])
				o := out[4*x : 4*x+4 : 4*x+4]
				o[0] = uint8(((255-uint32(o[0]))*k + 127) / 255)
				o[1] = uint8(((255-uint32(o[1]))*k + 127) / 255)
				o[2] = uint8(((255-uint32(o[2]))*k + 127) / 255)
			}
		}
	}
	return img
}

func ycc2rgb(out, yr, cb, cr []byte) {
	n := len(yr)
	if len(cb) < n || len(cr) < n || len(out) < 4*n {
		return
	}
	for x := 0; x < n; x++ {
		y := int32(yr[x])
		b, r := cb[x], cr[x]
		o := out[4*x : 4*x+4 : 4*x+4]
		o[0] = clamp8(y + crRTab[r])
		o[1] = clamp8(y + ((cbGTab[b] + crGTab[r]) >> 16))
		o[2] = clamp8(y + cbBTab[b])
		o[3] = 255
	}
}
