//go:build darwin && !ios

package platform

import "browser/platform/darwin"

// OpenAudio opens an AudioQueue playback stream on the default output
// device. It returns an error wrapping ErrNoAudio when no output is
// available (use headless.NewAudioStream then). Unlike windows, this
// needs no GUI session and works without RunMain.
func OpenAudio(c AudioConfig) (AudioStream, error) {
	s, err := darwin.OpenAudio(c)
	if err != nil {
		return nil, err
	}
	return s, nil
}
