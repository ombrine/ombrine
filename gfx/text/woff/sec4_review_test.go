package woff

import (
	"encoding/binary"
	"runtime"
	"testing"
)

// FONT-3 [High]: WOFF2 collection sharing a large head table across many fonts
// with transformed glyf/loca tables must not copy head uncharged per font.
func TestSec4WOFF2SharedHeadCopyBounded(t *testing.T) {
	const nFonts = 80
	const headSize = 2 << 20 // 2 MiB zero-padded head table -> 160 MiB if copied per font
	// Empty transformed glyf payload (36-byte header, 0 glyphs)
	var glyfStream [36]byte
	binary.BigEndian.PutUint16(glyfStream[2:], 0) // numGlyphs = 0
	binary.BigEndian.PutUint16(glyfStream[4:], 0) // indexFormat = 0 (short loca)

	w := newBrotli()
	w.zeros(headSize) // table 0: shared head
	for i := 0; i < nFonts; i++ {
		w.raw(glyfStream[:]) // each font's own transformed glyf
	}

	var d w2dir
	d.add(1, 0, headSize) // knownTag 1 = 'head', plain
	for i := 0; i < nFonts; i++ {
		d.add(10, 0, 12, uint32(len(glyfStream))) // knownTag 10 = 'glyf', transformed (version 0)
		d.add(11, 0, 4, 0)                        // knownTag 11 = 'loca', transformed (version 0)
	}

	ttc := []byte{0, 1, 0, 0}
	ttc = append255(ttc, uint16(nFonts))
	for i := 0; i < nFonts; i++ {
		ttc = append255(ttc, 3)
		ttc = append(ttc, 0, 1, 0, 0)
		ttc = append255(ttc, 0)
		ttc = append255(ttc, uint16(1+2*i))
		ttc = append255(ttc, uint16(2+2*i))
	}
	in := woff2File("ttcf", 1+2*nFonts, d, ttc, w.finish())

	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_, _ = Decode(in)
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("WOFF2 collection (80 fonts sharing 2MiB head) allocated %d MiB", allocMiB)
	if allocMiB > 48 {
		t.Errorf("WOFF2 shared head copied per font: allocated %d MiB (> 48 MiB)", allocMiB)
	}
}
