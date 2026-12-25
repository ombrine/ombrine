package g722

import (
	"errors"
	"testing"

	"browser/media"
)

// TestSecG722DecodeRejectsOversizeSample verifies AudioDecoder.Decode rejects
// payloads exceeding media.MaxSampleSize instead of allocating 8x len(s.Data).
func TestSecG722DecodeRejectsOversizeSample(t *testing.T) {
	var d AudioDecoder
	if err := d.Configure(nil, 16000, 1); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, media.MaxSampleSize+1)
	_, err := d.Decode(media.Sample{Data: big})
	if !errors.Is(err, media.ErrTooLarge) {
		t.Fatalf("Decode(MaxSampleSize+1): err=%v, want ErrTooLarge", err)
	}
}
