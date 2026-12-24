package ipptest

import (
	"encoding/binary"
	"runtime"
	"testing"
)

// A truncated stream whose header claims a big page fails without
// allocating the page.
func TestDecodePWGTruncatedNoUpfrontAlloc(t *testing.T) {
	hdr := make([]byte, 4+1796)
	copy(hdr, "RaS2")
	h := hdr[4:]
	copy(h, "PwgRaster")
	be := binary.BigEndian
	be.PutUint32(h[276:], 300)
	be.PutUint32(h[372:], 8192)
	be.PutUint32(h[376:], 8192)
	be.PutUint32(h[384:], 8)
	be.PutUint32(h[388:], 24)
	be.PutUint32(h[392:], 8192*3)
	be.PutUint32(h[400:], 19)
	in := append(hdr, 0, 0) // one line header + a run count, then truncated
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_, err := DecodePWG(in)
	runtime.ReadMemStats(&m2)
	if err == nil {
		t.Fatal("truncated stream decoded")
	}
	if a := m2.TotalAlloc - m1.TotalAlloc; a > 1<<20 {
		t.Fatalf("allocated %d bytes for a %d-byte input", a, len(in))
	}
}
