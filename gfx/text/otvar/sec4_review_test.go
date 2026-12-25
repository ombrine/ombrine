package otvar

import (
	"encoding/binary"
	"testing"
)

// FONT-7 [High]: gvar.deltas must charge budget for zero-scalar tuples.
func TestSec4GvarZeroScalarTuplesCharged(t *testing.T) {
	const axes = 64
	const tuples = 4095
	// Build a minimal gvarTable directly: 1 shared tuple of all-1.0 peaks,
	// 1 glyph referencing that shared tuple 4095 times; coords are all 0.0 -> scalar == 0.
	peak := make([]float64, axes)
	for i := range peak {
		peak[i] = 1.0
	}
	gd := make([]byte, 4+4*tuples)
	binary.BigEndian.PutUint16(gd[0:], tuples)
	binary.BigEndian.PutUint16(gd[2:], uint16(len(gd)))
	// Each tuple header: size=0, tidx=0 (shared tuple 0).
	// Build a minimal gvar table byte buffer:
	// header (20 bytes) + 2 long offsets (8 bytes) + glyphVariationData (gd)
	const hdrLen = 20
	dataOff := hdrLen + 8
	b := make([]byte, dataOff+len(gd))
	binary.BigEndian.PutUint16(b[0:], 1)    // majorVersion
	binary.BigEndian.PutUint16(b[4:], axes) // axisCount
	binary.BigEndian.PutUint16(b[12:], 1)   // glyphCount = 1
	binary.BigEndian.PutUint16(b[14:], 1)   // flags = long offsets
	binary.BigEndian.PutUint32(b[16:], uint32(dataOff))
	binary.BigEndian.PutUint32(b[20:], 0)
	binary.BigEndian.PutUint32(b[24:], uint32(len(gd)))
	copy(b[dataOff:], gd)
	g := &gvarTable{
		axisCount: axes,
		shared:    [][]float64{peak},
		b:         b,
		dataOff:   dataOff,
		glyphs:    1,
		long:      true,
	}
	orig := []Point{{X: 0, Y: 0}, {X: 10, Y: 0}, {X: 0, Y: 10}, {X: 0, Y: 0}, {X: 10, Y: 0}}
	dx := make([]float64, len(orig))
	dy := make([]float64, len(orig))
	coords := make([]float64, axes)
	budget := 10000
	err := g.deltas(0, coords, orig, []int{0}, dx, dy, &budget)
	t.Logf("gvar.deltas (4095 zero-scalar tuples x 64 axes): budget remaining=%d err=%v", budget, err)
	if err == nil && budget > 0 {
		t.Errorf("zero-scalar tuples were not charged to budget (remaining=%d)", budget)
	}
}
