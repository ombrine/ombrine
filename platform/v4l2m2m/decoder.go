//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"browser/media/codec/video"
)

const (
	defaultOutputBuffers = 6
	defaultExtraCapture  = 4
	maxPendingBytes      = 256 << 20 // decoded frames held between calls
	maxPumpIter          = 1 << 14
)

// Decoder is one stateful V4L2 decoding session.
type Decoder struct {
	mu       sync.Mutex
	dev      device
	codec    Codec
	coded    uint32
	mplane   bool
	out      queue
	capq     queue
	lim      limits
	timeout  time.Duration
	extraCap int

	layout     rawLayout
	capOn      bool // CAPTURE configured and streaming
	resPending bool // source change seen, capture setup pending
	lastSeen   bool // CAPTURE returned the LAST buffer
	restarted  bool // capture restarted after a LAST without an event
	draining   bool
	needKey    bool
	queued     bool // OUTPUT data queued since the last drain/reset
	legacyStop bool // DEC_CMD_STOP unsupported: empty OUTPUT buffer instead

	ts       tsMap
	frames   []*video.Frame
	pendSize int
	// Errors counts buffers the device flagged with V4L2_BUF_FLAG_ERROR
	// or returned unusable (diagnostics).
	Errors int

	err    error // sticky failure
	closed bool
}

// OpenDecoder opens the stateful decoder at path (a /dev/videoN node) for
// codec. Samples go in as the device's coded format wants them: H.264 and
// HEVC as Annex B byte streams with parameter sets in band before each
// IDR, VP8/VP9 frames (VP9 superframes are accepted by drivers), AV1
// temporal units.
func OpenDecoder(dev string, codec Codec, opts DecoderOptions) (*Decoder, error) {
	return openDecoder(sysBackend, dev, codec, opts)
}

func openDecoder(b backend, path string, codec Codec, opts DecoderOptions) (*Decoder, error) {
	coded, ok := fourccOf(codec)
	if !ok {
		return nil, fmt.Errorf("%w: codec %q", ErrUnsupported, codec)
	}
	d := &Decoder{codec: codec, coded: coded, needKey: true,
		lim:      limits{opts.MaxWidth, opts.MaxHeight, opts.MaxPixels}.withDefaults(),
		timeout:  opts.Timeout,
		extraCap: opts.ExtraCaptureBuffers,
	}
	if d.timeout <= 0 {
		d.timeout = defaultTimeout
	}
	if d.extraCap <= 0 {
		d.extraCap = defaultExtraCapture
	}
	dv, err := b.open(path, d.timeout)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrNoDevice, path, err)
	}
	d.dev = dv
	if err := d.init(opts); err != nil {
		d.closeLocked()
		return nil, err
	}
	return d, nil
}

func (d *Decoder) init(opts DecoderOptions) (err error) {
	defer guard(&err)
	ci, ok, err := queryCaps(d.dev)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: not a memory-to-memory device", ErrNoDevice)
	}
	d.mplane = ci.mplane
	outT, capT := bufTypes(d.mplane)
	d.out = queue{dev: d.dev, typ: outT, mplane: d.mplane, name: "OUTPUT"}
	d.capq = queue{dev: d.dev, typ: capT, mplane: d.mplane, name: "CAPTURE"}
	outF, err := enumFormats(d.dev, outT)
	if err != nil {
		return err
	}
	if !hasFormat(outF, d.coded) {
		return fmt.Errorf("%w: device does not decode %s", ErrUnsupported, d.codec)
	}
	w, h := opts.Width, opts.Height
	if !d.lim.ok(w, h) {
		w, h = 0, 0
	}
	size := 4 << 20
	if w > 0 {
		size = max(1<<20, min(MaxSampleSize, w*h*3/4))
	}
	f := v4l2Format{Type: outT}
	if d.mplane {
		p := f.pixMp()
		p.Width, p.Height, p.Pixelformat, p.Field = uint32(w), uint32(h), d.coded, fieldNone
		p.NumPlanes = 1
		p.PlaneFmt[0].Sizeimage = uint32(size)
	} else {
		p := f.pix()
		p.Width, p.Height, p.Pixelformat, p.Field = uint32(w), uint32(h), d.coded, fieldNone
		p.Sizeimage = uint32(size)
	}
	if err := d.dev.ioctl(vidiocSFmt, unsafe.Pointer(&f)); err != nil {
		return ioErr("VIDIOC_S_FMT OUTPUT", err)
	}
	got := f.pix().Pixelformat
	if d.mplane {
		got = f.pixMp().Pixelformat
	}
	if got != d.coded {
		return fmt.Errorf("%w: device chose %s instead of %s", ErrUnsupported, fourccString(got), fourccString(d.coded))
	}
	if opts.LowLatency {
		// Optional: drivers without the controls keep their delay.
		if setCtrlClamped(d.dev, cidDecDisplayDelayOn, 1) {
			setCtrlClamped(d.dev, cidDecDisplayDelay, 0)
		}
	}
	if err := subscribe(d.dev, eventSourceChange); err != nil {
		return fmt.Errorf("%w: source change events: %v", ErrUnsupported, err)
	}
	n := opts.OutputBuffers
	if n <= 0 {
		n = defaultOutputBuffers
	}
	want := 0
	if d.mplane {
		want = 1
	}
	if err := d.out.alloc(n, want); err != nil {
		return err
	}
	return d.out.streamOn()
}

// guard turns a panic into an error (the decoder is then dead).
func guard(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%w: internal error: %v", ErrDevice, r)
	}
}

// fail records a sticky error.
func (d *Decoder) fail(err error) error {
	if d.err == nil {
		d.err = err
	}
	return err
}

// Decode queues one coded sample and returns the frames that became
// ready. It blocks only while every OUTPUT buffer is busy (bounded by the
// timeout). Before the first key frame (and after Reset) non-key samples
// are rejected with video.ErrNeedKeyFrame. Errors other than input
// validation ones are sticky: the session is then unusable.
func (d *Decoder) Decode(sample []byte, pts time.Duration, key bool) (frames []*video.Frame, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			err = d.fail(fmt.Errorf("%w: internal error: %v", ErrDevice, r))
			for _, f := range d.takeFrames() {
				f.Release()
			}
			frames = nil
		}
	}()
	if d.closed {
		return nil, ErrClosed
	}
	if d.err != nil {
		return nil, d.err
	}
	if len(sample) == 0 {
		return nil, video.Corruptf("v4l2m2m: empty sample")
	}
	if len(sample) > MaxSampleSize {
		return nil, fmt.Errorf("%w: sample of %d bytes", video.ErrTooLarge, len(sample))
	}
	if d.needKey && !key {
		return nil, video.ErrNeedKeyFrame
	}
	idx, err := d.freeOutput()
	if err != nil {
		return d.takeFrames(), d.fail(err)
	}
	buf := d.out.bufs[idx].planes[0]
	if len(sample) > len(buf) {
		return d.takeFrames(), fmt.Errorf("%w: sample of %d bytes exceeds the %d-byte OUTPUT buffer", video.ErrTooLarge, len(sample), len(buf))
	}
	copy(buf, sample)
	if err := d.out.qbuf(idx, []int{len(sample)}, d.ts.add(pts), 0); err != nil {
		return d.takeFrames(), d.fail(err)
	}
	d.needKey = false
	d.queued = true
	if err := d.pump(false, time.Time{}, nil); err != nil {
		return d.takeFrames(), d.fail(err)
	}
	return d.takeFrames(), nil
}

func (d *Decoder) takeFrames() []*video.Frame {
	f := d.frames
	d.frames, d.pendSize = nil, 0
	return f
}

// freeOutput returns a free OUTPUT buffer, servicing the device until one
// comes back.
func (d *Decoder) freeOutput() (int, error) {
	if i := d.out.free(); i >= 0 {
		return i, nil
	}
	deadline := time.Now().Add(d.timeout)
	var idx int
	err := d.pump(true, deadline, func() bool { idx = d.out.free(); return idx >= 0 })
	if err != nil {
		return -1, err
	}
	return idx, nil
}

// pump services the device: events, finished OUTPUT buffers, decoded
// CAPTURE buffers and the capture (re)configuration they trigger. With
// wait set it blocks until done reports true or the deadline passes
// (ErrTimeout); otherwise it returns once nothing more is ready.
func (d *Decoder) pump(wait bool, deadline time.Time, done func() bool) error {
	for iter := 0; iter < maxPumpIter; iter++ {
		if err := d.advance(); err != nil {
			return err
		}
		if done != nil && done() {
			return nil
		}
		var re int16
		var err error
		if wait {
			if re, err = waitDev(d.dev, pollIn|pollOut|pollPri, deadline); err != nil {
				return err
			}
		} else {
			if re, err = d.dev.poll(pollIn|pollOut|pollPri, 0); err != nil {
				return ioErr("ppoll", err)
			}
			if re&pollNvl != 0 {
				return devErrf("ppoll: POLLNVAL")
			}
			if re&(pollIn|pollOut|pollPri|pollHup) == 0 {
				return nil
			}
		}
		progress := false
		if re&pollPri != 0 {
			rc, err := dequeueEvents(d.dev)
			if err != nil {
				return err
			}
			if rc {
				d.resPending = true
				progress = true
			}
		}
		if re&pollOut != 0 {
			p, err := d.reapOutput()
			if err != nil {
				return err
			}
			progress = progress || p
		}
		if re&(pollIn|pollHup) != 0 {
			p, err := d.reapCapture()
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
			time.Sleep(time.Millisecond) // readiness without anything to dequeue
		}
	}
	return devErrf("device keeps signalling without settling")
}

// advance runs the capture state machine after events and LAST buffers.
func (d *Decoder) advance() error {
	if d.resPending {
		switch {
		case !d.capOn:
			d.resPending, d.lastSeen = false, false
			return d.setupCapture()
		case d.lastSeen || d.restarted:
			d.resPending, d.lastSeen, d.restarted = false, false, false
			if err := d.teardownCapture(); err != nil {
				return err
			}
			return d.setupCapture()
		}
		return nil // wait for the LAST buffer of the old resolution
	}
	if d.lastSeen && !d.draining && d.capOn {
		// A LAST buffer outside a drain: its source change event may be
		// queued right behind it.
		rc, err := dequeueEvents(d.dev)
		if err != nil {
			return err
		}
		if rc {
			d.resPending = true
			return d.advance()
		}
		d.lastSeen = false
		d.restarted = true
		return d.restartCapture()
	}
	return nil
}

func (d *Decoder) reapOutput() (bool, error) {
	progress := false
	for i := 0; i <= len(d.out.bufs); i++ {
		b, err := d.out.dqbuf()
		if err == errAgain || err == errPipe {
			break
		}
		if err != nil {
			return progress, err
		}
		progress = true
		if b.flags&bufFlagError != 0 {
			d.Errors++
		}
	}
	return progress, nil
}

func (d *Decoder) reapCapture() (bool, error) {
	if !d.capOn {
		return false, nil
	}
	progress := false
	for i := 0; i <= len(d.capq.bufs) && !d.lastSeen; i++ {
		b, err := d.capq.dqbuf()
		if err == errAgain {
			break
		}
		if err == errPipe {
			d.lastSeen = true
			return true, nil
		}
		if err != nil {
			return progress, err
		}
		progress = true
		if b.flags&bufFlagLast != 0 {
			d.lastSeen = true
		}
		switch {
		case b.flags&bufFlagError != 0:
			d.Errors++
		case len(b.data[0]) == 0:
			// empty buffer (end of a drain / resolution change sequence)
		default:
			f, err := d.layout.toFrame(b.data)
			if err != nil {
				d.Errors++
				break
			}
			d.restarted = false
			f.PTS = d.ts.lookup(b.ts)
			if n := f.Bytes(); d.pendSize+n <= maxPendingBytes {
				d.frames = append(d.frames, f)
				d.pendSize += n
			} else {
				f.Release()
				d.Errors++
			}
		}
		if !d.lastSeen {
			if err := d.capq.qbuf(b.idx, nil, v4l2Timeval{}, 0); err != nil {
				return progress, err
			}
		}
	}
	return progress, nil
}

// setupCapture configures CAPTURE for the stream the decoder parsed
// (dev-decoder.rst "Capture setup").
func (d *Decoder) setupCapture() error {
	f := v4l2Format{Type: d.capq.typ}
	if err := d.dev.ioctl(vidiocGFmt, unsafe.Pointer(&f)); err != nil {
		return ioErr("VIDIOC_G_FMT CAPTURE", err)
	}
	l, err := parseRaw(&f, d.mplane, d.lim)
	if errors.Is(err, video.ErrUnsupported) {
		l, err = d.pickCaptureFormat(&f)
	}
	if err != nil {
		return err
	}
	if r, err := selection(d.dev, bufTypeVideoCapture, selTgtCompose); err != nil || !l.setVisible(r) {
		if r, err := selection(d.dev, bufTypeVideoCapture, selTgtCrop); err == nil {
			l.setVisible(r)
		}
	}
	minBufs, err := getCtrl(d.dev, cidMinBuffersForCapture)
	if err != nil {
		minBufs = 4
	}
	if minBufs < 0 || minBufs > maxBuffers {
		return devErrf("V4L2_CID_MIN_BUFFERS_FOR_CAPTURE is %d", minBufs)
	}
	want := 0
	if d.mplane {
		want = l.kind.memPl
	}
	if err := d.capq.alloc(min(maxBuffers, int(minBufs)+d.extraCap), want); err != nil {
		return err
	}
	for _, b := range d.capq.bufs {
		for p, m := range b.planes {
			if len(m) < l.minPlaneBytes(p) {
				d.capq.release()
				return devErrf("CAPTURE plane %d is %d bytes, the format needs %d", p, len(m), l.minPlaneBytes(p))
			}
		}
	}
	for i := range d.capq.bufs {
		if err := d.capq.qbuf(i, nil, v4l2Timeval{}, 0); err != nil {
			return err
		}
	}
	if err := d.capq.streamOn(); err != nil {
		return err
	}
	d.layout = l
	d.capOn = true
	return nil
}

// pickCaptureFormat switches CAPTURE to a raw format we can convert.
func (d *Decoder) pickCaptureFormat(f *v4l2Format) (rawLayout, error) {
	fmts, err := enumFormats(d.dev, d.capq.typ)
	if err != nil {
		return rawLayout{}, err
	}
	for _, k := range rawKinds {
		if !hasFormat(fmts, k.fourcc) || (k.needsMP && !d.mplane) {
			continue
		}
		if d.mplane {
			p := f.pixMp()
			p.Pixelformat = k.fourcc
			p.NumPlanes = uint8(k.memPl)
		} else {
			f.pix().Pixelformat = k.fourcc
		}
		f.Type = d.capq.typ
		if err := d.dev.ioctl(vidiocSFmt, unsafe.Pointer(f)); err != nil {
			return rawLayout{}, ioErr("VIDIOC_S_FMT CAPTURE", err)
		}
		return parseRaw(f, d.mplane, d.lim)
	}
	return rawLayout{}, fmt.Errorf("%w: no convertible CAPTURE format", ErrUnsupported)
}

func (d *Decoder) teardownCapture() error {
	d.capOn = false
	err := d.capq.streamOff()
	d.capq.release()
	return err
}

// restartCapture resumes a stopped decoder (STREAMOFF + STREAMON CAPTURE)
// keeping its buffers.
func (d *Decoder) restartCapture() error {
	if err := d.capq.streamOff(); err != nil {
		return err
	}
	for i := range d.capq.bufs {
		if err := d.capq.qbuf(i, nil, v4l2Timeval{}, 0); err != nil {
			return err
		}
	}
	return d.capq.streamOn()
}

// Flush drains the decoder (V4L2_DEC_CMD_STOP, then CAPTURE until the
// LAST buffer) and returns every frame still held, then resumes decoding
// with the reference state kept (end of stream; hw.Decoder.Drain).
func (d *Decoder) Flush() (frames []*video.Frame) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			d.fail(fmt.Errorf("%w: internal error: %v", ErrDevice, r))
		}
		frames = append(frames, d.takeFrames()...)
	}()
	if d.closed || d.err != nil || !d.queued {
		return nil
	}
	deadline := time.Now().Add(d.timeout)
	if !d.capOn {
		// Header not parsed yet: wait for the source change (or for the
		// device to consume everything without one).
		err := d.pump(true, deadline, func() bool { return d.capOn || d.out.queuedCount() == 0 })
		if err != nil && err != ErrTimeout {
			d.fail(err)
			return nil
		}
		if !d.capOn {
			d.queued = false
			return nil
		}
	}
	d.draining = true
	defer func() { d.draining = false }()
	if err := d.stopCmd(); err != nil {
		d.fail(err)
		return nil
	}
	drained := func() bool {
		if !d.lastSeen || d.resPending {
			return false
		}
		// The LAST buffer may belong to a resolution change whose event
		// was not read yet.
		if rc, err := dequeueEvents(d.dev); err == nil && rc {
			d.resPending = true
			return false
		}
		return true
	}
	if err := d.pump(true, deadline, drained); err != nil {
		// Abort the drain: STREAMOFF on either queue ends it.
		if err != ErrTimeout || d.resetLocked() != nil {
			d.fail(err)
		}
		return nil
	}
	d.lastSeen = false
	d.queued = false
	if err := d.resume(); err != nil {
		d.fail(err)
	}
	return nil
}

func (d *Decoder) stopCmd() error {
	if !d.legacyStop {
		c := v4l2DecoderCmd{Cmd: decCmdStop}
		err := d.dev.ioctl(vidiocDecoderCmd, unsafe.Pointer(&c))
		if err == nil {
			return nil
		}
		if err != syscall.ENOTTY && err != syscall.EINVAL {
			return ioErr("VIDIOC_DECODER_CMD STOP", err)
		}
		d.legacyStop = true
	}
	// Pre-4.x drivers: an empty OUTPUT buffer marks the end of stream.
	idx, err := d.freeOutput()
	if err != nil {
		return err
	}
	return d.out.qbuf(idx, []int{0}, d.ts.add(d.ts.last), 0)
}

// resume restarts decoding after a drain (V4L2_DEC_CMD_START, else
// STREAMOFF/STREAMON CAPTURE).
func (d *Decoder) resume() error {
	if !d.legacyStop {
		c := v4l2DecoderCmd{Cmd: decCmdStart}
		if d.dev.ioctl(vidiocDecoderCmd, unsafe.Pointer(&c)) == nil {
			for i, b := range d.capq.bufs {
				if !b.queued {
					if err := d.capq.qbuf(i, nil, v4l2Timeval{}, 0); err != nil {
						return err
					}
				}
			}
			return nil
		}
	}
	return d.restartCapture()
}

// Reset drops all queued input and decoded-but-undelivered frames (seek:
// STREAMOFF/STREAMON on both queues); the next sample must be a key
// frame.
func (d *Decoder) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			d.fail(fmt.Errorf("%w: internal error: %v", ErrDevice, r))
		}
	}()
	if d.closed || d.err != nil {
		return
	}
	if err := d.resetLocked(); err != nil {
		d.fail(err)
	}
}

func (d *Decoder) resetLocked() error {
	for _, f := range d.takeFrames() {
		f.Release()
	}
	d.needKey = true
	d.queued = false
	d.lastSeen, d.restarted, d.draining = false, false, false
	if err := d.out.streamOff(); err != nil {
		return err
	}
	if d.capOn {
		if err := d.restartCapture(); err != nil {
			return err
		}
	}
	return d.out.streamOn()
}

// Close stops both queues and releases the device. Safe to call twice.
func (d *Decoder) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closeLocked()
}

func (d *Decoder) closeLocked() {
	if d.closed || d.dev == nil {
		d.closed = true
		return
	}
	d.closed = true
	defer func() { _ = recover() }()
	if d.out.on {
		_ = d.out.streamOff()
	}
	if d.capq.on {
		_ = d.capq.streamOff()
	}
	d.capq.release()
	d.out.release()
	_ = d.dev.close()
	for _, f := range d.takeFrames() {
		f.Release()
	}
}

// Size returns the current decoded (visible) size, 0x0 before the stream
// header was parsed.
func (d *Decoder) Size() (w, h int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.capOn {
		return 0, 0
	}
	return int(d.layout.vis.Width), int(d.layout.vis.Height)
}
