//go:build linux && !android && (!(amd64 || arm64) || nogpu)

package mediahelper

import (
	"os"
	"testing"
	"time"

	"browser/media/codec/video/hw"
	_ "browser/platform/v4l2m2m" // registers the in-process V4L2 backend, as hw/all does
)

// Builds without a media helper (-tags nogpu, other architectures) must not
// run platform codecs in the browser process: the V4L2 backend is replaced
// by a disabled stand-in, whatever the order of the packages' init.
func TestNoHelperBuildDisablesPlatformCodecs(t *testing.T) {
	if os.Getenv("BROWSER_MEDIA_HELPER") == "0" {
		t.Skip("BROWSER_MEDIA_HELPER=0 keeps codecs in the process on purpose")
	}
	if got := Status(); got != "off (this build has no media helper)" {
		t.Errorf("status %q", got)
	}
	found := false
	for _, r := range hw.ProbeResults(time.Second) {
		if r.Name == "v4l2m2m" || r.Name == "vaapi" {
			found = found || r.Name == "v4l2m2m"
			if len(r.Caps) != 0 || r.Err == nil {
				t.Errorf("%s: caps %v err %v, want none and an error", r.Name, r.Caps, r.Err)
			}
		}
	}
	if !found {
		t.Error("no v4l2m2m entry")
	}
	for _, c := range hw.Capabilities() {
		if c.Accel != hw.AccelGo {
			t.Errorf("platform capability %+v in a build without a media helper", c)
		}
	}
}
