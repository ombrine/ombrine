// Package bmp decodes Windows BMP and ICO/CUR images from untrusted input.
//
// BMP: BITMAPCOREHEADER (OS/2 v1), BITMAPINFOHEADER and its V2/V3/V4/V5
// extensions, OS/2 v2 headers (64 bytes, uncompressed/RLE only); 1, 2, 4,
// 8, 16, 24 and 32 bits per pixel (2 as Windows CE, not with OS/2 v1
// headers, as Chromium); BI_RGB, BI_RLE8, BI_RLE4, BI_BITFIELDS and
// BI_ALPHABITFIELDS; bottom-up and top-down row order. Embedded JPEG/PNG
// (BI_JPEG/BI_PNG) is reported as unsupported.
//
// ICO/CUR: picks the largest (then deepest) directory entry and decodes its
// BMP (with AND mask) or PNG payload.
package bmp

import (
	"encoding/binary"
	"image"
	"image/color"
	"math/bits"

	"browser/imagecodec/internal/common"
)

const (
	biRGB            = 0
	biRLE8           = 1
	biRLE4           = 2
	biBitfields      = 3
	biJPEG           = 4
	biPNG            = 5
	biAlphaBitfields = 6
)

type dib struct {
	hdrSize     int
	w, h        int // h is the absolute height of the (XOR) image
	topDown     bool
	bpp         int
	compression int
	clrUsed     int
	masks       [4]uint32 // r, g, b, a
	hasMasks    bool
	ico         bool // a BMP inside an ICO/CUR file
	palette     []color.NRGBA
	pixStart    int // offset of pixel data within data
}

func le16(b []byte) int    { return int(binary.LittleEndian.Uint16(b)) }
func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

// parseDIB parses the DIB header at data[start:]. fileOff is the pixel data
// offset from the file header (-1 for ICO payloads, where pixels follow the
// palette). For ICO payloads the stored height covers XOR + AND masks and is
// halved by the caller.
func parseDIB(data []byte, start int, fileOff int, ico bool, l common.Limits) (*dib, error) {
	if len(data)-start < 4 {
		return nil, common.Errorf(common.ErrTruncated, "bmp: short header")
	}
	d := &dib{hdrSize: int(le32(data[start:])), ico: ico}
	if d.hdrSize != 12 && d.hdrSize != 16 && d.hdrSize != 40 && d.hdrSize != 52 && d.hdrSize != 56 &&
		d.hdrSize != 64 && d.hdrSize != 108 && d.hdrSize != 124 {
		return nil, common.Errorf(common.ErrUnsupported, "bmp: unknown header size %d", d.hdrSize)
	}
	if len(data)-start < d.hdrSize {
		return nil, common.Errorf(common.ErrTruncated, "bmp: short header")
	}
	h := data[start : start+d.hdrSize]
	var rawH int64
	if d.hdrSize == 12 {
		d.w = le16(h[4:])
		if d.w == 0 {
			return nil, common.Errorf(common.ErrFormat, "bmp: zero width")
		}
		if le16(h[8:]) != 1 {
			return nil, common.Errorf(common.ErrFormat, "bmp: planes != 1")
		}
		d.bpp = le16(h[10:])
		rawH = int64(le16(h[6:])) // core header dimensions are unsigned
	} else {
		w := int32(le32(h[4:]))
		rawH = int64(int32(le32(h[8:])))
		if w <= 0 {
			return nil, common.Errorf(common.ErrFormat, "bmp: invalid width %d", w)
		}
		d.w = int(w)
		d.bpp = le16(h[14:])
		if d.hdrSize >= 20 {
			d.compression = int(le32(h[16:]))
		}
		if d.hdrSize >= 36 {
			d.clrUsed = int(le32(h[32:]) & 0x7fffffff)
		}
		if d.hdrSize == 64 || d.hdrSize == 16 {
			// OS/2 v2: compression 3 means Huffman 1D, 4 means RLE24.
			if d.compression == 3 || d.compression == 4 {
				return nil, common.Errorf(common.ErrUnsupported, "bmp: OS/2 compression %d", d.compression)
			}
		}
		if d.hdrSize >= 52 {
			d.masks[0], d.masks[1], d.masks[2] = le32(h[40:]), le32(h[44:]), le32(h[48:])
			if d.hdrSize >= 56 {
				d.masks[3] = le32(h[52:])
			}
			if d.hdrSize == 64 {
				d.masks = [4]uint32{}
			}
		}
	}
	if rawH < 0 {
		if d.hdrSize == 12 || ico {
			return nil, common.Errorf(common.ErrFormat, "bmp: negative height")
		}
		d.topDown = true
		rawH = -rawH
	}
	if rawH == 0 || rawH > 1<<31 {
		return nil, common.Errorf(common.ErrFormat, "bmp: invalid height")
	}
	if ico {
		rawH /= 2
		if rawH == 0 {
			return nil, common.Errorf(common.ErrFormat, "bmp: invalid icon height")
		}
	}
	d.h = int(rawH)
	if int64(d.h) != rawH {
		return nil, common.Errorf(common.ErrLimit, "bmp: height too large")
	}
	switch d.compression {
	case biRGB:
		if d.bpp != 1 && (d.bpp != 2 || d.hdrSize == 12) && d.bpp != 4 && d.bpp != 8 && d.bpp != 16 && d.bpp != 24 && d.bpp != 32 {
			return nil, common.Errorf(common.ErrFormat, "bmp: invalid bit depth %d", d.bpp)
		}
	case biRLE8:
		if d.bpp != 8 {
			return nil, common.Errorf(common.ErrFormat, "bmp: RLE8 with %d bpp", d.bpp)
		}
	case biRLE4:
		if d.bpp != 4 {
			return nil, common.Errorf(common.ErrFormat, "bmp: RLE4 with %d bpp", d.bpp)
		}
	case biBitfields, biAlphaBitfields:
		if d.bpp != 16 && d.bpp != 32 {
			return nil, common.Errorf(common.ErrFormat, "bmp: bitfields with %d bpp", d.bpp)
		}
	case biJPEG, biPNG:
		return nil, common.Errorf(common.ErrUnsupported, "bmp: embedded JPEG/PNG")
	default:
		return nil, common.Errorf(common.ErrUnsupported, "bmp: compression %d", d.compression)
	}
	if (d.compression == biRLE8 || d.compression == biRLE4) && d.topDown {
		return nil, common.Errorf(common.ErrFormat, "bmp: top-down RLE")
	}
	if err := common.CheckDims(d.w, d.h, l); err != nil {
		return nil, err
	}
	p := start + d.hdrSize
	// Bitfield masks following a 40-byte header.
	if d.hdrSize == 40 && (d.compression == biBitfields || d.compression == biAlphaBitfields) {
		n := 12
		if d.compression == biAlphaBitfields {
			n = 16
		}
		if len(data)-p < n {
			return nil, common.Errorf(common.ErrTruncated, "bmp: short bitfield masks")
		}
		d.masks[0], d.masks[1], d.masks[2] = le32(data[p:]), le32(data[p+4:]), le32(data[p+8:])
		if n == 16 {
			d.masks[3] = le32(data[p+12:])
		}
		p += n
	}
	if d.compression == biBitfields || d.compression == biAlphaBitfields {
		d.hasMasks = true
	} else if d.bpp == 16 || d.bpp == 32 {
		d.hasMasks = false
	}
	// Palette.
	if d.bpp <= 8 {
		n := d.clrUsed
		max := 1 << uint(d.bpp)
		if n == 0 || n > max {
			n = max
		}
		es := 4
		if d.hdrSize == 12 {
			es = 3
		}
		avail := (len(data) - p) / es
		if fileOff > p {
			// The palette cannot extend into the pixel data.
			if a := (fileOff - p) / es; a < avail {
				avail = a
			}
		}
		if n > avail {
			n = avail
		}
		if n < 0 {
			n = 0
		}
		d.palette = make([]color.NRGBA, n)
		for i := range d.palette {
			e := data[p+i*es:]
			d.palette[i] = color.NRGBA{e[2], e[1], e[0], 255}
		}
		p += n * es
	}
	d.pixStart = p
	if fileOff >= 0 {
		switch {
		case fileOff >= start+d.hdrSize && fileOff <= len(data):
			d.pixStart = fileOff
		case fileOff > len(data):
			d.pixStart = len(data)
		}
	}
	return d, nil
}

func (d *dib) rowBytes() int {
	return int((int64(d.w)*int64(d.bpp) + 31) / 32 * 4)
}

func (d *dib) hasAlphaOutput() bool {
	if d.hasMasks {
		return d.masks[3] != 0
	}
	return d.bpp == 32 && d.rgbAlphaMask() != 0
}

// rgbAlphaMask returns the alpha mask of a 32-bit BI_RGB image, as
// Chromium: the 4th byte for BMPs in icons, the header's alpha mask for
// V4/V5 headers, and none for shorter headers, whose unused 4th byte is
// often garbage ("fake alpha").
func (d *dib) rgbAlphaMask() uint32 {
	switch {
	case d.ico:
		return 0xff000000
	case d.hdrSize >= 108:
		return d.masks[3]
	}
	return 0
}

// decode decodes the pixel data. It returns the image, whether it was
// complete, and an error.
func (d *dib) decode(data []byte) (image.Image, error) {
	if d.compression == biRLE8 || d.compression == biRLE4 {
		return d.decodeRLE(data)
	}
	if d.pixStart >= len(data) {
		return nil, common.Errorf(common.ErrTruncated, "bmp: no pixel data")
	}
	rb := d.rowBytes()
	pix := data[d.pixStart:]
	rect := image.Rect(0, 0, d.w, d.h)
	rowsAvail := len(pix) / rb
	var retErr error
	if rowsAvail < d.h {
		retErr = common.Errorf(common.ErrTruncated, "bmp: %d of %d rows", rowsAvail, d.h)
		if rowsAvail == 0 {
			return nil, retErr
		}
	} else {
		rowsAvail = d.h
	}
	dstY := func(r int) int {
		if d.topDown {
			return r
		}
		return d.h - 1 - r
	}
	switch d.bpp {
	case 1, 2, 4, 8:
		pal := make(color.Palette, len(d.palette))
		for i, c := range d.palette {
			pal[i] = c
		}
		m := image.NewPaletted(rect, pal)
		maxIdx := 0
		mask := byte(1<<uint(d.bpp) - 1)
		for r := 0; r < rowsAvail; r++ {
			src := pix[r*rb : r*rb+rb]
			y := dstY(r)
			dst := m.Pix[y*m.Stride : y*m.Stride+d.w]
			for x := 0; x < d.w; x++ {
				bit := x * d.bpp
				v := (src[bit>>3] >> uint(8-d.bpp-bit&7)) & mask
				if int(v) > maxIdx {
					maxIdx = int(v)
				}
				dst[x] = v
			}
		}
		// Out-of-range indices map to opaque black.
		for len(m.Palette) <= maxIdx {
			m.Palette = append(m.Palette, color.NRGBA{0, 0, 0, 255})
		}
		if !d.topDown && rowsAvail < d.h {
			// Undecoded rows of a partial bottom-up image: make them
			// transparent by switching to NRGBA.
			return partialToNRGBA(m, d.h-rowsAvail), retErr
		}
		return m, retErr
	case 24:
		m := image.NewRGBA(rect)
		for r := 0; r < rowsAvail; r++ {
			src := pix[r*rb : r*rb+3*d.w]
			y := dstY(r)
			dst := m.Pix[y*m.Stride : y*m.Stride+4*d.w]
			for x := 0; x < d.w; x++ {
				s := src[3*x : 3*x+3 : 3*x+3]
				q := dst[4*x : 4*x+4 : 4*x+4]
				q[0], q[1], q[2], q[3] = s[2], s[1], s[0], 255
			}
		}
		return m, retErr
	case 16, 32:
		masks := d.masks
		if !d.hasMasks {
			if d.bpp == 16 {
				masks = [4]uint32{0x7c00, 0x03e0, 0x001f, 0}
			} else {
				masks = [4]uint32{0xff0000, 0x00ff00, 0x0000ff, d.rgbAlphaMask()}
			}
		}
		var ch [4]channel
		for i := range ch {
			ch[i] = newChannel(masks[i])
		}
		alpha := masks[3] != 0
		m := image.NewNRGBA(rect)
		anyAlpha := false
		bpp := d.bpp / 8
		for r := 0; r < rowsAvail; r++ {
			src := pix[r*rb : r*rb+bpp*d.w]
			y := dstY(r)
			dst := m.Pix[y*m.Stride : y*m.Stride+4*d.w]
			for x := 0; x < d.w; x++ {
				var v uint32
				if bpp == 2 {
					v = uint32(src[2*x]) | uint32(src[2*x+1])<<8
				} else {
					v = le32(src[4*x:])
				}
				q := dst[4*x : 4*x+4 : 4*x+4]
				q[0], q[1], q[2] = ch[0].get(v), ch[1].get(v), ch[2].get(v)
				q[3] = 255
				if alpha {
					q[3] = ch[3].get(v)
					if q[3] != 0 {
						anyAlpha = true
					}
				}
			}
		}
		if alpha && !anyAlpha && retErr == nil {
			// All-zero alpha channel: treat as opaque (as browsers do).
			for i := 3; i < len(m.Pix); i += 4 {
				m.Pix[i] = 255
			}
			alpha = false
		}
		if !alpha {
			// Undecoded rows stay transparent in partial images.
			return nrgbaToRGBAOpaque(m, d, rowsAvail), retErr
		}
		return m, retErr
	}
	return nil, common.Errorf(common.ErrFormat, "bmp: unsupported depth %d", d.bpp)
}

// nrgbaToRGBAOpaque reinterprets an opaque NRGBA as RGBA (same bytes for
// opaque pixels; undecoded rows are zero = transparent in both).
func nrgbaToRGBAOpaque(m *image.NRGBA, d *dib, rows int) image.Image {
	if rows < d.h {
		// Rows not decoded have alpha 0; keep NRGBA semantics identical.
		return m
	}
	return &image.RGBA{Pix: m.Pix, Stride: m.Stride, Rect: m.Rect}
}

func partialToNRGBA(m *image.Paletted, missingTop int) *image.NRGBA {
	n := image.NewNRGBA(m.Rect)
	for y := missingTop; y < m.Rect.Dy(); y++ {
		for x := 0; x < m.Rect.Dx(); x++ {
			c := m.Palette[m.Pix[y*m.Stride+x]].(color.NRGBA)
			i := n.PixOffset(x, y)
			n.Pix[i], n.Pix[i+1], n.Pix[i+2], n.Pix[i+3] = c.R, c.G, c.B, c.A
		}
	}
	return n
}

// channel extracts and scales a bitfield to 8 bits.
type channel struct {
	mask  uint32
	shift uint
	bits  uint
}

func newChannel(mask uint32) channel {
	if mask == 0 {
		return channel{}
	}
	shift := uint(bits.TrailingZeros32(mask))
	n := uint(bits.Len32(mask >> shift)) // width up to the highest set bit
	return channel{mask: mask, shift: shift, bits: n}
}

func (c channel) get(v uint32) uint8 {
	if c.bits == 0 {
		return 0
	}
	x := (v & c.mask) >> c.shift
	switch {
	case c.bits == 8:
		return uint8(x)
	case c.bits > 8:
		return uint8(x >> (c.bits - 8))
	}
	// Scale up: replicate bits (x * 255 / (2^n - 1)).
	max := uint32(1)<<c.bits - 1
	return uint8((x*255 + max/2) / max)
}

// decodeRLE decodes BI_RLE8 / BI_RLE4 data. Pixels never written (skipped
// by deltas or end-of-line codes, or missing due to truncation) are
// transparent, so the result is an NRGBA.
func (d *dib) decodeRLE(data []byte) (image.Image, error) {
	if d.pixStart >= len(data) {
		return nil, common.Errorf(common.ErrTruncated, "bmp: no pixel data")
	}
	src := data[d.pixStart:]
	m := image.NewNRGBA(image.Rect(0, 0, d.w, d.h))
	pal := d.palette
	put := func(x, row int, idx byte) {
		if x < 0 || x >= d.w || row < 0 || row >= d.h {
			return
		}
		c := color.NRGBA{0, 0, 0, 255}
		if int(idx) < len(pal) {
			c = pal[idx]
		}
		y := d.h - 1 - row
		i := y*m.Stride + 4*x
		m.Pix[i], m.Pix[i+1], m.Pix[i+2], m.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	x, row := 0, 0
	p := 0
	rle4 := d.compression == biRLE4
	for {
		if row >= d.h {
			return m, nil
		}
		if len(src)-p < 2 {
			return m, common.Errorf(common.ErrTruncated, "bmp: RLE data truncated")
		}
		n, v := int(src[p]), src[p+1]
		p += 2
		if n > 0 {
			// Encoded run. Clamp to the row: browsers ignore overflow.
			for i := 0; i < n && x < d.w; i++ {
				idx := v
				if rle4 {
					if i&1 == 0 {
						idx = v >> 4
					} else {
						idx = v & 0x0f
					}
				}
				put(x, row, idx)
				x++
			}
			continue
		}
		switch v {
		case 0: // end of line
			x = 0
			row++
		case 1: // end of bitmap
			return m, nil
		case 2: // delta
			if len(src)-p < 2 {
				return m, common.Errorf(common.ErrTruncated, "bmp: RLE data truncated")
			}
			x += int(src[p])
			row += int(src[p+1])
			p += 2
		default: // absolute mode: v pixels follow
			cnt := int(v)
			nbytes := cnt
			if rle4 {
				nbytes = (cnt + 1) / 2
			}
			pad := nbytes & 1
			if len(src)-p < nbytes {
				// Draw what is there, then report truncation.
				nbytes = len(src) - p
				cnt = nbytes
				if rle4 {
					cnt = 2 * nbytes
				}
				pad = 0
				for i := 0; i < cnt; i++ {
					// For RLE4 i counts pixels, two per byte: only
					// src[p+i/2] is in range (cnt = 2*nbytes).
					var idx byte
					if rle4 {
						idx = src[p+i/2]
						if i&1 == 0 {
							idx >>= 4
						} else {
							idx &= 0x0f
						}
					} else {
						idx = src[p+i]
					}
					put(x, row, idx)
					x++
				}
				return m, common.Errorf(common.ErrTruncated, "bmp: RLE data truncated")
			}
			for i := 0; i < cnt; i++ {
				var idx byte
				if rle4 {
					idx = src[p+i/2]
					if i&1 == 0 {
						idx >>= 4
					} else {
						idx &= 0x0f
					}
				} else {
					idx = src[p+i]
				}
				put(x, row, idx)
				x++
			}
			p += nbytes + pad
		}
	}
}

// DecodeConfig parses the BMP headers.
func DecodeConfig(data []byte, o common.Options) (image.Config, error) {
	o = o.Norm()
	d, err := parseFile(data, o.Limits)
	if err != nil {
		return image.Config{}, err
	}
	return image.Config{ColorModel: d.model(), Width: d.w, Height: d.h}, nil
}

func (d *dib) model() color.Model {
	switch {
	case d.compression == biRLE8 || d.compression == biRLE4:
		return color.NRGBAModel
	case d.bpp <= 8:
		pal := make(color.Palette, len(d.palette))
		for i, c := range d.palette {
			pal[i] = c
		}
		return pal
	case d.bpp == 24:
		return color.RGBAModel
	case d.hasAlphaOutput():
		return color.NRGBAModel
	}
	return color.RGBAModel
}

func parseFile(data []byte, l common.Limits) (*dib, error) {
	if len(data) < 2 || data[0] != 'B' || data[1] != 'M' {
		if len(data) < 2 && (len(data) == 0 || data[0] == 'B') {
			return nil, common.Errorf(common.ErrTruncated, "bmp: short file")
		}
		return nil, common.Errorf(common.ErrFormat, "bmp: bad signature")
	}
	if len(data) < 14 {
		return nil, common.Errorf(common.ErrTruncated, "bmp: short file header")
	}
	off := int64(le32(data[10:]))
	if off > int64(len(data))+1<<30 {
		off = int64(len(data)) + 1
	}
	return parseDIB(data, 14, int(off), false, l)
}

// Decode decodes a BMP file.
func Decode(data []byte, o common.Options) (image.Image, error) {
	o = o.Norm()
	d, err := parseFile(data, o.Limits)
	if err != nil {
		return nil, err
	}
	return d.decode(data)
}

// DecodeAll returns the BMP as a single frame.
func DecodeAll(data []byte, o common.Options) (*common.Animation, error) {
	m, err := Decode(data, o)
	if m == nil {
		return nil, err
	}
	return common.SingleFrame(m), err
}
