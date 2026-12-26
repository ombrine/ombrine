//go:build ios

package platform

import (
	"fmt"

	"browser/platform/internal/hostsvc"
)

// OpenAudio uses the host service if registered, else reports ErrNoAudio
// (iOS v1 does not wire audio output).
func OpenAudio(c AudioConfig) (AudioStream, error) {
	if h := hostsvc.Get(); h != nil && h.Audio != nil {
		return h.Audio(c)
	}
	return nil, fmt.Errorf("%w (audio output not available on iOS)", ErrNoAudio)
}
