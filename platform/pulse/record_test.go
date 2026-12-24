package pulse

import (
	"errors"
	"math"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/internal/brand"
	"browser/platform/internal/ptypes"
)

var recCfg = ptypes.AudioCaptureConfig{SampleRate: 48000, Channels: 2}

// ramp returns frames*ch samples whose value encodes the frame index.
func ramp(start, frames, ch int) []float32 {
	v := make([]float32, frames*ch)
	for i := range frames {
		for c := range ch {
			v[i*ch+c] = float32((start+i)%1000)/1000 + float32(c)/10000
		}
	}
	return v
}

func checkRamp(t *testing.T, what string, got []float32, start, ch int, tol float32) {
	t.Helper()
	want := ramp(start, len(got)/ch, ch)
	for i := range got {
		if d := got[i] - want[i]; d > tol || d < -tol {
			t.Fatalf("%s: sample %d = %v, want %v", what, i, got[i], want[i])
		}
	}
}

// syncStream waits until the client processed everything the fake sent
// so far on st's connection (one read loop handles packets in order).
func syncStream(t *testing.T, s *RecordStream, st *fkStream) {
	t.Helper()
	mark := make(chan struct{}, 1)
	s.c.setEvent(func(cmd uint32, r *tsReader) {
		if cmd == cmdRecordStreamEvent {
			select {
			case mark <- struct{}{}:
			default:
			}
			return
		}
		s.event(cmd, r)
	})
	defer s.c.setEvent(s.event)
	st.event(cmdRecordStreamEvent, func(w *tsWriter) { w.u32(st.index); w.str("sync"); w.proplist() })
	select {
	case <-mark:
	case <-time.After(5 * time.Second):
		t.Fatal("stream sync timed out")
	}
}

// readWithin runs Read with a deadline.
func readWithin(t *testing.T, s *RecordStream, p []float32) (int, error) {
	t.Helper()
	type res struct {
		n   int
		err error
	}
	ch := make(chan res, 1)
	go func() {
		n, err := s.Read(p)
		ch <- res{n, err}
	}()
	select {
	case r := <-ch:
		return r.n, r.err
	case <-time.After(5 * time.Second):
		t.Fatal("Read did not return")
	}
	return 0, nil
}

func TestRecordBasic(t *testing.T) {
	for _, ver := range []uint32{13, 14, 15, 16, 21, 22, 32, 35} {
		f := newRecFake(t)
		f.set(func(f *recFake) { f.version = ver })
		s, err := OpenRecord(recCfg)
		if err != nil {
			t.Fatalf("v%d: %v", ver, err)
		}
		st := f.waitStream()
		if st.source.name != "mic0" {
			t.Errorf("v%d: recording from %q", ver, st.source.name)
		}
		if want := uint32(48000 * 8 / 100); st.fragsize != want || !st.adjust || st.channels != 2 || st.rate != 48000 {
			t.Errorf("v%d: fragsize %d (want %d) adjust %v ch %d rate %d", ver, st.fragsize, want, st.adjust, st.channels, st.rate)
		}
		if st.props["media.role"] != "" || st.props["application.name"] != brand.Name {
			t.Errorf("v%d: props %v", ver, st.props)
		}
		// 480 frames in misaligned pieces.
		st.push(ramp(0, 480, 2), 3, 1000, 1001, 2050)
		buf := make([]float32, 2*480)
		if n, err := readWithin(t, s, buf); err != nil || n != len(buf) {
			t.Fatalf("v%d: read %d %v", ver, n, err)
		}
		checkRamp(t, "basic", buf, 0, 2, 0)
		if pos, at := s.Position(); pos != 480 || at.IsZero() {
			t.Errorf("v%d: position %d at %v", ver, pos, at)
		}
		if l := s.Latency(); l < time.Millisecond || l > 200*time.Millisecond {
			t.Errorf("v%d: latency %v", ver, l)
		}
		if p := s.Processing(); p != (ptypes.AudioProcessingFlags{}) {
			t.Errorf("v%d: processing %+v", ver, p)
		}
		if c := s.Config(); c.Frames != 480 || c.SampleRate != 48000 {
			t.Errorf("v%d: config %+v", ver, c)
		}
		if _, err := s.Read(make([]float32, 3)); err != ptypes.ErrCaptureFormat {
			t.Errorf("odd read: %v", err)
		}
		s.Close()
		f.waitGone()
		select {
		case <-s.Done():
		default:
			t.Error("Done open after Close")
		}
		if _, err := s.Read(buf); err != ptypes.ErrCaptureClosed {
			t.Errorf("read after close: %v", err)
		}
		if s.Err() != ptypes.ErrCaptureClosed {
			t.Errorf("Err after close: %v", s.Err())
		}
	}
}

func TestRecordS16AndClamp(t *testing.T) {
	f := newRecFake(t)
	f.set(func(f *recFake) { f.replyFormat = sampleS16LE })
	s, err := OpenRecord(ptypes.AudioCaptureConfig{SampleRate: 16000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := f.waitStream()
	st.push(ramp(0, 160, 1), 1, 7)
	buf := make([]float32, 160)
	if _, err := readWithin(t, s, buf); err != nil {
		t.Fatal(err)
	}
	checkRamp(t, "s16", buf, 0, 1, 1.0/16000)

	// float32 stream with NaN/Inf/out-of-range values.
	f2 := newRecFake(t)
	s2, err := OpenRecord(ptypes.AudioCaptureConfig{SampleRate: 16000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	st2 := f2.waitStream()
	nan := float32(math.NaN())
	st2.push([]float32{nan, float32(math.Inf(1)), float32(math.Inf(-1)), 3, -0.5})
	out := make([]float32, 5)
	if _, err := readWithin(t, s2, out); err != nil {
		t.Fatal(err)
	}
	if out[0] != 0 || out[1] != 1 || out[2] != -1 || out[3] != 1 || out[4] != -0.5 {
		t.Errorf("clamped samples %v", out)
	}
}

func TestRecordDropOldest(t *testing.T) {
	f := newRecFake(t)
	const rate = 8000
	s, err := OpenRecord(ptypes.AudioCaptureConfig{SampleRate: rate, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := f.waitStream()
	total := rate * 3 / 2 // 1.5 s, more than MaxAudioCaptureBuffer
	for i := 0; i < total; i += 800 {
		st.push(ramp(i, 800, 1))
	}
	syncStream(t, s, st)
	if p, _ := s.Position(); p != int64(total) { // dropped frames count too
		t.Fatalf("position %d, want %d", p, total)
	}
	if l := s.Latency(); l < 990*time.Millisecond || l > 1200*time.Millisecond {
		t.Errorf("latency with a full buffer: %v", l)
	}
	buf := make([]float32, 800)
	if _, err := readWithin(t, s, buf); err != nil {
		t.Fatal(err)
	}
	checkRamp(t, "after drop", buf, total-rate, 1, 0)
}

func TestRecordBlockingAndClose(t *testing.T) {
	f := newRecFake(t)
	s, err := OpenRecord(recCfg)
	if err != nil {
		t.Fatal(err)
	}
	st := f.waitStream()
	// A read larger than the ring buffer completes as data streams in.
	big := make([]float32, 2*48000*3/2)
	got := make(chan error, 1)
	go func() {
		_, err := s.Read(big)
		got <- err
	}()
	for i := 0; i < 48000*3/2; i += 4800 {
		st.push(ramp(i, 4800, 2))
	}
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("large read did not complete")
	}
	checkRamp(t, "large", big, 0, 2, 0)

	// Close from another goroutine unblocks a waiting Read.
	go func() {
		_, err := s.Read(make([]float32, 960))
		got <- err
	}()
	go s.Close()
	select {
	case err := <-got:
		if err != ptypes.ErrCaptureClosed {
			t.Errorf("blocked read after close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not unblock Read")
	}
	<-s.Done()
}

func TestRecordSelection(t *testing.T) {
	f := newRecFake(t)
	open := func(c ptypes.AudioCaptureConfig) (string, error) {
		s, err := OpenRecord(c)
		if err != nil {
			return "", err
		}
		defer s.Close()
		st := f.waitStream()
		return st.source.name, nil
	}
	cases := []struct {
		cfg  ptypes.AudioCaptureConfig
		want string
		err  error
	}{
		{ptypes.AudioCaptureConfig{DeviceID: "pulse:mic1"}, "mic1", nil},
		{ptypes.AudioCaptureConfig{Loopback: true}, "sink0.monitor", nil},
		{ptypes.AudioCaptureConfig{DeviceID: "pulse:sink1", Loopback: true}, "sink1.monitor", nil},
		{ptypes.AudioCaptureConfig{DeviceID: "pulse:nope"}, "", ptypes.ErrDeviceNotFound},
		{ptypes.AudioCaptureConfig{DeviceID: "pulse:nope", Loopback: true}, "", ptypes.ErrDeviceNotFound},
		{ptypes.AudioCaptureConfig{DeviceID: "v4l2:mic1"}, "", ptypes.ErrDeviceNotFound},
		{ptypes.AudioCaptureConfig{DeviceID: "pulse:"}, "", ptypes.ErrDeviceNotFound},
		{ptypes.AudioCaptureConfig{DeviceID: "pulse:a\nb"}, "", ptypes.ErrDeviceNotFound},
		// A page must never get system audio through a microphone id.
		{ptypes.AudioCaptureConfig{DeviceID: "pulse:sink0.monitor"}, "", ptypes.ErrDeviceNotFound},
		{ptypes.AudioCaptureConfig{SampleRate: 1}, "", ptypes.ErrCaptureFormat},
	}
	for _, c := range cases {
		got, err := open(c.cfg)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%+v: err %v, want %v", c.cfg, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%+v: source %q err %v, want %q", c.cfg, got, err, c.want)
		}
	}

	// Default source is a monitor (a machine without microphone):
	// refuse instead of capturing system audio.
	f.mu.Lock()
	f.defSource = "sink0.monitor"
	f.mu.Unlock()
	if s, err := OpenRecord(recCfg); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		if s != nil {
			s.Close()
		}
		t.Errorf("default monitor source: %v", err)
	}
	// The server reports the source only by name (index invalid).
	f.drainStreams()
	f.mu.Lock()
	f.defSource = "mic1"
	f.replyNoIdx = true
	f.mu.Unlock()
	if got, err := open(recCfg); err != nil || got != "mic1" {
		t.Errorf("by-name verification: %q %v", got, err)
	}
	// The server records from another source than the one named.
	other := "mic0"
	f.mu.Lock()
	f.replyName = &other
	f.mu.Unlock()
	if s, err := OpenRecord(ptypes.AudioCaptureConfig{DeviceID: "pulse:mic1"}); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		if s != nil {
			s.Close()
		}
		t.Errorf("server substituted a source: %v", err)
	}
}

func TestRecordErrors(t *testing.T) {
	shortTimeouts(t)
	// No server.
	dir := t.TempDir()
	t.Setenv("PULSE_SERVER", "unix:"+filepath.Join(dir, "none"))
	if _, err := OpenRecord(recCfg); !errors.Is(err, ptypes.ErrNoCapture) {
		t.Errorf("no server: %v", err)
	}
	if _, err := Devices(); !errors.Is(err, ptypes.ErrNoCapture) {
		t.Errorf("Devices without server: %v", err)
	}
	if _, err := Watch(func() {}); !errors.Is(err, ptypes.ErrNoCapture) {
		t.Errorf("Watch without server: %v", err)
	}

	for code, want := range map[uint32]error{
		errCodeAccess:   ptypes.ErrCaptureDenied,
		errCodeNoEntity: ptypes.ErrDeviceNotFound,
		errCodeBusy:     ptypes.ErrDeviceBusy,
		10:              ptypes.ErrNoCapture,
	} {
		f := newRecFake(t)
		f.set(func(f *recFake) { f.createErr = code })
		if s, err := OpenRecord(recCfg); !errors.Is(err, want) {
			if s != nil {
				s.Close()
			}
			t.Errorf("create error %d: %v, want %v", code, err, want)
		}
	}

	f := newRecFake(t)
	f.set(func(f *recFake) { f.replyRate = 44100 })
	if s, err := OpenRecord(recCfg); !errors.Is(err, ptypes.ErrCaptureFormat) {
		if s != nil {
			s.Close()
		}
		t.Errorf("rate mismatch: %v", err)
	}
	f = newRecFake(t)
	f.set(func(f *recFake) { f.replyFormat = 7 })
	if s, err := OpenRecord(recCfg); !errors.Is(err, ptypes.ErrCaptureFormat) {
		if s != nil {
			s.Close()
		}
		t.Errorf("format mismatch: %v", err)
	}
}

// expectCaptureLost waits for the stream to end with ErrDeviceLost.
func expectCaptureLost(t *testing.T, s *RecordStream, what string) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: stream not lost", what)
	}
	if !errors.Is(s.Err(), ptypes.ErrDeviceLost) {
		t.Errorf("%s: Err = %v", what, s.Err())
	}
	if _, err := readWithin(t, s, make([]float32, 2)); !errors.Is(err, ptypes.ErrDeviceLost) {
		t.Errorf("%s: read after loss: %v", what, err)
	}
	s.Close()
	if !errors.Is(s.Err(), ptypes.ErrDeviceLost) {
		t.Errorf("%s: Err after Close = %v", what, s.Err())
	}
}

func TestRecordEvents(t *testing.T) {
	shortTimeouts(t)
	old := recordTimingInterval
	recordTimingInterval = 10 * time.Millisecond
	t.Cleanup(func() { recordTimingInterval = old })
	open := func(f *recFake, c ptypes.AudioCaptureConfig) (*RecordStream, *fkStream) {
		t.Helper()
		s, err := OpenRecord(c)
		if err != nil {
			t.Fatal(err)
		}
		return s, f.waitStream()
	}
	// alive checks that the stream still delivers audio.
	alive := func(what string, s *RecordStream, st *fkStream) {
		t.Helper()
		st.push(ramp(0, 48, 2))
		buf := make([]float32, 96)
		if _, err := readWithin(t, s, buf); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	f := newRecFake(t)
	s, st := open(f, recCfg)
	st.kill()
	expectCaptureLost(t, s, "killed")

	s, st = open(f, recCfg)
	f.mu.Lock()
	st.c.nc.Close()
	f.mu.Unlock()
	expectCaptureLost(t, s, "disconnect")

	// Default stream follows the default source.
	s, st = open(f, recCfg)
	mic1, _ := f.findDev(false, 2, "")
	st.suspend(true)
	st.suspend(false)
	st.move(mic1)
	alive("moved to mic1", s, st)
	// ... but never onto a monitor.
	mon, _ := f.findDev(false, 1, "")
	st.move(mon)
	expectCaptureLost(t, s, "moved to monitor")

	// Named source moved by the user while it exists: keep going.
	s, st = open(f, ptypes.AudioCaptureConfig{DeviceID: "pulse:mic1"})
	mic0, _ := f.findDev(false, 0, "")
	st.move(mic0)
	alive("user move", s, st)
	// The named source disappears and the server rescues the stream to
	// another one: the granted device is gone.
	f.removeSource("mic1")
	st.move(mic0)
	expectCaptureLost(t, s, "named source removed")

	// Loopback moved onto a real input.
	s, st = open(f, ptypes.AudioCaptureConfig{Loopback: true})
	st.move(mic0)
	expectCaptureLost(t, s, "loopback moved to a microphone")

	// A server that stops answering latency queries is dead.
	f.mu.Lock()
	f.noLatency = true
	f.mu.Unlock()
	s, _ = open(f, recCfg)
	expectCaptureLost(t, s, "server hung")
}

func TestRecordVoiceProps(t *testing.T) {
	f := newRecFake(t)
	s, err := OpenRecord(ptypes.AudioCaptureConfig{Voice: true})
	if err != nil {
		t.Fatal(err)
	}
	st := f.waitStream()
	if st.props["media.role"] != "phone" || st.props["filter.want"] != "echo-cancel" {
		t.Errorf("voice props %v", st.props)
	}
	if s.Processing().EchoCancelled {
		t.Error("echo cancellation reported without the module")
	}
	// PulseAudio's filter-apply moves the stream to the echo-cancel
	// source: now it is verified.
	f.mu.Lock()
	ec := fkDev{index: 9, name: "mic0.echo-cancel", desc: "Echo-Cancel Source", monitor: invalidIndex, driver: "module-echo-cancel.c", card: invalidIndex, rate: 48000, channels: 1}
	f.sources = append(f.sources, ec)
	f.mu.Unlock()
	st.move(ec)
	deadline := time.Now().Add(5 * time.Second)
	for !s.Processing().EchoCancelled {
		if time.Now().After(deadline) {
			t.Fatal("echo-cancel source not detected")
		}
		time.Sleep(time.Millisecond) // polling a flag set by a server round trip
	}
	s.Close()
}

func TestRecordHostileData(t *testing.T) {
	shortTimeouts(t)
	f := newRecFake(t)
	f.set(func(f *recFake) { f.latencyUsec = 1 << 62 })
	s, err := OpenRecord(recCfg)
	if err != nil {
		t.Fatal(err)
	}
	st := f.waitStream()
	// SHM references and other channels are ignored; real data follows.
	st.memblock(make([]byte, 64), 0x80000000)
	other := *st
	other.index = 99
	other.memblock(make([]byte, 64), 0)
	st.memblock(nil, 0)
	st.push(ramp(5, 48, 2))
	buf := make([]float32, 96)
	if _, err := readWithin(t, s, buf); err != nil {
		t.Fatal(err)
	}
	checkRamp(t, "after junk", buf, 5, 2, 0)
	if l := s.Latency(); l < 0 || l > 2*ptypes.MaxAudioCaptureBuffer {
		t.Errorf("latency %v", l)
	}
	// A memblock over the packet cap kills the connection.
	st.c.write(hugeHeader(st.index))
	expectCaptureLost(t, s, "huge memblock")
}

func TestDevices(t *testing.T) {
	for _, ver := range []uint32{13, 15, 16, 21, 22, 32, 35} {
		f := newRecFake(t)
		f.set(func(f *recFake) { f.version = ver })
		f.mu.Lock()
		f.defSource = "mic1"
		f.defSink = "sink1"
		f.sources[0].desc = "Built-in\x01 Mic\u0085rophone " + strings.Repeat("é", 300)
		f.mu.Unlock()
		devs, err := Devices()
		if err != nil {
			t.Fatalf("v%d: %v", ver, err)
		}
		var ids []string
		for _, d := range devs {
			ids = append(ids, d.Kind.String()+"="+d.ID)
			if len(d.Label) > ptypes.MaxDeviceLabel {
				t.Errorf("v%d: label of %d bytes", ver, len(d.Label))
			}
		}
		want := "audioinput=pulse:mic1 audioinput=pulse:mic0 audiooutput=pulse:sink1 audiooutput=pulse:sink0"
		if got := strings.Join(ids, " "); got != want {
			t.Fatalf("v%d: devices %s", ver, got)
		}
		in0, in1, out0 := devs[0], devs[1], devs[2]
		if !in0.Default || in1.Default || !out0.Default || devs[3].Default {
			t.Errorf("v%d: defaults %v %v %v %v", ver, in0.Default, in1.Default, out0.Default, devs[3].Default)
		}
		if in0.Label != "USB Mic" || in0.SampleRate != 16000 || in0.Channels != 1 {
			t.Errorf("v%d: mic1 %+v", ver, in0)
		}
		if !strings.HasPrefix(in1.Label, "Built-in Microphone é") || strings.ContainsAny(in1.Label, "\x01\u0085") {
			t.Errorf("v%d: label %q", ver, in1.Label)
		}
		// Group ids: bus path (v13+) else card (v15+).
		switch {
		case ver >= 13 && in1.GroupID != "pulse:bus:pci-0000:00:1f.3":
			t.Errorf("v%d: mic0 group %q", ver, in1.GroupID)
		case ver >= 15 && out0.GroupID != "pulse:card:1":
			t.Errorf("v%d: sink1 group %q", ver, out0.GroupID)
		case ver >= 13 && in0.GroupID != "/devices/pci0000:00/0000:00:14.0/usb3/3-1":
			t.Errorf("v%d: USB mic group %q (must match the V4L2 camera's)", ver, in0.GroupID)
		case ver < 13 && in0.GroupID != "":
			t.Errorf("v%d: mic1 group %q", ver, in0.GroupID)
		}
		if ver >= 13 && devs[3].GroupID != in1.GroupID {
			t.Errorf("v%d: speaker and mic of one card differ: %q %q", ver, devs[3].GroupID, in1.GroupID)
		}
	}

	// Many sources: bounded, the default first even when listed last.
	f := newRecFake(t)
	f.mu.Lock()
	for i := 0; i < 100; i++ {
		f.sources = append(f.sources, fkDev{index: uint32(10 + i), name: "extra" + string(rune('a'+i%26)) + strings.Repeat("x", i), monitor: invalidIndex, card: invalidIndex, rate: 48000, channels: 2})
	}
	f.sources = append(f.sources, fkDev{index: 500, name: "last", monitor: invalidIndex, card: invalidIndex, rate: 48000, channels: 2})
	f.sources = append(f.sources, f.sources[0]) // duplicate name
	f.defSource = "last"
	f.mu.Unlock()
	devs, err := Devices()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range devs {
		if d.Kind == ptypes.AudioInput {
			n++
		}
	}
	if n != ptypes.MaxCaptureDevices || devs[0].ID != "pulse:last" || !devs[0].Default || devs[0].Label != "last" {
		t.Errorf("%d inputs, first %+v", n, devs[0])
	}
}

func TestWatch(t *testing.T) {
	oldC, oldMin := watchCoalesce, watchBackoffMin
	watchCoalesce, watchBackoffMin = 20*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { watchCoalesce, watchBackoffMin = oldC, oldMin })
	shortTimeouts(t)

	f := newRecFake(t)
	var n1, n2 atomic.Int32
	calls := make(chan int, 64)
	cancel1, err := Watch(func() { n1.Add(1); calls <- 1 })
	if err != nil {
		t.Fatal(err)
	}
	cancel2, err := Watch(func() { n2.Add(1); calls <- 2 })
	if err != nil {
		t.Fatal(err)
	}
	sub := f.waitSub()
	wait := func(what string) {
		t.Helper()
		got := map[int]bool{}
		for len(got) < 2 {
			select {
			case w := <-calls:
				got[w] = true
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: watchers not notified (%v)", what, got)
			}
		}
	}
	// A burst of events is coalesced.
	for i := 0; i < 20; i++ {
		sub.subEvent(subFacilitySrc|subTypeNew, uint32(i))
	}
	wait("burst")
	if a, b := n1.Load(), n2.Load(); a > 3 || b > 3 {
		t.Errorf("burst of 20 events gave %d/%d notifications", a, b)
	}
	f.mu.Lock()
	if f.subscribeN != 1 {
		t.Errorf("%d subscriptions for two watchers", f.subscribeN)
	}
	f.mu.Unlock()

	// Server restart: notified on loss, reconnects, notified again.
	f.stop()
	wait("server gone")
	f.listen()
	f.waitSub()
	wait("server back")

	// Last cancel closes the shared connection.
	cancel1()
	cancel1()
	cancel2()
	f.waitGone() // the first connection (closed by stop)
	f.waitGone()

	if !subscribeRelevant(subFacilitySink|subTypeRemove) || subscribeRelevant(subFacilitySrc|subTypeChange) ||
		!subscribeRelevant(subFacilitySrv|subTypeChange) || subscribeRelevant(0x04 /* sink input */) {
		t.Error("subscribeRelevant")
	}
}

func TestSysfsGroup(t *testing.T) {
	for in, want := range map[string]string{
		"/devices/pci0000:00/0000:00:14.0/usb3/3-1/3-1:1.0/sound/card1":         "/devices/pci0000:00/0000:00:14.0/usb3/3-1",
		"/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2.4/1-2.4:1.2/sound/card3": "/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2.4",
		"/devices/pci0000:00/0000:00:1f.3/sound/card0":                          "/devices/pci0000:00/0000:00:1f.3",
		"/devices/platform/snd_aloop.0/sound/card2":                             "/devices/platform/snd_aloop.0",
		"/sys/devices/x/sound/card0":                                            "",
		"devices/x":                                                             "",
		"/devices/sound/card0":                                                  "",
		"/devices/a\nb":                                                         "",
		"":                                                                      "",
	} {
		if got := sysfsGroup(in); got != want {
			t.Errorf("sysfsGroup(%q) = %q, want %q", in, got, want)
		}
	}
}
