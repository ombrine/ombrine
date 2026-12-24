// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// Inverse transforms, bit-exact with libvpx vp8/common/idctllm.c
// (intermediate values are truncated to 16 bits as libvpx's short arrays).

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

// idctAdd adds the inverse DCT of in to the 4x4 block at dst[off:].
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

// dcOnlyAdd is vp8_dc_only_idct_add: dc is the (16-bit) dequantised DC.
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

// blockAdd adds the residual of one block per libvpx's eob rule.
func blockAdd(m *mbCoeffs, b int, dst []byte, off, stride int) {
	if m.eob[b] > 1 {
		idctAdd(&m.coef[b], dst, off, stride)
	} else {
		dcOnlyAdd(m.coef[b][0], dst, off, stride)
	}
}

// invWHT is vp8_short_inv_walsh4x4 (or its DC-only form): it writes the
// luma DC coefficients from the Y2 block.
func invWHT(m *mbCoeffs) {
	in := &m.coef[24]
	if m.eob[24] <= 1 {
		a := int16((int32(in[0]) + 3) >> 3)
		for i := 0; i < 16; i++ {
			m.coef[i][0] = a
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
		m.coef[4*i][0] = int16((a1 + b1 + 3) >> 3)
		m.coef[4*i+1][0] = int16((c1 + d1 + 3) >> 3)
		m.coef[4*i+2][0] = int16((a1 - b1 + 3) >> 3)
		m.coef[4*i+3][0] = int16((d1 - c1 + 3) >> 3)
	}
}
