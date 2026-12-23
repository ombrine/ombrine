// Package av1 is the AV1 video decoder of the media tree: an adapter from
// video.Decoder to browser/imagecodec/av1video (the AVIF AV1 decoder
// extended with inter frames, reference frames and film grain).
//
// It registers itself for media.CodecAV1 (profiles 0-2, 8/10/12-bit).
// Samples are AV1 temporal units in the low-overhead OBU format (MP4 and
// WebM samples); Configure takes the AV1CodecConfigurationRecord (av1C /
// WebM CodecPrivate), whose configOBUs may carry the sequence header.
package av1

import (
	"errors"
	"fmt"
	"sync"

	"browser/imagecodec/av1video"
	"browser/media"
	"browser/media/codec/video"
)

func init() {
	video.Register(media.CodecAV1, func() video.Decoder { return New(video.Options{}) })
	video.RegisterCaps(media.CodecAV1, video.Caps{Profiles: []int{0, 1, 2}, BitDepths: []int{8, 10, 12}})
}

// Decoder decodes one AV1 track. It implements video.Decoder and
// video.Tunable; not safe for concurrent use (one driving goroutine), but
// frames may be released from any goroutine.
type Decoder struct {
	opt       video.Options
	dec       *av1video.Decoder
	cfg       []byte // configOBUs of the last Configure (copied)
	container *media.ColorInfo
	pool      bytePool
}

// New returns a decoder.
func New(o video.Options) *Decoder { return &Decoder{opt: o} }

// SetContainerColor sets the container's colour description (Track.Color:
// MP4 colr, Matroska Colour). Fields the sequence header leaves
// unspecified (code 2) are taken from it.
func (d *Decoder) SetContainerColor(c media.ColorInfo) { d.container = &c }

// SetOptions implements video.Tunable.
func (d *Decoder) SetOptions(o video.Options) {
	d.opt = o
	if d.dec != nil {
		d.dec.Close()
		d.dec = nil
	}
}

func (d *Decoder) decoder() *av1video.Decoder {
	if d.dec == nil {
		maxW, maxH, maxPix := d.opt.Limits()
		th := d.opt.Threads
		if th <= 0 {
			th = video.DefaultThreads()
		}
		d.dec = av1video.New(av1video.Options{
			MaxWidth: maxW, MaxHeight: maxH, MaxPixels: maxPix,
			Threads: th, NoFilmGrain: d.opt.NoFilmGrain,
		})
		if len(d.cfg) > 0 {
			// Already validated by Configure.
			_ = d.dec.SetConfigOBUs(d.cfg)
		}
	}
	return d.dec
}

// Configure implements video.Decoder: cfg is the av1C record (may be
// empty, then the sequence header must come in band).
func (d *Decoder) Configure(cfg []byte, width, height int) (err error) {
	defer video.Guard(&err, nil)
	if len(cfg) == 0 {
		return nil
	}
	rec, err := av1video.ParseConfigRecord(cfg)
	if err != nil {
		return mapErr(err)
	}
	if rec.Profile > 2 {
		return video.Unsupportedf("av1: profile %d", rec.Profile)
	}
	if len(rec.ConfigOBUs) == 0 {
		return nil
	}
	if err := d.decoder().SetConfigOBUs(rec.ConfigOBUs); err != nil {
		// configOBUs without a sequence header are allowed (metadata only).
		if errors.Is(err, av1video.ErrFormat) && d.dec.SequenceInfo() == nil {
			return nil
		}
		return mapErr(err)
	}
	d.cfg = append(d.cfg[:0], rec.ConfigOBUs...)
	return nil
}

// Decode implements video.Decoder.
func (d *Decoder) Decode(s media.Sample) (out []*video.Frame, err error) {
	defer video.Guard(&err, func() {
		for _, f := range out {
			f.Release()
		}
		out = nil
		d.Flush()
	})
	frs, derr := d.decoder().Decode(s.Data)
	for _, f := range frs {
		out = append(out, d.convert(f, s))
	}
	if derr != nil {
		return out, mapErr(derr)
	}
	return out, nil
}

// Flush implements video.Decoder (AV1 has no output reordering).
func (d *Decoder) Flush() []*video.Frame {
	if d.dec != nil {
		d.dec.Reset()
	}
	return nil
}

// Close implements video.Decoder.
func (d *Decoder) Close() {
	if d.dec != nil {
		d.dec.Close()
		d.dec = nil
	}
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, av1video.ErrNeedKeyFrame):
		return fmt.Errorf("%w: %w", video.ErrNeedKeyFrame, err)
	case errors.Is(err, av1video.ErrLimit):
		return fmt.Errorf("%w: %w", video.ErrTooLarge, err)
	case errors.Is(err, av1video.ErrUnsupported):
		return fmt.Errorf("%w: %w", video.ErrUnsupported, err)
	}
	return fmt.Errorf("%w: %w", video.ErrCorrupt, err)
}

func (d *Decoder) convert(f *av1video.Frame, s media.Sample) *video.Frame {
	vf := &video.Frame{
		Width:         f.Width,
		Height:        f.Height,
		DisplayWidth:  f.RenderWidth,
		DisplayHeight: f.RenderHeight,
		BitDepth:      f.BitDepth,
		ChromaShiftX:  f.SubX,
		ChromaShiftY:  f.SubY,
		PTS:           s.PTS,
		Duration:      s.Duration,
		Color: media.ColorInfo{
			Matrix:    media.MatrixCoefficients(f.MatrixCoefficients),
			Primaries: f.ColorPrimaries,
			Transfer:  f.TransferCharacteristics,
			FullRange: f.FullRange,
		},
	}
	if c := d.container; c != nil {
		const unspecified = 2
		if vf.Color.Matrix == media.MatrixUnspecified {
			vf.Color.Matrix = c.Matrix
		}
		if vf.Color.Primaries == unspecified {
			vf.Color.Primaries = c.Primaries
		}
		if vf.Color.Transfer == unspecified {
			vf.Color.Transfer = c.Transfer
		}
	}
	if vf.DisplayWidth == vf.Width && vf.DisplayHeight == vf.Height {
		vf.DisplayWidth, vf.DisplayHeight = 0, 0
	}
	np := 3
	if f.Mono {
		np = 1
	}
	if f.BitDepth == 8 {
		cw, ch := f.PlaneWidth(1), f.PlaneHeight(1)
		ySize := f.Width * f.Height
		cSize := 0
		if np == 3 {
			cSize = cw * ch
		}
		buf := d.pool.get(ySize + 2*cSize)
		vf.Y = buf[:ySize:ySize]
		vf.YStride = f.Width
		to8(vf.Y, f.Width, f.Planes[0], f.Stride[0], f.Width, f.Height)
		if np == 3 {
			vf.U = buf[ySize : ySize+cSize : ySize+cSize]
			vf.V = buf[ySize+cSize : ySize+2*cSize : ySize+2*cSize]
			vf.UVStride = cw
			to8(vf.U, cw, f.Planes[1], f.Stride[1], cw, ch)
			to8(vf.V, cw, f.Planes[2], f.Stride[2], cw, ch)
		}
		f.Release()
		pool := &d.pool
		vf.SetRelease(func() { pool.put(buf) })
		return vf
	}
	sl := func(p int) []uint16 {
		w, h := f.PlaneWidth(p), f.PlaneHeight(p)
		n := (h-1)*f.Stride[p] + w
		return f.Planes[p][:n:n]
	}
	vf.Y16 = sl(0)
	vf.YStride = f.Stride[0]
	if np == 3 {
		vf.U16 = sl(1)
		vf.V16 = sl(2)
		vf.UVStride = f.Stride[1]
	}
	vf.SetRelease(f.Release)
	return vf
}

// to8 narrows w x h 8-bit samples held in uint16s.
func to8(dst []byte, dstStride int, src []uint16, srcStride, w, h int) {
	for y := 0; y < h; y++ {
		s := src[y*srcStride : y*srcStride+w]
		dd := dst[y*dstStride : y*dstStride+w]
		for x, v := range s {
			dd[x] = byte(v)
		}
	}
}

// bytePool recycles 8-bit frame buffers of one size (released frames may
// come back from any goroutine).
type bytePool struct {
	mu   sync.Mutex
	size int
	free [][]byte
}

const maxPooled = 8

func (p *bytePool) get(n int) []byte {
	p.mu.Lock()
	if p.size == n && len(p.free) > 0 {
		b := p.free[len(p.free)-1]
		p.free = p.free[:len(p.free)-1]
		p.mu.Unlock()
		return b
	}
	p.mu.Unlock()
	return make([]byte, n)
}

func (p *bytePool) put(b []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(b) != p.size {
		p.size = len(b)
		p.free = p.free[:0]
	}
	if len(p.free) < maxPooled {
		p.free = append(p.free, b)
	}
}
