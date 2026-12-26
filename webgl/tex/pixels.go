package tex

import (
	"image"
	"image/color"
)

// PixelStore holds the pixel storage parameters of one direction: the
// UNPACK_* values for uploads, the PACK_* values for readPixels (where
// ImageHeight, SkipImages, FlipY and Premultiply are ignored).
type PixelStore struct {
	Alignment   int // 1, 2, 4 or 8 (0 means 4)
	RowLength   int // 0: the width
	ImageHeight int // 0: the height
	SkipPixels  int
	SkipRows    int
	SkipImages  int
	FlipY       bool // UNPACK_FLIP_Y_WEBGL
	Premultiply bool // UNPACK_PREMULTIPLY_ALPHA_WEBGL
}

// Layout is the client memory layout of a w x h x d pixel rectangle.
type Layout struct {
	PixelSize   int   // bytes per pixel
	RowStride   int64 // bytes between rows
	ImageStride int64 // bytes between images (3D)
	Skip        int64 // bytes before the first pixel
	Size        int64 // bytes the client buffer must hold (Skip + data; the last row is not padded)
}

const maxClientBytes = 1 << 40

// ClientLayout computes the client memory layout (ES 3.0 3.7.4/4.3.2 and
// the WebGL 2 rules). Errors: InvalidEnum for an unknown (format, type)
// pair, InvalidValue for negative sizes or a bad alignment,
// InvalidOperation when SkipPixels + w > RowLength or SkipRows + h >
// ImageHeight (when those are set) or the size overflows.
func ClientLayout(ps *PixelStore, w, h, d int, format, typ uint32) (Layout, error) {
	c, ok := codecFor(format, typ)
	if !ok {
		return Layout{}, InvalidEnum
	}
	if w < 0 || h < 0 || d < 0 || ps.RowLength < 0 || ps.ImageHeight < 0 || ps.SkipPixels < 0 || ps.SkipRows < 0 || ps.SkipImages < 0 {
		return Layout{}, InvalidValue
	}
	a := ps.Alignment
	if a == 0 {
		a = 4
	}
	if a != 1 && a != 2 && a != 4 && a != 8 {
		return Layout{}, InvalidValue
	}
	if ps.RowLength > 0 && ps.SkipPixels+w > ps.RowLength {
		return Layout{}, InvalidOperation
	}
	if ps.ImageHeight > 0 && ps.SkipRows+h > ps.ImageHeight {
		return Layout{}, InvalidOperation
	}
	if w > 1<<20 || h > 1<<20 || d > 1<<20 || ps.RowLength > 1<<20 || ps.ImageHeight > 1<<20 ||
		ps.SkipPixels > 1<<20 || ps.SkipRows > 1<<20 || ps.SkipImages > 1<<20 {
		return Layout{}, InvalidOperation
	}
	// Every product and sum below saturates at satLimit (> maxClientBytes)
	// so hostile pixel-store values can neither overflow int64 (negative
	// or wrapped sizes) nor slip past the size check.
	l := Layout{PixelSize: c.size}
	rl := int64(w)
	if ps.RowLength > 0 {
		rl = int64(ps.RowLength)
	}
	es := int64(c.csize) // element size
	rowBytes := satMul(rl, int64(c.size))
	if es >= int64(a) {
		l.RowStride = rowBytes
	} else {
		l.RowStride = satAdd(rowBytes, int64(a)-1) / int64(a) * int64(a)
	}
	ih := int64(h)
	if ps.ImageHeight > 0 {
		ih = int64(ps.ImageHeight)
	}
	l.ImageStride = satMul(l.RowStride, ih)
	l.Skip = satAdd(satAdd(satMul(int64(ps.SkipImages), l.ImageStride), satMul(int64(ps.SkipRows), l.RowStride)),
		satMul(int64(ps.SkipPixels), int64(c.size)))
	if w > 0 && h > 0 && d > 0 {
		l.Size = satAdd(satAdd(l.Skip, satMul(int64(d-1), l.ImageStride)),
			satAdd(satMul(int64(h-1), l.RowStride), satMul(int64(w), int64(c.size))))
	} else {
		l.Size = 0
	}
	if l.Size > maxClientBytes || l.Skip > maxClientBytes || l.RowStride > maxClientBytes ||
		l.ImageStride > maxClientBytes || l.Size < 0 || l.Skip < 0 {
		return Layout{}, InvalidOperation
	}
	return l, nil
}

// satLimit is where satMul/satAdd saturate: above maxClientBytes, far
// below int64 overflow.
const satLimit = maxClientBytes * 2

// satMul returns a*b for a, b >= 0, saturated at satLimit (negative
// inputs also give satLimit, so they fail the caller's size check).
func satMul(a, b int64) int64 {
	if a < 0 || b < 0 {
		return satLimit
	}
	if a == 0 || b == 0 {
		return 0
	}
	if a > satLimit/b {
		return satLimit
	}
	return min(a*b, satLimit)
}

// satAdd returns a+b for a, b >= 0, saturated at satLimit.
func satAdd(a, b int64) int64 {
	if a < 0 || b < 0 || a > satLimit-b {
		return satLimit
	}
	return a + b
}

func (m *Image) checkRegion(x, y, z, w, h, d int) error {
	if m == nil {
		return InvalidOperation
	}
	if x < 0 || y < 0 || z < 0 || w < 0 || h < 0 || d < 0 ||
		int64(x)+int64(w) > int64(m.W) || int64(y)+int64(h) > int64(m.H) || int64(z)+int64(d) > int64(m.D) {
		return InvalidValue
	}
	return nil
}

func hasAlpha(format uint32) bool {
	return format == RGBA || format == LUMINANCE_ALPHA || format == ALPHA || format == SRGB_ALPHA_EXT
}

// Upload converts client pixel data of (format, type) laid out per ps into
// the region (x, y, z, w, h, d) of the image (texImage/texSubImage with an
// ArrayBufferView or PBO bytes). FlipY reverses the rows of every image,
// Premultiply multiplies colour by alpha. Errors: InvalidValue when the
// region is outside the image, InvalidEnum for unknown pairs,
// InvalidOperation when src is too small or the pair cannot be stored in
// this format's domain (integer vs. normalised). A nil src zero-fills the
// region.
func (m *Image) Upload(x, y, z, w, h, d int, format, typ uint32, src []byte, ps *PixelStore) error {
	if err := m.checkRegion(x, y, z, w, h, d); err != nil {
		return err
	}
	if ps == nil {
		ps = &PixelStore{Alignment: 4}
	}
	sc, ok := codecFor(format, typ)
	if !ok {
		return InvalidEnum
	}
	dc := &m.Fmt.c
	if sc.integer != dc.integer || sc.ds != dc.ds {
		return InvalidOperation
	}
	l, err := ClientLayout(ps, w, h, d, format, typ)
	if err != nil {
		return err
	}
	bpp := m.Fmt.Bytes
	if src == nil {
		for zz := 0; zz < d; zz++ {
			for yy := 0; yy < h; yy++ {
				o := m.Offset(x, y+yy, z+zz)
				clear(m.Data[o : o+w*bpp])
			}
		}
		return nil
	}
	if int64(len(src)) < l.Size {
		return InvalidOperation
	}
	if w == 0 || h == 0 || d == 0 {
		return nil
	}
	same := sc.format == dc.format && sc.typ == dc.typ
	premul := ps.Premultiply && hasAlpha(format) && !sc.integer && !sc.ds
	rgba8Dst := dc.format == RGBA && dc.typ == UNSIGNED_BYTE
	rgb8Dst := dc.format == RGB && dc.typ == UNSIGNED_BYTE
	rgba8Src := (sc.format == RGBA || sc.format == SRGB_ALPHA_EXT) && sc.typ == UNSIGNED_BYTE
	rgb8Src := (sc.format == RGB || sc.format == SRGB_EXT) && sc.typ == UNSIGNED_BYTE
	for zz := 0; zz < d; zz++ {
		for yy := 0; yy < h; yy++ {
			sr := yy
			if ps.FlipY {
				sr = h - 1 - yy
			}
			so := l.Skip + int64(zz)*l.ImageStride + int64(sr)*l.RowStride
			if so < 0 || so+int64(w*sc.size) > int64(len(src)) {
				return InvalidOperation // unreachable after the Size check
			}
			row := src[so : so+int64(w*sc.size)]
			o := m.Offset(x, y+yy, z+zz)
			drow := m.Data[o : o+w*bpp]
			switch {
			case (same || (rgba8Src && rgba8Dst) || (rgb8Src && rgb8Dst)) && !premul:
				copy(drow, row)
			case rgba8Src && rgba8Dst && premul:
				for i := 0; i < 4*w; i += 4 {
					a := uint32(row[i+3])
					drow[i] = byte((uint32(row[i])*a + 127) / 255)
					drow[i+1] = byte((uint32(row[i+1])*a + 127) / 255)
					drow[i+2] = byte((uint32(row[i+2])*a + 127) / 255)
					drow[i+3] = byte(a)
				}
			case rgb8Src && rgba8Dst:
				for i, j := 0, 0; i < 3*w; i, j = i+3, j+4 {
					drow[j], drow[j+1], drow[j+2], drow[j+3] = row[i], row[i+1], row[i+2], 255
				}
			case sc.integer:
				for i := 0; i < w; i++ {
					dc.storeI(drow[i*bpp:], sc.loadI(row[i*sc.size:]))
				}
			default:
				for i := 0; i < w; i++ {
					v := sc.loadF(row[i*sc.size:])
					if premul {
						v[0], v[1], v[2] = v[0]*v[3], v[1]*v[3], v[2]*v[3]
					}
					dc.storeF(drow[i*bpp:], v)
				}
			}
		}
	}
	return nil
}

// UploadImage uploads a DOM image source (canvas, img, video frame,
// ImageBitmap, ImageData) per the WebGL rules: the source is taken with
// its top row first (FlipY: bottom row first), the sub-rectangle starts at
// (SkipPixels, SkipRows) (3D: slices of ImageHeight or h rows stacked
// vertically, starting after SkipImages slices), colour is premultiplied
// by alpha iff ps.Premultiply (straight otherwise), then converted to
// (format, type) and stored. Alignment and RowLength do not apply.
// Errors as Upload; InvalidOperation when the sub-rectangle exceeds the
// source.
func (m *Image) UploadImage(x, y, z, w, h, d int, format, typ uint32, src image.Image, ps *PixelStore) error {
	if err := m.checkRegion(x, y, z, w, h, d); err != nil {
		return err
	}
	if src == nil {
		return InvalidOperation
	}
	if ps == nil {
		ps = &PixelStore{Alignment: 4}
	}
	cc, ok := codecFor(format, typ)
	if !ok {
		return InvalidEnum
	}
	if cc.integer != m.Fmt.c.integer || cc.ds || m.Fmt.c.ds {
		return InvalidOperation
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	ih := h
	if ps.ImageHeight > 0 {
		ih = ps.ImageHeight
	}
	if w == 0 || h == 0 || d == 0 {
		return nil
	}
	if ps.SkipPixels < 0 || ps.SkipRows < 0 || ps.SkipImages < 0 ||
		int64(ps.SkipPixels)+int64(w) > int64(sw) ||
		int64(ps.SkipImages+d-1)*int64(ih)+int64(ps.SkipRows)+int64(h) > int64(sh) {
		return InvalidOperation
	}
	fast := format == RGBA && typ == UNSIGNED_BYTE && m.Fmt.Internal == RGBA8
	tmp := make([]byte, w*cc.size)
	px := make([][4]float32, w)
	bpp := m.Fmt.Bytes
	tight := &PixelStore{Alignment: 1}
	for zz := 0; zz < d; zz++ {
		for yy := 0; yy < h; yy++ {
			r := (ps.SkipImages+zz)*ih + ps.SkipRows + yy // row in the transfer order
			sy := r
			if ps.FlipY {
				sy = sh - 1 - r
			}
			sy += b.Min.Y
			sx0 := b.Min.X + ps.SkipPixels
			if fast {
				o := m.Offset(x, y+yy, z+zz)
				imageRowRGBA8(m.Data[o:o+w*bpp], src, sx0, sy, w, ps.Premultiply)
				continue
			}
			imageRowF(px, src, sx0, sy, w, ps.Premultiply)
			for i := 0; i < w; i++ {
				if cc.integer {
					cc.storeI(tmp[i*cc.size:], [4]int32{int32(px[i][0] * 255), int32(px[i][1] * 255), int32(px[i][2] * 255), int32(px[i][3] * 255)})
				} else {
					cc.storeF(tmp[i*cc.size:], px[i])
				}
			}
			if err := m.Upload(x, y+yy, z+zz, w, 1, 1, format, typ, tmp, tight); err != nil {
				return err
			}
		}
	}
	return nil
}

// imageRowRGBA8 writes w pixels of row sy starting at sx as RGBA8.
func imageRowRGBA8(dst []byte, src image.Image, sx, sy, w int, premul bool) {
	switch s := src.(type) {
	case *image.RGBA:
		o := s.PixOffset(sx, sy)
		row := s.Pix[o : o+4*w]
		if premul {
			copy(dst, row)
			return
		}
		for i := 0; i < 4*w; i += 4 {
			a := uint32(row[i+3])
			switch a {
			case 255:
				copy(dst[i:i+4], row[i:i+4])
			case 0:
				dst[i], dst[i+1], dst[i+2], dst[i+3] = 0, 0, 0, 0
			default:
				dst[i] = byte(min(255, (uint32(row[i])*255+a/2)/a))
				dst[i+1] = byte(min(255, (uint32(row[i+1])*255+a/2)/a))
				dst[i+2] = byte(min(255, (uint32(row[i+2])*255+a/2)/a))
				dst[i+3] = byte(a)
			}
		}
		return
	case *image.NRGBA:
		o := s.PixOffset(sx, sy)
		row := s.Pix[o : o+4*w]
		if !premul {
			copy(dst, row)
			return
		}
		for i := 0; i < 4*w; i += 4 {
			a := uint32(row[i+3])
			dst[i] = byte((uint32(row[i])*a + 127) / 255)
			dst[i+1] = byte((uint32(row[i+1])*a + 127) / 255)
			dst[i+2] = byte((uint32(row[i+2])*a + 127) / 255)
			dst[i+3] = byte(a)
		}
		return
	}
	for i := 0; i < w; i++ {
		c := src.At(sx+i, sy)
		var v [4]uint32
		if premul {
			v[0], v[1], v[2], v[3] = c.RGBA()
		} else {
			v = straight16(c)
		}
		for k := 0; k < 4; k++ {
			dst[4*i+k] = byte((v[k]*255 + 32767) / 65535)
		}
	}
}

// straight16 returns c as straight-alpha 16-bit RGBA. Straight-alpha
// colours (NRGBA, NRGBA64: decoders' PNG output and palette entries) keep
// their colour even at alpha 0; others go through the premultiplied
// RGBA() and are unpremultiplied (exact for opaque types: Gray, YCbCr...).
func straight16(c color.Color) [4]uint32 {
	switch v := c.(type) {
	case color.NRGBA:
		return [4]uint32{uint32(v.R) * 0x101, uint32(v.G) * 0x101, uint32(v.B) * 0x101, uint32(v.A) * 0x101}
	case color.NRGBA64:
		return [4]uint32{uint32(v.R), uint32(v.G), uint32(v.B), uint32(v.A)}
	}
	r, g, b, a := c.RGBA()
	if a > 0 && a < 0xffff {
		un := func(x uint32) uint32 { return min(0xffff, (x*0xffff+a/2)/a) }
		r, g, b = un(r), un(g), un(b)
	}
	return [4]uint32{r, g, b, a}
}

// imageRowF reads w pixels as float RGBA (straight or premultiplied).
func imageRowF(dst [][4]float32, src image.Image, sx, sy, w int, premul bool) {
	switch src.(type) {
	case *image.RGBA, *image.NRGBA:
		var buf [4 * 64]byte
		for i := 0; i < w; i += 64 {
			n := min(64, w-i)
			imageRowRGBA8(buf[:4*n], src, sx+i, sy, n, premul)
			for k := 0; k < n; k++ {
				dst[i+k] = [4]float32{u8f[buf[4*k]], u8f[buf[4*k+1]], u8f[buf[4*k+2]], u8f[buf[4*k+3]]}
			}
		}
		return
	}
	for i := 0; i < w; i++ {
		c := src.At(sx+i, sy)
		var v [4]uint32
		if premul {
			v[0], v[1], v[2], v[3] = c.RGBA() // premultiplied 16-bit
		} else {
			v = straight16(c)
		}
		dst[i] = [4]float32{float32(v[0]) / 65535, float32(v[1]) / 65535, float32(v[2]) / 65535, float32(v[3]) / 65535}
	}
}

// ReadFormat returns the implementation-chosen readPixels pair for a
// colour format (IMPLEMENTATION_COLOR_READ_FORMAT / _TYPE).
func ReadFormat(f *Format) (format, typ uint32) {
	switch {
	case f.IsInteger():
		switch f.Internal {
		case RGB10_A2UI:
			return RGBA_INTEGER, UNSIGNED_INT_2_10_10_10_REV
		}
		if f.Kind == KindUint {
			return f.Layout, f.LayoutType
		}
		return f.Layout, f.LayoutType
	case f.Base == LUMINANCE || f.Base == ALPHA || f.Base == LUMINANCE_ALPHA:
		return RGBA, UNSIGNED_BYTE
	case f.SRGB:
		return RGBA, UNSIGNED_BYTE
	case f.Kind == KindFloat:
		if f.Internal == R11F_G11F_B10F || f.Internal == RGB9_E5 {
			return RGB, FLOAT
		}
		return f.Layout, FLOAT
	case f.IsColor():
		return f.Layout, f.LayoutType
	}
	return RGBA, UNSIGNED_BYTE
}

// CheckRead validates a readPixels (format, type) for a colour attachment
// of format f: RGBA/UNSIGNED_BYTE for normalised formats, RGBA/FLOAT for
// float formats (and in WebGL 1 with float colour buffers),
// RGBA_INTEGER/INT or UNSIGNED_INT for integer formats, RGBA/
// UNSIGNED_INT_2_10_10_10_REV for RGB10_A2, plus ReadFormat(f).
func CheckRead(c Caps, f *Format, format, typ uint32) error {
	if _, ok := codecFor(format, typ); !ok || format == DEPTH_COMPONENT || format == DEPTH_STENCIL || format == STENCIL_INDEX {
		if !knownFormat(format) || !knownType(typ) {
			return InvalidEnum
		}
		return InvalidOperation
	}
	if f == nil || !f.IsColor() {
		return InvalidOperation
	}
	if rf, rt := ReadFormat(f); rf == format && rt == typ {
		return nil
	}
	switch f.Kind {
	case KindInt:
		if format == RGBA_INTEGER && typ == INT {
			return nil
		}
	case KindUint:
		if format == RGBA_INTEGER && typ == UNSIGNED_INT {
			return nil
		}
	case KindFloat:
		if format == RGBA && typ == FLOAT {
			return nil
		}
		if !c.WebGL2 && format == RGBA && typ == UNSIGNED_BYTE {
			return nil
		}
	default:
		if format == RGBA && typ == UNSIGNED_BYTE {
			return nil
		}
		if f.Internal == RGB10_A2 && format == RGBA && typ == UNSIGNED_INT_2_10_10_10_REV {
			return nil
		}
	}
	return InvalidOperation
}

// Read implements readPixels conversion: the rectangle (x, y, w, h) of
// slice z is converted to (format, type) and written into dst laid out per
// ps (PACK_* values; FlipY/Premultiply/ImageHeight/SkipImages ignored).
// Source pixels outside the image leave their destination bytes untouched.
// sRGB values are returned encoded. Errors: InvalidEnum/InvalidOperation
// from ClientLayout, InvalidOperation when dst is too small or the domain
// does not match (integer vs. normalised/float).
func (m *Image) Read(x, y, z, w, h int, format, typ uint32, dst []byte, ps *PixelStore) error {
	if m == nil {
		return InvalidOperation
	}
	if ps == nil {
		ps = &PixelStore{Alignment: 4}
	}
	pk := PixelStore{Alignment: ps.Alignment, RowLength: ps.RowLength, SkipPixels: ps.SkipPixels, SkipRows: ps.SkipRows}
	l, err := ClientLayout(&pk, w, h, 1, format, typ)
	if err != nil {
		return err
	}
	dc, _ := codecFor(format, typ)
	sc := &m.Fmt.c
	if dc.integer != sc.integer {
		return InvalidOperation
	}
	if int64(len(dst)) < l.Size {
		return InvalidOperation
	}
	if z < 0 || z >= m.D || w <= 0 || h <= 0 {
		return nil
	}
	x0, x1 := max(x, 0), min(int64(x)+int64(w), int64(m.W))
	y0, y1 := max(y, 0), min(int64(y)+int64(h), int64(m.H))
	if int64(x0) >= x1 || int64(y0) >= y1 {
		return nil
	}
	bpp := m.Fmt.Bytes
	same := dc.format == sc.format && dc.typ == sc.typ
	n := int(x1) - x0
	for yy := y0; int64(yy) < y1; yy++ {
		do := l.Skip + int64(yy-y)*l.RowStride + int64(x0-x)*int64(dc.size)
		if do < 0 || do+int64(n*dc.size) > int64(len(dst)) {
			return InvalidOperation // unreachable after the Size check
		}
		drow := dst[do : do+int64(n*dc.size)]
		so := m.Offset(x0, yy, z)
		srow := m.Data[so : so+n*bpp]
		switch {
		case same:
			copy(drow, srow)
		case dc.integer:
			for i := 0; i < n; i++ {
				dc.storeI(drow[i*dc.size:], sc.loadI(srow[i*bpp:]))
			}
		default:
			for i := 0; i < n; i++ {
				dc.storeF(drow[i*dc.size:], sc.loadF(srow[i*bpp:]))
			}
		}
	}
	return nil
}

// CopyImage implements copyTexImage2D/copyTexSubImage2D/3D: the source
// rectangle (sx, sy, w, h) of slice sz of src is converted into dst at (dx,
// dy, dz). Source pixels outside src leave their destination untouched, or
// are zeroed when zeroOutside (copyTexImage2D, per WebGL). Colour is
// converted through linear space when either side is sRGB; integer formats
// copy integer values. The destination region must be inside dst
// (InvalidValue).
func CopyImage(dst *Image, dx, dy, dz int, src *Image, sx, sy, sz, w, h int, zeroOutside bool) error {
	if err := dst.checkRegion(dx, dy, dz, w, h, 1); err != nil {
		return err
	}
	if src == nil {
		return InvalidOperation
	}
	if src.Fmt.IsInteger() != dst.Fmt.IsInteger() {
		return InvalidOperation
	}
	if w == 0 || h == 0 || len(dst.Data) == 0 {
		return nil
	}
	sbpp, dbpp := src.Fmt.Bytes, dst.Fmt.Bytes
	var copySrc []byte
	if len(src.Data) > 0 && &src.Data[0] == &dst.Data[0] {
		copySrc = append([]byte(nil), src.Data...)
	} else {
		copySrc = src.Data
	}
	sf, df := src.Fmt, dst.Fmt
	inSlice := sz >= 0 && sz < src.D
	for yy := 0; yy < h; yy++ {
		py := sy + yy
		do := dst.Offset(dx, dy+yy, dz)
		drow := dst.Data[do : do+w*dbpp]
		for xx := 0; xx < w; xx++ {
			px := sx + xx
			d := drow[xx*dbpp : (xx+1)*dbpp]
			if !inSlice || px < 0 || py < 0 || px >= src.W || py >= src.H {
				if zeroOutside {
					clear(d)
				}
				continue
			}
			so := src.Offset(px, py, sz)
			s := copySrc[so : so+sbpp]
			if sf.IsInteger() {
				df.StoreI(d, sf.LoadI(s))
			} else if sf == df {
				copy(d, s)
			} else if sf.SRGB || df.SRGB {
				df.StoreLinear(d, sf.LoadLinear(s))
			} else {
				df.StoreF(d, sf.LoadF(s))
			}
		}
	}
	return nil
}
