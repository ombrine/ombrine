package mediahelper

import (
	"errors"
	"testing"

	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// TestDisableBackendsBlocksInProcessCodecs verifies that builds without a
// media helper (-tags nogpu on Linux, macOS, Windows) replace platform
// backends with disabled stand-ins rather than running native codecs in the
// browser process.
func TestDisableBackendsBlocksInProcessCodecs(t *testing.T) {
	t.Setenv("BROWSER_MEDIA_HELPER", "")
	const name = "test-nogpu-backend"
	disableBackends([]string{name}, false)
	be := offBackend(name)
	if _, err := be.Probe(); !errors.Is(err, video.ErrUnsupported) {
		t.Fatalf("Probe err = %v, want ErrUnsupported", err)
	}
	if _, err := be.NewDecoder(hw.Capability{}, hw.DecoderConfig{}); !errors.Is(err, video.ErrUnsupported) {
		t.Fatalf("NewDecoder err = %v, want ErrUnsupported", err)
	}
	if _, err := be.NewEncoder(hw.Capability{}); !errors.Is(err, video.ErrUnsupported) {
		t.Fatalf("NewEncoder err = %v, want ErrUnsupported", err)
	}
}
