package v4l2

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/mjpeg"
	"browser/platform/internal/ptypes"
)

var hostLayout = func() *layout {
	if l := layoutFor(runtime.GOARCH); l != nil {
		return l
	}
	return layoutFor("amd64")
}()

func yuyvCam(l *layout) *fakeCam {
	return newFakeCam(l,
		fakeFmt{fcc: fccYUYV, sizes: [][2]uint32{{640, 480}, {1280, 720}}, rates: []uint32{30, 15}},
		fakeFmt{fcc: fccMJPEG, sizes: [][2]uint32{{640, 480}, {1280, 720}, {1920, 1080}}, rates: []uint32{30}},
	)
}

func vf(w, h int, fps float64, p ptypes.PixelFormat) ptypes.VideoFormat {
	return ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: p}
}

func waitDone(t *testing.T, vc ptypes.VideoCapture) {
	t.Helper()
	select {
	case <-vc.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("capture did not end")
	}
}

type got struct {
	f      ptypes.VideoFormat
	planes [3][]byte
	at     time.Time
}

func collector(ch chan got) func(*ptypes.RawFrame) {
	return func(f *ptypes.RawFrame) {
		g := got{f: f.Format, at: f.Captured}
		for i := range f.Planes {
			g.planes[i] = append([]byte(nil), f.Planes[i]...)
		}
		ch <- g
	}
}

func recv(t *testing.T, ch chan got) got {
	t.Helper()
	select {
	case g := <-ch:
		return g
	case <-time.After(10 * time.Second):
		t.Fatal("no frame")
	}
	return got{}
}

func yuyvFrame(w, h int, seed byte) []byte {
	b := make([]byte, w*h*2)
	for i := range b {
		b[i] = byte(i*7) + seed
	}
	return b
}

func TestDevices(t *testing.T) {
	l := hostLayout
	cam := yuyvCam(l)
	meta := newFakeCam(l, fakeFmt{fcc: fccYUYV, sizes: [][2]uint32{{640, 480}}})
	meta.caps = capMetaCapture | capStreaming
	denied := yuyvCam(l)
	denied.openErr = syscall.EACCES
	cam2 := newFakeCam(l, fakeFmt{fcc: fourcc("H264"), sizes: [][2]uint32{{640, 480}}},
		fakeFmt{fcc: fccNV12, step: &frmSize{Type: frmsizeStepwise, MinW: 160, MaxW: 1280, StepW: 16, MinH: 120, MaxH: 720, StepH: 8}})
	cam2.card = "IR\x01 Camera\x7f"
	e := fakeEnv(l, cam, meta, denied, cam2)
	devs, err := e.devices()
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 2 {
		t.Fatalf("devices = %+v", devs)
	}
	d := devs[0]
	if d.ID != "v4l2:/dev/video0" || d.Kind != ptypes.VideoInput || d.Label != "Fake UVC Camera" || !d.Default ||
		d.GroupID != "/devices/usb1/1-1" {
		t.Errorf("device 0 = %+v", d)
	}
	want := []ptypes.VideoFormat{
		vf(640, 480, 30, ptypes.PixYUY2), vf(640, 480, 15, ptypes.PixYUY2),
		vf(1280, 720, 30, ptypes.PixYUY2), vf(1280, 720, 15, ptypes.PixYUY2),
		vf(640, 480, 30, ptypes.PixMJPEG), vf(1280, 720, 30, ptypes.PixMJPEG), vf(1920, 1080, 30, ptypes.PixMJPEG),
	}
	if len(d.Formats) != len(want) {
		t.Fatalf("formats = %v", d.Formats)
	}
	for i := range want {
		if d.Formats[i] != want[i] {
			t.Errorf("format %d = %v, want %v", i, d.Formats[i], want[i])
		}
	}
	d2 := devs[1]
	if d2.Default || d2.Label != "IR Camera" {
		t.Errorf("device 1 = %+v", d2)
	}
	if len(d2.Formats) == 0 {
		t.Fatal("stepwise: no formats")
	}
	for _, f := range d2.Formats {
		if f.Pix != ptypes.PixNV12 || f.Width < 160 || f.Width > 1280 || (f.Width-160)%16 != 0 || (f.Height-120)%8 != 0 || f.FPS != 0 {
			t.Errorf("stepwise format %v", f)
		}
	}
	if last := d2.Formats[len(d2.Formats)-1]; last.Width != 1280 || last.Height != 720 {
		t.Errorf("stepwise max = %v", last)
	}
	if cam.opens != cam.closes || cam.streamons != 0 {
		t.Errorf("enumeration: opens %d closes %d streamons %d", cam.opens, cam.closes, cam.streamons)
	}
}

func TestEnumBounded(t *testing.T) {
	c := yuyvCam(hostLayout)
	c.endless = true
	e := fakeEnv(hostLayout, c)
	devs, err := e.devices()
	if err != nil || len(devs) != 1 {
		t.Fatal(devs, err)
	}
	if n := len(devs[0].Formats); n == 0 || n > ptypes.MaxVideoFormats {
		t.Errorf("%d formats", n)
	}
	if c.ioctls > ioctlBudget+8 {
		t.Errorf("%d ioctls", c.ioctls)
	}
}

func testStreamYUYV(t *testing.T, l *layout, w, h int) {
	cam := yuyvCam(l)
	e := fakeEnv(l, cam)
	vc, err := e.openCapture("", ptypes.VideoFormat{Width: w, Height: h, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	if f := vc.Format(); f != (ptypes.VideoFormat{Width: w, Height: h, FPS: 30, Pix: ptypes.PixYUY2}) {
		t.Fatalf("format %v", f)
	}
	ch := make(chan got, 16)
	if err := vc.Start(collector(ch)); err != nil {
		t.Fatal(err)
	}
	if err := vc.Start(collector(ch)); err != ptypes.ErrCaptureStarted {
		t.Errorf("second Start: %v", err)
	}
	for i := 0; i < 6; i++ {
		data := yuyvFrame(w, h, byte(i))
		cam.push(frame(data))
		g := recv(t, ch)
		if !bytes.Equal(g.planes[0], data) {
			t.Fatalf("frame %d differs", i)
		}
		if want := time.Unix(1000, 0).Add(-10 * time.Millisecond); !g.at.Equal(want) {
			t.Errorf("captured %v, want %v", g.at, want)
		}
	}
	// Short frame dropped, error-flag frame dropped, next one delivered.
	cam.push(fakeEvent{kind: evFrame, data: yuyvFrame(w, h, 1), bytesused: w * h})
	cam.push(fakeEvent{kind: evErrorFlag, data: yuyvFrame(w, h, 2), bytesused: -1})
	cam.push(fakeEvent{kind: evFrame, data: yuyvFrame(w, h, 3), bytesused: 1 << 30})
	last := yuyvFrame(w, h, 9)
	cam.push(frame(last))
	if g := recv(t, ch); !bytes.Equal(g.planes[0], last) {
		t.Fatal("dropped frames were delivered")
	}
	vc.Close()
	waitDone(t, vc)
	if vc.Err() != ptypes.ErrCaptureClosed {
		t.Errorf("Err = %v", vc.Err())
	}
	if cam.unmaps != numBuffers || cam.opens != cam.closes {
		t.Errorf("unmaps %d opens %d closes %d", cam.unmaps, cam.opens, cam.closes)
	}
}

func TestStreamYUYV(t *testing.T) {
	for _, arch := range []string{runtime.GOARCH, "386", "arm", "arm64", "s390x", "ppc64le"} {
		l := layoutFor(arch)
		if l == nil {
			continue
		}
		for _, sz := range [][2]int{{640, 480}, {1280, 720}} {
			t.Run(fmt.Sprintf("%s/%dx%d", arch, sz[0], sz[1]), func(t *testing.T) { testStreamYUYV(t, l, sz[0], sz[1]) })
		}
	}
}

func testJPEG(t testing.TB, w, h int, seed int) []byte {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			m.Set(x, y, color.RGBA{uint8(x + seed), uint8(y), uint8(x ^ y), 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// stripDHT drops the DHT segments before the first scan, as many UVC
// cameras send their frames.
func stripDHT(b []byte) []byte {
	out := append([]byte{}, b[:2]...)
	pos := 2
	for pos+4 <= len(b) && b[pos] == 0xFF && b[pos+1] != 0xDA {
		l := int(b[pos+2])<<8 | int(b[pos+3])
		if b[pos+1] != 0xC4 {
			out = append(out, b[pos:pos+2+l]...)
		}
		pos += 2 + l
	}
	return append(out, b[pos:]...)
}

func TestStreamMJPEG(t *testing.T) {
	for _, sz := range [][2]int{{640, 480}, {1280, 720}} {
		w, h := sz[0], sz[1]
		cam := yuyvCam(hostLayout)
		e := fakeEnv(hostLayout, cam)
		vc, err := e.openCapture("v4l2:/dev/video0", ptypes.VideoFormat{Width: w, Height: h, FPS: 30, Pix: ptypes.PixMJPEG})
		if err != nil {
			t.Fatal(err)
		}
		if f := vc.Format(); f != (ptypes.VideoFormat{Width: w, Height: h, FPS: 30, Pix: ptypes.PixI420}) {
			t.Fatalf("format %v", f)
		}
		ch := make(chan got, 16)
		if err := vc.Start(collector(ch)); err != nil {
			t.Fatal(err)
		}
		j := testJPEG(t, w, h, 3)
		var want mjpeg.Frame
		if err := mjpeg.DecodeI420(j, w, h, &want); err != nil {
			t.Fatal(err)
		}
		bad := append([]byte{}, j[:len(j)/2]...)
		cam.push(frame(stripDHT(j)))
		cam.push(frame(bad))                                           // truncated: dropped
		cam.push(frame([]byte("garbage, not a jpeg at all........."))) // dropped
		cam.push(frame(stripDHT(testJPEG(t, w/2, h/2, 0))))            // wrong size: dropped
		cam.push(fakeEvent{kind: evFrame, data: j, bytesused: 3})      // short: dropped
		cam.push(frame(append(j, make([]byte, 1000)...)))              // padded after EOI: fine
		for i := 0; i < 2; i++ {
			g := recv(t, ch)
			if !bytes.Equal(g.planes[0], want.Y) || !bytes.Equal(g.planes[1], want.U) || !bytes.Equal(g.planes[2], want.V) {
				t.Fatalf("%dx%d frame %d differs", w, h, i)
			}
		}
		vc.Close()
		waitDone(t, vc)
		select {
		case <-ch:
			t.Error("a dropped frame was delivered")
		default:
		}
	}
}

func TestUnplugWhileStreaming(t *testing.T) {
	cam := yuyvCam(hostLayout)
	e := fakeEnv(hostLayout, cam)
	vc, err := e.openCapture("", ptypes.VideoFormat{Width: 640, Height: 480, Pix: ptypes.PixYUY2})
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan got, 4)
	vc.Start(collector(ch))
	cam.push(frame(yuyvFrame(640, 480, 0)))
	recv(t, ch)
	cam.push(fakeEvent{kind: evErrno, errno: syscall.ENODEV})
	waitDone(t, vc)
	if vc.Err() != ptypes.ErrDeviceLost {
		t.Errorf("Err = %v", vc.Err())
	}
	if cam.unmaps != numBuffers || cam.closes != cam.opens {
		t.Errorf("not released: unmaps %d", cam.unmaps)
	}
	vc.Close() // after loss: no-op
	if vc.Err() != ptypes.ErrDeviceLost {
		t.Errorf("Err after Close = %v", vc.Err())
	}
}

func TestStallRestart(t *testing.T) {
	cam := yuyvCam(hostLayout)
	e := fakeEnv(hostLayout, cam)
	vc, err := e.openCapture("", ptypes.VideoFormat{Width: 640, Height: 480, Pix: ptypes.PixYUY2})
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan got, 4)
	vc.Start(collector(ch))
	cam.push(fakeEvent{kind: evStall}, fakeEvent{kind: evStall}, frame(yuyvFrame(640, 480, 0)))
	recv(t, ch)
	cam.mu.Lock()
	ons, offs := cam.streamons, cam.streamoffs
	cam.mu.Unlock()
	if ons != 3 || offs != 2 {
		t.Errorf("streamon %d streamoff %d, want 3 and 2", ons, offs)
	}
	// A frame resets the count; then a dead device ends after maxRestarts.
	for i := 0; i <= e.maxRestarts; i++ {
		cam.push(fakeEvent{kind: evStall})
	}
	waitDone(t, vc)
	if vc.Err() != ptypes.ErrDeviceLost {
		t.Errorf("Err = %v", vc.Err())
	}
}

func TestCloseInsideDeliver(t *testing.T) {
	cam := yuyvCam(hostLayout)
	e := fakeEnv(hostLayout, cam)
	vc, err := e.openCapture("", ptypes.VideoFormat{Width: 640, Height: 480, Pix: ptypes.PixYUY2})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	err = vc.Start(func(f *ptypes.RawFrame) {
		cam.inDeliver.Store(true)
		defer cam.inDeliver.Store(false)
		calls++
		if err := vc.Close(); err != nil {
			t.Error(err)
		}
		// Frame memory is still mapped and valid here.
		_ = f.Planes[0][len(f.Planes[0])-1]
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		cam.push(frame(yuyvFrame(640, 480, byte(i))))
	}
	waitDone(t, vc)
	if calls != 1 {
		t.Errorf("deliver called %d times", calls)
	}
	if cam.badUnmap.Load() {
		t.Error("buffers unmapped while deliver ran")
	}
	if cam.unmaps != numBuffers {
		t.Errorf("unmaps %d", cam.unmaps)
	}
}

func TestCloseBeforeStart(t *testing.T) {
	cam := yuyvCam(hostLayout)
	e := fakeEnv(hostLayout, cam)
	vc, err := e.openCapture("", ptypes.VideoFormat{})
	if err != nil {
		t.Fatal(err)
	}
	vc.Close()
	waitDone(t, vc)
	if err := vc.Start(func(*ptypes.RawFrame) {}); err != ptypes.ErrCaptureClosed {
		t.Errorf("Start after Close: %v", err)
	}
	if cam.streamons != 0 || cam.unmaps != numBuffers || cam.closes != cam.opens {
		t.Errorf("streamons %d unmaps %d", cam.streamons, cam.unmaps)
	}
}

func TestOpenErrors(t *testing.T) {
	for _, tc := range []struct {
		errno syscall.Errno
		want  error
	}{{syscall.EBUSY, ptypes.ErrDeviceBusy}, {syscall.EACCES, ptypes.ErrCaptureDenied}, {syscall.EPERM, ptypes.ErrCaptureDenied},
		{syscall.ENODEV, ptypes.ErrDeviceNotFound}} {
		cam := yuyvCam(hostLayout)
		e := fakeEnv(hostLayout, cam)
		cam.openErr = tc.errno
		if _, err := e.openCapture("v4l2:/dev/video0", ptypes.VideoFormat{}); err != tc.want {
			t.Errorf("%v: %v, want %v", tc.errno, err, tc.want)
		}
	}
	cam := yuyvCam(hostLayout)
	e := fakeEnv(hostLayout, cam)
	if _, err := e.openCapture("v4l2:/dev/video9", ptypes.VideoFormat{}); err != ptypes.ErrDeviceNotFound {
		t.Errorf("unknown id: %v", err)
	}
	if _, err := fakeEnv(hostLayout).openCapture("", ptypes.VideoFormat{}); err != ptypes.ErrDeviceNotFound {
		t.Errorf("no camera: %v", err)
	}
	// STREAMON refused as busy.
	cam.streamonEr = syscall.EBUSY
	vc, err := e.openCapture("", ptypes.VideoFormat{})
	if err != nil {
		t.Fatal(err)
	}
	if err := vc.Start(func(*ptypes.RawFrame) {}); err != ptypes.ErrDeviceBusy {
		t.Errorf("Start: %v", err)
	}
	vc.Close()
	// Hostile buffer counts and sizes.
	cam = yuyvCam(hostLayout)
	cam.reqCount = 1000
	if _, err := fakeEnv(hostLayout, cam).openCapture("", ptypes.VideoFormat{Pix: ptypes.PixYUY2}); err != ptypes.ErrCaptureFormat {
		t.Errorf("1000 buffers: %v", err)
	}
	if cam.opens != cam.closes || cam.unmaps != 0 {
		t.Errorf("leak: opens %d closes %d", cam.opens, cam.closes)
	}
	cam = yuyvCam(hostLayout)
	cam.extra = -100
	if _, err := fakeEnv(hostLayout, cam).openCapture("", ptypes.VideoFormat{Pix: ptypes.PixYUY2}); err != ptypes.ErrCaptureFormat {
		t.Errorf("short buffers: %v", err)
	}
	if cam.opens != cam.closes || cam.unmaps != 0 {
		t.Errorf("leak: opens %d closes %d unmaps %d", cam.opens, cam.closes, cam.unmaps)
	}
}

func TestStrideAndPlanar(t *testing.T) {
	// YUYV with padded lines; YV12 delivered as I420 with swapped planes.
	cam := newFakeCam(hostLayout, fakeFmt{fcc: fccYUYV, sizes: [][2]uint32{{64, 4}}})
	cam.sfmtBPL = 160
	e := fakeEnv(hostLayout, cam)
	vc, err := e.openCapture("", ptypes.VideoFormat{})
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan got, 2)
	var strides [3]int
	vc.Start(func(f *ptypes.RawFrame) { strides = f.Strides; collector(ch)(f) })
	cam.push(frame(make([]byte, 160*4)))
	recv(t, ch)
	vc.Close()
	waitDone(t, vc)
	if strides[0] != 160 {
		t.Errorf("stride %d", strides[0])
	}

	cam = newFakeCam(hostLayout, fakeFmt{fcc: fccYV12, sizes: [][2]uint32{{8, 4}}})
	e = fakeEnv(hostLayout, cam)
	vc, err = e.openCapture("", ptypes.VideoFormat{})
	if err != nil {
		t.Fatal(err)
	}
	if vc.Format().Pix != ptypes.PixI420 {
		t.Fatalf("pix %v", vc.Format().Pix)
	}
	vc.Start(collector(ch))
	data := make([]byte, 8*4*3/2)
	for i := 32; i < 40; i++ {
		data[i] = 'V'
	}
	for i := 40; i < 48; i++ {
		data[i] = 'U'
	}
	cam.push(frame(data))
	g := recv(t, ch)
	if g.planes[1][0] != 'U' || g.planes[2][0] != 'V' || len(g.planes[0]) != 32 {
		t.Errorf("YV12 planes %q %q", g.planes[1], g.planes[2])
	}
	vc.Close()
	waitDone(t, vc)
}

func TestMapErrors(t *testing.T) {
	if mapStreamErr(syscall.EIO) != ptypes.ErrDeviceLost || mapStreamErr(syscall.ENODEV) != ptypes.ErrDeviceLost {
		t.Error("stream errors")
	}
	if !errors.Is(mapOpenErr(syscall.EINVAL), ptypes.ErrCaptureFormat) {
		t.Error("EINVAL")
	}
}

// A page that closes and immediately reopens at another format must not
// get EBUSY while the closed stream still owns the driver's buffers.
func TestReopenWhileReleasing(t *testing.T) {
	cam := yuyvCam(hostLayout)
	e := fakeEnv(hostLayout, cam)
	a, err := e.openCapture("", vf(640, 480, 30, ptypes.PixYUY2))
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	a.Start(func(*ptypes.RawFrame) { once.Do(func() { close(entered) }); <-release })
	cam.push(frame(yuyvFrame(640, 480, 0)))
	<-entered
	a.Close() // the goroutine is still inside deliver: buffers stay mapped
	type res struct {
		vc  ptypes.VideoCapture
		err error
	}
	bc := make(chan res, 1)
	go func() {
		vc, err := e.openCapture("", vf(1280, 720, 30, ptypes.PixMJPEG))
		bc <- res{vc, err}
	}()
	close(release)
	r := <-bc
	if r.err != nil {
		t.Fatalf("reopen: %v", r.err)
	}
	waitDone(t, a)
	if f := r.vc.Format(); f.Width != 1280 || f.Pix != ptypes.PixI420 {
		t.Errorf("format %v", f)
	}
	r.vc.Close()
	waitDone(t, r.vc)
	// A stream still in use is not waited for: busy at once.
	c, err := e.openCapture("", vf(640, 480, 30, ptypes.PixYUY2))
	if err != nil {
		t.Fatal(err)
	}
	c.Start(func(*ptypes.RawFrame) {})
	t0 := time.Now()
	if _, err := e.openCapture("", vf(320, 240, 30, ptypes.PixYUY2)); err != ptypes.ErrDeviceBusy {
		t.Errorf("second open while streaming: %v", err)
	}
	if d := time.Since(t0); d > releaseWait/2 {
		t.Errorf("busy open waited %v", d)
	}
	c.Close()
	waitDone(t, c)
}

func TestFormatSwitchNoLeak(t *testing.T) {
	cam := yuyvCam(hostLayout)
	e := fakeEnv(hostLayout, cam)
	g0 := runtime.NumGoroutine()
	seq := []ptypes.VideoFormat{vf(640, 480, 30, ptypes.PixMJPEG), vf(640, 480, 30, ptypes.PixYUY2),
		vf(1280, 720, 30, ptypes.PixMJPEG), vf(1280, 720, 15, ptypes.PixYUY2), vf(640, 480, 30, ptypes.PixMJPEG)}
	jpg := map[int][]byte{640: stripDHT(testJPEG(t, 640, 480, 0)), 1280: stripDHT(testJPEG(t, 1280, 720, 0))}
	sessions := 0
	for round := 0; round < 3; round++ {
		for _, want := range seq {
			vc, err := e.openCapture("", want)
			if err != nil {
				t.Fatalf("%v: %v", want, err)
			}
			sessions++
			ch := make(chan got, 2)
			vc.Start(collector(ch))
			if want.Pix == ptypes.PixMJPEG {
				cam.push(frame(jpg[want.Width]))
			} else {
				cam.push(frame(yuyvFrame(want.Width, want.Height, 1)))
			}
			if g := recv(t, ch); g.f.Width != want.Width {
				t.Fatalf("frame %v for %v", g.f, want)
			}
			vc.Close() // no wait: the next open must cope
		}
	}
	e.liveMu.Lock()
	last := e.live["/dev/video0"]
	e.liveMu.Unlock()
	waitDone(t, last)
	cam.mu.Lock()
	opens, closes, unmaps, ons, offs := cam.opens, cam.closes, cam.unmaps, cam.streamons, cam.streamoffs
	cam.mu.Unlock()
	if opens != closes || unmaps != numBuffers*sessions || ons != sessions || offs != sessions {
		t.Errorf("opens %d closes %d unmaps %d streamon %d streamoff %d for %d sessions", opens, closes, unmaps, ons, offs, sessions)
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > g0 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	if n := runtime.NumGoroutine(); n > g0 {
		t.Errorf("goroutines %d -> %d", g0, n)
	}
}

// A consumer blocked in deliver holds one buffer; the others keep
// cycling and streaming continues when it returns.
func TestConsumerStall(t *testing.T) {
	cam := yuyvCam(hostLayout)
	e := fakeEnv(hostLayout, cam)
	vc, err := e.openCapture("", vf(640, 480, 30, ptypes.PixYUY2))
	if err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	ch := make(chan got, 8)
	n := 0
	vc.Start(func(f *ptypes.RawFrame) {
		n++
		if n == 1 {
			<-block
		}
		collector(ch)(f)
	})
	cam.push(frame(yuyvFrame(640, 480, 0)))
	// Timeouts while the consumer blocks do not count as device stalls
	// (the loop is not polling), so no restart happens.
	close(block)
	recv(t, ch)
	cam.push(frame(yuyvFrame(640, 480, 1)), frame(yuyvFrame(640, 480, 2)))
	recv(t, ch)
	recv(t, ch)
	vc.Close()
	waitDone(t, vc)
	if cam.streamons != 1 {
		t.Errorf("streamons %d", cam.streamons)
	}
}
