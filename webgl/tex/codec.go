package tex

import (
	"encoding/binary"
	"math"
)

// codec converts pixels of one client (format, type) pair. Colour pixels
// expand to RGBA by the base format rules (RED -> (r,0,0,1), LUMINANCE ->
// (l,l,l,1), ALPHA -> (0,0,0,a), ...). Depth/stencil pixels use the float
// domain with v[0] = depth in [0,1] and v[1] = stencil (0..255).
type codec struct {
	format, typ uint32
	n           int  // components in memory (non-packed types)
	csize       int  // bytes per component (non-packed); whole pixel for packed
	size        int  // bytes per pixel
	packed      bool // one packed element per pixel
	integer     bool // integer domain (the *_INTEGER formats)
	ds          bool // depth/stencil format
}

func formatComps(format uint32) int {
	switch format {
	case RED, ALPHA, LUMINANCE, RED_INTEGER, DEPTH_COMPONENT, STENCIL_INDEX:
		return 1
	case RG, LUMINANCE_ALPHA, RG_INTEGER:
		return 2
	case RGB, RGB_INTEGER, SRGB_EXT:
		return 3
	case RGBA, RGBA_INTEGER, SRGB_ALPHA_EXT, DEPTH_STENCIL:
		return 4
	}
	return 0
}

func typeSize(t uint32) (int, bool) {
	switch t {
	case BYTE, UNSIGNED_BYTE:
		return 1, false
	case SHORT, UNSIGNED_SHORT, HALF_FLOAT, HALF_FLOAT_OES:
		return 2, false
	case INT, UNSIGNED_INT, FLOAT:
		return 4, false
	case UNSIGNED_SHORT_4_4_4_4, UNSIGNED_SHORT_5_5_5_1, UNSIGNED_SHORT_5_6_5:
		return 2, true
	case UNSIGNED_INT_2_10_10_10_REV, UNSIGNED_INT_24_8, UNSIGNED_INT_10F_11F_11F_REV, UNSIGNED_INT_5_9_9_9_REV:
		return 4, true
	case FLOAT_32_UNSIGNED_INT_24_8_REV:
		return 8, true
	}
	return 0, false
}

// codecFor returns the codec of a (format, type) pair. It accepts every
// pair that occurs in a valid combination or readPixels call (and a few
// more); validation of combinations is CheckCombo's job.
func codecFor(format, typ uint32) (codec, bool) {
	n := formatComps(format)
	sz, packed := typeSize(typ)
	if n == 0 || sz == 0 {
		return codec{}, false
	}
	c := codec{format: format, typ: typ, n: n, csize: sz, packed: packed}
	c.integer = format == RED_INTEGER || format == RG_INTEGER || format == RGB_INTEGER || format == RGBA_INTEGER
	c.ds = format == DEPTH_COMPONENT || format == DEPTH_STENCIL || format == STENCIL_INDEX
	if packed {
		c.size = sz
		switch typ {
		case UNSIGNED_SHORT_5_6_5, UNSIGNED_INT_10F_11F_11F_REV, UNSIGNED_INT_5_9_9_9_REV:
			if format != RGB {
				return codec{}, false
			}
		case UNSIGNED_SHORT_4_4_4_4, UNSIGNED_SHORT_5_5_5_1:
			if format != RGBA {
				return codec{}, false
			}
		case UNSIGNED_INT_2_10_10_10_REV:
			if format != RGBA && format != RGBA_INTEGER {
				return codec{}, false
			}
		case UNSIGNED_INT_24_8:
			if format != DEPTH_STENCIL && format != DEPTH_COMPONENT {
				return codec{}, false
			}
		case FLOAT_32_UNSIGNED_INT_24_8_REV:
			if format != DEPTH_STENCIL {
				return codec{}, false
			}
		}
		return c, true
	}
	if format == DEPTH_STENCIL {
		return codec{}, false
	}
	c.size = n * sz
	return c, true
}

var u8f [256]float32 // i/255
var srgbToLin [256]float32

func init() {
	for i := range u8f {
		u8f[i] = float32(i) / 255
		v := float64(i) / 255
		if v <= 0.04045 {
			srgbToLin[i] = float32(v / 12.92)
		} else {
			srgbToLin[i] = float32(math.Pow((v+0.055)/1.055, 2.4))
		}
	}
}

// SRGBToLinear decodes one sRGB-encoded component in [0,1].
func SRGBToLinear(v float32) float32 {
	if !(v > 0) {
		return 0
	}
	if v >= 1 {
		return 1
	}
	if v <= 0.04045 {
		return float32(float64(v) / 12.92)
	}
	return float32(math.Pow((float64(v)+0.055)/1.055, 2.4))
}

// LinearToSRGB encodes one linear component (clamped to [0,1]).
func LinearToSRGB(v float32) float32 {
	if !(v > 0) {
		return 0
	}
	if v >= 1 {
		return 1
	}
	if v < 0.0031308 {
		return float32(float64(v) * 12.92)
	}
	return float32(1.055*math.Pow(float64(v), 1/2.4) - 0.055)
}

// HalfToFloat converts IEEE binary16 bits to float32.
func HalfToFloat(h uint16) float32 {
	s := uint32(h>>15) << 31
	e := uint32(h>>10) & 31
	m := uint32(h) & 1023
	switch {
	case e == 0:
		if m == 0 {
			return math.Float32frombits(s)
		}
		f := float32(m) / 16777216 // m * 2^-24
		if s != 0 {
			f = -f
		}
		return f
	case e == 31:
		return math.Float32frombits(s | 0x7F800000 | m<<13)
	}
	return math.Float32frombits(s | (e+112)<<23 | m<<13)
}

// FloatToHalf converts float32 to binary16 bits, rounding to nearest even.
func FloatToHalf(f float32) uint16 {
	b := math.Float32bits(f)
	s := uint16(b>>16) & 0x8000
	e := int32(b>>23) & 255
	m := b & 0x7FFFFF
	if e == 255 {
		if m != 0 {
			return s | 0x7E00
		}
		return s | 0x7C00
	}
	e -= 127 - 15
	if e >= 31 {
		return s | 0x7C00
	}
	if e <= 0 {
		if e < -10 {
			return s
		}
		m |= 0x800000
		shift := uint32(14 - e)
		r := m >> shift
		rem := m & (1<<shift - 1)
		half := uint32(1) << (shift - 1)
		if rem > half || (rem == half && r&1 != 0) {
			r++
		}
		return s | uint16(r)
	}
	r := uint32(e)<<10 | m>>13
	rem := m & 0x1FFF
	if rem > 0x1000 || (rem == 0x1000 && r&1 != 0) {
		r++
	}
	return s | uint16(r)
}

// small unsigned floats (R11F_G11F_B10F): 5-bit exponent, mb mantissa bits.
func ufloatToF(v uint32, mb uint32) float32 {
	e := (v >> mb) & 31
	m := v & (1<<mb - 1)
	switch {
	case e == 0:
		return float32(m) / float32(uint32(1)<<mb) / 16384 // m/2^mb * 2^-14
	case e == 31:
		if m != 0 {
			return float32(math.NaN())
		}
		return float32(math.Inf(1))
	}
	return math.Float32frombits((e+112)<<23 | m<<(23-mb))
}

func fToUfloat(f float32, mb uint32) uint32 {
	if f != f {
		return 31<<mb | 1
	}
	if !(f > 0) {
		return 0
	}
	b := math.Float32bits(f)
	e := int32(b>>23) & 255
	m := b & 0x7FFFFF
	if e == 255 {
		return 31 << mb
	}
	e -= 112
	drop := 23 - mb
	if e >= 31 {
		return 30<<mb | (1<<mb - 1) // largest finite
	}
	if e <= 0 {
		m |= 0x800000
		shift := drop + uint32(1-e)
		if shift > 31 {
			return 0
		}
		r := m >> shift
		if (m>>(shift-1))&1 != 0 {
			r++
		}
		return r
	}
	r := uint32(e)<<mb | m>>drop
	if (m>>(drop-1))&1 != 0 {
		r++
	}
	if r>>mb >= 31 {
		return 30<<mb | (1<<mb - 1)
	}
	return r
}

func rgb9e5ToF(v uint32) [3]float32 {
	e := int(v>>27) - 15 - 9
	sc := float32(math.Ldexp(1, e))
	return [3]float32{float32(v&511) * sc, float32((v>>9)&511) * sc, float32((v>>18)&511) * sc}
}

func fToRGB9e5(r, g, b float32) uint32 {
	const maxv = 65408 // (511/512) * 2^16
	cl := func(x float32) float64 {
		if !(x > 0) {
			return 0
		}
		if x > maxv {
			return maxv
		}
		return float64(x)
	}
	rc, gc, bc := cl(r), cl(g), cl(b)
	mx := math.Max(rc, math.Max(gc, bc))
	ep := -16
	if mx > 0 {
		ep = int(math.Floor(math.Log2(mx)))
		if ep < -16 {
			ep = -16
		}
	}
	ep += 1 + 15
	ms := math.Floor(mx/math.Ldexp(1, ep-15-9) + 0.5)
	if ms >= 512 {
		ep++
	}
	sc := math.Ldexp(1, ep-15-9)
	q := func(x float64) uint32 {
		v := uint32(math.Floor(x/sc + 0.5))
		if v > 511 {
			v = 511
		}
		return v
	}
	return q(rc) | q(gc)<<9 | q(bc)<<18 | uint32(ep)<<27
}

func clamp01(v float32) float32 {
	if !(v > 0) {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func unorm(v float32, max float32) uint32 {
	return uint32(float32(clamp01(v)*max) + 0.5)
}

// snorm encodes v in [-1, 1] (NaN as 0).
func snorm(v float32, max float32) int32 {
	if v != v {
		return 0
	}
	if v < -1 {
		v = -1
	}
	if v > 1 {
		v = 1
	}
	x := v * max
	if x >= 0 {
		return int32(x + 0.5)
	}
	return int32(x - 0.5)
}

func le16(b []byte) uint32 { return uint32(binary.LittleEndian.Uint16(b)) }
func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

// expand maps n loaded components to RGBA by the base format.
func expandF(format uint32, c *[4]float32) [4]float32 {
	switch format {
	case RED, RED_INTEGER:
		return [4]float32{c[0], 0, 0, 1}
	case RG, RG_INTEGER:
		return [4]float32{c[0], c[1], 0, 1}
	case RGB, RGB_INTEGER, SRGB_EXT:
		return [4]float32{c[0], c[1], c[2], 1}
	case LUMINANCE:
		return [4]float32{c[0], c[0], c[0], 1}
	case ALPHA:
		return [4]float32{0, 0, 0, c[0]}
	case LUMINANCE_ALPHA:
		return [4]float32{c[0], c[0], c[0], c[1]}
	}
	return *c
}

func expandI(format uint32, c *[4]int32) [4]int32 {
	switch format {
	case RED_INTEGER, RED:
		return [4]int32{c[0], 0, 0, 1}
	case RG_INTEGER, RG:
		return [4]int32{c[0], c[1], 0, 1}
	case RGB_INTEGER, RGB:
		return [4]int32{c[0], c[1], c[2], 1}
	}
	return *c
}

// selectComps picks the stored components out of RGBA.
func selectF(format uint32, v *[4]float32) [4]float32 {
	switch format {
	case ALPHA:
		return [4]float32{v[3]}
	case LUMINANCE_ALPHA:
		return [4]float32{v[0], v[3]}
	}
	return *v
}

// loadF decodes one pixel in the float domain.
func (c *codec) loadF(b []byte) [4]float32 {
	if c.packed {
		return c.loadPackedF(b)
	}
	var v [4]float32
	switch c.typ {
	case UNSIGNED_BYTE:
		if c.format == STENCIL_INDEX {
			return [4]float32{0, float32(b[0]), 0, 1}
		}
		for i := 0; i < c.n; i++ {
			v[i] = u8f[b[i]]
		}
	case BYTE:
		for i := 0; i < c.n; i++ {
			f := float32(int8(b[i])) / 127
			if f < -1 {
				f = -1
			}
			v[i] = f
		}
	case UNSIGNED_SHORT:
		for i := 0; i < c.n; i++ {
			v[i] = float32(le16(b[2*i:])) / 65535
		}
	case SHORT:
		for i := 0; i < c.n; i++ {
			f := float32(int16(le16(b[2*i:]))) / 32767
			if f < -1 {
				f = -1
			}
			v[i] = f
		}
	case UNSIGNED_INT:
		for i := 0; i < c.n; i++ {
			v[i] = float32(float64(le32(b[4*i:])) / 4294967295)
		}
	case INT:
		for i := 0; i < c.n; i++ {
			v[i] = float32(math.Max(float64(int32(le32(b[4*i:])))/2147483647, -1))
		}
	case HALF_FLOAT, HALF_FLOAT_OES:
		for i := 0; i < c.n; i++ {
			v[i] = HalfToFloat(uint16(le16(b[2*i:])))
		}
	case FLOAT:
		for i := 0; i < c.n; i++ {
			v[i] = math.Float32frombits(le32(b[4*i:]))
		}
	}
	if c.ds {
		if c.typ == FLOAT {
			v[0] = clamp01(v[0])
		}
		return [4]float32{v[0], 0, 0, 1}
	}
	return expandF(c.format, &v)
}

func (c *codec) loadPackedF(b []byte) [4]float32 {
	switch c.typ {
	case UNSIGNED_SHORT_5_6_5:
		x := le16(b)
		return [4]float32{float32(x>>11) / 31, float32((x>>5)&63) / 63, float32(x&31) / 31, 1}
	case UNSIGNED_SHORT_4_4_4_4:
		x := le16(b)
		return [4]float32{float32(x>>12) / 15, float32((x>>8)&15) / 15, float32((x>>4)&15) / 15, float32(x&15) / 15}
	case UNSIGNED_SHORT_5_5_5_1:
		x := le16(b)
		return [4]float32{float32(x>>11) / 31, float32((x>>6)&31) / 31, float32((x>>1)&31) / 31, float32(x & 1)}
	case UNSIGNED_INT_2_10_10_10_REV:
		x := le32(b)
		if c.integer {
			return [4]float32{float32(x & 1023), float32((x >> 10) & 1023), float32((x >> 20) & 1023), float32(x >> 30)}
		}
		return [4]float32{float32(x&1023) / 1023, float32((x>>10)&1023) / 1023, float32((x>>20)&1023) / 1023, float32(x>>30) / 3}
	case UNSIGNED_INT_10F_11F_11F_REV:
		x := le32(b)
		return [4]float32{ufloatToF(x&2047, 6), ufloatToF((x>>11)&2047, 6), ufloatToF(x>>22, 5), 1}
	case UNSIGNED_INT_5_9_9_9_REV:
		r := rgb9e5ToF(le32(b))
		return [4]float32{r[0], r[1], r[2], 1}
	case UNSIGNED_INT_24_8:
		x := le32(b)
		d := float32(float64(x>>8) / 16777215)
		if c.format == DEPTH_COMPONENT {
			return [4]float32{d, 0, 0, 1}
		}
		return [4]float32{d, float32(x & 255), 0, 1}
	case FLOAT_32_UNSIGNED_INT_24_8_REV:
		d := clamp01(math.Float32frombits(le32(b)))
		return [4]float32{d, float32(b[4]), 0, 1}
	}
	return [4]float32{0, 0, 0, 1}
}

// storeF encodes one pixel from the float domain.
func (c *codec) storeF(b []byte, v [4]float32) {
	if c.packed {
		c.storePackedF(b, v)
		return
	}
	if c.ds {
		switch c.format {
		case STENCIL_INDEX:
			b[0] = stencilByte(v[1])
			return
		}
	}
	s := selectF(c.format, &v)
	switch c.typ {
	case UNSIGNED_BYTE:
		for i := 0; i < c.n; i++ {
			b[i] = byte(unorm(s[i], 255))
		}
	case BYTE:
		for i := 0; i < c.n; i++ {
			b[i] = byte(snorm(s[i], 127))
		}
	case UNSIGNED_SHORT:
		for i := 0; i < c.n; i++ {
			binary.LittleEndian.PutUint16(b[2*i:], uint16(unorm(s[i], 65535)))
		}
	case SHORT:
		for i := 0; i < c.n; i++ {
			binary.LittleEndian.PutUint16(b[2*i:], uint16(snorm(s[i], 32767)))
		}
	case UNSIGNED_INT:
		for i := 0; i < c.n; i++ {
			x := float64(clamp01(s[i]))*4294967295 + 0.5
			binary.LittleEndian.PutUint32(b[4*i:], uint32(math.Min(x, 4294967295)))
		}
	case INT:
		for i := 0; i < c.n; i++ {
			x := math.Max(-1, math.Min(1, float64(s[i])))
			if s[i] != s[i] {
				x = 0
			}
			binary.LittleEndian.PutUint32(b[4*i:], uint32(int32(math.Round(x*2147483647))))
		}
	case HALF_FLOAT, HALF_FLOAT_OES:
		for i := 0; i < c.n; i++ {
			binary.LittleEndian.PutUint16(b[2*i:], FloatToHalf(s[i]))
		}
	case FLOAT:
		for i := 0; i < c.n; i++ {
			x := s[i]
			if c.ds {
				x = clamp01(x)
			}
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
		}
	}
}

func stencilByte(f float32) byte {
	if !(f > 0) {
		return 0
	}
	if f >= 255 {
		return 255
	}
	return byte(f)
}

func (c *codec) storePackedF(b []byte, v [4]float32) {
	switch c.typ {
	case UNSIGNED_SHORT_5_6_5:
		x := unorm(v[0], 31)<<11 | unorm(v[1], 63)<<5 | unorm(v[2], 31)
		binary.LittleEndian.PutUint16(b, uint16(x))
	case UNSIGNED_SHORT_4_4_4_4:
		x := unorm(v[0], 15)<<12 | unorm(v[1], 15)<<8 | unorm(v[2], 15)<<4 | unorm(v[3], 15)
		binary.LittleEndian.PutUint16(b, uint16(x))
	case UNSIGNED_SHORT_5_5_5_1:
		x := unorm(v[0], 31)<<11 | unorm(v[1], 31)<<6 | unorm(v[2], 31)<<1 | unorm(v[3], 1)
		binary.LittleEndian.PutUint16(b, uint16(x))
	case UNSIGNED_INT_2_10_10_10_REV:
		var x uint32
		if c.integer {
			x = uint32(clampU(v[0], 1023)) | uint32(clampU(v[1], 1023))<<10 | uint32(clampU(v[2], 1023))<<20 | uint32(clampU(v[3], 3))<<30
		} else {
			x = unorm(v[0], 1023) | unorm(v[1], 1023)<<10 | unorm(v[2], 1023)<<20 | unorm(v[3], 3)<<30
		}
		binary.LittleEndian.PutUint32(b, x)
	case UNSIGNED_INT_10F_11F_11F_REV:
		x := fToUfloat(v[0], 6) | fToUfloat(v[1], 6)<<11 | fToUfloat(v[2], 5)<<22
		binary.LittleEndian.PutUint32(b, x)
	case UNSIGNED_INT_5_9_9_9_REV:
		binary.LittleEndian.PutUint32(b, fToRGB9e5(v[0], v[1], v[2]))
	case UNSIGNED_INT_24_8:
		d := uint32(float64(clamp01(v[0]))*16777215 + 0.5)
		var s uint32
		if c.format == DEPTH_STENCIL {
			s = uint32(stencilByte(v[1]))
		}
		binary.LittleEndian.PutUint32(b, d<<8|s)
	case FLOAT_32_UNSIGNED_INT_24_8_REV:
		binary.LittleEndian.PutUint32(b, math.Float32bits(clamp01(v[0])))
		binary.LittleEndian.PutUint32(b[4:], uint32(stencilByte(v[1])))
	}
}

func clampU(f float32, max uint32) uint32 {
	if !(f > 0) {
		return 0
	}
	if f >= float32(max) {
		return max
	}
	return uint32(f)
}

// loadI decodes one pixel in the integer domain (unsigned values as their
// bit patterns).
func (c *codec) loadI(b []byte) [4]int32 {
	var v [4]int32
	if c.packed {
		if c.typ == UNSIGNED_INT_2_10_10_10_REV {
			x := le32(b)
			return [4]int32{int32(x & 1023), int32((x >> 10) & 1023), int32((x >> 20) & 1023), int32(x >> 30)}
		}
		f := c.loadPackedF(b)
		return [4]int32{int32(f[0]), int32(f[1]), int32(f[2]), int32(f[3])}
	}
	switch c.typ {
	case UNSIGNED_BYTE:
		for i := 0; i < c.n; i++ {
			v[i] = int32(b[i])
		}
	case BYTE:
		for i := 0; i < c.n; i++ {
			v[i] = int32(int8(b[i]))
		}
	case UNSIGNED_SHORT:
		for i := 0; i < c.n; i++ {
			v[i] = int32(le16(b[2*i:]))
		}
	case SHORT:
		for i := 0; i < c.n; i++ {
			v[i] = int32(int16(le16(b[2*i:])))
		}
	case UNSIGNED_INT, INT:
		for i := 0; i < c.n; i++ {
			v[i] = int32(le32(b[4*i:]))
		}
	default:
		f := c.loadF(b)
		return [4]int32{int32(f[0]), int32(f[1]), int32(f[2]), int32(f[3])}
	}
	return expandI(c.format, &v)
}

// storeI encodes one pixel from the integer domain (values truncated to
// the component width).
func (c *codec) storeI(b []byte, v [4]int32) {
	if c.packed {
		if c.typ == UNSIGNED_INT_2_10_10_10_REV {
			x := uint32(v[0])&1023 | (uint32(v[1])&1023)<<10 | (uint32(v[2])&1023)<<20 | (uint32(v[3])&3)<<30
			binary.LittleEndian.PutUint32(b, x)
		}
		return
	}
	switch c.typ {
	case UNSIGNED_BYTE, BYTE:
		for i := 0; i < c.n; i++ {
			b[i] = byte(v[i])
		}
	case UNSIGNED_SHORT, SHORT:
		for i := 0; i < c.n; i++ {
			binary.LittleEndian.PutUint16(b[2*i:], uint16(v[i]))
		}
	case UNSIGNED_INT, INT:
		for i := 0; i < c.n; i++ {
			binary.LittleEndian.PutUint32(b[4*i:], uint32(v[i]))
		}
	case FLOAT:
		for i := 0; i < c.n; i++ {
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(float32(v[i])))
		}
	}
}

// Texel access for the rasteriser and samplers. b must hold at least
// f.Bytes bytes.

// LoadF decodes a colour texel to RGBA (raw stored values: sRGB formats
// are not linearised, see LoadLinear) or a depth/stencil texel to
// (depth, stencil, 0, 1).
func (f *Format) LoadF(b []byte) [4]float32 { return f.c.loadF(b) }

// LoadLinear is LoadF with the sRGB decode applied to RGB of sRGB formats.
func (f *Format) LoadLinear(b []byte) [4]float32 {
	if f.SRGB {
		v := [4]float32{srgbToLin[b[0]], srgbToLin[b[1]], srgbToLin[b[2]], 1}
		if f.Bytes == 4 {
			v[3] = u8f[b[3]]
		}
		return v
	}
	return f.c.loadF(b)
}

// StoreF encodes RGBA (or depth, stencil) into a texel, clamping and
// rounding per format (sRGB formats store the value as given; encode with
// StoreLinear).
func (f *Format) StoreF(b []byte, v [4]float32) { f.c.storeF(b, v) }

// StoreLinear is StoreF with the sRGB encode applied to RGB of sRGB formats.
func (f *Format) StoreLinear(b []byte, v [4]float32) {
	if f.SRGB {
		v[0], v[1], v[2] = LinearToSRGB(v[0]), LinearToSRGB(v[1]), LinearToSRGB(v[2])
	}
	f.c.storeF(b, v)
}

// LoadI decodes an integer texel (unsigned formats as bit patterns).
func (f *Format) LoadI(b []byte) [4]int32 { return f.c.loadI(b) }

// StoreI encodes an integer texel.
func (f *Format) StoreI(b []byte, v [4]int32) { f.c.storeI(b, v) }

// LoadDepth returns the depth of a depth texel in [0,1].
func (f *Format) LoadDepth(b []byte) float32 {
	switch f.Internal {
	case DEPTH_COMPONENT16:
		return float32(le16(b)) / 65535
	case DEPTH_COMPONENT24, DEPTH24_STENCIL8:
		return float32(float64(le32(b)>>8) / 16777215)
	case DEPTH_COMPONENT32F, DEPTH32F_STENCIL8:
		return math.Float32frombits(le32(b))
	}
	return 0
}

// StoreDepth writes the depth of a depth texel, keeping its stencil.
func (f *Format) StoreDepth(b []byte, z float32) {
	z = clamp01(z)
	switch f.Internal {
	case DEPTH_COMPONENT16:
		binary.LittleEndian.PutUint16(b, uint16(float32(z*65535)+0.5))
	case DEPTH_COMPONENT24, DEPTH24_STENCIL8:
		d := uint32(float64(z)*16777215 + 0.5)
		binary.LittleEndian.PutUint32(b, d<<8|le32(b)&255)
	case DEPTH_COMPONENT32F, DEPTH32F_STENCIL8:
		binary.LittleEndian.PutUint32(b, math.Float32bits(z))
	}
}

// LoadStencil returns the stencil value of a texel (0 without stencil).
func (f *Format) LoadStencil(b []byte) uint8 {
	switch f.Internal {
	case DEPTH24_STENCIL8:
		return b[0]
	case DEPTH32F_STENCIL8:
		return b[4]
	case STENCIL_INDEX8:
		return b[0]
	}
	return 0
}

// StoreStencil writes the stencil value of a texel, keeping its depth.
func (f *Format) StoreStencil(b []byte, s uint8) {
	switch f.Internal {
	case DEPTH24_STENCIL8, STENCIL_INDEX8:
		b[0] = s
	case DEPTH32F_STENCIL8:
		b[4] = s
	}
}

// StencilOffset is the byte offset of the stencil byte within a texel.
func (f *Format) StencilOffset() int {
	if f.Internal == DEPTH32F_STENCIL8 {
		return 4
	}
	return 0
}
