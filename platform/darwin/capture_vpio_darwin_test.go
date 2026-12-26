//go:build darwin && !ios

package darwin

// VoiceProcessingIO tests for a Mac (no GUI session needed; skipped
// without a microphone or TCC consent, see capture_darwin_test.go).
//
//	BROWSER_DARWIN_VPIO_REQUIRE=1  fail instead of accepting the
//	                               AudioQueue fallback
//	BROWSER_DARWIN_VPIO_SECS=n     length of the allocation window (2 s)

import (
	"errors"
	"math"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func openVoiceMic(t *testing.T, c ptypes.AudioCaptureConfig) *vpioStream {
	t.Helper()
	c.Voice = true
	m := openTestMic(t, c)
	s, ok := m.(*vpioStream)
	if !ok {
		m.Close()
		reason := "?"
		if p := vpioLastErr.Load(); p != nil {
			reason = (*p).Error()
		}
		if os.Getenv("BROWSER_DARWIN_VPIO_REQUIRE") != "" {
			t.Fatalf("VoiceProcessingIO fell back to %T: %s", m, reason)
		}
		t.Skipf("VoiceProcessingIO unavailable here (%s)", reason)
	}
	return s
}

func TestHeadlessCaptureVPIO(t *testing.T) {
	needCapture(t)
	secs := 2
	if v, err := strconv.Atoi(os.Getenv("BROWSER_DARWIN_VPIO_SECS")); err == nil && v > 0 && v <= 60 {
		secs = v
	}
	old := vpioWatchInterval
	vpioWatchInterval = time.Hour // keep the watchdog's CoreAudio calls out of the allocation count
	defer func() { vpioWatchInterval = old }()

	configs := []ptypes.AudioCaptureConfig{{}, {SampleRate: 16000, Channels: 2, Frames: 160}}
	devs, _ := Capture().Devices()
	for _, d := range devs {
		if d.Kind == ptypes.AudioInput {
			configs = append(configs, ptypes.AudioCaptureConfig{DeviceID: d.ID, SampleRate: 44100})
			break
		}
	}
	for _, c := range configs {
		s := openVoiceMic(t, c)
		cfg := s.Config()
		t.Logf("VPIO %q %d Hz x%d: processing %+v, input latency %v, output latency %v", cfg.DeviceID, cfg.SampleRate,
			cfg.Channels, s.Processing(), s.inLat, s.outLat)
		if p := s.Processing(); !p.EchoCancelled || !p.NoiseSuppressed || !p.GainControlled {
			t.Errorf("processing flags %+v", p)
		}
		buf := make([]float32, cfg.Frames*cfg.Channels)
		start := time.Now()
		var peak float32
		for i := 0; i < 50; i++ {
			var n int
			var err error
			within(t, 5*time.Second, "Read", func() { n, err = s.Read(buf) })
			if err != nil || n != len(buf) {
				t.Fatalf("Read = %d, %v", n, err)
			}
			for _, v := range buf {
				if math.IsNaN(float64(v)) || v < -1.5 || v > 1.5 {
					t.Fatalf("sample %v", v)
				}
				peak = max(peak, v, -v)
			}
		}
		pos, _ := s.Position()
		t.Logf("0.5 s read in %v, position %d, latency %v, peak %.4f, input callbacks %d, render callbacks %d",
			time.Since(start), pos, s.Latency(), peak, s.rt.inputs.Load(), s.rt.renders.Load())
		if time.Since(start) < 300*time.Millisecond {
			t.Errorf("0.5 s of audio in %v", time.Since(start))
		}

		// Voice outputs: several per capture, mixed; they play at the
		// device's pace.
		o, err := s.OpenVoiceOutput(ptypes.AudioConfig{SampleRate: 48000, Channels: 2, TargetLatency: 20 * time.Millisecond}) // what rtc/audiodevice asks for
		if err != nil {
			t.Fatalf("OpenVoiceOutput: %v", err)
		}
		o2, err := s.OpenVoiceOutput(ptypes.AudioConfig{SampleRate: 44100, Channels: 1})
		if err != nil {
			t.Fatalf("second OpenVoiceOutput: %v", err)
		}
		go o2.Write(make([]float32, 44100/4))
		tone := make([]float32, 2*48000/2) // 0.5 s, 440 Hz
		for i := 0; i < len(tone)/2; i++ {
			v := float32(0.2 * math.Sin(2*math.Pi*440*float64(i)/48000))
			tone[2*i], tone[2*i+1] = v, v
		}
		start = time.Now()
		within(t, 5*time.Second, "Write", func() { _, err = o.Write(tone) })
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		within(t, 5*time.Second, "Drain", func() { err = o.Drain() })
		played, _ := o.Position()
		t.Logf("voice output: 0.5 s written and drained in %v, position %d, latency %v, underruns %d",
			time.Since(start), played, o.Latency(), o.(*voiceOut).pb.underruns.Load())
		if err != nil || played < 24000 {
			t.Errorf("Drain %v, position %d", err, played)
		}
		if time.Since(start) < 300*time.Millisecond {
			t.Errorf("0.5 s played in %v", time.Since(start))
		}
		if p2, _ := o2.Position(); p2 == 0 {
			t.Error("the second voice output did not play (not mixed)")
		}
		o2.Close()

		// Allocations while the unit runs (callbacks only: nobody reads,
		// writes or watches during the window).
		in0, r0 := s.rt.inputs.Load(), s.rt.renders.Load()
		runtime.GC()
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		time.Sleep(time.Duration(secs) * time.Second) // a measurement window, not synchronisation
		runtime.ReadMemStats(&m1)
		in, r := s.rt.inputs.Load()-in0, s.rt.renders.Load()-r0
		mallocs := m1.Mallocs - m0.Mallocs
		t.Logf("allocation window %d s: %d input + %d render callbacks, %d mallocs (%.2f per callback), %d bytes",
			secs, in, r, mallocs, float64(mallocs)/float64(max(in+r, 1)), m1.TotalAlloc-m0.TotalAlloc)
		if in == 0 || r == 0 {
			t.Errorf("callbacks stopped: %d input, %d render", in, r)
		}

		// Close: the voice output ends with ErrAudioLost, Read with
		// ErrCaptureClosed, Done closes.
		within(t, time.Second, "Close", func() { s.Close() })
		select {
		case <-s.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("Done not closed after Close")
		}
		select {
		case <-o.Done():
		case <-time.After(time.Second):
			t.Fatal("voice output not ended with the capture")
		}
		if !errors.Is(o.Err(), ptypes.ErrAudioLost) {
			t.Errorf("voice output Err %v", o.Err())
		}
		if _, err := s.Read(buf); !errors.Is(err, ptypes.ErrCaptureClosed) {
			t.Errorf("Read after Close: %v", err)
		}
		if _, err := s.OpenVoiceOutput(ptypes.AudioConfig{SampleRate: 48000, Channels: 1}); !errors.Is(err, ptypes.ErrAudioLost) {
			t.Errorf("OpenVoiceOutput after Close: %v", err)
		}
	}
}

// TestHeadlessCaptureVPIOFallback: when the unit cannot be set up, a
// Voice open still works through the AudioQueue, without OS processing.
func TestHeadlessCaptureVPIOFallback(t *testing.T) {
	needCapture(t)
	vpioDisable = true
	defer func() { vpioDisable = false }()
	m := openTestMic(t, ptypes.AudioCaptureConfig{Voice: true})
	defer m.Close()
	if _, ok := m.(*micStream); !ok {
		t.Fatalf("fallback stream is %T", m)
	}
	if _, ok := m.(ptypes.VoiceOutputter); ok {
		t.Error("the AudioQueue fallback offers a voice output")
	}
	if m.Processing() != (ptypes.AudioProcessingFlags{}) {
		t.Errorf("fallback processing flags %+v", m.Processing())
	}
	if p := vpioLastErr.Load(); p == nil {
		t.Error("fallback reason not recorded")
	}
	buf := make([]float32, m.Config().Frames*m.Config().Channels)
	var err error
	within(t, 5*time.Second, "Read", func() { _, err = m.Read(buf) })
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
}
