//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"fmt"
	"math"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"browser/media"
	"browser/media/codec/video"
)

const (
	maxPendingEncoded = 64
	maxHeaderBytes    = 64 << 10
	encCaptureBuffers = 4
)

// Encoder is one stateful V4L2 encoding session. It implements
// video.Encoder.
type Encoder struct {
	mu      sync.Mutex
	dev     device
	codec   Codec
	coded   uint32
	mplane  bool
	out     queue
	capq    queue
	timeout time.Duration
	lim     limits

	cfg      video.EncoderConfig
	layout   rawLayout
	on       bool
	forceKey bool
	lastSeen bool
	bitrate  int
	fps      float64

	ts      tsMap
	pending []*video.EncodedFrame
	header  []byte // a header-only CAPTURE buffer, prepended to the next frame
	// Errors counts buffers flagged with V4L2_BUF_FLAG_ERROR (diagnostics).
	Errors int

	err    error
	closed bool
}

var _ video.Encoder = (*Encoder)(nil)

// OpenEncoder opens the stateful encoder at path for codec and configures
// it with cfg. Frames go in as 8-bit I420 (video.CheckI420 for cfg's
// size); the device input format is NV12 when offered, else YUV420,
// NV12M, YUV420M (and their V-first variants).
func OpenEncoder(dev string, codec Codec, cfg video.EncoderConfig) (*Encoder, error) {
	return openEncoder(sysBackend, dev, codec, cfg, defaultTimeout)
}

func openEncoder(b backend, path string, codec Codec, cfg video.EncoderConfig, timeout time.Duration) (*Encoder, error) {
	coded, ok := fourccOf(codec)
	if !ok || codec == media.CodecAV1 {
		return nil, fmt.Errorf("%w: codec %q", ErrUnsupported, codec)
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	e := &Encoder{codec: codec, coded: coded, timeout: timeout, lim: limits{}.withDefaults()}
	dv, err := b.open(path, timeout)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrNoDevice, path, err)
	}
	e.dev = dv
	if err := e.init(); err != nil {
		e.closeLocked()
		return nil, err
	}
	if err := e.Configure(cfg); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

func (e *Encoder) init() (err error) {
	defer guard(&err)
	ci, ok, err := queryCaps(e.dev)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: not a memory-to-memory device", ErrNoDevice)
	}
	e.mplane = ci.mplane
	outT, capT := bufTypes(e.mplane)
	e.out = queue{dev: e.dev, typ: outT, mplane: e.mplane, name: "OUTPUT"}
	e.capq = queue{dev: e.dev, typ: capT, mplane: e.mplane, name: "CAPTURE"}
	capF, err := enumFormats(e.dev, capT)
	if err != nil {
		return err
	}
	if !hasFormat(capF, e.coded) {
		return fmt.Errorf("%w: device does not encode %s", ErrUnsupported, e.codec)
	}
	return nil
}

func (e *Encoder) fail(err error) error {
	if e.err == nil {
		e.err = err
	}
	return err
}

func (e *Encoder) recoverTo(err *error) {
	if r := recover(); r != nil {
		*err = e.fail(fmt.Errorf("%w: internal error: %v", ErrDevice, r))
	}
}

// Configure sets (or changes) the configuration. A size change restarts
// the session (both queues are reallocated) and makes the next frame a
// key frame; a rate-only change is applied on the fly.
func (e *Encoder) Configure(c video.EncoderConfig) (err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	defer e.recoverTo(&err)
	if e.closed {
		return ErrClosed
	}
	if e.err != nil {
		return e.err
	}
	if !e.lim.ok(c.Width, c.Height) {
		return fmt.Errorf("%w: encoder size %dx%d", video.ErrTooLarge, c.Width, c.Height)
	}
	if c.FPS <= 0 || math.IsNaN(c.FPS) || math.IsInf(c.FPS, 0) {
		c.FPS = 30
	}
	c.FPS = max(1, min(240, c.FPS))
	if e.on && c.Width == e.cfg.Width && c.Height == e.cfg.Height {
		e.cfg = c
		e.applyRates(startBitrate(c), c.FPS)
		return nil
	}
	if e.on {
		e.stop()
	}
	if err := e.setup(c); err != nil {
		e.stop()
		return e.fail(err)
	}
	return nil
}

func startBitrate(c video.EncoderConfig) int {
	b := c.StartBitrate
	if b <= 0 {
		b = int(float64(c.Width*c.Height) * c.FPS * 0.08)
	}
	if c.MaxBitrate > 0 {
		b = min(b, c.MaxBitrate)
	}
	if c.MinBitrate > 0 {
		b = max(b, c.MinBitrate)
	}
	return max(32_000, min(b, 400_000_000))
}

func (e *Encoder) setup(c video.EncoderConfig) error {
	// 1. Coded format on CAPTURE first.
	size := max(512<<10, min(MaxSampleSize, c.Width*c.Height*3/4))
	f := v4l2Format{Type: e.capq.typ}
	if e.mplane {
		p := f.pixMp()
		p.Width, p.Height, p.Pixelformat, p.Field, p.NumPlanes = uint32(c.Width), uint32(c.Height), e.coded, fieldNone, 1
		p.PlaneFmt[0].Sizeimage = uint32(size)
	} else {
		p := f.pix()
		p.Width, p.Height, p.Pixelformat, p.Field = uint32(c.Width), uint32(c.Height), e.coded, fieldNone
		p.Sizeimage = uint32(size)
	}
	if err := e.dev.ioctl(vidiocSFmt, unsafe.Pointer(&f)); err != nil {
		return ioErr("VIDIOC_S_FMT CAPTURE", err)
	}
	got := f.pix().Pixelformat
	if e.mplane {
		got = f.pixMp().Pixelformat
	}
	if got != e.coded {
		return fmt.Errorf("%w: device chose %s instead of %s", ErrUnsupported, fourccString(got), fourccString(e.coded))
	}
	// 2. Raw format on OUTPUT.
	outF, err := enumFormats(e.dev, e.out.typ)
	if err != nil {
		return err
	}
	var kind rawKind
	found := false
	for _, k := range rawKinds {
		if hasFormat(outF, k.fourcc) && (e.mplane || !k.needsMP) {
			kind, found = k, true
			break
		}
	}
	if !found {
		return fmt.Errorf("%w: no supported raw input format", ErrUnsupported)
	}
	f = v4l2Format{Type: e.out.typ}
	if e.mplane {
		p := f.pixMp()
		p.Width, p.Height, p.Pixelformat, p.Field, p.NumPlanes = uint32(c.Width), uint32(c.Height), kind.fourcc, fieldNone, uint8(kind.memPl)
	} else {
		p := f.pix()
		p.Width, p.Height, p.Pixelformat, p.Field = uint32(c.Width), uint32(c.Height), kind.fourcc, fieldNone
	}
	if err := e.dev.ioctl(vidiocSFmt, unsafe.Pointer(&f)); err != nil {
		return ioErr("VIDIOC_S_FMT OUTPUT", err)
	}
	l, err := parseRaw(&f, e.mplane, e.lim)
	if err != nil {
		return err
	}
	if l.width < c.Width || l.height < c.Height {
		return fmt.Errorf("%w: device input format %dx%d is smaller than %dx%d", ErrUnsupported, l.width, l.height, c.Width, c.Height)
	}
	if l.width != c.Width || l.height != c.Height {
		// Aligned input buffers: encode only the real picture.
		_ = setSelection(e.dev, bufTypeVideoOutput, selTgtCrop, v4l2Rect{Width: uint32(c.Width), Height: uint32(c.Height)})
	}
	// 3. Frame rate and rate control.
	_ = setFrameRate(e.dev, e.out.typ, c.FPS)
	e.cfg = c
	e.fps = c.FPS
	e.applyControls(c)
	// 4. Buffers.
	minOut, err := getCtrl(e.dev, cidMinBuffersForOutput)
	if err != nil || minOut < 1 || minOut > maxBuffers {
		minOut = 2
	}
	wantOut, wantCap := 0, 0
	if e.mplane {
		wantOut, wantCap = kind.memPl, 1
	}
	if err := e.out.alloc(min(maxBuffers, int(minOut)+2), wantOut); err != nil {
		return err
	}
	for _, b := range e.out.bufs {
		for p, m := range b.planes {
			if len(m) < l.minPlaneBytes(p) {
				return devErrf("OUTPUT plane %d is %d bytes, the format needs %d", p, len(m), l.minPlaneBytes(p))
			}
		}
	}
	if err := e.capq.alloc(encCaptureBuffers, wantCap); err != nil {
		return err
	}
	for i := range e.capq.bufs {
		if err := e.capq.qbuf(i, nil, v4l2Timeval{}, 0); err != nil {
			return err
		}
	}
	if err := e.out.streamOn(); err != nil {
		return err
	}
	if err := e.capq.streamOn(); err != nil {
		return err
	}
	e.layout = l
	e.on = true
	e.forceKey = true
	e.lastSeen = false
	e.header = nil
	return nil
}

// stop tears the session down (both queues stopped and freed).
func (e *Encoder) stop() {
	if e.out.on {
		_ = e.out.streamOff()
	}
	if e.capq.on {
		_ = e.capq.streamOff()
	}
	e.out.release()
	e.capq.release()
	e.on = false
	e.pending = nil
}

// applyControls sets rate control and codec controls. Every control is
// optional (drivers differ); values are clamped to the reported ranges.
func (e *Encoder) applyControls(c video.EncoderConfig) {
	d := e.dev
	setCtrlClamped(d, cidFrameRCEnable, 1)
	setCtrlClamped(d, cidBitrateMode, bitrateModeCBR)
	e.bitrate = startBitrate(c)
	setCtrlClamped(d, cidBitrate, int32(e.bitrate))
	if c.MaxBitrate > 0 {
		setCtrlClamped(d, cidBitratePeak, int32(min(c.MaxBitrate, math.MaxInt32)))
	}
	// Key frames on demand only (WebRTC): the longest GOP the device allows.
	gop := int32(math.MaxInt32)
	if c.Screen {
		gop = int32(min(float64(math.MaxInt32), c.FPS*600))
	}
	setCtrlClamped(d, cidGOPSize, gop)
	switch e.codec {
	case media.CodecH264:
		prof, level := h264ProfileLevel(c.Fmtp)
		setCtrlClamped(d, cidH264Profile, prof)
		if level >= 0 {
			setCtrlClamped(d, cidH264Level, level)
		}
		setCtrlClamped(d, cidH264IPeriod, gop)
		setCtrlClamped(d, cidH264MinQP, 10)
		setCtrlClamped(d, cidH264MaxQP, 51)
		e.headerControls()
	case media.CodecHEVC:
		setCtrlClamped(d, cidHEVCMinQP, 10)
		setCtrlClamped(d, cidHEVCMaxQP, 51)
		e.headerControls()
	case media.CodecVP8, media.CodecVP9:
		lo, hi := int32(4), int32(112) // libvpx 2..56 on the 0..127 scale
		if _, max, ok := ctrlRange(d, cidVPXMaxQP); ok && max <= 63 {
			lo, hi = 2, 56
		}
		setCtrlClamped(d, cidVPXMinQP, lo)
		setCtrlClamped(d, cidVPXMaxQP, hi)
	}
}

func (e *Encoder) headerControls() {
	d := e.dev
	setCtrlClamped(d, cidHeaderMode, headerModeJoinedWith1stFrm)
	setCtrlClamped(d, cidRepeatSeqHeader, 1)
	setCtrlClamped(d, cidPrependSPSPPSToIDR, 1)
}

// h264ProfileLevel maps the SDP profile-level-id to V4L2 menu values
// (constrained baseline and no level when absent).
func h264ProfileLevel(fmtp map[string]string) (prof, level int32) {
	prof, level = h264ProfileConstrainedBaseline, -1
	v, ok := fmtp["profile-level-id"]
	if !ok || len(v) != 6 {
		return
	}
	n, err := strconv.ParseUint(v, 16, 32)
	if err != nil {
		return
	}
	idc, iop, lvl := int(n>>16), int(n>>8&0xff), int(n&0xff)
	switch idc {
	case 66:
		if iop&0x40 == 0 {
			prof = h264ProfileBaseline
		}
	case 77:
		prof = h264ProfileMain
	case 100:
		prof = h264ProfileHigh
	}
	levels := map[int]int32{10: 0, 11: 2, 12: 3, 13: 4, 20: 5, 21: 6, 22: 7, 30: 8, 31: 9, 32: 10,
		40: 11, 41: 12, 42: 13, 50: 14, 51: 15, 52: 16, 60: 17, 61: 18, 62: 19}
	if l, ok := levels[lvl]; ok {
		level = l
		if lvl == 11 && iop&0x10 != 0 && idc == 66 {
			level = 1 // level 1b
		}
	}
	return
}

// SetRates updates the target bitrate and frame rate on the fly.
func (e *Encoder) SetRates(bitrate int, fps float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	defer func() { _ = recover() }()
	if e.closed || e.err != nil || !e.on {
		return
	}
	e.applyRates(bitrate, fps)
}

func (e *Encoder) applyRates(bitrate int, fps float64) {
	if bitrate > 0 {
		bitrate = max(32_000, min(bitrate, 400_000_000))
		if bitrate != e.bitrate {
			e.bitrate = bitrate
			setCtrlClamped(e.dev, cidBitrate, int32(bitrate))
		}
	}
	if fps > 0 && !math.IsInf(fps, 0) {
		fps = max(1, min(240, fps))
		if math.Abs(fps-e.fps) > e.fps*0.01 {
			e.fps = fps
			_ = setFrameRate(e.dev, e.out.typ, fps)
		}
	}
}

// Encode queues one frame and returns the oldest finished compressed
// frame. Hardware encoders are pipelined: when the device has not
// finished any frame within a few frame intervals (and still has free
// input buffers) Encode returns (nil, nil) and the frame comes out of a
// later call with its own PTS.
func (e *Encoder) Encode(f *video.Frame, forceKey bool) (ef *video.EncodedFrame, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	defer e.recoverTo(&err)
	if e.closed {
		return nil, ErrClosed
	}
	if e.err != nil {
		return nil, e.err
	}
	if !e.on {
		return nil, fmt.Errorf("%w: encoder not configured", ErrDevice)
	}
	if err := video.CheckI420(f, e.cfg.Width, e.cfg.Height); err != nil {
		return nil, err
	}
	if forceKey || e.forceKey {
		_ = setCtrl(e.dev, cidForceKeyFrame, 1)
		e.forceKey = false
	}
	deadline := time.Now().Add(e.timeout)
	idx := e.out.free()
	if idx < 0 {
		if err := e.pump(true, deadline, func() bool { idx = e.out.free(); return idx >= 0 }); err != nil {
			return nil, e.fail(err)
		}
	}
	var data [maxPlanes][]byte
	copy(data[:], e.out.bufs[idx].planes)
	used, err := e.layout.fromFrame(f, data)
	if err != nil {
		return nil, e.fail(err)
	}
	if err := e.out.qbuf(idx, used, e.ts.add(f.PTS), 0); err != nil {
		return nil, e.fail(err)
	}
	if len(e.pending) == 0 {
		wait := max(20*time.Millisecond, time.Duration(3*float64(time.Second)/e.fps))
		wait = min(wait, e.timeout)
		err := e.pump(true, time.Now().Add(wait), func() bool { return len(e.pending) > 0 })
		if err == ErrTimeout && e.out.free() < 0 {
			err = e.pump(true, deadline, func() bool { return len(e.pending) > 0 || e.out.free() >= 0 })
		}
		if err != nil && err != ErrTimeout {
			return nil, e.fail(err)
		}
	}
	if len(e.pending) == 0 {
		return nil, nil
	}
	ef = e.pending[0]
	e.pending = e.pending[1:]
	return ef, nil
}

// pump services the encoder until done reports true (see Decoder.pump).
func (e *Encoder) pump(wait bool, deadline time.Time, done func() bool) error {
	for iter := 0; iter < maxPumpIter; iter++ {
		if done != nil && done() {
			return nil
		}
		var re int16
		var err error
		if wait {
			if re, err = waitDev(e.dev, pollIn|pollOut|pollPri, deadline); err != nil {
				return err
			}
		} else {
			if re, err = e.dev.poll(pollIn|pollOut|pollPri, 0); err != nil {
				return ioErr("ppoll", err)
			}
			if re&(pollIn|pollOut|pollHup) == 0 {
				return nil
			}
		}
		progress := false
		if re&pollPri != 0 {
			if _, err := dequeueEvents(e.dev); err != nil {
				return err
			}
		}
		if re&pollOut != 0 {
			for i := 0; i <= len(e.out.bufs); i++ {
				b, err := e.out.dqbuf()
				if err == errAgain || err == errPipe {
					break
				}
				if err != nil {
					return err
				}
				progress = true
				if b.flags&bufFlagError != 0 {
					e.Errors++
					e.forceKey = true
				}
			}
		}
		if re&(pollIn|pollHup) != 0 {
			p, err := e.reapCapture()
			if err != nil {
				return err
			}
			progress = progress || p
		}
		if !progress {
			if !wait {
				return nil
			}
			if time.Now().After(deadline) {
				return ErrTimeout
			}
			time.Sleep(time.Millisecond)
		}
	}
	return devErrf("device keeps signalling without settling")
}

func (e *Encoder) reapCapture() (bool, error) {
	progress := false
	for i := 0; i <= len(e.capq.bufs) && !e.lastSeen; i++ {
		b, err := e.capq.dqbuf()
		if err == errAgain {
			break
		}
		if err == errPipe {
			e.lastSeen = true
			return true, nil
		}
		if err != nil {
			return progress, err
		}
		progress = true
		if b.flags&bufFlagLast != 0 {
			e.lastSeen = true
		}
		payload := b.data[0]
		switch {
		case b.flags&bufFlagError != 0:
			e.Errors++
			e.forceKey = true
		case len(payload) == 0:
		case len(payload) > MaxSampleSize:
			e.Errors++
			e.forceKey = true
		case b.flags&(bufFlagKeyframe|bufFlagPframe|bufFlagBframe) == 0 && headerOnly(e.codec, payload):
			if len(e.header)+len(payload) <= maxHeaderBytes {
				e.header = append(e.header, payload...)
			}
		default:
			data := make([]byte, len(e.header)+len(payload))
			copy(data, e.header)
			copy(data[len(e.header):], payload)
			e.header = e.header[:0]
			ef := &video.EncodedFrame{
				Data:   data,
				Key:    b.flags&bufFlagKeyframe != 0 || bitstreamKey(e.codec, payload),
				PTS:    e.ts.lookup(b.ts),
				Width:  e.cfg.Width,
				Height: e.cfg.Height,
			}
			if len(e.pending) >= maxPendingEncoded {
				e.pending = e.pending[1:]
				e.Errors++
			}
			e.pending = append(e.pending, ef)
		}
		if !e.lastSeen {
			if err := e.capq.qbuf(b.idx, nil, v4l2Timeval{}, 0); err != nil {
				return progress, err
			}
		}
	}
	return progress, nil
}

// Drain finishes every queued frame (V4L2_ENC_CMD_STOP, then CAPTURE
// until the LAST buffer), returns all pending compressed frames and
// resumes the encoder with its state kept.
func (e *Encoder) Drain() (frames []*video.EncodedFrame, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	defer e.recoverTo(&err)
	if e.closed {
		return nil, ErrClosed
	}
	if e.err != nil {
		return nil, e.err
	}
	if !e.on {
		return nil, nil
	}
	c := v4l2EncoderCmd{Cmd: encCmdStop}
	if err := e.dev.ioctl(vidiocEncoderCmd, unsafe.Pointer(&c)); err != nil {
		if err != syscall.ENOTTY && err != syscall.EINVAL {
			return nil, e.fail(ioErr("VIDIOC_ENCODER_CMD STOP", err))
		}
		// No drain support: wait for what is in flight.
		err := e.pump(true, time.Now().Add(e.timeout), func() bool { return e.out.queuedCount() == 0 })
		if err != nil && err != ErrTimeout {
			return nil, e.fail(err)
		}
		_ = e.pump(false, time.Time{}, nil)
		frames, e.pending = e.pending, nil
		return frames, nil
	}
	if err := e.pump(true, time.Now().Add(e.timeout), func() bool { return e.lastSeen }); err != nil {
		frames, e.pending = e.pending, nil
		return frames, e.fail(err)
	}
	e.lastSeen = false
	frames, e.pending = e.pending, nil
	c = v4l2EncoderCmd{Cmd: encCmdStart}
	if e.dev.ioctl(vidiocEncoderCmd, unsafe.Pointer(&c)) == nil {
		for i, b := range e.capq.bufs {
			if !b.queued {
				if err := e.capq.qbuf(i, nil, v4l2Timeval{}, 0); err != nil {
					return frames, e.fail(err)
				}
			}
		}
		return frames, nil
	}
	// STREAMOFF/STREAMON CAPTURE resets the encoder: next frame is a key frame.
	if err := e.capq.streamOff(); err != nil {
		return frames, e.fail(err)
	}
	for i := range e.capq.bufs {
		if err := e.capq.qbuf(i, nil, v4l2Timeval{}, 0); err != nil {
			return frames, e.fail(err)
		}
	}
	if err := e.capq.streamOn(); err != nil {
		return frames, e.fail(err)
	}
	e.forceKey = true
	return frames, nil
}

// Close releases the device. Safe to call twice.
func (e *Encoder) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closeLocked()
}

func (e *Encoder) closeLocked() {
	if e.closed || e.dev == nil {
		e.closed = true
		return
	}
	e.closed = true
	defer func() { _ = recover() }()
	e.stop()
	_ = e.dev.close()
}

// headerOnly reports whether an H.264/HEVC buffer holds only parameter
// sets, SEI and delimiters (a separate header buffer).
func headerOnly(codec Codec, b []byte) bool {
	if codec != media.CodecH264 && codec != media.CodecHEVC {
		return false
	}
	n := 0
	ok := true
	forEachNAL(b, func(t byte, hevc bool) bool {
		n++
		if codec == media.CodecH264 {
			t &= 0x1f
			ok = t == 6 || t == 7 || t == 8 || t == 9
		} else {
			t = t >> 1 & 0x3f
			ok = (t >= 32 && t <= 35) || t == 39 || t == 40
		}
		return ok
	}, codec == media.CodecHEVC)
	return ok && n > 0
}

// bitstreamKey detects key frames from the payload, for drivers that do
// not set V4L2_BUF_FLAG_KEYFRAME.
func bitstreamKey(codec Codec, b []byte) bool {
	switch codec {
	case media.CodecVP8:
		return len(b) >= 10 && b[0]&1 == 0
	case media.CodecVP9:
		if len(b) < 2 || b[0]>>6 != 2 {
			return false
		}
		// frame_marker(2) profile_low(1) profile_high(1) [reserved(1) if
		// profile 3] show_existing_frame(1) frame_type(1)
		bits := uint16(b[0])<<8 | uint16(b[1])
		pos := 4
		if b[0]>>4&3 == 3 {
			pos = 5
		}
		if bits>>(15-pos)&1 != 0 {
			return false // show_existing_frame
		}
		return bits>>(15-pos-1)&1 == 0
	case media.CodecH264, media.CodecHEVC:
		key := false
		forEachNAL(b, func(t byte, hevc bool) bool {
			if hevc {
				t = t >> 1 & 0x3f
				key = t >= 16 && t <= 21
			} else {
				key = t&0x1f == 5
			}
			return !key
		}, codec == media.CodecHEVC)
		return key
	}
	return false
}

// forEachNAL calls fn with the first header byte of each Annex B NAL unit
// (bounded scan) until fn returns false.
func forEachNAL(b []byte, fn func(t byte, hevc bool) bool, hevc bool) {
	zeros := 0
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == 0:
			zeros++
		case b[i] == 1 && zeros >= 2:
			zeros = 0
			if i+1 < len(b) && !fn(b[i+1], hevc) {
				return
			}
		default:
			zeros = 0
		}
	}
}
