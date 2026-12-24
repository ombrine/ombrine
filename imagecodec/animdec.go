package imagecodec

import (
	"image"
	"time"

	"browser/imagecodec/internal/common"
	"browser/imagecodec/internal/gif"
	"browser/imagecodec/internal/png"
	"browser/imagecodec/internal/webp"
)

// AnimDecoder decodes the frames of an animated image one at a time: the
// incremental form of DecodeAll, for callers that do not want every
// composed frame in memory. Frames come in order, composed onto one
// canvas that the decoder owns; Rewind starts the animation again.
//
// The frames, their delays, the loop count and the final error are those
// DecodeAllBytes returns for the same data and options (the limits bound
// each pass over the frames as they bound DecodeAll). GIF, APNG and
// animated WebP are decoded step by step; any other image is decoded at
// once on the first Next and its frames handed out one by one.
//
// An AnimDecoder is not safe for concurrent use.
type AnimDecoder struct {
	st     stepper
	format string
	w, h   int
	dead   error // a decoder panic ended it
}

type stepper interface {
	Next() (*image.RGBA, time.Duration, error)
	Rewind()
	Release()
	Size() (w, h int)
	LoopCount() int
	KeepsPrevious() bool
}

// NewAnimDecoder parses the structure of data without decoding pixels.
// It fails where DecodeAllBytes returns no animation at all (unknown
// format, unusable headers, a canvas over the limits); a broken first
// frame is only found by Next.
func NewAnimDecoder(data []byte, o Options) (d *AnimDecoder, format string, err error) {
	defer guard(&err)
	o = o.Norm()
	if int64(len(data)) > o.Limits.MaxInputBytes {
		return nil, "", common.Errorf(ErrLimit, "input larger than %d bytes", o.Limits.MaxInputBytes)
	}
	format = Sniff(data)
	if format == "" {
		return nil, "", unknownFormat(data)
	}
	var st stepper
	switch format {
	case FormatGIF:
		s, err := gif.NewStepper(data, o)
		if err != nil {
			return nil, format, err
		}
		st = s
	case FormatPNG:
		s, err := png.NewStepper(data, o)
		if err != nil {
			return nil, format, err
		}
		if s != nil {
			st = s
		}
	case FormatWebP:
		s, err := webp.NewStepper(data, o)
		if err != nil {
			return nil, format, err
		}
		if s != nil {
			st = s
		}
	}
	if st == nil {
		// not an animation format (or a still image): all frames at once
		cfg, err := codecs[format].config(data, o)
		if err != nil {
			return nil, format, err
		}
		st = &eagerStepper{data: data, o: o, format: format, w: cfg.Width, h: cfg.Height, loop: -1}
	}
	d = &AnimDecoder{st: st, format: format}
	d.w, d.h = st.Size()
	return d, format, nil
}

// Format returns the format name.
func (d *AnimDecoder) Format() string { return d.format }

// Width returns the canvas width.
func (d *AnimDecoder) Width() int { return d.w }

// Height returns the canvas height.
func (d *AnimDecoder) Height() int { return d.h }

// Stepwise reports whether frames are decoded one at a time (false: the
// image is decoded as a whole by the first Next and kept until Release).
func (d *AnimDecoder) Stepwise() bool {
	_, eager := d.st.(*eagerStepper)
	return !eager
}

// LoopCount is Animation.LoopCount. It is final once Next has returned
// the end of the animation (an animated WebP may carry it anywhere before
// that).
func (d *AnimDecoder) LoopCount() int { return d.st.LoopCount() }

// CanvasBytes is the pixel memory a stepwise decoder holds while it is
// between frames: the canvas and, for an animation with a frame disposed
// to the previous canvas, a saved copy. Release returns it.
func (d *AnimDecoder) CanvasBytes() int64 {
	n := int64(d.w) * int64(d.h) * 4
	if d.st.KeepsPrevious() {
		n *= 2
	}
	return n
}

// Next decodes the next frame and returns the canvas showing it with the
// frame's delay. The canvas belongs to the decoder: it is valid, and must
// not be written, until the next call of Next, Rewind or Release. A nil
// frame ends the animation; err is then the error DecodeAllBytes returns
// with its frames (nil for a complete animation). A frame returned with
// an error (a partial frame of truncated data) is the last one.
func (d *AnimDecoder) Next() (frame *image.RGBA, delay time.Duration, err error) {
	if d.dead != nil {
		return nil, 0, d.dead
	}
	defer func() {
		if !recoverPanics {
			return
		}
		if r := recover(); r != nil {
			// the stepper's state is unknown: no more frames
			d.dead = common.Errorf(ErrFormat, "decoder panic: %v", r)
			frame, delay, err = nil, 0, d.dead
		}
	}()
	return d.st.Next()
}

// Rewind makes Next start again at the first frame. The canvas memory is
// kept for the next pass.
func (d *AnimDecoder) Rewind() {
	if d.dead == nil {
		d.st.Rewind()
	}
}

// Release is Rewind that also drops the canvas memory (CanvasBytes); the
// decoder stays usable.
func (d *AnimDecoder) Release() {
	if d.dead == nil {
		d.st.Release()
	}
}

// eagerStepper hands out the frames of DecodeAllBytes: for formats
// without a stepwise decoder and for still images.
type eagerStepper struct {
	data   []byte
	o      Options
	format string
	w, h   int
	loop   int
	a      *Animation
	err    error
	done   bool // decoded
	i      int
}

func (s *eagerStepper) Size() (int, int)    { return s.w, s.h }
func (s *eagerStepper) LoopCount() int      { return s.loop }
func (s *eagerStepper) KeepsPrevious() bool { return false }
func (s *eagerStepper) Rewind()             { s.i = 0 }

func (s *eagerStepper) Release() {
	s.a, s.err, s.done, s.i = nil, nil, false, 0
}

func (s *eagerStepper) Next() (*image.RGBA, time.Duration, error) {
	if !s.done {
		s.a, _, s.err = DecodeAllBytes(s.data, s.o)
		s.done = true
		if s.a != nil {
			s.loop = s.a.LoopCount
		}
	}
	if s.a == nil || s.i >= len(s.a.Frames) {
		return nil, 0, s.err
	}
	f := s.a.Frames[s.i]
	var d time.Duration
	if s.i < len(s.a.Delays) {
		d = s.a.Delays[s.i]
	}
	s.i++
	if s.i == len(s.a.Frames) && s.err != nil {
		return f, d, s.err
	}
	return f, d, nil
}
