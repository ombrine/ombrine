package gif

import (
	"image"
	"time"

	"browser/imagecodec/internal/common"
)

// Stepper decodes the frames of a GIF one at a time, composing them on
// one canvas: the frames, delays and errors are those of DecodeAll, in
// order, without keeping every composed frame. It holds the input (the
// frames' color tables and LZW data are read from it at each step), the
// canvas and, when a frame is disposed to the previous canvas, one saved
// copy.
type Stepper struct {
	data []byte
	l    common.Limits
	s    *stream
	w, h int

	// state of the pass
	i            int // next frame
	fb           *common.FrameBudget
	pixBudget    int64
	prevDisposal int
	prevRect     image.Rectangle
	ended        bool
	err          error

	canvas, saved *image.RGBA
	scratch       []byte // LZW data of the frame being decoded
	lut           [256][4]byte
}

// NewStepper parses the block structure of data (no pixel is decoded). It
// fails where DecodeAll returns no animation.
func NewStepper(data []byte, o common.Options) (*Stepper, error) {
	o = o.Norm()
	s := parseMode(data, o.Limits.MaxFrames+1, true)
	if s.err != nil && len(s.frames) == 0 {
		return nil, s.err
	}
	if len(s.frames) == 0 {
		if s.truncated {
			return nil, common.Errorf(common.ErrTruncated, "gif: no image data")
		}
		return nil, common.Errorf(common.ErrFormat, "gif: no image")
	}
	w, h := s.canvasSize()
	if err := common.CheckDims(w, h, o.Limits); err != nil {
		return nil, err
	}
	st := &Stepper{data: data, l: o.Limits, s: s, w: w, h: h}
	st.Rewind()
	return st, nil
}

// Size returns the canvas size.
func (st *Stepper) Size() (w, h int) { return st.w, st.h }

// LoopCount is Animation.LoopCount.
func (st *Stepper) LoopCount() int {
	if st.s.loopCount > 0 {
		return st.s.loopCount + 1 // NETSCAPE counts repeats
	}
	return st.s.loopCount
}

// KeepsPrevious reports whether stepping may hold a second canvas (a
// frame after the first is disposed to the previous canvas).
func (st *Stepper) KeepsPrevious() bool {
	for i, f := range st.s.frames {
		if i > 0 && f.disposal == 3 {
			return true
		}
	}
	return false
}

// Rewind restarts at the first frame, keeping the canvas memory.
func (st *Stepper) Rewind() {
	st.i = 0
	st.fb = common.NewFrameBudget(st.l)
	// Bound total LZW output pixels (as DecodeAll).
	st.pixBudget = st.l.MaxTotalFramePixels + int64(st.w)*int64(st.h)
	st.prevDisposal, st.prevRect = 0, image.Rectangle{}
	st.ended, st.err = false, nil
	if st.canvas != nil {
		clear(st.canvas.Pix)
	}
}

// Release is Rewind that also drops the canvas memory.
func (st *Stepper) Release() {
	st.canvas, st.saved, st.scratch = nil, nil, nil
	st.Rewind()
}

func (st *Stepper) end(err error) (*image.RGBA, time.Duration, error) {
	st.ended, st.err = true, err
	return nil, 0, err
}

// Next decodes the next frame and returns the canvas showing it (valid
// until the next call of Next, Rewind or Release) with its delay. A nil
// canvas ends the animation; the error is then the one DecodeAll returns
// (nil for a complete animation). A frame returned with an error is the
// last one.
func (st *Stepper) Next() (*image.RGBA, time.Duration, error) {
	if st.ended {
		return nil, 0, st.err
	}
	s := st.s
	if st.i >= len(s.frames) {
		var err error
		switch {
		case len(s.frames) > st.l.MaxFrames:
			err = common.Errorf(common.ErrLimit, "gif: more than %d frames", st.l.MaxFrames)
		case s.truncated:
			err = common.Errorf(common.ErrTruncated, "gif: data truncated")
		case s.err != nil:
			err = s.err
		}
		return st.end(err)
	}
	i, f := st.i, s.frames[st.i]
	if err := st.fb.Take(st.w, st.h); err != nil {
		return st.end(err)
	}
	if err := checkFrame(f, st.l); err != nil {
		return st.end(err)
	}
	if st.canvas == nil {
		st.canvas = image.NewRGBA(image.Rect(0, 0, st.w, st.h))
	}
	canvas := st.canvas
	// Apply the previous frame's disposal.
	switch st.prevDisposal {
	case 2:
		common.ClearRect(canvas, st.prevRect)
	case 3:
		if st.saved != nil {
			common.CopyRect(canvas, st.saved, st.prevRect)
		}
	}
	disp := f.disposal
	if disp == 3 && i == 0 {
		disp = 2
	}
	if disp == 3 {
		if st.saved == nil {
			st.saved = common.CloneRGBA(canvas)
		} else {
			copy(st.saved.Pix, canvas.Pix)
		}
	}
	// the frame's LZW data and color table, from the input
	st.scratch = st.scratch[:0]
	if f.litWidth != 0 {
		r := &reader{b: st.data, pos: f.dataPos}
		r.subBlocks(&st.scratch)
	}
	fr := *f
	fr.data = st.scratch
	rawLUT(&st.lut, f.rawPal, f.transparent)
	_, err := decodeFrame(&fr, &rgbaTarget{m: canvas, f: &fr, lut: &st.lut}, &st.pixBudget)
	delay := time.Duration(f.delay) * 10 * time.Millisecond
	if err == nil && f.truncated {
		err = common.Errorf(common.ErrTruncated, "gif: frame %d truncated", i)
	}
	st.i++
	if err != nil {
		st.ended, st.err = true, err
		return canvas, delay, err
	}
	st.prevDisposal = disp
	st.prevRect = image.Rect(f.x, f.y, f.x+f.w, f.y+f.h)
	return canvas, delay, nil
}

// rawLUT fills lut with the premultiplied colors rgbaTarget draws for a
// raw color table: what buildPalette gives, entry by entry.
func rawLUT(lut *[256][4]byte, raw []byte, transparent int) {
	n := len(raw) / 3
	for i := range lut {
		if i < n {
			lut[i] = [4]byte{raw[3*i], raw[3*i+1], raw[3*i+2], 0xff}
		} else {
			lut[i] = [4]byte{0, 0, 0, 0xff}
		}
	}
	if transparent >= 0 && transparent < 256 {
		lut[transparent] = [4]byte{}
	}
}
