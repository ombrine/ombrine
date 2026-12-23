package pulse

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// Real-server capture tests. Opt-in with BROWSERGO_PULSE_REAL=1, and
// meant for a private, virtual-only server (a PipeWire + pipewire-pulse
// instance with null sinks and null sources, no hardware access): they
// never record a microphone. Without BROWSERGO_PULSE_RECORD_SOURCE they
// record only the monitor of the default sink (loopback). Variables:
//
//	BROWSERGO_PULSE_RECORD_SOURCE   a VIRTUAL source to record (never a microphone)
//	BROWSERGO_PULSE_RECORD_SOURCE2  a second virtual source (default-source change test)
//	BROWSERGO_PULSE_REAL_TONE=1     play a click on the default sink and time its capture
//	                                (audible on a real sink: use a null sink)
//	BROWSERGO_PULSE_REAL_RESTART=1  wait for the server to be restarted from outside
//	                                and time loss detection and recovery

func realOnly(t *testing.T) {
	if os.Getenv("BROWSERGO_PULSE_REAL") == "" {
		t.Skip("set BROWSERGO_PULSE_REAL=1 to test against a running (virtual-only) PulseAudio/PipeWire server")
	}
}

type durStats []time.Duration

func (d durStats) String() string {
	if len(d) == 0 {
		return "n=0"
	}
	s := slices.Clone(d)
	slices.Sort(s)
	var sum time.Duration
	for _, v := range s {
		sum += v
	}
	return "n=" + strconv.Itoa(len(s)) + " min=" + s[0].Round(10*time.Microsecond).String() +
		" median=" + s[len(s)/2].Round(10*time.Microsecond).String() +
		" p95=" + s[len(s)*95/100].Round(10*time.Microsecond).String() +
		" max=" + s[len(s)-1].Round(10*time.Microsecond).String() +
		" mean=" + (sum / time.Duration(len(s))).Round(10*time.Microsecond).String()
}

func TestRealDevices(t *testing.T) {
	realOnly(t)
	devs, err := Devices()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devs {
		t.Logf("%v %q label=%q default=%v rate=%d ch=%d group=%q", d.Kind, d.ID, d.Label, d.Default, d.SampleRate, d.Channels, d.GroupID)
	}
}

// measureRecord reads 10 ms buffers for dur and logs timing statistics.
func measureRecord(t *testing.T, s *RecordStream, dur time.Duration) {
	t.Helper()
	cfg := s.Config()
	buf := make([]float32, cfg.Frames*cfg.Channels)
	var gaps, lats durStats
	start := time.Now()
	var last time.Time
	var firstPos int64
	var firstAt time.Time
	for last.IsZero() || time.Since(start) < dur {
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if !last.IsZero() {
			gaps = append(gaps, now.Sub(last))
		} else {
			// Measure from the first buffer: some virtual devices
			// (PulseAudio's null sink) start with one long block.
			t.Logf("first buffer after %v", now.Sub(start))
			firstPos, firstAt = s.Position()
			start = now
		}
		last = now
		lats = append(lats, s.Latency())
	}
	pos, at := s.Position()
	rate := float64(pos-firstPos) / at.Sub(firstAt).Seconds()
	s.mu.Lock()
	src, idx, srcLat := s.srcName, s.srcIndex, s.srcLatency
	s.mu.Unlock()
	t.Logf("source %q (index %d), server source latency %v", src, idx, srcLat)
	t.Logf("Read intervals (10 ms buffers): %v", gaps)
	t.Logf("Latency(): %v", lats)
	t.Logf("capture clock %.1f Hz (nominal %d)", rate, cfg.SampleRate)
	// Warnings only: PulseAudio's module-null-source delivers about 1.5x
	// real time (parec sees the same), so these are not client failures.
	if rate < float64(cfg.SampleRate)*0.95 || rate > float64(cfg.SampleRate)*1.05 {
		t.Logf("WARNING: capture clock %.1f Hz off nominal", rate)
	}
	if med := slices.Sorted(slices.Values(lats))[len(lats)/2]; med > 25*time.Millisecond {
		t.Logf("WARNING: median capture latency %v over the 25 ms target", med)
	}
}

func TestRealRecordLoopback(t *testing.T) {
	realOnly(t)
	s, err := OpenRecord(ptypes.AudioCaptureConfig{Loopback: true, SampleRate: 48000, Channels: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t.Logf("protocol version %d, wire format %d, processing %+v", s.c.version, s.wireFormat, s.Processing())
	measureRecord(t, s, 2*time.Second)
	if os.Getenv("BROWSERGO_PULSE_REAL_TONE") != "" {
		clickLatency(t, s)
	}
}

// clickLatency plays clicks on the default sink and measures when they
// show up in the monitor capture, relative to when the playback stream
// says they became audible.
func clickLatency(t *testing.T, s *RecordStream) {
	p, err := Open(ptypes.AudioConfig{SampleRate: 48000, Channels: 2, Name: "browser-go click", TargetLatency: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var mu sync.Mutex
	var audibleAt []time.Time
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { // playback: silence with a 1 ms click every 250 ms
		defer close(done)
		buf := make([]float32, 2*480)
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			clear(buf)
			click := n%25 == 10
			if click {
				for i := 0; i < 2*48; i++ {
					buf[i] = 0.8
				}
			}
			if _, err := p.Write(buf); err != nil {
				return
			}
			if click {
				// Write returned once the server asked for the data; the
				// click becomes audible after what is buffered ahead of it.
				at := time.Now().Add(p.Latency() - 10*time.Millisecond)
				mu.Lock()
				audibleAt = append(audibleAt, at)
				mu.Unlock()
			}
		}
	}()
	buf := make([]float32, 2*48) // 1 ms reads
	var seen []time.Time
	var reported durStats
	var prev float32
	for t0 := time.Now(); time.Since(t0) < 3*time.Second; {
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		for i := 0; i < len(buf); i += 2 {
			if buf[i] > 0.4 && prev <= 0.4 {
				// Capture time of this frame: now minus what is still
				// buffered after it.
				seen = append(seen, now)
				reported = append(reported, s.Latency())
			}
			prev = buf[i]
		}
	}
	close(stop)
	<-done
	mu.Lock()
	defer mu.Unlock()
	var e2e durStats
	for _, c := range seen {
		// Match each detection with the latest click that was audible
		// before it.
		var best time.Time
		for _, a := range audibleAt {
			if !a.After(c) && a.After(best) {
				best = a
			}
		}
		if !best.IsZero() && c.Sub(best) < 200*time.Millisecond {
			e2e = append(e2e, c.Sub(best))
		}
	}
	t.Logf("clicks played %d, detected %d", len(audibleAt), len(seen))
	t.Logf("click audible -> Read returned it: %v", e2e)
	t.Logf("Latency() at detection: %v", reported)
}

// setDefaultSource changes the server's default source (SET_DEFAULT_SOURCE).
func setDefaultSource(t *testing.T, name string) {
	t.Helper()
	c, err := dial("browser-go test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.close(errClosed)
	if _, err := c.call(45, func(w *tsWriter) { w.str(name) }); err != nil {
		t.Fatalf("set default source %q: %v", name, err)
	}
}

func TestRealRecordSource(t *testing.T) {
	realOnly(t)
	src := os.Getenv("BROWSERGO_PULSE_RECORD_SOURCE")
	if src == "" {
		t.Skip("set BROWSERGO_PULSE_RECORD_SOURCE to a virtual source")
	}
	s, err := OpenRecord(ptypes.AudioCaptureConfig{DeviceID: "pulse:" + src, SampleRate: 48000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	measureRecord(t, s, time.Second)
	s.Close()

	src2 := os.Getenv("BROWSERGO_PULSE_RECORD_SOURCE2")
	if src2 == "" {
		return
	}
	// Default-source change while recording from the default source.
	setDefaultSource(t, src)
	notified := make(chan time.Time, 16)
	cancel, err := Watch(func() {
		select {
		case notified <- time.Now():
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	s, err = OpenRecord(ptypes.AudioCaptureConfig{SampleRate: 48000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer setDefaultSource(t, src)
	buf := make([]float32, 480)
	for i := 0; i < 20; i++ {
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	t.Logf("default stream records from %q", s.srcName)
	s.mu.Unlock()
	t0 := time.Now()
	setDefaultSource(t, src2)
	var maxGap time.Duration
	last := time.Now()
	moved := false
	for time.Since(t0) < 3*time.Second {
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		maxGap = max(maxGap, now.Sub(last))
		last = now
		s.mu.Lock()
		name := s.srcName
		s.mu.Unlock()
		if name == src2 && !moved {
			moved = true
			t.Logf("stream moved to %q %v after the default change", name, time.Since(t0))
		}
	}
	if !moved {
		t.Errorf("stream did not follow the default source")
	}
	t.Logf("longest gap between 10 ms reads around the move: %v", maxGap)
	select {
	case at := <-notified:
		t.Logf("watcher notified %v after the default change", at.Sub(t0))
	case <-time.After(2 * time.Second):
		t.Errorf("watcher not notified of the default change")
	}

	// The default source becomes a monitor: a microphone stream must not
	// follow it onto system audio, and a new one must not open.
	si := func() serverInfo {
		c, err := dial("browser-go test")
		if err != nil {
			t.Fatal(err)
		}
		defer c.close(errClosed)
		i, err := getServerInfo(c)
		if err != nil {
			t.Fatal(err)
		}
		return i
	}()
	mon := si.defaultSink + ".monitor"
	t0 = time.Now()
	setDefaultSource(t, mon)
	for {
		if _, err := s.Read(buf); err != nil {
			t.Logf("stream ended %v after the default became %q: %v", time.Since(t0), mon, err)
			if !errors.Is(err, ptypes.ErrDeviceLost) {
				t.Errorf("error %v, want ErrDeviceLost", err)
			}
			break
		}
		if time.Since(t0) > 3*time.Second {
			t.Errorf("stream followed the default source onto %q", mon)
			break
		}
	}
	if s2, err := OpenRecord(ptypes.AudioCaptureConfig{}); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		if s2 != nil {
			s2.Close()
		}
		t.Errorf("open with a monitor as default source: %v, want ErrDeviceNotFound", err)
	}
	setDefaultSource(t, src)

	// Voice properties are accepted.
	s3, err := OpenRecord(ptypes.AudioCaptureConfig{DeviceID: "pulse:" + src, Voice: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ { // 1 s: PulseAudio's filter-apply moves the stream asynchronously
		if _, err := s3.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	s3.mu.Lock()
	ecSrc := s3.srcName
	s3.mu.Unlock()
	t.Logf("voice stream: source %q, processing %+v", ecSrc, s3.Processing())
	s3.Close()
}

// TestRealRestart waits for the server to be restarted by the caller
// (kill and restart pipewire-pulse) and logs when loss and recovery were
// seen, as Unix times to compare with the restart script's.
func TestRealRestart(t *testing.T) {
	realOnly(t)
	if os.Getenv("BROWSERGO_PULSE_REAL_RESTART") == "" {
		t.Skip("set BROWSERGO_PULSE_REAL_RESTART=1 and restart the server from outside")
	}
	events := make(chan time.Time, 16)
	cancel, err := Watch(func() { events <- time.Now() })
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	s, err := OpenRecord(ptypes.AudioCaptureConfig{Loopback: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("recording; restart the server now (%d)", time.Now().UnixMilli())
	buf := make([]float32, 480)
	for {
		if _, err := s.Read(buf); err != nil {
			t.Logf("Read error at %d: %v (ErrDeviceLost: %v)", time.Now().UnixMilli(), err, errors.Is(err, ptypes.ErrDeviceLost))
			break
		}
	}
	s.Close()
	deadline := time.Now().Add(30 * time.Second)
	for {
		s, err = OpenRecord(ptypes.AudioCaptureConfig{Loopback: true})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not come back: %v", err)
		}
		time.Sleep(50 * time.Millisecond) // polling a server that is restarting
	}
	t.Logf("reopened at %d", time.Now().UnixMilli())
	if _, err := s.Read(buf); err != nil {
		t.Fatal(err)
	}
	s.Close()
	for i := 0; i < 2; i++ {
		select {
		case at := <-events:
			t.Logf("watcher notified at %d", at.UnixMilli())
		case <-time.After(15 * time.Second):
			t.Errorf("watcher notification %d missing", i+1)
		}
	}
}
