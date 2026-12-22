// Package otvar implements OpenType font variations (font-variation-settings)
// for TrueType-flavoured variable fonts: fvar axes and named instances,
// avar (v1 segment maps and v2 variation-store mappings), coordinate
// normalization, the ItemVariationStore and DeltaSetIndexMap structures,
// HVAR advance deltas, MVAR metric deltas, and a glyf/loca outline loader
// that applies gvar tuple variations (shared tuples, intermediate regions,
// packed point numbers and deltas, IUP interpolation, composite component
// offsets and phantom points).
//
// All font data is untrusted: every read is bounds-checked, work is
// budgeted, and public entry points recover from panics. Malformed
// variation data degrades to "no variation" (the default outline or
// metric) rather than failing.
//
// Coordinates: design coordinates are in font units with y pointing up,
// as stored in the font. Normalized coordinates are float64 values in
// [-1, 1], one per fvar axis in fvar order, quantized to F2Dot14 (1/16384)
// as the specification requires.
package otvar

import (
	"errors"
	"math"
)

var (
	errBad    = errors.New("otvar: malformed table")
	errBudget = errors.New("otvar: work budget exceeded")
)

func be16(b []byte, off int) uint16 {
	if off < 0 || off > len(b)-2 {
		return 0
	}
	return uint16(b[off])<<8 | uint16(b[off+1])
}

func be32(b []byte, off int) uint32 {
	if off < 0 || off > len(b)-4 {
		return 0
	}
	return uint32(b[off])<<24 | uint32(b[off+1])<<16 | uint32(b[off+2])<<8 | uint32(b[off+3])
}

// has reports whether b[off:off+n] is in range.
func has(b []byte, off, n int) bool {
	return off >= 0 && n >= 0 && off <= len(b) && n <= len(b)-off
}

func f2dot14(v uint16) float64 { return float64(int16(v)) / 16384 }

func fixed1616(v uint32) float64 { return float64(int32(v)) / 65536 }

// quantize rounds a normalized coordinate to F2Dot14 precision.
func quantize(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return math.Round(v*16384) / 16384
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// sub returns b[off:] or nil if off is out of range (off == 0 is valid).
func sub(b []byte, off int) []byte {
	if off < 0 || off > len(b) {
		return nil
	}
	return b[off:]
}

// rethrowPanics makes recovered panics fatal again (set by tests, so that
// bounds bugs are found rather than hidden by the recover safety net).
var rethrowPanics bool

func caught(r any) {
	if rethrowPanics {
		panic(r)
	}
}
