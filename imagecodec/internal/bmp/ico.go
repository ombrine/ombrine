package bmp

import (
	"errors"
	"image"
	"image/color"
	"sort"

	"browser/imagecodec/internal/common"
	"browser/imagecodec/internal/png"
)

type icoEntry struct {
	w, h    int // from the directory (0 means 256)
	bpp     int
	payload []byte
	trunc   bool
}

const maxICOAttempts = 16

// parseICO reads the ICONDIR and returns entries sorted best-first
// (largest area, then highest bit depth, then larger payload).
func parseICO(data []byte) ([]icoEntry, error) {
	if len(data) < 6 {
		return nil, common.Errorf(common.ErrTruncated, "ico: short header")
	}
	if le16(data) != 0 || (le16(data[2:]) != 1 && le16(data[2:]) != 2) {
		return nil, common.Errorf(common.ErrFormat, "ico: bad header")
	}
	cur := le16(data[2:]) == 2
	n := le16(data[4:])
	if n == 0 {
		return nil, common.Errorf(common.ErrFormat, "ico: no images")
	}
	if avail := (len(data) - 6) / 16; n > avail {
		if avail == 0 {
			return nil, common.Errorf(common.ErrTruncated, "ico: truncated directory")
		}
		n = avail
	}
	var es []icoEntry
	for i := 0; i < n; i++ {
		e := data[6+16*i : 6+16*i+16]
		w, h := int(e[0]), int(e[1])
		if w == 0 {
			w = 256
		}
		if h == 0 {
			h = 256
		}
		bpp := le16(e[6:])
		if cur {
			bpp = 0 // hotspot Y for cursors
		}
		size := int64(le32(e[8:]))
		off := int64(le32(e[12:]))
		if size == 0 {
			continue
		}
		if off >= int64(len(data)) {
			// Payload not (yet) available.
			es = append(es, icoEntry{w: w, h: h, bpp: bpp, trunc: true})
			continue
		}
		end := off + size
		trunc := false
		if end > int64(len(data)) {
			end = int64(len(data))
			trunc = true
		}
		es = append(es, icoEntry{w: w, h: h, bpp: bpp, payload: data[off:end], trunc: trunc})
	}
	if len(es) == 0 {
		return nil, common.Errorf(common.ErrFormat, "ico: no usable entries")
	}
	sort.SliceStable(es, func(i, j int) bool {
		a, b := es[i], es[j]
		if a.w*a.h != b.w*b.h {
			return a.w*a.h > b.w*b.h
		}
		if a.bpp != b.bpp {
			return a.bpp > b.bpp
		}
		return len(a.payload) > len(b.payload)
	})
	return es, nil
}

func isPNG(b []byte) bool { return len(b) >= 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n" }

// pngHasIDAT reports whether a complete PNG payload contains an IDAT chunk
// before IEND (walking chunk headers only, without decompression).
func pngHasIDAT(b []byte) bool {
	if !isPNG(b) {
		return false
	}
	pos := 8
	for pos+12 <= len(b) {
		n := uint32(b[pos])<<24 | uint32(b[pos+1])<<16 | uint32(b[pos+2])<<8 | uint32(b[pos+3])
		typ := string(b[pos+4 : pos+8])
		if typ == "IDAT" {
			return true
		}
		if typ == "IEND" {
			return false
		}
		if uint64(n) > uint64(len(b)-(pos+12)) {
			return false
		}
		pos += 12 + int(n)
	}
	return false
}

// DecodeICOConfig returns the configuration of the entry DecodeICO picks.
// For streaming callers (DecodeConfigOptions), a truncated preferred entry
// returns ErrTruncated so more bytes are read before deciding.
func DecodeICOConfig(data []byte, o common.Options) (image.Config, error) {
	return decodeICOConfig(data, o, false)
}

// DecodeICOConfigComplete is DecodeICOConfig for a complete buffer (EOF or
// in-memory DecodeInfo): when no more bytes will arrive, a preferred entry
// with oversized dwBytesInRes falls back to a complete entry if one exists,
// or is tolerated if its header and image data (IDAT / DIB pixels) are present.
func DecodeICOConfigComplete(data []byte, o common.Options) (image.Config, error) {
	return decodeICOConfig(data, o, true)
}

func decodeICOConfig(data []byte, o common.Options, complete bool) (image.Config, error) {
	o = o.Norm()
	es, err := parseICO(data)
	if err != nil {
		return image.Config{}, err
	}
	var partial image.Config
	havePartial := false
	var last error
	for i, e := range es {
		if i >= maxICOAttempts {
			break
		}
		var c image.Config
		var err error
		if isPNG(e.payload) {
			c, err = png.DecodeConfig(e.payload, o)
			if err == nil && !pngHasIDAT(e.payload) {
				if e.trunc {
					err = common.Errorf(common.ErrTruncated, "ico: entry truncated")
				} else {
					err = common.Errorf(common.ErrFormat, "ico: png entry has no IDAT")
				}
			} else if err == nil && e.trunc && !complete {
				err = common.Errorf(common.ErrTruncated, "ico: entry truncated")
			}
		} else if len(e.payload) < 8 && e.trunc {
			err = common.Errorf(common.ErrTruncated, "ico: entry data not available")
		} else {
			var d *dib
			d, err = parseDIB(e.payload, 0, -1, true, o.Limits)
			if err == nil && d.pixStart >= len(e.payload) {
				if e.trunc {
					err = common.Errorf(common.ErrTruncated, "ico: entry truncated")
				} else {
					err = common.Errorf(common.ErrFormat, "ico: bmp entry has no pixel data")
				}
			} else if err == nil && e.trunc && !complete {
				err = common.Errorf(common.ErrTruncated, "ico: entry truncated")
			}
			if err == nil {
				c = image.Config{ColorModel: color.NRGBAModel, Width: d.w, Height: d.h}
			}
		}
		if err == nil {
			if e.trunc {
				if !havePartial {
					partial, havePartial = c, true
				}
				continue
			}
			return c, nil
		}
		if errors.Is(err, common.ErrTruncated) || errors.Is(err, common.ErrLimit) {
			if complete && errors.Is(err, common.ErrTruncated) {
				last = err
				continue
			}
			if havePartial {
				return partial, nil
			}
			// Need more data for the preferred entry (the caller may
			// retry with more input), or the preferred entry is too big.
			return image.Config{}, err
		}
		last = err
	}
	if havePartial {
		return partial, nil
	}
	return image.Config{}, last
}

// ICOConfigs returns the header configurations of all candidate entries up to
// maxICOAttempts so DecodeInfo can estimate the worst-case working memory if
// DecodeICO falls back past a corrupt entry.
func ICOConfigs(data []byte, o common.Options) []image.Config {
	o = o.Norm()
	es, err := parseICO(data)
	if err != nil {
		return nil
	}
	var out []image.Config
	for i, e := range es {
		if i >= maxICOAttempts {
			break
		}
		if isPNG(e.payload) {
			if c, err := png.DecodeConfig(e.payload, o); err == nil {
				out = append(out, c)
			}
		} else if d, err := parseDIB(e.payload, 0, -1, true, o.Limits); err == nil {
			out = append(out, image.Config{ColorModel: color.NRGBAModel, Width: d.w, Height: d.h})
		}
	}
	return out
}

// DecodeICO decodes the best entry of an ICO/CUR file, falling back to the
// next candidates if it fails.
func DecodeICO(data []byte, o common.Options) (image.Image, error) {
	o = o.Norm()
	es, err := parseICO(data)
	if err != nil {
		return nil, err
	}
	var partial image.Image
	var partialErr error
	var last error
	// Entries may alias the same payload, and every failed attempt can
	// allocate and fill a whole canvas before reporting an error (e.g. a
	// truncated bitmap). Bound the pixels spent on fallbacks by MaxPixels
	// in total, so that a directory of N entries is not an N-fold
	// multiplier on the per-image limit.
	spent := int64(0)
	for i, e := range es {
		if i >= maxICOAttempts || spent >= o.Limits.MaxPixels {
			break
		}
		var m image.Image
		var err error
		if len(e.payload) == 0 {
			last = common.Errorf(common.ErrTruncated, "ico: entry data not available")
			continue
		}
		if isPNG(e.payload) {
			m, err = png.Decode(e.payload, o)
		} else {
			m, err = decodeIconBMP(e.payload, o)
		}
		if err == nil && e.trunc {
			err = common.Errorf(common.ErrTruncated, "ico: entry truncated")
		}
		if err == nil {
			return m, nil
		}
		if m != nil {
			b := m.Bounds()
			spent += int64(b.Dx()) * int64(b.Dy())
			if partial == nil {
				partial, partialErr = m, err
			}
		}
		last = err
	}
	if partial != nil {
		return partial, partialErr
	}
	return nil, last
}

// DecodeICOAll returns the best entry as a single frame.
func DecodeICOAll(data []byte, o common.Options) (*common.Animation, error) {
	m, err := DecodeICO(data, o)
	if m == nil {
		return nil, err
	}
	return common.SingleFrame(m), err
}

// decodeIconBMP decodes a headerless DIB with an AND mask.
func decodeIconBMP(b []byte, o common.Options) (image.Image, error) {
	d, err := parseDIB(b, 0, -1, true, o.Limits)
	if err != nil {
		return nil, err
	}
	m, err := d.decode(b)
	if m == nil {
		return nil, err
	}
	out := toNRGBA(m)
	// Determine whether the XOR image carries real alpha.
	useAlpha := false
	if d.bpp == 32 {
		for i := 3; i < len(out.Pix); i += 4 {
			if out.Pix[i] != 0 && out.Pix[i] != 255 {
				useAlpha = true
				break
			}
		}
		if !useAlpha {
			// Alpha either all 0 (ignored -> opaque) or all 255; check
			// raw data for any zero alpha with nonzero elsewhere.
			useAlpha = hasRealAlpha32(b, d)
		}
	}
	if d.compression == biRLE4 || d.compression == biRLE8 {
		return out, err
	}
	if !useAlpha {
		for i := 3; i < len(out.Pix); i += 4 {
			out.Pix[i] = 255
		}
		// Apply the AND mask (1 = transparent), bottom-up rows.
		maskStart := int64(d.pixStart) + int64(d.rowBytes())*int64(d.h)
		mrb := int64((d.w + 31) / 32 * 4)
		for r := 0; r < d.h; r++ {
			o := maskStart + int64(r)*mrb
			if o+mrb > int64(len(b)) {
				break // missing mask rows: opaque
			}
			row := b[o : o+mrb]
			y := d.h - 1 - r
			for x := 0; x < d.w; x++ {
				if row[x>>3]&(0x80>>uint(x&7)) != 0 {
					out.Pix[y*out.Stride+4*x+3] = 0
				}
			}
		}
	}
	return out, err
}

// hasRealAlpha32 reports whether a 32-bit icon's alpha bytes are not all
// zero (all-zero alpha means "use the AND mask").
func hasRealAlpha32(b []byte, d *dib) bool {
	rb := d.rowBytes()
	for r := 0; r < d.h; r++ {
		o := d.pixStart + r*rb
		if o+4*d.w > len(b) {
			break
		}
		for x := 0; x < d.w; x++ {
			if b[o+4*x+3] != 0 {
				return true
			}
		}
	}
	return false
}

func toNRGBA(m image.Image) *image.NRGBA {
	if n, ok := m.(*image.NRGBA); ok {
		return n
	}
	b := m.Bounds()
	n := image.NewNRGBA(b)
	switch s := m.(type) {
	case *image.RGBA: // opaque
		copy(n.Pix, s.Pix)
		return n
	case *image.Paletted:
		for i, v := range s.Pix {
			c := color.NRGBA{0, 0, 0, 255}
			if int(v) < len(s.Palette) {
				c = color.NRGBAModel.Convert(s.Palette[v]).(color.NRGBA)
			}
			n.Pix[4*i], n.Pix[4*i+1], n.Pix[4*i+2], n.Pix[4*i+3] = c.R, c.G, c.B, c.A
		}
		return n
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(m.At(x, y)).(color.NRGBA)
			i := n.PixOffset(x, y)
			n.Pix[i], n.Pix[i+1], n.Pix[i+2], n.Pix[i+3] = c.R, c.G, c.B, c.A
		}
	}
	return n
}
