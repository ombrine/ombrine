package raster

import "math/bits"

var u8f [256]float32

func init() {
	for i := range u8f {
		u8f[i] = float32(i) / 255
	}
}

func to8(v float32) byte {
	if !(v > 0) {
		return 0
	}
	if v >= 1 {
		return 255
	}
	return byte(v*255 + 0.5)
}

func factor(f uint32, s, d, c *[4]float32, k int) float32 {
	switch f {
	case ZERO:
		return 0
	case ONE:
		return 1
	case SRC_COLOR:
		return s[k]
	case ONE_MINUS_SRC_COLOR:
		return 1 - s[k]
	case SRC_ALPHA:
		return s[3]
	case ONE_MINUS_SRC_ALPHA:
		return 1 - s[3]
	case DST_ALPHA:
		return d[3]
	case ONE_MINUS_DST_ALPHA:
		return 1 - d[3]
	case DST_COLOR:
		return d[k]
	case ONE_MINUS_DST_COLOR:
		return 1 - d[k]
	case SRC_ALPHA_SATURATE:
		if k == 3 {
			return 1
		}
		return min(s[3], 1-d[3])
	case CONSTANT_COLOR:
		return c[k]
	case ONE_MINUS_CONSTANT_COLOR:
		return 1 - c[k]
	case CONSTANT_ALPHA:
		return c[3]
	case ONE_MINUS_CONSTANT_ALPHA:
		return 1 - c[3]
	}
	return 0
}

// blend applies the blend equations (ES 3.0 4.1.7). For fixed-point
// targets the caller clamps s and c to [0,1] first (d is in range).
func blend(bs *BlendState, s, d, c *[4]float32) [4]float32 {
	if bs.EqRGB == FUNC_ADD && bs.EqAlpha == FUNC_ADD && bs.DstRGB == ONE_MINUS_SRC_ALPHA && bs.DstAlpha == ONE_MINUS_SRC_ALPHA {
		// straight (SRC_ALPHA) or premultiplied (ONE) "over"
		ia := 1 - s[3]
		var sf float32 = 1
		if bs.SrcRGB == SRC_ALPHA {
			sf = s[3]
		} else if bs.SrcRGB != ONE {
			goto general
		}
		if bs.SrcAlpha != ONE && bs.SrcAlpha != SRC_ALPHA {
			goto general
		}
		sa := float32(1)
		if bs.SrcAlpha == SRC_ALPHA {
			sa = s[3]
		}
		return [4]float32{float32(s[0]*sf) + float32(d[0]*ia), float32(s[1]*sf) + float32(d[1]*ia),
			float32(s[2]*sf) + float32(d[2]*ia), float32(s[3]*sa) + float32(d[3]*ia)}
	}
general:
	var r [4]float32
	for k := 0; k < 4; k++ {
		eq, sf, df := bs.EqRGB, bs.SrcRGB, bs.DstRGB
		if k == 3 {
			eq, sf, df = bs.EqAlpha, bs.SrcAlpha, bs.DstAlpha
		}
		switch eq {
		case MIN:
			r[k] = min(s[k], d[k])
		case MAX:
			r[k] = max(s[k], d[k])
		case FUNC_SUBTRACT:
			r[k] = float32(s[k]*factor(sf, s, d, c, k)) - float32(d[k]*factor(df, s, d, c, k))
		case FUNC_REVERSE_SUBTRACT:
			r[k] = float32(d[k]*factor(df, s, d, c, k)) - float32(s[k]*factor(sf, s, d, c, k))
		default:
			r[k] = float32(s[k]*factor(sf, s, d, c, k)) + float32(d[k]*factor(df, s, d, c, k))
		}
	}
	return r
}

// flushRGBA8 writes the live lanes of the batch to the single RGBA8
// target of a dc.simple draw: no blending, or the "over" blend modes
// (t.over), computed exactly like blend's fast path.
func (w *worker) flushRGBA8(live uint64) {
	b := &w.b
	t := &w.dc.targets[0]
	out := &b.Out[t.out]
	r, g, bl, a := out[0][:64:64], out[1][:64:64], out[2][:64:64], out[3][:64:64]
	data := t.data
	if t.over == overNone {
		for live != 0 {
			i := bits.TrailingZeros64(live) & 63
			live &= live - 1
			o := t.layer + int(b.Y[i])*t.stride + int(b.X[i])*4
			p := data[o : o+4 : o+4]
			p[0], p[1], p[2], p[3] = to8(r[i]), to8(g[i]), to8(bl[i]), to8(a[i])
		}
		return
	}
	if t.over >= overAddOne {
		rgbSA, aSA := t.over == overAddSA || t.over == overAddSAA, t.over == overAddSAA
		for live != 0 {
			i := bits.TrailingZeros64(live) & 63
			live &= live - 1
			o := t.layer + int(b.Y[i])*t.stride + int(b.X[i])*4
			p := data[o : o+4 : o+4]
			sa := clamp01(a[i])
			s0, s1, s2 := clamp01(r[i]), clamp01(g[i]), clamp01(bl[i])
			sf, sfa := float32(1), float32(1)
			if rgbSA {
				sf = sa
			}
			if aSA {
				sfa = sa
			}
			p[0] = to8(float32(s0*sf) + u8f[p[0]])
			p[1] = to8(float32(s1*sf) + u8f[p[1]])
			p[2] = to8(float32(s2*sf) + u8f[p[2]])
			p[3] = to8(float32(sa*sfa) + u8f[p[3]])
		}
		return
	}
	rgbSA, aSA := t.over == overStraight || t.over == overStraightA, t.over == overStraightA
	for live != 0 {
		i := bits.TrailingZeros64(live) & 63
		live &= live - 1
		o := t.layer + int(b.Y[i])*t.stride + int(b.X[i])*4
		p := data[o : o+4 : o+4]
		sa := clamp01(a[i])
		s0, s1, s2 := clamp01(r[i]), clamp01(g[i]), clamp01(bl[i])
		if sa == 1 {
			// d*0 vanishes; s*1 is s (premultiplied or straight).
			p[0], p[1], p[2], p[3] = to8(s0), to8(s1), to8(s2), 255
			continue
		}
		ia := 1 - sa
		sf, sfa := float32(1), float32(1)
		if rgbSA {
			sf = sa
		}
		if aSA {
			sfa = sa
		}
		p[0] = to8(float32(s0*sf) + float32(u8f[p[0]]*ia))
		p[1] = to8(float32(s1*sf) + float32(u8f[p[1]]*ia))
		p[2] = to8(float32(s2*sf) + float32(u8f[p[2]]*ia))
		p[3] = to8(float32(sa*sfa) + float32(u8f[p[3]]*ia))
	}
}

// overMode classifies the blend fast path (see blend).
func overMode(bs *BlendState) uint8 {
	if bs.EqRGB != FUNC_ADD || bs.EqAlpha != FUNC_ADD {
		return overNone
	}
	if bs.DstRGB == ONE_MINUS_SRC_ALPHA && bs.DstAlpha == ONE_MINUS_SRC_ALPHA {
		switch {
		case bs.SrcRGB == ONE && bs.SrcAlpha == ONE:
			return overPremul
		case bs.SrcRGB == SRC_ALPHA && bs.SrcAlpha == ONE:
			return overStraight
		case bs.SrcRGB == SRC_ALPHA && bs.SrcAlpha == SRC_ALPHA:
			return overStraightA
		}
		return overNone
	}
	if bs.DstRGB == ONE && bs.DstAlpha == ONE {
		switch {
		case bs.SrcRGB == ONE && bs.SrcAlpha == ONE:
			return overAddOne
		case bs.SrcRGB == SRC_ALPHA && bs.SrcAlpha == ONE:
			return overAddSA
		case bs.SrcRGB == SRC_ALPHA && bs.SrcAlpha == SRC_ALPHA:
			return overAddSAA
		}
	}
	return overNone
}

const (
	overNone uint8 = iota
	overPremul
	overStraight  // rgb * src alpha, alpha * 1
	overStraightA // rgb and alpha * src alpha
	overAddOne    // ONE, ONE
	overAddSA     // SRC_ALPHA, ONE (alpha ONE, ONE)
	overAddSAA    // SRC_ALPHA, ONE (alpha SRC_ALPHA, ONE)
)

func clamp4(v [4]float32) [4]float32 {
	return [4]float32{clamp01(v[0]), clamp01(v[1]), clamp01(v[2]), clamp01(v[3])}
}

// writeColor writes lane i's outputs to every enabled draw buffer.
func (w *worker) writeColor(i, x, y int) {
	dc := w.dc
	b := &w.b
	for ti := 0; ti < dc.nt; ti++ {
		t := &dc.targets[ti]
		if !t.on {
			continue
		}
		o := t.layer + y*t.stride + x*t.bpp
		px := t.data[o : o+t.bpp : o+t.bpp]
		out := &b.Out[t.out]
		if t.kind == tgtInt {
			oi := &b.OutI[t.out]
			v := [4]int32{oi[0][i], oi[1][i], oi[2][i], oi[3][i]}
			if !t.allMask {
				old := t.f.LoadI(px)
				for k := 0; k < 4; k++ {
					if !t.mask[k] {
						v[k] = old[k]
					}
				}
			}
			t.f.StoreI(px, v)
			continue
		}
		s := [4]float32{out[0][i], out[1][i], out[2][i], out[3][i]}
		if t.kind == tgtRGBA8 {
			if !t.blend && t.allMask {
				px[0], px[1], px[2], px[3] = to8(s[0]), to8(s[1]), to8(s[2]), to8(s[3])
				continue
			}
			d := [4]float32{u8f[px[0]], u8f[px[1]], u8f[px[2]], u8f[px[3]]}
			r := s
			if t.blend {
				s = clamp4(s)
				r = blend(&t.bs, &s, &d, &dc.blendC)
			}
			for k := 0; k < 4; k++ {
				if t.mask[k] {
					px[k] = to8(r[k])
				}
			}
			continue
		}
		fixed := t.kind == tgtUnorm
		var d [4]float32
		if t.blend || !t.allMask {
			d = t.f.LoadLinear(px)
		}
		r := s
		if t.blend {
			c := dc.st.BlendColor
			if fixed {
				s, c = clamp4(s), dc.blendC
			}
			r = blend(&t.bs, &s, &d, &c)
		}
		if !t.allMask {
			for k := 0; k < 4; k++ {
				if !t.mask[k] {
					r[k] = d[k]
				}
			}
		}
		t.f.StoreLinear(px, r)
	}
}
