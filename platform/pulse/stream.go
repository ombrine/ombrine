package pulse

import (
	"encoding/binary"
	"fmt"
	"math"
	"sync"
	"time"

	"browser/internal/brand"
	"browser/platform/internal/ptypes"
)

// Channel positions (pulse/channelmap.h).
const (
	posMono             = 0
	posFrontLeft        = 1
	posFrontRight       = 2
	posFrontCenter      = 3
	posRearCenter       = 4
	posRearLeft         = 5
	posRearRight        = 6
	posLFE              = 7
	posFrontLeftCenter  = 8
	posFrontRightCenter = 9
	posSideLeft         = 10
	posSideRight        = 11
	posAux0             = 12
)

// maskPositions maps WAVE channel-mask bits (in bit order) to PulseAudio
// positions.
var maskPositions = [...]uint8{
	posFrontLeft, posFrontRight, posFrontCenter, posLFE, posRearLeft, posRearRight,
	posFrontLeftCenter, posFrontRightCenter, posRearCenter, posSideLeft, posSideRight,
}

func channelMap(c ptypes.AudioConfig) []uint8 {
	if c.Channels == 1 {
		return []uint8{posMono}
	}
	mask := c.EffectiveChannelMask()
	pos := make([]uint8, 0, c.Channels)
	for bit := 0; bit < len(maskPositions) && len(pos) < c.Channels; bit++ {
		if mask&(1<<bit) != 0 {
			pos = append(pos, maskPositions[bit])
		}
	}
	for aux := uint8(posAux0); len(pos) < c.Channels; aux++ {
		pos = append(pos, aux)
	}
	return pos
}

const (
	defaultLatency = 100 * time.Millisecond
	minLatency     = 20 * time.Millisecond
	maxLatency     = 2 * time.Second
	timingInterval = 100 * time.Millisecond
	maxChunkBytes  = 32 << 10 // memblock payload per packet
	maxRequested   = 64 << 20 // cap on outstanding server requests
	maxExtrapolate = 3 * timingInterval
)

// Stream is a playback stream; it implements platform.AudioStream.
type Stream struct {
	c           *conn
	cfg         ptypes.AudioConfig
	channel     uint32 // server stream index (memblock channel)
	frameBytes  int
	bytesPerSec float64

	wmu sync.Mutex // one Write at a time; owns pcm
	pcm []byte

	mu        sync.Mutex
	cond      *sync.Cond
	requested int64 // bytes the server asked for and we have not sent
	written   int64 // bytes sent (our write index estimate)
	flushGen  uint64
	corked    bool
	closed    bool
	lost      error
	done      chan struct{}

	// Timing (protected by mu).
	measPlayed  int64     // audible bytes at measAt
	measAt      time.Time // local time of the measurement
	measPlaying bool
	lastPos     int64 // last value returned by Position (monotonic)
	sinkLatency time.Duration
	timingKick  chan struct{}
	attr        [4]uint32 // server buffer attributes: maxlength, tlength, prebuf, minreq
	ready       bool      // channel known; events are processed
	early       []earlyEvent
}

// Open connects to the PulseAudio (or pipewire-pulse) server and creates
// a playback stream. It returns ptypes.ErrNoAudio wrapped with the cause
// when no server is reachable.
func Open(cfg ptypes.AudioConfig) (*Stream, error) {
	if err := ptypes.ValidAudioConfig(cfg); err != nil {
		return nil, err
	}
	c, err := dial(cfg.Name)
	if err != nil {
		return nil, joinNoAudio(err)
	}
	s, err := newStream(c, cfg)
	if err != nil {
		c.close(err)
		return nil, joinNoAudio(err)
	}
	return s, nil
}

type noAudioErr struct{ cause error }

func (e noAudioErr) Error() string   { return ptypes.ErrNoAudio.Error() + ": " + e.cause.Error() }
func (e noAudioErr) Unwrap() []error { return []error{ptypes.ErrNoAudio, e.cause} }
func joinNoAudio(err error) error    { return noAudioErr{err} }

// newStream creates the playback stream on an authenticated connection.
func newStream(c *conn, cfg ptypes.AudioConfig) (*Stream, error) {
	s := &Stream{
		c:           c,
		cfg:         cfg,
		frameBytes:  4 * cfg.Channels,
		bytesPerSec: float64(4 * cfg.Channels * cfg.SampleRate),
		done:        make(chan struct{}),
		timingKick:  make(chan struct{}, 1),
	}
	s.cond = sync.NewCond(&s.mu)
	c.setEvent(s.event)

	lat := cfg.TargetLatency
	if lat == 0 {
		lat = defaultLatency
	}
	lat = max(minLatency, min(lat, maxLatency))
	tlength := s.alignBytes(s.durationBytes(lat))
	minreq := s.alignBytes(tlength / 4)
	maxlength := tlength * 2
	pos := channelMap(cfg)
	name := cfg.Name
	if name == "" {
		name = "Playback"
	}
	ver := c.version

	r, err := c.call(cmdCreatePlaybackStream, func(w *tsWriter) {
		w.sampleSpec(sampleFloat32LE, uint8(cfg.Channels), uint32(cfg.SampleRate))
		w.channelMap(pos)
		w.u32(invalidIndex) // sink index: default sink
		w.strNull()         // sink name
		w.u32(uint32(maxlength))
		w.boolean(false) // corked
		w.u32(uint32(tlength))
		w.u32(invalidIndex) // prebuf: server default (= tlength)
		w.u32(uint32(minreq))
		w.u32(0) // sync id
		w.cvolume(cfg.Channels, volumeNorm)
		// v12
		w.boolean(false) // no_remap
		w.boolean(false) // no_remix
		w.boolean(false) // fix_format
		w.boolean(false) // fix_rate
		w.boolean(false) // fix_channels
		w.boolean(false) // no_move
		w.boolean(false) // variable_rate
		// v13
		w.boolean(false) // muted
		w.boolean(true)  // adjust_latency
		w.proplist("media.name", name, "media.role", "video", "application.name", brand.Name)
		if ver >= 14 {
			w.boolean(false) // volume_set
			w.boolean(false) // early_requests
		}
		if ver >= 15 {
			w.boolean(false) // muted_set
			w.boolean(false) // dont_inhibit_auto_suspend
			w.boolean(false) // fail_on_suspend
		}
		if ver >= 17 {
			w.boolean(false) // relative_volume
		}
		if ver >= 18 {
			w.boolean(false) // passthrough
		}
		if ver >= 21 {
			w.u8(0) // no format list: the sample spec applies
		}
	})
	if err != nil {
		return nil, err
	}
	channel := r.u32()
	r.u32() // sink input index
	missing := r.u32()
	s.attr = [4]uint32{r.u32(), r.u32(), r.u32(), r.u32()} // maxlength, tlength, prebuf, minreq
	r.sampleSpec()
	r.channelMap()
	r.u32() // sink index
	r.str() // sink name
	r.boolean()
	sinkUsec := r.usec()
	if r.err != nil {
		return nil, errProtocol
	}
	s.mu.Lock()
	s.channel = channel
	s.requested = min(int64(missing), maxRequested)
	s.sinkLatency = usecDuration(sinkUsec)
	s.measAt = time.Now()
	s.ready = true
	early := s.early
	s.early = nil
	s.mu.Unlock()
	for _, e := range early {
		s.event(e.cmd, &tsReader{b: e.b})
	}
	go s.timingLoop()
	go func() {
		<-c.done
		s.fail(c.closedErr())
	}()
	return s, nil
}

func usecDuration(u uint64) time.Duration {
	if u > uint64(time.Hour/time.Microsecond) {
		return time.Hour
	}
	return time.Duration(u) * time.Microsecond
}

func (s *Stream) durationBytes(d time.Duration) int64 {
	return int64(d.Seconds() * s.bytesPerSec)
}

func (s *Stream) alignBytes(n int64) int64 {
	fb := int64(s.frameBytes)
	n -= n % fb
	if n < fb {
		n = fb
	}
	return n
}

type earlyEvent struct {
	cmd uint32
	b   []byte
}

// event handles server-initiated commands (read loop goroutine). It must
// not block on anything that waits for the read loop. Events that arrive
// before the CREATE reply has been processed are queued (bounded) and
// replayed once the stream channel is known.
func (s *Stream) event(cmd uint32, r *tsReader) {
	s.mu.Lock()
	if !s.ready {
		if len(s.early) < 64 {
			s.early = append(s.early, earlyEvent{cmd, append([]byte(nil), r.b...)})
		}
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	switch cmd {
	case cmdRequest:
		ch := r.u32()
		n := r.u32()
		if r.err != nil || ch != s.channel {
			return
		}
		s.mu.Lock()
		s.requested = min(s.requested+int64(n), maxRequested)
		s.cond.Broadcast()
		s.mu.Unlock()
	case cmdPlaybackStreamKilled:
		ch := r.u32()
		if r.err == nil && ch == s.channel {
			go s.c.close(ptypes.ErrAudioLost)
		}
	case cmdUnderflow, cmdStarted, cmdOverflow:
		ch := r.u32()
		if r.err == nil && ch == s.channel {
			s.kickTiming()
		}
	case cmdPlaybackStreamMoved:
		// Default sink changed (headphones plugged, ...): the server
		// moved us; refresh the latency.
		s.kickTiming()
	}
}

func (s *Stream) kickTiming() {
	select {
	case s.timingKick <- struct{}{}:
	default:
	}
}

// fail marks the stream dead (connection or stream lost).
func (s *Stream) fail(cause error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost == nil && !s.closed {
		if cause == nil || cause == errClosed {
			s.lost = ptypes.ErrAudioLost
		} else {
			s.lost = fmt.Errorf("%w: %v", ptypes.ErrAudioLost, cause)
		}
	}
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	s.cond.Broadcast()
}

// errLocked returns the error for operations on a dead stream.
func (s *Stream) errLocked() error {
	if s.closed {
		return ptypes.ErrAudioClosed
	}
	return s.lost
}

// Config implements AudioStream.
func (s *Stream) Config() ptypes.AudioConfig { return s.cfg }

// Done implements AudioStream.
func (s *Stream) Done() <-chan struct{} { return s.done }

// Err implements AudioStream.
func (s *Stream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errLocked()
}

// Writable implements AudioStream.
func (s *Stream) Writable() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errLocked() != nil {
		return 0
	}
	return int(s.requested / int64(s.frameBytes))
}

// Write implements AudioStream.
func (s *Stream) Write(p []float32) (int, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	ch := s.cfg.Channels
	if len(p)%ch != 0 {
		return 0, ptypes.ErrAudioFormat
	}
	total := len(p)
	done := 0
	for done < total {
		s.mu.Lock()
		for s.requested < int64(s.frameBytes) && s.errLocked() == nil {
			s.cond.Wait()
		}
		if err := s.errLocked(); err != nil {
			s.mu.Unlock()
			return done, err
		}
		nb := min(s.requested, int64((total-done)*4), maxChunkBytes)
		nb -= nb % int64(s.frameBytes)
		s.requested -= nb
		s.mu.Unlock()

		ns := int(nb / 4)
		if cap(s.pcm) < int(nb) {
			s.pcm = make([]byte, nb)
		}
		buf := s.pcm[:nb]
		for i, v := range p[done : done+ns] {
			binary.LittleEndian.PutUint32(buf[4*i:], math.Float32bits(v))
		}
		if err := s.c.writePacket(s.channel, buf, false); err != nil {
			s.fail(err)
			return done, s.Err()
		}
		s.mu.Lock()
		s.written += nb
		s.mu.Unlock()
		done += ns
	}
	return done, nil
}

// Position implements AudioStream: the audible frame count, extrapolated
// from the last timing measurement while playing, never decreasing.
func (s *Stream) Position() (int64, time.Time) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.positionLocked(now) / int64(s.frameBytes), now
}

func (s *Stream) positionLocked(now time.Time) int64 {
	est := s.measPlayed
	if s.measPlaying && !s.corked && s.errLocked() == nil {
		dt := min(now.Sub(s.measAt), maxExtrapolate)
		if dt > 0 {
			est += int64(dt.Seconds() * s.bytesPerSec)
		}
	}
	if est > s.written {
		est = s.written
	}
	if est < s.lastPos {
		est = s.lastPos
	}
	s.lastPos = est
	return est
}

// Latency implements AudioStream.
func (s *Stream) Latency() time.Duration {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	buffered := s.written - s.positionLocked(now)
	return time.Duration(float64(buffered) / s.bytesPerSec * float64(time.Second))
}

// Pause implements AudioStream.
func (s *Stream) Pause() error { return s.cork(true) }

// Resume implements AudioStream.
func (s *Stream) Resume() error { return s.cork(false) }

func (s *Stream) cork(on bool) error {
	s.mu.Lock()
	if err := s.errLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	if on {
		// Freeze the clock at the current estimate.
		now := time.Now()
		s.measPlayed = s.positionLocked(now)
		s.measAt = now
		s.measPlaying = false
	}
	s.corked = on
	s.cond.Broadcast()
	s.mu.Unlock()
	_, err := s.c.call(cmdCorkPlaybackStream, func(w *tsWriter) {
		w.u32(s.channel)
		w.boolean(on)
	})
	if err != nil {
		return s.opErr(err)
	}
	s.kickTiming()
	return nil
}

// opErr converts a failed request into the stream's error.
func (s *Stream) opErr(err error) error {
	if _, ok := err.(ServerError); ok {
		return err
	}
	s.fail(err)
	return s.Err()
}

// Flush implements AudioStream.
func (s *Stream) Flush() error {
	s.mu.Lock()
	if err := s.errLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	_, err := s.c.call(cmdFlushPlaybackStream, func(w *tsWriter) { w.u32(s.channel) })
	if err != nil {
		return s.opErr(err)
	}
	s.mu.Lock()
	now := time.Now()
	pos := s.positionLocked(now)
	s.flushGen++
	s.written = pos
	s.measPlayed = pos
	s.measAt = now
	s.measPlaying = false
	s.mu.Unlock()
	s.kickTiming()
	return nil
}

// Drain implements AudioStream.
func (s *Stream) Drain() error {
	s.mu.Lock()
	if err := s.errLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	pending := time.Duration(float64(s.written-s.positionLocked(time.Now())) / s.bytesPerSec * float64(time.Second))
	corked := s.corked
	s.mu.Unlock()
	if corked {
		// A corked stream never drains; wait for Resume or Close.
		s.mu.Lock()
		for s.corked && s.errLocked() == nil {
			s.cond.Wait()
		}
		err := s.errLocked()
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	if err := s.errLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	target := s.written
	gen := s.flushGen
	pending = time.Duration(float64(s.written-s.positionLocked(time.Now())) / s.bytesPerSec * float64(time.Second))
	s.mu.Unlock()
	wait := min(max(pending, 0)+s.sinkLatencyNow(), maxDrainWait)
	_, err := s.c.callTimeout(cmdDrainPlaybackStream, func(w *tsWriter) { w.u32(s.channel) },
		wait+replyTimeout, false)
	if err != nil {
		return s.opErr(err)
	}
	// The server confirmed every byte written before Drain has played out
	// through the sink; advance the clock floor to target so Position does
	// not remain behind by sinkLatency after underrun.
	now := time.Now()
	s.mu.Lock()
	if s.flushGen == gen && s.errLocked() == nil {
		if target > s.measPlayed {
			s.measPlayed = target
		}
		if target > s.lastPos {
			s.lastPos = target
		}
		s.measAt = now
		s.measPlaying = false
	}
	s.mu.Unlock()
	s.kickTiming()
	return nil
}

func (s *Stream) sinkLatencyNow() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sinkLatency
}

// Close implements AudioStream.
func (s *Stream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	alive := s.lost == nil
	s.closed = true
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	s.cond.Broadcast()
	s.mu.Unlock()
	if alive {
		s.c.callTimeout(cmdDeletePlaybackStream, func(w *tsWriter) { w.u32(s.channel) }, time.Second, false)
	}
	s.c.close(errClosed)
	return nil
}

// timingLoop polls the server's playback timing while the stream lives.
func (s *Stream) timingLoop() {
	t := time.NewTicker(timingInterval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		case <-s.timingKick:
		}
		s.mu.Lock()
		corked := s.corked
		s.mu.Unlock()
		if corked {
			continue
		}
		if err := s.updateTiming(); err != nil {
			return
		}
	}
}

// updateTiming runs one GET_PLAYBACK_LATENCY round trip.
func (s *Stream) updateTiming() error {
	t0 := time.Now()
	r, err := s.c.call(cmdGetPlaybackLatency, func(w *tsWriter) {
		w.u32(s.channel)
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
	t1 := time.Now()
	sinkUsec := r.usec()
	r.usec() // source latency
	playing := r.boolean()
	r.timeval()
	r.timeval()
	r.s64() // write index
	readIndex := r.s64()
	if r.err != nil {
		s.fail(errProtocol)
		return errProtocol
	}
	sinkLat := usecDuration(sinkUsec)
	at := t0.Add(t1.Sub(t0) / 2)
	audible := readIndex - s.durationBytes(sinkLat)
	if audible < 0 {
		audible = 0
	}
	s.mu.Lock()
	s.sinkLatency = sinkLat
	if !s.corked {
		s.measPlayed = audible
		s.measAt = at
		s.measPlaying = playing
	}
	s.mu.Unlock()
	return nil
}

var _ ptypes.AudioStream = (*Stream)(nil)
