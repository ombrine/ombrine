// Package gif is a from-scratch GIF87a/GIF89a decoder for untrusted input.
//
// It has its own LZW decoder with fixed-size code tables, decodes frames
// row by row straight onto the output (no per-frame buffers sized from
// untrusted fields), and composes animations with the disposal methods
// used by browsers. The total number of pixels decoded across frames is
// bounded by the limits so that tiny inputs cannot cause long decodes.
package gif

import (
	"image"
	"image/color"
	"time"

	"browser/imagecodec/internal/common"
)

const (
	extIntroducer = 0x21
	imgSeparator  = 0x2c
	trailer       = 0x3b

	extGraphicControl = 0xf9
	extApplication    = 0xff
)

// reader is a bounds-checked cursor over the input.
type reader struct {
	b   []byte
	pos int
}

func (r *reader) left() int { return len(r.b) - r.pos }

func (r *reader) u8() (byte, bool) {
	if r.pos >= len(r.b) {
		return 0, false
	}
	c := r.b[r.pos]
	r.pos++
	return c, true
}

func (r *reader) take(n int) ([]byte, bool) {
	if n < 0 || n > r.left() {
		return nil, false
	}
	s := r.b[r.pos : r.pos+n]
	r.pos += n
	return s, true
}

func (r *reader) u16() (int, bool) {
	s, ok := r.take(2)
	if !ok {
		return 0, false
	}
	return int(s[0]) | int(s[1])<<8, true
}

// subBlocks reads a sequence of data sub-blocks terminated by a zero-length
// block. If collect is non-nil, block payloads are appended to it. It
// reports whether the terminator was reached (false = truncated).
func (r *reader) subBlocks(collect *[]byte) bool {
	for {
		n, ok := r.u8()
		if !ok {
			return false
		}
		if n == 0 {
			return true
		}
		s, ok := r.take(int(n))
		if !ok {
			if collect != nil {
				*collect = append(*collect, r.b[r.pos:]...)
			}
			r.pos = len(r.b)
			return false
		}
		if collect != nil {
			*collect = append(*collect, s...)
		}
	}
}

// frame describes one image descriptor with its graphic control data.
type frame struct {
	x, y, w, h  int
	interlace   bool
	palette     []color.Color // effective palette, transparent entry applied
	transparent int           // -1 if none
	disposal    int
	delay       int // centiseconds
	litWidth    int
	data        []byte // concatenated LZW sub-block payloads
	truncated   bool   // input ended inside this frame's data

	// lazy parse (Stepper): the color table and the data stay in the
	// input; dataPos is the offset of the first data sub-block
	rawPal  []byte
	dataPos int
}

// stream is the result of parsing the block structure.
type stream struct {
	screenW, screenH int
	global           []byte // raw RGB triples
	bgIndex          int
	loopCount        int // -1: no NETSCAPE extension
	frames           []*frame
	truncated        bool
	err              error
}

func parseHeader(r *reader, s *stream) error {
	hdr, ok := r.take(6)
	if !ok {
		if len(r.b) < 6 && string(r.b) == "GIF89a"[:len(r.b)] || string(r.b) == "GIF87a"[:min(len(r.b), 6)] {
			return common.Errorf(common.ErrTruncated, "gif: short header")
		}
		return common.Errorf(common.ErrFormat, "gif: bad header")
	}
	if string(hdr) != "GIF87a" && string(hdr) != "GIF89a" {
		return common.Errorf(common.ErrFormat, "gif: bad header %q", hdr)
	}
	lsd, ok := r.take(7)
	if !ok {
		return common.Errorf(common.ErrTruncated, "gif: short screen descriptor")
	}
	s.screenW = int(lsd[0]) | int(lsd[1])<<8
	s.screenH = int(lsd[2]) | int(lsd[3])<<8
	flags := lsd[4]
	s.bgIndex = int(lsd[5])
	if flags&0x80 != 0 {
		n := 3 << (uint(flags&7) + 1)
		g, ok := r.take(n)
		if !ok {
			return common.Errorf(common.ErrTruncated, "gif: short global color table")
		}
		s.global = g
	}
	return nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// parse walks the block structure. If maxFrames > 0 it stops after that
// many image descriptors. Frame data is gathered but not decoded.
func parse(data []byte, maxFrames int) *stream { return parseMode(data, maxFrames, false) }

// parseMode is parse; with lazy set, the frames keep their place in data
// (rawPal, dataPos) instead of a palette and a copy of their LZW data.
func parseMode(data []byte, maxFrames int, lazy bool) *stream {
	s := &stream{loopCount: -1}
	r := &reader{b: data}
	if err := parseHeader(r, s); err != nil {
		s.err = err
		return s
	}
	transparent, disposal, delay := -1, 0, 0
	for {
		c, ok := r.u8()
		if !ok {
			s.truncated = true
			return s
		}
		switch c {
		case trailer:
			return s
		case extIntroducer:
			label, ok := r.u8()
			if !ok {
				s.truncated = true
				return s
			}
			switch label {
			case extGraphicControl:
				var blk []byte
				if !r.subBlocks(&blk) {
					s.truncated = true
					return s
				}
				if len(blk) >= 4 {
					disposal = int(blk[0]>>2) & 7
					delay = int(blk[1]) | int(blk[2])<<8
					if blk[0]&1 != 0 {
						transparent = int(blk[3])
					} else {
						transparent = -1
					}
				}
			case extApplication:
				var blk []byte
				if !r.subBlocks(&blk) {
					s.truncated = true
					return s
				}
				if len(blk) >= 11+3 && (string(blk[:11]) == "NETSCAPE2.0" || string(blk[:11]) == "ANIMEXTS1.0") && blk[11] == 1 {
					s.loopCount = int(blk[12]) | int(blk[13])<<8
				}
			default:
				if !r.subBlocks(nil) {
					s.truncated = true
					return s
				}
			}
		case imgSeparator:
			d, ok := r.take(9)
			if !ok {
				s.truncated = true
				return s
			}
			f := &frame{
				x:           int(d[0]) | int(d[1])<<8,
				y:           int(d[2]) | int(d[3])<<8,
				w:           int(d[4]) | int(d[5])<<8,
				h:           int(d[6]) | int(d[7])<<8,
				interlace:   d[8]&0x40 != 0,
				transparent: transparent,
				disposal:    disposal,
				delay:       delay,
			}
			transparent, disposal, delay = -1, 0, 0
			raw := s.global
			if d[8]&0x80 != 0 {
				n := 3 << (uint(d[8]&7) + 1)
				lct, ok := r.take(n)
				if !ok {
					s.truncated = true
					return s
				}
				raw = lct
			}
			if raw == nil {
				s.err = common.Errorf(common.ErrFormat, "gif: frame without color table")
				return s
			}
			if lazy {
				f.rawPal = raw
			} else {
				f.palette = buildPalette(raw, f.transparent)
			}
			lw, ok := r.u8()
			if !ok {
				s.truncated = true
				f.truncated = true
				s.frames = append(s.frames, f)
				return s
			}
			if lw < 2 || lw > 8 {
				// Browsers reject; treat as the end of usable data.
				s.err = common.Errorf(common.ErrFormat, "gif: invalid LZW code size %d", lw)
				return s
			}
			f.litWidth = int(lw)
			collect := &f.data
			if lazy {
				collect, f.dataPos = nil, r.pos
			}
			if !r.subBlocks(collect) {
				f.truncated = true
				s.truncated = true
				s.frames = append(s.frames, f)
				return s
			}
			s.frames = append(s.frames, f)
			if maxFrames > 0 && len(s.frames) >= maxFrames {
				return s
			}
		default:
			// Garbage between blocks: browsers stop decoding here.
			if len(s.frames) == 0 {
				s.err = common.Errorf(common.ErrFormat, "gif: unknown block 0x%02x", c)
			}
			return s
		}
	}
}

// buildPalette converts raw RGB triples into a 256-entry palette (missing
// entries are opaque black so that any index is valid), with the
// transparent index given alpha 0.
func buildPalette(raw []byte, transparent int) []color.Color {
	n := len(raw) / 3
	pal := make([]color.Color, 256)
	for i := range pal {
		c := color.RGBA{0, 0, 0, 0xff}
		if i < n {
			c = color.RGBA{raw[3*i], raw[3*i+1], raw[3*i+2], 0xff}
		}
		pal[i] = c
	}
	if transparent >= 0 && transparent < 256 {
		pal[transparent] = color.RGBA{}
	}
	return pal
}

// canvasSize returns the logical canvas: the screen size, enlarged to
// contain the first frame (as browsers do for broken screen descriptors).
func (s *stream) canvasSize() (int, int) {
	w, h := s.screenW, s.screenH
	if len(s.frames) > 0 {
		f := s.frames[0]
		if r := f.x + f.w; w == 0 || (r > w && f.w > 0) {
			if r > w {
				w = r
			}
		}
		if b := f.y + f.h; h == 0 || (b > h && f.h > 0) {
			if b > h {
				h = b
			}
		}
	}
	return w, h
}

// DecodeConfig parses up to the first image descriptor.
func DecodeConfig(data []byte, o common.Options) (image.Config, error) {
	o = o.Norm()
	s := parseFirstDescriptor(data)
	if s.err != nil {
		return image.Config{}, s.err
	}
	if len(s.frames) == 0 {
		if s.truncated {
			return image.Config{}, common.Errorf(common.ErrTruncated, "gif: no image descriptor")
		}
		return image.Config{}, common.Errorf(common.ErrFormat, "gif: no image")
	}
	w, h := s.canvasSize()
	if err := common.CheckDims(w, h, o.Limits); err != nil {
		return image.Config{}, err
	}
	f := s.frames[0]
	var model color.Model = color.RGBAModel
	if f.x == 0 && f.y == 0 && f.w == w && f.h == h {
		model = color.Palette(f.palette)
	}
	return image.Config{ColorModel: model, Width: w, Height: h}, nil
}

// parseFirstDescriptor is parse() stopping at the first frame's header
// without requiring its data to be present.
func parseFirstDescriptor(data []byte) *stream {
	s := parse(data, 1)
	if len(s.frames) > 0 && s.err == nil {
		// Frame data truncation does not matter for the configuration.
		s.truncated = false
	}
	return s
}

// Decode decodes the first frame. If it covers the whole canvas and is
// complete, the result is an *image.Paletted; otherwise an *image.RGBA
// with undecoded or uncovered areas transparent.
func Decode(data []byte, o common.Options) (image.Image, error) {
	o = o.Norm()
	s := parse(data, 1)
	if s.err != nil && len(s.frames) == 0 {
		return nil, s.err
	}
	if len(s.frames) == 0 {
		if s.truncated {
			return nil, common.Errorf(common.ErrTruncated, "gif: no image data")
		}
		return nil, common.Errorf(common.ErrFormat, "gif: no image")
	}
	W, H := s.canvasSize()
	if err := common.CheckDims(W, H, o.Limits); err != nil {
		return nil, err
	}
	f := s.frames[0]
	if err := checkFrame(f, o.Limits); err != nil {
		return nil, err
	}
	budget := int64(f.w) * int64(f.h)
	if f.x == 0 && f.y == 0 && f.w == W && f.h == H {
		m := image.NewPaletted(image.Rect(0, 0, W, H), color.Palette(f.palette))
		t := &palTarget{m: m}
		rows, err := decodeFrame(f, t, &budget)
		if err == nil && rows == f.h && !f.truncated {
			return m, nil
		}
		// Partial: undecoded rows become transparent.
		c := image.NewRGBA(m.Rect)
		rt := &rgbaTarget{m: c, f: f}
		for y := 0; y < H; y++ {
			if y < len(t.done) && t.done[y] {
				rt.row(y, m.Pix[y*m.Stride:y*m.Stride+W])
			}
		}
		if err == nil {
			err = common.Errorf(common.ErrTruncated, "gif: frame data truncated")
		}
		return c, err
	}
	c := image.NewRGBA(image.Rect(0, 0, W, H))
	_, err := decodeFrame(f, &rgbaTarget{m: c, f: f}, &budget)
	if err == nil && f.truncated {
		err = common.Errorf(common.ErrTruncated, "gif: frame data truncated")
	}
	return c, err
}

func checkFrame(f *frame, l common.Limits) error {
	if f.w == 0 || f.h == 0 {
		return nil
	}
	return common.CheckDims(f.w, f.h, l)
}

// DecodeAll decodes every frame and composes them on the canvas.
func DecodeAll(data []byte, o common.Options) (*common.Animation, error) {
	o = o.Norm()
	s := parse(data, o.Limits.MaxFrames+1)
	if s.err != nil && len(s.frames) == 0 {
		return nil, s.err
	}
	if len(s.frames) == 0 {
		if s.truncated {
			return nil, common.Errorf(common.ErrTruncated, "gif: no image data")
		}
		return nil, common.Errorf(common.ErrFormat, "gif: no image")
	}
	W, H := s.canvasSize()
	if err := common.CheckDims(W, H, o.Limits); err != nil {
		return nil, err
	}
	fb := common.NewFrameBudget(o.Limits)
	// Bound total LZW output pixels (frames can be larger than the canvas
	// and are clipped, but decoding them still costs time).
	pixBudget := o.Limits.MaxTotalFramePixels + int64(W)*int64(H)
	anim := &common.Animation{Width: W, Height: H, LoopCount: s.loopCount}
	if s.loopCount > 0 {
		anim.LoopCount = s.loopCount + 1 // NETSCAPE counts repeats
	}
	var canvas *image.RGBA
	var saved *image.RGBA
	var retErr error
	prevDisposal := 0
	var prevRect image.Rectangle
	for i, f := range s.frames {
		if err := fb.Take(W, H); err != nil {
			retErr = err
			break
		}
		if err := checkFrame(f, o.Limits); err != nil {
			retErr = err
			break
		}
		if canvas == nil {
			canvas = image.NewRGBA(image.Rect(0, 0, W, H))
		}
		// Apply the previous frame's disposal.
		switch prevDisposal {
		case 2:
			common.ClearRect(canvas, prevRect)
		case 3:
			if saved != nil {
				common.CopyRect(canvas, saved, prevRect)
			}
		}
		disp := f.disposal
		if disp == 3 && i == 0 {
			disp = 2
		}
		if disp == 3 {
			if saved == nil {
				saved = common.CloneRGBA(canvas)
			} else {
				copy(saved.Pix, canvas.Pix)
			}
		}
		_, err := decodeFrame(f, &rgbaTarget{m: canvas, f: f}, &pixBudget)
		anim.Frames = append(anim.Frames, common.CloneRGBA(canvas))
		anim.Delays = append(anim.Delays, time.Duration(f.delay)*10*time.Millisecond)
		if err == nil && f.truncated {
			err = common.Errorf(common.ErrTruncated, "gif: frame %d truncated", i)
		}
		if err != nil {
			retErr = err
			break
		}
		prevDisposal = disp
		prevRect = image.Rect(f.x, f.y, f.x+f.w, f.y+f.h)
	}
	if retErr == nil && len(s.frames) > o.Limits.MaxFrames {
		retErr = common.Errorf(common.ErrLimit, "gif: more than %d frames", o.Limits.MaxFrames)
	}
	if retErr == nil && s.truncated {
		retErr = common.Errorf(common.ErrTruncated, "gif: data truncated")
	}
	if retErr == nil && s.err != nil {
		retErr = s.err
	}
	if len(anim.Frames) == 0 {
		return nil, retErr
	}
	return anim, retErr
}

// target receives decoded frame rows (frame-relative row y, indices).
type target interface {
	row(y int, idx []byte)
}

type palTarget struct {
	m    *image.Paletted
	done []bool
}

func (t *palTarget) row(y int, idx []byte) {
	if y < 0 || y >= t.m.Rect.Dy() {
		return
	}
	if t.done == nil {
		t.done = make([]bool, t.m.Rect.Dy())
	}
	t.done[y] = true
	o := y * t.m.Stride
	copy(t.m.Pix[o:o+t.m.Rect.Dx()], idx)
}

// rgbaTarget draws frame rows onto a premultiplied canvas, skipping the
// transparent index and clipping to the canvas.
type rgbaTarget struct {
	m   *image.RGBA
	f   *frame
	lut *[256][4]byte
}

func (t *rgbaTarget) row(fy int, idx []byte) {
	f := t.f
	if t.lut == nil {
		var lut [256][4]byte
		for i, c := range f.palette {
			r, g, b, a := c.RGBA()
			lut[i] = [4]byte{byte(r >> 8), byte(g >> 8), byte(b >> 8), byte(a >> 8)}
		}
		t.lut = &lut
	}
	y := f.y + fy
	if y < 0 || y >= t.m.Rect.Dy() {
		return
	}
	x0 := f.x
	n := len(idx)
	if x0 >= t.m.Rect.Dx() {
		return
	}
	if x0+n > t.m.Rect.Dx() {
		n = t.m.Rect.Dx() - x0
	}
	base := y*t.m.Stride + 4*x0
	pix := t.m.Pix[base : base+4*n]
	tr := f.transparent
	for i := 0; i < n; i++ {
		v := idx[i]
		if int(v) == tr {
			continue
		}
		c := &t.lut[v]
		q := pix[4*i : 4*i+4 : 4*i+4]
		q[0], q[1], q[2], q[3] = c[0], c[1], c[2], c[3]
	}
}
