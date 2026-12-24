package mediahelper

import (
	"fmt"

	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// disableBackends replaces platform codec backends with disabled stand-ins
// on builds that have no media helper (-tags nogpu, unsupported Linux
// architectures) so native codecs never run unsandboxed in the browser
// process unless the explicit, unsafe BROWSER_MEDIA_HELPER=0 switch is set.
func disableBackends(names []string, android bool) {
	if optOut() && !android {
		inProcess("BROWSER_MEDIA_HELPER=0, unsafe")
		logf("mediahelper: BROWSER_MEDIA_HELPER=0: hardware video codecs run inside the browser process (unsafe)")
		return
	}
	for _, n := range names {
		hw.Replace(offBackend(n))
	}
	if android {
		return
	}
	mu.Lock()
	if client == nil {
		mode = "off (this build has no media helper)"
	}
	mu.Unlock()
}

// offBackend stands in for a platform backend that may not run in the
// browser process: it reports no capability and opens nothing.
type offBackend string

var errNoHelperBuild = fmt.Errorf("%w: this build has no media helper", video.ErrUnsupported)

func (b offBackend) Name() string                                    { return string(b) }
func (b offBackend) Probe() ([]hw.Capability, error)                 { return nil, errNoHelperBuild }
func (b offBackend) NewEncoder(hw.Capability) (video.Encoder, error) { return nil, errNoHelperBuild }
func (b offBackend) NewDecoder(hw.Capability, hw.DecoderConfig) (hw.Decoder, error) {
	return nil, errNoHelperBuild
}
