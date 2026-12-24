package avif

import (
	"bytes"
	"fmt"
	"image"
	"math/rand"
	"testing"
)

// TestToImageFastPaths compares toImage (whose common cases use the fused
// convRowMatrix420/444 rows and clampTab) with toImageRef, the general
// per-pixel conversion it replaced, over all subsamplings, bit depths,
// ranges, matrices, odd sizes and out-of-range samples.
func TestToImageFastPaths(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	subs := [][2]int{{0, 0}, {1, 0}, {1, 1}}
	for iter := 0; iter < 400; iter++ {
		sub := subs[iter%3]
		depth := []int{8, 10, 12}[rng.Intn(3)]
		w, h := 1+rng.Intn(37), 1+rng.Intn(23)
		p := &planar{w: w, h: h, depth: depth, subX: sub[0], subY: sub[1]}
		for i := 0; i < 3; i++ {
			pw, ph := w, h
			if i > 0 {
				pw, ph = p.chromaW(), p.chromaH()
			}
			stride := pw + rng.Intn(5)
			p.planes[i] = make([]uint16, stride*ph)
			p.stride[i] = stride
			for k := range p.planes[i] {
				switch rng.Intn(8) {
				case 0:
					p.planes[i][k] = 0
				case 1:
					p.planes[i][k] = uint16(1<<depth - 1)
				case 2:
					p.planes[i][k] = uint16(rng.Intn(65536)) // non-conformant
				default:
					p.planes[i][k] = uint16(rng.Intn(1 << depth))
				}
			}
		}
		o := convOptions{
			matrix:    []int{0, 1, 2, 4, 5, 6, 7, 8, 9, 10, 14}[rng.Intn(11)],
			fullRange: rng.Intn(2) == 0,
			nearest:   rng.Intn(4) == 0,
		}
		got, want := toImage(p, nil, o), toImageRef(p, nil, o)
		name := fmt.Sprintf("iter %d %dx%d depth %d sub %v %+v", iter, w, h, depth, sub, o)
		g, ok1 := got.(*image.RGBA)
		wt, ok2 := want.(*image.RGBA)
		if !ok1 || !ok2 || g.Rect != wt.Rect || !bytes.Equal(g.Pix, wt.Pix) {
			t.Fatalf("%s: fast path differs from the reference", name)
		}
	}
}

// TestClampTab checks clipR against clip8 over the whole table range.
func TestClampTab(t *testing.T) {
	for l := int32(-clampOff); l < 1024-clampOff; l++ {
		for _, frac := range []int32{0, 1, 1<<fracBits - 1} {
			v := l<<fracBits + frac
			if got, want := clipR(v), clip8(v-1<<(fracBits-1)); got != want {
				t.Fatalf("clipR(%d) = %d, want %d", v, got, want)
			}
		}
	}
}

// toImageRef is the general per-pixel conversion of toImage (as it was
// before the fused fast paths), kept as the reference.
func toImageRef(c *planar, a *planar, o convOptions) image.Image {
	w, h := c.w, c.h
	maxV := (1 << c.depth) - 1
	ybias, yrng := rangeOf(c.depth, o.fullRange)
	yTab := levelTable(c.depth, ybias, yrng)
	var aTab *[tabSize]uint8
	if a != nil {
		aTab = alphaTable(a.depth, a.fullRange)
	}

	if c.mono {
		if a == nil {
			img := image.NewGray(image.Rect(0, 0, w, h))
			for y := 0; y < h; y++ {
				src := c.planes[0][y*c.stride[0] : y*c.stride[0]+w]
				dst := img.Pix[y*img.Stride : y*img.Stride+w]
				for x, v := range src {
					dst[x] = clip8(yTab[v&tabMask])
				}
			}
			return img
		}
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			src := c.planes[0][y*c.stride[0] : y*c.stride[0]+w]
			as := a.planes[0][y*a.stride[0] : y*a.stride[0]+w]
			dst := img.Pix[y*img.Stride : y*img.Stride+4*w]
			for x, v := range src {
				g := clip8(yTab[v&tabMask])
				al := aTab[as[x]&tabMask]
				if o.premul {
					g = unpremul(g, al)
				}
				d := dst[4*x : 4*x+4 : 4*x+4]
				d[0], d[1], d[2], d[3] = g, g, g, al
			}
		}
		return img
	}

	mode, kr, kb := matrixFor(o.matrix)
	kg := 1 - kr - kb
	// Chroma samples arrive scaled by 16 (the sum of the filter weights).
	uvBias := int32(16 << (c.depth - 1))
	_, uvRng := rangeOf(c.depth, o.fullRange)
	if !o.fullRange {
		uvRng = float64(int(224) << (c.depth - 8))
	}
	uvScale := 255 / uvRng / 16 * (1 << fracBits)
	var crR, cbG, crG, cbB, kc int32
	switch mode {
	case modeMatrix:
		crR = roundI32(2 * (1 - kr) * uvScale)
		cbB = roundI32(2 * (1 - kb) * uvScale)
		crG = roundI32(2 * kr * (1 - kr) / kg * uvScale)
		cbG = roundI32(2 * kb * (1 - kb) / kg * uvScale)
	case modeIdentity:
		// Chroma planes carry B and R with the luma range.
		uvBias = int32(16 * ybias)
		kc = roundI32(255 / yrng / 16 * (1 << fracBits))
	case modeYCgCo:
		kc = roundI32(uvScale)
	}

	cw, chh := c.chromaW(), c.chromaH()
	tU := make([]int32, cw)
	tV := make([]int32, cw)
	rowU := make([]int32, w)
	rowV := make([]int32, w)

	var rgba *image.RGBA
	var nrgba *image.NRGBA
	var pix []byte
	var stride int
	if a == nil {
		rgba = image.NewRGBA(image.Rect(0, 0, w, h))
		pix, stride = rgba.Pix, rgba.Stride
	} else {
		nrgba = image.NewNRGBA(image.Rect(0, 0, w, h))
		pix, stride = nrgba.Pix, nrgba.Stride
	}

	for y := 0; y < h; y++ {
		// Vertical step: tU/tV carry weight 4.
		uvJ := y >> c.subY
		if uvJ >= chh {
			uvJ = chh - 1
		}
		adj := uvJ
		if c.subY == 1 && !o.nearest {
			switch {
			case y == 0:
			case y&1 == 1:
				if y != h-1 {
					adj = uvJ + 1
				}
			default:
				adj = uvJ - 1
			}
			if adj >= chh {
				adj = chh - 1
			}
		}
		u0 := c.planes[1][uvJ*c.stride[1] : uvJ*c.stride[1]+cw]
		v0 := c.planes[2][uvJ*c.stride[2] : uvJ*c.stride[2]+cw]
		if adj == uvJ {
			for k := range tU {
				tU[k] = 4 * int32(min(int(u0[k]), maxV))
				tV[k] = 4 * int32(min(int(v0[k]), maxV))
			}
		} else {
			u1 := c.planes[1][adj*c.stride[1] : adj*c.stride[1]+cw]
			v1 := c.planes[2][adj*c.stride[2] : adj*c.stride[2]+cw]
			for k := range tU {
				tU[k] = 3*int32(min(int(u0[k]), maxV)) + int32(min(int(u1[k]), maxV))
				tV[k] = 3*int32(min(int(v0[k]), maxV)) + int32(min(int(v1[k]), maxV))
			}
		}
		// Horizontal step: rowU/rowV carry weight 16.
		if c.subX == 0 {
			for x := 0; x < w; x++ {
				rowU[x] = 4 * tU[x]
				rowV[x] = 4 * tV[x]
			}
		} else if o.nearest {
			for x := 0; x < w; x++ {
				rowU[x] = 4 * tU[x>>1]
				rowV[x] = 4 * tV[x>>1]
			}
		} else {
			// Even x = 2k uses chroma k-1 as its neighbour, odd x = 2k+1
			// uses k+1; clamping to the plane replicates the edges
			// exactly as libavif does (an odd last column is 2k+1 = w-1
			// only when k is the last chroma column).
			for k := 0; k < cw; k++ {
				p, n := max(k-1, 0), min(k+1, cw-1)
				x := 2 * k
				u3, v3 := 3*tU[k], 3*tV[k]
				rowU[x], rowV[x] = u3+tU[p], v3+tV[p]
				if x+1 < w {
					rowU[x+1], rowV[x+1] = u3+tU[n], v3+tV[n]
				}
			}
		}

		ys := c.planes[0][y*c.stride[0] : y*c.stride[0]+w]
		dst := pix[y*stride : y*stride+4*w]
		ru, rv := rowU[:len(ys)], rowV[:len(ys)]
		var as []uint16
		if a != nil {
			as = a.planes[0][y*a.stride[0] : y*a.stride[0]+len(ys)]
		}
		if mode == modeMatrix && as == nil {
			// The common case, kept free of per-pixel branches.
			for x, ysv := range ys {
				yy := yTab[ysv&tabMask]
				u := ru[x] - uvBias
				v := rv[x] - uvBias
				d := dst[:4:4]
				d[0] = clip8(yy + crR*v)
				d[1] = clip8(yy - cbG*u - crG*v)
				d[2] = clip8(yy + cbB*u)
				d[3] = 255
				dst = dst[4:]
			}
			continue
		}
		for x, ysv := range ys {
			yy := yTab[ysv&tabMask]
			u := ru[x] - uvBias
			v := rv[x] - uvBias
			var r, g, b uint8
			switch mode {
			case modeMatrix:
				r = clip8(yy + crR*v)
				g = clip8(yy - cbG*u - crG*v)
				b = clip8(yy + cbB*u)
			case modeIdentity:
				g = clip8(yy)
				b = clip8(u * kc)
				r = clip8(v * kc)
			default: // YCgCo
				cg, co := u*kc, v*kc
				t := yy - cg
				g = clip8(yy + cg)
				b = clip8(t - co)
				r = clip8(t + co)
			}
			d := dst[:4:4]
			dst = dst[4:]
			if as == nil {
				d[0], d[1], d[2], d[3] = r, g, b, 255
				continue
			}
			al := aTab[as[x]&tabMask]
			if o.premul {
				r, g, b = unpremul(r, al), unpremul(g, al), unpremul(b, al)
			}
			d[0], d[1], d[2], d[3] = r, g, b, al
		}
	}
	if rgba != nil {
		return rgba
	}
	return nrgba
}
