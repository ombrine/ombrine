package platform

import (
	"errors"
	"testing"
	"time"

	"browser/platform/headless"
)

func TestFakeCaptureDispatch(t *testing.T) {
	clk := headless.NewManualClock(time.Unix(1e9, 0))
	set, err := UseFakeCapture(headless.CaptureOptions{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer SetCaptureBackend(nil)
	devs, err := Devices()
	if err != nil || len(devs) != 3 {
		t.Fatalf("devices %v %v", devs, err)
	}
	if _, err := OpenCamera("", VideoFormat{Width: -1}); !errors.Is(err, ErrCaptureFormat) {
		t.Fatalf("negative width: %v", err)
	}
	if _, err := OpenAudioInput(AudioCaptureConfig{Channels: 99}); !errors.Is(err, ErrCaptureFormat) {
		t.Fatalf("99 channels: %v", err)
	}
	m, err := OpenAudioInput(AudioCaptureConfig{SampleRate: 16000})
	if err != nil || m.Config().Frames != 160 {
		t.Fatalf("mic %v", err)
	}
	m.Close()
	if set.OpenCount(headless.FakeMicID) != 0 {
		t.Fatal("mic still open")
	}
	restore := SetCaptureBackend(noCapture{})
	if _, err := ScreenCapture(nil); !errors.Is(err, ErrNoCapture) {
		t.Fatalf("noCapture screen: %v", err)
	}
	restore()
	if sc, err := ScreenCapture(nil); err != nil || sc.SystemPicker() {
		t.Fatalf("fake screen: %v", err)
	}
}
