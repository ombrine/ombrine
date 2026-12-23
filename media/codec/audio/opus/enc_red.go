package opus

import "errors"

// RED (RFC 2198) packing for Opus, as Chromium sends it with the
// "red/48000/2" payload format (fmtp "111/111"): each RTP payload carries
// the current Opus packet plus up to Distance earlier ones, so a single
// lost packet is recovered from the next one. libwebrtc's
// AudioEncoderCopyRed uses a distance of 1 or 2.

// MaxREDDistance is the largest supported redundancy distance.
const MaxREDDistance = 4

const (
	redMaxTSOffset = 1<<14 - 1 // 14-bit timestamp offset
	redMaxBlockLen = 1<<10 - 1 // 10-bit block length
)

// ErrRED reports a malformed RED payload.
var ErrRED = errors.New("opus: malformed RED payload")

type redEntry struct {
	data [1275]byte
	n    int
	ts   uint32
}

// REDEncoder packs Opus packets into RED payloads. The zero value is not
// usable; use NewREDEncoder. Pack does not allocate.
type REDEncoder struct {
	pt       uint8
	distance int
	hist     [MaxREDDistance]redEntry // hist[0] is the most recent
	n        int
}

// NewREDEncoder returns a RED packer whose blocks carry the Opus payload
// type pt (0..127) with up to distance (0..MaxREDDistance) redundant
// packets.
func NewREDEncoder(pt uint8, distance int) *REDEncoder {
	return &REDEncoder{pt: pt & 0x7f, distance: max(0, min(MaxREDDistance, distance))}
}

// Reset drops the redundancy history (e.g. after a codec change).
func (r *REDEncoder) Reset() { r.n = 0 }

// Pack writes a RED payload carrying primary (the Opus packet with RTP
// timestamp ts) and the earlier packets still within reach into dst and
// returns its length. Redundant blocks that do not fit dst, are too old
// for the 14-bit offset or too long for the 10-bit length are skipped.
// DTX frames (which the caller does not send) should not be packed.
func (r *REDEncoder) Pack(dst []byte, primary []byte, ts uint32) (int, error) {
	if len(primary) == 0 || len(primary) > len(r.hist[0].data) {
		return 0, ErrBadArg
	}
	// Choose redundant blocks, oldest first in the payload.
	var use [MaxREDDistance]bool
	size := 1 + len(primary)
	if size > len(dst) {
		return 0, ErrBufferTooSmall
	}
	for i := 0; i < min(r.n, r.distance); i++ {
		h := &r.hist[i]
		off := ts - h.ts
		if off == 0 || off > redMaxTSOffset || h.n > redMaxBlockLen {
			continue
		}
		if size+4+h.n > len(dst) {
			continue
		}
		use[i] = true
		size += 4 + h.n
	}
	p := 0
	for i := r.distance - 1; i >= 0; i-- {
		if !use[i] {
			continue
		}
		h := &r.hist[i]
		off := ts - h.ts
		dst[p] = 0x80 | r.pt
		dst[p+1] = byte(off >> 6)
		dst[p+2] = byte(off<<2) | byte(h.n>>8)
		dst[p+3] = byte(h.n)
		p += 4
	}
	dst[p] = r.pt
	p++
	for i := r.distance - 1; i >= 0; i-- {
		if use[i] {
			p += copy(dst[p:], r.hist[i].data[:r.hist[i].n])
		}
	}
	p += copy(dst[p:], primary)

	// Shift the history and remember primary.
	if r.distance > 0 {
		last := r.hist[MaxREDDistance-1]
		copy(r.hist[1:], r.hist[:MaxREDDistance-1])
		r.hist[0] = last
		r.hist[0].n = copy(r.hist[0].data[:], primary)
		r.hist[0].ts = ts
		r.n = min(r.n+1, MaxREDDistance)
	}
	return p, nil
}

// REDBlock is one block of a parsed RED payload.
type REDBlock struct {
	PT       uint8
	TSOffset uint32 // how much earlier than the RTP timestamp (0 for the primary)
	Data     []byte // aliases the payload
}

// ParseRED splits a RED payload into blocks (oldest first, primary last),
// appending to blocks. It accepts at most 16 blocks and never panics.
func ParseRED(payload []byte, blocks []REDBlock) ([]REDBlock, error) {
	const maxBlocks = 16
	type hdr struct {
		pt  uint8
		off uint32
		n   int
	}
	var hs [maxBlocks]hdr
	nh := 0
	p := 0
	for {
		if p >= len(payload) {
			return blocks, ErrRED
		}
		b := payload[p]
		if b&0x80 == 0 {
			if nh == maxBlocks {
				return blocks, ErrRED
			}
			hs[nh] = hdr{pt: b & 0x7f, n: -1}
			nh++
			p++
			break
		}
		if p+4 > len(payload) || nh == maxBlocks-1 {
			return blocks, ErrRED
		}
		off := uint32(payload[p+1])<<6 | uint32(payload[p+2])>>2
		n := int(payload[p+2]&3)<<8 | int(payload[p+3])
		hs[nh] = hdr{pt: b & 0x7f, off: off, n: n}
		nh++
		p += 4
	}
	for i := 0; i < nh; i++ {
		n := hs[i].n
		if n < 0 {
			n = len(payload) - p
		}
		if n > len(payload)-p {
			return blocks, ErrRED
		}
		blocks = append(blocks, REDBlock{PT: hs[i].pt, TSOffset: hs[i].off, Data: payload[p : p+n : p+n]})
		p += n
	}
	return blocks, nil
}
