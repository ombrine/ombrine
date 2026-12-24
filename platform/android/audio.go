//go:build linux

package android

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"browser/platform/internal/ptypes"
)

// Audio output (android/PROTOCOL.md, "Audio output"). Each stream is an
// AudioTrack in the shell, fed over its own Unix stream socket: the
// browser creates the socket pair and hands one end to the shell with
// REQUEST 11; float32 PCM (mono or stereo: more channels are mixed down
// here) and control messages go one way, position reports come back.
// The browser never queues more than the stream's buffer (credit from
// the reports), so the shell's AudioTrack.write never blocks for long
// and the latency stays what was asked for.

const reqAudio = 11 // items: rate, channels, buffer frames, name; 1 fd (stream socket) → OK, 1 item: credit frames

// Stream socket messages: u32 type, u32 length (little-endian), payload.
const (
	aData    = 1 // float32 LE interleaved samples
	aPause   = 2
	aResume  = 3
	aFlush   = 4 // epoch u32: the epoch that starts now
	aAudible = 5 // u32 1 when the stream has played sound in the last 2 s, 0 when not

	aPos = 101 // epoch u32, flags u32, consumed i64, played i64, lag i64

	aHeader     = 8
	aMaxPayload = 1 << 16
	aPosLen     = 32
)

// Request flags (REQUEST 11).
const (
	audioLowLatency = 1 // TargetLatency ≤ 50 ms: AudioTrack PERFORMANCE_MODE_LOW_LATENCY
	audioCall       = 2 // a call's voice output: keeps playing in the background
)

const (
	audioDefaultLatency = 100 * time.Millisecond
	audioMinLatency     = 10 * time.Millisecond
	audioMaxLatency     = 500 * time.Millisecond
	audibleHold         = 2 * time.Second
	audibleLevel        = 1e-4 // about -80 dBFS
	audioOpenTimeout    = 5 * time.Second
	audioWriteTimeout   = 5 * time.Second
	maxLag              = time.Second
)

// openAudio implements hostsvc.Host.Audio.
func (w *Window) openAudio(c ptypes.AudioConfig) (ptypes.AudioStream, error) {
	if err := ptypes.ValidAudioConfig(c); err != nil {
		return nil, err
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ptypes.ErrNoAudio, err)
	}
	wch := min(c.Channels, 2)
	lat := c.TargetLatency
	var flags uint32
	if lat > 0 && lat <= 50*time.Millisecond {
		flags |= audioLowLatency
	}
	if lat <= 0 {
		lat = audioDefaultLatency
	}
	lat = min(max(lat, audioMinLatency), audioMaxLatency)
	if strings.HasSuffix(c.Name, " call") { // engine/rtcaudio.go names voice outputs "<brand> call"
		flags |= audioCall
	}
	capFrames := int64(lat.Seconds() * float64(c.SampleRate))
	items := []string{strconv.Itoa(c.SampleRate), strconv.Itoa(wch), strconv.FormatInt(capFrames, 10), clipName(c.Name)}
	r, rfds, err := w.c.request(reqAudio, flags, items, audioOpenTimeout, fds[1])
	syscall.Close(fds[1])
	closeFDs(rfds)
	if err == nil && r.status != replyOK {
		err = errors.New("refused")
		if len(r.items) > 0 {
			err = errors.New(r.items[0])
		}
	}
	if err != nil {
		syscall.Close(fds[0])
		return nil, fmt.Errorf("%w (android: %v)", ptypes.ErrNoAudio, err)
	}
	if len(r.items) > 0 { // the shell's credit: what its track holds (at least the asked buffer)
		if n, err := strconv.ParseInt(r.items[0], 10, 64); err == nil && n > 0 && n <= int64(c.SampleRate) {
			capFrames = n
		}
	}
	f := os.NewFile(uintptr(fds[0]), "audio")
	conn, err := net.FileConn(f)
	f.Close()
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ptypes.ErrNoAudio, err)
	}
	return newAudioStream(c, conn, wch, capFrames), nil
}

func clipName(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.ToValidUTF8(s, "")
}

// audioStream is one AudioTrack in the shell (ptypes.AudioStream).
type audioStream struct {
	cfg       ptypes.AudioConfig
	c         net.Conn
	wch       int
	capFrames int64
	mix       [][2]float32 // per input channel: gains to L and R (more than 2 channels)

	wmu  sync.Mutex // socket writes; taken before mu
	wbuf []byte

	mu        sync.Mutex
	wake      chan struct{} // closed and replaced on every change
	epoch     uint32
	sent      int64 // frames sent in this epoch
	consumed  int64 // frames the shell's track consumed in this epoch (reports)
	played    int64 // frames played since open (monotonic)
	at        time.Time
	lag       int64 // frames consumed but not yet heard
	paused    bool
	closed    bool
	lost      bool
	done      chan struct{}
	lastSound time.Time
	audible   bool // last AUDIBLE value sent
}

func newAudioStream(cfg ptypes.AudioConfig, c net.Conn, wch int, capFrames int64) *audioStream {
	s := &audioStream{cfg: cfg, c: c, wch: wch, capFrames: max(capFrames, 1), wake: make(chan struct{}), done: make(chan struct{}), at: time.Now()}
	if cfg.Channels > 2 {
		s.mix = downmix(cfg.Channels, cfg.ChannelMask)
	}
	go s.readLoop()
	return s
}

// downmix returns the stereo gains of each channel of a WAVE-ordered
// layout (mask 0: the default for n), scaled so that a full-scale
// signal on every channel does not clip.
func downmix(n int, mask uint32) [][2]float32 {
	if mask == 0 {
		mask = ptypes.DefaultChannelMask(n)
	}
	const h = 0.7071
	g := make([][2]float32, n)
	bit := 0
	for i := range g {
		for bit < 32 && mask&(1<<bit) == 0 {
			bit++
		}
		switch bit {
		case 0, 6: // FL, FLC
			g[i] = [2]float32{1, 0}
		case 1, 7: // FR, FRC
			g[i] = [2]float32{0, 1}
		case 2: // FC
			g[i] = [2]float32{h, h}
		case 3: // LFE
		case 4, 9: // BL, SL
			g[i] = [2]float32{h, 0}
		case 5, 10: // BR, SR
			g[i] = [2]float32{0, h}
		default: // BC, top and unknown channels (or a mask with too few bits)
			g[i] = [2]float32{0.5, 0.5}
		}
		bit++
	}
	var l, r float32
	for _, x := range g {
		l += x[0]
		r += x[1]
	}
	if m := max(l, r); m > 1 {
		for i := range g {
			g[i][0] /= m
			g[i][1] /= m
		}
	}
	return g
}

// signal wakes every waiter (mu held).
func (s *audioStream) signal() {
	close(s.wake)
	s.wake = make(chan struct{})
}

// wait releases mu until signalled or d passes (mu held on return).
func (s *audioStream) wait(d time.Duration) {
	wake := s.wake
	s.mu.Unlock()
	t := time.NewTimer(d)
	select {
	case <-wake:
	case <-t.C:
	}
	t.Stop()
	s.mu.Lock()
}

func (s *audioStream) errLocked() error {
	switch {
	case s.closed:
		return ptypes.ErrAudioClosed
	case s.lost:
		return ptypes.ErrAudioLost
	}
	return nil
}

// lose marks the stream lost (the shell or its track went away).
func (s *audioStream) lose() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.lost {
		return
	}
	s.lost = true
	close(s.done)
	s.signal()
	s.c.Close()
}

// readLoop applies the shell's position reports until the socket closes.
func (s *audioStream) readLoop() {
	var h [aHeader]byte
	var p [aPosLen]byte
	for {
		if _, err := io.ReadFull(s.c, h[:]); err != nil {
			s.lose()
			return
		}
		typ, n := binary.LittleEndian.Uint32(h[0:]), binary.LittleEndian.Uint32(h[4:])
		if typ != aPos || n != aPosLen {
			s.lose() // the shell sends nothing else
			return
		}
		if _, err := io.ReadFull(s.c, p[:]); err != nil {
			s.lose()
			return
		}
		s.report(p[:])
	}
}

func (s *audioStream) report(p []byte) {
	epoch := binary.LittleEndian.Uint32(p[0:])
	consumed := int64(binary.LittleEndian.Uint64(p[8:]))
	played := int64(binary.LittleEndian.Uint64(p[16:]))
	lag := int64(binary.LittleEndian.Uint64(p[24:]))
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch == s.epoch && consumed >= 0 {
		s.consumed = min(consumed, s.sent)
	}
	if played > s.played {
		s.played = played
	}
	s.at = time.Now()
	s.lag = min(max(lag, 0), int64(maxLag.Seconds()*float64(s.cfg.SampleRate)))
	s.signal()
}

// sendLocked writes one message (wmu held).
func (s *audioStream) sendLocked(typ uint32, payload []byte) error {
	var h [aHeader]byte
	binary.LittleEndian.PutUint32(h[0:], typ)
	binary.LittleEndian.PutUint32(h[4:], uint32(len(payload)))
	s.c.SetWriteDeadline(time.Now().Add(audioWriteTimeout))
	if _, err := s.c.Write(h[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := s.c.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// control applies a state change and sends its message; apply runs with
// mu held and returns the payload.
func (s *audioStream) control(typ uint32, apply func() []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	if err := s.errLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	payload := apply()
	s.signal()
	s.mu.Unlock()
	if err := s.sendLocked(typ, payload); err != nil {
		s.lose()
		return ptypes.ErrAudioLost
	}
	return nil
}

// Write implements ptypes.AudioStream.
func (s *audioStream) Write(p []float32) (int, error) {
	ch := s.cfg.Channels
	if len(p)%ch != 0 {
		return 0, ptypes.ErrAudioFormat
	}
	done := 0
	for done < len(p) {
		n, err := s.writeSome(p[done:])
		done += n * ch
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// writeSome sends up to one message of p's frames once there is credit
// and returns how many frames it sent.
func (s *audioStream) writeSome(p []float32) (int, error) {
	ch := s.cfg.Channels
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	for {
		if err := s.errLocked(); err != nil {
			s.mu.Unlock()
			return 0, err
		}
		space := s.capFrames - (s.sent - s.consumed)
		if space > 0 {
			break
		}
		// no credit: wait for a report without blocking Pause, Flush
		// or Close (they take wmu)
		s.wmu.Unlock()
		s.wait(100 * time.Millisecond)
		s.mu.Unlock()
		s.wmu.Lock()
		s.mu.Lock()
	}
	space := s.capFrames - (s.sent - s.consumed)
	n := int(min(int64(len(p)/ch), space, int64(aMaxPayload/(4*s.wch))))
	s.sent += int64(n)
	now := time.Now()
	sound := false
	for _, v := range p[:n*ch] {
		if v > audibleLevel || v < -audibleLevel {
			sound = true
			break
		}
	}
	if sound {
		s.lastSound = now
	}
	var flag []byte
	if want := now.Sub(s.lastSound) < audibleHold; want != s.audible {
		s.audible = want
		flag = binary.LittleEndian.AppendUint32(nil, b2u(want))
	}
	s.mu.Unlock()
	buf := s.encode(p[:n*ch])
	err := s.sendLocked(aData, buf)
	if err == nil && flag != nil {
		err = s.sendLocked(aAudible, flag)
	}
	if err != nil {
		s.lose()
		return n, ptypes.ErrAudioLost
	}
	return n, nil
}

func b2u(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// encode converts frames to the wire format (wmu held).
func (s *audioStream) encode(p []float32) []byte {
	ch := s.cfg.Channels
	frames := len(p) / ch
	need := frames * s.wch * 4
	if cap(s.wbuf) < need {
		s.wbuf = make([]byte, need)
	}
	b := s.wbuf[:need]
	if s.mix == nil {
		for i, v := range p {
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(v))
		}
		return b
	}
	for f := 0; f < frames; f++ {
		var l, r float32
		for c, g := range s.mix {
			v := p[f*ch+c]
			l += v * g[0]
			r += v * g[1]
		}
		binary.LittleEndian.PutUint32(b[8*f:], math.Float32bits(l))
		binary.LittleEndian.PutUint32(b[8*f+4:], math.Float32bits(r))
	}
	return b
}

// Writable implements ptypes.AudioStream.
func (s *audioStream) Writable() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errLocked() != nil {
		return 0
	}
	return int(max(s.capFrames-(s.sent-s.consumed), 0))
}

// Position implements ptypes.AudioStream.
func (s *audioStream) Position() (int64, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.played, s.at
}

// Latency implements ptypes.AudioStream.
func (s *audioStream) Latency() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.sent - s.consumed + s.lag
	return time.Duration(float64(f) / float64(s.cfg.SampleRate) * float64(time.Second))
}

// Pause implements ptypes.AudioStream.
func (s *audioStream) Pause() error {
	return s.control(aPause, func() []byte { s.paused = true; return nil })
}

// Resume implements ptypes.AudioStream. It also undoes a pause the
// system imposed (headphones unplugged, audio focus lost for good):
// the user played the media again.
func (s *audioStream) Resume() error {
	return s.control(aResume, func() []byte { s.paused = false; return nil })
}

// Flush implements ptypes.AudioStream.
func (s *audioStream) Flush() error {
	return s.control(aFlush, func() []byte {
		s.epoch++
		s.sent, s.consumed = 0, 0
		return binary.LittleEndian.AppendUint32(nil, s.epoch)
	})
}

// Drain implements ptypes.AudioStream. The free part of the buffer is
// filled with silence first: an AudioTrack starts (after opening or a
// flush) only once its buffer is full, so a short sound would never play.
func (s *audioStream) Drain() error {
	s.mu.Lock()
	free := s.capFrames - (s.sent - s.consumed)
	s.mu.Unlock()
	if free > 0 {
		if _, err := s.Write(make([]float32, int(free)*s.cfg.Channels)); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if err := s.errLocked(); err != nil {
			return err
		}
		if s.consumed >= s.sent {
			lag := time.Duration(float64(s.lag) / float64(s.cfg.SampleRate) * float64(time.Second))
			if lag > 0 {
				s.wait(lag) // until the last frames were heard (or a change)
			}
			return s.errLocked()
		}
		s.wait(100 * time.Millisecond)
	}
}

// Close implements ptypes.AudioStream.
func (s *audioStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if !s.lost {
		close(s.done)
	}
	s.signal()
	s.c.Close() // the shell sees EOF and releases its track
	return nil
}

// Done implements ptypes.AudioStream.
func (s *audioStream) Done() <-chan struct{} { return s.done }

// Err implements ptypes.AudioStream.
func (s *audioStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errLocked()
}

// Config implements ptypes.AudioStream.
func (s *audioStream) Config() ptypes.AudioConfig { return s.cfg }

var _ ptypes.AudioStream = (*audioStream)(nil)
