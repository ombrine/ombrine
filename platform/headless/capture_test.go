package headless

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

var t0 = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func newSet(t *testing.T, o CaptureOptions) (*CaptureSet, *ManualClock) {
	t.Helper()
	clk := NewManualClock(t0)
	if o.Clock == nil {
		o.Clock = clk
	}
	s, err := NewCaptureSet(o)
	if err != nil {
		t.Fatal(err)
	}
	return s, clk
}

var _ ptypes.CaptureBackend = (*CaptureSet)(nil)

func TestFakeDevices(t *testing.T) {
	s, _ := newSet(t, CaptureOptions{})
	devs, err := s.Devices()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[ptypes.DeviceKind]ptypes.DeviceInfo{}
	for _, d := range devs {
		kinds[d.Kind] = d
	}
	if kinds[ptypes.VideoInput].ID != FakeCameraID || kinds[ptypes.AudioInput].ID != FakeMicID || kinds[ptypes.AudioOutput].ID != FakeSpeakerID {
		t.Fatalf("devices %+v", devs)
	}
	if len(kinds[ptypes.VideoInput].Formats) == 0 || !kinds[ptypes.VideoInput].Default {
		t.Fatalf("camera %+v", kinds[ptypes.VideoInput])
	}
	if err := s.RequestOSCapturePermission(ptypes.VideoInput); err != nil {
		t.Fatal(err)
	}
}

type frameRec struct {
	mu     sync.Mutex
	frames []ptypes.RawFrame
	marks  []uint16
	tss    []uint32
	ok     []bool
	got    chan struct{}
}

func newRec() *frameRec { return &frameRec{got: make(chan struct{}, 1<<16)} }

func (r *frameRec) deliver(f *ptypes.RawFrame) {
	if err := f.Validate(); err != nil {
		panic(err)
	}
	var c uint16
	var ts uint32
	var ok bool
	if f.Format.Pix == ptypes.PixBGRA {
		c, ts, ok = ReadMarkerBGRA(f.Planes[0], f.Strides[0], f.Format.Width, f.Format.Height)
	} else {
		c, ts, ok = ReadMarker(f.Planes[0], f.Strides[0], f.Format.Width, f.Format.Height)
	}
	r.mu.Lock()
	r.frames = append(r.frames, ptypes.RawFrame{Format: f.Format, Captured: f.Captured})
	r.marks = append(r.marks, c)
	r.tss = append(r.tss, ts)
	r.ok = append(r.ok, ok)
	r.mu.Unlock()
	r.got <- struct{}{}
}

func (r *frameRec) n() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.frames)
}

func TestFakeCameraExactTiming(t *testing.T) {
	s, clk := newSet(t, CaptureOptions{})
	vc, err := s.OpenCamera("", ptypes.VideoFormat{Width: 320, Height: 240, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	if f := vc.Format(); f.Width != 320 || f.Height != 240 || f.FPS != 30 || f.Pix != ptypes.PixI420 {
		t.Fatalf("format %v", f)
	}
	r := newRec()
	if err := vc.Start(r.deliver); err != nil {
		t.Fatal(err)
	}
	if err := vc.Start(r.deliver); !errors.Is(err, ptypes.ErrCaptureStarted) {
		t.Fatalf("second Start: %v", err)
	}
	if !clk.WaitSleepers(1, 5*time.Second) {
		t.Fatal("camera did not reach its first sleep")
	}
	clk.Advance(time.Second)
	if !clk.WaitSleepers(1, 5*time.Second) {
		t.Fatal("camera did not catch up")
	}
	if n := r.n(); n != 31 { // frames 0..30 at t0 + n/30 s
		t.Fatalf("%d frames after 1 s, want 31", n)
	}
	for i, f := range r.frames {
		want := t0.Add(time.Duration(float64(i) * float64(time.Second) / 30))
		if !f.Captured.Equal(want) {
			t.Fatalf("frame %d captured %v want %v", i, f.Captured, want)
		}
		if !r.ok[i] || r.marks[i] != uint16(i) || r.tss[i] != uint32(want.UnixMilli()) {
			t.Fatalf("frame %d marker ok=%v counter=%d ts=%d", i, r.ok[i], r.marks[i], r.tss[i])
		}
	}
	vc.Close()
	<-vc.Done()
	if !errors.Is(vc.Err(), ptypes.ErrCaptureClosed) {
		t.Fatalf("err %v", vc.Err())
	}
	if s.OpenCount(FakeCameraID) != 0 {
		t.Fatal("capture still tracked after Close")
	}
}

func TestFakeCameraUnplugAndDeny(t *testing.T) {
	s, clk := newSet(t, CaptureOptions{})
	notified := make(chan struct{}, 4)
	cancel := s.WatchDevices(func() { notified <- struct{}{} })
	defer cancel()
	vc, err := s.OpenCamera(FakeCameraID, ptypes.VideoFormat{})
	if err != nil {
		t.Fatal(err)
	}
	if f := vc.Format(); f.Width != 640 || f.Height != 480 {
		t.Fatalf("default format %v", f)
	}
	r := newRec()
	vc.Start(r.deliver)
	clk.WaitSleepers(1, 5*time.Second)
	s.Unplug(FakeCameraID)
	<-vc.Done()
	if !errors.Is(vc.Err(), ptypes.ErrDeviceLost) {
		t.Fatalf("err after unplug %v", vc.Err())
	}
	<-notified
	devs, _ := s.Devices()
	for _, d := range devs {
		if d.ID == FakeCameraID {
			t.Fatal("unplugged camera still listed")
		}
	}
	if _, err := s.OpenCamera("", ptypes.VideoFormat{}); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Fatalf("open unplugged: %v", err)
	}
	s.Plug(FakeCameraID)
	<-notified

	s.Deny(ptypes.AudioInput, true)
	if _, err := s.OpenAudioInput(ptypes.AudioCaptureConfig{}); !errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Fatalf("denied mic open: %v", err)
	}
	if err := s.RequestOSCapturePermission(ptypes.AudioInput); !errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Fatalf("permission: %v", err)
	}
	s.Deny(ptypes.AudioInput, false)
	m, err := s.OpenAudioInput(ptypes.AudioCaptureConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.Deny(ptypes.AudioInput, true)
	if _, err := m.Read(make([]float32, 480)); !errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Fatalf("read after revocation: %v", err)
	}
}

func TestFakeCameraCloseInsideDeliver(t *testing.T) {
	s, clk := newSet(t, CaptureOptions{})
	vc, _ := s.OpenCamera("", ptypes.VideoFormat{Width: 64, Height: 48, FPS: 10})
	var calls int
	vc.Start(func(*ptypes.RawFrame) {
		calls++
		if calls == 3 {
			vc.Close()
		}
	})
	for i := 0; i < 10; i++ {
		select {
		case <-vc.Done():
			i = 10
		default:
			clk.WaitSleepers(1, time.Second)
			clk.Advance(100 * time.Millisecond)
		}
	}
	<-vc.Done()
	if calls != 3 {
		t.Fatalf("deliver called %d times, want 3", calls)
	}
}

func TestFakeCameraCloseBeforeStart(t *testing.T) {
	s, _ := newSet(t, CaptureOptions{})
	vc, _ := s.OpenCamera("", ptypes.VideoFormat{})
	vc.Close()
	<-vc.Done()
	if err := vc.Start(func(*ptypes.RawFrame) {}); !errors.Is(err, ptypes.ErrCaptureClosed) {
		t.Fatalf("start after close: %v", err)
	}
}

func TestFakeCameraRealClockSkips(t *testing.T) {
	s, err := NewCaptureSet(CaptureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	vc, _ := s.OpenCamera("", ptypes.VideoFormat{Width: 64, Height: 48, FPS: 100})
	r := newRec()
	slow := true
	vc.Start(func(f *ptypes.RawFrame) {
		r.deliver(f)
		if slow {
			slow = false
			time.Sleep(60 * time.Millisecond) // a slow consumer: the device must skip, not queue
		}
	})
	for r.n() < 3 {
		<-r.got
	}
	vc.Close()
	<-vc.Done()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.marks[1]-r.marks[0] < 4 {
		t.Fatalf("no skip after a 60 ms stall at 100 fps: counters %v", r.marks)
	}
}

func TestMarkerRoundTripScaled(t *testing.T) {
	for _, w := range []int{40, 160, 320, 641, 1280, 1920} {
		h := w * 9 / 16
		y := make([]byte, w*h)
		for i := range y {
			y[i] = byte(i * 7)
		}
		DrawMarker(y, w, w, h, 0xBEEF, 0xDEADBEEF)
		c, ts, ok := ReadMarker(y, w, w, h)
		if !ok || c != 0xBEEF || ts != 0xDEADBEEF {
			t.Fatalf("w=%d: %x %x %v", w, c, ts, ok)
		}
		if w >= 160 {
			// Halve the image (box filter), as a receiver scaling down would.
			w2, h2 := w/2, h/2
			y2 := make([]byte, w2*h2)
			for yy := 0; yy < h2; yy++ {
				for xx := 0; xx < w2; xx++ {
					s := int(y[2*yy*w+2*xx]) + int(y[2*yy*w+2*xx+1]) + int(y[(2*yy+1)*w+2*xx]) + int(y[(2*yy+1)*w+2*xx+1])
					y2[yy*w2+xx] = byte(s / 4)
				}
			}
			c, ts, ok := ReadMarker(y2, w2, w2, h2)
			if !ok || c != 0xBEEF || ts != 0xDEADBEEF {
				t.Fatalf("w=%d halved: %x %x %v", w, c, ts, ok)
			}
		}
	}
	// Too small or a broken parity bit: not ok, no panic.
	if _, _, ok := ReadMarker(make([]byte, 30*20), 30, 30, 20); ok {
		t.Fatal("marker read from a 30 px frame")
	}
	y := make([]byte, 320*240)
	DrawMarker(y, 320, 320, 240, 1, 2)
	x0, y0, x1, y1 := cellRect(0, 15, 320)
	for yy := y0; yy < y1; yy++ {
		for xx := x0; xx < x1; xx++ {
			y[yy*320+xx] ^= 0xff
		}
	}
	if _, _, ok := ReadMarker(y, 320, 320, 240); ok {
		t.Fatal("parity error not detected")
	}
	if _, _, ok := ReadMarker(y[:100], 320, 320, 240); ok {
		t.Fatal("short buffer accepted")
	}
}

func TestFakeMicTiming(t *testing.T) {
	s, clk := newSet(t, CaptureOptions{})
	m, err := s.OpenAudioInput(ptypes.AudioCaptureConfig{Channels: 2})
	if err != nil {
		t.Fatal(err)
	}
	c := m.Config()
	if c.SampleRate != 48000 || c.Channels != 2 || c.Frames != 480 {
		t.Fatalf("config %+v", c)
	}
	if _, err := m.Read(make([]float32, 3)); !errors.Is(err, ptypes.ErrCaptureFormat) {
		t.Fatalf("odd read: %v", err)
	}
	buf := make([]float32, 2*48000) // one second
	done := make(chan error)
	go func() { _, err := m.Read(buf); done <- err }()
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(999 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("Read returned before the audio was captured")
	default:
	}
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(time.Millisecond)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Burst for the first 50 ms (1 kHz), tone after (440 Hz): count zero
	// crossings of the left channel.
	zc := func(from, to int) int {
		n := 0
		for i := from + 1; i < to; i++ {
			if (buf[2*i-2] < 0) != (buf[2*i] < 0) {
				n++
			}
		}
		return n
	}
	if n := zc(0, 2400); n < 95 || n > 105 { // 1 kHz over 50 ms: 100 crossings
		t.Fatalf("burst crossings %d", n)
	}
	if n := zc(4800, 48000); n < 765 || n > 820 { // 440 Hz over 0.9 s: 792
		t.Fatalf("tone crossings %d", n)
	}
	if buf[1000] != buf[1001] {
		t.Fatal("channels differ")
	}
	if f, at := m.Position(); f != 48000 || !at.Equal(t0.Add(time.Second)) {
		t.Fatalf("position %d %v", f, at)
	}
	if l := m.Latency(); l != 0 {
		t.Fatalf("latency %v", l)
	}
	// A reader that falls behind loses the oldest audio beyond 1 s.
	clk.Advance(3 * time.Second)
	if l := m.Latency(); l != 3*time.Second {
		t.Fatalf("latency %v", l)
	}
	if _, err := m.Read(make([]float32, 960)); err != nil {
		t.Fatal(err)
	}
	if l := m.Latency(); l != time.Second-10*time.Millisecond {
		t.Fatalf("latency after drop %v", l)
	}
	// Close unblocks a pending Read.
	go func() { _, err := m.Read(buf); done <- err }()
	clk.WaitSleepers(1, 5*time.Second)
	m.Close()
	if err := <-done; !errors.Is(err, ptypes.ErrCaptureClosed) {
		t.Fatalf("read after close: %v", err)
	}
	<-m.Done()
}

func writeWAV(t *testing.T, rate, ch, bits, format int, samples []float64) string {
	var data bytes.Buffer
	for _, v := range samples {
		switch {
		case format == 3:
			binary.Write(&data, binary.LittleEndian, float32(v))
		case bits == 16:
			binary.Write(&data, binary.LittleEndian, int16(v*32767))
		case bits == 8:
			data.WriteByte(byte(v*127 + 128))
		}
	}
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(4+8+16+8+data.Len()+8+2))
	b.WriteString("WAVE")
	b.WriteString("LIST") // an unknown chunk to skip, odd size padded
	binary.Write(&b, binary.LittleEndian, uint32(1))
	b.Write([]byte{0, 0})
	b.WriteString("fmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, uint16(format))
	binary.Write(&b, binary.LittleEndian, uint16(ch))
	binary.Write(&b, binary.LittleEndian, uint32(rate))
	binary.Write(&b, binary.LittleEndian, uint32(rate*ch*bits/8))
	binary.Write(&b, binary.LittleEndian, uint16(ch*bits/8))
	binary.Write(&b, binary.LittleEndian, uint16(bits))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(data.Len()))
	b.Write(data.Bytes())
	p := filepath.Join(t.TempDir(), "a.wav")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFakeMicWAV(t *testing.T) {
	// 24 kHz stereo ramp, played at 48 kHz mono: resampled and downmixed.
	var smp []float64
	for i := 0; i < 2400; i++ {
		smp = append(smp, float64(i)/2400, -float64(i)/4800)
	}
	p := writeWAV(t, 24000, 2, 16, 1, smp)
	s, clk := newSet(t, CaptureOptions{AudioFile: p})
	devs, _ := s.Devices()
	if devs[0].SampleRate != 24000 || devs[0].Channels != 2 {
		t.Fatalf("mic info %+v", devs[0])
	}
	m, _ := s.OpenAudioInput(ptypes.AudioCaptureConfig{})
	buf := make([]float32, 9600) // 200 ms: two loops of the 100 ms file
	done := make(chan error)
	go func() { _, err := m.Read(buf); done <- err }()
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(200 * time.Millisecond)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Output frame k = source frame k/2; mono = (L+R)/2 = i/4800/2... check a few.
	for _, k := range []int{0, 100, 1000, 4000} {
		i := float64(k) / 2
		want := (i/2400 - i/4800) / 2
		if math.Abs(float64(buf[k])-want) > 0.002 {
			t.Fatalf("frame %d = %v want %v", k, buf[k], want)
		}
	}
	if math.Abs(float64(buf[4800])-float64(buf[0])) > 0.002 {
		t.Fatal("file did not loop")
	}
	m.Close()
}

func TestParseWAVRejects(t *testing.T) {
	for name, b := range map[string][]byte{
		"empty":     nil,
		"notriff":   []byte("RIFX\x00\x00\x00\x00WAVE"),
		"nodata":    []byte("RIFF\x00\x00\x00\x00WAVE"),
		"bigchunk":  append([]byte("RIFF\x00\x00\x00\x00WAVEjunk"), 0xff, 0xff, 0xff, 0x7f),
		"datafirst": append([]byte("RIFF\x00\x00\x00\x00WAVEdata"), 4, 0, 0, 0, 1, 2, 3, 4),
	} {
		if _, err := parseWAV(bytes.NewReader(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func writeY4M(t *testing.T, w, h, frames int, hdr string) string {
	var b bytes.Buffer
	b.WriteString(hdr + "\n")
	size := w*h + 2*((w+1)/2)*((h+1)/2)
	for f := 0; f < frames; f++ {
		b.WriteString("FRAME\n")
		b.Write(bytes.Repeat([]byte{byte(f * 40)}, size))
	}
	p := filepath.Join(t.TempDir(), "v.y4m")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFakeCameraY4M(t *testing.T) {
	p := writeY4M(t, 34, 18, 3, "YUV4MPEG2 W34 H18 F25:1 Ip A1:1 C420jpeg XYSCSS=420JPEG")
	s, clk := newSet(t, CaptureOptions{VideoFile: p})
	vc, err := s.OpenCamera("", ptypes.VideoFormat{Width: 1280, Height: 720})
	if err != nil {
		t.Fatal(err)
	}
	if f := vc.Format(); f.Width != 34 || f.Height != 18 || f.FPS != 25 {
		t.Fatalf("y4m format %v", f)
	}
	var lumas []byte
	vc.Start(func(f *ptypes.RawFrame) {
		if err := f.Validate(); err != nil {
			t.Error(err)
		}
		lumas = append(lumas, f.Planes[0][0])
	})
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(200 * time.Millisecond) // frames 0..5 at 25 fps
	clk.WaitSleepers(1, 5*time.Second)
	vc.Close()
	<-vc.Done()
	if !bytes.Equal(lumas, []byte{0, 40, 80, 0, 40, 80}) {
		t.Fatalf("lumas %v", lumas)
	}
}

func TestY4MHeaderRejects(t *testing.T) {
	for _, h := range []string{
		"", "YUV4MPEG", "YUV4MPEG2 W0 H10", "YUV4MPEG2 W10", "YUV4MPEG2 W10 H10 C422",
		"YUV4MPEG2 W99999 H10", "YUV4MPEG2 W10 H10 F1:0", "YUV4MPEG2 W10 H10 F1000:1", "YUV4MPEG2 W10 H10 C420p10",
	} {
		if _, err := parseY4MHeader([]byte(h)); err == nil {
			t.Errorf("%q accepted", h)
		}
	}
	if h, err := parseY4MHeader([]byte("YUV4MPEG2 W10 H12")); err != nil || h.fps != 30 {
		t.Fatalf("default fps: %+v %v", h, err)
	}
}

func TestFakeScreen(t *testing.T) {
	s, clk := newSet(t, CaptureOptions{ScreenSize: image.Pt(640, 360)})
	sc, err := s.ScreenCapture(nil)
	if err != nil || sc.SystemPicker() {
		t.Fatal(err)
	}
	srcs, _ := sc.Sources()
	if len(srcs) != 2 || srcs[0].ID != FakeScreenID || srcs[1].Kind != ptypes.DisplayWindow {
		t.Fatalf("sources %+v", srcs)
	}
	th, err := sc.Thumbnail(FakeScreenID, image.Pt(160, 160))
	if err != nil || th.Bounds().Dx() != 160 || th.Bounds().Dy() != 90 {
		t.Fatalf("thumbnail %v %v", th.Bounds(), err)
	}
	vc, err := sc.Open(FakeWindowID, 5, true)
	if err != nil {
		t.Fatal(err)
	}
	if f := vc.Format(); f.Width != 320 || f.Height != 180 || f.Pix != ptypes.PixBGRA {
		t.Fatalf("window format %v", f)
	}
	r := newRec()
	vc.Start(r.deliver)
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(time.Second)
	clk.WaitSleepers(1, 5*time.Second)
	if r.n() != 6 {
		t.Fatalf("%d screen frames", r.n())
	}
	for i := range r.marks {
		if !r.ok[i] || r.marks[i] != uint16(i) {
			t.Fatalf("screen frame %d marker %d %v", i, r.marks[i], r.ok[i])
		}
	}
	s.Unplug(FakeWindowID)
	<-vc.Done()
	if !errors.Is(vc.Err(), ptypes.ErrDeviceLost) {
		t.Fatalf("window closed: %v", vc.Err())
	}
	if _, err := sc.Open("nope", 5, false); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Fatalf("bad id: %v", err)
	}
}

func FuzzY4M(f *testing.F) {
	f.Add([]byte("YUV4MPEG2 W4 H2 F30:1 C420\nFRAME\n0123456789AB"))
	f.Add([]byte("YUV4MPEG2 W8192 H8192\nFRAME\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		p := filepath.Join(t.TempDir(), "f.y4m")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		fh, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		src, err := newY4MSource(fh)
		if err != nil {
			fh.Close()
			return
		}
		defer src.close()
		for i := 0; i < 4; i++ {
			raw, err := src.frame(int64(i), t0)
			if err != nil {
				return
			}
			if err := raw.Validate(); err != nil {
				t.Fatalf("invalid frame from y4m source: %v", err)
			}
		}
	})
}

func FuzzWAV(f *testing.F) {
	f.Add([]byte("RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\xbb\x00\x00\x00\x77\x01\x00\x02\x00\x10\x00data\x04\x00\x00\x00\x01\x00\x02\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		w, err := parseWAV(bytes.NewReader(b))
		if err != nil {
			return
		}
		if len(w.pcm) == 0 || len(w.pcm)%w.channels != 0 {
			t.Fatalf("bad pcm length %d for %d channels", len(w.pcm), w.channels)
		}
		for _, v := range w.pcm {
			if v != v || v > 1 || v < -1 {
				t.Fatalf("sample %v out of range", v)
			}
		}
		m := &fakeMic{cfg: ptypes.AudioCaptureConfig{SampleRate: 44100, Channels: 3}, wav: w, rate: 44100}
		m.render(make([]float32, 300), 12345)
	})
}
