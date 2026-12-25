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

// Camera and microphone capture on Android (android/PROTOCOL.md, "Media
// capture"). Enumeration (REQUEST 12) and runtime permission prompts
// (REQUEST 13, called only after Ombrine's own prompt is accepted) run
// over the main shell socket; each open AudioRecord (REQUEST 14) or
// Camera2 session (REQUEST 15) streams samples or I420 frames over its
// own Unix stream socket pair. Closing the socket stops and releases
// the hardware immediately on the Java side.

// Capture stream socket messages (little-endian u32 type, u32 length, payload).
const (
	capAudioData  = 1 // shell -> browser: timestampNs i64 + interleaved float32 LE PCM
	capVideoFrame = 2 // shell -> browser: w u32, h u32, rot u32, pix u32 (1=I420), tsNs i64 + packed I420
	capVideoAck   = 3 // browser -> shell: empty payload (frame consumed; backpressure)

	capHeader          = 8
	capAudioMaxPayload = 1 << 16 // 64 KiB per audio packet
	capVideoHeader     = 24
	capVideoMaxDim     = 4096
	capVideoMaxPayload = capVideoHeader + capVideoMaxDim*capVideoMaxDim*3/2

	capPermTimeout    = 2 * time.Minute
	capDevicesTimeout = 5 * time.Second
	capAudioTimeout   = 5 * time.Second
	capVideoTimeout   = 10 * time.Second

	// Request flags for reqAudioCapture.
	capFlagVoice = 1
	// Processing bitmask returned by reqAudioCapture.
	capProcAEC = 1
	capProcNS  = 2
	capProcAGC = 4

	// Pixel format code in capVideoFrame.
	capPixI420 = 1
)

type androidCapture struct{ w *Window }

var _ ptypes.CaptureBackend = androidCapture{}

func (a androidCapture) Devices() ([]ptypes.DeviceInfo, error) {
	r, fds, err := a.w.c.request(reqCaptureDevices, 0, nil, capDevicesTimeout)
	closeFDs(fds)
	if err != nil {
		return nil, err
	}
	if err := replyErr(r); err != nil {
		return nil, err
	}
	return parseCaptureDevices(r.items), nil
}

// parseCaptureDevices decodes 6-item groups (kind, id, label, facing,
// default, formats) with strict bounds. Malformed entries are skipped.
func parseCaptureDevices(items []string) []ptypes.DeviceInfo {
	const stride = 6
	var out []ptypes.DeviceInfo
	for i := 0; i+stride <= len(items) && len(out) < ptypes.MaxCaptureDevices; i += stride {
		kindStr, id, label, facing, defStr, fmtsStr := items[i], items[i+1], items[i+2], items[i+3], items[i+4], items[i+5]
		var kind ptypes.DeviceKind
		switch kindStr {
		case "audioinput":
			kind = ptypes.AudioInput
		case "videoinput":
			kind = ptypes.VideoInput
		default:
			continue
		}
		if id == "" || len(id) > 128 {
			continue
		}
		if facing != "user" && facing != "environment" {
			facing = ""
		}
		info := ptypes.DeviceInfo{
			ID:      id,
			Kind:    kind,
			Label:   ptypes.TruncateLabel(label),
			Default: defStr == "1",
			Facing:  facing,
		}
		if kind == ptypes.VideoInput {
			info.Formats = parseVideoFormats(fmtsStr)
		} else {
			info.SampleRate, info.Channels = parseAudioNative(fmtsStr)
		}
		out = append(out, info)
	}
	return out
}

func parseVideoFormats(s string) []ptypes.VideoFormat {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	var out []ptypes.VideoFormat
	for _, p := range parts {
		if len(out) >= ptypes.MaxVideoFormats {
			break
		}
		wh, fpsStr, _ := strings.Cut(strings.TrimSpace(p), "@")
		ws, hs, ok := strings.Cut(wh, "x")
		if !ok {
			continue
		}
		w, err1 := strconv.Atoi(ws)
		h, err2 := strconv.Atoi(hs)
		if err1 != nil || err2 != nil || w <= 0 || h <= 0 || w > capVideoMaxDim || h > capVideoMaxDim {
			continue
		}
		fps := 30.0
		if fpsStr != "" {
			if f, err := strconv.ParseFloat(fpsStr, 64); err == nil && f > 0 && f <= ptypes.MaxVideoFPS {
				fps = f
			}
		}
		out = append(out, ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: ptypes.PixI420})
	}
	return out
}

func parseAudioNative(s string) (rate, ch int) {
	rs, cs, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok {
		return 0, 0
	}
	r, err1 := strconv.Atoi(rs)
	c, err2 := strconv.Atoi(cs)
	if err1 != nil || err2 != nil || r < ptypes.AudioMinRate || r > ptypes.AudioMaxRate || c < 1 || c > 2 {
		return 0, 0
	}
	return r, c
}

func (a androidCapture) WatchDevices(fn func()) (cancel func()) { return func() {} }

func (a androidCapture) ScreenCapture(ptypes.Window) (ptypes.ScreenCapturer, error) {
	return nil, ptypes.ErrNoCapture
}

func (a androidCapture) RequestOSCapturePermission(kind ptypes.DeviceKind) error {
	var which string
	switch kind {
	case ptypes.VideoInput:
		which = "camera"
	case ptypes.AudioInput:
		which = "microphone"
	default:
		return nil
	}
	r, fds, err := a.w.c.request(reqCapturePerm, 0, []string{which}, capPermTimeout)
	closeFDs(fds)
	if err != nil {
		return ptypes.ErrCaptureDenied
	}
	if r.status == replyOK {
		return nil
	}
	return ptypes.ErrCaptureDenied
}

// ---- Audio capture (AudioRecord) -------------------------------------------

func (a androidCapture) OpenAudioInput(c ptypes.AudioCaptureConfig) (ptypes.AudioCapture, error) {
	if c.Loopback {
		return nil, ptypes.ErrNoCapture
	}
	c, err := ptypes.NormalizeAudioCaptureConfig(c)
	if err != nil {
		return nil, err
	}
	if c.Channels > 2 {
		c.Channels = 2
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ptypes.ErrNoCapture, err)
	}
	var flags uint32
	if c.Voice {
		flags |= capFlagVoice
	}
	items := []string{
		clipName(c.DeviceID),
		strconv.Itoa(c.SampleRate),
		strconv.Itoa(c.Channels),
		strconv.Itoa(c.Frames),
	}
	r, rfds, err := a.w.c.request(reqAudioCapture, flags, items, capAudioTimeout, fds[1])
	syscall.Close(fds[1])
	closeFDs(rfds)
	if err != nil {
		syscall.Close(fds[0])
		return nil, err
	}
	if r.status != replyOK {
		syscall.Close(fds[0])
		return nil, mapCaptureReplyErr(r)
	}
	var proc ptypes.AudioProcessingFlags
	if len(r.items) >= 1 {
		if rate, err := strconv.Atoi(r.items[0]); err == nil && rate >= ptypes.AudioMinRate && rate <= ptypes.AudioMaxRate {
			c.SampleRate = rate
		}
	}
	if len(r.items) >= 2 {
		if pf, err := strconv.Atoi(r.items[1]); err == nil {
			proc.EchoCancelled = pf&capProcAEC != 0
			proc.NoiseSuppressed = pf&capProcNS != 0
			proc.GainControlled = pf&capProcAGC != 0
		}
	}
	f := os.NewFile(uintptr(fds[0]), "audio-capture")
	conn, err := net.FileConn(f)
	f.Close()
	if err != nil {
		return nil, err
	}
	return newAndroidAudioCapture(c, proc, conn), nil
}

func mapCaptureReplyErr(r reply) error {
	switch r.status {
	case replyCancelled:
		return ptypes.ErrCaptureDenied
	case replyNotFound:
		return ptypes.ErrDeviceNotFound
	}
	return ptypes.ErrDeviceLost
}

type androidAudioCapture struct {
	cfg  ptypes.AudioCaptureConfig
	proc ptypes.AudioProcessingFlags
	c    net.Conn
	done chan struct{}

	mu     sync.Mutex
	wake   chan struct{}
	ring   []float32 // circular buffer of interleaved samples
	rpos   int
	count  int // buffered samples
	capSmp int
	frames int64
	at     time.Time
	err    error
	closed bool
}

func newAndroidAudioCapture(cfg ptypes.AudioCaptureConfig, proc ptypes.AudioProcessingFlags, c net.Conn) *androidAudioCapture {
	maxFrames := int(ptypes.MaxAudioCaptureBuffer.Seconds() * float64(cfg.SampleRate))
	if maxFrames < cfg.Frames*4 {
		maxFrames = cfg.Frames * 4
	}
	capSmp := maxFrames * cfg.Channels
	ac := &androidAudioCapture{
		cfg:    cfg,
		proc:   proc,
		c:      c,
		done:   make(chan struct{}),
		wake:   make(chan struct{}),
		ring:   make([]float32, capSmp),
		capSmp: capSmp,
		at:     time.Now(),
	}
	go ac.readLoop()
	return ac
}

func (a *androidAudioCapture) signalLocked() {
	close(a.wake)
	a.wake = make(chan struct{})
}

func (a *androidAudioCapture) fail(err error) {
	a.mu.Lock()
	if a.err == nil {
		if a.closed {
			err = ptypes.ErrCaptureClosed
		}
		a.err = err
		close(a.done)
		a.signalLocked()
	}
	a.mu.Unlock()
	a.c.Close()
}

func (a *androidAudioCapture) readLoop() {
	var hdr [capHeader]byte
	buf := make([]byte, capAudioMaxPayload)
	ch := a.cfg.Channels
	for {
		if _, err := io.ReadFull(a.c, hdr[:]); err != nil {
			a.fail(ptypes.ErrDeviceLost)
			return
		}
		typ := binary.LittleEndian.Uint32(hdr[0:4])
		n := binary.LittleEndian.Uint32(hdr[4:8])
		if typ != capAudioData || n < 8 || n > capAudioMaxPayload {
			a.fail(ptypes.ErrDeviceLost)
			return
		}
		if _, err := io.ReadFull(a.c, buf[:n]); err != nil {
			a.fail(ptypes.ErrDeviceLost)
			return
		}
		payload := buf[8:n]
		if len(payload)%(4*ch) != 0 || len(payload) == 0 {
			a.fail(ptypes.ErrDeviceLost)
			return
		}
		nsmp := len(payload) / 4
		a.mu.Lock()
		if a.err != nil {
			a.mu.Unlock()
			return
		}
		// Drop oldest whole frames when the reader falls behind.
		if nsmp >= a.capSmp {
			// Keep only the newest capSmp samples.
			skip := (nsmp - a.capSmp)
			skip -= skip % ch
			payload = payload[skip*4:]
			nsmp = len(payload) / 4
			a.rpos, a.count = 0, 0
		} else if over := a.count + nsmp - a.capSmp; over > 0 {
			drop := over
			if rem := drop % ch; rem != 0 {
				drop += ch - rem
			}
			if drop > a.count {
				drop = a.count
			}
			a.rpos = (a.rpos + drop) % a.capSmp
			a.count -= drop
		}
		wpos := (a.rpos + a.count) % a.capSmp
		for i := 0; i < nsmp; i++ {
			v := math.Float32frombits(binary.LittleEndian.Uint32(payload[i*4:]))
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				v = 0
			} else if v > 1 {
				v = 1
			} else if v < -1 {
				v = -1
			}
			a.ring[wpos] = v
			wpos++
			if wpos == a.capSmp {
				wpos = 0
			}
		}
		a.count += nsmp
		a.frames += int64(nsmp / ch)
		a.at = time.Now()
		a.signalLocked()
		a.mu.Unlock()
	}
}

func (a *androidAudioCapture) Read(p []float32) (int, error) {
	ch := a.cfg.Channels
	if len(p) == 0 || len(p)%ch != 0 {
		return 0, ptypes.ErrCaptureFormat
	}
	filled := 0
	a.mu.Lock()
	defer a.mu.Unlock()
	for filled < len(p) {
		if a.count > 0 {
			take := min(len(p)-filled, a.count)
			first := min(take, a.capSmp-a.rpos)
			copy(p[filled:filled+first], a.ring[a.rpos:a.rpos+first])
			if take > first {
				copy(p[filled+first:filled+take], a.ring[:take-first])
			}
			a.rpos = (a.rpos + take) % a.capSmp
			a.count -= take
			filled += take
			continue
		}
		if a.err != nil {
			return filled, a.err
		}
		wake := a.wake
		a.mu.Unlock()
		<-wake
		a.mu.Lock()
	}
	return filled, nil
}

func (a *androidAudioCapture) Position() (int64, time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.frames, a.at
}

func (a *androidAudioCapture) Latency() time.Duration {
	a.mu.Lock()
	buffered := a.count / a.cfg.Channels
	a.mu.Unlock()
	return time.Duration(float64(buffered)/float64(a.cfg.SampleRate)*float64(time.Second)) + 20*time.Millisecond
}

func (a *androidAudioCapture) Processing() ptypes.AudioProcessingFlags { return a.proc }
func (a *androidAudioCapture) Config() ptypes.AudioCaptureConfig       { return a.cfg }
func (a *androidAudioCapture) Done() <-chan struct{}                   { return a.done }

func (a *androidAudioCapture) Err() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}

func (a *androidAudioCapture) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	if a.err == nil {
		a.err = ptypes.ErrCaptureClosed
		close(a.done)
		a.signalLocked()
	}
	a.mu.Unlock()
	return a.c.Close()
}

var _ ptypes.AudioCapture = (*androidAudioCapture)(nil)

// ---- Video capture (Camera2) -----------------------------------------------

func (a androidCapture) OpenCamera(deviceID string, want ptypes.VideoFormat) (ptypes.VideoCapture, error) {
	if want == (ptypes.VideoFormat{}) {
		want = ptypes.DefaultVideoFormat
	}
	w, h := want.Width, want.Height
	if w <= 0 {
		w = ptypes.DefaultVideoFormat.Width
	}
	if h <= 0 {
		h = ptypes.DefaultVideoFormat.Height
	}
	if w > capVideoMaxDim {
		w = capVideoMaxDim
	}
	if h > capVideoMaxDim {
		h = capVideoMaxDim
	}
	fps := int(math.Round(want.FPS))
	if fps <= 0 {
		fps = 30
	}
	if fps > 60 {
		fps = 60
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ptypes.ErrNoCapture, err)
	}
	items := []string{clipName(deviceID), strconv.Itoa(w), strconv.Itoa(h), strconv.Itoa(fps)}
	r, rfds, err := a.w.c.request(reqVideoCapture, 0, items, capVideoTimeout, fds[1])
	syscall.Close(fds[1])
	closeFDs(rfds)
	if err != nil {
		syscall.Close(fds[0])
		return nil, err
	}
	if r.status != replyOK {
		syscall.Close(fds[0])
		return nil, mapCaptureReplyErr(r)
	}
	got := ptypes.VideoFormat{Width: w, Height: h, FPS: float64(fps), Pix: ptypes.PixI420}
	if len(r.items) >= 3 {
		if aw, err := strconv.Atoi(r.items[0]); err == nil && aw > 0 && aw <= capVideoMaxDim {
			got.Width = aw
		}
		if ah, err := strconv.Atoi(r.items[1]); err == nil && ah > 0 && ah <= capVideoMaxDim {
			got.Height = ah
		}
		if af, err := strconv.ParseFloat(r.items[2], 64); err == nil && af > 0 && af <= ptypes.MaxVideoFPS {
			got.FPS = af
		}
	}
	f := os.NewFile(uintptr(fds[0]), "video-capture")
	conn, err := net.FileConn(f)
	f.Close()
	if err != nil {
		return nil, err
	}
	return &androidVideoCapture{
		fmt:  got,
		c:    conn,
		done: make(chan struct{}),
	}, nil
}

type androidVideoCapture struct {
	fmt  ptypes.VideoFormat
	c    net.Conn
	done chan struct{}

	mu      sync.Mutex
	started bool
	closed  bool
	err     error
}

func (v *androidVideoCapture) Format() ptypes.VideoFormat { return v.fmt }
func (v *androidVideoCapture) Done() <-chan struct{}      { return v.done }

func (v *androidVideoCapture) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

func (v *androidVideoCapture) finish(err error) {
	v.mu.Lock()
	if v.err == nil {
		if v.closed {
			err = ptypes.ErrCaptureClosed
		}
		v.err = err
		close(v.done)
	}
	v.mu.Unlock()
	v.c.Close()
}

func (v *androidVideoCapture) Start(deliver func(*ptypes.RawFrame)) error {
	if deliver == nil {
		return errors.New("android: nil deliver callback")
	}
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return ptypes.ErrCaptureClosed
	}
	if v.started {
		v.mu.Unlock()
		return ptypes.ErrCaptureStarted
	}
	v.started = true
	v.mu.Unlock()
	go v.readLoop(deliver)
	return nil
}

func (v *androidVideoCapture) readLoop(deliver func(*ptypes.RawFrame)) {
	var hdr [capHeader]byte
	var ack [capHeader]byte
	binary.LittleEndian.PutUint32(ack[0:4], capVideoAck)
	binary.LittleEndian.PutUint32(ack[4:8], 0)
	var payload []byte
	for {
		if _, err := io.ReadFull(v.c, hdr[:]); err != nil {
			v.finish(ptypes.ErrDeviceLost)
			return
		}
		typ := binary.LittleEndian.Uint32(hdr[0:4])
		n := binary.LittleEndian.Uint32(hdr[4:8])
		if typ != capVideoFrame || n < capVideoHeader || n > capVideoMaxPayload {
			v.finish(ptypes.ErrDeviceLost)
			return
		}
		if cap(payload) < int(n) {
			payload = make([]byte, n)
		} else {
			payload = payload[:n]
		}
		if _, err := io.ReadFull(v.c, payload); err != nil {
			v.finish(ptypes.ErrDeviceLost)
			return
		}
		rf, ok := parseVideoFrame(payload, v.fmt.FPS)
		if !ok {
			v.finish(ptypes.ErrCaptureFormat)
			return
		}
		v.mu.Lock()
		closed := v.closed
		v.mu.Unlock()
		if closed {
			v.finish(ptypes.ErrCaptureClosed)
			return
		}
		deliver(&rf)
		// Send ACK for backpressure; ignore error if already closing.
		_ = v.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := v.c.Write(ack[:]); err != nil {
			v.finish(ptypes.ErrDeviceLost)
			return
		}
	}
}

func parseVideoFrame(p []byte, fps float64) (ptypes.RawFrame, bool) {
	if len(p) < capVideoHeader {
		return ptypes.RawFrame{}, false
	}
	w := int(binary.LittleEndian.Uint32(p[0:4]))
	h := int(binary.LittleEndian.Uint32(p[4:8]))
	rot := int(binary.LittleEndian.Uint32(p[8:12]))
	pix := binary.LittleEndian.Uint32(p[12:16])
	if w <= 0 || h <= 0 || w > capVideoMaxDim || h > capVideoMaxDim || pix != capPixI420 {
		return ptypes.RawFrame{}, false
	}
	if rot != 0 && rot != 90 && rot != 180 && rot != 270 {
		return ptypes.RawFrame{}, false
	}
	cw, ch := (w+1)/2, (h+1)/2
	yLen := w * h
	uvLen := cw * ch
	if len(p) != capVideoHeader+yLen+2*uvLen {
		return ptypes.RawFrame{}, false
	}
	data := p[capVideoHeader:]
	rf := ptypes.RawFrame{
		Format: ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: ptypes.PixI420},
		Planes: [3][]byte{
			data[:yLen],
			data[yLen : yLen+uvLen],
			data[yLen+uvLen : yLen+2*uvLen],
		},
		Strides:  [3]int{w, cw, cw},
		Captured: time.Now(),
		Rotation: rot,
	}
	if rf.Validate() != nil {
		return ptypes.RawFrame{}, false
	}
	return rf, true
}

func (v *androidVideoCapture) Close() error {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return nil
	}
	v.closed = true
	started := v.started
	if !started && v.err == nil {
		v.err = ptypes.ErrCaptureClosed
		close(v.done)
	}
	v.mu.Unlock()
	return v.c.Close()
}

var _ ptypes.VideoCapture = (*androidVideoCapture)(nil)
