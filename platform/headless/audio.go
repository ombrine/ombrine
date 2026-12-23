package headless

import (
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// AudioStream is a platform.AudioStream without a device. Two modes:
//
//   - NewAudioStream: consumes audio in real time and discards it. This
//     is the fallback when no audio output exists (platform.ErrNoAudio):
//     the clock still advances, so video keeps playing in sync.
//   - NewManualAudioStream: for tests. The clock advances only through
//     Advance, and everything written is recorded (Recorded).
//
// Like a real device, the clock stops when the buffer runs dry
// (underrun) and while paused.
type AudioStream struct {
	cfg      ptypes.AudioConfig
	capacity int64 // buffer size in frames
	manual   bool

	mu      sync.Mutex
	wake    chan struct{} // closed on state changes that may unblock waiters
	written int64         // frames queued since open (Flush rewinds to played)
	played  int64         // frames played (monotonic)
	last    time.Time     // real-time mode: time of the last clock update
	paused  bool
	closed  bool
	lost    bool
	done    chan struct{}
	rec     []float32
	recCap  int
}

const (
	defaultAudioBuffer = 100 * time.Millisecond
	maxRecordSamples   = 64 << 20
)

// NewAudioStream returns a silent stream that plays in real time.
func NewAudioStream(cfg ptypes.AudioConfig) (*AudioStream, error) {
	return newAudioStream(cfg, false)
}

// NewManualAudioStream returns a recording stream whose clock moves only
// when Advance is called.
func NewManualAudioStream(cfg ptypes.AudioConfig) (*AudioStream, error) {
	return newAudioStream(cfg, true)
}

func newAudioStream(cfg ptypes.AudioConfig, manual bool) (*AudioStream, error) {
	if err := ptypes.ValidAudioConfig(cfg); err != nil {
		return nil, err
	}
	lat := cfg.TargetLatency
	if lat <= 0 {
		lat = defaultAudioBuffer
	}
	capFrames := int64(lat.Seconds() * float64(cfg.SampleRate))
	if capFrames < 1 {
		capFrames = 1
	}
	s := &AudioStream{
		cfg:      cfg,
		capacity: capFrames,
		manual:   manual,
		wake:     make(chan struct{}),
		last:     time.Now(),
		done:     make(chan struct{}),
	}
	if manual {
		s.recCap = maxRecordSamples
	}
	return s, nil
}

// signal wakes every waiter (mu held): the wake channel is closed and
// replaced (broadcast).
func (s *AudioStream) signal() {
	close(s.wake)
	s.wake = make(chan struct{})
}

// update advances the real-time clock (mu held).
func (s *AudioStream) update(now time.Time) {
	if s.manual {
		return
	}
	if !s.paused && !s.closed && !s.lost {
		adv := int64(now.Sub(s.last).Seconds() * float64(s.cfg.SampleRate))
		if adv > 0 {
			s.played += min(adv, s.written-s.played)
			// Keep the fractional remainder: move last by what was used.
			s.last = s.last.Add(time.Duration(float64(adv) / float64(s.cfg.SampleRate) * float64(time.Second)))
		}
		if s.played == s.written {
			s.last = now // underrun: the clock stops
		}
	} else {
		s.last = now
	}
}

func (s *AudioStream) errLocked() error {
	switch {
	case s.closed:
		return ptypes.ErrAudioClosed
	case s.lost:
		return ptypes.ErrAudioLost
	}
	return nil
}

// wait releases mu for up to d or until signalled (mu held on return).
func (s *AudioStream) wait(d time.Duration) {
	wake := s.wake
	s.mu.Unlock()
	t := time.NewTimer(d)
	select {
	case <-t.C:
	case <-wake:
	}
	t.Stop()
	s.mu.Lock()
}

// sleepFor returns how long until n frames of buffer space free up.
func (s *AudioStream) sleepFor(n int64) time.Duration {
	if s.manual || s.paused {
		return time.Second
	}
	d := time.Duration(float64(n) / float64(s.cfg.SampleRate) * float64(time.Second))
	return max(min(d, 20*time.Millisecond), time.Millisecond)
}

// Write implements AudioStream.
func (s *AudioStream) Write(p []float32) (int, error) {
	ch := s.cfg.Channels
	if len(p)%ch != 0 {
		return 0, ptypes.ErrAudioFormat
	}
	total := len(p)
	done := 0
	s.mu.Lock()
	defer s.mu.Unlock()
	for done < total {
		if err := s.errLocked(); err != nil {
			return done, err
		}
		s.update(time.Now())
		space := s.capacity - (s.written - s.played)
		if space <= 0 {
			s.wait(s.sleepFor(1))
			continue
		}
		n := min(int64((total-done)/ch), space)
		if s.recCap > 0 {
			k := min(int(n)*ch, s.recCap-len(s.rec))
			s.rec = append(s.rec, p[done:done+k]...)
		}
		if s.written == s.played {
			s.last = time.Now()
		}
		s.written += n
		done += int(n) * ch
	}
	return done, nil
}

// Writable implements AudioStream.
func (s *AudioStream) Writable() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errLocked() != nil {
		return 0
	}
	s.update(time.Now())
	return int(s.capacity - (s.written - s.played))
}

// Position implements AudioStream.
func (s *AudioStream) Position() (int64, time.Time) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.update(now)
	return s.played, now
}

// Latency implements AudioStream.
func (s *AudioStream) Latency() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.update(time.Now())
	return time.Duration(float64(s.written-s.played) / float64(s.cfg.SampleRate) * float64(time.Second))
}

// Pause implements AudioStream.
func (s *AudioStream) Pause() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.errLocked(); err != nil {
		return err
	}
	s.update(time.Now())
	s.paused = true
	s.signal()
	return nil
}

// Resume implements AudioStream.
func (s *AudioStream) Resume() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.errLocked(); err != nil {
		return err
	}
	s.update(time.Now())
	s.paused = false
	s.last = time.Now()
	s.signal()
	return nil
}

// Flush implements AudioStream.
func (s *AudioStream) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.errLocked(); err != nil {
		return err
	}
	s.update(time.Now())
	s.written = s.played
	s.signal()
	return nil
}

// Drain implements AudioStream.
func (s *AudioStream) Drain() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if err := s.errLocked(); err != nil {
			return err
		}
		s.update(time.Now())
		if s.played >= s.written {
			return nil
		}
		s.wait(s.sleepFor(s.written - s.played))
	}
}

// Close implements AudioStream.
func (s *AudioStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		if !s.lost {
			close(s.done)
		}
		s.signal()
	}
	return nil
}

// Done implements AudioStream.
func (s *AudioStream) Done() <-chan struct{} { return s.done }

// Err implements AudioStream.
func (s *AudioStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errLocked()
}

// Config implements AudioStream.
func (s *AudioStream) Config() ptypes.AudioConfig { return s.cfg }

// Advance (manual mode) plays up to frames queued frames and returns how
// many were played; it is a no-op while paused or in real-time mode.
func (s *AudioStream) Advance(frames int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.manual || s.paused || s.errLocked() != nil || frames <= 0 {
		return 0
	}
	n := min(int64(frames), s.written-s.played)
	s.played += n
	s.signal()
	return int(n)
}

// Recorded (manual mode) returns a copy of every sample written so far
// (including samples later discarded by Flush), capped at 64 Mi samples.
func (s *AudioStream) Recorded() []float32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]float32(nil), s.rec...)
}

// Lose simulates device loss: Done closes, Err reports ErrAudioLost.
func (s *AudioStream) Lose() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lost && !s.closed {
		s.lost = true
		close(s.done)
		s.signal()
	}
}

var _ ptypes.AudioStream = (*AudioStream)(nil)
