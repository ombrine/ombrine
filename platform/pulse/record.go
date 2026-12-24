package pulse

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"browser/internal/brand"
	"browser/platform/internal/ptypes"
)

// Record streams (microphone and loopback capture). One record stream per
// connection: CREATE_RECORD_STREAM asks for float32le at the caller's
// rate and channel count (the server resamples and remixes) with a 10 ms
// fragment and ADJUST_LATENCY, the server pushes memblocks on the stream
// channel, and the read loop copies them into a bounded ring (at most
// ptypes.MaxAudioCaptureBuffer, oldest audio dropped first) that Read
// drains. GET_RECORD_LATENCY polling gives the device latency and doubles
// as the liveness check of the server.
//
// Privacy: a microphone stream never records from a monitor source and a
// loopback stream never records from a real input. The source is checked
// after creation and again whenever the server moves the stream; a
// mismatch ends the stream with ErrDeviceLost (or fails Open with
// ErrDeviceNotFound). A stream opened on a named source ends when that
// source disappears, instead of silently continuing on whatever source
// the server rescued it to; a user moving it (pavucontrol) while the
// original still exists is respected.

const (
	cmdCreateRecordStream      = 5
	cmdGetRecordLatency        = 57
	cmdRecordStreamKilled      = 65
	cmdRecordStreamSuspended   = 77
	cmdRecordStreamMoved       = 79
	cmdRecordStreamEvent       = 93
	cmdRecordBufferAttrChanged = 95

	sampleS16LE = 3

	// Server error codes (pulse/def.h).
	errCodeAccess   = 1
	errCodeNoEntity = 5
	errCodeBusy     = 26

	recordFragment = 10 * time.Millisecond
	maxArrivalGap  = 100 * time.Millisecond // cap on "time since the last packet" in Latency
	maxEarlyPkts   = 64
)

// recordTimingInterval is how often the record latency is polled (a
// variable for tests and fuzzing).
var recordTimingInterval = 100 * time.Millisecond

// captureErr wraps a cause with the ptypes capture error it maps to.
type captureErr struct{ kind, cause error }

func (e captureErr) Error() string   { return e.kind.Error() + ": " + e.cause.Error() }
func (e captureErr) Unwrap() []error { return []error{e.kind, e.cause} }

// captureError maps a connection or server error to a ptypes capture
// error: access denied, no such entity and busy map to ErrCaptureDenied,
// ErrDeviceNotFound and ErrDeviceBusy, everything else to def.
func captureError(err, def error) error {
	kind := def
	var se ServerError
	if errors.As(err, &se) {
		switch se {
		case errCodeAccess:
			kind = ptypes.ErrCaptureDenied
		case errCodeNoEntity:
			kind = ptypes.ErrDeviceNotFound
		case errCodeBusy:
			kind = ptypes.ErrDeviceBusy
		}
	}
	if errors.Is(err, kind) {
		return err
	}
	return captureErr{kind, err}
}

func isNoEntity(err error) bool {
	var se ServerError
	return errors.As(err, &se) && se == errCodeNoEntity
}

// recordTarget is what a record stream is allowed to capture.
type recordTarget struct {
	name     string // source name ("" = the server's default source)
	explicit bool   // bound to name: its disappearance ends the stream
	loopback bool   // a monitor source (system audio), never a real input
}

// RecordStream is a capture stream; it implements ptypes.AudioCapture.
type RecordStream struct {
	c      *conn
	cfg    ptypes.AudioCaptureConfig
	target recordTarget
	start  time.Time

	readMu sync.Mutex // one Read at a time

	mu          sync.Mutex
	cond        *sync.Cond
	ready       bool // channel known: memblocks and events are processed
	channel     uint32
	wireFormat  uint8 // sampleFloat32LE or sampleS16LE
	sampleBytes int
	fb          int // wire bytes per frame
	bytesPerSec float64
	ring        []byte // whole frames only; len is a multiple of fb
	head, n     int    // ring read offset and fill (bytes)
	carry       []byte // partial frame left by a misaligned memblock
	received    int64  // wire bytes received since start (incl. dropped)
	lastArrival time.Time
	srcLatency  time.Duration
	suspended   bool
	srcIndex    uint32
	srcName     string
	echoCancel  bool
	checking    bool // a source check is running
	recheck     bool // another move arrived during the check
	closed      bool
	lost        error
	done        chan struct{}

	early      []earlyEvent // events before the CREATE reply was processed
	earlyData  []earlyEvent // memblocks before then (cmd holds the channel)
	earlyBytes int
	earlyLimit int
}

// OpenRecord connects to the PulseAudio (or pipewire-pulse) server and
// opens a capture stream. DeviceID "" records from the server's default
// source (following default changes), "pulse:<source>" from that source;
// with Loopback the monitor of the default sink, or of the sink named by
// DeviceID, is recorded. Errors wrap ptypes.ErrNoCapture (no server),
// ErrDeviceNotFound (unknown source, or a monitor where a microphone was
// asked for), ErrCaptureDenied (server refused access), ErrDeviceBusy or
// ErrCaptureFormat.
func OpenRecord(c ptypes.AudioCaptureConfig) (*RecordStream, error) {
	cfg, err := ptypes.NormalizeAudioCaptureConfig(c)
	if err != nil {
		return nil, err
	}
	if _, err := deviceName(cfg.DeviceID); err != nil {
		return nil, err
	}
	cn, err := dial("")
	if err != nil {
		return nil, captureError(err, ptypes.ErrNoCapture)
	}
	s, err := newRecord(cn, cfg)
	if err != nil {
		cn.close(err)
		return nil, err
	}
	return s, nil
}

// deviceName strips the "pulse:" prefix ("" stays "").
func deviceName(id string) (string, error) {
	if id == "" {
		return "", nil
	}
	name, ok := strings.CutPrefix(id, devicePrefix)
	if !ok || !validDeviceName(name) {
		return "", ptypes.ErrDeviceNotFound
	}
	return name, nil
}

// resolveTarget turns the configuration into the source to record.
func resolveTarget(c *conn, cfg ptypes.AudioCaptureConfig) (recordTarget, error) {
	name, err := deviceName(cfg.DeviceID)
	if err != nil {
		return recordTarget{}, err
	}
	if cfg.Loopback {
		if name == "" {
			si, err := getServerInfo(c)
			if err != nil {
				return recordTarget{}, captureError(err, ptypes.ErrNoCapture)
			}
			name = si.defaultSink
			if !validDeviceName(name) {
				return recordTarget{}, captureErr{ptypes.ErrDeviceNotFound, errors.New("pulse: no default sink")}
			}
		}
		sink, err := getDevice(c, true, 0, name)
		if err != nil {
			return recordTarget{}, captureError(err, ptypes.ErrNoCapture)
		}
		if !validDeviceName(sink.monitorName) {
			return recordTarget{}, captureErr{ptypes.ErrDeviceNotFound, errors.New("pulse: sink has no monitor source")}
		}
		return recordTarget{name: sink.monitorName, explicit: true, loopback: true}, nil
	}
	if name == "" {
		return recordTarget{}, nil // checked once the server picked the source
	}
	src, err := getDevice(c, false, 0, name)
	if err != nil {
		return recordTarget{}, captureError(err, ptypes.ErrNoCapture)
	}
	if src.isMonitorSource() {
		return recordTarget{}, captureErr{ptypes.ErrDeviceNotFound, errors.New("pulse: source is a monitor, not an input")}
	}
	return recordTarget{name: name, explicit: true}, nil
}

// newRecord creates the record stream on an authenticated connection.
func newRecord(c *conn, cfg ptypes.AudioCaptureConfig) (*RecordStream, error) {
	tgt, err := resolveTarget(c, cfg)
	if err != nil {
		return nil, err
	}
	s := &RecordStream{
		c:          c,
		cfg:        cfg,
		target:     tgt,
		start:      time.Now(),
		done:       make(chan struct{}),
		earlyLimit: 4 * cfg.Channels * cfg.SampleRate,
		srcIndex:   invalidIndex,
	}
	s.cond = sync.NewCond(&s.mu)
	c.setEvent(s.event)
	c.setMemblock(s.onMemblock)

	fb := int64(4 * cfg.Channels)
	bps := float64(fb) * float64(cfg.SampleRate)
	align := func(n int64) uint32 { return uint32(max(fb, n-n%fb)) }
	frag := align(int64(bps * recordFragment.Seconds()))
	maxlength := align(int64(bps * ptypes.MaxAudioCaptureBuffer.Seconds()))
	pos := channelMap(ptypes.AudioConfig{SampleRate: cfg.SampleRate, Channels: cfg.Channels})
	props := []string{"media.name", "Capture", "application.name", brand.Name}
	switch {
	case cfg.Loopback:
		props[1] = "System audio capture"
	case cfg.Voice:
		props[1] = "Voice capture"
		// What cubeb (Firefox) asks for: PulseAudio's filter-heuristics and
		// filter-apply then load module-echo-cancel and move the stream.
		props = append(props, "media.role", "phone", "filter.want", "echo-cancel")
	}
	ver := c.version

	r, err := c.call(cmdCreateRecordStream, func(w *tsWriter) {
		w.sampleSpec(sampleFloat32LE, uint8(cfg.Channels), uint32(cfg.SampleRate))
		w.channelMap(pos)
		w.u32(invalidIndex) // source index
		if tgt.name != "" {
			w.str(tgt.name)
		} else {
			w.strNull() // default source
		}
		w.u32(maxlength)
		w.boolean(false) // corked
		w.u32(frag)      // fragsize
		// v12
		w.boolean(false) // no_remap
		w.boolean(false) // no_remix
		w.boolean(false) // fix_format
		w.boolean(false) // fix_rate
		w.boolean(false) // fix_channels
		w.boolean(false) // no_move
		w.boolean(false) // variable_rate
		// v13
		w.boolean(false) // peak_detect
		w.boolean(true)  // adjust_latency
		w.proplist(props...)
		w.u32(invalidIndex) // direct_on_input
		if ver >= 14 {
			w.boolean(false) // early_requests
		}
		if ver >= 15 {
			w.boolean(false) // dont_inhibit_auto_suspend
			w.boolean(false) // fail_on_suspend
		}
		if ver >= 22 {
			w.u8(0) // no format list: the sample spec applies
			w.cvolume(cfg.Channels, volumeNorm)
			w.boolean(false) // muted
			w.boolean(false) // volume_set
			w.boolean(false) // muted_set
			w.boolean(false) // relative_volume
			w.boolean(false) // passthrough
		}
	})
	if err != nil {
		return nil, captureError(err, ptypes.ErrNoCapture)
	}
	channel := r.u32()
	r.u32() // source output index
	r.u32() // maxlength
	r.u32() // fragsize
	format, channels, rate := r.sampleSpec()
	r.channelMap()
	srcIndex := r.u32()
	srcName := r.str()
	suspended := r.boolean()
	latUsec := r.usec()
	if r.err != nil {
		return nil, captureErr{ptypes.ErrNoCapture, errProtocol}
	}
	if (format != sampleFloat32LE && format != sampleS16LE) || int(channels) != cfg.Channels || int(rate) != cfg.SampleRate {
		return nil, fmt.Errorf("%w: server offers format %d, %d channels, %d Hz", ptypes.ErrCaptureFormat, format, channels, rate)
	}
	if tgt.explicit && srcName != "" && srcName != tgt.name {
		return nil, captureErr{ptypes.ErrDeviceNotFound, fmt.Errorf("pulse: server recorded from another source")}
	}

	s.mu.Lock()
	s.channel = channel
	s.wireFormat = format
	s.sampleBytes = 4
	if format == sampleS16LE {
		s.sampleBytes = 2
	}
	s.fb = s.sampleBytes * cfg.Channels
	s.bytesPerSec = float64(s.fb) * float64(cfg.SampleRate)
	frames := int(float64(cfg.SampleRate) * ptypes.MaxAudioCaptureBuffer.Seconds())
	s.ring = make([]byte, max(1, frames)*s.fb)
	s.srcLatency = min(usecDuration(latUsec), ptypes.MaxAudioCaptureBuffer)
	s.suspended = suspended
	s.srcIndex, s.srcName = srcIndex, srcName
	s.ready = true
	early, data := s.early, s.earlyData
	s.early, s.earlyData = nil, nil
	for _, d := range data {
		if d.cmd == channel {
			s.pushLocked(d.b, s.start)
		}
	}
	s.mu.Unlock()
	for _, e := range early {
		s.event(e.cmd, &tsReader{b: e.b})
	}

	// Check what the server actually records from.
	d, err := s.currentSource(srcIndex, srcName)
	if err != nil {
		return nil, captureError(err, ptypes.ErrNoCapture)
	}
	if !s.acceptable(&d) {
		return nil, captureErr{ptypes.ErrDeviceNotFound, errors.New("pulse: the server's source is not of the requested kind (monitor vs input)")}
	}
	s.mu.Lock()
	s.echoCancel = isEchoCancel(&d)
	s.mu.Unlock()

	go s.timingLoop(recordTimingInterval)
	go func() {
		<-c.done
		s.fail(c.closedErr())
	}()
	return s, nil
}

// currentSource looks up the source the stream records from.
func (s *RecordStream) currentSource(index uint32, name string) (devInfo, error) {
	switch {
	case index != invalidIndex:
		return getDevice(s.c, false, index, "")
	case validDeviceName(name):
		return getDevice(s.c, false, 0, name)
	case s.target.name != "":
		return getDevice(s.c, false, 0, s.target.name)
	}
	si, err := getServerInfo(s.c)
	if err != nil {
		return devInfo{}, err
	}
	if !validDeviceName(si.defaultSource) {
		return devInfo{}, ServerError(errCodeNoEntity)
	}
	return getDevice(s.c, false, 0, si.defaultSource)
}

// acceptable reports whether recording from d matches what was granted.
func (s *RecordStream) acceptable(d *devInfo) bool {
	return d.isMonitorSource() == s.target.loopback
}

func isEchoCancel(d *devInfo) bool {
	return strings.Contains(d.driver, "module-echo-cancel")
}

// onMemblock receives audio from the read loop (p is only valid during
// the call).
func (s *RecordStream) onMemblock(channel uint32, p []byte) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		if len(s.earlyData) < maxEarlyPkts && s.earlyBytes+len(p) <= s.earlyLimit {
			s.earlyData = append(s.earlyData, earlyEvent{channel, append([]byte(nil), p...)})
			s.earlyBytes += len(p)
		}
		return
	}
	if channel != s.channel || s.closed || s.lost != nil {
		return
	}
	s.pushLocked(p, now)
}

// pushLocked appends wire bytes, keeping whole frames in the ring and
// dropping the oldest frames beyond its capacity.
func (s *RecordStream) pushLocked(p []byte, now time.Time) {
	if len(p) == 0 {
		return
	}
	s.received += int64(len(p))
	s.lastArrival = now
	if len(s.carry) > 0 {
		need := s.fb - len(s.carry)
		if len(p) < need {
			s.carry = append(s.carry, p...)
			return
		}
		s.carry = append(s.carry, p[:need]...)
		s.pushFrames(s.carry)
		s.carry = s.carry[:0]
		p = p[need:]
	}
	whole := len(p) - len(p)%s.fb
	s.pushFrames(p[:whole])
	s.carry = append(s.carry, p[whole:]...)
	s.cond.Broadcast()
}

func (s *RecordStream) pushFrames(b []byte) {
	size := len(s.ring)
	if len(b) > size {
		b = b[len(b)-size:]
	}
	if over := s.n + len(b) - size; over > 0 {
		s.head = (s.head + over) % size
		s.n -= over
	}
	tail := (s.head + s.n) % size
	k := copy(s.ring[tail:], b)
	copy(s.ring, b[k:])
	s.n += len(b)
}

// event handles server-initiated commands (read loop goroutine).
func (s *RecordStream) event(cmd uint32, r *tsReader) {
	s.mu.Lock()
	if !s.ready {
		if len(s.early) < maxEarlyPkts {
			s.early = append(s.early, earlyEvent{cmd, append([]byte(nil), r.b...)})
		}
		s.mu.Unlock()
		return
	}
	ch := s.channel
	s.mu.Unlock()
	switch cmd {
	case cmdRecordStreamKilled:
		if c := r.u32(); r.err == nil && c == ch {
			err := fmt.Errorf("%w: record stream killed by the server", ptypes.ErrDeviceLost)
			s.fail(err)
			s.c.close(err)
		}
	case cmdRecordStreamSuspended:
		c := r.u32()
		susp := r.boolean()
		if r.err == nil && c == ch {
			s.mu.Lock()
			s.suspended = susp
			s.mu.Unlock()
		}
	case cmdRecordStreamMoved:
		c := r.u32()
		idx := r.u32()
		name := r.str()
		susp := r.boolean()
		if r.err != nil || c != ch {
			return
		}
		s.mu.Lock()
		s.srcIndex, s.srcName, s.suspended = idx, name, susp
		start := !s.checking
		if start {
			s.checking = true
		} else {
			s.recheck = true
		}
		s.mu.Unlock()
		if start {
			go s.checkMoved()
		}
	}
}

// checkMoved re-checks the source after the server moved the stream (one
// check at a time; moves during a check trigger one more).
func (s *RecordStream) checkMoved() {
	defer func() {
		if recover() != nil { // defence in depth: never crash on a server
			s.fail(errProtocol)
		}
	}()
	for {
		s.mu.Lock()
		idx, name := s.srcIndex, s.srcName
		s.mu.Unlock()
		s.verifyMoved(idx, name)
		s.mu.Lock()
		if !s.recheck || s.closed || s.lost != nil {
			s.checking = false
			s.mu.Unlock()
			return
		}
		s.recheck = false
		s.mu.Unlock()
	}
}

func (s *RecordStream) verifyMoved(idx uint32, name string) {
	d, err := s.currentSource(idx, name)
	if err != nil {
		if isNoEntity(err) && s.target.explicit {
			s.lose("source removed")
		}
		return // connection errors end the stream through c.done
	}
	if !s.acceptable(&d) {
		s.lose("moved to a source of another kind (monitor vs input)")
		return
	}
	if s.target.explicit && d.name != s.target.name {
		if _, err := getDevice(s.c, false, 0, s.target.name); isNoEntity(err) {
			s.lose("source removed")
			return
		}
	}
	s.mu.Lock()
	s.echoCancel = isEchoCancel(&d)
	s.mu.Unlock()
}

func (s *RecordStream) lose(why string) {
	err := fmt.Errorf("%w: pulse: %s", ptypes.ErrDeviceLost, why)
	s.fail(err)
	s.c.close(err)
}

// fail marks the stream dead (connection or stream lost).
func (s *RecordStream) fail(cause error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost == nil && !s.closed {
		switch {
		case cause == nil || cause == errClosed:
			s.lost = ptypes.ErrDeviceLost
		case errors.Is(cause, ptypes.ErrDeviceLost):
			s.lost = cause
		default:
			s.lost = fmt.Errorf("%w: %v", ptypes.ErrDeviceLost, cause)
		}
	}
	s.closeDoneLocked()
}

func (s *RecordStream) closeDoneLocked() {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	s.cond.Broadcast()
}

// errLocked returns the stream's error: the loss cause if it was lost
// (also after Close), else ErrCaptureClosed once closed.
func (s *RecordStream) errLocked() error {
	if s.lost != nil {
		return s.lost
	}
	if s.closed {
		return ptypes.ErrCaptureClosed
	}
	return nil
}

// Read implements ptypes.AudioCapture: it fills p completely (blocking
// until the audio was captured) unless the stream is closed or lost.
func (s *RecordStream) Read(p []float32) (int, error) {
	ch := s.cfg.Channels
	if len(p) == 0 || len(p)%ch != 0 {
		return 0, ptypes.ErrCaptureFormat
	}
	s.readMu.Lock()
	defer s.readMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	filled := 0
	for filled < len(p) {
		for s.n < s.fb && s.errLocked() == nil {
			s.cond.Wait()
		}
		if err := s.errLocked(); err != nil {
			return filled, err
		}
		frames := min(s.n/s.fb, (len(p)-filled)/ch)
		s.convertLocked(p[filled : filled+frames*ch])
		filled += frames * ch
	}
	return filled, nil
}

// convertLocked moves len(out) samples from the ring into out.
func (s *RecordStream) convertLocked(out []float32) {
	nb := len(out) * s.sampleBytes
	size := len(s.ring)
	first := min(nb, size-s.head)
	k := s.decode(out, s.ring[s.head:s.head+first])
	s.decode(out[k:], s.ring[:nb-first])
	s.head = (s.head + nb) % size
	s.n -= nb
}

// decode converts wire samples to float32 in [-1, 1] (NaN becomes 0) and
// returns the number of samples written.
func (s *RecordStream) decode(out []float32, b []byte) int {
	if s.sampleBytes == 2 {
		n := len(b) / 2
		for i := 0; i < n; i++ {
			out[i] = float32(int16(binary.LittleEndian.Uint16(b[2*i:]))) / 32768
		}
		return n
	}
	n := len(b) / 4
	for i := 0; i < n; i++ {
		v := math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
		switch {
		case v != v:
			v = 0
		case v > 1:
			v = 1
		case v < -1:
			v = -1
		}
		out[i] = v
	}
	return n
}

// Position implements ptypes.AudioCapture: frames received from the
// server (read, buffered or dropped) and their capture time estimate.
func (s *RecordStream) Position() (int64, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fb == 0 || s.received < int64(s.fb) {
		return 0, s.start
	}
	return s.received / int64(s.fb), s.lastArrival.Add(-s.srcLatency)
}

// Latency implements ptypes.AudioCapture: device latency + time since the
// last packet + buffered audio.
func (s *RecordStream) Latency() time.Duration {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	lat := s.srcLatency
	if s.bytesPerSec > 0 {
		lat += time.Duration(float64(s.n+len(s.carry)) / s.bytesPerSec * float64(time.Second))
	}
	if s.received > 0 && !s.suspended && s.errLocked() == nil {
		lat += max(0, min(now.Sub(s.lastArrival), maxArrivalGap))
	}
	return lat
}

// Processing implements ptypes.AudioCapture. Echo cancellation is
// reported only when the stream verifiably records from PulseAudio's
// module-echo-cancel source.
func (s *RecordStream) Processing() ptypes.AudioProcessingFlags {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ptypes.AudioProcessingFlags{EchoCancelled: s.echoCancel}
}

// Config implements ptypes.AudioCapture.
func (s *RecordStream) Config() ptypes.AudioCaptureConfig { return s.cfg }

// Done implements ptypes.AudioCapture.
func (s *RecordStream) Done() <-chan struct{} { return s.done }

// Err implements ptypes.AudioCapture.
func (s *RecordStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errLocked()
}

// Close implements ptypes.AudioCapture. Closing the connection deletes the
// stream on the server, so Close never waits for it.
func (s *RecordStream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.closeDoneLocked()
	s.mu.Unlock()
	s.c.close(errClosed)
	return nil
}

// timingLoop polls the record latency while the stream lives.
func (s *RecordStream) timingLoop(interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		}
		if err := s.updateTiming(); err != nil {
			return
		}
	}
}

// updateTiming runs one GET_RECORD_LATENCY round trip.
func (s *RecordStream) updateTiming() error {
	s.mu.Lock()
	ch := s.channel
	s.mu.Unlock()
	t0 := time.Now()
	r, err := s.c.call(cmdGetRecordLatency, func(w *tsWriter) {
		w.u32(ch)
		us := t0.UnixMicro()
		w.timeval(uint32(us/1e6), uint32(us%1e6))
	})
	if err != nil {
		if _, ok := err.(ServerError); ok {
			return nil
		}
		s.fail(err)
		return err
	}
	r.usec() // monitor (sink) latency
	src := r.usec()
	r.boolean() // running
	r.timeval()
	r.timeval()
	r.s64() // write index
	r.s64() // read index
	if r.err != nil {
		s.fail(errProtocol)
		s.c.close(errProtocol)
		return errProtocol
	}
	s.mu.Lock()
	s.srcLatency = min(usecDuration(src), ptypes.MaxAudioCaptureBuffer)
	s.mu.Unlock()
	return nil
}

var _ ptypes.AudioCapture = (*RecordStream)(nil)
