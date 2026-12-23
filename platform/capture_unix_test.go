//go:build !windows && !darwin

package platform

import (
	"os"
	"testing"
	"time"
)

// TestNativeCaptureSmoke runs the native Linux backend end to end: device
// enumeration (whatever the host has, possibly nothing) and one frame of
// the primary X11 monitor. It opens no camera or microphone. Gated:
//
//	Xvfb :93 -screen 0 1280x720x24 -nolisten tcp &
//	BROWSER_CAPTURE_NATIVE_TEST=1 DISPLAY=:93 go test ./platform/ -run NativeCapture
func TestNativeCaptureSmoke(t *testing.T) {
	if os.Getenv("BROWSER_CAPTURE_NATIVE_TEST") == "" {
		t.Skip("set BROWSER_CAPTURE_NATIVE_TEST=1 (and DISPLAY to a private X server)")
	}
	devs, err := Devices()
	if err != nil {
		t.Fatalf("Devices: %v", err)
	}
	for _, d := range devs {
		t.Logf("device %v %q default=%v formats=%d", d.Kind, d.Label, d.Default, len(d.Formats))
	}
	cancel := WatchDevices(func() {})
	cancel()
	sc, err := ScreenCapture(nil)
	if err != nil {
		t.Fatalf("ScreenCapture: %v", err)
	}
	srcs, err := sc.Sources()
	if err != nil || len(srcs) == 0 {
		t.Fatalf("sources %v %v", srcs, err)
	}
	t.Logf("sources %+v", srcs)
	vc, err := sc.Open(srcs[0].ID, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan VideoFormat, 1)
	vc.Start(func(f *RawFrame) {
		if err := f.Validate(); err != nil {
			t.Error(err)
		}
		select {
		case got <- f.Format:
		default:
		}
	})
	select {
	case f := <-got:
		t.Logf("frame %v", f)
	case <-time.After(5 * time.Second):
		t.Fatal("no frame within 5 s")
	}
	vc.Close()
	<-vc.Done()
}
