//go:build darwin && !ios

package vt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/h264syntax"
	"browser/media/codec/video/hevc"
	"browser/media/codec/video/hw"
	vtb "browser/platform/darwin/vt"
)

func init() { hw.Register(backend{}) }

const callTimeout = 5 * time.Second

var errStuck = errors.New("vt: VideoToolbox call timed out")

// guard runs fn with a deadline. After a timeout the session is marked
// stuck and every later call fails at once (the goroutine is abandoned).
type guard struct {
	mu    sync.Mutex
	stuck bool
}

func (g *guard) do(fn func() error) error {
	g.mu.Lock()
	if g.stuck {
		g.mu.Unlock()
		return errStuck
	}
	g.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("vt: internal error: %v", r)
			}
		}()
		done <- fn()
	}()
	t := time.NewTimer(callTimeout)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		g.mu.Lock()
		g.stuck = true
		g.mu.Unlock()
		return errStuck
	}
}

type backend struct{}

func (backend) Name() string { return "videotoolbox" }

func (backend) Probe() ([]hw.Capability, error) {
	if err := vtb.Load(); err != nil {
		return nil, err
	}
	var caps []hw.Capability
	add := func(codec string, profiles []int, hwOK bool) {
		c := hw.Capability{Codec: codec, Profiles: profiles, BitDepths: []int{8}, MaxWidth: 4096, MaxHeight: 2304,
			Framing: hw.FramingAVCC, DecodeOrder: true, LowLatency: true, Interlaced: codec == media.CodecH264}
		if hwOK {
			c.Accel = hw.AccelHardware
			caps = append(caps, c)
		}
		c.Accel = hw.AccelSoftware
		caps = append(caps, c)
	}
	add(media.CodecH264, []int{66, 77, 100}, vtb.HardwareDecodeSupported(vtb.H264))
	if vtb.HEVCSupported() {
		add(media.CodecHEVC, []int{1}, vtb.HardwareDecodeSupported(vtb.HEVC))
	}
	enc := hw.Capability{Codec: media.CodecH264, Encode: true, Profiles: []int{66}, MaxWidth: 4096, MaxHeight: 2304,
		MaxTemporalLayers: 1, SliceSizeLimit: vtb.SliceSizeLimitSupported(), LowLatency: true}
	// Hardware encoders may refuse small frames: find the smallest of a
	// few common sizes that opens.
	for _, sz := range [][2]int{{128, 96}, {176, 144}, {320, 240}, {640, 360}, {640, 480}, {1280, 720}} {
		e, err := vtb.NewEncoder(vtb.EncoderConfig{Width: sz[0], Height: sz[1], FPS: 30, Bitrate: 1_000_000, RequireHardware: true})
		if err != nil {
			continue
		}
		e.Close()
		c := enc
		c.Accel = hw.AccelHardware
		if sz[0] > 128 {
			c.MinWidth, c.MinHeight = sz[0], sz[1]
		}
		caps = append(caps, c)
		break
	}
	enc.Accel = hw.AccelSoftware
	caps = append(caps, enc)
	return caps, nil
}

func (backend) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	d := &decoder{codec: cfg.Codec, accel: c.Accel, lowLatency: cfg.LowLatency, pps: map[int][]byte{}, pts: map[uint64]time.Duration{}}
	if cfg.SPS != nil {
		x0, y0, x1, y1 := cfg.SPS.CropRect()
		d.crop = [4]int{x0, y0, x1 - x0, y1 - y0}
	} else if cfg.Width > 0 {
		d.crop = [4]int{0, 0, cfg.Width, cfg.Height}
	}
	if cfg.Codec != media.CodecH264 && cfg.Codec != media.CodecHEVC {
		return nil, video.ErrUnsupported
	}
	if cfg.Codec == media.CodecH264 {
		d.addParamSets(cfg.ParamSets)
	}
	// HEVC parameter sets arrive in band with the first access unit; the
	// session opens on the first Decode.
	return d, nil
}

func (backend) NewEncoder(c hw.Capability) (video.Encoder, error) {
	if c.Codec != media.CodecH264 {
		return nil, video.ErrUnsupported
	}
	return &encoder{accel: c.Accel}, nil
}

// decoder adapts a vtb.Decoder.
type decoder struct {
	g          guard
	codec      string
	accel      hw.Accel
	lowLatency bool
	vt         *vtb.Decoder
	crop       [4]int // visible rectangle (x, y, w, h) when known

	// Parameter sets: H.264 active SPS and PPS by id; HEVC VPS/SPS/PPS.
	sps, vps []byte
	pps      map[int][]byte
	dirty    bool

	nextID uint64
	pts    map[uint64]time.Duration
	out    []*video.Frame
	err    error
	buf    []byte
	held   *heldField
}

func (d *decoder) addParamSets(ps [][]byte) {
	for _, p := range ps {
		if len(p) < 2 {
			continue
		}
		if d.codec == media.CodecH264 {
			switch p[0] & 0x1f {
			case h264syntax.NALSPS:
				if !bytes.Equal(d.sps, p) {
					d.sps = append([]byte(nil), p...)
					d.pps = map[int][]byte{} // PPS of an older SPS are dropped
					d.dirty = true
				}
			case h264syntax.NALPPS:
				// The hw gate has parsed and checked it already; only
				// the ids are needed here.
				id, sid, err := h264syntax.PPSRefSPSID(p)
				if err != nil || len(d.sps) < 2 || len(d.pps) >= 256 {
					continue
				}
				if s, err := h264syntax.ParseSPS(d.sps, h264syntax.Limits{}); err != nil || s.ID != sid {
					continue
				}
				if !bytes.Equal(d.pps[id], p) {
					d.pps[id] = append([]byte(nil), p...)
					d.dirty = true
				}
			}
			continue
		}
		switch hevc.NALType(p) {
		case hevc.NALVPS:
			if !bytes.Equal(d.vps, p) {
				d.vps, d.dirty = append([]byte(nil), p...), true
			}
		case hevc.NALSPS:
			if !bytes.Equal(d.sps, p) {
				d.sps, d.dirty = append([]byte(nil), p...), true
				d.pps = map[int][]byte{}
			}
		case hevc.NALPPS:
			id, _, err := hevc.ParsePPSIDs(p)
			if err == nil && len(d.pps) < 64 && !bytes.Equal(d.pps[id], p) {
				d.pps[id], d.dirty = append([]byte(nil), p...), true
			}
		}
	}
}

func (d *decoder) paramList() [][]byte {
	var l [][]byte
	if d.codec == media.CodecHEVC {
		if d.vps == nil {
			return nil
		}
		l = append(l, d.vps)
	}
	if d.sps == nil || len(d.pps) == 0 {
		return nil
	}
	l = append(l, d.sps)
	for i := 0; i < 256; i++ {
		if p, ok := d.pps[i]; ok {
			l = append(l, p)
		}
	}
	return l
}

// toAVCC converts an HEVC Annex B access unit to 4-byte lengths, taking
// the parameter sets out.
func (d *decoder) hevcToAVCC(data []byte) ([]byte, error) {
	nals, err := h264syntax.SplitAnnexB(nil, data, h264syntax.Limits{})
	if err != nil {
		return nil, err
	}
	d.buf = d.buf[:0]
	var params [][]byte
	for _, n := range nals {
		switch t := hevc.NALType(n); {
		case t == hevc.NALVPS || t == hevc.NALSPS || t == hevc.NALPPS:
			params = append(params, n)
		default:
			d.buf = binary.BigEndian.AppendUint32(d.buf, uint32(len(n)))
			d.buf = append(d.buf, n...)
		}
	}
	d.addParamSets(params)
	return d.buf, nil
}

// Field pictures: VideoToolbox wants both fields of a frame in one sample
// (as MP4 stores them). A lone first field is held until its complementary
// field arrives; anything else flushes it on its own.
type heldField struct {
	data     []byte
	pts, dur time.Duration
	frameNum int
	bottom   bool
}

func singleField(a *h264.AccessUnit) (field, bottom bool, frameNum int) {
	if a == nil || len(a.Slices) == 0 || !a.Slices[0].FieldPic {
		return false, false, 0
	}
	b := a.Slices[0].BottomField
	for i := range a.Slices {
		if a.Slices[i].BottomField != b {
			return false, false, 0 // already a field pair
		}
	}
	return true, b, a.Slices[0].FrameNum
}

func (d *decoder) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	if d.codec == media.CodecH264 {
		field, bottom, fn := singleField(au.H264)
		if h := d.held; h != nil {
			d.held = nil
			if field && bottom != h.bottom && fn == h.frameNum {
				merged := *au
				merged.Data = append(h.data, au.Data...)
				merged.PTS, merged.Dur = h.pts, h.dur
				return d.decode(&merged)
			}
			out, err := d.decode(&hw.AccessUnit{Data: h.data, PTS: h.pts, Dur: h.dur})
			if err != nil {
				return out, err
			}
			more, err := d.Decode(au)
			return append(out, more...), err
		}
		if field {
			if len(au.ParamSets) > 0 {
				d.addParamSets(au.ParamSets)
			}
			d.held = &heldField{data: append([]byte(nil), au.Data...), pts: au.PTS, dur: au.Dur, frameNum: fn, bottom: bottom}
			return nil, nil
		}
	}
	return d.decode(au)
}

func (d *decoder) decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	data := au.Data
	if d.codec == media.CodecHEVC {
		b, err := d.hevcToAVCC(data)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", video.ErrCorrupt, err)
		}
		data = b
	} else if len(au.ParamSets) > 0 {
		d.addParamSets(au.ParamSets)
	}
	if len(data) == 0 {
		return nil, nil
	}
	d.out, d.err = nil, nil
	err := d.g.do(func() error {
		if d.vt == nil || d.dirty {
			ps := d.paramList()
			if ps == nil {
				return fmt.Errorf("%w: no parameter sets", video.ErrCorrupt)
			}
			if d.vt == nil {
				v, err := vtb.NewDecoder(codecOf(d.codec), ps, vtb.DecoderOptions{
					RequireHardware: d.accel == hw.AccelHardware,
					DisableHardware: d.accel == hw.AccelSoftware,
					RealTime:        d.lowLatency,
				}, d.sink)
				if err != nil {
					return fmt.Errorf("%w: %v", video.ErrUnsupported, err)
				}
				d.vt = v
			} else if err := d.vt.SetParameterSets(ps); err != nil {
				return fmt.Errorf("%w: %v", video.ErrUnsupported, err)
			}
			d.dirty = false
		}
		d.nextID++
		if len(d.pts) > 64 {
			clear(d.pts) // ids of frames the decoder dropped
		}
		d.pts[d.nextID] = au.PTS
		if err := d.vt.Decode(data, d.nextID); err != nil {
			return fmt.Errorf("%w: %v", video.ErrCorrupt, err)
		}
		return d.err
	})
	out := d.out
	d.out = nil
	if err != nil {
		if errors.Is(err, errStuck) {
			err = fmt.Errorf("%w: %v", video.ErrUnsupported, err)
		}
		return out, err
	}
	return out, nil
}

// sink copies a decoded picture out of CoreVideo memory (called during
// Decode or Flush).
func (d *decoder) sink(p *vtb.Picture) {
	x, y, w, h := 0, 0, p.Width, p.Height
	if c := d.crop; c[2] > 0 && c[0]+c[2] <= p.Width && c[1]+c[3] <= p.Height && (p.Width != c[2] || p.Height != c[3]) {
		// The buffer has the coded size: apply the SPS cropping.
		x, y, w, h = c[0]&^1, c[1]&^1, c[2], c[3]
	}
	pts := d.pts[p.ID]
	delete(d.pts, p.ID)
	f, err := hw.FrameFromNV12(p.Y[y*p.YStride+x:], p.YStride, p.UV[(y/2)*p.UVStride+x:], p.UVStride, w, h, pts)
	if err != nil {
		d.err = err
		return
	}
	// The session outputs '420v' (video range); if a full-range stream
	// were converted, the VUI colour info set by the hw wrapper would be
	// wrong. Unverified: see TODO.md.
	d.out = append(d.out, f)
}

func codecOf(c string) vtb.Codec {
	if c == media.CodecHEVC {
		return vtb.HEVC
	}
	return vtb.H264
}

func (d *decoder) Drain() []*video.Frame {
	var pre []*video.Frame
	if h := d.held; h != nil {
		d.held = nil
		pre, _ = d.decode(&hw.AccessUnit{Data: h.data, PTS: h.pts, Dur: h.dur})
	}
	d.out = nil
	d.g.do(func() error {
		if d.vt != nil {
			d.vt.Flush()
		}
		return nil
	})
	out := append(pre, d.out...)
	d.out = nil
	return out
}

func (d *decoder) Reset() {
	d.held = nil
	// A new session on the next key frame drops every reference.
	d.g.do(func() error {
		if d.vt != nil {
			d.vt.Close()
			d.vt = nil
		}
		return nil
	})
	clear(d.pts)
}

func (d *decoder) Close() {
	d.g.do(func() error {
		if d.vt != nil {
			d.vt.Close()
			d.vt = nil
		}
		return nil
	})
}
