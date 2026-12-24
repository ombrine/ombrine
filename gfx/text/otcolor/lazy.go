package otcolor

import "io"

// Lazily read tables: the bitmap data of a large system color font (Apple
// Color Emoji is about 192 MB, nearly all of it sbix) stays in the font
// file and is read per glyph through an io.ReaderAt (ParseSbixAt,
// ParseCBDTAt). Only the table header, the strike offset arrays (sbix) or
// the CBLC index are kept in memory. Every offset is checked against the
// table size before reading, and a short read (the file changed under us)
// is a missing glyph, never a panic.

// MaxLazyGlyphBytes bounds one glyph record read from a lazy table.
const MaxLazyGlyphBytes = 4 << 20

// maxLazyStrikes bounds the strikes kept by ParseSbixAt (each keeps its
// offset array, up to 256 KiB, in memory).
const maxLazyStrikes = 32

// lazySource is a table stored outside memory.
type lazySource struct {
	r    io.ReaderAt
	size int64
}

// read returns n bytes at off, or nil when the range is outside the table,
// too large or cannot be read completely.
func (s *lazySource) read(off, n int64) []byte {
	if s == nil || off < 0 || n < 0 || n > MaxLazyGlyphBytes || off > s.size || n > s.size-off {
		return nil
	}
	b := make([]byte, n)
	got, err := s.r.ReadAt(b, off)
	if got != int(n) || (err != nil && err != io.EOF) {
		return nil
	}
	return b
}
