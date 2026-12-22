// Package otcolor parses the OpenType color font tables: CPAL (palettes),
// COLR v0 (layered glyphs) and v1 (paint graphs), CBLC/CBDT (embedded PNG
// bitmaps) and sbix (Apple bitmap glyphs).
//
// Fonts are untrusted input: every read is bounds-checked, public entry
// points recover from panics, and graph traversal is bounded in depth and
// size. Parsers return errors instead of panicking.
package otcolor

import (
	"encoding/binary"
	"errors"
)

// ErrMalformed is returned for structurally invalid tables.
var ErrMalformed = errors.New("otcolor: malformed table")

// ErrLimit is returned when a graph exceeds the traversal limits.
var ErrLimit = errors.New("otcolor: limit exceeded")

// Limits on paint graphs (per base glyph).
const (
	MaxPaintDepth = 64
	MaxPaintNodes = 10000
)

func u8(b []byte, off int) (uint8, bool) {
	if off < 0 || off >= len(b) {
		return 0, false
	}
	return b[off], true
}

func u16(b []byte, off int) (uint16, bool) {
	if off < 0 || off > len(b)-2 {
		return 0, false
	}
	return binary.BigEndian.Uint16(b[off:]), true
}

func i16(b []byte, off int) (int16, bool) {
	v, ok := u16(b, off)
	return int16(v), ok
}

func u24(b []byte, off int) (uint32, bool) {
	if off < 0 || off > len(b)-3 {
		return 0, false
	}
	return uint32(b[off])<<16 | uint32(b[off+1])<<8 | uint32(b[off+2]), true
}

func u32(b []byte, off int) (uint32, bool) {
	if off < 0 || off > len(b)-4 {
		return 0, false
	}
	return binary.BigEndian.Uint32(b[off:]), true
}

// cursor reads sequential big-endian fields; any out-of-range read sets
// bad and returns zero.
type cursor struct {
	b   []byte
	off int
	bad bool
}

func (c *cursor) u8() uint8 {
	v, ok := u8(c.b, c.off)
	c.off++
	c.bad = c.bad || !ok
	return v
}

func (c *cursor) u16() uint16 {
	v, ok := u16(c.b, c.off)
	c.off += 2
	c.bad = c.bad || !ok
	return v
}

func (c *cursor) i16() int16 { return int16(c.u16()) }

func (c *cursor) u24() uint32 {
	v, ok := u24(c.b, c.off)
	c.off += 3
	c.bad = c.bad || !ok
	return v
}

func (c *cursor) u32() uint32 {
	v, ok := u32(c.b, c.off)
	c.off += 4
	c.bad = c.bad || !ok
	return v
}

// f2dot14 reads a 2.14 fixed-point number.
func (c *cursor) f2dot14() float64 { return float64(int16(c.u16())) / 16384 }

// fixed reads a 16.16 fixed-point number.
func (c *cursor) fixed() float64 { return float64(int32(c.u32())) / 65536 }

// sub returns b[off:] or nil when off is out of range.
func sub(b []byte, off int64) []byte {
	if off < 0 || off > int64(len(b)) {
		return nil
	}
	return b[off:]
}

// subLen returns b[off:off+n] or nil when out of range.
func subLen(b []byte, off, n int64) []byte {
	if off < 0 || n < 0 || off+n > int64(len(b)) {
		return nil
	}
	return b[off : off+n : off+n]
}
