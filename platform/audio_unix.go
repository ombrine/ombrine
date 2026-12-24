//go:build !windows && !darwin

package platform

import (
	"fmt"

	"browser/internal/androidenv"
	"browser/platform/internal/hostsvc"
	"browser/platform/pulse"
)

// OpenAudio opens a playback stream on the PulseAudio native protocol
// server ($PULSE_SERVER, else $XDG_RUNTIME_DIR/pulse/native; PipeWire's
// pipewire-pulse serves the same socket). Without a reachable server it
// returns an error wrapping ErrNoAudio. Under the Android shell the
// stream is the shell's AudioTrack (platform/android, through hostsvc);
// PulseAudio is never tried there.
func OpenAudio(c AudioConfig) (AudioStream, error) {
	if h := hostsvc.Get(); h != nil && h.Audio != nil {
		return h.Audio(c)
	}
	if androidenv.Active() {
		return nil, fmt.Errorf("%w (Android shell not connected)", ErrNoAudio)
	}
	s, err := pulse.Open(c)
	if err != nil {
		return nil, err
	}
	return s, nil
}
