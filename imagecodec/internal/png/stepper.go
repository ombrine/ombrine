package png

import (
	"image"
	"time"

	"browser/imagecodec/internal/common"
)

// Stepper decodes the frames of an APNG one at a time, composing them on
// one canvas: the frames, delays and errors are those of DecodeAll, in
// order, without keeping every composed frame. It holds the compressed
// frame data (not the input), the canvas and, when a frame is disposed
// to the previous canvas, one saved copy.
type Stepper struct {
	f       *file
	o       common.Options
	w, h    int
	nframes int

	// state of the pass
	i       int // next frame
	budget  *common.FrameBudget
	dispose int // disposal of the frame on the canvas, applied by the next step
	rect    image.Rectangle
	ended   bool
	err     error

	canvas, prev *image.RGBA
}

// NewStepper scans the chunks of data (no pixel is decoded). It returns
// nil without an error for a PNG that is not animated (DecodeAll then
// returns the single image), and fails where DecodeAll returns nothing.
func NewStepper(data []byte, o common.Options) (*Stepper, error) {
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
		return nil, nil
	}
	f.exif = nil // (a slice of the input, not needed here)
	st := &Stepper{f: f, o: o, w: f.hdr.w, h: f.hdr.h, nframes: len(f.frames)}
	if st.nframes > f.numFrames {
		st.nframes = f.numFrames
	}
	for _, fc := range f.frames {
		if fc.data == nil && fc.isIDAT {
			fc.data = f.idat
		}
	}
	st.Rewind()
	return st, nil
}

// Size returns the canvas size.
func (st *Stepper) Size() (w, h int) { return st.w, st.h }

// LoopCount is Animation.LoopCount.
func (st *Stepper) LoopCount() int { return st.f.numPlays }

// KeepsPrevious reports whether stepping may hold a second canvas (a
// frame after the first is disposed to the previous canvas).
func (st *Stepper) KeepsPrevious() bool {
	for i := 1; i < st.nframes; i++ {
		if st.f.frames[i].dispose == 2 {
			return true
		}
	}
	return false
}

// Rewind restarts at the first frame, keeping the canvas memory.
func (st *Stepper) Rewind() {
	st.i = 0
	st.budget = common.NewFrameBudget(st.o.Limits)
	st.dispose, st.rect = 0, image.Rectangle{}
	st.ended, st.err = false, nil
	if st.canvas != nil {
		clear(st.canvas.Pix)
	}
}

// Release is Rewind that also drops the canvas memory.
func (st *Stepper) Release() {
	st.canvas, st.prev = nil, nil
	st.Rewind()
}

// finish ends the pass after st.i frames; err is the error that stopped
// it, if any (the tail of DecodeAll).
func (st *Stepper) finish(err error) (*image.RGBA, time.Duration, error) {
	f := st.f
	switch {
	case st.i == 0:
		if err == nil {
			err = common.Errorf(common.ErrFormat, "png: no frames")
		}
	case err != nil:
	case f.err != nil:
		err = f.err
	case st.i < f.numFrames && f.truncated:
		err = common.Errorf(common.ErrTruncated, "png: %d of %d frames", st.i, f.numFrames)
	}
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
	f, i := st.f, st.i
	if i >= st.nframes {
		return st.finish(nil)
	}
	fc := f.frames[i]
	if len(fc.data) == 0 {
		if fc.truncated || f.truncated {
			return st.finish(common.Errorf(common.ErrTruncated, "png: frame %d has no data", i))
		}
		return st.finish(nil)
	}
	if err := st.budget.Take(st.w, st.h); err != nil {
		return st.finish(err)
	}
	m, err := decodeImage(&f.hdr, f, fc.data, fc.w, fc.h, fc.truncated, &st.o)
	if m == nil {
		return st.finish(err)
	}
	if st.canvas == nil {
		st.canvas = image.NewRGBA(image.Rect(0, 0, st.w, st.h))
	}
	canvas := st.canvas
	// the disposal of the frame the canvas shows
	switch st.dispose {
	case 1:
		common.ClearRect(canvas, st.rect)
	case 2:
		common.CopyRect(canvas, st.prev, st.rect)
	}
	dispose := fc.dispose
	if i == 0 && dispose == 2 {
		dispose = 1
	}
	if dispose == 2 {
		if st.prev == nil {
			st.prev = common.CloneRGBA(canvas)
		} else {
			copy(st.prev.Pix, canvas.Pix)
		}
	}
	blend := fc.blend == 1
	if i == 0 {
		blend = false
	}
	drawFrame(canvas, m, fc.x, fc.y, blend)
	den := fc.delayDen
	if den == 0 {
		den = 100
	}
	delay := time.Duration(int64(fc.delayNum) * int64(time.Second) / int64(den))
	st.i++
	if err != nil {
		st.ended, st.err = true, err
		return canvas, delay, err
	}
	st.dispose = dispose
	st.rect = image.Rect(fc.x, fc.y, fc.x+fc.w, fc.y+fc.h)
	return canvas, delay, nil
}
