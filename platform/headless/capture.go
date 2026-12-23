package headless

// Synthetic capture devices (the platform side of Chromium's
// --use-fake-device-for-media-stream), used by tests on every seat and by
// the interop harness:
//
//   - camera "fake-camera-0": I420 frames of moving colour bars and a
//     bouncing box, with a frame counter and the capture timestamp drawn
//     as block codes in the top-left corner (DrawMarker/ReadMarker), so a
//     receiver can measure loss, order and glass-to-glass latency from
//     pixels; or the frames of a .y4m file, looped.
//   - microphone "fake-mic-0": a 440 Hz tone replaced by a 1 kHz burst
//     for the first 50 ms of every second (latency and discontinuity
//     marker); or a .wav file, looped and resampled.
//   - screen "fake-screen-0" (and window "fake-window-0"): BGRA frames of
//     scrolling text with the same marker.
//
// Timing is exact under a ManualClock: frame n is captured at
// start + n/fps and sample k at start + k/rate. With the real clock a
// slow consumer makes the camera skip frames (visible as counter gaps),
// as a real device does.

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"math"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"browser/platform/internal/ptypes"
)

// Device ids and labels of the synthetic devices. The labels are
// Chromium's, so that scripts selecting by label drive both browsers.
const (
	FakeCameraID  = "fake-camera-0"
	FakeMicID     = "fake-mic-0"
	FakeSpeakerID = "fake-speaker-0"
	FakeScreenID  = "fake-screen-0"
	FakeWindowID  = "fake-window-0"

	fakeCameraLabel  = "fake_device_0"
	fakeMicLabel     = "Fake Default Audio Input"
	fakeSpeakerLabel = "Fake Default Audio Output"
	fakeGroup        = "fake-group-0"
)

// Limits on the inputs of the file-backed devices.
const (
	maxY4MHeader   = 4096      // bytes of the stream or a FRAME header line
	maxWAVData     = 256 << 20 // bytes of PCM loaded from a .wav file
	maxWAVChunks   = 1024      // RIFF chunks skipped before "data"
	fakeMaxDim     = 4096      // largest generated frame side
	fakeMinDim     = 16        // smallest generated frame side
	fakeMaxFPS     = 120       // highest generated frame rate
	burstPeriodSec = 1         // the mic burst repeats every second
	burstLen       = time.Second / 20
)

// ---------------------------------------------------------------- clock

// ManualClock is a CaptureClock that moves only when the test says so.
// Synthetic devices on a ManualClock never drop frames: every frame due
// is delivered, in order, with its exact timestamp.
type ManualClock struct {
	mu       sync.Mutex
	now      time.Time
	sleepers map[*manualSleeper]struct{}
	changed  chan struct{} // closed and replaced when sleepers or now change
}

type manualSleeper struct {
	until time.Time
	wake  chan struct{}
}

// NewManualClock returns a clock reading start.
func NewManualClock(start time.Time) *ManualClock {
	return &ManualClock{now: start, sleepers: map[*manualSleeper]struct{}{}, changed: make(chan struct{})}
}

// Virtual marks the clock as simulated (devices then never drop frames).
func (c *ManualClock) Virtual() bool { return true }

// Now implements CaptureClock.
func (c *ManualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *ManualClock) broadcast() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// Advance moves the clock forward by d and wakes the sleepers now due.
func (c *ManualClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d > 0 {
		c.now = c.now.Add(d)
	}
	for s := range c.sleepers {
		if !c.now.Before(s.until) {
			delete(c.sleepers, s)
			close(s.wake)
		}
	}
	c.broadcast()
}

// SleepUntil implements CaptureClock.
func (c *ManualClock) SleepUntil(t time.Time, cancel <-chan struct{}) bool {
	c.mu.Lock()
	if !c.now.Before(t) {
		c.mu.Unlock()
		select {
		case <-cancel:
			return false
		default:
			return true
		}
	}
	s := &manualSleeper{until: t, wake: make(chan struct{})}
	c.sleepers[s] = struct{}{}
	c.broadcast()
	c.mu.Unlock()
	select {
	case <-s.wake:
		return true
	case <-cancel:
		c.mu.Lock()
		delete(c.sleepers, s)
		c.broadcast()
		c.mu.Unlock()
		return false
	}
}

// Sleepers returns how many goroutines are blocked in SleepUntil.
func (c *ManualClock) Sleepers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sleepers)
}

// WaitSleepers blocks until at least n goroutines are blocked in
// SleepUntil (every device caught up with the clock) or the real-time
// timeout passes; it reports whether the count was reached.
func (c *ManualClock) WaitSleepers(n int, timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		got, ch := len(c.sleepers), c.changed
		c.mu.Unlock()
		if got >= n {
			return true
		}
		select {
		case <-ch:
		case <-deadline.C:
			return false
		}
	}
}

func isVirtual(c ptypes.CaptureClock) bool {
	v, ok := c.(interface{ Virtual() bool })
	return ok && v.Virtual()
}

// ---------------------------------------------------------------- set

// CaptureOptions configures the synthetic devices.
type CaptureOptions struct {
	Clock     ptypes.CaptureClock // nil: real time
	VideoFile string              // .y4m (4:2:0) played by the camera instead of the pattern
	AudioFile string              // .wav played by the microphone instead of the tone
	NoMarker  bool                // do not draw the frame-counter/timestamp code
	// ScreenSize of fake-screen-0 (default 1280x720); fake-window-0 is
	// half of it.
	ScreenSize image.Point
}

// CaptureSet is a ptypes.CaptureBackend of synthetic devices. Tests use
// Unplug/Plug to simulate hot-plugging (open captures of an unplugged
// device end with ErrDeviceLost) and Deny to simulate an OS refusal.
type CaptureSet struct {
	o     CaptureOptions
	clock ptypes.CaptureClock
	wav   *wavData   // nil: tone
	y4m   *y4mHeader // nil: pattern

	mu        sync.Mutex
	unplugged map[string]bool
	denied    map[ptypes.DeviceKind]bool
	open      map[string]map[fakeCloser]struct{}
	watchers  ptypes.Watchers
}

type fakeCloser interface{ lose(err error) }

// NewCaptureSet validates o (and loads the audio file, checks the video
// file's header) and returns the device set.
func NewCaptureSet(o CaptureOptions) (*CaptureSet, error) {
	s := &CaptureSet{o: o, clock: o.Clock, unplugged: map[string]bool{}, denied: map[ptypes.DeviceKind]bool{},
		open: map[string]map[fakeCloser]struct{}{}}
	if s.clock == nil {
		s.clock = ptypes.RealClock{}
	}
	if o.ScreenSize == (image.Point{}) {
		s.o.ScreenSize = image.Pt(1280, 720)
	}
	if p := s.o.ScreenSize; p.X < fakeMinDim || p.Y < fakeMinDim || p.X > fakeMaxDim || p.Y > fakeMaxDim {
		return nil, ptypes.ErrCaptureFormat
	}
	if o.AudioFile != "" {
		f, err := os.Open(o.AudioFile)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		w, err := parseWAV(f)
		if err != nil {
			return nil, err
		}
		s.wav = w
	}
	if o.VideoFile != "" {
		f, err := os.Open(o.VideoFile)
		if err != nil {
			return nil, err
		}
		h, _, err := readY4MHeader(bufio.NewReader(f))
		f.Close()
		if err != nil {
			return nil, err
		}
		s.y4m = &h
	}
	return s, nil
}

// Clock returns the clock driving the devices.
func (s *CaptureSet) Clock() ptypes.CaptureClock { return s.clock }

func (s *CaptureSet) cameraFormats() []ptypes.VideoFormat {
	if s.y4m != nil {
		return []ptypes.VideoFormat{{Width: s.y4m.w, Height: s.y4m.h, FPS: s.y4m.fps, Pix: ptypes.PixI420}}
	}
	var fs []ptypes.VideoFormat
	for _, sz := range [][2]int{{320, 240}, {640, 360}, {640, 480}, {1280, 720}, {1920, 1080}} {
		for _, fps := range []float64{15, 30, 60} {
			fs = append(fs, ptypes.VideoFormat{Width: sz[0], Height: sz[1], FPS: fps, Pix: ptypes.PixI420})
		}
	}
	return fs
}

// Devices implements CaptureBackend.
func (s *CaptureSet) Devices() ([]ptypes.DeviceInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ptypes.DeviceInfo
	if !s.unplugged[FakeMicID] {
		rate, ch := ptypes.DefaultCaptureRate, 1
		if s.wav != nil {
			rate, ch = s.wav.rate, s.wav.channels
		}
		out = append(out, ptypes.DeviceInfo{ID: FakeMicID, Kind: ptypes.AudioInput, Label: fakeMicLabel,
			GroupID: fakeGroup, Default: true, SampleRate: rate, Channels: ch})
	}
	if !s.unplugged[FakeCameraID] {
		out = append(out, ptypes.DeviceInfo{ID: FakeCameraID, Kind: ptypes.VideoInput, Label: fakeCameraLabel,
			GroupID: fakeGroup, Default: true, Formats: s.cameraFormats(), Facing: "user"})
	}
	if !s.unplugged[FakeSpeakerID] {
		out = append(out, ptypes.DeviceInfo{ID: FakeSpeakerID, Kind: ptypes.AudioOutput, Label: fakeSpeakerLabel,
			GroupID: fakeGroup, Default: true, SampleRate: 48000, Channels: 2})
	}
	return out, nil
}

// WatchDevices implements CaptureBackend.
func (s *CaptureSet) WatchDevices(fn func()) (cancel func()) {
	c, _ := s.watchers.Add(fn)
	return c
}

// RequestOSCapturePermission implements CaptureBackend: ErrCaptureDenied
// after Deny(kind, true).
func (s *CaptureSet) RequestOSCapturePermission(kind ptypes.DeviceKind) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.denied[kind] {
		return ptypes.ErrCaptureDenied
	}
	return nil
}

// Deny makes the "OS" refuse (or allow again) capture of kind: open
// calls fail with ErrCaptureDenied and open captures end with it.
func (s *CaptureSet) Deny(kind ptypes.DeviceKind, deny bool) {
	s.mu.Lock()
	s.denied[kind] = deny
	var victims []fakeCloser
	if deny {
		for id, m := range s.open {
			if fakeKind(id) == kind {
				for c := range m {
					victims = append(victims, c)
				}
			}
		}
	}
	s.mu.Unlock()
	for _, c := range victims {
		c.lose(ptypes.ErrCaptureDenied)
	}
}

func fakeKind(id string) ptypes.DeviceKind {
	switch id {
	case FakeMicID:
		return ptypes.AudioInput
	case FakeSpeakerID:
		return ptypes.AudioOutput
	}
	return ptypes.VideoInput // camera, screen and window captures
}

// Unplug removes a device: it disappears from Devices, open captures of
// it end with ErrDeviceLost, and watchers are notified.
func (s *CaptureSet) Unplug(id string) {
	s.mu.Lock()
	s.unplugged[id] = true
	var victims []fakeCloser
	for c := range s.open[id] {
		victims = append(victims, c)
	}
	s.mu.Unlock()
	for _, c := range victims {
		c.lose(ptypes.ErrDeviceLost)
	}
	s.watchers.Notify()
}

// Plug brings back an unplugged device and notifies watchers.
func (s *CaptureSet) Plug(id string) {
	s.mu.Lock()
	delete(s.unplugged, id)
	s.mu.Unlock()
	s.watchers.Notify()
}

// OpenCount returns how many captures of device id are open.
func (s *CaptureSet) OpenCount(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open[id])
}

// admit checks that id may be opened (mu not held).
func (s *CaptureSet) admit(id string, kind ptypes.DeviceKind) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.denied[kind] {
		return ptypes.ErrCaptureDenied
	}
	if s.unplugged[id] {
		return ptypes.ErrDeviceNotFound
	}
	return nil
}

func (s *CaptureSet) track(id string, c fakeCloser) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.open[id]
	if m == nil {
		m = map[fakeCloser]struct{}{}
		s.open[id] = m
	}
	m[c] = struct{}{}
}

func (s *CaptureSet) untrack(id string, c fakeCloser) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open[id], c)
}

// OpenCamera implements CaptureBackend. The generated pattern can be any
// size from 16x16 to 4096x4096 at 1 to 120 fps (want is clamped); a
// .y4m file plays at its own size and rate.
func (s *CaptureSet) OpenCamera(id string, want ptypes.VideoFormat) (ptypes.VideoCapture, error) {
	if id == "" {
		id = FakeCameraID
	}
	if id != FakeCameraID {
		return nil, ptypes.ErrDeviceNotFound
	}
	if err := s.admit(id, ptypes.VideoInput); err != nil {
		return nil, err
	}
	var src frameSource
	if s.y4m != nil {
		f, err := os.Open(s.o.VideoFile)
		if err != nil {
			return nil, ptypes.ErrDeviceBusy
		}
		ys, err := newY4MSource(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		src = ys
	} else {
		if want.Width == 0 && want.Height == 0 {
			want.Width, want.Height = ptypes.DefaultVideoFormat.Width, ptypes.DefaultVideoFormat.Height
		} else if want.Width == 0 {
			want.Width = want.Height * 4 / 3
		} else if want.Height == 0 {
			want.Height = want.Width * 3 / 4
		}
		if want.FPS == 0 {
			want.FPS = ptypes.DefaultVideoFormat.FPS
		}
		w := clampInt(want.Width, fakeMinDim, fakeMaxDim)
		h := clampInt(want.Height, fakeMinDim, fakeMaxDim)
		fps := math.Min(math.Max(want.FPS, 1), fakeMaxFPS)
		src = newPatternSource(w, h, fps, !s.o.NoMarker)
	}
	return s.newVideo(id, src), nil
}

func clampInt(v, lo, hi int) int { return max(lo, min(v, hi)) }

// ScreenCapture implements CaptureBackend.
func (s *CaptureSet) ScreenCapture(ptypes.Window) (ptypes.ScreenCapturer, error) {
	return fakeScreens{s}, nil
}

// ---------------------------------------------------------------- video

// frameSource renders frame n (captured at the given time) into a
// RawFrame whose memory stays valid until the next call.
type frameSource interface {
	format() ptypes.VideoFormat
	frame(n int64, captured time.Time) (*ptypes.RawFrame, error)
	close()
}

type fakeVideo struct {
	set   *CaptureSet
	id    string
	src   frameSource
	clock ptypes.CaptureClock

	mu      sync.Mutex
	started bool
	closed  bool
	err     error
	stop    chan struct{}
	done    chan struct{}
}

func (s *CaptureSet) newVideo(id string, src frameSource) *fakeVideo {
	v := &fakeVideo{set: s, id: id, src: src, clock: s.clock, stop: make(chan struct{}), done: make(chan struct{})}
	s.track(id, v)
	return v
}

func (v *fakeVideo) Format() ptypes.VideoFormat { return v.src.format() }
func (v *fakeVideo) Done() <-chan struct{}      { return v.done }

func (v *fakeVideo) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

func (v *fakeVideo) Start(deliver func(*ptypes.RawFrame)) error {
	if deliver == nil {
		return ptypes.ErrCaptureFormat
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return v.errLocked()
	}
	if v.started {
		return ptypes.ErrCaptureStarted
	}
	v.started = true
	go v.run(deliver)
	return nil
}

func (v *fakeVideo) errLocked() error {
	if v.err != nil {
		return v.err
	}
	return ptypes.ErrCaptureClosed
}

// end stops the capture with err (first caller wins).
func (v *fakeVideo) end(err error) {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	v.closed = true
	v.err = err
	started := v.started
	close(v.stop)
	v.mu.Unlock()
	v.set.untrack(v.id, v)
	if !started {
		v.src.close()
		close(v.done)
	}
}

func (v *fakeVideo) lose(err error) { v.end(err) }

func (v *fakeVideo) Close() error {
	v.end(ptypes.ErrCaptureClosed)
	return nil
}

func (v *fakeVideo) run(deliver func(*ptypes.RawFrame)) {
	defer close(v.done)
	defer v.src.close()
	fps := v.src.format().FPS
	if fps <= 0 {
		fps = 30
	}
	virtual := isVirtual(v.clock)
	start := v.clock.Now()
	at := func(n int64) time.Time { return start.Add(time.Duration(float64(n) * float64(time.Second) / fps)) }
	for n := int64(0); ; n++ {
		if !v.clock.SleepUntil(at(n), v.stop) {
			return
		}
		if !virtual {
			// Behind by more than a frame: skip to the newest due frame.
			if late := int64(v.clock.Now().Sub(start).Seconds() * fps); late > n {
				n = late
			}
		}
		f, err := v.src.frame(n, at(n))
		if err != nil {
			v.end(err)
			return
		}
		v.mu.Lock()
		closed := v.closed
		v.mu.Unlock()
		if closed {
			return
		}
		deliver(f)
	}
}

// patternSource generates colour bars, a bouncing box and the marker.
type patternSource struct {
	f      ptypes.VideoFormat
	marker bool
	frameY []byte
	frameU []byte
	frameV []byte
	barY   []byte // two periods of the bar row, so any offset is a slice
	barU   []byte
	barV   []byte
	raw    ptypes.RawFrame
}

// 75% colour bars (BT.601 studio range): white, yellow, cyan, green,
// magenta, red, blue, black.
var barYUV = [8][3]byte{{180, 128, 128}, {162, 44, 142}, {131, 156, 44}, {112, 72, 58},
	{84, 184, 198}, {65, 100, 212}, {35, 212, 114}, {16, 128, 128}}

func newPatternSource(w, h int, fps float64, marker bool) *patternSource {
	w &^= 1 // even sizes keep the chroma planes exact
	h &^= 1
	p := &patternSource{f: ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: ptypes.PixI420}, marker: marker}
	cw, ch := w/2, h/2
	p.frameY = make([]byte, w*h)
	p.frameU = make([]byte, cw*ch)
	p.frameV = make([]byte, cw*ch)
	p.barY = make([]byte, 2*w)
	p.barU = make([]byte, 2*cw)
	p.barV = make([]byte, 2*cw)
	for x := 0; x < 2*w; x++ {
		b := barYUV[(x%w)*8/w]
		p.barY[x] = b[0]
		if x%2 == 0 {
			p.barU[x/2], p.barV[x/2] = b[1], b[2]
		}
	}
	p.raw = ptypes.RawFrame{Format: p.f, Planes: [3][]byte{p.frameY, p.frameU, p.frameV}, Strides: [3]int{w, cw, cw}}
	return p
}

func (p *patternSource) format() ptypes.VideoFormat { return p.f }
func (p *patternSource) close()                     {}

func (p *patternSource) frame(n int64, captured time.Time) (*ptypes.RawFrame, error) {
	w, h := p.f.Width, p.f.Height
	cw, ch := w/2, h/2
	off := int((n * 4) % int64(w))
	off &^= 1
	for y := 0; y < h; y++ {
		copy(p.frameY[y*w:(y+1)*w], p.barY[off:off+w])
	}
	for y := 0; y < ch; y++ {
		copy(p.frameU[y*cw:(y+1)*cw], p.barU[off/2:off/2+cw])
		copy(p.frameV[y*cw:(y+1)*cw], p.barV[off/2:off/2+cw])
	}
	// Bouncing box, side h/6, in the lower part (clear of the marker).
	side := max(h/6, 2) &^ 1
	travelX, travelY := w-side, h/2-side
	bx := triangle(n*6, travelX) &^ 1
	by := h/2 + triangle(n*3, travelY)&^1
	for y := by; y < by+side && y < h; y++ {
		row := p.frameY[y*w:]
		for x := bx; x < bx+side; x++ {
			row[x] = 235
		}
	}
	for y := by / 2; y < (by+side)/2 && y < ch; y++ {
		for x := bx / 2; x < (bx+side)/2; x++ {
			p.frameU[y*cw+x], p.frameV[y*cw+x] = 128, 128
		}
	}
	if p.marker {
		DrawMarker(p.frameY, w, w, h, uint16(n), uint32(captured.UnixMilli()))
		drawMarkerChroma(p.frameU, p.frameV, cw, w, h)
	}
	p.raw.Captured = captured
	return &p.raw, nil
}

// triangle returns a triangle wave of t with amplitude [0, span].
func triangle(t int64, span int) int {
	if span <= 0 {
		return 0
	}
	m := int(t % int64(2*span))
	if m > span {
		m = 2*span - m
	}
	return m
}

// ---------------------------------------------------------------- marker

// The marker is three rows of 19 square cells at the top-left of the
// frame; a cell is width/40 pixels wide (proportional, so it survives
// scaling by the receiver). Row 0 carries the frame counter, rows 1 and 2
// the low and high 16 bits of the capture time in Unix milliseconds. In
// each row, cells 0-15 are the bits (most significant first), cell 16 is
// even parity over them, cell 17 is always white and cell 18 always black
// (sync). White is luma 235, black luma 16.
const (
	markerCols  = 19
	markerRows  = 3
	markerScale = 40 // cells across the frame width
)

func markerBits(counter uint16, ts uint32) [markerRows][markerCols]bool {
	var cells [markerRows][markerCols]bool
	vals := [markerRows]uint16{counter, uint16(ts), uint16(ts >> 16)}
	for r, v := range vals {
		par := false
		for i := 0; i < 16; i++ {
			b := v&(1<<(15-i)) != 0
			cells[r][i] = b
			par = par != b
		}
		cells[r][16] = par
		cells[r][17] = true
		cells[r][18] = false
	}
	return cells
}

func cellRect(r, c, w int) (x0, y0, x1, y1 int) {
	x0, x1 = c*w/markerScale, (c+1)*w/markerScale
	y0, y1 = r*w/markerScale, (r+1)*w/markerScale
	return
}

// DrawMarker draws the frame counter and timestamp code into a luma (or
// any 8-bit gray) plane of width w, height h. Frames narrower than 40
// pixels or too short for the code are left unchanged.
func DrawMarker(y []byte, stride, w, h int, counter uint16, ts uint32) {
	if w < markerScale || markerRows*w/markerScale > h || stride < w || len(y) < stride*(h-1)+w {
		return
	}
	cells := markerBits(counter, ts)
	for r := 0; r < markerRows; r++ {
		for c := 0; c < markerCols; c++ {
			v := byte(16)
			if cells[r][c] {
				v = 235
			}
			x0, y0, x1, y1 := cellRect(r, c, w)
			for yy := y0; yy < y1; yy++ {
				row := y[yy*stride:]
				for xx := x0; xx < x1; xx++ {
					row[xx] = v
				}
			}
		}
	}
}

// drawMarkerChroma makes the marker area neutral in 4:2:0 chroma planes.
func drawMarkerChroma(u, v []byte, cstride, w, h int) {
	if w < markerScale || markerRows*w/markerScale > h {
		return
	}
	_, _, x1, y1 := cellRect(markerRows-1, markerCols-1, w)
	for yy := 0; yy < (y1+1)/2 && yy < (h+1)/2; yy++ {
		for xx := 0; xx < (x1+1)/2 && xx < cstride; xx++ {
			u[yy*cstride+xx], v[yy*cstride+xx] = 128, 128
		}
	}
}

// ReadMarker decodes the code DrawMarker drew from a luma plane (after
// scaling or lossy coding: cells are sampled in their central half and
// thresholded at mid-gray). ok is false when the sync cells or a parity
// check fail.
func ReadMarker(y []byte, stride, w, h int) (counter uint16, ts uint32, ok bool) {
	return readMarker(w, h, func(x, yy int) int {
		if yy*stride+x >= len(y) {
			return 0
		}
		return int(y[yy*stride+x])
	}, stride >= w && len(y) >= stride*(h-1)+w)
}

// ReadMarkerBGRA decodes the code from a 32-bit B, G, R, X image (the
// green channel stands in for luma).
func ReadMarkerBGRA(pix []byte, stride, w, h int) (counter uint16, ts uint32, ok bool) {
	return readMarker(w, h, func(x, yy int) int {
		i := yy*stride + 4*x + 1
		if i >= len(pix) {
			return 0
		}
		return int(pix[i])
	}, stride >= 4*w && len(pix) >= stride*(h-1)+4*w)
}

func readMarker(w, h int, at func(x, y int) int, valid bool) (uint16, uint32, bool) {
	if !valid || w < markerScale || markerRows*w/markerScale > h {
		return 0, 0, false
	}
	var vals [markerRows]uint16
	for r := 0; r < markerRows; r++ {
		var bits [markerCols]bool
		for c := 0; c < markerCols; c++ {
			x0, y0, x1, y1 := cellRect(r, c, w)
			qx, qy := (x1-x0)/4, (y1-y0)/4
			sum, n := 0, 0
			for yy := y0 + qy; yy < y1-qy || yy == y0+qy; yy++ {
				for xx := x0 + qx; xx < x1-qx || xx == x0+qx; xx++ {
					sum += at(xx, yy)
					n++
				}
			}
			bits[c] = sum > 125*n
		}
		if !bits[17] || bits[18] {
			return 0, 0, false
		}
		par := false
		var v uint16
		for i := 0; i < 16; i++ {
			if bits[i] {
				v |= 1 << (15 - i)
				par = !par
			}
		}
		if par != bits[16] {
			return 0, 0, false
		}
		vals[r] = v
	}
	return vals[0], uint32(vals[1]) | uint32(vals[2])<<16, true
}

// ---------------------------------------------------------------- y4m

type y4mHeader struct {
	w, h int
	fps  float64
}

// parseY4MHeader parses the stream header line (without the newline).
// Only 4:2:0 8-bit chroma (C420, C420jpeg, C420mpeg2, C420paldv, or no C
// tag) is accepted.
func parseY4MHeader(line []byte) (y4mHeader, error) {
	bad := errors.New("headless: bad y4m header")
	fields := bytes.Fields(line)
	if len(fields) == 0 || string(fields[0]) != "YUV4MPEG2" {
		return y4mHeader{}, bad
	}
	h := y4mHeader{fps: 30}
	for _, f := range fields[1:] {
		if len(f) < 2 {
			continue
		}
		val := string(f[1:])
		switch f[0] {
		case 'W', 'H':
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 || n > ptypes.MaxVideoDimension {
				return y4mHeader{}, bad
			}
			if f[0] == 'W' {
				h.w = n
			} else {
				h.h = n
			}
		case 'F':
			num, den, ok := bytes.Cut(f[1:], []byte{':'})
			if !ok {
				return y4mHeader{}, bad
			}
			a, err1 := strconv.Atoi(string(num))
			b, err2 := strconv.Atoi(string(den))
			if err1 != nil || err2 != nil || a <= 0 || b <= 0 {
				return y4mHeader{}, bad
			}
			fps := float64(a) / float64(b)
			if fps < 0.1 || fps > ptypes.MaxVideoFPS {
				return y4mHeader{}, bad
			}
			h.fps = fps
		case 'C':
			switch val {
			case "420", "420jpeg", "420mpeg2", "420paldv":
			default:
				return y4mHeader{}, errors.New("headless: y4m chroma " + strconv.Quote(val) + " unsupported (4:2:0 8-bit only)")
			}
		}
	}
	if h.w == 0 || h.h == 0 {
		return y4mHeader{}, bad
	}
	return h, nil
}

// readLine reads one '\n'-terminated line of at most maxY4MHeader bytes.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			if err == io.EOF && len(line) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if b == '\n' {
			return line, nil
		}
		if len(line) >= maxY4MHeader {
			return nil, errors.New("headless: y4m header line too long")
		}
		line = append(line, b)
	}
}

func readY4MHeader(r *bufio.Reader) (y4mHeader, int64, error) {
	line, err := readLine(r)
	if err != nil {
		return y4mHeader{}, 0, err
	}
	h, err := parseY4MHeader(line)
	return h, int64(len(line) + 1), err
}

// y4mSource plays the frames of a .y4m file, looping at the end.
type y4mSource struct {
	f      *os.File
	r      *bufio.Reader
	h      y4mHeader
	data   int64 // offset of the first FRAME
	buf    []byte
	raw    ptypes.RawFrame
	frames int64 // frames read since the last rewind
}

func newY4MSource(f *os.File) (*y4mSource, error) {
	r := bufio.NewReaderSize(f, 1<<16)
	h, off, err := readY4MHeader(r)
	if err != nil {
		return nil, err
	}
	cw, ch := (h.w+1)/2, (h.h+1)/2
	size := h.w*h.h + 2*cw*ch
	s := &y4mSource{f: f, r: r, h: h, data: off, buf: make([]byte, size)}
	s.raw = ptypes.RawFrame{
		Format:  s.format(),
		Planes:  [3][]byte{s.buf[:h.w*h.h], s.buf[h.w*h.h : h.w*h.h+cw*ch], s.buf[h.w*h.h+cw*ch:]},
		Strides: [3]int{h.w, cw, cw},
	}
	return s, nil
}

func (s *y4mSource) format() ptypes.VideoFormat {
	return ptypes.VideoFormat{Width: s.h.w, Height: s.h.h, FPS: s.h.fps, Pix: ptypes.PixI420}
}

func (s *y4mSource) close() { s.f.Close() }

// readFrame reads the next FRAME into buf.
func readY4MFrame(r *bufio.Reader, buf []byte) error {
	line, err := readLine(r)
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(line, []byte("FRAME")) {
		return errors.New("headless: bad y4m frame header")
	}
	_, err = io.ReadFull(r, buf)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

func (s *y4mSource) frame(n int64, captured time.Time) (*ptypes.RawFrame, error) {
	err := readY4MFrame(s.r, s.buf)
	if err == io.EOF && s.frames > 0 {
		if _, err = s.f.Seek(s.data, io.SeekStart); err != nil {
			return nil, ptypes.ErrDeviceLost
		}
		s.r.Reset(s.f)
		s.frames = 0
		err = readY4MFrame(s.r, s.buf)
	}
	if err != nil {
		return nil, ptypes.ErrDeviceLost
	}
	s.frames++
	s.raw.Captured = captured
	return &s.raw, nil
}

// ---------------------------------------------------------------- audio

type wavData struct {
	rate, channels int
	pcm            []float32 // interleaved
}

// parseWAV reads a RIFF WAVE file: PCM 8/16/24/32-bit integer or 32/64-bit
// float, plain or WAVE_FORMAT_EXTENSIBLE, 1 to 8 channels.
func parseWAV(r io.Reader) (*wavData, error) {
	bad := func(s string) error { return errors.New("headless: wav: " + s) }
	var hdr [12]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, bad("short header")
	}
	if string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return nil, bad("not RIFF/WAVE")
	}
	var (
		haveFmt          bool
		format, channels int
		rate, bits       int
	)
	for i := 0; i < maxWAVChunks; i++ {
		var ch [8]byte
		if _, err := io.ReadFull(r, ch[:]); err != nil {
			return nil, bad("no data chunk")
		}
		size := int64(binary.LittleEndian.Uint32(ch[4:8]))
		switch string(ch[0:4]) {
		case "fmt ":
			if size < 16 || size > 1024 {
				return nil, bad("bad fmt chunk")
			}
			b := make([]byte, size+size&1)
			if _, err := io.ReadFull(r, b); err != nil {
				return nil, bad("short fmt chunk")
			}
			format = int(binary.LittleEndian.Uint16(b[0:2]))
			channels = int(binary.LittleEndian.Uint16(b[2:4]))
			rate = int(binary.LittleEndian.Uint32(b[4:8]))
			bits = int(binary.LittleEndian.Uint16(b[14:16]))
			if format == 0xFFFE {
				if size < 40 {
					return nil, bad("short extensible fmt")
				}
				format = int(binary.LittleEndian.Uint16(b[24:26])) // sub-format GUID's first two bytes
			}
			haveFmt = true
		case "data":
			if !haveFmt {
				return nil, bad("data before fmt")
			}
			if channels < 1 || channels > ptypes.AudioMaxChannels || rate < ptypes.AudioMinRate || rate > ptypes.AudioMaxRate {
				return nil, bad("unsupported channels or rate")
			}
			var bps int
			switch {
			case format == 1 && (bits == 8 || bits == 16 || bits == 24 || bits == 32):
				bps = bits / 8
			case format == 3 && (bits == 32 || bits == 64):
				bps = bits / 8
			default:
				return nil, bad("unsupported sample format")
			}
			if size > maxWAVData {
				size = maxWAVData
			}
			frame := int64(bps * channels)
			size -= size % frame
			raw, _ := io.ReadAll(io.LimitReader(r, size)) // grows with the data actually present
			raw = raw[:int64(len(raw))-int64(len(raw))%frame]
			if len(raw) == 0 {
				return nil, bad("empty data")
			}
			pcm := make([]float32, len(raw)/bps)
			for i := range pcm {
				b := raw[i*bps:]
				switch {
				case format == 3 && bps == 4:
					pcm[i] = math.Float32frombits(binary.LittleEndian.Uint32(b))
				case format == 3:
					pcm[i] = float32(math.Float64frombits(binary.LittleEndian.Uint64(b)))
				case bps == 1:
					pcm[i] = (float32(b[0]) - 128) / 128
				case bps == 2:
					pcm[i] = float32(int16(binary.LittleEndian.Uint16(b))) / 32768
				case bps == 3:
					pcm[i] = float32(int32(uint32(b[0])<<8|uint32(b[1])<<16|uint32(b[2])<<24)) / 2147483648
				default:
					pcm[i] = float32(int32(binary.LittleEndian.Uint32(b))) / 2147483648
				}
				switch v := pcm[i]; {
				case v != v: // NaN
					pcm[i] = 0
				case v > 1:
					pcm[i] = 1
				case v < -1:
					pcm[i] = -1
				}
			}
			return &wavData{rate: rate, channels: channels, pcm: pcm}, nil
		default:
			if _, err := io.CopyN(io.Discard, r, size+size&1); err != nil {
				return nil, bad("truncated chunk")
			}
		}
	}
	return nil, bad("too many chunks")
}

type fakeMic struct {
	set   *CaptureSet
	cfg   ptypes.AudioCaptureConfig
	clock ptypes.CaptureClock
	wav   *wavData
	start time.Time
	rate  float64

	readMu sync.Mutex   // one Read at a time
	pos    atomic.Int64 // next frame Read returns (written under readMu)

	mu     sync.Mutex
	closed bool
	err    error
	stop   chan struct{}
	done   chan struct{}
}

// OpenAudioInput implements CaptureBackend. Loopback captures return the
// same signal (there is no fake system output to monitor).
func (s *CaptureSet) OpenAudioInput(c ptypes.AudioCaptureConfig) (ptypes.AudioCapture, error) {
	c, err := ptypes.NormalizeAudioCaptureConfig(c)
	if err != nil {
		return nil, err
	}
	id := c.DeviceID
	if id == "" {
		id = FakeMicID
	}
	if id != FakeMicID {
		return nil, ptypes.ErrDeviceNotFound
	}
	if err := s.admit(id, ptypes.AudioInput); err != nil {
		return nil, err
	}
	m := &fakeMic{set: s, cfg: c, clock: s.clock, wav: s.wav, rate: float64(c.SampleRate),
		stop: make(chan struct{}), done: make(chan struct{})}
	m.start = s.clock.Now()
	s.track(FakeMicID, m)
	return m, nil
}

func (m *fakeMic) frameTime(k int64) time.Time {
	return m.start.Add(time.Duration(float64(k) * float64(time.Second) / m.rate))
}

// captured returns how many frames the device has produced by now.
func (m *fakeMic) captured(now time.Time) int64 {
	return int64(now.Sub(m.start).Seconds() * m.rate)
}

func (m *fakeMic) Read(p []float32) (int, error) {
	ch := m.cfg.Channels
	if len(p) == 0 || len(p)%ch != 0 {
		return 0, ptypes.ErrCaptureFormat
	}
	m.readMu.Lock()
	defer m.readMu.Unlock()
	if err := m.Err(); err != nil {
		return 0, err
	}
	frames := int64(len(p) / ch)
	// Drop what a slow reader missed beyond the buffer limit.
	limit := int64(ptypes.MaxAudioCaptureBuffer.Seconds() * m.rate)
	pos := m.pos.Load()
	if c := m.captured(m.clock.Now()); c-pos > limit {
		pos = c - limit
		m.pos.Store(pos)
	}
	if !m.clock.SleepUntil(m.frameTime(pos+frames), m.stop) {
		return 0, m.Err()
	}
	m.render(p, pos)
	m.pos.Store(pos + frames)
	return len(p), nil
}

// render writes frames starting at device frame k.
func (m *fakeMic) render(p []float32, k int64) {
	ch := m.cfg.Channels
	rate := int64(m.cfg.SampleRate)
	for i := 0; i < len(p)/ch; i++ {
		idx := k + int64(i)
		if m.wav != nil {
			m.wavFrame(p[i*ch:(i+1)*ch], idx)
			continue
		}
		var v float64
		inSec := idx % (rate * burstPeriodSec)
		t := float64(idx) / float64(rate)
		if inSec < int64(burstLen.Seconds()*float64(rate)) {
			v = 0.5 * math.Sin(2*math.Pi*1000*t)
		} else {
			v = 0.25 * math.Sin(2*math.Pi*440*t)
		}
		for c := 0; c < ch; c++ {
			p[i*ch+c] = float32(v)
		}
	}
}

// wavFrame resamples (linear) and maps channels (average down, repeat up)
// from the looped file.
func (m *fakeMic) wavFrame(out []float32, idx int64) {
	w := m.wav
	n := int64(len(w.pcm) / w.channels)
	srcPos := float64(idx) * float64(w.rate) / m.rate
	i0 := int64(srcPos)
	frac := float32(srcPos - float64(i0))
	a, b := (i0%n)*int64(w.channels), ((i0+1)%n)*int64(w.channels)
	sample := func(c int) float32 {
		return w.pcm[a+int64(c)]*(1-frac) + w.pcm[b+int64(c)]*frac
	}
	if w.channels == len(out) {
		for c := range out {
			out[c] = sample(c)
		}
		return
	}
	if len(out) < w.channels {
		// Downmix: average the source channels into each output.
		var sum float32
		for c := 0; c < w.channels; c++ {
			sum += sample(c)
		}
		for c := range out {
			out[c] = sum / float32(w.channels)
		}
		return
	}
	for c := range out {
		out[c] = sample(c % w.channels)
	}
}

func (m *fakeMic) Position() (int64, time.Time) {
	now := m.clock.Now()
	return m.captured(now), now
}

func (m *fakeMic) Latency() time.Duration {
	now := m.clock.Now()
	if d := now.Sub(m.frameTime(m.pos.Load())); d > 0 {
		return d
	}
	return 0
}

func (m *fakeMic) Processing() ptypes.AudioProcessingFlags { return ptypes.AudioProcessingFlags{} }
func (m *fakeMic) Config() ptypes.AudioCaptureConfig       { return m.cfg }
func (m *fakeMic) Done() <-chan struct{}                   { return m.done }

func (m *fakeMic) Err() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.err
}

func (m *fakeMic) end(err error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.err = err
	close(m.stop)
	close(m.done)
	m.mu.Unlock()
	m.set.untrack(FakeMicID, m)
}

func (m *fakeMic) lose(err error) { m.end(err) }

func (m *fakeMic) Close() error {
	m.end(ptypes.ErrCaptureClosed)
	return nil
}

// ---------------------------------------------------------------- screen

type fakeScreens struct{ s *CaptureSet }

func (fakeScreens) SystemPicker() bool { return false }

func (f fakeScreens) Sources() ([]ptypes.DisplaySource, error) {
	sz := f.s.o.ScreenSize
	var out []ptypes.DisplaySource
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	if !f.s.unplugged[FakeScreenID] {
		out = append(out, ptypes.DisplaySource{ID: FakeScreenID, Kind: ptypes.DisplayMonitor, Title: "Fake Screen 0",
			Bounds: image.Rect(0, 0, sz.X, sz.Y)})
	}
	if !f.s.unplugged[FakeWindowID] {
		out = append(out, ptypes.DisplaySource{ID: FakeWindowID, Kind: ptypes.DisplayWindow, Title: "Fake Window 0",
			Bounds: image.Rect(sz.X/4, sz.Y/4, sz.X/4+sz.X/2, sz.Y/4+sz.Y/2)})
	}
	return out, nil
}

func (f fakeScreens) size(id string) (image.Point, error) {
	sz := f.s.o.ScreenSize
	switch id {
	case FakeScreenID, "":
		return sz, nil
	case FakeWindowID:
		return image.Pt(max(sz.X/2, fakeMinDim)&^1, max(sz.Y/2, fakeMinDim)&^1), nil
	}
	return image.Point{}, ptypes.ErrDeviceNotFound
}

// Thumbnail renders frame 0 of the source, scaled to fit max.
func (f fakeScreens) Thumbnail(id string, maxSz image.Point) (*image.RGBA, error) {
	sz, err := f.size(id)
	if err != nil {
		return nil, err
	}
	if maxSz.X <= 0 || maxSz.Y <= 0 || maxSz.X > fakeMaxDim || maxSz.Y > fakeMaxDim {
		return nil, ptypes.ErrCaptureFormat
	}
	src := newScreenSource(sz.X, sz.Y, 1, false, id == FakeWindowID)
	raw, _ := src.frame(0, time.Time{})
	tw, th := maxSz.X, sz.Y*maxSz.X/sz.X
	if th > maxSz.Y {
		th, tw = maxSz.Y, sz.X*maxSz.Y/sz.Y
	}
	tw, th = max(tw, 1), max(th, 1)
	img := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := 0; y < th; y++ {
		sy := y * sz.Y / th
		for x := 0; x < tw; x++ {
			sx := x * sz.X / tw
			s := raw.Planes[0][sy*raw.Strides[0]+4*sx:]
			d := img.Pix[y*img.Stride+4*x:]
			d[0], d[1], d[2], d[3] = s[2], s[1], s[0], 255
		}
	}
	return img, nil
}

func (f fakeScreens) Open(id string, fps float64, cursor bool) (ptypes.VideoCapture, error) {
	if id == "" {
		id = FakeScreenID
	}
	sz, err := f.size(id)
	if err != nil {
		return nil, err
	}
	if err := f.s.admit(id, ptypes.VideoInput); err != nil {
		return nil, err
	}
	if fps <= 0 {
		fps = 30
	}
	fps = math.Min(math.Max(fps, 1), fakeMaxFPS)
	return f.s.newVideo(id, newScreenSource(sz.X, sz.Y, fps, !f.s.o.NoMarker, id == FakeWindowID)), nil
}

// screenSource renders scrolling text (BGRA): a pre-rendered page of
// lines in 8-bit gray, scrolled 2 pixels per frame and expanded to BGRA.
type screenSource struct {
	f      ptypes.VideoFormat
	marker bool
	page   []byte // gray, f.Width x pageH
	pageH  int
	gray   []byte // per-frame gray plane (for the marker)
	pix    []byte
	raw    ptypes.RawFrame
}

const (
	glyphScale = 2
	glyphW     = 6 * glyphScale // 5 columns + 1 spacing
	lineH      = 10 * glyphScale
	pageLines  = 64
)

func newScreenSource(w, h int, fps float64, marker, window bool) *screenSource {
	s := &screenSource{f: ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: ptypes.PixBGRA}, marker: marker}
	s.pageH = pageLines * lineH
	s.page = make([]byte, w*s.pageH)
	for i := range s.page {
		s.page[i] = 250
	}
	title := "FAKE SCREEN 0"
	if window {
		title = "FAKE WINDOW 0"
	}
	for l := 0; l < pageLines; l++ {
		text := title + " LINE " + pad4(l) + "  THE QUICK BROWN FOX JUMPS OVER THE LAZY DOG. 0123456789 (A/B: C-D, E.F)"
		drawText(s.page, w, s.pageH, 8, l*lineH+3*glyphScale, text)
	}
	s.gray = make([]byte, w*h)
	s.pix = make([]byte, 4*w*h)
	s.raw = ptypes.RawFrame{Format: s.f, Planes: [3][]byte{s.pix}, Strides: [3]int{4 * w}}
	return s
}

func pad4(n int) string {
	s := strconv.Itoa(n)
	for len(s) < 4 {
		s = "0" + s
	}
	return s
}

func (s *screenSource) format() ptypes.VideoFormat { return s.f }
func (s *screenSource) close()                     {}

func (s *screenSource) frame(n int64, captured time.Time) (*ptypes.RawFrame, error) {
	w, h := s.f.Width, s.f.Height
	off := int((n * 2) % int64(s.pageH))
	for y := 0; y < h; y++ {
		src := s.page[((y+off)%s.pageH)*w:]
		copy(s.gray[y*w:(y+1)*w], src[:w])
	}
	if s.marker {
		DrawMarker(s.gray, w, w, h, uint16(n), uint32(captured.UnixMilli()))
	}
	for i, g := range s.gray {
		p := s.pix[4*i : 4*i+4 : 4*i+4]
		p[0], p[1], p[2], p[3] = g, g, g, 255
	}
	s.raw.Captured = captured
	return &s.raw, nil
}

// drawText renders upper-case text in the built-in 5x7 font (lower case
// is folded; unknown characters are blank) into a gray plane.
func drawText(dst []byte, w, h, x, y int, text string) {
	for _, r := range text {
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		g, ok := font5x7[r]
		if ok {
			for row := 0; row < 7; row++ {
				bits := g[row]
				for col := 0; col < 5; col++ {
					if bits&(0x10>>col) == 0 {
						continue
					}
					for dy := 0; dy < glyphScale; dy++ {
						for dx := 0; dx < glyphScale; dx++ {
							px, py := x+col*glyphScale+dx, y+row*glyphScale+dy
							if px < w && py < h {
								dst[py*w+px] = 20
							}
						}
					}
				}
			}
		}
		x += glyphW
		if x >= w {
			return
		}
	}
}

// font5x7 is a classic 5x7 dot-matrix font: one byte per row, bit 4 is
// the leftmost column.
var font5x7 = map[rune][7]byte{
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E}, '1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1F}, '3': {0x1F, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02}, '5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x06, 0x08, 0x10, 0x1E, 0x11, 0x11, 0x0E}, '7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E}, '9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
	'A': {0x0E, 0x11, 0x11, 0x11, 0x1F, 0x11, 0x11}, 'B': {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E}, 'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F}, 'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F}, 'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E}, 'J': {0x07, 0x02, 0x02, 0x02, 0x02, 0x12, 0x0C},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11}, 'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11}, 'N': {0x11, 0x11, 0x19, 0x15, 0x13, 0x11, 0x11},
	'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E}, 'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D}, 'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'S': {0x0F, 0x10, 0x10, 0x0E, 0x01, 0x01, 0x1E}, 'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E}, 'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x15, 0x0A}, 'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x11, 0x0A, 0x04, 0x04, 0x04}, 'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
	'-': {0, 0, 0, 0x1F, 0, 0, 0}, '.': {0, 0, 0, 0, 0, 0x0C, 0x0C}, ':': {0, 0x0C, 0x0C, 0, 0x0C, 0x0C, 0},
	',': {0, 0, 0, 0, 0x0C, 0x04, 0x08}, '/': {0, 0x01, 0x02, 0x04, 0x08, 0x10, 0},
	'(': {0x02, 0x04, 0x08, 0x08, 0x08, 0x04, 0x02}, ')': {0x08, 0x04, 0x02, 0x02, 0x02, 0x04, 0x08},
}
