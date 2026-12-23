//go:build windows

package platform

import "browser/platform/windows"

// OpenAudio opens a WASAPI shared-mode playback stream on the default
// render device. It returns an error wrapping ErrNoAudio when there is
// no audio device or service (use headless.NewAudioStream then).
func OpenAudio(c AudioConfig) (AudioStream, error) {
	s, err := windows.OpenAudio(c)
	if err != nil {
		return nil, err
	}
	return s, nil
}
