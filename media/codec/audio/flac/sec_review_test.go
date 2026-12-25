package flac

import (
	"errors"
	"testing"

	"browser/media"
)

// TestSecFLACDecodeRejectsOversizeSample verifies Decode rejects payloads
// exceeding media.MaxSampleSize.
func TestSecFLACDecodeRejectsOversizeSample(t *testing.T) {
	d := NewDecoder()
	// Minimal 34-byte STREAMINFO: 44100 Hz, 1 ch, 16 bps, block 4096.
	si := make([]byte, 34)
	si[0], si[1] = 0x10, 0x00 // min block 4096
	si[2], si[3] = 0x10, 0x00 // max block 4096
	// sample rate 44100 (20 bits) | ch-1=0 (3 bits) | bps-1=15 (5 bits)
	// 44100 = 0x0AC44 -> bytes 10,11,12(high nibble)
	si[10] = 0x0A
	si[11] = 0xC4
	si[12] = 0x40 | 0x00 | 0x00 // rate low 4 bits=4, ch=0, bps high bit=0
	si[13] = 0xF0               // bps low 4 bits=15
	if err := d.Configure(si, 44100, 1); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	big := make([]byte, media.MaxSampleSize+1)
	_, err := d.Decode(media.Sample{Data: big})
	if !errors.Is(err, media.ErrTooLarge) {
		t.Fatalf("Decode(MaxSampleSize+1): err=%v, want ErrTooLarge", err)
	}
}
