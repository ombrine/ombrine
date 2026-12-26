//go:build darwin && !ios

package darwin

// Capture tests for a Mac. They need no GUI session; device tests skip
// when the machine has no such device or TCC refuses (an unbundled test
// binary run over SSH usually gets "not determined" and no prompt).
//
//	BROWSER_DARWIN_TCC_REQUEST=1  also call RequestOSCapturePermission
//	                              (may show the system prompt)
//	BROWSER_DARWIN_SCK_OPEN=1     also open a ScreenCaptureKit stream
//	BROWSER_DARWIN_SCK_PNG=dir    write thumbnails and first frames there
//	BROWSER_DARWIN_SCK_LOST_WINDOW=title  capture that window and wait for
//	                              it to be closed (expects ErrDeviceLost)
//	BROWSER_DARWIN_MIC_NO_TCC=1   open the microphone even when TCC
//	                              refuses (the queue then records silence)

import (
	"errors"
	"image"
	"image/png"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

func needCapture(t *testing.T) {
	t.Helper()
	if err := loadCapture(); err != nil {
		t.Fatalf("loadCapture: %v", err)
	}
	micIgnoreTCC = os.Getenv("BROWSER_DARWIN_MIC_NO_TCC") != ""
}

// within runs fn and fails the test if it does not return in d (the
// goroutine is left behind: the point is to report a hang, not to hang).
func within(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %v", what, d)
	}
}

func TestHeadlessCaptureBlocks(t *testing.T) {
	needCapture(t)
	base := liveBlocks()
	var seen []string
	capPool(func() {
		arr := msg(class("NSMutableArray"), "array")
		for _, s := range []string{"a", "bé", "c"} {
			msg(arr, "addObject:", nsString(s))
		}
		blk, err := newBlock(sigBlockEnumerate, func(obj, idx, stop uintptr) {
			seen = append(seen, goString(obj))
			if idx == 1 {
				*(*byte)(audioPtr(stop)) = 1 // stop after the second element
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		msg(arr, "enumerateObjectsUsingBlock:", blk)
		blockReleaseFn(blk)
	})
	if strings.Join(seen, ",") != "a,bé" {
		t.Errorf("enumerated %q", seen)
	}
	if n := liveBlocks(); n != base {
		t.Errorf("%d blocks still registered after release (dispose helper not called?)", n-base)
	}

	// awaitCompletion: synchronous call, and a timeout.
	v, err := awaitCompletion(sigBlockEnumerate, time.Second,
		func(blk uintptr) error {
			capPool(func() {
				arr := msg(class("NSArray"), "arrayWithObject:", nsString("x"))
				msg(arr, "enumerateObjectsUsingBlock:", blk)
			})
			return nil
		},
		func(obj, idx, _ uintptr) string { return goString(obj) }, nil)
	if err != nil || v != "x" {
		t.Errorf("awaitCompletion = %q, %v", v, err)
	}
	_, err = awaitCompletion(sigBlockError, 50*time.Millisecond,
		func(uintptr) error { return nil },
		func(a1, _, _ uintptr) int { return 1 }, nil)
	if !errors.Is(err, errCompletionTimeout) {
		t.Errorf("never-called block: %v", err)
	}
	if n := liveBlocks(); n != base {
		t.Errorf("%d blocks leaked", n-base)
	}
}

func TestHeadlessCaptureLayoutsNative(t *testing.T) {
	needCapture(t)
	// CMTime by value both ways through objc_msgSend: NSValue stores it.
	in := cmTime{Value: 1001, Timescale: 30000, Flags: 1, Epoch: 7}
	var out cmTime
	capPool(func() {
		v := msg(class("NSValue"), "valueWithBytes:objCType:", unsafe.Pointer(&in), cstr("{?=qiIq}"))
		msg(v, "getValue:", unsafe.Pointer(&out))
	})
	if out != in {
		t.Errorf("NSValue CMTime round trip %+v", out)
	}
	// A CMTime returned by a C function (24 bytes, in memory on amd64).
	if s, ok := cmClockGetTime(cmClockGetHostTimeClock()).seconds(); !ok || s <= 0 {
		t.Errorf("host clock time %v %v", s, ok)
	}
}

func cstr(s string) unsafe.Pointer {
	b := append([]byte(s), 0)
	return unsafe.Pointer(&b[0])
}

func TestHeadlessCaptureDevices(t *testing.T) {
	needCapture(t)
	var devs []ptypes.DeviceInfo
	var err error
	within(t, 20*time.Second, "Devices", func() { devs, err = Capture().Devices() })
	if err != nil {
		t.Fatal(err)
	}
	defaults := map[ptypes.DeviceKind]int{}
	for _, d := range devs {
		t.Logf("%v %q id=%q group=%q default=%v rate=%d ch=%d facing=%q formats=%d",
			d.Kind, d.Label, d.ID, d.GroupID, d.Default, d.SampleRate, d.Channels, d.Facing, len(d.Formats))
		for i, f := range d.Formats {
			if i < 8 {
				t.Logf("    %v", f)
			}
			if f.Width <= 0 || f.Height <= 0 || f.FPS <= 0 || f.Pix == ptypes.PixUnknown {
				t.Errorf("bad format %v", f)
			}
		}
		switch d.Kind {
		case ptypes.AudioInput, ptypes.AudioOutput:
			if !strings.HasPrefix(d.ID, idCoreAudio) || d.Channels <= 0 {
				t.Errorf("bad audio device %+v", d)
			}
		case ptypes.VideoInput:
			if !strings.HasPrefix(d.ID, idAVF) {
				t.Errorf("bad camera %+v", d)
			}
		}
		if len(d.Label) > ptypes.MaxDeviceLabel {
			t.Errorf("label %d bytes", len(d.Label))
		}
		if d.Default {
			defaults[d.Kind]++
		}
	}
	for k, n := range defaults {
		if n > 1 {
			t.Errorf("%d defaults of %v", n, k)
		}
	}
	cancel := Capture().WatchDevices(func() { t.Log("device change") })
	cancel()
}

func TestHeadlessCaptureTCC(t *testing.T) {
	needCapture(t)
	t.Logf("camera: %s, microphone: %s, screen recording preflight: %v",
		tccStatusName(authStatus(avMediaTypeVideo)), tccStatusName(authStatus(avMediaTypeAudio)), screenCaptureAllowed())
	t.Logf("Info.plist usage descriptions: camera %v, microphone %v",
		usageDescription(ptypes.VideoInput), usageDescription(ptypes.AudioInput))
	if os.Getenv("BROWSER_DARWIN_TCC_REQUEST") == "" {
		return
	}
	for _, k := range []ptypes.DeviceKind{ptypes.VideoInput, ptypes.AudioInput} {
		var err error
		within(t, tccRequestTimeout+10*time.Second, "RequestOSCapturePermission", func() {
			err = Capture().RequestOSCapturePermission(k)
		})
		t.Logf("RequestOSCapturePermission(%v) = %v", k, err)
		if err != nil && !errors.Is(err, ptypes.ErrCaptureDenied) {
			t.Errorf("unexpected error %v", err)
		}
	}
	if err := Capture().RequestOSCapturePermission(ptypes.AudioOutput); err != nil {
		t.Errorf("AudioOutput needs no permission: %v", err)
	}
}

func TestHeadlessCaptureMicErrors(t *testing.T) {
	needCapture(t)
	b := Capture()
	if _, err := b.OpenAudioInput(ptypes.AudioCaptureConfig{DeviceID: "coreaudio:no-such-device"}); !errors.Is(err, ptypes.ErrDeviceNotFound) &&
		!errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Errorf("unknown device: %v", err)
	}
	if _, err := b.OpenAudioInput(ptypes.AudioCaptureConfig{DeviceID: "pulse:x"}); !errors.Is(err, ptypes.ErrDeviceNotFound) &&
		!errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Errorf("foreign id: %v", err)
	}
	if _, err := b.OpenAudioInput(ptypes.AudioCaptureConfig{Loopback: true}); !errors.Is(err, ptypes.ErrNoCapture) {
		t.Errorf("loopback: %v", err)
	}
	if _, err := b.OpenAudioInput(ptypes.AudioCaptureConfig{SampleRate: 1}); !errors.Is(err, ptypes.ErrCaptureFormat) {
		t.Errorf("bad rate: %v", err)
	}
}

func openTestMic(t *testing.T, c ptypes.AudioCaptureConfig) ptypes.AudioCapture {
	t.Helper()
	var m ptypes.AudioCapture
	var err error
	within(t, 10*time.Second, "OpenAudioInput", func() { m, err = Capture().OpenAudioInput(c) })
	if errors.Is(err, ptypes.ErrDeviceNotFound) || errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Skipf("no usable microphone: %v (camera TCC %s, microphone TCC %s)", err,
			tccStatusName(authStatus(avMediaTypeVideo)), tccStatusName(authStatus(avMediaTypeAudio)))
	}
	if err != nil {
		t.Fatalf("OpenAudioInput: %v", err)
	}
	return m
}

func TestHeadlessCaptureMic(t *testing.T) {
	needCapture(t)
	configs := []ptypes.AudioCaptureConfig{{}, {SampleRate: 44100, Channels: 2, Frames: 441}}
	devs, _ := Capture().Devices()
	for _, d := range devs {
		switch d.Kind {
		case ptypes.AudioInput:
			configs = append(configs, ptypes.AudioCaptureConfig{DeviceID: d.ID, SampleRate: 16000})
		case ptypes.AudioOutput:
			inputToo := false
			for _, e := range devs {
				inputToo = inputToo || e.Kind == ptypes.AudioInput && e.ID == d.ID
			}
			if _, err := Capture().OpenAudioInput(ptypes.AudioCaptureConfig{DeviceID: d.ID}); !inputToo &&
				!errors.Is(err, ptypes.ErrDeviceNotFound) && !errors.Is(err, ptypes.ErrCaptureDenied) {
				t.Errorf("output-only device %s opened as input: %v", d.ID, err)
			}
		}
	}
	for _, c := range configs {
		m := openTestMic(t, c)
		cfg := m.Config()
		buf := make([]float32, cfg.Frames*cfg.Channels)
		var sum float64
		var peak float32
		start := time.Now()
		for i := 0; i < 50; i++ { // 0.5 s
			var n int
			var err error
			within(t, 5*time.Second, "Read", func() { n, err = m.Read(buf) })
			if err != nil || n != len(buf) {
				t.Fatalf("Read = %d, %v", n, err)
			}
			for _, v := range buf {
				if math.IsNaN(float64(v)) || v < -1.5 || v > 1.5 {
					t.Fatalf("sample %v", v)
				}
				sum += float64(v * v)
				peak = max(peak, v, -v)
			}
		}
		elapsed := time.Since(start)
		pos, at := m.Position()
		t.Logf("%q %d Hz x%d: 0.5 s read in %v, position %d frames (at %v ago), latency %v, rms %.5f, peak %.4f",
			cfg.DeviceID, cfg.SampleRate, cfg.Channels, elapsed, pos, time.Since(at), m.Latency(),
			math.Sqrt(sum/float64(50*len(buf))), peak)
		if pos < int64(cfg.SampleRate/2) {
			t.Errorf("position %d after 0.5 s", pos)
		}
		if elapsed < 300*time.Millisecond {
			t.Errorf("0.5 s of audio arrived in %v", elapsed)
		}
		if m.Processing() != (ptypes.AudioProcessingFlags{}) {
			t.Error("processing flags")
		}
		within(t, time.Second, "Close", func() { m.Close() })
		select {
		case <-m.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("Done not closed after Close")
		}
		if _, err := m.Read(buf); !errors.Is(err, ptypes.ErrCaptureClosed) {
			t.Errorf("Read after Close: %v", err)
		}
		if !errors.Is(m.Err(), ptypes.ErrCaptureClosed) {
			t.Errorf("Err after Close: %v", m.Err())
		}
	}
}

func TestHeadlessCaptureMicCloseUnblocks(t *testing.T) {
	needCapture(t)
	m := openTestMic(t, ptypes.AudioCaptureConfig{})
	got := make(chan error, 1)
	go func() {
		_, err := m.Read(make([]float32, 48000*10)) // 10 s: still blocked when closed
		got <- err
	}()
	m.Close() // whether Read is already blocked or not, it must end with ErrCaptureClosed
	select {
	case err := <-got:
		if !errors.Is(err, ptypes.ErrCaptureClosed) {
			t.Errorf("blocked Read: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not unblock Read")
	}
	<-m.Done()
}

func TestHeadlessCaptureCamera(t *testing.T) {
	needCapture(t)
	b := Capture()
	if _, err := b.OpenCamera("avf:no-such-camera", ptypes.VideoFormat{}); !errors.Is(err, ptypes.ErrDeviceNotFound) &&
		!errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Errorf("unknown camera: %v", err)
	}
	var v ptypes.VideoCapture
	var err error
	within(t, 20*time.Second, "OpenCamera", func() { v, err = b.OpenCamera("", ptypes.VideoFormat{}) })
	if errors.Is(err, ptypes.ErrDeviceNotFound) || errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Skipf("no usable camera: %v (TCC %s)", err, tccStatusName(authStatus(avMediaTypeVideo)))
	}
	if err != nil {
		t.Fatalf("OpenCamera: %v", err)
	}
	t.Logf("opened %v", v.Format())
	frames := make(chan ptypes.VideoFormat, 64)
	if err := v.Start(func(f *ptypes.RawFrame) {
		if err := f.Validate(); err != nil {
			t.Errorf("invalid frame: %v", err)
		}
		select {
		case frames <- f.Format:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(func(*ptypes.RawFrame) {}); !errors.Is(err, ptypes.ErrCaptureStarted) {
		t.Errorf("second Start: %v", err)
	}
	n := 0
	deadline := time.After(5 * time.Second)
loop:
	for n < 10 {
		select {
		case f := <-frames:
			if n == 0 {
				t.Logf("first frame %v", f)
			}
			n++
		case <-deadline:
			break loop
		}
	}
	v.Close()
	select {
	case <-v.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("Done not closed")
	}
	if n == 0 {
		t.Error("no frames in 5 s")
	}
}

func TestHeadlessCaptureScreen(t *testing.T) {
	needCapture(t)
	sc, err := Capture().ScreenCapture(nil)
	if errors.Is(err, ptypes.ErrNoCapture) {
		t.Skipf("no ScreenCaptureKit: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if sc.SystemPicker() {
		t.Error("SystemPicker")
	}
	var srcs []ptypes.DisplaySource
	within(t, 30*time.Second, "Sources", func() { srcs, err = sc.Sources() })
	t.Logf("Sources: %d, err %v (screen recording preflight %v)", len(srcs), err, screenCaptureAllowed())
	if err != nil {
		if !errors.Is(err, ptypes.ErrCaptureDenied) && !errors.Is(err, ptypes.ErrDeviceBusy) && !errors.Is(err, ptypes.ErrNoCapture) {
			t.Errorf("unexpected Sources error %v", err)
		}
		return
	}
	for i, s := range srcs {
		if i < 20 {
			t.Logf("  %s %v %q %v", s.ID, s.Kind, s.Title, s.Bounds)
		}
		if _, _, ok := parseSourceID(s.ID); !ok {
			t.Errorf("bad id %q", s.ID)
		}
	}
	if len(srcs) == 0 {
		return
	}
	pngDir := os.Getenv("BROWSER_DARWIN_SCK_PNG")
	tested := map[ptypes.DisplayKind]bool{}
	for _, src := range srcs {
		if tested[src.Kind] {
			continue
		}
		tested[src.Kind] = true
		var img *image.RGBA
		within(t, 30*time.Second, "Thumbnail", func() { img, err = sc.Thumbnail(src.ID, image.Pt(320, 240)) })
		if err != nil {
			t.Errorf("Thumbnail(%s): %v", src.ID, err)
			continue
		}
		t.Logf("Thumbnail(%s): %v, %d distinct colours in a sample", src.ID, img.Bounds(), colours(img.Pix, 4))
		if img.Bounds().Dx() > 320 || img.Bounds().Dy() > 240 || img.Bounds().Empty() {
			t.Errorf("thumbnail size %v", img.Bounds())
		}
		if pngDir != "" {
			writePNG(t, pngDir+"/thumb-"+src.Kind.String()+".png", img)
		}
	}
	if _, err := sc.Thumbnail("sck:window:4294967295", image.Pt(10, 10)); !errors.Is(err, ptypes.ErrDeviceNotFound) {
		t.Errorf("thumbnail of a missing window: %v", err)
	}
	if os.Getenv("BROWSER_DARWIN_SCK_OPEN") == "" {
		return
	}
	tested = map[ptypes.DisplayKind]bool{}
	for _, src := range srcs {
		if !tested[src.Kind] {
			tested[src.Kind] = true
			screenStream(t, sc, src.ID, pngDir, "")
		}
	}
	if want := os.Getenv("BROWSER_DARWIN_SCK_LOST_WINDOW"); want != "" {
		for _, src := range srcs {
			if src.Kind == ptypes.DisplayWindow && strings.Contains(src.Title, want) {
				screenStream(t, sc, src.ID, "", src.Title)
				return
			}
		}
		t.Errorf("no window titled %q", want)
	}
}

// screenStream opens a source, checks the first frame and closes it; with
// waitLost it instead waits (60 s) for the source to go away (close the
// window by hand) and expects ErrDeviceLost.
func screenStream(t *testing.T, sc ptypes.ScreenCapturer, id, pngDir, waitLost string) {
	t.Helper()
	var v ptypes.VideoCapture
	var err error
	within(t, 30*time.Second, "Open", func() { v, err = sc.Open(id, 10, true) })
	if err != nil {
		t.Errorf("Open(%s): %v", id, err)
		return
	}
	t.Logf("opened %s: %v", id, v.Format())
	got := make(chan string, 1)
	var shot *image.RGBA
	v.Start(func(f *ptypes.RawFrame) {
		if err := f.Validate(); err != nil {
			t.Errorf("invalid frame: %v", err)
		}
		if f.Format.Pix != ptypes.PixBGRA {
			t.Errorf("frame format %v", f.Format)
			return
		}
		if shot == nil && pngDir != "" {
			w, h := f.Format.Width, f.Format.Height
			shot = image.NewRGBA(image.Rect(0, 0, w, h))
			for y := 0; y < h; y++ {
				row := f.Planes[0][y*f.Strides[0]:]
				for x := 0; x < w; x++ {
					d := shot.Pix[y*shot.Stride+4*x:]
					d[0], d[1], d[2], d[3] = row[4*x+2], row[4*x+1], row[4*x], 255
				}
			}
		}
		select {
		case got <- f.Format.String() + ", " + itoa(colours(f.Planes[0], 4)) + " distinct colours in a sample":
		default:
		}
	})
	select {
	case f := <-got:
		t.Logf("first frame %s", f)
	case <-time.After(5 * time.Second):
		t.Errorf("no frame from %s in 5 s", id)
	}
	if waitLost != "" {
		t.Logf("close the window %q now", waitLost)
		select {
		case <-v.Done():
			t.Logf("ended: %v", v.Err())
			if !errors.Is(v.Err(), ptypes.ErrDeviceLost) {
				t.Errorf("window closed: Err = %v", v.Err())
			}
		case <-time.After(60 * time.Second):
			t.Error("capture did not end within 60 s")
		}
	}
	v.Close()
	select {
	case <-v.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("Done not closed")
	}
	if shot != nil {
		writePNG(t, pngDir+"/frame-"+strings.ReplaceAll(id, ":", "_")+".png", shot)
	}
}

// colours counts distinct pixel values among up to 4096 samples.
func colours(pix []byte, bpp int) int {
	seen := map[[4]byte]bool{}
	step := max(len(pix)/bpp/4096, 1) * bpp
	for i := 0; i+bpp <= len(pix); i += step {
		var c [4]byte
		copy(c[:], pix[i:i+bpp])
		seen[c] = true
	}
	return len(seen)
}

func itoa(n int) string { return strconv.Itoa(n) }

func writePNG(t *testing.T, path string, img image.Image) {
	f, err := os.Create(path)
	if err != nil {
		t.Logf("png: %v", err)
		return
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Logf("png: %v", err)
	}
}

// TestHeadlessCaptureAVFSession drives the camera code path (session,
// video data output, runtime-built delegate on its dispatch queue,
// CVPixelBuffer plane checks, teardown) with AVCaptureScreenInput instead
// of a camera, for Macs without one (VMs). Needs the screen-recording
// permission (run from Terminal.app after granting it).
func TestHeadlessCaptureAVFSession(t *testing.T) {
	needCapture(t)
	if class("AVCaptureScreenInput") == 0 {
		t.Skip("no AVCaptureScreenInput")
	}
	if !screenCaptureAllowed() {
		t.Skip("no screen-recording permission")
	}
	if err := Capture().installObserver(); err != nil {
		t.Fatal(err)
	}
	for _, pix := range []uint32{cvPix420v, cvPix2vuy, cvPixYuvs, cvPixBGRA} {
		c := newAVFCapture()
		var err error
		offered := true
		capPool(func() {
			c.input = msg(msg(class("AVCaptureScreenInput"), "alloc"), "init")
			if c.input == 0 {
				err = ptypes.ErrNoCapture
				return
			}
			err = c.build(func(avail []uint32) uint32 {
				for _, a := range avail {
					if a == pix {
						return pix
					}
				}
				offered = false
				return 0
			})
			if c.session != 0 {
				msg(c.session, "commitConfiguration")
			}
			c.format = ptypes.VideoFormat{Pix: pixFromFourCC(pix)}
		})
		if err == nil {
			err = c.run()
		}
		close(c.openDone)
		if err != nil {
			c.end(err)
			<-c.Done()
			if !offered {
				t.Logf("%s: not offered by the output", fourCCString(pix))
				continue
			}
			t.Fatalf("%s: %v", fourCCString(pix), err)
		}
		frames := make(chan string, 1)
		var n int
		c.Start(func(f *ptypes.RawFrame) {
			if err := f.Validate(); err != nil {
				t.Errorf("invalid frame: %v", err)
			}
			n++
			select {
			case frames <- f.Format.String() + " strides " + itoa(f.Strides[0]) + "," + itoa(f.Strides[1]) +
				" planes " + itoa(len(f.Planes[0])) + "," + itoa(len(f.Planes[1])) +
				" captured " + time.Since(f.Captured).String() + " ago":
			default:
			}
		})
		select {
		case f := <-frames:
			t.Logf("%s: first frame %s", fourCCString(pix), f)
		case <-time.After(5 * time.Second):
			t.Errorf("%s: no frame in 5 s", fourCCString(pix))
		}
		within(t, time.Second, "Close", func() { c.Close() })
		select {
		case <-c.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("Done not closed")
		}
		if !errors.Is(c.Err(), ptypes.ErrCaptureClosed) {
			t.Errorf("Err after Close: %v", c.Err())
		}
	}
}
