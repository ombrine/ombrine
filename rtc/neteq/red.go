package neteq

// RED (RFC 2198) for audio: a RED payload carries up to a few redundant
// encodings of earlier frames followed by the primary one.
//
//	redundant header: F=1 | block PT (7) | timestamp offset (14) | length (10)
//	primary header:   F=0 | block PT (7)
//
// The blocks follow the headers in the same order.

const maxREDBlocks = 8

type redBlock struct {
	pt       uint8
	tsOffset uint32
	length   int
	data     []byte
}

// parseRED splits a RED payload; blocks alias b. ok is false for a
// malformed payload (headers past the end, lengths overrunning, too many
// blocks).
func parseRED(b []byte, out *[maxREDBlocks]redBlock) (n int, ok bool) {
	var hdr [maxREDBlocks]redBlock
	nh := 0
	p := 0
	for {
		if p >= len(b) || nh >= maxREDBlocks {
			return 0, false
		}
		if b[p]&0x80 == 0 { // primary: one-byte header
			hdr[nh] = redBlock{pt: b[p] & 0x7f}
			nh++
			p++
			break
		}
		if p+4 > len(b) {
			return 0, false
		}
		hdr[nh] = redBlock{
			pt:       b[p] & 0x7f,
			tsOffset: uint32(b[p+1])<<6 | uint32(b[p+2])>>2,
			length:   int(b[p+2]&3)<<8 | int(b[p+3]),
		}
		nh++
		p += 4
	}
	for i := 0; i < nh-1; i++ {
		l := hdr[i].length
		if p+l > len(b) {
			return 0, false
		}
		hdr[i].data = b[p : p+l]
		p += l
	}
	hdr[nh-1].data = b[p:]
	*out = hdr
	return nh, true
}
