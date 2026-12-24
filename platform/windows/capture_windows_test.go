//go:build windows

package windows

// Capture tests against the real OS. They adapt to the machine: without a
// microphone, camera or GUI session the corresponding checks skip (and
// say so). Opt-in switches:
//
//	BROWSERGO_CAPTURE_CONSENT=1  temporarily sets the HKCU camera and
//	                             microphone consent to Deny (restored after)
//	BROWSERGO_CAPTURE_GUI=1      require a GUI session (screen capture)
//	BROWSERGO_CAPTURE_LONG=1     60 s screen + loopback stream
//	BROWSERGO_CAPTURE_NOCAMERA=1 require that no camera is listed

import (
	"errors"
	"image"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

func traceCapture(t *testing.T) {
	capDebugf = t.Logf
	t.Cleanup(func() { capDebugf = func(string, ...any) {} })
}

func TestCaptureDevicesReal(t *testing.T) {
	traceCapture(t)
	devs, err := Capture().Devices()
	if err != nil {
		t.Fatalf("Devices: %v", err)
	}
	cams := 0
	for _, d := range devs {
		t.Logf("%v %q default=%v id=%q group=%q rate=%d ch=%d", d.Kind, d.Label, d.Default, d.ID, d.GroupID, d.SampleRate, d.Channels)
		switch d.Kind {
		case ptypes.AudioInput, ptypes.AudioOutput:
			if _, ok := splitDeviceID(d.ID, idPrefixWASAPI); !ok || d.ID == "" {
				t.Errorf("bad audio id %q", d.ID)
			}
		case ptypes.VideoInput:
			cams++
			if _, ok := splitDeviceID(d.ID, idPrefixMF); !ok || d.ID == "" {
				t.Errorf("bad camera id %q", d.ID)
			}
		}
		if len(d.Label) > ptypes.MaxDeviceLabel {
			t.Errorf("label too long: %d", len(d.Label))
		}
	}
	if os.Getenv("BROWSERGO_CAPTURE_NOCAMERA") == "1" && cams != 0 {
		t.Fatalf("%d cameras listed on a machine without cameras", cams)
	}
	if cams == 0 {
		if _, err := Capture().OpenCamera("", ptypes.VideoFormat{}); !errors.Is(err, ptypes.ErrDeviceNotFound) {
			t.Fatalf("OpenCamera without cameras: %v", err)
		}
		if _, err := Capture().OpenCamera("mf:\\\\?\\usb#nothing", ptypes.VideoFormat{}); !errors.Is(err, ptypes.ErrDeviceNotFound) {
			t.Fatalf("OpenCamera of a missing camera: %v", err)
		}
	}
	if _, err := Capture().OpenAudioInput(ptypes.AudioCaptureConfig{DeviceID: "wasapi:{0.0.1.00000000}.{00000000-0000-0000-0000-000000000000}"}); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Fatalf("OpenAudioInput of a missing endpoint: %v", err)
	}
	if _, err := Capture().OpenAudioInput(ptypes.AudioCaptureConfig{DeviceID: "pulse:x"}); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Fatalf("foreign id: %v", err)
	}
}

func TestCaptureCameraReal(t *testing.T) {
	cams, err := listCameras()
	if err != nil {
		t.Fatalf("listCameras: %v", err)
	}
	if len(cams) == 0 {
		t.Skip("no camera on this machine")
	}
	v, err := Capture().OpenCamera("", ptypes.VideoFormat{Width: 640, Height: 480, FPS: 30})
	if err != nil {
		t.Fatalf("OpenCamera: %v", err)
	}
	t.Logf("camera %q opened as %v", cams[0].label, v.Format())
	var n atomic.Int32
	got := make(chan struct{}, 1)
	if err := v.Start(func(f *ptypes.RawFrame) {
		if f.Validate() != nil {
			t.Error("invalid frame")
		}
		if n.Add(1) == 30 {
			got <- struct{}{}
		}
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-v.Done():
		t.Fatalf("camera ended: %v", v.Err())
	case <-time.After(15 * time.Second):
		t.Fatalf("only %d frames in 15 s", n.Load())
	}
	v.Close()
	<-v.Done()
}

// playTone plays a 1 kHz tone through our WASAPI playback until stop.
func playTone(t *testing.T, stop <-chan struct{}) (started bool, wait func()) {
	s, err := OpenAudio(ptypes.AudioConfig{SampleRate: 48000, Channels: 2})
	if err != nil {
		t.Logf("no playback device: %v", err)
		return false, func() {}
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer s.Close()
		buf := make([]float32, 960)
		k := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			for i := 0; i < len(buf)/2; i++ {
				v := float32(0.3 * math.Sin(2*math.Pi*1000*float64(k)/48000))
				buf[2*i], buf[2*i+1] = v, v
				k++
			}
			if _, err := s.Write(buf); err != nil {
				return
			}
		}
	}()
	return true, wg.Wait
}

func rms(p []float32) float64 {
	var s float64
	for _, v := range p {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / float64(max(len(p), 1)))
}

func TestWASAPILoopbackReal(t *testing.T) {
	for _, mix := range []bool{false, true} {
		t.Run(map[bool]string{false: "autoconvert", true: "mixformat"}[mix], func(t *testing.T) {
			wasapiForceMixFormat = mix
			defer func() { wasapiForceMixFormat = false }()
			testLoopback(t, 44100)
		})
	}
}

func testLoopback(t *testing.T, rate int) {
	a, err := Capture().OpenAudioInput(ptypes.AudioCaptureConfig{Loopback: true, SampleRate: rate, Channels: 1})
	if errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Skipf("no render endpoint: %v", err)
	}
	if err != nil {
		t.Fatalf("open loopback: %v", err)
	}
	defer a.Close()
	t.Logf("mix format used: %+v", a.(*wasapiCapture).mixFormat)
	// Silence is filled while nothing plays: Read must not block forever.
	p := make([]float32, rate/10)
	start := time.Now()
	if _, err := a.Read(p); err != nil {
		t.Fatalf("read (silent): %v", err)
	}
	t.Logf("first 100 ms read after %v, rms %.4f", time.Since(start), rms(p))
	stop := make(chan struct{})
	ok, wait := playTone(t, stop)
	defer func() { close(stop); wait() }()
	if !ok {
		return
	}
	best := 0.0
	for i := 0; i < 20; i++ {
		if _, err := a.Read(p); err != nil {
			t.Fatalf("read: %v", err)
		}
		best = max(best, rms(p))
	}
	n, at := a.Position()
	t.Logf("loopback rms %.4f, position %d at %v, latency %v, processing %+v", best, n, time.Since(at), a.Latency(), a.Processing())
	if best < 0.05 {
		t.Errorf("loopback did not hear our tone (rms %.4f)", best)
	}
}

func TestWASAPIMicReal(t *testing.T) {
	for _, voice := range []bool{false, true} {
		a, err := Capture().OpenAudioInput(ptypes.AudioCaptureConfig{Voice: voice, SampleRate: 16000, Channels: 1})
		if errors.Is(err, ptypes.ErrDeviceNotFound) {
			t.Skipf("no capture endpoint: %v", err)
		}
		if err != nil {
			t.Fatalf("open (voice=%v): %v", voice, err)
		}
		p := make([]float32, 1600)
		for i := 0; i < 5; i++ {
			if _, err := a.Read(p); err != nil {
				t.Fatalf("read: %v", err)
			}
		}
		t.Logf("voice=%v rms %.4f processing %+v latency %v", voice, rms(p), a.Processing(), a.Latency())
		// Close unblocks a pending Read promptly.
		errc := make(chan error, 1)
		go func() {
			_, err := a.Read(make([]float32, 16000*5))
			errc <- err
		}()
		a.Close()
		select {
		case err := <-errc:
			if !errors.Is(err, ptypes.ErrCaptureClosed) {
				t.Fatalf("read after close: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Close did not unblock Read")
		}
		select {
		case <-a.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("Done not closed")
		}
	}
}

// --- consent store ---------------------------------------------------------------

var (
	testAdvapi          = syscall.NewLazyDLL("advapi32.dll")
	procRegCreateKeyExW = testAdvapi.NewProc("RegCreateKeyExW")
	procRegSetValueExW  = testAdvapi.NewProc("RegSetValueExW")
	procRegDeleteValueW = testAdvapi.NewProc("RegDeleteValueW")
)

// setConsent sets HKCU ConsentStore\<name> Value and returns a restore func.
func setConsent(t *testing.T, name, value string) func() {
	path, _ := syscall.UTF16PtrFromString(consentStoreKey + name)
	var key syscall.Handle
	if r, _, _ := procRegCreateKeyExW.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(unsafe.Pointer(path)), 0, 0, 0,
		syscall.KEY_READ|syscall.KEY_WRITE, 0, uintptr(unsafe.Pointer(&key)), 0); r != 0 {
		t.Fatalf("RegCreateKeyEx: %d", r)
	}
	vn, _ := syscall.UTF16PtrFromString("Value")
	var old [64]uint16
	n := uint32(len(old) * 2)
	var typ uint32
	had := syscall.RegQueryValueEx(key, vn, nil, &typ, (*byte)(unsafe.Pointer(&old[0])), &n) == nil
	set := func(v string) {
		u, _ := syscall.UTF16FromString(v)
		procRegSetValueExW.Call(uintptr(key), uintptr(unsafe.Pointer(vn)), 0, syscall.REG_SZ, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)*2))
	}
	set(value)
	return func() {
		if had {
			procRegSetValueExW.Call(uintptr(key), uintptr(unsafe.Pointer(vn)), 0, uintptr(typ), uintptr(unsafe.Pointer(&old[0])), uintptr(n))
		} else {
			procRegDeleteValueW.Call(uintptr(key), uintptr(unsafe.Pointer(vn)))
		}
		syscall.RegCloseKey(key)
	}
}

func TestConsentStoreReal(t *testing.T) {
	for _, k := range []ptypes.DeviceKind{ptypes.AudioInput, ptypes.VideoInput} {
		t.Logf("%v permission now: %v", k, Capture().RequestOSCapturePermission(k))
	}
	if err := Capture().RequestOSCapturePermission(ptypes.AudioOutput); err != nil {
		t.Fatalf("audio output permission: %v", err)
	}
	if os.Getenv("BROWSERGO_CAPTURE_CONSENT") != "1" {
		t.Skip("set BROWSERGO_CAPTURE_CONSENT=1 to flip the HKCU consent values")
	}
	for _, c := range []struct {
		name string
		kind ptypes.DeviceKind
	}{{"webcam", ptypes.VideoInput}, {"microphone", ptypes.AudioInput}} {
		restore := setConsent(t, c.name, "Deny")
		err := Capture().RequestOSCapturePermission(c.kind)
		var openErr error
		if c.kind == ptypes.AudioInput {
			var a ptypes.AudioCapture
			a, openErr = Capture().OpenAudioInput(ptypes.AudioCaptureConfig{})
			if a != nil {
				a.Close()
			}
		}
		restore()
		if !errors.Is(err, ptypes.ErrCaptureDenied) {
			t.Errorf("%s Deny: %v", c.name, err)
		}
		t.Logf("%s denied: open = %v", c.name, openErr)
		if openErr != nil && !errors.Is(openErr, ptypes.ErrCaptureDenied) && !errors.Is(openErr, ptypes.ErrDeviceNotFound) {
			t.Errorf("open with %s denied: %v", c.name, openErr)
		}
		restore2 := setConsent(t, c.name, "Allow")
		err = Capture().RequestOSCapturePermission(c.kind)
		restore2()
		if errors.Is(err, ptypes.ErrCaptureDenied) && !consentStoreDenies(c.name) {
			t.Errorf("%s Allow still denied", c.name)
		}
	}
}

// --- screen ------------------------------------------------------------------------

func guiRequired(t *testing.T, err error) {
	if os.Getenv("BROWSERGO_CAPTURE_GUI") == "1" {
		t.Fatal(err)
	}
	t.Skip(err)
}

func captureFrames(t *testing.T, v ptypes.VideoCapture, n int, timeout time.Duration) (frames int, nonBlack bool) {
	var count atomic.Int32
	var lit atomic.Bool
	got := make(chan struct{}, 1)
	if err := v.Start(func(f *ptypes.RawFrame) {
		if err := f.Validate(); err != nil {
			t.Errorf("invalid frame: %v", err)
			return
		}
		if f.Format.Pix != ptypes.PixBGRA {
			t.Errorf("pix %v", f.Format.Pix)
		}
		p := f.Planes[0]
		for i := 0; i < len(p); i += 4 * 97 {
			if p[i]|p[i+1]|p[i+2] != 0 {
				lit.Store(true)
				break
			}
		}
		if int(count.Add(1)) == n {
			got <- struct{}{}
		}
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-v.Done():
		t.Errorf("capture ended: %v", v.Err())
	case <-time.After(timeout):
		t.Errorf("only %d frames", count.Load())
	}
	return int(count.Load()), lit.Load()
}

func TestScreenCaptureReal(t *testing.T) {
	traceCapture(t)
	sc, err := Capture().ScreenCapture(nil)
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := sc.Sources()
	if err != nil {
		t.Fatal(err)
	}
	var mon string
	for _, s := range srcs {
		t.Logf("%v %q %v %s", s.Kind, s.Title, s.Bounds, s.ID)
		if s.Kind == ptypes.DisplayMonitor && mon == "" {
			mon = s.ID
		}
	}
	if mon == "" {
		guiRequired(t, errors.New("no monitor listed"))
	}
	img, err := sc.Thumbnail(mon, image.Pt(320, 240))
	if err != nil {
		guiRequired(t, err)
	}
	t.Logf("thumbnail %v", img.Bounds())
	for _, mode := range []string{"auto", "nowgc", "gdi"} {
		gdi := mode == "gdi"
		captureForceGDI, captureDisableWGC = gdi, mode == "nowgc"
		v, err := sc.Open(mon, 30, true)
		if err != nil {
			t.Fatalf("open %s: %v", mon, err)
		}
		n, lit := captureFrames(t, v, 20, 10*time.Second)
		path := v.(*screenCap).capturePath()
		v.Close()
		select {
		case <-v.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("Done not closed after Close")
		}
		t.Logf("path %s: %d frames, non-black %v, format %v", path, n, lit, v.Format())
		if !lit {
			t.Errorf("%s frames are all black", path)
		}
		if !gdi && path != "wgc" && path != "dxgi" {
			t.Logf("neither WGC nor desktop duplication used (fell back to %s)", path)
		}
	}
	captureForceGDI, captureDisableWGC = false, false
}

func TestWindowCaptureReal(t *testing.T) {
	win, err := Open("capture test", 320, 240)
	if err != nil {
		guiRequired(t, err)
	}
	defer win.Close()
	win.Present(pattern(320, 240, 7), image.Rect(0, 0, 320, 240))
	sc, _ := Capture().ScreenCapture(nil)
	srcs, _ := sc.Sources()
	id := windowID(uint64(win.HWND()))
	for _, s := range srcs {
		if s.ID == id {
			t.Errorf("our own window %s is listed", id)
		}
	}
	v, err := sc.Open(id, 15, false)
	if err != nil {
		t.Fatalf("open window: %v", err)
	}
	n, lit := captureFrames(t, v, 5, 10*time.Second)
	t.Logf("window capture: %d frames, non-black %v, format %v", n, lit, v.Format())
	win.Close()
	select {
	case <-v.Done():
		if !errors.Is(v.Err(), ptypes.ErrDeviceLost) {
			t.Errorf("window closed: Err = %v", v.Err())
		}
	case <-time.After(5 * time.Second):
		t.Error("capture did not end when the window closed")
	}
	if _, err := sc.Open(id, 15, false); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Errorf("open closed window: %v", err)
	}
}

func TestCaptureLongReal(t *testing.T) {
	if os.Getenv("BROWSERGO_CAPTURE_LONG") != "1" {
		t.Skip("set BROWSERGO_CAPTURE_LONG=1 for the 60 s stream")
	}
	sc, _ := Capture().ScreenCapture(nil)
	srcs, _ := sc.Sources()
	var mon string
	for _, s := range srcs {
		if s.Kind == ptypes.DisplayMonitor {
			mon = s.ID
			break
		}
	}
	var frames atomic.Int64
	if mon != "" {
		v, err := sc.Open(mon, 30, true)
		if err != nil {
			t.Fatal(err)
		}
		defer v.Close()
		v.Start(func(f *ptypes.RawFrame) { frames.Add(1) })
	}
	a, err := Capture().OpenAudioInput(ptypes.AudioCaptureConfig{Loopback: true})
	if err != nil {
		t.Fatalf("loopback: %v", err)
	}
	defer a.Close()
	stop := make(chan struct{})
	_, wait := playTone(t, stop)
	defer func() { close(stop); wait() }()
	start := time.Now()
	p := make([]float32, 480)
	reads := 0
	for time.Since(start) < 60*time.Second {
		if _, err := a.Read(p); err != nil {
			t.Fatalf("read after %v: %v", time.Since(start), err)
		}
		reads++
	}
	el := time.Since(start)
	t.Logf("60 s: %d screen frames (%.1f fps), %d audio reads (%.1f%% of real time), position %d",
		frames.Load(), float64(frames.Load())/el.Seconds(), reads, float64(reads)/el.Seconds(), func() int64 { n, _ := a.Position(); return n }())
	if reads < 5500 {
		t.Errorf("audio fell behind: %d reads of 10 ms in %v", reads, el)
	}
}

// TestDeviceDisableReal streams loopback audio and waits for the render
// device to be disabled from outside (pnputil /disable-device by the
// operator after "ready" appears in BROWSERGO_CAPTURE_DISABLE): the stream
// must end with ErrDeviceLost and watchers must be notified.
func TestDeviceDisableReal(t *testing.T) {
	marker := os.Getenv("BROWSERGO_CAPTURE_DISABLE")
	if marker == "" {
		t.Skip("set BROWSERGO_CAPTURE_DISABLE=<marker file> and disable the audio device when it appears")
	}
	traceCapture(t)
	notified := make(chan struct{}, 16)
	cancel := Capture().WatchDevices(func() {
		select {
		case notified <- struct{}{}:
		default:
		}
	})
	defer cancel()
	a, err := Capture().OpenAudioInput(ptypes.AudioCaptureConfig{Loopback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	os.WriteFile(marker, []byte("ready"), 0o644)
	p := make([]float32, 480)
	start := time.Now()
	for {
		if _, err := a.Read(p); err != nil {
			t.Logf("Read ended after %v: %v", time.Since(start), err)
			if !errors.Is(err, ptypes.ErrDeviceLost) {
				t.Errorf("want ErrDeviceLost, got %v", err)
			}
			break
		}
		if time.Since(start) > 90*time.Second {
			t.Fatal("device was not disabled within 90 s")
		}
	}
	select {
	case <-a.Done():
	case <-time.After(5 * time.Second):
		t.Error("Done not closed")
	}
	select {
	case <-notified:
		t.Log("watcher notified")
	case <-time.After(5 * time.Second):
		t.Error("no device-change notification")
	}
	devs, _ := Capture().Devices()
	t.Logf("devices after disable: %d", len(devs))
}

// TestDeviceEnableReal waits for an audio device to be enabled from
// outside (after "ready" appears in BROWSERGO_CAPTURE_ENABLE) and checks
// that watchers hear about it and Devices lists it.
func TestDeviceEnableReal(t *testing.T) {
	marker := os.Getenv("BROWSERGO_CAPTURE_ENABLE")
	if marker == "" {
		t.Skip("set BROWSERGO_CAPTURE_ENABLE=<marker file> and enable the audio device when it appears")
	}
	before, _ := Capture().Devices()
	notified := make(chan struct{}, 16)
	cancel := Capture().WatchDevices(func() {
		select {
		case notified <- struct{}{}:
		default:
		}
	})
	defer cancel()
	os.WriteFile(marker, []byte("ready"), 0o644)
	select {
	case <-notified:
	case <-time.After(90 * time.Second):
		t.Fatal("no notification within 90 s")
	}
	start := time.Now()
	for {
		after, _ := Capture().Devices()
		if len(after) > len(before) {
			t.Logf("devices %d -> %d, %v after the notification", len(before), len(after), time.Since(start))
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("notified, but devices stayed at %d", len(after))
		}
		select {
		case <-notified:
		case <-time.After(500 * time.Millisecond):
		}
	}
}
