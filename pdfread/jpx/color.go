package jpx

import "fmt"

// Enumerated colour spaces of the 'colr' box (ISO/IEC 15444-1 I.5.3.3 and
// 15444-2 M.11.7.3).
const (
	ecsYCbCr1  = 1
	ecsYCbCr2  = 3
	ecsYCbCr3  = 4
	ecsCMYK    = 12
	ecsYCCK    = 13
	ecsLab     = 14
	ecsSRGB    = 16
	ecsGray    = 17
	ecsSYCC    = 18
	ecsESRGB   = 20
	ecsROMMRGB = 21
	ecsESYCC   = 24
)

type chanSrc struct {
	comp int
	pcol int // palette column, -1 for direct use
}

// finish assembles the output image: palette mapping, upsampling of
// subsampled components, cdef reordering and YCC conversion.
func (d *decoder) finish() (*Image, error) {
	box := d.box
	img := &Image{Width: d.W, Height: d.H, AlphaComp: -1}
	var chans []chanSrc
	pal := box.pal
	if pal != nil && len(box.cmap) > 0 {
		for _, e := range box.cmap {
			if e.comp >= d.nc {
				return nil, fmt.Errorf("%w: cmap references component %d", ErrFormat, e.comp)
			}
			s := chanSrc{e.comp, -1}
			if e.mtyp == 1 && e.pcol < pal.cols {
				s.pcol = e.pcol
			}
			chans = append(chans, s)
		}
	} else {
		for c := 0; c < d.nc; c++ {
			chans = append(chans, chanSrc{c, -1})
		}
	}
	n := len(chans)
	img.NumComps = n
	img.Signed = make([]bool, n)
	for i, s := range chans {
		if s.pcol >= 0 {
			img.Signed[i] = pal.signed[s.pcol]
		} else {
			img.Signed[i] = d.siz.comps[s.comp].signed
		}
	}
	W, H := d.W, d.H
	if d.direct {
		img.Data = d.out
	} else {
		img.Data = make([]byte, int64(W)*int64(H)*int64(n))
		xmap := make([]int, W)
		for ch, s := range chans {
			c := s.comp
			plane := d.planes[c]
			pw, ph := d.pW[c], d.pH[c]
			if pw == 0 || ph == 0 {
				continue
			}
			cp := d.siz.comps[c]
			for x := range xmap {
				xmap[x] = int(max(0, min(int64(pw-1), floorDiv(d.X0+int64(x), cp.dx)-d.pX0[c])))
			}
			var lut [256]uint8
			pp := d.pPrec[c]
			for y := 0; y < H; y++ {
				cy := int(max(0, min(int64(ph-1), floorDiv(d.Y0+int64(y), cp.dy)-d.pY0[c])))
				prow := plane[cy*pw : cy*pw+pw]
				out := img.Data[(y*W)*n+ch:]
				switch {
				case s.pcol >= 0:
					for x, sx := range xmap {
						idx := min(int(prow[sx]), pal.n-1)
						out[x*n] = pal.vals[idx*pal.cols+s.pcol]
					}
				case pp >= 8:
					sh := uint(pp - 8)
					for x, sx := range xmap {
						out[x*n] = uint8(prow[sx] >> sh)
					}
				default:
					if y == 0 {
						m := 1<<uint(pp) - 1
						for v := 0; v <= m; v++ {
							lut[v] = uint8((v*255 + m/2) / m)
						}
					}
					for x, sx := range xmap {
						out[x*n] = lut[prow[sx]&0xff]
					}
				}
			}
		}
	}
	d.planes = nil

	// cdef: colour channels in association order, then the others, then
	// opacity.
	if len(box.cdef) > 0 {
		order, alpha := cdefOrder(box.cdef, n)
		if alpha >= 0 {
			img.AlphaComp = alpha
		}
		identity := true
		for i, o := range order {
			if o != i {
				identity = false
			}
		}
		if !identity {
			perm(img.Data, order, n)
			s := make([]bool, n)
			for i, o := range order {
				s[i] = img.Signed[o]
			}
			img.Signed = s
		}
	}

	img.ColorSpace = CSUnknown
	if box.haveColr {
		if box.meth == 2 || box.meth == 3 {
			img.ColorSpace = CSICC
			img.ICC = box.icc
		} else {
			colors := n
			if img.AlphaComp >= 0 {
				colors--
			}
			switch box.enumCS {
			case ecsSRGB, ecsESRGB, ecsROMMRGB:
				img.ColorSpace = CSsRGB
			case ecsGray:
				img.ColorSpace = CSGray
			case ecsCMYK:
				img.ColorSpace = CSCMYK
			case ecsLab:
				img.ColorSpace = CSLab
			case ecsSYCC, ecsESYCC, ecsYCbCr1, ecsYCbCr2, ecsYCbCr3:
				if colors >= 3 && !d.mctUsed {
					yccToRGB(img.Data, n, false)
				}
				img.ColorSpace = CSsRGB
			case ecsYCCK:
				if colors >= 4 {
					if !d.mctUsed {
						yccToRGB(img.Data, n, true)
					} else {
						invert3(img.Data, n)
					}
				}
				img.ColorSpace = CSCMYK
			}
		}
	}
	return img, nil
}

func cdefOrder(cdef []cdefEntry, n int) ([]int, int) {
	order := make([]int, 0, n)
	used := make([]bool, n)
	isAlpha := make([]bool, n)
	for _, e := range cdef {
		if e.cn < n && (e.typ == 1 || e.typ == 2) {
			isAlpha[e.cn] = true
		}
	}
	for a := 1; a <= n; a++ {
		for _, e := range cdef {
			if e.typ == 0 && e.asoc == a && e.cn < n && !used[e.cn] {
				order = append(order, e.cn)
				used[e.cn] = true
				break
			}
		}
	}
	for i := 0; i < n; i++ {
		if !used[i] && !isAlpha[i] {
			order = append(order, i)
			used[i] = true
		}
	}
	alpha := -1
	for i := 0; i < n; i++ {
		if !used[i] {
			if alpha < 0 {
				alpha = len(order)
			}
			order = append(order, i)
		}
	}
	return order, alpha
}

func perm(data []byte, order []int, n int) {
	tmp := make([]byte, n)
	for p := 0; p+n <= len(data); p += n {
		px := data[p : p+n]
		for i, o := range order {
			tmp[i] = px[o]
		}
		copy(px, tmp)
	}
}

func clamp8(v int32) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// yccToRGB converts the first three samples of each pixel from YCbCr
// (offset chroma) to RGB; with invert (YCCK) the result is CMY.
func yccToRGB(data []byte, n int, invert bool) {
	const (
		crR = 91881  // 1.402 << 16
		cbG = 22554  // 0.344136 << 16
		crG = 46802  // 0.714136 << 16
		cbB = 116130 // 1.772 << 16
	)
	for p := 0; p+n <= len(data); p += n {
		y := int32(data[p]) << 16
		cb := int32(data[p+1]) - 128
		cr := int32(data[p+2]) - 128
		r := clamp8((y + crR*cr + 1<<15) >> 16)
		g := clamp8((y - cbG*cb - crG*cr + 1<<15) >> 16)
		b := clamp8((y + cbB*cb + 1<<15) >> 16)
		if invert {
			r, g, b = 255-r, 255-g, 255-b
		}
		data[p], data[p+1], data[p+2] = r, g, b
	}
}

func invert3(data []byte, n int) {
	for p := 0; p+n <= len(data); p += n {
		data[p], data[p+1], data[p+2] = 255-data[p], 255-data[p+1], 255-data[p+2]
	}
}
