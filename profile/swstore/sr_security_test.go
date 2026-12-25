package swstore

import (
	"encoding/binary"
	"testing"
)

// STG-27a: parseBodyKey must reject indices exceeding MaxResources (and never
// return a negative int on 32-bit platforms when bit 31 is set).
func TestSRParseBodyKeyRejectsHighBitIndex(t *testing.T) {
	k := make([]byte, 13)
	k[0] = keyBody
	binary.BigEndian.PutUint64(k[1:9], 1)
	binary.BigEndian.PutUint32(k[9:13], 0x80000000)
	_, idx, ok := parseBodyKey(k)
	if ok && (idx < 0 || idx >= MaxResources) {
		t.Fatalf("parseBodyKey accepted out-of-range/high-bit index %d", idx)
	}
}
