package brotli

import (
	"runtime"
	"testing"
)

// Review finding #8: a tiny truncated compressed Brotli block claiming a 16 MiB
// meta-block must not pre-allocate 16 MiB before failing with ErrTruncated.
func TestSec4TruncatedCompressedBlockNoHugeAlloc(t *testing.T) {
	// WBITS=16 (0), ISLAST=1 (1), ISLASTEMPTY=0 (0), MNIBBLES=2 (01 -> 6 nibbles),
	// MLEN-1=0xFFFFFF (24 ones -> mlen=16 MiB), NBLTYPES L/I/D=1 (000),
	// NPOSTFIX=0 (00), NDIRECT=0 (0000), modes[0]=0 (00) => 40 bits (5 bytes), then EOF.
	payload := []byte{0xF2, 0xFF, 0xFF, 0x1F, 0x00}

	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_, err := Decode(payload, 16<<20)
	runtime.ReadMemStats(&m2)

	if err == nil {
		t.Fatalf("Decode(truncated 5-byte payload): err=nil, want error")
	}
	allocKiB := (m2.TotalAlloc - m1.TotalAlloc) >> 10
	t.Logf("truncated 5-byte compressed Brotli block: err=%v, allocated %d KiB", err, allocKiB)
	if allocKiB > 1024 {
		t.Errorf("truncated 5-byte compressed Brotli block pre-allocated %d KiB (> 1024 KiB)", allocKiB)
	}
}

type sec4BitWriter struct {
	buf   []byte
	acc   uint64
	nbits uint
}

func (w *sec4BitWriter) write(v uint64, n uint) {
	w.acc |= (v & (1<<n - 1)) << w.nbits
	w.nbits += n
	for w.nbits >= 8 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc >>= 8
		w.nbits -= 8
	}
}

func (w *sec4BitWriter) align() {
	if r := w.nbits % 8; r != 0 {
		w.write(0, 8-r)
	}
}

// buildZeroStream builds a valid RFC 7932 stream decompressing to n zero bytes
// (n >= 2119) using a single distance-1 back-reference copy.
func buildZeroStream(n int) []byte {
	var w sec4BitWriter
	w.write(0, 1) // WBITS 16
	mlen := uint64(n - 1)
	w.write(0, 1) // ISLAST=0
	w.write(2, 2) // MNIBBLES=6 (24 bits)
	w.write(mlen, 24)
	w.write(0, 1)    // compressed
	w.write(0, 3)    // 1 block type each for L, I, D
	w.write(0, 6)    // NPOSTFIX=0, NDIRECT=0
	w.write(0, 2)    // context mode 0
	w.write(0, 2)    // 1 tree each for L, D
	w.write(1, 2)    // literal code: simple
	w.write(0, 2)    // 1 symbol
	w.write(0, 8)    // 0x00
	w.write(1, 2)    // command code: simple
	w.write(0, 2)    // 1 symbol
	w.write(399, 10) // insert 1, copy 2118 + 24 extra bits
	w.write(1, 2)    // distance code: simple
	w.write(0, 2)    // 1 symbol
	w.write(16, 6)   // distance code 16 -> distance 1
	w.write(mlen-2118, 24)
	w.write(0, 1)
	w.write(1, 1) // ISLAST=1
	w.write(1, 1) // ISLASTEMPTY=1
	w.align()
	return w.buf
}

// Review-2 finding #2: valid highly-compressible streams must grow d.out with
// doubling (<= 2x allocation) rather than ~1.25x append churn (~5x allocation),
// while truncated post-prefix streams still avoid huge allocations.
func TestSec4LargeCompressedBlockBoundedAlloc(t *testing.T) {
	const outLen = 8 << 20
	src := buildZeroStream(outLen)

	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	got, err := Decode(src, outLen)
	runtime.ReadMemStats(&m2)
	if err != nil {
		t.Fatalf("Decode valid 8 MiB zero stream: %v", err)
	}
	if len(got) != outLen {
		t.Fatalf("Decode len = %d, want %d", len(got), outLen)
	}
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("valid %d-byte -> 8 MiB stream allocated %d MiB", len(src), allocMiB)
	if allocMiB > 18 {
		t.Errorf("allocated %d MiB for 8 MiB stream (> 18 MiB; slice-growth churn)", allocMiB)
	}

	// Truncating inside the command's 24-bit copyLen extra bits must fail
	// without allocating 8 MiB.
	trunc := src[:len(src)-3]
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_, err = Decode(trunc, outLen)
	runtime.ReadMemStats(&m2)
	if err == nil {
		t.Fatalf("Decode(truncated copyLen) = nil, want error")
	}
	truncKiB := (m2.TotalAlloc - m1.TotalAlloc) >> 10
	t.Logf("truncated post-prefix stream: err=%v, allocated %d KiB", err, truncKiB)
	if truncKiB > 512 {
		t.Errorf("truncated post-prefix stream allocated %d KiB (> 512 KiB)", truncKiB)
	}
}
