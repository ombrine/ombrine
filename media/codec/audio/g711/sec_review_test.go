package g711

import (
	"errors"
	"testing"

	"browser/media"
)

// TestSecG711DecodeRejectsOversizeSample verifies Decode rejects payloads
// exceeding media.MaxSampleSize instead of allocating 4x len(s.Data).
func TestSecG711DecodeRejectsOversizeSample(t *testing.T) {
	d := NewDecoder(false)
	if err := d.Configure(nil, 8000, 1); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, media.MaxSampleSize+1)
	_, err := d.Decode(media.Sample{Data: big})
	if !errors.Is(err, media.ErrTooLarge) {
		t.Fatalf("Decode(MaxSampleSize+1): err=%v, want ErrTooLarge", err)
	}
}
