package hw

import (
	"errors"
	"fmt"
	"sort"
	"sync"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
)

// Fallback decoders for codecs we also decode in Go (VP9, AV1), used when
// no hardware path exists or it fails. hw/all installs them.
var (
	fbMu      sync.RWMutex
	fallbacks = map[string]func(video.Options) video.Decoder{}
)

// SetFallback registers the Go decoder used for codec when no backend
// takes the stream.
func SetFallback(codec string, f func(video.Options) video.Decoder) {
	fbMu.Lock()
	fallbacks[codec] = f
	fbMu.Unlock()
}

func fallbackFor(codec string) func(video.Options) video.Decoder {
	fbMu.RLock()
	defer fbMu.RUnlock()
	return fallbacks[codec]
}

// validatedCodecs are the codecs whose input this package can validate
// before it reaches OS code (VP9: the Go decoder's header parser). Others
// (AV1 until its pre-parser exists) are decoded by the Go fallback only.
var validatedCodecs = map[string]bool{media.CodecH264: true, media.CodecHEVC: true, media.CodecVP9: true, media.CodecAV1: true}

// DecoderOptions are the per-stream settings of NewDecoder.
type DecoderOptions struct {
	Options    video.Options
	LowLatency bool // WebRTC: minimal output delay (also set by Options.LowLatency)
	// Backend and Accel restrict the decoder to one backend (and
	// acceleration; AccelUnknown = any), with no Go fallback: the media
	// helper's side of a proxied decoder (isolate.go).
	Backend string
	Accel   Accel
}

// NewDecoder returns a video.Decoder for codec backed by the best
// backend (chosen at the first key frame) and the Go fallback. It fails
// only when nothing can possibly decode the codec.
func NewDecoder(codec string, o DecoderOptions) (video.Decoder, error) {
	if o.Backend != "" {
		if !validatedCodecs[codec] || len(restrict(candidates(codec, false, true), o.Backend, o.Accel)) == 0 {
			return nil, fmt.Errorf("%w: backend %s does not decode %q", video.ErrUnsupported, o.Backend, codec)
		}
		d := &decoder{codec: codec, llFixed: o.LowLatency, needKey: true, only: o.Backend, onlyAccel: o.Accel}
		d.SetOptions(o.Options)
		return d, nil
	}
	if !validatedCodecs[codec] {
		if fb := fallbackFor(codec); fb != nil {
			return fb(o.Options), nil
		}
		return nil, fmt.Errorf("%w: no decoder for %q", video.ErrUnsupported, codec)
	}
	if o.Options.NoPlatform && goDecoded(codec) {
		return fallbackFor(codec)(o.Options), nil // per-site policy: Go only
	}
	if len(candidates(codec, false, true)) == 0 {
		if fb := fallbackFor(codec); fb != nil && goDecoded(codec) {
			// No backend (or the policy turned them off): the Go decoder.
			return fb(o.Options), nil
		}
		if fallbackFor(codec) == nil {
			return nil, fmt.Errorf("%w: no hardware or OS decoder for %q", video.ErrUnsupported, codec)
		}
	}
	d := &decoder{codec: codec, llFixed: o.LowLatency, needKey: true}
	d.SetOptions(o.Options)
	return d, nil
}

// decoder adapts a backend Decoder to video.Decoder.
type decoder struct {
	codec      string
	opts       video.Options
	lowLatency bool // llFixed or opts.LowLatency
	llFixed    bool // DecoderOptions.LowLatency
	container  *media.ColorInfo

	cfg    []byte
	format h264.Format
	val    *h264.Validator
	hevc   *hevcState
	vp9    *vp9State
	av1    *av1State

	be        Decoder
	cand      candidate
	failed    map[string]bool // backend name + accel that failed for this stream
	transient map[string]int  // transient open failures (ErrTransient) by the same key
	fallback  video.Decoder
	only      string // DecoderOptions.Backend
	onlyAccel Accel

	needKey  bool
	reorder  []*video.Frame
	depth    int
	buf      []byte
	closed   bool
	color    media.ColorInfo
	hasColor bool
}

func (d *decoder) SetOptions(o video.Options) {
	d.opts = o
	// Takes effect when the backend opens (at the next key frame after
	// creation or a backend change).
	d.lowLatency = d.llFixed || o.LowLatency
	maxW, maxH, maxPix := o.Limits()
	// Interlaced streams pass the syntax check; open only picks backends
	// whose capability says they decode them.
	lim := h264.Limits{MaxWidth: maxW, MaxHeight: maxH, MaxPixels: maxPix, AllowInterlaced: true}
	d.val = h264.NewValidator(lim)
	d.hevc = newHEVCState(maxW, maxH, maxPix)
	if d.codec == media.CodecVP9 && d.vp9 == nil {
		// Created once: options set mid-stream must not lose the
		// reference state the headers depend on.
		d.vp9 = newVP9State(o)
	}
	if d.codec == media.CodecAV1 && d.av1 == nil {
		d.av1 = newAV1State(o)
	}
	if d.cfg != nil {
		d.Configure(d.cfg, 0, 0)
	}
	if t, ok := d.fallback.(video.Tunable); ok {
		t.SetOptions(o)
	}
}

func (d *decoder) SetContainerColor(c media.ColorInfo) {
	d.container = &c
	if s, ok := d.fallback.(video.ContainerColorSetter); ok {
		s.SetContainerColor(c)
	}
}

// Configure implements video.Decoder. For H.264 cfg is the avcC record
// (MP4/Matroska); nil means Annex B samples with in-band parameter sets
// (RTP, MPEG-TS). For HEVC cfg is hvcC.
func (d *decoder) Configure(cfg []byte, width, height int) error {
	d.cfg = append(d.cfg[:0], cfg...)
	if d.fallback != nil {
		return d.fallback.Configure(cfg, width, height)
	}
	switch d.codec {
	case media.CodecH264:
		d.format = h264.AnnexB
		if len(cfg) == 0 {
			return nil
		}
		c, err := h264.ParseAVCConfig(cfg)
		if err != nil {
			return fmt.Errorf("%w: %v", video.ErrCorrupt, err)
		}
		if d.format, err = h264.FormatForLengthSize(c.LengthSize); err != nil {
			return fmt.Errorf("%w: %v", video.ErrCorrupt, err)
		}
		if err := d.val.AddParameterSets(append(append([][]byte(nil), c.SPS...), c.PPS...)...); err != nil {
			return mapErr(err)
		}
	case media.CodecHEVC:
		return d.hevc.configure(cfg)
	case media.CodecAV1:
		if d.av1 != nil {
			return d.av1.configure(cfg)
		}
	}
	return nil
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, h264.ErrNeedKeyFrame):
		return video.ErrNeedKeyFrame
	case errors.Is(err, h264.ErrLimit), errors.Is(err, h264.ErrTooManyNALs), errors.Is(err, h264.ErrNALTooLarge):
		return fmt.Errorf("%w: %v", video.ErrTooLarge, err)
	case errors.Is(err, h264.ErrUnsupported):
		return fmt.Errorf("%w: %v", video.ErrUnsupported, err)
	case errors.Is(err, video.ErrCorrupt), errors.Is(err, video.ErrUnsupported), errors.Is(err, video.ErrTooLarge):
		return err
	}
	return fmt.Errorf("%w: %v", video.ErrCorrupt, err)
}

func (d *decoder) Decode(s media.Sample) (out []*video.Frame, err error) {
	defer video.Guard(&err, func() {
		for _, f := range out {
			f.Release()
		}
		out = nil
		d.dropBackend(true)
	})
	if d.closed {
		return nil, errors.New("hw: decoder closed")
	}
	if d.fallback != nil {
		return d.fallback.Decode(s)
	}
	if len(s.Data) == 0 {
		return nil, nil
	}
	if len(s.Data) > media.MaxSampleSize {
		return nil, video.ErrTooLarge
	}
	var au AccessUnit
	var w, h int
	var profile, level, depth int
	var param [][]byte
	newSeq := false
	switch d.codec {
	case media.CodecH264:
		a, err := d.val.Parse(s.Data, d.format)
		if err != nil {
			if errors.Is(err, h264.ErrNeedKeyFrame) {
				d.needKey = true
			}
			return nil, mapErr(err)
		}
		if !a.HasPicture() {
			return nil, nil
		}
		key := a.IDR || (a.NewSequence && a.AllIntra)
		if d.needKey && !key {
			return nil, video.ErrNeedKeyFrame
		}
		sps := a.SPS
		w, h = sps.Size()
		profile, level, depth = sps.ProfileIdc, sps.Level(), sps.BitDepthLuma
		newSeq = a.NewSequence
		// The active SPS and every PPS that refers to it: streams switch
		// between PPS sent once at the start (backends with out-of-band
		// parameter sets need all of them).
		param = [][]byte{sps.Raw}
		for id := 0; id < 256; id++ {
			if p := d.val.PPSByID(id); p != nil && p.SPSID == sps.ID {
				param = append(param, p.Raw)
			}
		}
		au = AccessUnit{PTS: s.PTS, Dur: s.Duration, Key: key, NewSequence: newSeq, H264: a}
		d.depth = sps.ReorderDepth()
		if n := sps.RealTimeReorder(); d.lowLatency && n >= 0 {
			// Real-time streams that cannot reorder (Baseline,
			// Constrained Baseline, POC type 2: Chromium's assumption
			// for WebRTC) are output at once; others wait for the DPB.
			d.depth = min(n, 16)
		}
		if vui := &sps.VUI; sps.VUIPresent && vui.VideoSignalTypePresent {
			d.color = media.ColorInfo{Matrix: 2, Primaries: 2, Transfer: 2, FullRange: vui.VideoFullRange}
			if vui.ColourDescriptionPresent {
				d.color.Matrix = media.MatrixCoefficients(vui.MatrixCoefficients)
				d.color.Primaries, d.color.Transfer = vui.ColourPrimaries, vui.TransferCharacteristics
			}
			d.hasColor = vui.ColourDescriptionPresent || vui.VideoFullRange
		}
	case media.CodecHEVC:
		info, err := d.hevc.parse(s.Data)
		if err != nil {
			if errors.Is(err, video.ErrNeedKeyFrame) {
				d.needKey = true
			}
			return nil, err
		}
		if !info.picture {
			return nil, nil
		}
		if d.needKey && !info.irap {
			return nil, video.ErrNeedKeyFrame
		}
		w, h, profile, level, depth = info.w, info.h, info.profile, info.level, info.bitDepth
		newSeq = info.newSeq
		param = info.params
		d.depth = info.reorder
		au = AccessUnit{PTS: s.PTS, Dur: s.Duration, Key: info.irap, NewSequence: newSeq, Data: info.annexB}
	case media.CodecVP9:
		a, info, err := d.vp9Sample(s)
		if err != nil {
			if errors.Is(err, video.ErrNeedKeyFrame) {
				d.needKey = true
			}
			return nil, err
		}
		if len(a.VP9) == 0 {
			return nil, nil
		}
		if d.needKey && !a.Key {
			return nil, video.ErrNeedKeyFrame
		}
		au, newSeq = a, a.Key
		w, h, profile, level, depth = info.w, info.h, info.profile, -1, info.depth
		d.depth = 0
	case media.CodecAV1:
		a, aw, ah, ap, ad, err := d.av1Sample(s)
		if err != nil {
			if errors.Is(err, video.ErrNeedKeyFrame) {
				d.needKey = true
			}
			return nil, err
		}
		if len(a.AV1.TU.Frames) == 0 {
			return nil, nil
		}
		if d.needKey && !a.Key {
			return nil, video.ErrNeedKeyFrame
		}
		au, newSeq = a, a.NewSequence
		w, h, profile, level, depth = aw, ah, ap, -1, ad
		d.depth = 0
	default:
		return nil, video.ErrUnsupported
	}
	maxW, maxH, maxPix := d.opts.Limits()
	if w <= 0 || h <= 0 || w > maxW || h > maxH || w*h > maxPix {
		return nil, fmt.Errorf("%w: %dx%d", video.ErrTooLarge, w, h)
	}
	if d.be != nil && newSeq && !d.cand.cap.fits(w, h) {
		out = append(out, d.drain()...)
		d.dropBackend(false)
	}
	if d.be == nil {
		if !au.Key {
			return out, video.ErrNeedKeyFrame
		}
		cfg := DecoderConfig{Codec: d.codec, Profile: profile, Level: level, BitDepth: depth,
			Width: w, Height: h, ParamSets: param, Config: d.cfg, LowLatency: d.lowLatency, Options: d.opts}
		if au.H264 != nil {
			cfg.SPS = au.H264.SPS
			cfg.CodedWidth, cfg.CodedHeight = au.H264.SPS.CodedSize()
		}
		frames, err := d.open(cfg, &au, param)
		out = append(out, frames...)
		if d.fallback != nil {
			fr, err := d.fallback.Decode(s)
			return append(out, fr...), err
		}
		if err != nil {
			return out, err
		}
		d.needKey = false
		return d.finish(out), nil
	}
	frames, err := d.submit(&au, param)
	out = append(out, frames...)
	if err != nil {
		d.needKey = true
		if d.only == "" && goDecoded(d.codec) {
			// A codec the Go decoder also handles: give up on the backend
			// for this stream (a driver or validation failure mid-stream)
			// and continue in Go from the next key frame.
			out = d.finish(out)
			d.dropBackend(true)
			d.resetParsers()
			return out, err
		}
		return d.finish(out), err
	}
	d.needKey = false
	return d.finish(out), nil
}

// frame builds the backend's input for au.
func (d *decoder) frame(au *AccessUnit, param [][]byte, f Framing) error {
	if au.H264 == nil {
		return nil // HEVC: already Annex B with parameter sets
	}
	d.buf = d.buf[:0]
	switch f {
	case FramingAVCC:
		b, err := au.H264.AppendAVCC(d.buf, 4, true)
		if err != nil {
			return mapErr(err)
		}
		d.buf = b
		if au.NewSequence || au.H264.HasSPS || au.H264.HasPPS {
			au.ParamSets = param
		}
	default:
		d.buf = au.H264.AppendAnnexB(d.buf, true)
	}
	au.Data = d.buf
	return nil
}

func (d *decoder) submit(au *AccessUnit, param [][]byte) ([]*video.Frame, error) {
	if err := d.frame(au, param, d.cand.cap.Framing); err != nil {
		return nil, err
	}
	return d.be.Decode(au)
}

// open tries the candidates in order until one decodes the key frame; then
// the Go fallback, if any.
func (d *decoder) open(cfg DecoderConfig, au *AccessUnit, param [][]byte) ([]*video.Frame, error) {
	var lastErr error
	for _, c := range restrict(candidates(d.codec, false, true), d.only, d.onlyAccel) {
		key := c.b.Name() + "/" + c.cap.Accel.String()
		if d.opts.NoPlatform && c.cap.Accel != AccelGo {
			continue // the per-site policy forbids hardware/OS codecs
		}
		if d.failed[key] || !c.cap.hasProfile(cfg.Profile) || !c.cap.hasBitDepth(cfg.BitDepth) || !c.cap.fits(cfg.Width, cfg.Height) {
			continue
		}
		if c.cap.MaxLevel > 0 && cfg.Level > c.cap.MaxLevel {
			continue
		}
		if cfg.SPS != nil && !cfg.SPS.FrameMbsOnly && !c.cap.Interlaced {
			continue
		}
		cfg.Accel = c.cap.Accel
		be, err := safeNewDecoder(c, cfg)
		if err == nil {
			d.be, d.cand = be, c
			var frames []*video.Frame
			frames, err = d.submit(au, param)
			if err == nil {
				return frames, nil
			}
			for _, f := range frames {
				f.Release()
			}
			d.dropBackend(false)
		}
		lastErr = err
		if errors.Is(err, ErrTransient) && d.transient[key] < maxTransient {
			if d.transient == nil {
				d.transient = map[string]int{}
			}
			d.transient[key]++ // tried again at the next key frame
			continue
		}
		if d.failed == nil {
			d.failed = map[string]bool{}
		}
		d.failed[key] = true
	}
	if fb := fallbackFor(d.codec); fb != nil && d.only == "" {
		d.fallback = fb(d.opts)
		if d.container != nil {
			if s, ok := d.fallback.(video.ContainerColorSetter); ok {
				s.SetContainerColor(*d.container)
			}
		}
		if err := d.fallback.Configure(d.cfg, 0, 0); err != nil {
			return nil, err
		}
		return nil, nil // the caller decodes the sample with the fallback
	}
	if lastErr == nil && d.opts.NoPlatform {
		return nil, fmt.Errorf("%w (%s)", video.ErrPlatformNotAllowed, d.codec)
	}
	if lastErr == nil {
		il := ""
		if cfg.SPS != nil && !cfg.SPS.FrameMbsOnly {
			il = " interlaced"
		}
		lastErr = fmt.Errorf("%w: no backend decodes%s %s profile %d at %dx%d", video.ErrUnsupported, il, d.codec, cfg.Profile, cfg.Width, cfg.Height)
	}
	return nil, lastErr
}

func safeNewDecoder(c candidate, cfg DecoderConfig) (be Decoder, err error) {
	defer func() {
		if r := recover(); r != nil {
			be, err = nil, fmt.Errorf("%w: %s: internal error: %v", video.ErrUnsupported, c.b.Name(), r)
		}
	}()
	return c.b.NewDecoder(c.cap, cfg)
}

// finish applies colour defaults and reorders frames into presentation
// order when the backend returns decode order.
func (d *decoder) finish(fr []*video.Frame) []*video.Frame {
	for _, f := range fr {
		if f.Color.Matrix == 0 && f.Color.Primaries == 0 {
			switch {
			case d.hasColor:
				f.Color = d.color
			case d.container != nil:
				f.Color = *d.container
			default:
				f.Color.Matrix = media.MatrixUnspecified
			}
		}
	}
	if d.be == nil || !d.cand.cap.DecodeOrder {
		return fr
	}
	d.reorder = append(d.reorder, fr...)
	sort.SliceStable(d.reorder, func(i, j int) bool { return d.reorder[i].PTS < d.reorder[j].PTS })
	var out []*video.Frame
	for len(d.reorder) > d.depth {
		out = append(out, d.reorder[0])
		d.reorder = d.reorder[1:]
	}
	return out
}

func (d *decoder) drain() []*video.Frame {
	var out []*video.Frame
	if d.be != nil {
		out = d.finish(d.be.Drain())
	}
	out = append(out, d.reorder...)
	d.reorder = nil
	sort.SliceStable(out, func(i, j int) bool { return out[i].PTS < out[j].PTS })
	return out
}

func (d *decoder) dropBackend(panicked bool) {
	if d.be != nil {
		func() {
			defer func() { recover() }()
			d.be.Close()
		}()
		if panicked {
			if d.failed == nil {
				d.failed = map[string]bool{}
			}
			d.failed[d.cand.b.Name()+"/"+d.cand.cap.Accel.String()] = true
		}
	}
	d.be = nil
	for _, f := range d.reorder {
		f.Release()
	}
	d.reorder = nil
	d.needKey = true
}

// Implementation implements video.ImplementationReporter: the backend
// decoding the stream (its name and whether it is hardware), the Go
// fallback's, or "" before the first key frame.
func (d *decoder) Implementation() (string, bool) {
	if d.fallback != nil {
		if r, ok := d.fallback.(video.ImplementationReporter); ok {
			return r.Implementation()
		}
		return "go", false
	}
	if d.be == nil {
		return "", false
	}
	return d.cand.b.Name(), d.cand.cap.Accel == AccelHardware
}

// SetSurfaceLayer implements video.SurfaceLayerSetter: directs a
// Surface-capable backend (Android MediaCodec) to decode directly to
// layerID (>0) or back to CPU YUV frames (0).
func (d *decoder) SetSurfaceLayer(layerID uint32) bool {
	if d.closed || d.fallback != nil {
		return layerID == 0
	}
	if d.opts.SurfaceLayer == layerID && (d.be == nil || layerID == 0) {
		return true
	}
	old := d.opts.SurfaceLayer
	d.opts.SurfaceLayer = layerID
	if d.be == nil {
		return true
	}
	sl, ok := d.be.(SurfaceLayerSetter)
	if !ok {
		d.opts.SurfaceLayer = 0
		return layerID == 0
	}
	for _, f := range d.reorder {
		f.Release()
	}
	d.reorder = nil
	if err := sl.SetSurfaceLayer(layerID); err != nil {
		d.opts.SurfaceLayer = 0
		if old != 0 {
			// it may still render to the old Surface: reopen in
			// CPU mode at the next key frame
			d.dropBackend(false)
		}
		if layerID != 0 {
			return false
		}
	}
	d.resetParsers()
	d.needKey = true
	return true
}

// Flush implements video.Decoder: held frames are returned and the next
// sample must be a key frame.
func (d *decoder) Flush() (out []*video.Frame) {
	if d.fallback != nil {
		return d.fallback.Flush()
	}
	defer func() {
		if r := recover(); r != nil {
			out = nil
			d.dropBackend(true)
		}
	}()
	out = d.drain()
	if d.be != nil {
		d.be.Reset()
	}
	d.resetParsers()
	d.needKey = true
	return out
}

// resetParsers drops the validators' stream state (the next sample must
// be a key frame).
func (d *decoder) resetParsers() {
	d.val.Reset()
	d.hevc.reset()
	if d.vp9 != nil {
		d.vp9.reset()
	}
	if d.av1 != nil {
		d.av1.reset()
	}
}

// goDecoded reports whether codec has a pure-Go decoder (SetFallback) that
// takes over when the backend fails mid-stream.
func goDecoded(codec string) bool {
	return (codec == media.CodecVP9 || codec == media.CodecAV1) && fallbackFor(codec) != nil
}

func (d *decoder) Close() {
	if d.closed {
		return
	}
	d.closed = true
	if d.fallback != nil {
		d.fallback.Close()
	}
	d.dropBackend(false)
}
