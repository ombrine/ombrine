package ogg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"

	"browser/media"
)

// Page layout (RFC 3533 section 6).
const (
	headerSize  = 27
	maxPageSize = headerSize + 255 + 255*255
	flagCont    = 0x01
	flagBOS     = 0x02
	flagEOS     = 0x04
)

var crcTable = func() (t [256]uint32) {
	for i := range t {
		r := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if r&0x80000000 != 0 {
				r = r<<1 ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return
}()

func crcUpdate(crc uint32, b []byte) uint32 {
	for _, c := range b {
		crc = crc<<8 ^ crcTable[byte(crc>>24)^c]
	}
	return crc
}

// pageCRC computes the page checksum with the CRC field taken as zero.
func pageCRC(p []byte) uint32 {
	crc := crcUpdate(0, p[:22])
	crc = crcUpdate(crc, []byte{0, 0, 0, 0})
	return crcUpdate(crc, p[26:])
}

// page is one parsed Ogg page; segs and body alias the reader's buffer
// and are valid until the next read.
type page struct {
	off     int64
	size    int
	flags   byte
	granule int64
	serial  uint32
	seq     uint32
	segs    []byte
	body    []byte
}

var errBadPage = errors.New("ogg: bad page")

// reader caches a window of the source.
type reader struct {
	src media.Source
	off int64
	buf []byte
}

// get returns up to n bytes at off: all n with a nil error, otherwise
// what is available with media.ErrNeedMore (not received yet) or io.EOF
// (end of a complete source). The slice is valid until the next get.
func (r *reader) get(off int64, n int) ([]byte, error) {
	if off < 0 || n < 0 {
		return nil, media.ErrInvalid
	}
	if off >= r.off && off+int64(n) <= r.off+int64(len(r.buf)) {
		s := r.buf[off-r.off:]
		return s[:n], nil
	}
	size := max(n, 2*maxPageSize)
	if avail, _ := r.src.Size(); avail > off && avail-off < int64(size) {
		size = max(n, int(avail-off))
	}
	if cap(r.buf) < size {
		r.buf = make([]byte, size)
	}
	b := r.buf[:size]
	k, err := r.src.ReadAt(b, off)
	if k < 0 || k > size {
		k = 0
	}
	r.off, r.buf = off, b[:k]
	if k >= n {
		return r.buf[:n], nil
	}
	if err == nil || err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	if errors.Is(err, media.ErrNeedMore) {
		return r.buf, media.ErrNeedMore
	}
	if _, complete := r.src.Size(); !complete && errors.Is(err, io.EOF) {
		return r.buf, media.ErrNeedMore
	}
	return r.buf, err
}

// readPage parses the page at off. Errors: media.ErrNeedMore, io.EOF (no
// complete page before the end of a complete source) or errBadPage.
func (r *reader) readPage(off int64) (page, error) {
	p, _, err := r.readPageBudget(off)
	return p, err
}

func (r *reader) readPageBudget(off int64) (page, int, error) {
	var p page
	h, err := r.get(off, headerSize)
	if err != nil {
		if len(h) >= 4 && string(h[:4]) != "OggS" {
			return p, 0, errBadPage
		}
		return p, 0, err
	}
	if string(h[:4]) != "OggS" || h[4] != 0 {
		return p, 0, errBadPage
	}
	nseg := int(h[26])
	h, err = r.get(off, headerSize+nseg)
	if err != nil {
		return p, 0, err
	}
	body := 0
	for _, s := range h[headerSize:] {
		body += int(s)
	}
	total := headerSize + nseg + body
	b, err := r.get(off, total)
	if err != nil {
		return p, 0, err
	}
	if binary.LittleEndian.Uint32(b[22:]) != pageCRC(b) {
		return p, total, errBadPage
	}
	p = page{
		off:     off,
		size:    total,
		flags:   b[5],
		granule: int64(binary.LittleEndian.Uint64(b[6:])),
		serial:  binary.LittleEndian.Uint32(b[14:]),
		seq:     binary.LittleEndian.Uint32(b[18:]),
		segs:    b[headerSize : headerSize+nseg],
		body:    b[headerSize+nseg:],
	}
	return p, total, nil
}

// maxResyncCRC bounds total bytes hashed across failed CRC checks in one
// nextPage call so repeated false "OggS\x00" capture patterns cannot cause
// quadratic CRC-32 CPU exhaustion.
const maxResyncCRC = 4 << 20

// scanChunk is how much nextPage examines per read while resyncing.
const scanChunk = 64 << 10

// nextPage finds the first valid page starting at or after off, examining
// at most limit bytes. It returns io.EOF when the source ends first,
// media.ErrNeedMore when it ends at the bytes received so far (resume
// position in *resume) and errBadPage when limit was reached.
func (r *reader) nextPage(off, limit int64, resume *int64) (page, error) {
	end := off + limit
	crcSpent := int64(0)
	for off < end {
		b, err := r.get(off, scanChunk)
		if len(b) < 4 {
			if err == nil {
				err = io.EOF
			}
			if resume != nil {
				*resume = off
			}
			return page{}, err
		}
		i := bytes.Index(b, []byte("OggS"))
		if i < 0 {
			off += int64(len(b) - 3)
			if err != nil && len(b) < scanChunk {
				if resume != nil {
					*resume = off
				}
				return page{}, err
			}
			continue
		}
		p, hashed, perr := r.readPageBudget(off + int64(i))
		switch {
		case perr == nil:
			return p, nil
		case errors.Is(perr, errBadPage), errors.Is(perr, io.EOF):
			if hashed > 0 {
				crcSpent += int64(hashed)
				if crcSpent >= maxResyncCRC {
					return page{}, errBadPage
				}
			}
			// Not a page, or a false capture pattern claiming bytes past
			// the end of the resource: keep scanning.
			off += int64(i) + 1
		default:
			// Incomplete page at the end of what we have.
			if resume != nil {
				*resume = off + int64(i)
			}
			return page{}, perr
		}
	}
	return page{}, errBadPage
}
