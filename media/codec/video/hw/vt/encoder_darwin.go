//go:build darwin && !ios

package vt

import (
	"errors"
	"fmt"

	"browser/media/codec/video"
	"browser/media/codec/video/h264syntax"
	"browser/media/codec/video/hw"
	vtb "browser/platform/darwin/vt"
)

// encoder adapts a vtb.Encoder to video.Encoder (Annex B output, SPS and
// PPS before every IDR).
type encoder struct {
	g     guard
	accel hw.Accel
	cfg   video.EncoderConfig
	vt    *vtb.Encoder
	out   video.EncodedFrame
	buf   []byte
}

func (e *encoder) Configure(c video.EncoderConfig) error {
	f, err := hw.ParseH264Fmtp(c.Fmtp)
	if err != nil {
		return err
	}
	if c.FPS <= 0 {
		c.FPS = 30
	}
	if c.StartBitrate <= 0 {
		c.StartBitrate = c.Width * c.Height * 3
	}
	e.cfg = c
	return e.g.do(func() error {
		if e.vt != nil {
			e.vt.Close()
			e.vt = nil
		}
		v, err := vtb.NewEncoder(vtb.EncoderConfig{
			Width: c.Width, Height: c.Height, FPS: c.FPS, Bitrate: c.StartBitrate,
			RequireHardware:     e.accel == hw.AccelHardware,
			DisableHardware:     e.accel == hw.AccelSoftware,
			ConstrainedBaseline: f.ConstrainedBaseline,
			MaxSliceBytes:       c.MaxNALSize,
			LowLatency:          true,
		})
		if err != nil {
			return fmt.Errorf("%w: %v", video.ErrUnsupported, err)
		}
		if c.TemporalLayers > 1 {
			v.Close()
			return fmt.Errorf("%w: temporal layers", video.ErrUnsupported)
		}
		e.vt = v
		return nil
	})
}

func (e *encoder) Encode(f *video.Frame, forceKey bool) (*video.EncodedFrame, error) {
	if err := video.CheckI420(f, e.cfg.Width, e.cfg.Height); err != nil {
		return nil, err
	}
	var res []vtb.Encoded
	err := e.g.do(func() error {
		if e.vt == nil {
			return errors.New("vt: encoder not configured")
		}
		var err error
		res, err = e.vt.Encode(f.Y, f.U, f.V, f.YStride, f.UVStride, f.PTS, forceKey)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", video.ErrCorrupt, err)
	}
	if len(res) == 0 {
		return nil, nil
	}
	// One output per input frame (no reordering); keep the last if the
	// session ever emits more.
	r := res[len(res)-1]
	e.buf = e.buf[:0]
	if r.Key {
		for _, p := range r.ParamSets {
			e.buf = h264syntax.AppendAnnexB(e.buf, p)
		}
	}
	nals, err := h264syntax.SplitAVCC(nil, r.Data, 4, h264syntax.Limits{})
	if err != nil {
		return nil, fmt.Errorf("%w: vt output: %v", video.ErrCorrupt, err)
	}
	e.buf = h264syntax.AppendAnnexB(e.buf, nals...)
	e.out = video.EncodedFrame{Data: e.buf, Key: r.Key, PTS: r.PTS, Width: e.cfg.Width, Height: e.cfg.Height}
	return &e.out, nil
}

func (e *encoder) SetRates(bitrate int, fps float64) {
	e.g.do(func() error {
		if e.vt != nil {
			return e.vt.SetBitrate(bitrate)
		}
		return nil
	})
}

func (e *encoder) Close() {
	e.g.do(func() error {
		if e.vt != nil {
			e.vt.Close()
			e.vt = nil
		}
		return nil
	})
}
