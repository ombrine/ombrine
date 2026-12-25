package webm

import (
	"errors"
	"slices"

	"browser/media"
)

// SegmentParser parses the MSE WebM byte stream format: initialization
// segments (EBML header, Segment header, Info, Tracks; SeekHead/Void and
// other elements before Tracks are skipped) and media segments (Clusters
// of known or unknown size; an unknown-size Cluster ends at the next
// top-level element). It implements media.SegmentParser.
//
// Chunk boundaries are arbitrary. At most one element is buffered (a
// SimpleBlock, BlockGroup, Info or Tracks, each capped); large elements
// that are skipped (Cues, Tags, Void) are never buffered. Samples are
// delivered as soon as their block is complete, at the end of each Append.
type SegmentParser struct {
	buf []byte
	off int

	started bool    // an EBML header has been seen
	pend    header  // Info of the init segment being parsed
	h       *header // current track table (nil before the first Tracks)

	skip int64 // body bytes of a skipped element still to drop

	inCluster bool
	clRemain  int64 // bytes left in a known-size cluster; -1 unknown
	clTS      int64
	clHaveTS  bool

	failed error
	out    []media.Sample
}

var errNoInit = errors.Join(media.ErrInvalid, errors.New("webm: media segment before an initialization segment"))

// NewSegmentParser returns a parser for an MSE WebM byte stream.
func NewSegmentParser() *SegmentParser {
	return &SegmentParser{pend: header{maxSizeLen: 8, tsScale: defaultTSScale}}
}

// BufferedBytes reports the parser's retained buffer capacity for MSE
// budget accounting.
func (p *SegmentParser) BufferedBytes() int { return cap(p.buf) }

// Reset drops partially parsed data; the track table of the last
// initialization segment stays.
func (p *SegmentParser) Reset() {
	p.buf, p.off, p.skip = nil, 0, 0
	p.inCluster, p.clRemain, p.clHaveTS = false, 0, false
	p.failed, p.out = nil, nil
}

// Append feeds the next bytes of the stream.
func (p *SegmentParser) Append(b []byte, hd media.SegmentHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			p.out = nil
			p.failed = errors.Join(media.ErrInvalid, errors.New("webm: internal error"))
			err = p.failed
		}
	}()
	if p.failed != nil {
		return p.failed
	}
	// Compact only when the consumed prefix is at least as long as the
	// remainder: amortised O(1) per byte even when a large element
	// arrives one byte at a time.
	if p.off > 0 && p.off >= len(p.buf)-p.off {
		n := copy(p.buf, p.buf[p.off:])
		p.buf, p.off = p.buf[:n], 0
	}
	p.buf = append(p.buf, b...)
	perr := p.parse(hd)
	// Shrink/free consumed buffer bytes before delivering samples so
	// BufferedBytes() does not double-count already-parsed clusters against
	// the MSE append budget (clusterChild already cloned every block body).
	p.shrink()
	if len(p.out) > 0 {
		out := p.out
		p.out = nil
		if err := hd.Samples(out); err != nil && perr == nil {
			perr = err
		}
	}
	if perr != nil {
		p.failed = perr
		p.out = nil
	}
	return perr
}

// shrink drops consumed bytes from p.buf when empty or when more than 64 KiB
// of consumed/slack capacity would stay pinned.
func (p *SegmentParser) shrink() {
	rest := len(p.buf) - p.off
	switch {
	case rest == 0:
		p.buf, p.off = p.buf[:0], 0
		if cap(p.buf) > 64<<10 {
			p.buf = nil
		}
	case p.off > 0 && cap(p.buf) > rest+64<<10:
		p.buf, p.off = slices.Clone(p.buf[p.off:]), 0
	}
}

// consume drops k buffered bytes, accounting for the enclosing cluster.
func (p *SegmentParser) consume(k int) {
	p.off += k
	if p.inCluster && p.clRemain >= 0 {
		p.clRemain -= int64(k)
	}
}

func (p *SegmentParser) parse(hd media.SegmentHandler) error {
	for {
		if p.inCluster && p.clRemain == 0 {
			p.inCluster = false
		}
		avail := p.buf[p.off:]
		if p.skip > 0 {
			k := int(min(p.skip, int64(len(avail))))
			p.consume(k)
			p.skip -= int64(k)
			if p.skip > 0 {
				return nil
			}
			continue
		}
		maxLen := 8
		if p.h != nil {
			maxLen = p.h.maxSizeLen
		}
		id, size, n, err := readHeaderBytes(avail, maxLen)
		if err != nil {
			return errors.Join(media.ErrInvalid, err)
		}
		if n == 0 {
			return nil
		}
		if p.inCluster {
			if !isClusterChild(id) {
				if p.clRemain < 0 {
					p.inCluster = false
					continue
				}
			}
			if size == unknownSize {
				return errors.Join(media.ErrInvalid, errUnknown)
			}
			if p.clRemain >= 0 && int64(n)+size > p.clRemain {
				return errors.Join(media.ErrInvalid, errShort)
			}
			var limit int64
			switch id {
			case idTimestamp:
				limit = 8
			case idSimpleBlock, idBlockGroup:
				limit = maxBlockGroupSize
			default:
				p.consume(n)
				p.skip = size
				continue
			}
			if size > limit {
				return errors.Join(media.ErrTooLarge, errors.New("webm: cluster element too large"))
			}
			if int64(len(avail)) < int64(n)+size {
				return nil
			}
			body := avail[n : int64(n)+size]
			if err := p.clusterChild(id, body); err != nil {
				return err
			}
			p.consume(n + int(size))
			continue
		}

		switch id {
		case idEBML, idInfo, idTracks:
			if size == unknownSize {
				return errors.Join(media.ErrInvalid, errUnknown)
			}
			limit := int64(maxInfoSize)
			switch id {
			case idEBML:
				limit = maxEBMLHeaderSize
			case idTracks:
				limit = maxTracksSize
			}
			if size > limit {
				return errors.Join(media.ErrTooLarge, errors.New("webm: header element too large"))
			}
			if id != idEBML && !p.started {
				return errors.Join(media.ErrInvalid, errors.New("webm: byte stream does not start with an EBML header"))
			}
			if int64(len(avail)) < int64(n)+size {
				return nil
			}
			body := avail[n : int64(n)+size]
			switch id {
			case idEBML:
				ml, err := parseEBMLHeader(body)
				if err != nil {
					return err
				}
				p.started = true
				p.pend = header{maxSizeLen: ml, tsScale: defaultTSScale}
			case idInfo:
				if err := parseInfo(body, &p.pend); err != nil {
					return err
				}
			case idTracks:
				nh := &header{maxSizeLen: p.pend.maxSizeLen, tsScale: p.pend.tsScale, duration: p.pend.duration}
				if err := parseTracks(body, nh); err != nil {
					return err
				}
				p.consume(n + int(size))
				if len(p.out) > 0 {
					// Release consumed prefix before flushing samples so
					// BufferedBytes() only counts unconsumed bytes.
					p.shrink()
					out := p.out
					p.out = nil
					if err := hd.Samples(out); err != nil {
						return err
					}
				}
				if err := hd.InitSegment(nh.publicTracks(), nh.duration); err != nil {
					return err
				}
				p.h = nh
				continue
			}
			p.consume(n + int(size))
		case idSegment:
			if !p.started {
				return errors.Join(media.ErrInvalid, errors.New("webm: byte stream does not start with an EBML header"))
			}
			p.consume(n) // enter the Segment: its children follow
		case idCluster:
			if p.h == nil {
				return errNoInit
			}
			p.consume(n)
			p.inCluster, p.clRemain, p.clTS, p.clHaveTS = true, size, 0, false
			if size == 0 {
				p.inCluster = false
			}
		default:
			if !p.started {
				return errors.Join(media.ErrInvalid, errors.New("webm: byte stream does not start with an EBML header"))
			}
			if size == unknownSize {
				return errors.Join(media.ErrInvalid, errUnknown)
			}
			p.consume(n)
			p.skip = size
		}
	}
}

func (p *SegmentParser) clusterChild(id uint32, body []byte) error {
	switch id {
	case idTimestamp:
		v, _ := getUint(body)
		if v > maxNs {
			return errTime
		}
		p.clTS, p.clHaveTS = int64(v), true
		return nil
	}
	if !p.clHaveTS {
		return errNoTimestamp
	}
	var g *groupInfo
	if id == idBlockGroup {
		blk, gi, err := parseBlockGroup(body)
		if err != nil {
			return err
		}
		if blk == nil {
			return nil
		}
		body, g = blk, &gi
	}
	if len(body) > maxBlockSize {
		return errors.Join(media.ErrTooLarge, errors.New("webm: block too large"))
	}
	var err error
	p.out, err = p.h.parseBlock(slices.Clone(body), g, p.clTS, p.out)
	return err
}
