package hw

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
)

// H264Fmtp is the parsed H.264 SDP format (RFC 6184 / RFC 7742).
type H264Fmtp struct {
	ProfileIDC        int
	ConstraintBits    uint8
	LevelIDC          int
	PacketizationMode int
	LevelAsymmetry    bool
	// ConstrainedBaseline: the receiver asked for a stream a Constrained
	// Baseline decoder can play (42e0xx, 42c0xx, 4de0xx, 58e0xx...).
	ConstrainedBaseline bool
}

// ParseH264Fmtp reads profile-level-id, packetization-mode and
// level-asymmetry-allowed. Missing profile-level-id means 42001f
// (Baseline 3.1, RFC 6184 default).
func ParseH264Fmtp(fmtp map[string]string) (H264Fmtp, error) {
	f := H264Fmtp{ProfileIDC: 66, LevelIDC: 31}
	for k, v := range fmtp {
		switch strings.ToLower(k) {
		case "profile-level-id":
			if len(v) != 6 {
				return f, fmt.Errorf("%w: profile-level-id %q", video.ErrUnsupported, v)
			}
			n, err := strconv.ParseUint(v, 16, 32)
			if err != nil {
				return f, fmt.Errorf("%w: profile-level-id %q", video.ErrUnsupported, v)
			}
			f.ProfileIDC, f.ConstraintBits, f.LevelIDC = int(n>>16), uint8(n>>8), int(n&0xff)
		case "packetization-mode":
			m, err := strconv.Atoi(v)
			if err != nil || m < 0 || m > 2 {
				return f, fmt.Errorf("%w: packetization-mode %q", video.ErrUnsupported, v)
			}
			f.PacketizationMode = m
		case "level-asymmetry-allowed":
			f.LevelAsymmetry = v == "1"
		}
	}
	cs0, cs1 := f.ConstraintBits&0x80 != 0, f.ConstraintBits&0x40 != 0
	switch f.ProfileIDC {
	case 66:
		f.ConstrainedBaseline = cs1
	case 77, 88:
		f.ConstrainedBaseline = cs0 && cs1
	}
	return f, nil
}

// NewEncoder returns a video.Encoder for codec from the best backend that
// encodes it (hardware first, then OS software, then pure Go). The
// encoder switches to the next backend after repeated failures. It never
// returns nil; Configure fails when no backend can serve the
// configuration. The result also implements RecoveryRequester and
// SpeedSetter.
func NewEncoder(codec string) video.Encoder {
	return &encoder{codec: codec, speed: SpeedAuto}
}

// RecoveryRequester is implemented by encoders that can repair a loss the
// sender learnt about (RTCP NACK/PLI with a known last-good frame) more
// cheaply than with a key frame: the next frame predicts only from a
// long-term reference (the VP8 golden frame) that the receiver still
// holds. The hw wrapper forwards it, or forces a key frame when the
// backend has no such reference.
type RecoveryRequester interface {
	RequestRecovery()
}

// SpeedSetter is implemented by encoders with a speed/quality trade-off:
// SpeedAuto (negative) lets the encoder adapt to the CPU time it takes,
// 0 is the best quality and SpeedFastest the lowest CPU use. The hw
// wrapper forwards it to backends that implement it (and re-applies it
// after switching backends); others ignore it.
type SpeedSetter interface {
	SetSpeed(speed int)
}

// Speed values for SpeedSetter.
const (
	SpeedAuto    = -1
	SpeedFastest = 3
)

type encoder struct {
	codec     string
	be        video.Encoder
	cand      candidate
	failed    map[string]bool
	transient map[string]int // transient open failures (ErrTransient) by the same key
	cfg       video.EncoderConfig
	fmtp      H264Fmtp
	hasCfg    bool
	rate      int
	fps       float64

	val       *h264.Validator
	sps, pps  []byte
	nals      []h264.NAL
	out       video.EncodedFrame
	buf       []byte
	errs      int
	forceNext bool
	speed     int
	only      string // NewEncoderFor: one backend
	onlyAccel Accel
}

func (e *encoder) Configure(c video.EncoderConfig) (err error) {
	defer func() {
		if r := recover(); r != nil {
			e.drop(true)
			err = fmt.Errorf("%w: encoder internal error: %v", video.ErrCorrupt, r)
		}
	}()
	// Per-backend size limits are checked when choosing the backend
	// (Capability.encodeFits); this is only the media-wide bound.
	if c.Width < 1 || c.Height < 1 || c.Width > media.MaxVideoWidth || c.Height > media.MaxVideoHeight {
		return fmt.Errorf("%w: encode size %dx%d", video.ErrUnsupported, c.Width, c.Height)
	}
	if c.FPS < 0 || c.FPS > 240 || c.StartBitrate < 0 || c.MaxBitrate < 0 || c.MinBitrate < 0 {
		return fmt.Errorf("%w: encoder rates", video.ErrUnsupported)
	}
	if c.TemporalLayers < 1 {
		c.TemporalLayers = 1
	}
	if c.TemporalLayers > 3 {
		return fmt.Errorf("%w: %d temporal layers", video.ErrUnsupported, c.TemporalLayers)
	}
	if e.codec == media.CodecH264 {
		f, err := ParseH264Fmtp(c.Fmtp)
		if err != nil {
			return err
		}
		e.fmtp = f
		if f.PacketizationMode == 0 && c.MaxNALSize == 0 {
			c.MaxNALSize = 1200
		}
	}
	e.cfg, e.hasCfg = c, true
	e.val = h264.NewValidator(h264.Limits{})
	e.forceNext = true
	if e.be != nil {
		if (!c.NoPlatform || e.cand.cap.Accel == AccelGo) && e.cand.cap.encodeFits(c.Width, c.Height) && c.TemporalLayers <= max(1, e.cand.cap.MaxTemporalLayers) &&
			(c.MaxNALSize == 0 || e.cand.cap.SliceSizeLimit) {
			if err := e.be.Configure(c); err == nil {
				return nil
			}
		}
		e.drop(false)
	}
	return e.open()
}

func (e *encoder) open() error {
	var lastErr error
	for _, c := range restrict(candidates(e.codec, true, true), e.only, e.onlyAccel) {
		key := c.b.Name() + "/" + c.cap.Accel.String()
		if e.cfg.NoPlatform && c.cap.Accel != AccelGo {
			continue // the per-site policy forbids hardware/OS codecs
		}
		if e.failed[key] || !c.cap.encodeFits(e.cfg.Width, e.cfg.Height) {
			continue
		}
		if e.cfg.TemporalLayers > max(1, c.cap.MaxTemporalLayers) {
			continue
		}
		if e.cfg.MaxNALSize > 0 && !c.cap.SliceSizeLimit {
			continue
		}
		be, err := func() (be video.Encoder, err error) {
			defer func() {
				if r := recover(); r != nil {
					be, err = nil, fmt.Errorf("%w: %v", video.ErrUnsupported, r)
				}
			}()
			be, err = c.b.NewEncoder(c.cap)
			if err == nil {
				if err = be.Configure(e.cfg); err != nil {
					be.Close()
					be = nil
				}
			}
			return be, err
		}()
		if err != nil {
			lastErr = err
			if errors.Is(err, ErrTransient) && e.transient[key] < maxTransient {
				if e.transient == nil {
					e.transient = map[string]int{}
				}
				e.transient[key]++
				continue
			}
			if e.failed == nil {
				e.failed = map[string]bool{}
			}
			e.failed[key] = true
			continue
		}
		e.be, e.cand = be, c
		if e.rate > 0 {
			be.SetRates(e.rate, e.fps)
		}
		if s, ok := be.(SpeedSetter); ok && e.speed != SpeedAuto {
			s.SetSpeed(e.speed)
		}
		return nil
	}
	if lastErr == nil && e.cfg.NoPlatform && len(restrict(candidates(e.codec, true, false), e.only, e.onlyAccel)) > 0 {
		return fmt.Errorf("%w (%s encoder)", video.ErrPlatformNotAllowed, e.codec)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%w: no backend encodes %s at %dx%d with %d temporal layers", video.ErrUnsupported,
			e.codec, e.cfg.Width, e.cfg.Height, e.cfg.TemporalLayers)
	}
	return lastErr
}

// Implementation implements video.ImplementationReporter: the backend
// in use ("" until Configure opened one).
func (e *encoder) Implementation() (string, bool) {
	if e.be == nil {
		return "", false
	}
	return e.cand.b.Name(), e.cand.cap.Accel == AccelHardware
}

func (e *encoder) drop(failed bool) {
	if e.be != nil {
		func() {
			defer func() { recover() }()
			e.be.Close()
		}()
		if failed {
			if e.failed == nil {
				e.failed = map[string]bool{}
			}
			e.failed[e.cand.b.Name()+"/"+e.cand.cap.Accel.String()] = true
		}
	}
	e.be = nil
}

func (e *encoder) SetRates(bitrate int, fps float64) {
	if bitrate < 0 || fps < 0 || fps > 240 {
		return
	}
	e.rate, e.fps = bitrate, fps
	if e.be != nil {
		func() {
			defer func() {
				if recover() != nil {
					e.drop(true)
				}
			}()
			e.be.SetRates(bitrate, fps)
		}()
	}
}

// RequestRecovery implements RecoveryRequester.
func (e *encoder) RequestRecovery() {
	if e.be == nil || e.forceNext {
		return // the next frame is a key frame anyway
	}
	r, ok := e.be.(RecoveryRequester)
	if !ok {
		e.forceNext = true
		return
	}
	func() {
		defer func() {
			if recover() != nil {
				e.drop(true)
				e.forceNext = true
			}
		}()
		r.RequestRecovery()
	}()
}

// SetSpeed implements SpeedSetter.
func (e *encoder) SetSpeed(speed int) {
	if speed < 0 {
		speed = SpeedAuto
	}
	speed = min(speed, SpeedFastest)
	e.speed = speed
	if s, ok := e.be.(SpeedSetter); ok && e.be != nil {
		func() {
			defer func() {
				if recover() != nil {
					e.drop(true)
				}
			}()
			s.SetSpeed(speed)
		}()
	}
}

func (e *encoder) Close() {
	e.drop(false)
	e.hasCfg = false
}

// maxEncodeErrors consecutive failures move the encoder to the next
// backend.
const maxEncodeErrors = 3

func (e *encoder) Encode(f *video.Frame, forceKey bool) (ef *video.EncodedFrame, err error) {
	if !e.hasCfg {
		return nil, errors.New("hw: encoder not configured")
	}
	if err := video.CheckI420(f, e.cfg.Width, e.cfg.Height); err != nil {
		return nil, err
	}
	if e.be == nil {
		if err := e.open(); err != nil {
			return nil, err
		}
		e.forceNext = true
	}
	forceKey = forceKey || e.forceNext
	var res *video.EncodedFrame
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("%w: encoder internal error: %v", video.ErrCorrupt, r)
			}
		}()
		res, err = e.be.Encode(f, forceKey)
	}()
	if err == nil && res != nil {
		err = e.normalize(res, f)
	}
	if err != nil {
		e.errs++
		e.forceNext = true
		if e.errs >= maxEncodeErrors {
			e.errs = 0
			e.drop(true)
		}
		return nil, err
	}
	e.errs = 0
	if res == nil {
		return nil, nil
	}
	e.forceNext = false
	return &e.out, nil
}

// normalize validates backend output and fills e.out.
func (e *encoder) normalize(res *video.EncodedFrame, f *video.Frame) error {
	e.out = *res // PTS from the backend: it may emit frames late
	if e.out.Width == 0 {
		e.out.Width, e.out.Height = e.cfg.Width, e.cfg.Height
	}
	if e.codec != media.CodecH264 {
		if len(res.Data) == 0 || len(res.Data) > media.MaxSampleSize {
			return fmt.Errorf("%w: encoder output size %d", video.ErrCorrupt, len(res.Data))
		}
		return nil
	}
	// Temporal id from SVC prefix NAL units (Media Foundation writes them
	// with temporal layers); they are then stripped by the validator.
	var err error
	e.nals, err = h264.SplitNALs(e.nals, res.Data, h264.AnnexB, 4096, 16<<20)
	if err != nil {
		return fmt.Errorf("%w: encoder output: %v", video.ErrCorrupt, err)
	}
	for _, n := range e.nals {
		if n.Type == h264.NALPrefix && len(n.Data) >= 4 && n.Data[1]&0x80 != 0 && e.out.TemporalID == 0 {
			e.out.TemporalID = int(n.Data[3]>>5) & 7
		}
	}
	au, err := e.val.Parse(res.Data, h264.AnnexB)
	if err != nil || !au.HasPicture() {
		return fmt.Errorf("%w: encoder output does not validate: %v", video.ErrCorrupt, err)
	}
	if au.HasSPS {
		e.sps = append(e.sps[:0], au.SPS.Raw...)
	}
	if au.HasPPS {
		e.pps = append(e.pps[:0], au.PPS.Raw...)
	}
	if e.fmtp.ConstrainedBaseline {
		if au.PPS.EntropyCodingMode || au.PPS.NumSliceGroups > 1 || au.PPS.RedundantPicCntPresent || !au.SPS.FrameMbsOnly {
			return fmt.Errorf("%w: encoder output is not Constrained Baseline", video.ErrCorrupt)
		}
		for i := range au.Slices {
			if t := au.Slices[i].SliceType; t != h264.SliceI && t != h264.SliceP {
				return fmt.Errorf("%w: encoder output is not Constrained Baseline", video.ErrCorrupt)
			}
		}
	}
	e.buf = e.buf[:0]
	if au.IDR && (!au.HasSPS || !au.HasPPS) {
		if len(e.sps) == 0 || len(e.pps) == 0 {
			return fmt.Errorf("%w: IDR without parameter sets", video.ErrCorrupt)
		}
		if !au.HasSPS {
			e.buf = h264.AppendAnnexB(e.buf, e.sps)
		}
		if !au.HasPPS {
			e.buf = h264.AppendAnnexB(e.buf, e.pps)
		}
	}
	e.buf = au.AppendAnnexB(e.buf, false)
	if e.cfg.MaxNALSize > 0 {
		for _, n := range au.NALs {
			if len(n.Data) > e.cfg.MaxNALSize {
				return fmt.Errorf("%w: NAL unit of %d bytes exceeds MaxNALSize %d", video.ErrCorrupt, len(n.Data), e.cfg.MaxNALSize)
			}
		}
	}
	e.out.Data = e.buf
	e.out.Key = au.IDR
	if !au.Reference {
		e.out.Droppable = true
	}
	if res.QP == 0 {
		e.out.QP = au.PPS.PicInitQP + au.Slices[0].SliceQPDelta
	}
	e.out.Width, e.out.Height = au.SPS.Size()
	return nil
}
