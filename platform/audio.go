package platform

import (
	"errors"

	"browser/platform/headless"
	"browser/platform/internal/ptypes"
)

// Audio output. OpenAudio (per-OS file: audio_unix.go PulseAudio native
// protocol, audio_windows.go WASAPI shared mode, audio_darwin.go
// AudioQueue) opens a playback stream; on ErrNoAudio callers use
// headless.NewAudioStream (silent, real-time clock) so A/V sync keeps
// working without a device.
type (
	AudioConfig = ptypes.AudioConfig
	AudioStream = ptypes.AudioStream
)

// Audio errors (see ptypes).
var (
	ErrNoAudio     = ptypes.ErrNoAudio
	ErrAudioClosed = ptypes.ErrAudioClosed
	ErrAudioLost   = ptypes.ErrAudioLost
	ErrAudioFormat = ptypes.ErrAudioFormat
)

// DefaultChannelMask returns the WAVE channel mask assumed for n channels
// when AudioConfig.ChannelMask is 0.
func DefaultChannelMask(n int) uint32 { return ptypes.DefaultChannelMask(n) }

// OpenAudioOrSilent opens a playback stream, falling back to a silent
// stream that consumes audio in real time when no audio output exists
// (as Chromium's fake audio sink does), so that playback and A/V sync
// still work. warn is non-nil when the fallback was used; the caller
// reports it once (console warning).
func OpenAudioOrSilent(c AudioConfig) (s AudioStream, warn error, err error) {
	s, err = OpenAudio(c)
	if err == nil {
		return s, nil, nil
	}
	if !errors.Is(err, ErrNoAudio) {
		return nil, nil, err
	}
	hs, herr := headless.NewAudioStream(c)
	if herr != nil {
		return nil, nil, herr
	}
	return hs, err, nil
}
