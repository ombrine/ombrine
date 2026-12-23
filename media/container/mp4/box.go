package mp4

import (
	"encoding/binary"
	"errors"
	"fmt"

	"browser/media"
)

// fourcc packs a four-character box or codec type.
func fourcc(s string) uint32 {
	return uint32(s[0])<<24 | uint32(s[1])<<16 | uint32(s[2])<<8 | uint32(s[3])
}

func fourccString(t uint32) string {
	b := [4]byte{byte(t >> 24), byte(t >> 16), byte(t >> 8), byte(t)}
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b[:])
}

var (
	typFtyp = fourcc("ftyp")
	typStyp = fourcc("styp")
	typMoov = fourcc("moov")
	typMoof = fourcc("moof")
	typMdat = fourcc("mdat")
	typSidx = fourcc("sidx")
	typMfra = fourcc("mfra")
	typUUID = fourcc("uuid")
)

// errInvalid wraps media.ErrInvalid with a description.
func errInvalid(format string, args ...any) error {
	return fmt.Errorf("mp4: %w: %s", media.ErrInvalid, fmt.Sprintf(format, args...))
}

func errTooLarge(format string, args ...any) error {
	return fmt.Errorf("mp4: %w: %s", media.ErrTooLarge, fmt.Sprintf(format, args...))
}

var errTruncated = errors.New("truncated box")

// boxHeader parses a box header at the start of b. size is the total box
// size including the header; size == -1 means "extends to the end of the
// enclosing container / file" (size field 0). hdr is the header length
// (8, 16, or +16 for uuid boxes, whose user type is skipped).
// It returns errTruncated when b is shorter than the header.
func boxHeader(b []byte) (typ uint32, size int64, hdr int, err error) {
	if len(b) < 8 {
		return 0, 0, 0, errTruncated
	}
	s32 := binary.BigEndian.Uint32(b)
	typ = binary.BigEndian.Uint32(b[4:])
	hdr = 8
	switch s32 {
	case 0:
		size = -1
	case 1:
		if len(b) < 16 {
			return 0, 0, 0, errTruncated
		}
		s64 := binary.BigEndian.Uint64(b[8:])
		if s64 > 1<<62 {
			return 0, 0, 0, errInvalid("box %s: size %d", fourccString(typ), s64)
		}
		size = int64(s64)
		hdr = 16
	default:
		size = int64(s32)
	}
	if typ == typUUID {
		if len(b) < hdr+16 {
			return 0, 0, 0, errTruncated
		}
		hdr += 16
	}
	if size >= 0 && size < int64(hdr) {
		return 0, 0, 0, errInvalid("box %s: size %d smaller than its header", fourccString(typ), size)
	}
	return typ, size, hdr, nil
}

// boxIter walks the child boxes of an in-memory container payload.
type boxIter struct {
	b   []byte
	err error
	typ uint32
	// payload of the current box
	data []byte
}

// next advances to the next box. It returns false at the end or on a
// malformed box (err is set then). Trailing bytes shorter than a box
// header (padding) end the iteration without an error.
func (it *boxIter) next() bool {
	if it.err != nil || len(it.b) < 8 {
		return false
	}
	typ, size, hdr, err := boxHeader(it.b)
	if err != nil {
		if err == errTruncated {
			return false
		}
		it.err = err
		return false
	}
	if size < 0 {
		size = int64(len(it.b))
	}
	if size > int64(len(it.b)) {
		it.err = errInvalid("box %s: size %d exceeds its container (%d bytes left)", fourccString(typ), size, len(it.b))
		return false
	}
	it.typ = typ
	it.data = it.b[hdr:size]
	it.b = it.b[size:]
	return true
}

// child returns the payload of the first child box of type t in b.
func child(b []byte, t uint32) ([]byte, bool) {
	it := boxIter{b: b}
	for it.next() {
		if it.typ == t {
			return it.data, true
		}
	}
	return nil, false
}

// reader is a bounds-checked big-endian reader over a byte slice. Reads
// past the end set err and return zero; callers check err once.
type reader struct {
	b   []byte
	off int
	err bool
}

func (r *reader) left() int { return len(r.b) - r.off }

func (r *reader) need(n int) bool {
	if r.err || n < 0 || r.off+n > len(r.b) || r.off+n < r.off {
		r.err = true
		return false
	}
	return true
}

func (r *reader) u8() uint8 {
	if !r.need(1) {
		return 0
	}
	v := r.b[r.off]
	r.off++
	return v
}

func (r *reader) u16() uint16 {
	if !r.need(2) {
		return 0
	}
	v := binary.BigEndian.Uint16(r.b[r.off:])
	r.off += 2
	return v
}

func (r *reader) u24() uint32 {
	if !r.need(3) {
		return 0
	}
	v := uint32(r.b[r.off])<<16 | uint32(r.b[r.off+1])<<8 | uint32(r.b[r.off+2])
	r.off += 3
	return v
}

func (r *reader) u32() uint32 {
	if !r.need(4) {
		return 0
	}
	v := binary.BigEndian.Uint32(r.b[r.off:])
	r.off += 4
	return v
}

func (r *reader) u64() uint64 {
	if !r.need(8) {
		return 0
	}
	v := binary.BigEndian.Uint64(r.b[r.off:])
	r.off += 8
	return v
}

func (r *reader) skip(n int) {
	if r.need(n) {
		r.off += n
	}
}

func (r *reader) bytes(n int) []byte {
	if !r.need(n) {
		return nil
	}
	v := r.b[r.off : r.off+n]
	r.off += n
	return v
}

func (r *reader) rest() []byte {
	if r.err {
		return nil
	}
	v := r.b[r.off:]
	r.off = len(r.b)
	return v
}

// fullBox reads the version and flags of a FullBox.
func (r *reader) fullBox() (version uint8, flags uint32) {
	v := r.u32()
	return uint8(v >> 24), v & 0xffffff
}
