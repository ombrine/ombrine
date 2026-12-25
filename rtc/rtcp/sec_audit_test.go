package rtcp

import (
	"encoding/binary"
	"runtime"
	"testing"
)

// TestSecCompoundTWCCNoPreallocAmplification verifies that a small compound
// RTCP datagram containing many truncated TransportCC packets claiming a large
// packet_status_count does not trigger megabytes of pre-allocation.
func TestSecCompoundTWCCNoPreallocAmplification(t *testing.T) {
	// Build 64 truncated 20-byte TransportCC packets (1280 bytes total).
	var compound []byte
	for i := 0; i < 64; i++ {
		pkt := make([]byte, 20)
		pkt[0] = 0x80 | FmtTransportCC
		pkt[1] = TypeRTPFB
		binary.BigEndian.PutUint16(pkt[2:], 4) // 4 words = 16-byte body, 0 chunk bytes
		// body[10:12] = packet_status_count = MaxTCCPackets (16384)
		binary.BigEndian.PutUint16(pkt[4+10:], MaxTCCPackets)
		compound = append(compound, pkt...)
	}

	// Warm up once, then measure allocations over 10 parses.
	_ = UnmarshalLimit(compound, 64, func(Packet) {})
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	const iters = 10
	for i := 0; i < iters; i++ {
		_ = UnmarshalLimit(compound, 64, func(Packet) {})
	}
	runtime.ReadMemStats(&after)
	perCall := (after.TotalAlloc - before.TotalAlloc) / iters
	// Unpatched code allocates ~9.4 MiB per 1280-byte compound packet.
	if perCall > 64<<10 {
		t.Fatalf("compound truncated TWCC allocated %d bytes per 1280-byte packet (amplification DoS)", perCall)
	}
}
