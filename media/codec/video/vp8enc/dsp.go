package vp8enc

// Transforms. The forward transforms follow libvpx vp8/encoder/dct.c
// (vp8_short_fdct4x4_c, vp8_short_walsh4x4_c); they only need to be good
// approximations. The inverse transforms must match the decoder bit for
// bit: they are copied from media/codec/video/vp8/idct.go (libvpx
// vp8/common/idctllm.c, intermediate values truncated to 16 bits).

const (
	cospi8sqrt2minus1 = 20091
	sinpi8sqrt2       = 35468
)

func clamp255(v int32) uint8 {
	if uint32(v) > 255 {
		if v < 0 {
			return 0
		}
		return 255
	}
	return uint8(v)
}

// fdct4x4 transforms the 4x4 residual in (row-major) into out.
func fdct4x4(in *[16]int16, out *[16]int16) {
	var t [16]int32
	for i := 0; i < 4; i++ {
		ip := in[4*i : 4*i+4 : 4*i+4]
		a1 := (int32(ip[0]) + int32(ip[3])) * 8
		b1 := (int32(ip[1]) + int32(ip[2])) * 8
		c1 := (int32(ip[1]) - int32(ip[2])) * 8
		d1 := (int32(ip[0]) - int32(ip[3])) * 8
		t[4*i] = a1 + b1
		t[4*i+2] = a1 - b1
		t[4*i+1] = (c1*2217 + d1*5352 + 14500) >> 12
		t[4*i+3] = (d1*2217 - c1*5352 + 7500) >> 12
	}
	for i := 0; i < 4; i++ {
		a1 := t[i] + t[12+i]
		b1 := t[4+i] + t[8+i]
		c1 := t[4+i] - t[8+i]
		d1 := t[i] - t[12+i]
		out[i] = int16((a1 + b1 + 7) >> 4)
		out[8+i] = int16((a1 - b1 + 7) >> 4)
		v := (c1*2217 + d1*5352 + 12000) >> 16
		if d1 != 0 {
			v++
		}
		out[4+i] = int16(v)
		out[12+i] = int16((d1*2217 - c1*5352 + 51000) >> 16)
	}
}

// fwht4x4 is the forward Walsh-Hadamard transform of the 16 luma DC
// coefficients (in[i] = DC of luma block i, raster order).
func fwht4x4(in *[16]int16, out *[16]int16) {
	var t [16]int32
	for i := 0; i < 4; i++ {
		ip := in[4*i : 4*i+4 : 4*i+4]
		a1 := (int32(ip[0]) + int32(ip[2])) * 4
		d1 := (int32(ip[1]) + int32(ip[3])) * 4
		c1 := (int32(ip[1]) - int32(ip[3])) * 4
		b1 := (int32(ip[0]) - int32(ip[2])) * 4
		v := a1 + d1
		if a1 != 0 {
			v++
		}
		t[4*i] = v
		t[4*i+1] = b1 + c1
		t[4*i+2] = b1 - c1
		t[4*i+3] = a1 - d1
	}
	for i := 0; i < 4; i++ {
		a1 := t[i] + t[8+i]
		d1 := t[4+i] + t[12+i]
		c1 := t[4+i] - t[12+i]
		b1 := t[i] - t[8+i]
		a2, b2, c2, d2 := a1+d1, b1+c1, b1-c1, a1-d1
		if a2 < 0 {
			a2++
		}
		if b2 < 0 {
			b2++
		}
		if c2 < 0 {
			c2++
		}
		if d2 < 0 {
			d2++
		}
		out[i] = int16((a2 + 3) >> 3)
		out[4+i] = int16((b2 + 3) >> 3)
		out[8+i] = int16((c2 + 3) >> 3)
		out[12+i] = int16((d2 + 3) >> 3)
	}
}

// idctAdd adds the inverse DCT of in to the 4x4 block at dst[off:]
// (decoder idct.go).
func idctAdd(in *[16]int16, dst []byte, off, stride int) {
	var tmp [16]int16
	for i := 0; i < 4; i++ {
		i0, i4, i8, i12 := int32(in[i]), int32(in[4+i]), int32(in[8+i]), int32(in[12+i])
		a1 := i0 + i8
		b1 := i0 - i8
		t1 := (i4 * sinpi8sqrt2) >> 16
		t2 := i12 + ((i12 * cospi8sqrt2minus1) >> 16)
		c1 := t1 - t2
		t1 = i4 + ((i4 * cospi8sqrt2minus1) >> 16)
		t2 = (i12 * sinpi8sqrt2) >> 16
		d1 := t1 + t2
		tmp[i] = int16(a1 + d1)
		tmp[12+i] = int16(a1 - d1)
		tmp[4+i] = int16(b1 + c1)
		tmp[8+i] = int16(b1 - c1)
	}
	for i := 0; i < 4; i++ {
		r := tmp[4*i : 4*i+4 : 4*i+4]
		i0, i1, i2, i3 := int32(r[0]), int32(r[1]), int32(r[2]), int32(r[3])
		a1 := i0 + i2
		b1 := i0 - i2
		t1 := (i1 * sinpi8sqrt2) >> 16
		t2 := i3 + ((i3 * cospi8sqrt2minus1) >> 16)
		c1 := t1 - t2
		t1 = i1 + ((i1 * cospi8sqrt2minus1) >> 16)
		t2 = (i3 * sinpi8sqrt2) >> 16
		d1 := t1 + t2
		o0 := int32(int16((a1 + d1 + 4) >> 3))
		o3 := int32(int16((a1 - d1 + 4) >> 3))
		o1 := int32(int16((b1 + c1 + 4) >> 3))
		o2 := int32(int16((b1 - c1 + 4) >> 3))
		d := dst[off+i*stride : off+i*stride+4 : off+i*stride+4]
		d[0] = clamp255(o0 + int32(d[0]))
		d[1] = clamp255(o1 + int32(d[1]))
		d[2] = clamp255(o2 + int32(d[2]))
		d[3] = clamp255(o3 + int32(d[3]))
	}
}

// dcOnlyAdd is vp8_dc_only_idct_add (decoder idct.go).
func dcOnlyAdd(dc int16, dst []byte, off, stride int) {
	a := (int32(dc) + 4) >> 3
	if a == 0 {
		return
	}
	for i := 0; i < 4; i++ {
		d := dst[off+i*stride : off+i*stride+4 : off+i*stride+4]
		d[0] = clamp255(a + int32(d[0]))
		d[1] = clamp255(a + int32(d[1]))
		d[2] = clamp255(a + int32(d[2]))
		d[3] = clamp255(a + int32(d[3]))
	}
}

// blockAdd adds a dequantised block per the decoder's eob rule: the full
// transform when an AC coefficient is present, else the DC-only form.
func blockAdd(coef *[16]int16, hasAC bool, dst []byte, off, stride int) {
	if hasAC {
		idctAdd(coef, dst, off, stride)
	} else {
		dcOnlyAdd(coef[0], dst, off, stride)
	}
}

// invWHT is vp8_short_inv_walsh4x4 (or its DC-only form when only the DC
// is coded); it writes the DC of each luma block (decoder idct.go).
func invWHT(in *[16]int16, dcOnly bool, out *[16]int16) {
	if dcOnly {
		a := int16((int32(in[0]) + 3) >> 3)
		for i := range out {
			out[i] = a
		}
		return
	}
	var tmp [16]int16
	for i := 0; i < 4; i++ {
		i0, i4, i8, i12 := int32(in[i]), int32(in[4+i]), int32(in[8+i]), int32(in[12+i])
		a1 := i0 + i12
		b1 := i4 + i8
		c1 := i4 - i8
		d1 := i0 - i12
		tmp[i] = int16(a1 + b1)
		tmp[4+i] = int16(c1 + d1)
		tmp[8+i] = int16(a1 - b1)
		tmp[12+i] = int16(d1 - c1)
	}
	for i := 0; i < 4; i++ {
		i0, i1, i2, i3 := int32(tmp[4*i]), int32(tmp[4*i+1]), int32(tmp[4*i+2]), int32(tmp[4*i+3])
		a1 := i0 + i3
		b1 := i1 + i2
		c1 := i1 - i2
		d1 := i0 - i3
		out[4*i] = int16((a1 + b1 + 3) >> 3)
		out[4*i+1] = int16((c1 + d1 + 3) >> 3)
		out[4*i+2] = int16((a1 - b1 + 3) >> 3)
		out[4*i+3] = int16((d1 - c1 + 3) >> 3)
	}
}

// Distortion metrics.

func abs(v int32) int32 {
	m := v >> 31
	return (v ^ m) - m
}

// sad16 is the sum of absolute differences of two 16x16 blocks; it stops
// early once the sum exceeds limit.
func sad16(a []byte, ao, as int, b []byte, bo, bs int, limit int32) int32 {
	var s int32
	for y := 0; y < 16; y++ {
		ra := (*[16]byte)(a[ao : ao+16])
		rb := (*[16]byte)(b[bo : bo+16])
		s += absDiff(ra[0], rb[0]) + absDiff(ra[1], rb[1]) + absDiff(ra[2], rb[2]) + absDiff(ra[3], rb[3]) +
			absDiff(ra[4], rb[4]) + absDiff(ra[5], rb[5]) + absDiff(ra[6], rb[6]) + absDiff(ra[7], rb[7]) +
			absDiff(ra[8], rb[8]) + absDiff(ra[9], rb[9]) + absDiff(ra[10], rb[10]) + absDiff(ra[11], rb[11]) +
			absDiff(ra[12], rb[12]) + absDiff(ra[13], rb[13]) + absDiff(ra[14], rb[14]) + absDiff(ra[15], rb[15])
		if s > limit {
			return s
		}
		ao += as
		bo += bs
	}
	return s
}

func absDiff(a, b byte) int32 {
	d := int32(a) - int32(b)
	m := d >> 31
	return (d ^ m) - m
}

// sadN is the SAD of a w x h block.
func sadN(a []byte, ao, as int, b []byte, bo, bs int, w, h int) int32 {
	var s int32
	for y := 0; y < h; y++ {
		ra := a[ao : ao+w : ao+w]
		rb := b[bo : bo+w : bo+w]
		for x := range ra {
			s += abs(int32(ra[x]) - int32(rb[x]))
		}
		ao += as
		bo += bs
	}
	return s
}

// sseN is the sum of squared differences of a w x h block.
func sseN(a []byte, ao, as int, b []byte, bo, bs int, w, h int) int64 {
	var s int64
	for y := 0; y < h; y++ {
		ra := a[ao : ao+w : ao+w]
		rb := b[bo : bo+w : bo+w]
		var r int32
		for x := range ra {
			d := int32(ra[x]) - int32(rb[x])
			r += d * d
		}
		s += int64(r)
		ao += as
		bo += bs
	}
	return s
}

// satd4 is the sum of absolute 4x4 Hadamard coefficients of a - b.
func satd4(a []byte, ao, as int, b []byte, bo, bs int) int32 {
	var d [16]int32
	for y := 0; y < 4; y++ {
		ra := a[ao : ao+4 : ao+4]
		rb := b[bo : bo+4 : bo+4]
		d0 := int32(ra[0]) - int32(rb[0])
		d1 := int32(ra[1]) - int32(rb[1])
		d2 := int32(ra[2]) - int32(rb[2])
		d3 := int32(ra[3]) - int32(rb[3])
		s01, s23, t01, t23 := d0+d1, d2+d3, d0-d1, d2-d3
		d[4*y] = s01 + s23
		d[4*y+1] = s01 - s23
		d[4*y+2] = t01 + t23
		d[4*y+3] = t01 - t23
		ao += as
		bo += bs
	}
	var s int32
	for x := 0; x < 4; x++ {
		a0, a1, a2, a3 := d[x], d[4+x], d[8+x], d[12+x]
		s01, s23, t01, t23 := a0+a1, a2+a3, a0-a1, a2-a3
		s += abs(s01+s23) + abs(s01-s23) + abs(t01+t23) + abs(t01-t23)
	}
	return s
}

// satdN sums satd4 over a w x h block (w, h multiples of 4).
func satdN(a []byte, ao, as int, b []byte, bo, bs int, w, h int) int32 {
	var s int32
	for y := 0; y < h; y += 4 {
		for x := 0; x < w; x += 4 {
			s += satd4(a, ao+y*as+x, as, b, bo+y*bs+x, bs)
		}
	}
	return s
}

// sadBilinear16 is the SAD between the 16x16 source block and the
// reference at 1/8-pel offset (fx, fy) from ref[ro], interpolated with
// VP8's bilinear filter (libvpx sub-pixel variance: the motion search
// approximates the 6-tap prediction with it). It stops early once the
// sum exceeds limit.
func sadBilinear16(src []byte, so, ss int, ref []byte, ro, rs, fx, fy int, limit int32) int32 {
	var s int32
	switch {
	case fx == 0 && fy == 0:
		return sad16(src, so, ss, ref, ro, rs, limit)
	case fy == 0:
		f1 := int32(fx * 16)
		f0 := 128 - f1
		for y := 0; y < 16; y++ {
			r := ref[ro : ro+17 : ro+17]
			sr := src[so : so+16 : so+16]
			for x := 0; x < 16; x++ {
				p := (int32(r[x])*f0 + int32(r[x+1])*f1 + 64) >> 7
				s += abs(int32(sr[x]) - p)
			}
			if s > limit {
				return s
			}
			ro += rs
			so += ss
		}
	case fx == 0:
		f1 := int32(fy * 16)
		f0 := 128 - f1
		for y := 0; y < 16; y++ {
			r0 := ref[ro : ro+16 : ro+16]
			r1 := ref[ro+rs : ro+rs+16 : ro+rs+16]
			sr := src[so : so+16 : so+16]
			for x := 0; x < 16; x++ {
				p := (int32(r0[x])*f0 + int32(r1[x])*f1 + 64) >> 7
				s += abs(int32(sr[x]) - p)
			}
			if s > limit {
				return s
			}
			ro += rs
			so += ss
		}
	default:
		h1 := int32(fx * 16)
		h0 := 128 - h1
		v1 := int32(fy * 16)
		v0 := 128 - v1
		var prev, cur [16]int32
		r := ref[ro : ro+17 : ro+17]
		for x := 0; x < 16; x++ {
			prev[x] = (int32(r[x])*h0 + int32(r[x+1])*h1 + 64) >> 7
		}
		for y := 0; y < 16; y++ {
			ro += rs
			r := ref[ro : ro+17 : ro+17]
			sr := src[so : so+16 : so+16]
			for x := 0; x < 16; x++ {
				cur[x] = (int32(r[x])*h0 + int32(r[x+1])*h1 + 64) >> 7
				p := (prev[x]*v0 + cur[x]*v1 + 64) >> 7
				s += abs(int32(sr[x]) - p)
			}
			prev = cur
			if s > limit {
				return s
			}
			so += ss
		}
	}
	return s
}
