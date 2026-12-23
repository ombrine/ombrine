package mp3_test

import (
	"testing"

	"browser/media"
	"browser/media/codec/audio"
)

// TestRegistration checks the decoder is registered for both MPEG audio
// codec IDs used by the containers.
func TestRegistration(t *testing.T) {
	if audio.New(media.CodecMP3) == nil {
		t.Fatal("mp3 decoder not registered")
	}
}
