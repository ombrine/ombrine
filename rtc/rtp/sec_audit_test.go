package rtp

import "testing"

// TestSecAV1MalformedPacketPreservesFragState verifies that a single malformed
// AV1 packet does not clobber d.seen/d.lastSeq/d.lastTS and abort an in-flight
// fragmented OBU.
func TestSecAV1MalformedPacketPreservesFragState(t *testing.T) {
	dp, err := NewDepacketizerLimits(CodecAV1, nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	d := dp.(*AV1Depacketizer)

	// Packet 1 (seq 10): start of fragmented OBU_FRAME (0x30) (Z=0, Y=1, W=1).
	p1 := []byte{0x50, 0x30, 0xaa, 0xbb}
	if _, err := d.Push(&Header{SequenceNumber: 10, Timestamp: 90000}, p1); err != nil {
		t.Fatalf("p1: %v", err)
	}
	if !d.inFrag {
		t.Fatalf("expected inFrag after p1")
	}

	// Malformed packet (seq 99, truncated LEB128 with W=0): must return error
	// WITHOUT overwriting lastSeq=10 or clearing inFrag.
	bad := []byte{0x00, 0xff}
	if _, err := d.Push(&Header{SequenceNumber: 99, Timestamp: 180000}, bad); err == nil {
		t.Fatalf("expected error on truncated LEB128 packet")
	}

	// Packet 2 (seq 11): continuation & end of fragmented OBU (Z=1, Y=0, W=1).
	p2 := []byte{0x90, 0xcc, 0xdd}
	info, err := d.Push(&Header{SequenceNumber: 11, Timestamp: 90000, Marker: true}, p2)
	if err != nil {
		t.Fatalf("p2: %v", err)
	}
	if len(info.Payload) == 0 {
		t.Fatalf("in-flight AV1 fragment was dropped by unrelated malformed packet")
	}
}
