package hw

import (
	"errors"
	"fmt"

	"browser/imagecodec/av1video"
	"browser/media"
	"browser/media/codec/video"
)

// AV1Unit is a parsed AV1 temporal unit for backends: the frames with
// their headers (av1video.HeaderParser, the software decoder's own
// parsers) and tile positions, relative to AccessUnit.Data.
type AV1Unit struct {
	TU *av1video.TemporalUnit
}

// av1State validates AV1 temporal units for backends.
type av1State struct {
	p *av1video.HeaderParser
}

func newAV1State(o video.Options) *av1State {
	maxW, maxH, maxPix := o.Limits()
	return &av1State{p: av1video.NewHeaderParser(av1video.Options{MaxWidth: maxW, MaxHeight: maxH, MaxPixels: maxPix})}
}

func (s *av1State) reset() { s.p.Reset() }

// configure takes the av1C record; configOBUs without a sequence header
// are allowed (it then comes in band).
func (s *av1State) configure(cfg []byte) error {
	if len(cfg) == 0 {
		return nil
	}
	rec, err := av1video.ParseConfigRecord(cfg)
	if err != nil {
		return fmt.Errorf("%w: %v", video.ErrCorrupt, err)
	}
	if len(rec.ConfigOBUs) > 0 {
		_ = s.p.SetSequenceHeader(rec.ConfigOBUs) // as the Go decoder: metadata-only configOBUs are fine
	}
	return nil
}

func av1Err(err error) error {
	switch {
	case errors.Is(err, av1video.ErrNeedKeyFrame):
		return fmt.Errorf("%w: %w", video.ErrNeedKeyFrame, err)
	case errors.Is(err, av1video.ErrLimit):
		return fmt.Errorf("%w: %w", video.ErrTooLarge, err)
	case errors.Is(err, av1video.ErrUnsupported):
		return fmt.Errorf("%w: %w", video.ErrUnsupported, err)
	}
	return fmt.Errorf("%w: %w", video.ErrCorrupt, err)
}

// av1Sample validates an AV1 temporal unit for d (decoder.Decode).
func (d *decoder) av1Sample(s media.Sample) (au AccessUnit, w, h, profile, depth int, err error) {
	tu, err := d.av1.p.Parse(s.Data)
	if err != nil {
		err = av1Err(err)
		if !errors.Is(err, video.ErrNeedKeyFrame) {
			d.av1.p.Reset()
		}
		return au, 0, 0, 0, 0, err
	}
	key := false
	for i := range tu.Frames {
		fh := &tu.Frames[i].Header
		if fh.ShowExistingFrame {
			if w == 0 {
				w, h = fh.UpscaledWidth, fh.FrameHeight
			}
			continue
		}
		if fh.FrameType == 0 { // KEY_FRAME
			if !key {
				w, h = fh.UpscaledWidth, fh.FrameHeight
			}
			key = true
		} else if !key {
			w, h = fh.UpscaledWidth, fh.FrameHeight
		}
	}
	if seq := tu.Seq; seq != nil {
		profile, depth = seq.Profile, seq.BitDepth
		c := media.ColorInfo{Matrix: media.MatrixCoefficients(seq.MatrixCoefficients), Primaries: seq.ColorPrimaries,
			Transfer: seq.TransferCharacteristics, FullRange: seq.ColorRange}
		if ct := d.container; ct != nil {
			const unspecified = 2
			if c.Matrix == media.MatrixUnspecified {
				c.Matrix = ct.Matrix
			}
			if c.Primaries == unspecified {
				c.Primaries = ct.Primaries
			}
			if c.Transfer == unspecified {
				c.Transfer = ct.Transfer
			}
		}
		d.color, d.hasColor = c, true
	}
	au = AccessUnit{Data: s.Data, PTS: s.PTS, Dur: s.Duration, Key: key, NewSequence: key || tu.NewSequence, AV1: &AV1Unit{TU: tu}}
	return au, w, h, profile, depth, nil
}
