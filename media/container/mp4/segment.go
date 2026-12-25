package mp4

import (
	"time"

	"browser/media"
)

// SegmentParser is the incremental MSE parser for the ISO BMFF byte
// stream format: an initialization segment is ftyp? + moov (with mvex),
// a media segment styp? sidx? (emsg|prft|free|...)* moof mdat+. Bytes may
// arrive in chunks of any size; the parser buffers at most one moov or
// moof box (MaxMoovSize / MaxMoofSize) and one sample, streaming the
// rest of each mdat.
type SegmentParser struct {
	mv  *movie
	pos int64 // byte-stream position of the next byte

	state    int
	hdr      [32]byte
	hdrN     int
	hdrWant  int
	boxType  uint32
	boxStart int64
	boxEnd   int64
	buf      []byte
	bufN     int

	pending []fragSample // samples of the last moof not yet delivered
	next    int
	cur     []byte // sample being assembled
	curN    int

	out []media.Sample
}

const (
	stHeader = iota
	stBuffer // buffering a moov/moof payload
	stSkip   // skipping an ignored box payload
	stMdat   // streaming an mdat payload into samples
)

// NewSegmentParser returns a parser for an MSE ISO BMFF byte stream.
func NewSegmentParser() *SegmentParser { return &SegmentParser{} }

// Reset implements media.SegmentParser: partial boxes and undelivered
// samples are dropped; the last init segment's tracks stay known.
func (p *SegmentParser) Reset() {
	p.state, p.hdrN, p.hdrWant = stHeader, 0, 0
	p.buf, p.bufN = nil, 0
	p.pending, p.next = nil, 0
	p.cur, p.curN = nil, 0
	p.out = nil
}

// BufferedBytes reports the memory currently held by the parser's internal
// buffers so MSE SourceBuffers can charge it against the page budget.
func (p *SegmentParser) BufferedBytes() int {
	return cap(p.buf) + cap(p.cur) + cap(p.pending)*40
}

// Append implements media.SegmentParser.
func (p *SegmentParser) Append(b []byte, h media.SegmentHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errInvalid("internal error: %v", r)
		}
		if err != nil {
			p.out = nil
		}
	}()
	for len(b) > 0 {
		var n int
		switch p.state {
		case stHeader:
			n, err = p.header(b, h)
		case stBuffer:
			n = min(len(b), p.bufN-len(p.buf))
			if need := len(p.buf) + n; need > cap(p.buf) {
				grown := make([]byte, len(p.buf), min(p.bufN, max(need, 2*cap(p.buf), 4<<10)))
				copy(grown, p.buf)
				p.buf = grown
			}
			p.buf = append(p.buf, b[:n]...)
			p.pos += int64(n)
			if len(p.buf) == p.bufN {
				err = p.finishBox(h)
			}
		case stSkip:
			n = int(min(int64(len(b)), p.boxEnd-p.pos))
			p.pos += int64(n)
			if p.pos == p.boxEnd {
				p.state = stHeader
			}
		case stMdat:
			n, err = p.mdat(b)
		}
		if err != nil {
			return err
		}
		b = b[n:]
	}
	if p.state == stMdat {
		// deliver empty samples already reached
		if _, err := p.mdat(nil); err != nil {
			return err
		}
	}
	return p.flush(h)
}

func (p *SegmentParser) flush(h media.SegmentHandler) error {
	if len(p.out) == 0 {
		return nil
	}
	out := p.out
	p.out = nil
	return h.Samples(out)
}

// header accumulates a box header and dispatches on the box type.
func (p *SegmentParser) header(b []byte, h media.SegmentHandler) (int, error) {
	if p.hdrWant == 0 {
		p.hdrWant = 8
	}
	used := 0
	for {
		k := copy(p.hdr[p.hdrN:p.hdrWant], b[used:])
		p.hdrN += k
		used += k
		p.pos += int64(k)
		if p.hdrN < p.hdrWant {
			return used, nil
		}
		typ, size, hn, err := boxHeader(p.hdr[:p.hdrN])
		if err == errTruncated {
			p.hdrWant += 8
			if p.hdrWant > len(p.hdr) {
				return used, errInvalid("box header")
			}
			continue
		}
		if err != nil {
			return used, err
		}
		if size < 0 {
			return used, errInvalid("box %s with size 0 in a byte stream", fourccString(typ))
		}
		p.hdrN, p.hdrWant = 0, 0
		start := p.pos - int64(hn)
		p.boxType = typ
		p.boxStart = start
		p.boxEnd = start + size
		payload := size - int64(hn)
		switch typ {
		case typMoov, typMoof:
			limit := int64(MaxMoovSize)
			if typ == typMoof {
				limit = MaxMoofSize
				if p.mv == nil {
					return used, errInvalid("media segment before an initialization segment")
				}
				if p.next < len(p.pending) {
					return used, errInvalid("moof before the previous fragment's sample data")
				}
			}
			if payload > limit {
				return used, errTooLarge("%s box of %d bytes", fourccString(typ), payload)
			}
			// grow with the bytes received, not the declared size
			p.buf, p.bufN = make([]byte, 0, min(payload, 64<<10)), int(payload)
			p.state = stBuffer
			if payload == 0 {
				return used, p.finishBox(h)
			}
		case typMdat:
			p.state = stMdat
			if p.next >= len(p.pending) {
				p.state = stSkip
			}
		default:
			// ftyp, styp, sidx, emsg, prft, free, skip, uuid, mfra, ...
			p.state = stSkip
		}
		if p.pos == p.boxEnd && p.state != stBuffer {
			p.state = stHeader
		}
		return used, nil
	}
}

// finishBox parses a completely buffered moov or moof.
func (p *SegmentParser) finishBox(h media.SegmentHandler) error {
	b := p.buf
	p.buf, p.bufN = nil, 0
	p.state = stHeader
	switch p.boxType {
	case typMoov:
		mv, err := parseMoov(b, false)
		if err != nil {
			return err
		}
		p.mv = mv
		p.pending, p.next = nil, 0
		if err := p.flush(h); err != nil {
			return err
		}
		var dur time.Duration
		switch {
		case mv.duration > 0 && mv.timescale > 0 && mv.duration < 1<<62:
			dur = ticksToDur(int64(mv.duration), mv.timescale)
		case mv.mehd > 0 && mv.timescale > 0 && mv.mehd < 1<<62:
			dur = ticksToDur(int64(mv.mehd), mv.timescale)
		}
		tracks := make([]media.Track, len(mv.tracks))
		for i, tr := range mv.tracks {
			tracks[i] = tr.t
		}
		return h.InitSegment(tracks, dur)
	case typMoof:
		s, err := parseMoof(b, p.boxStart, p.mv, true)
		if err != nil {
			return err
		}
		p.pending, p.next = s, 0
	}
	return nil
}

// mdat streams mdat payload bytes into the pending samples (sorted by
// offset). Sample data must lie inside an mdat that follows its moof.
func (p *SegmentParser) mdat(b []byte) (int, error) {
	used := 0
	for {
		if p.pos == p.boxEnd {
			p.state = stHeader
			if p.curN > 0 {
				return used, errInvalid("sample data crosses an mdat boundary")
			}
			return used, nil
		}
		if p.next >= len(p.pending) {
			// Nothing more to extract: drop the pending table and skip the rest.
			p.pending, p.next = nil, 0
			p.state = stSkip
			return used, nil
		}
		s := &p.pending[p.next]
		end := s.off + int64(s.size)
		if p.curN == 0 && s.off < p.pos {
			return used, errInvalid("sample data outside the mdat (offset %d, mdat at %d)", s.off, p.pos)
		}
		if s.off >= p.boxEnd {
			// The remaining samples are in a later mdat.
			p.state = stSkip
			return used, nil
		}
		if end > p.boxEnd {
			return used, errInvalid("sample data extends past its mdat")
		}
		if p.pos < s.off {
			k := int(min(int64(len(b)-used), s.off-p.pos))
			p.pos += int64(k)
			used += k
			if k == 0 {
				return used, nil
			}
			continue
		}
		// The sample buffer grows with the bytes that actually arrived:
		// a lying sample size (up to media.MaxSampleSize) in a tiny
		// append must not allocate the whole sample up front.
		// Capacity never exceeds the sample size, so a finished sample
		// carries no slack beyond what MSE charges for it.
		k := min(int(s.size)-p.curN, len(b)-used)
		if need := p.curN + k; p.cur == nil || need > cap(p.cur) {
			grown := make([]byte, p.curN, min(int(s.size), max(need, 2*cap(p.cur), 64<<10)))
			copy(grown, p.cur)
			p.cur = grown
		}
		p.cur = append(p.cur, b[used:used+k]...)
		p.curN += k
		p.pos += int64(k)
		used += k
		if p.curN < int(s.size) {
			return used, nil
		}
		p.out = append(p.out, p.mv.sample(s, p.cur))
		p.cur, p.curN = nil, 0
		p.next++
		if p.next >= len(p.pending) {
			p.pending, p.next = nil, 0
		}
	}
}
