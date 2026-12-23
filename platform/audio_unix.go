//go:build !windows && !darwin

package platform

import "browser/platform/pulse"

// OpenAudio opens a playback stream on the PulseAudio native protocol
// server ($PULSE_SERVER, else $XDG_RUNTIME_DIR/pulse/native; PipeWire's
// pipewire-pulse serves the same socket). Without a reachable server it
// returns an error wrapping ErrNoAudio.
func OpenAudio(c AudioConfig) (AudioStream, error) {
	s, err := pulse.Open(c)
	if err != nil {
		return nil, err
	}
	return s, nil
}
