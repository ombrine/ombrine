// Package png is a from-scratch PNG/APNG decoder for untrusted input.
//
// Supported: all color types and bit depths, PLTE + tRNS, Adam7 interlace,
// all filter types, CRC checking (critical chunks always; ancillary chunks
// skipped on mismatch unless Options.StrictCRC), APNG (acTL/fcTL/fdAT)
// animation composed by DecodeAll, eXIf orientation. gAMA, sRGB, iCCP,
// cHRM and text chunks are parsed for well-formedness only and ignored.
//
// Decompression uses imagecodec/internal/inflate with the output capped at
// the exact size the image header implies.
package png

import (
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"time"

	"browser/imagecodec/internal/common"
)

const signature = "\x89PNG\r\n\x1a\n"

// Color types.
const (
	ctGray      = 0
	ctRGB       = 2
	ctPalette   = 3
	ctGrayAlpha = 4
	ctRGBA      = 6
)

// header is the parsed IHDR.
type header struct {
	w, h      int
	depth     int
	ct        int
	interlace bool
}

func (h *header) channels() int {
	switch h.ct {
	case ctRGB:
		return 3
	case ctGrayAlpha:
		return 2
	case ctRGBA:
		return 4
	}
	return 1
}

func (h *header) bitsPerPixel() int { return h.depth * h.channels() }

// frameCtl is a parsed fcTL chunk with its compressed data.
type frameCtl struct {
	w, h, x, y int
	delayNum   int
	delayDen   int
	dispose    int // 0 none, 1 background, 2 previous
	blend      int // 0 source, 1 over
	data       []byte
	isIDAT     bool // frame data comes from IDAT (default image is frame 0)
	truncated  bool // input ended inside this frame's data
}

// file is the result of scanning the chunk stream.
type file struct {
	hdr        header
	hasHdr     bool
	palette    [][3]uint8
	hasPLTE    bool
	trns       []byte
	hasTRNS    bool
	idat       []byte
	idatDone   bool // IDAT sequence finished (a non-IDAT chunk followed)
	idatTrunc  bool // input ended inside the IDAT sequence
	sawIDAT    bool
	sawIEND    bool
	exif       []byte
	numFrames  int
	numPlays   int
	hasACTL    bool
	frames     []*frameCtl
	truncated  bool  // input ended before IEND
	err        error // non-truncation error encountered while scanning
	stopAtIDAT bool
}

func u32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }

func isCritical(typ []byte) bool { return typ[0]&0x20 == 0 }

func validType(typ []byte) bool {
	for _, c := range typ {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}

// scan walks the chunk stream. It never allocates more than the size of the
// input (IDAT/fdAT payloads are concatenated). It stops at IEND, at the
// end of input, or on a hard error.
func scan(data []byte, o *common.Options, stopAtIDAT bool) *file {
	maxFrames := 0
	if !stopAtIDAT {
		maxFrames = o.Limits.MaxFrames + 1
	}
	return scanFrames(data, o, stopAtIDAT, maxFrames)
}

func scanFrames(data []byte, o *common.Options, stopAtIDAT bool, maxFrames int) *file {
	f := &file{stopAtIDAT: stopAtIDAT, numPlays: 0}
	if len(data) < len(signature) {
		if string(data) == signature[:len(data)] {
			f.truncated = true
		} else {
			f.err = common.Errorf(common.ErrFormat, "png: bad signature")
		}
		return f
	}
	if string(data[:8]) != signature {
		f.err = common.Errorf(common.ErrFormat, "png: bad signature")
		return f
	}
	p := 8
	var cur *frameCtl // frame currently receiving fdAT data
	lastWasIDAT := false
	seq := -1
	for {
		if len(data)-p < 8 {
			f.truncated = true
			if lastWasIDAT {
				f.idatTrunc = true
			}
			if cur != nil {
				cur.truncated = true
			}
			return f
		}
		length := u32(data[p:])
		typ := data[p+4 : p+8]
		if length > 0x7fffffff {
			f.err = common.Errorf(common.ErrFormat, "png: chunk length %d too large", length)
			return f
		}
		if !validType(typ) {
			f.err = common.Errorf(common.ErrFormat, "png: invalid chunk type %q", typ)
			return f
		}
		n := int(length)
		body := data[p+8:]
		chunkTrunc := false
		if n > len(body) {
			chunkTrunc = true
		} else {
			body = body[:n]
		}
		crcOK := true
		if !chunkTrunc {
			if len(data)-(p+8+n) < 4 {
				chunkTrunc = true
			} else {
				want := u32(data[p+8+n:])
				got := crc32.Update(crc32.ChecksumIEEE(typ), crc32.IEEETable, body)
				crcOK = want == got
			}
		}
		t := string(typ)
		if !f.hasHdr && t != "IHDR" {
			f.err = common.Errorf(common.ErrFormat, "png: first chunk is %q, not IHDR", t)
			return f
		}
		if chunkTrunc {
			// Only image data is useful when partial; everything else
			// (including a partial IHDR) means we stop here.
			f.truncated = true
			switch {
			case t == "IDAT" && f.hasHdr && (!f.sawIDAT || lastWasIDAT):
				f.sawIDAT = true
				f.idat = append(f.idat, body...)
				f.idatTrunc = true
				if len(f.frames) > 0 && f.frames[len(f.frames)-1].isIDAT {
					fr := f.frames[len(f.frames)-1]
					fr.data = f.idat
					fr.truncated = true
				}
			case t == "fdAT" && cur != nil && len(body) > 4:
				cur.data = append(cur.data, body[4:]...)
				cur.truncated = true
			default:
				if lastWasIDAT {
					f.idatTrunc = true
				}
				if cur != nil {
					cur.truncated = true
				}
			}
			return f
		}
		p += 12 + n
		if !crcOK {
			if isCritical(typ) || o.StrictCRC {
				f.err = common.Errorf(common.ErrFormat, "png: CRC mismatch in %s chunk", t)
				return f
			}
			lastWasIDAT = false
			continue // lenient: skip damaged ancillary chunk
		}
		if t != "IDAT" && lastWasIDAT {
			f.idatDone = true
		}
		wasIDAT := lastWasIDAT
		lastWasIDAT = false
		switch t {
		case "IHDR":
			if f.hasHdr {
				f.err = common.Errorf(common.ErrFormat, "png: duplicate IHDR")
				return f
			}
			if err := f.parseIHDR(body, o); err != nil {
				f.err = err
				return f
			}
		case "PLTE":
			if f.sawIDAT || f.hasPLTE {
				continue // misplaced or duplicate; ignore
			}
			if n%3 != 0 || n == 0 || n > 3*256 {
				if f.hdr.ct == ctPalette {
					f.err = common.Errorf(common.ErrFormat, "png: bad PLTE length %d", n)
					return f
				}
				continue
			}
			if f.hdr.ct == ctGray || f.hdr.ct == ctGrayAlpha {
				continue
			}
			f.hasPLTE = true
			f.palette = make([][3]uint8, n/3)
			for i := range f.palette {
				f.palette[i] = [3]uint8{body[3*i], body[3*i+1], body[3*i+2]}
			}
		case "tRNS":
			if f.sawIDAT || f.hasTRNS {
				continue
			}
			switch f.hdr.ct {
			case ctPalette:
				if !f.hasPLTE {
					continue
				}
				if n > len(f.palette) {
					n = len(f.palette)
				}
			case ctGray:
				if n != 2 {
					continue
				}
			case ctRGB:
				if n != 6 {
					continue
				}
			default:
				continue
			}
			f.hasTRNS = true
			f.trns = append([]byte(nil), body[:n]...)
		case "IDAT":
			if f.sawIDAT && !wasIDAT {
				continue // non-consecutive IDAT; ignore extra data
			}
			if f.hdr.ct == ctPalette && !f.hasPLTE {
				f.err = common.Errorf(common.ErrFormat, "png: missing PLTE")
				return f
			}
			f.sawIDAT = true
			lastWasIDAT = true
			f.idat = append(f.idat, body...)
			if len(f.frames) > 0 && f.frames[len(f.frames)-1].isIDAT {
				f.frames[len(f.frames)-1].data = f.idat
			}
		case "IEND":
			f.sawIEND = true
			return f
		case "eXIf":
			// only before the image data (PNG 3; browsers ignore a late
			// one: WPT image-orientation-exif-png)
			if f.exif == nil && !f.sawIDAT {
				f.exif = body
			}
		case "acTL":
			if f.sawIDAT || f.hasACTL || n != 8 {
				continue
			}
			nf := u32(body)
			np := u32(body[4:])
			if nf == 0 || nf > 0x7fffffff || np > 0x7fffffff {
				continue
			}
			f.hasACTL = true
			f.numFrames = int(nf)
			f.numPlays = int(np)
		case "fcTL":
			if !f.hasACTL || n != 26 || maxFrames <= 0 {
				continue
			}
			if len(f.frames) >= maxFrames {
				cur = nil
				continue
			}
			s := int(u32(body))
			if s != seq+1 {
				// Out-of-order sequence numbers: stop animation parsing.
				f.hasACTL = len(f.frames) > 0
				f.numFrames = len(f.frames)
				cur = nil
				continue
			}
			seq = s
			fc := &frameCtl{
				w:        int(u32(body[4:])),
				h:        int(u32(body[8:])),
				x:        int(u32(body[12:])),
				y:        int(u32(body[16:])),
				delayNum: int(binary.BigEndian.Uint16(body[20:])),
				delayDen: int(binary.BigEndian.Uint16(body[22:])),
				dispose:  int(body[24]),
				blend:    int(body[25]),
			}
			hw, hh := int64(f.hdr.w), int64(f.hdr.h)
			if fc.w <= 0 || fc.h <= 0 || fc.x < 0 || fc.y < 0 ||
				int64(fc.x)+int64(fc.w) > hw || int64(fc.y)+int64(fc.h) > hh ||
				fc.dispose > 2 || fc.blend > 1 {
				f.hasACTL = len(f.frames) > 0
				f.numFrames = len(f.frames)
				cur = nil
				continue
			}
			if !f.sawIDAT {
				if len(f.frames) > 0 || fc.x != 0 || fc.y != 0 || fc.w != f.hdr.w || fc.h != f.hdr.h {
					f.hasACTL = false
					cur = nil
					continue
				}
				fc.isIDAT = true
				f.frames = append(f.frames, fc)
				cur = nil
				continue
			}
			if len(f.frames) >= f.numFrames {
				cur = nil
				continue
			}
			f.frames = append(f.frames, fc)
			cur = fc
		case "fdAT":
			if cur == nil || n < 4 {
				continue
			}
			s := int(u32(body))
			if s != seq+1 {
				cur = nil
				continue
			}
			seq = s
			cur.data = append(cur.data, body[4:]...)
		default:
			if isCritical(typ) {
				f.err = common.Errorf(common.ErrUnsupported, "png: unknown critical chunk %q", t)
				return f
			}
			// gAMA, sRGB, iCCP, cHRM, tEXt, ... : ignored.
		}
		if stopAtIDAT && f.sawIDAT {
			return f
		}
	}
}

func (f *file) parseIHDR(b []byte, o *common.Options) error {
	if len(b) != 13 {
		return common.Errorf(common.ErrFormat, "png: bad IHDR length")
	}
	w, h := u32(b), u32(b[4:])
	if w == 0 || h == 0 || w > 0x7fffffff || h > 0x7fffffff {
		return common.Errorf(common.ErrFormat, "png: invalid dimensions %dx%d", w, h)
	}
	hd := header{w: int(w), h: int(h), depth: int(b[8]), ct: int(b[9]), interlace: b[12] == 1}
	ok := false
	switch hd.ct {
	case ctGray:
		ok = hd.depth == 1 || hd.depth == 2 || hd.depth == 4 || hd.depth == 8 || hd.depth == 16
	case ctPalette:
		ok = hd.depth == 1 || hd.depth == 2 || hd.depth == 4 || hd.depth == 8
	case ctRGB, ctGrayAlpha, ctRGBA:
		ok = hd.depth == 8 || hd.depth == 16
	}
	if !ok {
		return common.Errorf(common.ErrFormat, "png: invalid color type %d / bit depth %d", hd.ct, hd.depth)
	}
	if b[10] != 0 || b[11] != 0 || b[12] > 1 {
		return common.Errorf(common.ErrFormat, "png: invalid compression/filter/interlace method")
	}
	f.hdr = hd
	f.hasHdr = true
	return nil
}

// colorModel returns the model of the image Decode produces.
func (f *file) colorModel() color.Model {
	h := &f.hdr
	switch h.ct {
	case ctGray:
		if h.depth == 16 {
			if f.hasTRNS {
				return color.NRGBA64Model
			}
			return color.Gray16Model
		}
		if f.hasTRNS {
			return color.NRGBAModel
		}
		return color.GrayModel
	case ctRGB:
		if h.depth == 16 {
			if f.hasTRNS {
				return color.NRGBA64Model
			}
			return color.RGBA64Model
		}
		if f.hasTRNS {
			return color.NRGBAModel
		}
		return color.RGBAModel
	case ctPalette:
		return f.paletteModel(0)
	case ctGrayAlpha, ctRGBA:
		if h.depth == 16 {
			return color.NRGBA64Model
		}
		return color.NRGBAModel
	}
	return color.RGBAModel
}

// paletteModel builds the color palette, extended with opaque black up to
// minLen entries (for out-of-range indices).
func (f *file) paletteModel(minLen int) color.Palette {
	n := len(f.palette)
	if minLen > n {
		n = minLen
	}
	if n > 256 {
		n = 256
	}
	pal := make(color.Palette, n)
	for i := range pal {
		c := color.NRGBA{0, 0, 0, 255}
		if i < len(f.palette) {
			c.R, c.G, c.B = f.palette[i][0], f.palette[i][1], f.palette[i][2]
			if i < len(f.trns) {
				c.A = f.trns[i]
			}
		}
		pal[i] = c
	}
	return pal
}

// DecodeConfig parses the header (and palette for indexed images).
func DecodeConfig(data []byte, o common.Options) (image.Config, error) {
	o = o.Norm()
	f := scan(data, &o, true)
	if f.err != nil {
		return image.Config{}, f.err
	}
	if !f.hasHdr {
		return image.Config{}, common.Errorf(common.ErrTruncated, "png: no IHDR")
	}
	if f.hdr.ct == ctPalette && !f.hasPLTE && !f.sawIDAT {
		return image.Config{}, common.Errorf(common.ErrTruncated, "png: no PLTE before end of data")
	}
	if !f.sawIDAT && !f.sawIEND && f.truncated && f.hdr.ct != ctPalette {
		// tRNS may still come and change the model; report what we know.
	}
	if err := common.CheckDims(f.hdr.w, f.hdr.h, o.Limits); err != nil {
		return image.Config{}, err
	}
	return image.Config{ColorModel: f.colorModel(), Width: f.hdr.w, Height: f.hdr.h}, nil
}

// Orientation returns the eXIf orientation (1..8), 1 if absent. Only an
// eXIf chunk before the image data counts, so the scan stops there.
func Orientation(data []byte) int {
	o := common.Options{}.Norm()
	f := scan(data, &o, true)
	if f.exif == nil {
		return 1
	}
	return common.ExifOrientation(f.exif)
}

// Decode decodes the default image (IDAT).
func Decode(data []byte, o common.Options) (image.Image, error) {
	o = o.Norm()
	f := scanFrames(data, &o, false, 0)
	if f.err != nil && !f.sawIDAT {
		return nil, f.err
	}
	if !f.hasHdr {
		return nil, common.Errorf(common.ErrTruncated, "png: no IHDR")
	}
	if err := common.CheckDims(f.hdr.w, f.hdr.h, o.Limits); err != nil {
		return nil, err
	}
	if !f.sawIDAT {
		if f.truncated {
			return nil, common.Errorf(common.ErrTruncated, "png: no image data")
		}
		return nil, common.Errorf(common.ErrFormat, "png: no IDAT")
	}
	m, err := decodeImage(&f.hdr, f, f.idat, f.hdr.w, f.hdr.h, f.idatTrunc, &o)
	if err == nil && f.err != nil {
		err = f.err // e.g. CRC error in a chunk after IDAT
	}
	return m, err
}

// DecodeAll decodes all APNG frames composed onto the canvas, or the single
// image for plain PNGs.
func DecodeAll(data []byte, o common.Options) (*common.Animation, error) {
	o = o.Norm()
	f := scan(data, &o, false)
	if f.err != nil && !f.sawIDAT {
		return nil, f.err
	}
	if !f.hasHdr {
		return nil, common.Errorf(common.ErrTruncated, "png: no IHDR")
	}
	if err := common.CheckDims(f.hdr.w, f.hdr.h, o.Limits); err != nil {
		return nil, err
	}
	if !f.hasACTL || len(f.frames) == 0 {
		if int64(f.hdr.w)*int64(f.hdr.h) > o.Limits.MaxTotalFramePixels {
			return nil, common.Errorf(common.ErrLimit, "png: total frame pixels exceed %d", o.Limits.MaxTotalFramePixels)
		}
		m, err := Decode(data, o)
		if m == nil {
			return nil, err
		}
		return common.SingleFrame(m), err
	}
	W, H := f.hdr.w, f.hdr.h
	budget := common.NewFrameBudget(o.Limits)
	anim := &common.Animation{Width: W, Height: H, LoopCount: f.numPlays}
	var canvas *image.RGBA
	var prev *image.RGBA
	var retErr error
	nframes := len(f.frames)
	if nframes > f.numFrames {
		nframes = f.numFrames
	}
	for i := 0; i < nframes; i++ {
		fc := f.frames[i]
		if fc.data == nil && fc.isIDAT {
			fc.data = f.idat
		}
		if len(fc.data) == 0 {
			if fc.truncated || f.truncated {
				retErr = common.Errorf(common.ErrTruncated, "png: frame %d has no data", i)
			}
			break
		}
		if err := budget.Take(W, H); err != nil {
			retErr = err
			break
		}
		if canvas == nil {
			canvas = image.NewRGBA(image.Rect(0, 0, W, H))
		}
		m, err := decodeImage(&f.hdr, f, fc.data, fc.w, fc.h, fc.truncated, &o)
		if m == nil {
			retErr = err
			break
		}
		dispose := fc.dispose
		if i == 0 && dispose == 2 {
			dispose = 1
		}
		if dispose == 2 {
			if prev == nil {
				prev = common.CloneRGBA(canvas)
			} else {
				copy(prev.Pix, canvas.Pix)
			}
		}
		blend := fc.blend == 1
		if i == 0 {
			blend = false
		}
		drawFrame(canvas, m, fc.x, fc.y, blend)
		anim.Frames = append(anim.Frames, common.CloneRGBA(canvas))
		den := fc.delayDen
		if den == 0 {
			den = 100
		}
		anim.Delays = append(anim.Delays, time.Duration(int64(fc.delayNum)*int64(time.Second)/int64(den)))
		if err != nil {
			retErr = err
			break
		}
		rect := image.Rect(fc.x, fc.y, fc.x+fc.w, fc.y+fc.h)
		switch dispose {
		case 1:
			common.ClearRect(canvas, rect)
		case 2:
			common.CopyRect(canvas, prev, rect)
		}
	}
	if len(anim.Frames) == 0 {
		if retErr == nil {
			retErr = common.Errorf(common.ErrFormat, "png: no frames")
		}
		return nil, retErr
	}
	if retErr == nil && f.err != nil {
		retErr = f.err
	}
	if retErr == nil && len(anim.Frames) < f.numFrames && f.truncated {
		retErr = common.Errorf(common.ErrTruncated, "png: %d of %d frames", len(anim.Frames), f.numFrames)
	}
	return anim, retErr
}

// drawFrame composites a decoded frame image onto the canvas at (x, y).
func drawFrame(canvas *image.RGBA, m image.Image, x, y int, blend bool) {
	common.DrawNRGBA(canvas, toNRGBA(m), x, y, blend)
}
