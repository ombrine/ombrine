package vjb

import (
	"time"

	"browser/rtc/rtp"
)

// slot is one buffered packet.
type slot struct {
	used        bool
	done        bool // consumed by an assembled frame; kept for start/continuity checks
	padding     bool // no media payload (padding or an empty depacketized packet)
	seq         int64
	ts          int64
	start       bool
	end         bool
	key         bool
	tid         int
	sid         int
	pid         int64 // unwrapped picture id, noID when absent
	pidBits     int   // 7 or 15, 0 when absent
	tl0         int64 // unwrapped TL0PICIDX, noID when absent
	layerSync   bool
	nonRef      bool
	flexible    bool
	refDiffs    [3]uint8
	numRefDiffs int
	nalTypes    uint32
	width       int
	height      int
	arrival     time.Time
	rtx         bool
	data        []byte
}

type seqUnwrapper struct {
	last int64
	init bool
}

func (u *seqUnwrapper) unwrap(v uint16) int64 {
	if !u.init {
		u.init, u.last = true, int64(v)
		return u.last
	}
	r := u.last + int64(int16(v-uint16(u.last)))
	if r > u.last {
		u.last = r
	}
	return r
}

type tsUnwrapper struct {
	last int64
	init bool
}

func (u *tsUnwrapper) unwrap(v uint32) int64 {
	if !u.init {
		u.init, u.last = true, int64(v)
		return u.last
	}
	r := u.last + int64(int32(v-uint32(u.last)))
	if r > u.last {
		u.last = r
	}
	return r
}

// idUnwrapper unwraps picture ids (7 or 15 bit) and TL0PICIDX (8 bit).
type idUnwrapper struct {
	last int64
	init bool
}

func (u *idUnwrapper) unwrap(v, bits int) int64 {
	mod := int64(1) << bits
	x := int64(v) & (mod - 1)
	if !u.init {
		u.init, u.last = true, x
		return x
	}
	d := (x - u.last) & (mod - 1)
	if d >= mod/2 {
		d -= mod
	}
	r := u.last + d
	if r > u.last {
		u.last = r
	}
	return r
}

// rawDepacketizer is the fallback when rtp has no depacketizer for the
// codec: the payload is the bitstream and frames end at the marker bit.
// It cannot see frame starts; the assembler infers them from a timestamp
// change against the previous sequence number. The first frame counts as
// a key frame (keyUnknown mode).
type rawDepacketizer struct{}

func (rawDepacketizer) Push(h *rtp.Header, payload []byte) (rtp.PacketInfo, error) {
	return rtp.PacketInfo{EndOfFrame: h.Marker, PictureID: -1, TL0PicIdx: -1, Payload: payload}, nil
}
