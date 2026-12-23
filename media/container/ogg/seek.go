package ogg

import (
	"time"

	"browser/media"
)

// Seek positions the demuxer on the last page of the first track whose
// granule position is at or before t, found by
// bisection over the pages received so far and a forward scan. The
// packets completing on that page end at or before t, so decoding starts
// early enough (the Vorbis decoder drops the first packet's output). In a
// chained file only the first link is searched.
func (d *Demuxer) Seek(t time.Duration) error {
	st := d.primary
	if st == nil {
		return media.ErrUnsupported
	}
	if t < 0 {
		t = 0
	}
	rate := int64(st.rate)
	target := int64(t/time.Second)*rate + int64(t%time.Second)*rate/int64(time.Second) + st.delay
	// The Opus 80 ms pre-roll (RFC 7845 section 4.6) is the caller's job,
	// via Track.SeekPreRoll, as for the other containers.
	n, _ := d.r.src.Size()
	best := int64(-1)
	var r reader
	r.src = d.r.src

	lo, hi := d.dataStart, n
	for step := 0; step < maxBisectSteps && hi-lo > 2*maxPageSize; step++ {
		mid := lo + (hi-lo)/2
		p, ok := d.granulePageAfter(&r, mid, hi)
		if !ok {
			hi = mid
			continue
		}
		if p.granule <= target {
			lo = p.off
			best = p.off
		} else {
			hi = mid
		}
	}
	// Forward scan to the last page at or before the target.
	bestEOS := false
	for off := lo; off < n; {
		p, err := r.nextPage(off, n-off, nil)
		if err != nil {
			break
		}
		if p.flags&flagBOS != 0 && p.off > d.dataStart {
			break // next chained link
		}
		if p.serial == st.serial && p.granule >= 0 {
			if p.granule > target {
				break
			}
			best = p.off
			bestEOS = p.flags&flagEOS != 0
		}
		off = p.off + int64(p.size)
	}
	if bestEOS {
		// Timestamps on the last page are computed forward from the
		// previous page's granule (end trimming): start one page earlier.
		if prev, ok := d.prevGranulePage(&r, best); ok {
			best = prev
		}
	}
	if best < 0 {
		best = d.dataStart
	}
	d.reset(best)
	return nil
}

// granulePageAfter returns the first page of the primary stream with a
// granule position that starts in [off, end).
func (d *Demuxer) granulePageAfter(r *reader, off, end int64) (page, bool) {
	st := d.primary
	for off < end {
		p, err := r.nextPage(off, end-off, nil)
		if err != nil || p.off >= end {
			return page{}, false
		}
		if p.flags&flagBOS != 0 && p.off > d.dataStart {
			return page{}, false // a later chained link counts as "after"
		}
		if p.serial == st.serial && p.granule >= 0 {
			return p, true
		}
		off = p.off + int64(p.size)
	}
	return page{}, false
}

// reset restarts reading at off with the first link's streams.
func (d *Demuxer) reset(off int64) {
	d.off = off
	d.queue, d.qhead = d.queue[:0], 0
	d.eof = false
	d.link = 0
	d.inData = true
	d.streams = make(map[uint32]*stream, len(d.firstLink))
	for s, st := range d.firstLink {
		d.streams[s] = st
		st.partial, st.inPkt, st.skipping = nil, false, false
		st.haveSeq, st.eos = false, false
		st.posValid = false
		st.prevBlock = 0
		st.firstData = off <= d.dataStart
		if st.track >= 0 {
			d.trkStr[st.track] = st
		}
	}
	for i := range d.trkEnd {
		d.trkEnd[i] = 0
	}
}

// prevGranulePage returns the offset of the last page of the primary
// stream with a granule position that starts before off.
func (d *Demuxer) prevGranulePage(r *reader, off int64) (int64, bool) {
	st := d.primary
	for back := int64(2 * maxPageSize); ; back *= 4 {
		start := max(off-back, d.dataStart)
		found := int64(-1)
		for o := start; o < off; {
			p, err := r.nextPage(o, off-o, nil)
			if err != nil || p.off >= off {
				break
			}
			if p.serial == st.serial && p.granule >= 0 {
				found = p.off
			}
			o = p.off + int64(p.size)
		}
		if found >= 0 {
			return found, true
		}
		if start == d.dataStart || back > tailScanMax {
			return 0, false
		}
	}
}
