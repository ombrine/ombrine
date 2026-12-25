package webp

import (
	"encoding/binary"
	"image"
	"time"

	"browser/imagecodec/internal/common"
)

// Stepper decodes the frames of an animated WebP one at a time, composing
// them on one canvas: the frames, delays and errors are those of
// DecodeAll, in order, without keeping every composed frame. It holds the
// input (frames are decoded from its chunks at each step) and the canvas.
type Stepper struct {
	c  *container
	in info
	o  common.Options

	// state of the pass
	rest        []byte // chunks not looked at yet
	idx         int    // chunks looked at
	frames      int    // frames returned
	loop        int
	budget      *common.FrameBudget
	prevRect    image.Rectangle
	prevDispose bool
	truncNext   bool // the chunk of the frame returned last was cut short
	ended       bool
	err         error

	canvas *image.RGBA
}

// NewStepper parses the container of data (no pixel is decoded). It
// returns nil without an error for a WebP that is not animated (DecodeAll
// then returns the single image), and fails where DecodeAll does before
// looking at frames.
func NewStepper(data []byte, o common.Options) (*Stepper, error) {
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
		return nil, nil
	}
	st := &Stepper{c: c, in: in, o: o}
	st.Rewind()
	return st, nil
}

// Size returns the canvas size.
func (st *Stepper) Size() (w, h int) { return st.in.width, st.in.height }

// LoopCount is Animation.LoopCount as far as the chunks were read: it is
// final when Next has returned the end of the animation.
func (st *Stepper) LoopCount() int { return st.loop }

// KeepsPrevious reports whether stepping may hold a second canvas (WebP
// has no disposal to the previous canvas).
func (st *Stepper) KeepsPrevious() bool { return false }

// Rewind restarts at the first frame, keeping the canvas memory.
func (st *Stepper) Rewind() {
	st.rest, st.idx, st.frames, st.loop = st.c.body, 0, 0, 0
	st.budget = common.NewFrameBudget(st.o.Limits)
	st.prevRect, st.prevDispose, st.truncNext = image.Rectangle{}, false, false
	st.ended, st.err = false, nil
	if st.canvas != nil {
		clear(st.canvas.Pix)
	}
}

// Release is Rewind that also drops the canvas memory.
func (st *Stepper) Release() {
	st.canvas = nil
	st.Rewind()
}

// finish ends the pass: stop is the error that stopped it, trunc reports
// that the chunks ended early (the tail of decodeAnimation).
func (st *Stepper) finish(stop error, trunc bool) (*image.RGBA, time.Duration, error) {
	err := stop
	if err == nil {
		if trunc || st.c.truncated {
			err = common.Errorf(common.ErrTruncated, "webp: file truncated")
		} else if st.frames == 0 {
			err = common.Errorf(common.ErrFormat, "webp: animation without frames")
		}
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
	if st.truncNext {
		return st.finish(nil, true)
	}
	in := st.in
	for {
		ch, rest, ok, trunc := nextChunk(st.rest)
		if !ok {
			return st.finish(nil, trunc)
		}
		st.idx++
		// next reports what follows this chunk when it gave no frame
		next := func() bool {
			if trunc {
				return false
			}
			st.rest = rest
			return true
		}
		if st.idx == 1 {
			if !next() {
				return st.finish(nil, true)
			}
			continue
		}
		if ch.is("ANIM") {
			if len(ch.data) >= 6 {
				st.loop = int(binary.LittleEndian.Uint16(ch.data[4:6]))
			}
			if !next() {
				return st.finish(nil, true)
			}
			continue
		}
		if !ch.is("ANMF") {
			if !next() {
				return st.finish(nil, true)
			}
			continue
		}
		d := ch.data
		if len(d) < 16 {
			if !ch.truncated {
				return st.finish(common.Errorf(common.ErrFormat, "webp: short ANMF"), trunc)
			}
			return st.finish(nil, trunc)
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
			return st.finish(common.Errorf(common.ErrFormat, "webp: frame outside canvas"), trunc)
		}
		fp, _ := findImage(d[16:], 0)
		if !fp.found {
			if !ch.truncated {
				return st.finish(common.Errorf(common.ErrFormat, "webp: ANMF without image"), trunc)
			}
			return st.finish(nil, trunc)
		}
		if err := st.budget.Take(in.width, in.height); err != nil {
			return st.finish(err, trunc)
		}
		m, ferr := decodeImage(fp, st.o, fw, fh)
		if m == nil {
			if ferr == nil {
				ferr = common.Errorf(common.ErrFormat, "webp: frame decode failed")
			}
			return st.finish(ferr, trunc)
		}
		if b := m.Bounds(); b.Dx() != fw || b.Dy() != fh {
			return st.finish(common.Errorf(common.ErrFormat, "webp: frame size mismatch"), trunc)
		}
		if st.canvas == nil {
			st.canvas = image.NewRGBA(image.Rect(0, 0, in.width, in.height))
		}
		canvas := st.canvas
		if st.frames > 0 && st.prevDispose {
			common.ClearRect(canvas, st.prevRect)
		}
		common.DrawNRGBA(canvas, toNRGBA(m), fx, fy, blend)
		st.prevRect = image.Rect(fx, fy, fx+fw, fy+fh)
		st.prevDispose = dispose
		st.frames++
		delay := time.Duration(dur) * time.Millisecond
		if ferr != nil {
			st.ended, st.err = true, ferr
			return canvas, delay, ferr
		}
		if trunc {
			st.truncNext = true
		} else {
			st.rest = rest
		}
		return canvas, delay, nil
	}
}
