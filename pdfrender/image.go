package pdfrender

import (
	"container/list"
	"errors"
	"image"
	"image/color"
	"math"
	"sync"

	"browser/gfx"
	"browser/imagecodec"
	"browser/internal/geom"
	"browser/pdfread"
	"browser/pdfread/jpx"
)

// Images (PDF 32000-1 8.9): sample decoding for 1-16 bits per
// component, all colour spaces, Decode arrays, stencil masks, colour key
// masks, explicit masks and soft masks; DCT through imagecodec and JPX
// through pdfread/jpx. Large images are box-filtered down to about
// twice their device size while decoding.

// MaxImagePixels bounds the source size of one image.
const MaxImagePixels = 64 << 20

// maxJPXPixels bounds JPEG 2000 images (the decoder peaks at 5-7 bytes
// per sample).
const maxJPXPixels = 32 << 20

type decodedImage struct {
	img     *image.RGBA  // premultiplied colour image (nil for stencils)
	mask    *image.Alpha // stencil mask (ImageMask true): 255 = paint
	w, h    int
	smooth  bool
	byteLen int
}

func (in *interp) drawImage(s *pdfread.Stream, inline bool) {
	if in.c == nil {
		return
	}
	d := in.r.doc
	dict := s.Dict
	w, _ := d.Int(dict["Width"])
	h, _ := d.Int(dict["Height"])
	if w <= 0 || h <= 0 || int64(w)*int64(h) > MaxImagePixels || w > 1<<16 || h > 1<<16 {
		return
	}
	ctm := in.gs.ctm
	devW := math.Hypot(ctm.A, ctm.B)
	devH := math.Hypot(ctm.C, ctm.D)
	if !(devW > 0) || !(devH > 0) || math.IsInf(devW, 0) || math.IsInf(devH, 0) {
		return
	}
	unit := geom.RectXYWH(0, 0, 1, 1)
	if !in.chargePaint(&unit, ctm, 1) {
		return
	}
	fx := max(1, int(float64(w)/math.Max(1, devW*2)))
	fy := max(1, int(float64(h)/math.Max(1, devH*2)))
	isMask := truthy(d.Resolve(dict["ImageMask"]))
	var di *decodedImage
	key := imageKey{ref: s.Ref(), fx: fx, fy: fy}
	if !inline && s.Ref().Num != 0 {
		di = in.r.imgs.get(key)
	}
	if di == nil {
		var err error
		di, err = in.r.decodeImage(s, in.res, in.b, fx, fy, isMask)
		if err != nil {
			if errors.Is(err, pdfread.ErrBudget) || errors.Is(err, pdfread.ErrInterrupted) {
				in.fail(err)
			}
			if di == nil {
				return
			}
		}
		if !inline && s.Ref().Num != 0 {
			in.r.imgs.put(key, di)
		}
	}
	src := di.img
	if di.mask != nil {
		if err := in.b.ChargePixels(int64(di.w) * int64(di.h)); err != nil {
			in.fail(err)
			return
		}
		src = in.colorizeMask(di.mask)
		if src == nil {
			return
		}
	}
	in.c.SetTransform(ctm.Mul(geom.Matrix{A: 1 / float64(di.w), D: -1 / float64(di.h), F: 1}))
	in.c.SetGlobalAlpha(in.gs.fillAlpha)
	in.c.SetCompositeOp(in.gs.blend)
	defer in.resetPaintState()
	smooth := di.smooth
	if !smooth && devW < float64(di.w) {
		smooth = true // always filter when reducing
	}
	r := geom.RectXYWH(0, 0, float64(di.w), float64(di.h))
	in.c.DrawImage(src, r, r, smooth)
}

// colorizeMask paints a stencil mask with the current fill colour.
func (in *interp) colorizeMask(m *image.Alpha) *image.RGBA {
	var col gfx.Solid
	if in.uncolored && in.uncoloredPaint != nil {
		if s, ok := in.uncoloredPaint.(gfx.Solid); ok {
			col = s
		}
	} else if _, pat := in.gs.fill.cs.(*patternSpace); pat {
		col = gfx.Solid{A: 255} // pattern-filled stencils: black approximation
	} else {
		if in.isNonePaint(&in.gs.fill) {
			return nil
		}
		col = solidColor(&in.gs.fill, 1)
	}
	b := m.Rect
	img := image.NewRGBA(b)
	for i, a := range m.Pix {
		if a == 0 {
			continue
		}
		o := 4 * i
		img.Pix[o] = uint8(uint32(col.R) * uint32(a) / 255)
		img.Pix[o+1] = uint8(uint32(col.G) * uint32(a) / 255)
		img.Pix[o+2] = uint8(uint32(col.B) * uint32(a) / 255)
		img.Pix[o+3] = a
	}
	return img
}

// decodeImage decodes an image XObject or inline image, reduced by
// (fx, fy).
func (r *Renderer) decodeImage(s *pdfread.Stream, res pdfread.Dict, b *pdfread.Budget, fx, fy int, isMask bool) (*decodedImage, error) {
	d := r.doc
	dict := s.Dict
	w, _ := d.Int(dict["Width"])
	h, _ := d.Int(dict["Height"])
	if w <= 0 || h <= 0 || w > 1<<16 || h > 1<<16 || int64(w)*int64(h) > MaxImagePixels {
		return nil, errors.New("pdf: bad image size")
	}
	if err := b.ChargePixels(int64(w) * int64(h)); err != nil {
		return nil, err
	}
	data, codec, _, err := d.DecodeImageData(s, b)
	if err != nil && (errors.Is(err, pdfread.ErrBudget) || errors.Is(err, pdfread.ErrInterrupted)) {
		return nil, err
	}
	smooth := truthy(d.Resolve(dict["Interpolate"]))
	if codec == "DCTDecode" {
		img, _, derr := imagecodec.DecodeBytes(data, imagecodec.Options{Limits: imagecodec.Limits{MaxPixels: MaxImagePixels}})
		if img == nil {
			return nil, derr
		}
		// the JPEG's own size, not /Width /Height (1x1 declared, 64M
		// decoded), is what was decoded: charge the difference
		if ib := img.Bounds(); int64(ib.Dx())*int64(ib.Dy()) > int64(w)*int64(h) {
			if err := b.ChargePixels(int64(ib.Dx())*int64(ib.Dy()) - int64(max(w, 0))*int64(max(h, 0))); err != nil {
				return nil, err
			}
		}
		out := toPremulRGBA(img, fx, fy, d.Array(dict["Decode"]))
		di := &decodedImage{img: out, w: out.Rect.Dx(), h: out.Rect.Dy(), smooth: true}
		r.applyMasks(di, dict, res, b, w, h)
		di.byteLen = len(out.Pix)
		return di, nil
	}
	var samples sampleSource
	bpc, _ := d.Int(dict["BitsPerComponent"])
	var cs colorSpace
	ncomp := 1
	if codec == "JPXDecode" {
		// a page drawn at a fraction of the image's size decodes fewer
		// resolution levels (each halves both sides)
		reduce := 0
		for reduce < 5 && fx >= 2<<reduce && fy >= 2<<reduce {
			reduce++
		}
		if cw, ch, _, err := jpx.DecodeConfig(data); err == nil {
			// rounded up like the decoder (cw>>reduce charged 0 for cw < 2^reduce)
			if err := b.ChargePixels(int64((cw+1<<reduce-1)>>reduce) * int64((ch+1<<reduce-1)>>reduce)); err != nil {
				return nil, err
			}
		}
		jw, jh, jdata, jcomps, alpha, jerr := decodeJPX(data, maxJPXPixels, reduce)
		if jdata == nil {
			return nil, jerr
		}
		fx, fy = max(1, fx>>reduce), max(1, fy>>reduce)
		w, h, bpc = jw, jh, 8
		cs = r.jpxColorSpace(dict, res, b, jcomps)
		ncomp = cs.nComps()
		samples = sampleSource{data: jdata, bpc: 8, ncomp: jcomps, w: w, h: h}
		di, err := r.convertSamples(samples, cs, ncomp, nil, fx, fy, nil, b)
		if err != nil {
			return nil, err
		}
		if alpha != nil && truthy(d.Resolve(dict["SMaskInData"])) {
			applyAlpha(di.img, alpha, w, h)
		}
		r.applyMasks(di, dict, res, b, w, h)
		di.smooth = true
		return di, nil
	}
	if isMask {
		bpc = 1
		dec := numArray(d, dict["Decode"])
		inv := len(dec) >= 2 && dec[0] > dec[1]
		m := unpackMask(data, w, h, inv, fx, fy)
		return &decodedImage{mask: m, w: m.Rect.Dx(), h: m.Rect.Dy(), smooth: true, byteLen: len(m.Pix)}, nil
	}
	switch bpc {
	case 1, 2, 4, 8, 16:
	default:
		if bpc == 0 {
			bpc = 8
		} else {
			return nil, errors.New("pdf: bad BitsPerComponent")
		}
	}
	cs = r.resolveColorSpace(dict["ColorSpace"], res, b)
	if dict["ColorSpace"] == nil {
		// CCITT/JBIG2 images often omit it
		cs = deviceGray{}
	}
	ncomp = cs.nComps()
	if ncomp < 1 || ncomp > maxFuncInputs*4 {
		return nil, errors.New("pdf: bad image colour space")
	}
	samples = sampleSource{data: data, bpc: bpc, ncomp: ncomp, w: w, h: h}
	decode := numArray(d, dict["Decode"])
	var colorKey []int
	if mk := d.Array(dict["Mask"]); len(mk) >= 2*ncomp {
		for _, e := range mk[:2*ncomp] {
			v, _ := d.Int(e)
			colorKey = append(colorKey, v)
		}
	}
	di, err := r.convertSamples(samples, cs, ncomp, decode, fx, fy, colorKey, b)
	if err != nil {
		return nil, err
	}
	di.smooth = smooth || bpc > 1
	r.applyMasks(di, dict, res, b, w, h)
	return di, nil
}

type sampleSource struct {
	data       []byte
	bpc, ncomp int
	w, h       int
}

// convertSamples converts raw samples to a premultiplied RGBA image,
// box-reduced by (fx, fy). colorKey (raw sample ranges) makes matching
// pixels transparent.
func (r *Renderer) convertSamples(s sampleSource, cs colorSpace, ncomp int, decode []float64, fx, fy int, colorKey []int, b *pdfread.Budget) (*decodedImage, error) {
	w, h := s.w, s.h
	ow, oh := (w+fx-1)/fx, (h+fy-1)/fy
	out := image.NewRGBA(image.Rect(0, 0, ow, oh))
	maxv := float64(int(1)<<min(s.bpc, 16) - 1)
	if s.bpc == 16 {
		maxv = 65535
	}
	// per-component decode ranges
	dmin := make([]float64, ncomp)
	dmax := make([]float64, ncomp)
	base := baseDecode(cs)
	_, indexed := cs.(*indexedSpace)
	for i := 0; i < ncomp; i++ {
		if indexed {
			dmin[i], dmax[i] = 0, maxv
		} else if 2*i+1 < len(base) {
			dmin[i], dmax[i] = base[2*i], base[2*i+1]
		} else {
			dmin[i], dmax[i] = 0, 1
		}
		if 2*i+1 < len(decode) {
			dmin[i], dmax[i] = decode[2*i], decode[2*i+1]
		}
	}
	// lookup tables for one-component spaces with <= 8 bits
	var lut []color.NRGBA
	if ncomp == 1 && s.bpc <= 8 {
		n := 1 << s.bpc
		lut = make([]color.NRGBA, n)
		for v := 0; v < n; v++ {
			c := dmin[0] + float64(v)*(dmax[0]-dmin[0])/maxv
			rr, gg, bb := cs.toRGB([]float64{c})
			lut[v] = color.NRGBA{uint8(rr*255 + 0.5), uint8(gg*255 + 0.5), uint8(bb*255 + 0.5), 255}
		}
	}
	_, isRGB := cs.(deviceRGB)
	_, isGray := cs.(deviceGray)
	_, isCMYK := cs.(deviceCMYK)
	identityDecode := len(decode) == 0
	stride := (w*ncomp*s.bpc + 7) / 8
	sums := make([]uint32, ow*4)
	cnts := make([]uint32, ow)
	row := make([]color.NRGBA, w)
	comps := make([]float64, ncomp)
	raw := make([]int, ncomp)
	// small cache for multi-component generic conversions
	type ck struct{ a, b, c, d uint16 }
	cache := map[ck]color.NRGBA{}
	genericCalls := 0
	for y := 0; y < h; y++ {
		if b != nil && y&7 == 0 {
			if err := b.Err(); err != nil {
				return nil, err
			}
		}
		off := y * stride
		var line []byte
		if off < len(s.data) {
			line = s.data[off:min(off+stride, len(s.data))]
		}
		br := bitReader{data: line}
		for x := 0; x < w; x++ {
			var c color.NRGBA
			switch {
			case len(line) == 0:
				c = color.NRGBA{255, 255, 255, 255}
				if lut != nil {
					c = lut[0]
				}
			case lut != nil:
				v, _ := br.read(s.bpc)
				raw[0] = int(v)
				c = lut[v&uint32(len(lut)-1)]
			case s.bpc == 8 && identityDecode && isRGB:
				i := 3 * x
				if i+2 < len(line) {
					c = color.NRGBA{line[i], line[i+1], line[i+2], 255}
					raw[0], raw[1], raw[2] = int(line[i]), int(line[i+1]), int(line[i+2])
				}
			case s.bpc == 8 && identityDecode && isCMYK:
				i := 4 * x
				if i+3 < len(line) {
					rr, gg, bb := cmykToRGB(float64(line[i])/255, float64(line[i+1])/255, float64(line[i+2])/255, float64(line[i+3])/255)
					c = color.NRGBA{uint8(rr*255 + 0.5), uint8(gg*255 + 0.5), uint8(bb*255 + 0.5), 255}
					for k := 0; k < 4; k++ {
						raw[k] = int(line[i+k])
					}
				}
			default:
				for k := 0; k < ncomp; k++ {
					v, _ := br.read(s.bpc)
					raw[k] = int(v)
					comps[k] = dmin[k] + float64(v)*(dmax[k]-dmin[k])/maxv
				}
				if ncomp <= 4 {
					var key ck
					for k := 0; k < ncomp; k++ {
						switch k {
						case 0:
							key.a = uint16(raw[k])
						case 1:
							key.b = uint16(raw[k])
						case 2:
							key.c = uint16(raw[k])
						case 3:
							key.d = uint16(raw[k])
						}
					}
					if v, ok := cache[key]; ok {
						c = v
						break
					}
					if b != nil {
						genericCalls++
						if genericCalls&63 == 0 {
							if err := b.ChargeOps(64); err != nil {
								return nil, err
							}
						}
					}
					rr, gg, bb := cs.toRGB(comps)
					c = color.NRGBA{uint8(rr*255 + 0.5), uint8(gg*255 + 0.5), uint8(bb*255 + 0.5), 255}
					if len(cache) < 1<<16 {
						cache[key] = c
					}
				} else {
					if b != nil {
						genericCalls++
						if genericCalls&63 == 0 {
							if err := b.ChargeOps(64); err != nil {
								return nil, err
							}
						}
					}
					rr, gg, bb := cs.toRGB(comps)
					c = color.NRGBA{uint8(rr*255 + 0.5), uint8(gg*255 + 0.5), uint8(bb*255 + 0.5), 255}
				}
			}
			_ = isGray
			if colorKey != nil {
				masked := true
				for k := 0; k < ncomp; k++ {
					if raw[k] < colorKey[2*k] || raw[k] > colorKey[2*k+1] {
						masked = false
						break
					}
				}
				if masked {
					c = color.NRGBA{}
				}
			}
			row[x] = c
		}
		// accumulate into the reduced row (premultiplied sums)
		for x := 0; x < w; x++ {
			c := row[x]
			o := x / fx
			a := uint32(c.A)
			sums[4*o] += uint32(c.R) * a / 255
			sums[4*o+1] += uint32(c.G) * a / 255
			sums[4*o+2] += uint32(c.B) * a / 255
			sums[4*o+3] += a
			cnts[o]++
		}
		if (y+1)%fy == 0 || y == h-1 {
			oy := y / fy
			p := out.Pix[oy*out.Stride:]
			for o := 0; o < ow; o++ {
				n := cnts[o]
				if n == 0 {
					continue
				}
				p[4*o] = uint8(sums[4*o] / n)
				p[4*o+1] = uint8(sums[4*o+1] / n)
				p[4*o+2] = uint8(sums[4*o+2] / n)
				p[4*o+3] = uint8(sums[4*o+3] / n)
			}
			clear(sums)
			clear(cnts)
		}
	}
	return &decodedImage{img: out, w: ow, h: oh, byteLen: len(out.Pix)}, nil
}

// unpackMask decodes a 1-bit stencil mask (sample 0 paints unless
// inverted), box-reduced by (fx, fy).
func unpackMask(data []byte, w, h int, inv bool, fx, fy int) *image.Alpha {
	ow, oh := (w+fx-1)/fx, (h+fy-1)/fy
	out := image.NewAlpha(image.Rect(0, 0, ow, oh))
	stride := (w + 7) / 8
	sums := make([]uint32, ow)
	cnts := make([]uint32, ow)
	for y := 0; y < h; y++ {
		off := y * stride
		for x := 0; x < w; x++ {
			bit := byte(1) // missing data: not painted
			if i := off + x/8; i < len(data) {
				bit = data[i] >> (7 - uint(x)&7) & 1
			}
			paint := bit == 0
			if inv {
				paint = !paint
			}
			o := x / fx
			if paint {
				sums[o] += 255
			}
			cnts[o]++
		}
		if (y+1)%fy == 0 || y == h-1 {
			oy := y / fy
			for o := 0; o < ow; o++ {
				if cnts[o] > 0 {
					out.Pix[oy*out.Stride+o] = uint8(sums[o] / cnts[o])
				}
			}
			clear(sums)
			clear(cnts)
		}
	}
	return out
}

// applyMasks applies /Mask (stencil stream) and /SMask to di.
func (r *Renderer) applyMasks(di *decodedImage, dict pdfread.Dict, res pdfread.Dict, b *pdfread.Budget, srcW, srcH int) {
	if di.img == nil {
		return
	}
	d := r.doc
	if sm := d.Stream(dict["SMask"]); sm != nil {
		if a := r.decodeGrayMask(sm, res, b, di.w, di.h, false); a != nil {
			applyAlpha(di.img, a.Pix, di.w, di.h)
		}
		return
	}
	if mk := d.Stream(dict["Mask"]); mk != nil {
		if a := r.decodeGrayMask(mk, res, b, di.w, di.h, true); a != nil {
			applyAlpha(di.img, a.Pix, di.w, di.h)
		}
	}
}

// decodeGrayMask decodes a soft mask (gray image) or stencil mask stream
// resampled to w x h.
func (r *Renderer) decodeGrayMask(s *pdfread.Stream, res pdfread.Dict, b *pdfread.Budget, w, h int, stencil bool) *image.Alpha {
	d := r.doc
	mw, _ := d.Int(s.Dict["Width"])
	mh, _ := d.Int(s.Dict["Height"])
	if mw <= 0 || mh <= 0 || mw > 1<<16 || mh > 1<<16 || int64(mw)*int64(mh) > MaxImagePixels {
		return nil
	}
	fx := max(1, mw/max(1, w))
	fy := max(1, mh/max(1, h))
	var m *image.Alpha
	if stencil || truthy(d.Resolve(s.Dict["ImageMask"])) {
		// the soft-mask path charges in decodeImage; a stencil does it here
		if b.ChargePixels(int64(mw)*int64(mh)) != nil {
			return nil
		}
		data, _, _, err := d.DecodeImageData(s, b)
		if err != nil && len(data) == 0 {
			return nil
		}
		dec := numArray(d, s.Dict["Decode"])
		m = unpackMask(data, mw, mh, len(dec) >= 2 && dec[0] > dec[1], fx, fy)
	} else {
		// A soft-mask image has no /SMask or /Mask of its own (ISO
		// 32000-1 Table 89). Dropping them also stops a self-referencing
		// mask (/SMask 5 0 R inside object 5) from recursing until the
		// stack overflows (fatal, unrecoverable).
		ms := *s
		ms.Dict = make(pdfread.Dict, len(s.Dict))
		for k, v := range s.Dict {
			if k != "SMask" && k != "Mask" {
				ms.Dict[k] = v
			}
		}
		di, err := r.decodeImage(&ms, res, b, fx, fy, false)
		if di == nil || di.img == nil {
			_ = err
			return nil
		}
		// luminance of the decoded gray image
		m = image.NewAlpha(di.img.Rect)
		for i := range m.Pix {
			m.Pix[i] = di.img.Pix[4*i] // gray: R == G == B
		}
		if dec := numArray(d, s.Dict["Decode"]); len(dec) >= 2 && dec[0] > dec[1] {
			_ = dec // already applied through the gray colour space decode
		}
	}
	if m.Rect.Dx() == w && m.Rect.Dy() == h {
		return m
	}
	// nearest-neighbour resample
	out := image.NewAlpha(image.Rect(0, 0, w, h))
	mw2, mh2 := m.Rect.Dx(), m.Rect.Dy()
	for y := 0; y < h; y++ {
		sy := y * mh2 / h
		for x := 0; x < w; x++ {
			sx := x * mw2 / w
			out.Pix[y*out.Stride+x] = m.Pix[sy*m.Stride+sx]
		}
	}
	return out
}

// applyAlpha multiplies a premultiplied image by alpha values.
func applyAlpha(img *image.RGBA, alpha []byte, w, h int) {
	n := min(len(alpha), w*h, len(img.Pix)/4)
	for i := 0; i < n; i++ {
		a := uint32(alpha[i])
		if a == 255 {
			continue
		}
		p := img.Pix[4*i : 4*i+4]
		p[0] = uint8(uint32(p[0]) * a / 255)
		p[1] = uint8(uint32(p[1]) * a / 255)
		p[2] = uint8(uint32(p[2]) * a / 255)
		p[3] = uint8(uint32(p[3]) * a / 255)
	}
}

// toPremulRGBA converts a decoded image to premultiplied RGBA reduced by
// (fx, fy), applying an inverting Decode array for gray images.
func toPremulRGBA(src image.Image, fx, fy int, decode pdfread.Array) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	ow, oh := (w+fx-1)/fx, (h+fy-1)/fy
	invert := false
	if len(decode) >= 2 {
		if v, ok := pdfread.Num(decode[0]); ok && v == 1 {
			invert = true
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, ow, oh))
	sums := make([]uint32, ow*4)
	cnts := make([]uint32, ow)
	rgba, isRGBA := src.(*image.RGBA)
	gray, isGray := src.(*image.Gray)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var r, g, bl, a uint32
			switch {
			case isRGBA:
				i := rgba.PixOffset(b.Min.X+x, b.Min.Y+y)
				r, g, bl, a = uint32(rgba.Pix[i]), uint32(rgba.Pix[i+1]), uint32(rgba.Pix[i+2]), uint32(rgba.Pix[i+3])
			case isGray:
				v := uint32(gray.Pix[gray.PixOffset(b.Min.X+x, b.Min.Y+y)])
				r, g, bl, a = v, v, v, 255
			default:
				cr, cg, cb, ca := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
				r, g, bl, a = cr>>8, cg>>8, cb>>8, ca>>8
			}
			if invert {
				r, g, bl = a-r, a-g, a-bl
			}
			o := x / fx
			sums[4*o] += r
			sums[4*o+1] += g
			sums[4*o+2] += bl
			sums[4*o+3] += a
			cnts[o]++
		}
		if (y+1)%fy == 0 || y == h-1 {
			oy := y / fy
			p := out.Pix[oy*out.Stride:]
			for o := 0; o < ow; o++ {
				if n := cnts[o]; n > 0 {
					p[4*o], p[4*o+1], p[4*o+2], p[4*o+3] = uint8(sums[4*o]/n), uint8(sums[4*o+1]/n), uint8(sums[4*o+2]/n), uint8(sums[4*o+3]/n)
				}
			}
			clear(sums)
			clear(cnts)
		}
	}
	return out
}

func (r *Renderer) jpxColorSpace(dict pdfread.Dict, res pdfread.Dict, b *pdfread.Budget, comps int) colorSpace {
	if dict["ColorSpace"] != nil {
		cs := r.resolveColorSpace(dict["ColorSpace"], res, b)
		if cs.nComps() <= comps {
			return cs
		}
	}
	switch {
	case comps >= 4:
		return deviceCMYK{}
	case comps == 3:
		return deviceRGB{}
	}
	return deviceGray{}
}

// ---- image cache ----

type imageKey struct {
	ref    pdfread.Ref
	fx, fy int
}

type imageCache struct {
	mu    sync.Mutex
	mem   Memory // also charged, when set
	max   int
	used  int
	ll    *list.List
	items map[imageKey]*list.Element
}

type cacheEntry struct {
	key imageKey
	img *decodedImage
}

func newImageCache(max int) *imageCache {
	return &imageCache{max: max, ll: list.New(), items: map[imageKey]*list.Element{}}
}

func (c *imageCache) get(k imageKey) *decodedImage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[k]; ok {
		c.ll.MoveToFront(e)
		return e.Value.(*cacheEntry).img
	}
	return nil
}

func (c *imageCache) put(k imageKey, di *decodedImage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if di.byteLen > c.max/4 {
		return
	}
	if e, ok := c.items[k]; ok {
		c.removeLocked(e)
	}
	for c.used+di.byteLen > c.max && c.ll.Len() > 0 {
		c.removeLocked(c.ll.Back())
	}
	for c.mem != nil && !c.mem.Reserve(int64(di.byteLen)) {
		if c.ll.Len() == 0 {
			return // the embedder's budget is full: do not cache
		}
		c.removeLocked(c.ll.Back())
	}
	c.items[k] = c.ll.PushFront(&cacheEntry{k, di})
	c.used += di.byteLen
}

func (c *imageCache) removeLocked(e *list.Element) {
	ce := e.Value.(*cacheEntry)
	c.ll.Remove(e)
	delete(c.items, ce.key)
	c.used -= ce.img.byteLen
	if c.mem != nil {
		c.mem.Release(int64(ce.img.byteLen))
	}
}

// Flush drops cached decoded images and parsed fonts (and returns their
// bytes to Options.Memory).
func (r *Renderer) Flush() {
	r.imgs.mu.Lock()
	for r.imgs.ll.Len() > 0 {
		r.imgs.removeLocked(r.imgs.ll.Back())
	}
	r.imgs.mu.Unlock()
	r.mu.Lock()
	r.flushFontsLocked()
	r.formFonts = nil
	r.formFontBytes = 0
	r.mu.Unlock()
}
