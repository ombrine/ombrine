package avif

import (
	"encoding/binary"

	"browser/imagecodec/internal/common"
)

// ISOBMFF box reading (ISO/IEC 14496-12 section 4.2). Boxes are read from
// in-memory byte slices; a box never extends beyond its parent. Every
// reader is bounded by the bytes it is given, so no count field from the
// file can cause an allocation larger than the input.

// The parser never recurses: it descends only along fixed paths
// (meta/iprp/ipco, moov/trak/mdia/minf/stbl/stsd/av01), so nesting depth
// is bounded by construction.

// box is one parsed box header with its payload (the bytes after the
// header, extended type included for 'uuid').
type box struct {
	typ     [4]byte
	payload []byte
	// truncated is set when the box header claims more bytes than its
	// parent holds; payload then holds what is available.
	truncated bool
}

func (b box) is(t string) bool { return string(b.typ[:]) == t }

// boxIter walks the sibling boxes in a byte slice.
type boxIter struct {
	b   []byte
	err error
	// truncated reports that the last box was cut short by the end of
	// the data (as opposed to malformed).
	truncated bool
}

// next returns the next box. ok is false at the end of the data or on an
// error (it.err set, or it.truncated for a box cut short; in the latter
// case the partial box is still returned with ok true once, with
// box.truncated set, so callers that only need its beginning may use it).
func (it *boxIter) next() (bx box, ok bool) {
	if it.err != nil || it.truncated || len(it.b) == 0 {
		return box{}, false
	}
	b := it.b
	if len(b) < 8 {
		it.truncated = true
		return box{}, false
	}
	size := uint64(binary.BigEndian.Uint32(b))
	copy(bx.typ[:], b[4:8])
	hdr := uint64(8)
	switch size {
	case 0: // extends to the end of the enclosing container
		size = uint64(len(b))
	case 1:
		if len(b) < 16 {
			it.truncated = true
			return box{}, false
		}
		size = binary.BigEndian.Uint64(b[8:])
		hdr = 16
	}
	if size < hdr {
		it.err = common.Errorf(common.ErrFormat, "avif: box %q size %d smaller than its header", bx.typ[:], size)
		return box{}, false
	}
	if size > uint64(len(b)) {
		it.truncated = true
		bx.payload = b[hdr:]
		bx.truncated = true
		it.b = nil
		return bx, true
	}
	bx.payload = b[hdr:size]
	it.b = b[size:]
	return bx, true
}

// reader is a big-endian cursor over a box payload. Reads past the end set
// bad and return zero; callers check bad (or ok()) once after a group of
// reads.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) ok() bool  { return !r.bad }
func (r *reader) left() int { return len(r.b) }

func (r *reader) u8() uint8 {
	if len(r.b) < 1 {
		r.bad = true
		r.b = nil
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *reader) u16() uint16 {
	if len(r.b) < 2 {
		r.bad = true
		r.b = nil
		return 0
	}
	v := binary.BigEndian.Uint16(r.b)
	r.b = r.b[2:]
	return v
}

func (r *reader) u32() uint32 {
	if len(r.b) < 4 {
		r.bad = true
		r.b = nil
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *reader) u64() uint64 {
	if len(r.b) < 8 {
		r.bad = true
		r.b = nil
		return 0
	}
	v := binary.BigEndian.Uint64(r.b)
	r.b = r.b[8:]
	return v
}

// uN reads an unsigned integer of n bytes (0, 4 or 8 as used by iloc; 2 is
// accepted too). n == 0 yields 0 without consuming input.
func (r *reader) uN(n int) uint64 {
	switch n {
	case 0:
		return 0
	case 2:
		return uint64(r.u16())
	case 4:
		return uint64(r.u32())
	case 8:
		return r.u64()
	}
	r.bad = true
	return 0
}

func (r *reader) skip(n int) {
	if n < 0 || len(r.b) < n {
		r.bad = true
		r.b = nil
		return
	}
	r.b = r.b[n:]
}

func (r *reader) bytes(n int) []byte {
	if n < 0 || len(r.b) < n {
		r.bad = true
		r.b = nil
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

// fullBox reads the version and flags of a FullBox.
func (r *reader) fullBox() (version uint8, flags uint32) {
	v := r.u32()
	return uint8(v >> 24), v & 0xffffff
}

// cstring reads a NUL-terminated UTF-8 string. A missing terminator at the
// end of the payload is tolerated (some writers omit it).
func (r *reader) cstring() string {
	for i, c := range r.b {
		if c == 0 {
			s := string(r.b[:i])
			r.b = r.b[i+1:]
			return s
		}
	}
	s := string(r.b)
	r.b = nil
	return s
}
