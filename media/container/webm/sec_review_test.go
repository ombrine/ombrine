package webm

import (
	"bytes"
	"testing"
	"time"

	"browser/media"
)

// TestSecWebMXiphLacing32BitOverflow verifies that a long run of 0xFF bytes in
// Xiph lacing cannot wrap int32 and panic in splitLaces on 32-bit platforms.
func TestSecWebMXiphLacing32BitOverflow(t *testing.T) {
	// 8,421,505 bytes of 0xFF -> sum = 2,147,483,775 (wraps int32 to -2,147,483,521).
	const nFF = 8421505
	b := make([]byte, 1+nFF+1)
	b[0] = 1 // count = 2 laces
	for i := 1; i <= nFF; i++ {
		b[i] = 0xff
	}
	b[1+nFF] = 0x00
	laces, err := splitLaces(b, 1)
	if err == nil {
		t.Fatalf("splitLaces accepted overflowing Xiph lace: %d laces", len(laces))
	}
}

type secSegHandler struct {
	tracks []media.Track
}

func (h *secSegHandler) InitSegment(ts []media.Track, _ time.Duration) error {
	h.tracks = append(h.tracks[:0], ts...)
	return nil
}
func (h *secSegHandler) Samples(_ []media.Sample) error { return nil }

// TestSecWebMPrivateNoBufferAlias verifies that CodecPrivate in SegmentParser
// does not alias the large SegmentParser receive buffer backing array.
func TestSecWebMPrivateNoBufferAlias(t *testing.T) {
	// Minimal WebM EBML header + Segment(unknown) + Info + Tracks(Opus, 19-byte CodecPrivate) + 1 MiB Void
	var ebml bytes.Buffer
	// EBML header: 1A 45 DF A3, size 7, DocType("webm") = 42 82 84 "webm"
	ebml.Write([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x87, 0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'})
	// Segment with unknown size
	ebml.Write([]byte{0x18, 0x53, 0x80, 0x67, 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	// Info: 15 49 A9 66, size 7, TimestampScale(1000000) = 2A D7 B1 83 0F 42 40
	ebml.Write([]byte{0x15, 0x49, 0xa9, 0x66, 0x87, 0x2a, 0xd7, 0xb1, 0x83, 0x0f, 0x42, 0x40})
	// TrackEntry:
	opusHead := make([]byte, 19)
	copy(opusHead, "OpusHead")
	opusHead[8] = 1
	opusHead[9] = 2
	var te bytes.Buffer
	te.Write([]byte{0xd7, 0x81, 0x01})
	te.Write([]byte{0x83, 0x81, 0x02})
	te.Write([]byte{0x86, 0x86})
	te.WriteString("A_OPUS")
	te.Write([]byte{0x63, 0xa2, byte(0x80 | len(opusHead))})
	te.Write(opusHead)
	var tracks bytes.Buffer
	tracks.Write([]byte{0xae, byte(0x80 | te.Len())})
	tracks.Write(te.Bytes())
	ebml.Write([]byte{0x16, 0x54, 0xae, 0x6b, byte(0x80 | tracks.Len())})
	ebml.Write(tracks.Bytes())
	// Append a 1 MiB Void element in the same Append() chunk so p.buf has >= 1 MiB capacity.
	const voidLen = 1 << 20
	ebml.Write([]byte{0xec, 0x10, 0x10, 0x00, 0x00}) // Void 1 MiB (4-byte VINT: 0x10100000)
	ebml.Write(make([]byte, voidLen))

	p := NewSegmentParser()
	h := &secSegHandler{}
	if err := p.Append(ebml.Bytes(), h); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if len(h.tracks) != 1 {
		t.Fatalf("want 1 track, got %d", len(h.tracks))
	}
	if cap(h.tracks[0].Config) > 4096 {
		t.Fatalf("Track.Config (len=%d) aliased SegmentParser buffer (cap=%d)", len(h.tracks[0].Config), cap(h.tracks[0].Config))
	}
	if len(p.h.tracks) > 0 && cap(p.h.tracks[0].t.Config) > 4096 {
		t.Fatalf("internal p.h.tracks[0].t.Config (len=%d) aliased SegmentParser buffer (cap=%d)", len(p.h.tracks[0].t.Config), cap(p.h.tracks[0].t.Config))
	}
}
