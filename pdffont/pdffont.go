package pdffont

import (
	"bytes"
	"errors"
	"math"

	"browser/gfx/text/sfnt"
)

// Limits. They are generous for real fonts and keep hostile ones bounded in
// time and memory.
const (
	// MaxFontSize caps the font program passed to any Parse function.
	MaxFontSize = 64 << 20
	// MaxGlyphs caps the CharStrings of a Type 1 font and the glyphs of a
	// CFF font.
	MaxGlyphs = 65536
	// MaxSubrs caps the Subrs array of a Type 1 font.
	MaxSubrs = 65536
	// MaxNameLen caps the bytes of a glyph or font name; longer names are
	// ignored (Type 1 CharStrings entries) or truncated (font names).
	MaxNameLen = 255
	// MaxCharstringOps is the per-glyph budget of executed Type 1
	// charstring tokens (operators and operands, subroutines and seac
	// components included).
	MaxCharstringOps = 50000
	// MaxSubrDepth caps charstring subroutine nesting.
	MaxSubrDepth = 10
	// MaxSegments caps the outline segments of one glyph.
	MaxSegments = 1 << 16
	// maxFDs caps the FDArray of a CID-keyed CFF font.
	maxFDs = 1024
)

// Errors. Glyph-level errors (ErrNotFound, ErrBudget, ErrFormat) affect only
// the glyph concerned.
var (
	ErrFormat      = errors.New("pdffont: malformed font")
	ErrUnsupported = errors.New("pdffont: unsupported font")
	ErrTooLarge    = errors.New("pdffont: font exceeds limits")
	ErrNotFound    = errors.New("pdffont: glyph not found")
	ErrBudget      = errors.New("pdffont: glyph exceeds processing budget")
	errInternal    = errors.New("pdffont: internal error")
)

// recoverErr turns a panic into errInternal. It must be deferred directly.
func recoverErr(err *error) {
	if r := recover(); r != nil {
		*err = errInternal
	}
}

// DefaultFontMatrix is the FontMatrix of fonts that do not specify one
// (1000 units per em).
var DefaultFontMatrix = [6]float64{0.001, 0, 0, 0.001, 0, 0}

// validMatrix reports whether m is finite and invertible enough to use.
func validMatrix(m [6]float64) bool {
	for _, v := range m {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e6 {
			return false
		}
	}
	det := m[0]*m[3] - m[1]*m[2]
	return det != 0 && !math.IsNaN(det) && !math.IsInf(det, 0)
}

// mulMatrix returns a·b: the transform applying a first, then b (both in
// PostScript [a b c d e f] form).
func mulMatrix(a, b [6]float64) [6]float64 {
	return [6]float64{
		a[0]*b[0] + a[1]*b[2],
		a[0]*b[1] + a[1]*b[3],
		a[2]*b[0] + a[3]*b[2],
		a[2]*b[1] + a[3]*b[3],
		a[4]*b[0] + a[5]*b[2] + b[4],
		a[4]*b[1] + a[5]*b[3] + b[5],
	}
}

// Format is a font program format detected by Sniff.
type Format int

const (
	FormatUnknown     Format = iota
	FormatType1              // Type 1 (PFA, PFB or PDF FontFile)
	FormatCFF                // bare CFF (FontFile3 /Type1C or /CIDFontType0C)
	FormatTrueType           // sfnt with TrueType outlines (or a TTC)
	FormatOpenTypeCFF        // sfnt 'OTTO' with CFF outlines
)

func (f Format) String() string {
	switch f {
	case FormatType1:
		return "Type1"
	case FormatCFF:
		return "CFF"
	case FormatTrueType:
		return "TrueType"
	case FormatOpenTypeCFF:
		return "OpenType-CFF"
	}
	return "unknown"
}

// Sniff guesses the format of a font program from its first bytes. PDF
// files often embed a font under the wrong FontFile key; the renderer can
// use Sniff to pick the right parser.
func Sniff(data []byte) Format {
	if len(data) >= 4 {
		switch string(data[:4]) {
		case "\x00\x01\x00\x00", "true", "ttcf":
			return FormatTrueType
		case "OTTO":
			return FormatOpenTypeCFF
		}
	}
	if len(data) >= 2 && data[0] == 0x80 && (data[1] == 1 || data[1] == 2) {
		return FormatType1 // PFB segment header
	}
	if len(data) >= 4 && data[0] == 1 && data[1] == 0 && data[2] >= 4 && data[3] >= 1 && data[3] <= 4 {
		return FormatCFF
	}
	head := data[:min(len(data), 1024)]
	if bytes.HasPrefix(head, []byte("%!")) || bytes.Contains(head, []byte("/FontName")) ||
		bytes.Contains(head, []byte("FontType")) {
		return FormatType1
	}
	return FormatUnknown
}

// rd is a bounds-checked big-endian reader over font bytes: out-of-range
// reads return 0 instead of panicking.
type rd []byte

func (r rd) has(off, n int) bool {
	return off >= 0 && n >= 0 && off <= len(r) && n <= len(r)-off
}

func (r rd) sub(off, n int) (rd, bool) {
	if !r.has(off, n) {
		return nil, false
	}
	return r[off : off+n : off+n], true
}

func (r rd) tail(off int) (rd, bool) {
	if off < 0 || off > len(r) {
		return nil, false
	}
	return r[off:len(r):len(r)], true
}

func (r rd) u8(off int) int {
	if off < 0 || off >= len(r) {
		return 0
	}
	return int(r[off])
}

func (r rd) u16(off int) int {
	if !r.has(off, 2) {
		return 0
	}
	return int(r[off])<<8 | int(r[off+1])
}

func (r rd) i16(off int) int { return int(int16(r.u16(off))) }

func (r rd) u32(off int) uint32 {
	if !r.has(off, 4) {
		return 0
	}
	return uint32(r[off])<<24 | uint32(r[off+1])<<16 | uint32(r[off+2])<<8 | uint32(r[off+3])
}

// u32i returns u32 as an int, clamped to MaxInt32 so offset arithmetic
// cannot overflow.
func (r rd) u32i(off int) int {
	v := r.u32(off)
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(v)
}

// offN reads an n-byte (1..4) unsigned big-endian offset.
func (r rd) offN(off, n int) int {
	if !r.has(off, n) {
		return -1
	}
	v := 0
	for i := 0; i < n; i++ {
		v = v<<8 | int(r[off+i])
	}
	return v
}

// copySegs returns a caller-owned copy of segs (nil for none).
func copySegs(segs []sfnt.Segment) []sfnt.Segment {
	if len(segs) == 0 {
		return nil
	}
	out := make([]sfnt.Segment, len(segs))
	copy(out, segs)
	return out
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
