// Package webp decodes WebP images: the RIFF container, VP8 (lossy), VP8L
// (lossless), ALPH alpha planes, VP8X extended files and ANIM/ANMF
// animation. Input is treated as hostile: chunk sizes are validated against
// the remaining data, dimensions are checked against the limits before any
// allocation, and truncated files yield partial images with an error
// wrapping common.ErrTruncated.
package webp

import (
	"encoding/binary"
	"image"
	"image/color"
	"time"

	"browser/imagecodec/internal/common"
	"browser/imagecodec/internal/webp/vp8"
	"browser/imagecodec/internal/webp/vp8l"
)

// VP8X flags.
const (
	flagAnimation = 0x02
	flagXMP       = 0x04
	flagEXIF      = 0x08
	flagAlpha     = 0x10
	flagICC       = 0x20
)

type chunk struct {
	id        [4]byte
	data      []byte
	truncated bool // payload shorter than declared
}

func (c chunk) is(id string) bool { return string(c.id[:]) == id }

// container is a parsed RIFF/WEBP file. Chunks are iterated lazily so no
// allocation is proportional to the number of chunks in the input.
type container struct {
	body      []byte // chunk area (after "WEBP")
	truncated bool   // the RIFF payload extends past the data
	first     chunk
}

func le24(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }

// nextChunk splits one chunk off b. ok is false when b is exhausted;
// truncated reports a partial chunk header or payload.
func nextChunk(b []byte) (ch chunk, rest []byte, ok, truncated bool) {
	if len(b) == 0 {
		return chunk{}, nil, false, false
	}
	if len(b) < 8 {
		return chunk{}, nil, false, true
	}
	copy(ch.id[:], b[:4])
	sz := int64(binary.LittleEndian.Uint32(b[4:8]))
	body := b[8:]
	if sz > int64(len(body)) {
		ch.data = body
		ch.truncated = true
		return ch, nil, true, true
	}
	ch.data = body[:sz]
	adv := sz + sz&1
	if adv > int64(len(body)) {
		adv = int64(len(body))
	}
	return ch, body[adv:], true, false
}

// each calls fn for every chunk (including the first) until fn returns
// false. It reports whether the data ended prematurely.
func eachChunk(b []byte, fn func(ch chunk) bool) (truncated bool) {
	for {
		ch, rest, ok, trunc := nextChunk(b)
		if !ok {
			return trunc
		}
		if !fn(ch) {
			return trunc
		}
		if trunc {
			return true
		}
		b = rest
	}
}

func (c *container) each(fn func(ch chunk) bool) (truncated bool) {
	return eachChunk(c.body, fn) || c.truncated
}

// parseContainer validates the RIFF header and the first chunk header.
func parseContainer(data []byte) (*container, error) {
	if len(data) < 12 {
		if len(data) >= 4 && string(data[:4]) != "RIFF" {
			return nil, common.Errorf(common.ErrFormat, "webp: missing RIFF header")
		}
		return nil, common.Errorf(common.ErrTruncated, "webp: short header")
	}
	if string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, common.Errorf(common.ErrFormat, "webp: missing RIFF/WEBP signature")
	}
	size := int64(binary.LittleEndian.Uint32(data[4:8]))
	if size < 4+8 {
		return nil, common.Errorf(common.ErrFormat, "webp: RIFF size too small")
	}
	c := &container{}
	end := int64(8) + size
	if end > int64(len(data)) {
		c.truncated = true
		end = int64(len(data))
	}
	c.body = data[12:end]
	first, _, ok, _ := nextChunk(c.body)
	if !ok {
		return nil, common.Errorf(common.ErrTruncated, "webp: no chunks")
	}
	c.first = first
	return c, nil
}

// info describes the file as far as the headers go.
type info struct {
	width, height int
	animated      bool
	alphaFlag     bool
	vp8x          bool
	lossless      bool // simple-format VP8L
	flags         byte
}

func parseInfo(c *container) (info, error) {
	first := c.first
	switch {
	case first.is("VP8 "):
		h, err := vp8.DecodeHeader(first.data)
		if err != nil {
			return info{}, err
		}
		return info{width: h.Width, height: h.Height}, nil
	case first.is("VP8L"):
		w, h, _, err := vp8l.DecodeHeader(first.data)
		if err != nil {
			return info{}, err
		}
		return info{width: w, height: h, lossless: true}, nil
	case first.is("VP8X"):
		if len(first.data) < 10 {
			if first.truncated {
				return info{}, common.Errorf(common.ErrTruncated, "webp: short VP8X")
			}
			return info{}, common.Errorf(common.ErrFormat, "webp: short VP8X")
		}
		d := first.data
		fl := d[0]
		return info{
			width:     le24(d[4:7]) + 1,
			height:    le24(d[7:10]) + 1,
			flags:     fl,
			animated:  fl&flagAnimation != 0,
			alphaFlag: fl&flagAlpha != 0,
			vp8x:      true,
		}, nil
	}
	return info{}, common.Errorf(common.ErrFormat, "webp: unknown first chunk %q", first.id[:])
}

func (in info) colorModel() color.Model {
	switch {
	case in.animated:
		return color.RGBAModel
	case in.lossless:
		return color.NRGBAModel
	case in.vp8x && in.alphaFlag:
		return color.NRGBAModel
	}
	return color.RGBAModel
}

// DecodeConfig returns the image dimensions and color model.
func DecodeConfig(data []byte, o common.Options) (image.Config, error) {
	c, err := parseContainer(data)
	if err != nil {
		return image.Config{}, err
	}
	in, err := parseInfo(c)
	if err != nil {
		return image.Config{}, err
	}
	if err := common.CheckDims(in.width, in.height, o.Limits); err != nil {
		return image.Config{}, err
	}
	return image.Config{ColorModel: in.colorModel(), Width: in.width, Height: in.height}, nil
}

// Orientation returns the EXIF orientation (1..8) from an EXIF chunk, or 1.
func Orientation(data []byte) int {
	c, err := parseContainer(data)
	if err != nil {
		return 1
	}
	o := 1
	c.each(func(ch chunk) bool {
		if ch.is("EXIF") && !ch.truncated {
			o = common.ExifOrientation(ch.data)
			return false
		}
		return true
	})
	return o
}

// frameParts are the bitstream chunks of one image (still or ANMF frame).
type frameParts struct {
	alph      []byte
	img       []byte
	lossless  bool
	found     bool
	truncated bool
}

// findImage scans chunks (skipping the first skip ones) for the image
// bitstream and an optional preceding ALPH chunk.
func findImage(b []byte, skip int) (fp frameParts, truncated bool) {
	i := 0
	truncated = eachChunk(b, func(ch chunk) bool {
		i++
		if i <= skip {
			return true
		}
		switch {
		case ch.is("ALPH"):
			if fp.alph == nil {
				fp.alph = ch.data
			}
		case ch.is("VP8 "), ch.is("VP8L"):
			fp.img = ch.data
			fp.lossless = ch.is("VP8L")
			fp.found = true
			fp.truncated = ch.truncated
			return false
		}
		return true
	})
	return fp, truncated
}

// decodeAlpha decodes an ALPH chunk into w*h alpha values.
func decodeAlpha(data []byte, w, h int, l common.Limits) ([]byte, error) {
	if len(data) < 1 {
		return nil, common.Errorf(common.ErrTruncated, "webp: empty ALPH")
	}
	hdr := data[0]
	method := hdr & 3
	filter := hdr >> 2 & 3
	pre := hdr >> 4 & 3
	rsrv := hdr >> 6
	if method > 1 || pre > 1 || rsrv != 0 {
		return nil, common.Errorf(common.ErrFormat, "webp: bad ALPH header %#x", hdr)
	}
	n, ok := common.MulSize(w, h)
	if !ok {
		return nil, common.Errorf(common.ErrLimit, "webp: alpha size")
	}
	var alpha []byte
	var err error
	if method == 0 {
		alpha = make([]byte, n)
		copy(alpha, data[1:])
		if len(data)-1 < n {
			err = common.Errorf(common.ErrTruncated, "webp: short raw alpha")
		}
	} else {
		alpha, err = vp8l.DecodeAlpha(data[1:], w, h, l)
		if alpha == nil {
			return nil, err
		}
	}
	unfilter(alpha, w, h, filter)
	return alpha, err
}

func unfilter(a []byte, w, h int, filter byte) {
	if filter == 0 || len(a) < w*h {
		return
	}
	for y := 0; y < h; y++ {
		row := a[y*w : y*w+w]
		if y == 0 || filter == 1 {
			var pred byte
			if y > 0 {
				pred = a[(y-1)*w]
			}
			for i := range row {
				row[i] += pred
				pred = row[i]
			}
			continue
		}
		prev := a[(y-1)*w : y*w]
		if filter == 2 {
			for i := range row {
				row[i] += prev[i]
			}
			continue
		}
		// Gradient.
		top := prev[0]
		topLeft, left := top, top
		for i := range row {
			top = prev[i]
			g := int(left) + int(top) - int(topLeft)
			if g < 0 {
				g = 0
			} else if g > 255 {
				g = 255
			}
			left = row[i] + byte(g)
			topLeft = top
			row[i] = left
		}
	}
}

// decodeImage decodes one still image / frame bitstream. The result is
// *image.NRGBA for VP8L or VP8+alpha, *image.RGBA for opaque VP8. A partial
// image may accompany an error wrapping ErrTruncated.
func decodeImage(fp frameParts, o common.Options, wantW, wantH int) (image.Image, error) {
	if !fp.found {
		return nil, common.Errorf(common.ErrTruncated, "webp: missing image data")
	}
	var trunc error
	if fp.truncated {
		trunc = common.Errorf(common.ErrTruncated, "webp: image chunk truncated")
	}
	if fp.lossless {
		if wantW > 0 && wantH > 0 {
			w, h, _, err := vp8l.DecodeHeader(fp.img)
			if err != nil {
				return nil, firstErr(err, trunc)
			}
			if w != wantW || h != wantH {
				return nil, common.Errorf(common.ErrFormat, "webp: image size %dx%d differs from expected %dx%d", w, h, wantW, wantH)
			}
		}
		m, err := vp8l.Decode(fp.img, o.Limits)
		if m == nil {
			return nil, firstErr(err, trunc)
		}
		return m, firstErr(err, trunc)
	}
	if wantW > 0 && wantH > 0 {
		h, err := vp8.DecodeHeader(fp.img)
		if err != nil {
			return nil, firstErr(err, trunc)
		}
		if h.Width != wantW || h.Height != wantH {
			return nil, common.Errorf(common.ErrFormat, "webp: image size %dx%d differs from expected %dx%d", h.Width, h.Height, wantW, wantH)
		}
	}
	f, err := vp8.Decode(fp.img, o.Limits)
	if f == nil {
		return nil, firstErr(err, trunc)
	}
	var alpha []byte
	if fp.alph != nil {
		var aerr error
		alpha, aerr = decodeAlpha(fp.alph, f.Width, f.Height, o.Limits)
		if alpha == nil {
			return nil, aerr
		}
		if err == nil {
			err = aerr
		}
	}
	return f.ToImage(alpha, !o.NoFancyUpsampling), firstErr(err, trunc)
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// Decode decodes the first frame.
func Decode(data []byte, o common.Options) (image.Image, error) {
	c, err := parseContainer(data)
	if err != nil {
		return nil, err
	}
	in, err := parseInfo(c)
	if err != nil {
		return nil, err
	}
	if err := common.CheckDims(in.width, in.height, o.Limits); err != nil {
		return nil, err
	}
	if in.animated {
		anim, err := decodeAnimation(c, in, o, true)
		if anim == nil || len(anim.Frames) == 0 {
			if err == nil {
				err = common.Errorf(common.ErrFormat, "webp: no frames")
			}
			return nil, err
		}
		return anim.Frames[0], err
	}
	skip := 0
	if in.vp8x {
		skip = 1
	}
	fp, trunc := findImage(c.body, skip)
	if !fp.found && !trunc && !c.truncated {
		return nil, common.Errorf(common.ErrFormat, "webp: no image data")
	}
	wantW, wantH := 0, 0
	if in.vp8x {
		wantW, wantH = in.width, in.height
	}
	m, err := decodeImage(fp, o, wantW, wantH)
	if m == nil {
		return nil, err
	}
	b := m.Bounds()
	if b.Dx() != in.width || b.Dy() != in.height {
		return nil, common.Errorf(common.ErrFormat, "webp: image size %dx%d differs from canvas %dx%d", b.Dx(), b.Dy(), in.width, in.height)
	}
	if in.vp8x && !in.alphaFlag {
		// The header promised an opaque image: return premultiplied RGBA.
		if n, ok := m.(*image.NRGBA); ok {
			return common.ToRGBA(n), err
		}
	}
	if in.vp8x && in.alphaFlag {
		if r, ok := m.(*image.RGBA); ok {
			// Opaque VP8 without ALPH in a file flagged as having alpha.
			return &image.NRGBA{Pix: r.Pix, Stride: r.Stride, Rect: r.Rect}, err
		}
	}
	if !in.vp8x && !in.lossless {
		if n, ok := m.(*image.NRGBA); ok {
			return common.ToRGBA(n), err
		}
	}
	return m, err
}

// DecodeAll decodes every frame, composed onto the full canvas.
func DecodeAll(data []byte, o common.Options) (*common.Animation, error) {
	c, err := parseContainer(data)
	if err != nil {
		return nil, err
	}
	in, err := parseInfo(c)
	if err != nil {
		return nil, err
	}
	if err := common.CheckDims(in.width, in.height, o.Limits); err != nil {
		return nil, err
	}
	if !in.animated {
		if int64(in.width)*int64(in.height) > o.Limits.MaxTotalFramePixels {
			return nil, common.Errorf(common.ErrLimit, "webp: total frame pixels exceed %d", o.Limits.MaxTotalFramePixels)
		}
		m, err := Decode(data, o)
		if m == nil {
			return nil, err
		}
		return common.SingleFrame(m), err
	}
	return decodeAnimation(c, in, o, false)
}

func toNRGBA(m image.Image) *image.NRGBA {
	switch t := m.(type) {
	case *image.NRGBA:
		return t
	case *image.RGBA:
		// Our VP8 decoder only produces opaque RGBA, so the bytes are the
		// same in both representations.
		return &image.NRGBA{Pix: t.Pix, Stride: t.Stride, Rect: t.Rect}
	}
	b := m.Bounds()
	n := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			n.Set(x, y, m.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return n
}

// decodeAnimation composes ANMF frames. If firstOnly, it stops after the
// first frame.
func decodeAnimation(c *container, in info, o common.Options, firstOnly bool) (*common.Animation, error) {
	anim := &common.Animation{Width: in.width, Height: in.height, LoopCount: 0}
	budget := common.NewFrameBudget(o.Limits)
	canvas := (*image.RGBA)(nil)
	var prevRect image.Rectangle
	prevDispose := false
	var trunc error
	if c.truncated {
		trunc = common.Errorf(common.ErrTruncated, "webp: file truncated")
	}
	var stop error
	done := false
	idx := 0
	trunc2 := c.each(func(ch chunk) bool {
		idx++
		if idx == 1 {
			return true
		}
		if ch.is("ANIM") {
			if len(ch.data) >= 6 {
				anim.LoopCount = int(binary.LittleEndian.Uint16(ch.data[4:6]))
			}
			return true
		}
		if !ch.is("ANMF") {
			return true
		}
		d := ch.data
		if len(d) < 16 {
			if !ch.truncated {
				stop = common.Errorf(common.ErrFormat, "webp: short ANMF")
			}
			return false
		}
		fx := 2 * le24(d[0:3])
		fy := 2 * le24(d[3:6])
		fw := le24(d[6:9]) + 1
		fh := le24(d[9:12]) + 1
		dur := le24(d[12:15])
		flags := d[15]
		blend := flags&2 == 0
		dispose := flags&1 != 0
		if fx+fw > in.width || fy+fh > in.height {
			stop = common.Errorf(common.ErrFormat, "webp: frame outside canvas")
			return false
		}
		fp, _ := findImage(d[16:], 0)
		if !fp.found {
			if !ch.truncated {
				stop = common.Errorf(common.ErrFormat, "webp: ANMF without image")
			}
			return false
		}
		// The frame budget (MaxFrames, MaxTotalFramePixels) applies to
		// DecodeAll. Decoding only the first frame is bounded by the canvas
		// check alone, as for the other animated formats.
		if !firstOnly {
			if err := budget.Take(in.width, in.height); err != nil {
				stop = err
				return false
			}
		}
		m, ferr := decodeImage(fp, o, fw, fh)
		if m == nil {
			if ferr == nil {
				ferr = common.Errorf(common.ErrFormat, "webp: frame decode failed")
			}
			stop = ferr
			return false
		}
		if b := m.Bounds(); b.Dx() != fw || b.Dy() != fh {
			stop = common.Errorf(common.ErrFormat, "webp: frame size mismatch")
			return false
		}
		if canvas == nil {
			canvas = image.NewRGBA(image.Rect(0, 0, in.width, in.height))
		} else {
			if prevDispose {
				common.ClearRect(canvas, prevRect)
			}
		}
		common.DrawNRGBA(canvas, toNRGBA(m), fx, fy, blend)
		prevRect = image.Rect(fx, fy, fx+fw, fy+fh)
		prevDispose = dispose
		var out *image.RGBA
		if firstOnly {
			out = canvas
		} else {
			out = common.CloneRGBA(canvas)
		}
		anim.Frames = append(anim.Frames, out)
		anim.Delays = append(anim.Delays, time.Duration(dur)*time.Millisecond)
		if ferr != nil {
			stop = ferr
			return false
		}
		if firstOnly {
			done = true
			return false
		}
		return true
	})
	if stop != nil {
		if len(anim.Frames) == 0 {
			return nil, stop
		}
		return anim, stop
	}
	if done {
		return anim, nil
	}
	if trunc2 && trunc == nil {
		trunc = common.Errorf(common.ErrTruncated, "webp: file truncated")
	}
	if len(anim.Frames) == 0 {
		if trunc != nil {
			return nil, trunc
		}
		return nil, common.Errorf(common.ErrFormat, "webp: animation without frames")
	}
	return anim, trunc
}
