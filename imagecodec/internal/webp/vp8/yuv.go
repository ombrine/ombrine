// Derived from libwebp, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

import "image"

// YUV -> RGB conversion using libwebp's 14-bit fixed-point formulas.

const (
	yuvFix2  = 6
	yuvMask2 = (256 << yuvFix2) - 1
)

func multHi(v, coeff int) int { return (v * coeff) >> 8 }

func clip8yuv(v int) uint8 {
	if v&^yuvMask2 == 0 {
		return uint8(v >> yuvFix2)
	}
	if v < 0 {
		return 0
	}
	return 255
}

func yuvToRGB(y, u, v int, dst []byte) {
	_ = dst[2]
	yy := multHi(y, 19077)
	dst[0] = clip8yuv(yy + multHi(v, 26149) - 14234)
	dst[1] = clip8yuv(yy - multHi(u, 6419) - multHi(v, 13320) + 8708)
	dst[2] = clip8yuv(yy + multHi(u, 33050) - 17685)
}

// upsampleLinePair is libwebp's fancy upsampler: it converts one or two
// luma rows using chroma interpolated from the two chroma rows topU/V and
// curU/V. botY/botDst may be nil. Output is 4 bytes per pixel (alpha is
// left untouched).
func upsampleLinePair(topY, botY, topU, topV, curU, curV, topDst, botDst []byte, n int) {
	last := (n - 1) >> 1
	tlU, tlV := int(topU[0]), int(topV[0])
	lU, lV := int(curU[0]), int(curV[0])
	yuvToRGB(int(topY[0]), (3*tlU+lU+2)>>2, (3*tlV+lV+2)>>2, topDst[0:])
	if botY != nil {
		yuvToRGB(int(botY[0]), (3*lU+tlU+2)>>2, (3*lV+tlV+2)>>2, botDst[0:])
	}
	for x := 1; x <= last; x++ {
		tU, tV := int(topU[x]), int(topV[x])
		cU, cV := int(curU[x]), int(curV[x])
		avgU := tlU + tU + lU + cU + 8
		avgV := tlV + tV + lV + cV + 8
		d12U := (avgU + 2*(tU+lU)) >> 3
		d12V := (avgV + 2*(tV+lV)) >> 3
		d03U := (avgU + 2*(tlU+cU)) >> 3
		d03V := (avgV + 2*(tlV+cV)) >> 3
		yuvToRGB(int(topY[2*x-1]), (d12U+tlU)>>1, (d12V+tlV)>>1, topDst[4*(2*x-1):])
		yuvToRGB(int(topY[2*x]), (d03U+tU)>>1, (d03V+tV)>>1, topDst[4*(2*x):])
		if botY != nil {
			yuvToRGB(int(botY[2*x-1]), (d03U+lU)>>1, (d03V+lV)>>1, botDst[4*(2*x-1):])
			yuvToRGB(int(botY[2*x]), (d12U+cU)>>1, (d12V+cV)>>1, botDst[4*(2*x):])
		}
		tlU, tlV = tU, tV
		lU, lV = cU, cV
	}
	if n&1 == 0 {
		yuvToRGB(int(topY[n-1]), (3*tlU+lU+2)>>2, (3*tlV+lV+2)>>2, topDst[4*(n-1):])
		if botY != nil {
			yuvToRGB(int(botY[n-1]), (3*lU+tlU+2)>>2, (3*lV+tlV+2)>>2, botDst[4*(n-1):])
		}
	}
}

// ToImage converts the frame to an image. If alpha is non-nil (w*h bytes)
// it returns *image.NRGBA with that alpha, else an opaque *image.RGBA.
// Rows beyond f.Rows (truncated input) are left transparent.
func (f *Frame) ToImage(alpha []byte, fancy bool) image.Image {
	w, h := f.Width, f.Height
	rect := image.Rect(0, 0, w, h)
	var pix []byte
	var stride int
	var out image.Image
	if alpha != nil {
		m := image.NewNRGBA(rect)
		pix, stride, out = m.Pix, m.Stride, m
	} else {
		m := image.NewRGBA(rect)
		pix, stride, out = m.Pix, m.Stride, m
	}
	rows := f.Rows
	if rows > h {
		rows = h
	}
	if rows <= 0 {
		return out
	}
	ys, cs := f.YStride, f.UVStride
	yrow := func(y int) []byte { return f.Y[y*ys : y*ys+w] }
	urow := func(cy int) []byte { return f.U[cy*cs : cy*cs+(w+1)/2] }
	vrow := func(cy int) []byte { return f.V[cy*cs : cy*cs+(w+1)/2] }
	drow := func(y int) []byte { return pix[y*stride : y*stride+4*w] }
	if fancy {
		// Row 0 uses chroma row 0 only.
		upsampleLinePair(yrow(0), nil, urow(0), vrow(0), urow(0), vrow(0), drow(0), nil, w)
		lastC := (h+1)/2 - 1
		for y := 1; y < rows; y += 2 {
			k := (y + 1) / 2 // chroma row below
			top := k - 1
			cur := k
			if cur > lastC {
				cur = lastC
			}
			if y+1 < rows {
				upsampleLinePair(yrow(y), yrow(y+1), urow(top), vrow(top), urow(cur), vrow(cur), drow(y), drow(y+1), w)
			} else {
				upsampleLinePair(yrow(y), nil, urow(top), vrow(top), urow(cur), vrow(cur), drow(y), nil, w)
			}
		}
	} else {
		for y := 0; y < rows; y++ {
			yr, ur, vr, dr := yrow(y), urow(y>>1), vrow(y>>1), drow(y)
			for x := 0; x < w; x++ {
				yuvToRGB(int(yr[x]), int(ur[x>>1]), int(vr[x>>1]), dr[4*x:])
			}
		}
	}
	for y := 0; y < rows; y++ {
		dr := drow(y)
		if alpha != nil {
			ar := alpha[y*w : y*w+w]
			for x, a := range ar {
				dr[4*x+3] = a
			}
		} else {
			for x := 0; x < w; x++ {
				dr[4*x+3] = 255
			}
		}
	}
	return out
}
