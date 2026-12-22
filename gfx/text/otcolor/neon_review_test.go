package otcolor

// Regression tests for the independent (Neon) review findings; see the
// "font parsers: independent review (Neon)" section of gfx/TODO.md.
// NEON_WRITE_SEEDS=1 regenerates the matching fuzz corpus files in
// testdata/fuzz.

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func writeSeed(t *testing.T, fuzz, name string, data []byte) {
	t.Helper()
	if os.Getenv("NEON_WRITE_SEEDS") != "1" {
		return
	}
	dir := filepath.Join("testdata", "fuzz", fuzz)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := "go test fuzz v1\n[]byte(" + strconv.Quote(string(data)) + ")\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// cpalAliased builds a CPAL v0 table with numPalettes palettes of
// numEntries entries, numRecords color records, every palette starting at
// record 0.
func cpalAliased(numEntries, numPalettes, numRecords int) []byte {
	recOff := 12 + 2*numPalettes
	b := make([]byte, recOff+4*numRecords)
	binary.BigEndian.PutUint16(b[2:], uint16(numEntries))
	binary.BigEndian.PutUint16(b[4:], uint16(numPalettes))
	binary.BigEndian.PutUint16(b[6:], uint16(numRecords))
	if numRecords > 0 {
		binary.BigEndian.PutUint32(b[8:], uint32(recOff))
	}
	for k := 0; k < numRecords; k++ {
		copy(b[recOff+4*k:], []byte{byte(k), byte(k >> 8), 0x40, 0xFF}) // BGRA
	}
	return b
}

// Finding 1: every palette got its own numEntries-sized copy, and
// numEntries was not checked against numRecords: a 524-byte table
// retained 64 MiB, a 256 KiB one with aliased palettes 64 MiB as well.
func TestNeonCPALHeapBlowup(t *testing.T) {
	alloc := func(b []byte) (p *CPAL, err error, n uint64) {
		var a, z runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&a)
		p, err = ParseCPAL(b)
		runtime.ReadMemStats(&z)
		return p, err, z.TotalAlloc - a.TotalAlloc
	}

	// Variant A: numEntries 65535 with no color records at all.
	a := cpalAliased(65535, 256, 0)
	writeSeed(t, "FuzzCPAL", "neon-cpal-no-records", a)
	if p, err, n := alloc(a); err == nil || n > 64<<10 {
		t.Errorf("variant A: err=%v palettes=%v, allocated %d KiB", err, p != nil, n>>10)
	}

	// Variant B: valid counts, 256 palettes aliasing all 65535 records.
	b := cpalAliased(65535, 256, 65535)
	p, err, n := alloc(b)
	if err != nil {
		t.Fatal(err)
	}
	if n > 2*uint64(len(b)) {
		t.Errorf("variant B: allocated %d KiB for a %d KiB table", n>>10, len(b)>>10)
	}
	if len(p.Palettes) != 256 || len(p.Palettes[255]) != 65535 {
		t.Fatalf("palettes %d × %d", len(p.Palettes), len(p.Palettes[255]))
	}
	if c, ok := p.Color(255, 0x1234); !ok || c.R != 0x40 || c.G != 0x12 || c.B != 0x34 || c.A != 0xFF {
		t.Errorf("Color(255, 0x1234) = %v %v", c, ok)
	}
	writeSeed(t, "FuzzCPAL", "neon-cpal-aliased", cpalAliased(600, 256, 600))

	// Palettes running past the record array are truncated; the missing
	// entries are absent, and appending to a palette cannot overwrite the
	// next one's colors.
	c := cpalAliased(4, 2, 6)
	binary.BigEndian.PutUint16(c[14:], 4) // palette 1 starts at record 4 of 6
	p, err = ParseCPAL(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Palettes[0]) != 4 || len(p.Palettes[1]) != 2 {
		t.Fatalf("palette lengths %d, %d", len(p.Palettes[0]), len(p.Palettes[1]))
	}
	if _, ok := p.Color(1, 2); ok {
		t.Error("Color(1, 2) past the records reported present")
	}
	_ = append(p.Palettes[0][:3], p.Palettes[0][0], p.Palettes[0][0])
	if p.Palettes[1][0].B != 4 {
		t.Error("append to a palette changed the next one")
	}
}

// Supplementary finding 2: u16/u24/u32 checked off+N > len(b), which wraps
// for off near MaxInt.
func TestNeonBoundsHelperWrap(t *testing.T) {
	b := make([]byte, 8)
	for _, off := range []int{math.MaxInt, math.MaxInt - 1, math.MaxInt - 2} {
		if _, ok := u16(b, off); ok {
			t.Errorf("u16 at %d", off)
		}
		if _, ok := u24(b, off); ok {
			t.Errorf("u24 at %d", off)
		}
		if _, ok := u32(b, off); ok {
			t.Errorf("u32 at %d", off)
		}
	}
}
