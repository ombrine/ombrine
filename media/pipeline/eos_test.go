package pipeline_test

import (
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	_ "browser/media/all"
	"browser/media/pipeline"
)

// makeTestWAV builds a mono 16-bit PCM WAV of the given sample rate and
// frame count with a 220 Hz tone.
func makeTestWAV(sampleRate, frames int) []byte {
	dataBytes := frames * 2
	b := make([]byte, 44+dataBytes)
	copy(b[0:4], "RIFF")
	binary.LittleEndian.PutUint32(b[4:8], uint32(36+dataBytes))
	copy(b[8:12], "WAVE")
	copy(b[12:16], "fmt ")
	binary.LittleEndian.PutUint32(b[16:20], 16)
	binary.LittleEndian.PutUint16(b[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(b[22:24], 1) // mono
	binary.LittleEndian.PutUint32(b[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(b[28:32], uint32(sampleRate*2))
	binary.LittleEndian.PutUint16(b[32:34], 2)
	binary.LittleEndian.PutUint16(b[34:36], 16)
	copy(b[36:40], "data")
	binary.LittleEndian.PutUint32(b[40:44], uint32(dataBytes))
	for i := 0; i < frames; i++ {
		v := int16(16000 * math.Sin(2*math.Pi*220*float64(i)/float64(sampleRate)))
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(v))
	}
	return b
}

// periodStream simulates an audio device that only consumes complete
// periods of periodFrames (holding back any partial final period) and
// optionally subtracts sinkLatFrames of hardware sink latency from its
// reported Position (stopping once no more frames are written, as a
// real PulseAudio/PipeWire stream does on underrun).
type periodStream struct {
	rate          int
	ch            int
	periodFrames  int64
	sinkLatFrames int64
	failAfter     int64 // if > 0, return error once total written exceeds this

	mu       sync.Mutex
	written  int64 // frames written since last flush
	consumed int64 // whole-period frames consumed from stream buffer
	base     int64 // monotonic frames played across Flush
	paused   bool
	closed   bool
}

func (s *periodStream) Write(p []float32) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, errors.New("closed")
	}
	fr := int64(len(p) / s.ch)
	if s.failAfter > 0 && s.written+fr > s.failAfter {
		return 0, errors.New("audio device lost")
	}
	s.written += fr
	if s.periodFrames > 0 {
		s.consumed = (s.written / s.periodFrames) * s.periodFrames
	} else {
		s.consumed = s.written
	}
	return len(p), nil
}

func (s *periodStream) Position() (int64, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	audible := s.consumed - s.sinkLatFrames
	if audible < 0 {
		audible = 0
	}
	// Return zero time so the pipeline does not extrapolate past the
	// simulated stalled device clock.
	return s.base + audible, time.Time{}
}

func (s *periodStream) Pause() error {
	s.mu.Lock()
	s.paused = true
	s.mu.Unlock()
	return nil
}

func (s *periodStream) Resume() error {
	s.mu.Lock()
	s.paused = false
	s.mu.Unlock()
	return nil
}

func (s *periodStream) Flush() error {
	s.mu.Lock()
	audible := s.consumed - s.sinkLatFrames
	if audible < 0 {
		audible = 0
	}
	s.base += audible
	s.written = 0
	s.consumed = 0
	s.mu.Unlock()
	return nil
}

func (s *periodStream) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *periodStream) totalWritten() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written
}

// TestAudioEndOfStreamWholePeriods verifies that short and 1 s clips
// reach Ended even when the audio device only consumes whole periods
// larger than a fixed 200 ms pad.
func TestAudioEndOfStreamWholePeriods(t *testing.T) {
	cases := []struct {
		name         string
		sampleRate   int
		frames       int
		periodFrames int64
	}{
		{name: "1s_clip_312ms_period", sampleRate: 16000, frames: 16000, periodFrames: 5000},
		{name: "50ms_short_clip_300ms_period", sampleRate: 16000, frames: 800, periodFrames: 4800},
		{name: "48khz_clip_400ms_period", sampleRate: 48000, frames: 24000, periodFrames: 19200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wavData := makeTestWAV(tc.sampleRate, tc.frames)
			var mu sync.Mutex
			var ps *periodStream
			p := pipeline.New(pipeline.Config{
				OpenAudio: func(rate, ch int) (pipeline.AudioStream, error) {
					mu.Lock()
					defer mu.Unlock()
					ps = &periodStream{rate: rate, ch: ch, periodFrames: tc.periodFrames}
					return ps, nil
				},
			})
			defer p.Close()
			p.OpenProgressive(pipeline.NewCompleteSource(wavData), "audio/wav")

			deadline := time.Now().Add(3 * time.Second)
			for p.Update().Ready != pipeline.HaveEnoughData {
				if time.Now().After(deadline) {
					t.Fatalf("not ready: %+v", p.Update())
				}
				time.Sleep(time.Millisecond)
			}
			p.Play()
			var st pipeline.State
			for {
				st = p.Update()
				if st.Ended {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("timeout waiting for ended on whole-period device; state=%+v", st)
				}
				time.Sleep(2 * time.Millisecond)
			}
			wantDur := time.Duration(tc.frames) * time.Second / time.Duration(tc.sampleRate)
			if st.Position != wantDur {
				t.Errorf("ended position = %v, want %v", st.Position, wantDur)
			}
			// Verify the player stopped writing silence once ended.
			mu.Lock()
			w1 := ps.totalWritten()
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
			w2 := ps.totalWritten()
			mu.Unlock()
			if w2 != w1 {
				t.Errorf("audioOut kept writing silence after ended: %d -> %d frames", w1, w2)
			}
		})
	}
}

// TestAudioEndOfStreamSinkLatency reproduces the real-output stall
// where the sink reports audible = readIndex - sinkLat (~300 ms) and
// stops advancing readIndex once the client stops writing: a 1 s clip
// previously stalled permanently at ~0.903 s because the single 200 ms
// pad did not cover the sink latency.
func TestAudioEndOfStreamSinkLatency(t *testing.T) {
	const sampleRate = 16000
	const frames = 16000       // 1.0 s (same geometry as about:ombrine croak)
	const sinkLatFrames = 4749 // ~296.8125 ms -> 1.2s - 0.2968125s = 0.9031875s without fix
	wavData := makeTestWAV(sampleRate, frames)

	p := pipeline.New(pipeline.Config{
		OpenAudio: func(rate, ch int) (pipeline.AudioStream, error) {
			return &periodStream{
				rate:          rate,
				ch:            ch,
				periodFrames:  320, // 20 ms periods
				sinkLatFrames: sinkLatFrames,
			}, nil
		},
	})
	defer p.Close()
	p.OpenProgressive(pipeline.NewCompleteSource(wavData), "audio/wav")

	deadline := time.Now().Add(3 * time.Second)
	for p.Update().Ready != pipeline.HaveEnoughData {
		if time.Now().After(deadline) {
			t.Fatalf("not ready: %+v", p.Update())
		}
		time.Sleep(time.Millisecond)
	}
	p.Play()
	var st pipeline.State
	for {
		st = p.Update()
		if st.Ended {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for ended with sink latency; state=%+v", st)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if st.Position != time.Second {
		t.Errorf("ended position = %v, want 1s", st.Position)
	}
}

// TestAudioEndOfStreamPadWriteError verifies that a device error during
// end-of-stream padding cleanly falls back to the wall clock so the
// stream still finishes instead of hanging forever.
func TestAudioEndOfStreamPadWriteError(t *testing.T) {
	const sampleRate = 16000
	const frames = 8000 // 0.5 s
	wavData := makeTestWAV(sampleRate, frames)
	clk := &clock{t: time.Unix(1000, 0)}

	p := pipeline.New(pipeline.Config{
		Now: clk.Now,
		OpenAudio: func(rate, ch int) (pipeline.AudioStream, error) {
			return &periodStream{
				rate:          rate,
				ch:            ch,
				periodFrames:  16000, // larger than clip so pad is required
				sinkLatFrames: 0,
				failAfter:     int64(frames), // fail as soon as trailing silence is written
			}, nil
		},
	})
	defer p.Close()
	p.OpenProgressive(pipeline.NewCompleteSource(wavData), "audio/wav")

	deadline := time.Now().Add(3 * time.Second)
	for p.Update().Ready != pipeline.HaveEnoughData {
		if time.Now().After(deadline) {
			t.Fatalf("not ready: %+v", p.Update())
		}
		time.Sleep(time.Millisecond)
	}
	p.Play()
	var st pipeline.State
	for i := 0; i < 40; i++ {
		clk.Add(50 * time.Millisecond)
		st = p.Update()
		if st.Ended {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !st.Ended {
		t.Fatalf("did not end after pad write error: %+v", st)
	}
}

// TestAudioEndOfStreamReplay verifies seeking back to 0 and replaying
// on a whole-period device ends cleanly a second time.
func TestAudioEndOfStreamReplay(t *testing.T) {
	wavData := makeTestWAV(16000, 8000) // 0.5 s
	p := pipeline.New(pipeline.Config{
		OpenAudio: func(rate, ch int) (pipeline.AudioStream, error) {
			return &periodStream{rate: rate, ch: ch, periodFrames: 5000, sinkLatFrames: 4800}, nil
		},
	})
	defer p.Close()
	p.OpenProgressive(pipeline.NewCompleteSource(wavData), "audio/wav")

	wait := func(what string, cond func(pipeline.State) bool) pipeline.State {
		deadline := time.Now().Add(3 * time.Second)
		for {
			st := p.Update()
			if cond(st) {
				return st
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s; state=%+v", what, st)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}

	wait("ready", func(s pipeline.State) bool { return s.Ready == pipeline.HaveEnoughData })
	p.Play()
	wait("first end", func(s pipeline.State) bool { return s.Ended })
	p.Pause()
	gen := p.Seek(0)
	wait("seek", func(s pipeline.State) bool { return s.SeekDone >= gen && s.Ready == pipeline.HaveEnoughData })
	p.Play()
	st := wait("second end", func(s pipeline.State) bool { return s.Ended })
	if st.Position != 500*time.Millisecond {
		t.Errorf("second ended position = %v, want 500ms", st.Position)
	}
}

// TestAudioEndOfStreamStalledClockFallback verifies that a broken
// device whose Position never advances even while accepting trailing
// silence still finishes cleanly instead of hanging forever.
func TestAudioEndOfStreamStalledClockFallback(t *testing.T) {
	wavData := makeTestWAV(16000, 4000) // 250 ms
	clk := &clock{t: time.Unix(1000, 0)}
	p := pipeline.New(pipeline.Config{
		Now: clk.Now,
		OpenAudio: func(rate, ch int) (pipeline.AudioStream, error) {
			// Huge sinkLatFrames keeps Position() permanently at 0.
			return &periodStream{rate: rate, ch: ch, periodFrames: 320, sinkLatFrames: 1 << 30}, nil
		},
	})
	defer p.Close()
	p.OpenProgressive(pipeline.NewCompleteSource(wavData), "audio/wav")

	deadline := time.Now().Add(5 * time.Second)
	for p.Update().Ready != pipeline.HaveEnoughData {
		if time.Now().After(deadline) {
			t.Fatalf("not ready: %+v", p.Update())
		}
		time.Sleep(time.Millisecond)
	}
	p.Play()
	var st pipeline.State
	for !st.Ended && time.Now().Before(deadline) {
		clk.Add(50 * time.Millisecond)
		st = p.Update()
		time.Sleep(10 * time.Millisecond)
	}
	if !st.Ended {
		t.Fatalf("did not end on permanently stalled device clock: %+v", st)
	}
}
