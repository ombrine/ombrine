package mse

import (
	"sort"
	"sync"
	"time"

	"browser/media"
)

// codedFrame is one frame stored in a track buffer.
type codedFrame struct {
	media.Sample
	cfg *media.Track // configuration in effect (changes with init segments)
}

func (f *codedFrame) end() time.Duration { return f.PTS + f.Duration }

// TrackBuffer holds the coded frames of one track of a SourceBuffer
// (MSE "track buffer"), in decode order. It is written on the event loop
// (appendBuffer, remove) and read by the playback pipeline's decode
// worker through Readers, so it has its own lock.
type TrackBuffer struct {
	mu     sync.Mutex
	kind   media.TrackKind
	cfg    *media.Track
	frames []codedFrame // decode order (DTS ascending)
	bytes  int
	maxDur time.Duration // largest frame duration seen (gap tolerance)

	// coded frame processing state (event loop only)
	lastDTS, lastDur, highestEnd time.Duration
	lastDTSSet, highestEndSet    bool
	needRAP                      bool

	readers []*Reader
	eos     bool // the MediaSource is ended (no more frames will come)
}

func newTrackBuffer(t *media.Track) *TrackBuffer {
	return &TrackBuffer{kind: t.Kind, cfg: t, needRAP: true}
}

// Kind returns the track kind.
func (tb *TrackBuffer) Kind() media.TrackKind { return tb.kind }

// Config returns the latest track configuration.
func (tb *TrackBuffer) Config() *media.Track {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.cfg
}

// tolerance is the largest gap between frames still treated as
// contiguous when computing buffered ranges and when a reader moves to
// the next frame (Chromium's "fudge room": twice the frame duration).
func (tb *TrackBuffer) tolerance() time.Duration {
	d := 2 * tb.maxDur
	if d < time.Millisecond {
		d = time.Millisecond
	}
	if d > 500*time.Millisecond {
		d = 500 * time.Millisecond
	}
	return d
}

// Ranges returns the presentation time ranges covered by the frames.
func (tb *TrackBuffer) Ranges() media.Ranges {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.rangesLocked()
}

func (tb *TrackBuffer) rangesLocked() media.Ranges {
	if len(tb.frames) == 0 {
		return nil
	}
	// frames sorted by PTS
	type iv struct{ s, e time.Duration }
	ivs := make([]iv, len(tb.frames))
	for i := range tb.frames {
		f := &tb.frames[i]
		e := f.end()
		if f.Duration <= 0 {
			e = f.PTS + time.Microsecond
		}
		ivs[i] = iv{f.PTS, e}
	}
	sort.Slice(ivs, func(i, j int) bool { return ivs[i].s < ivs[j].s })
	tol := tb.tolerance()
	var out media.Ranges
	cur := media.Range{Start: ivs[0].s, End: ivs[0].e}
	for _, v := range ivs[1:] {
		if v.s <= cur.End+tol {
			if v.e > cur.End {
				cur.End = v.e
			}
			continue
		}
		out = append(out, cur)
		cur = media.Range{Start: v.s, End: v.e}
	}
	return append(out, cur)
}

// HighestEnd returns the largest frame end time in the buffer.
func (tb *TrackBuffer) HighestEnd() time.Duration {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	var e time.Duration
	for i := range tb.frames {
		if v := tb.frames[i].end(); v > e {
			e = v
		}
	}
	return e
}

// Bytes returns the coded bytes held.
func (tb *TrackBuffer) Bytes() int {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.bytes
}

// resetProcessing unsets last decode timestamp, last frame duration and
// highest end timestamp and sets need random access point.
func (tb *TrackBuffer) resetProcessing() {
	tb.lastDTSSet, tb.highestEndSet = false, false
	tb.lastDTS, tb.lastDur, tb.highestEnd = 0, 0, 0
	tb.needRAP = true
}

// insert adds a frame keeping decode order, and returns its index.
func (tb *TrackBuffer) insertLocked(f codedFrame) {
	n := len(tb.frames)
	if n == 0 || tb.frames[n-1].DTS <= f.DTS {
		tb.frames = append(tb.frames, f)
	} else {
		i := sort.Search(n, func(i int) bool { return tb.frames[i].DTS > f.DTS })
		tb.frames = append(tb.frames, codedFrame{})
		copy(tb.frames[i+1:], tb.frames[i:])
		tb.frames[i] = f
	}
	tb.bytes += len(f.Data)
	if f.Duration > tb.maxDur && f.Duration < 10*time.Second {
		tb.maxDur = f.Duration
	}
}

// removeWhereLocked removes the frames for which drop reports true, and
// then the frames that depend on a removed one (up to the next random
// access point in decode order). It reports whether anything was removed.
func (tb *TrackBuffer) removeWhereLocked(drop func(f *codedFrame) bool) bool {
	out := tb.frames[:0]
	removed, depRemoved := false, false
	for i := range tb.frames {
		f := tb.frames[i]
		if drop(&f) {
			removed, depRemoved = true, true
			tb.bytes -= len(f.Data)
			continue
		}
		if depRemoved {
			if f.Key {
				depRemoved = false
			} else {
				tb.bytes -= len(f.Data)
				continue
			}
		}
		out = append(out, f)
	}
	for i := len(out); i < len(tb.frames); i++ {
		tb.frames[i] = codedFrame{} // drop references
	}
	tb.frames = out
	return removed
}

// removeRange implements the coded frame removal algorithm for one track
// buffer: frames with start <= PTS < end, then their dependants up to the
// next random access point.
func (tb *TrackBuffer) removeRange(start, end time.Duration) {
	tb.mu.Lock()
	tb.removeWhereLocked(func(f *codedFrame) bool { return f.PTS >= start && f.PTS < end })
	tb.mu.Unlock()
	tb.wake()
}

// add runs the overlap removal of the coded frame processing algorithm
// and stores f.
func (tb *TrackBuffer) add(f codedFrame) {
	frameEnd := f.end()
	tb.mu.Lock()
	if !tb.lastDTSSet {
		// a frame whose presentation interval contains the start of f:
		// audio frames are removed (Chromium trims them; dropping the
		// whole frame is the simple splice), video frames only when f
		// starts within 1 µs of them (the remove window timestamp)
		tb.removeWhereLocked(func(o *codedFrame) bool {
			if o.PTS >= f.PTS || o.end() <= f.PTS {
				return false
			}
			if tb.kind == media.KindAudio {
				return true
			}
			return f.PTS < o.PTS+time.Microsecond
		})
	}
	if tb.highestEndSet && tb.highestEnd <= f.PTS {
		he := tb.highestEnd
		tb.removeWhereLocked(func(o *codedFrame) bool { return o.PTS >= he && o.PTS < frameEnd })
	} else if !tb.highestEndSet {
		tb.removeWhereLocked(func(o *codedFrame) bool { return o.PTS >= f.PTS && o.PTS < frameEnd })
	}
	tb.insertLocked(f)
	tb.mu.Unlock()
	tb.lastDTS, tb.lastDTSSet = f.DTS, true
	tb.lastDur = f.Duration
	if !tb.highestEndSet || frameEnd > tb.highestEnd {
		tb.highestEnd, tb.highestEndSet = frameEnd, true
	}
}

// setEOS marks the end of the stream (MediaSource ended) or clears it.
func (tb *TrackBuffer) setEOS(eos bool) {
	tb.mu.Lock()
	tb.eos = eos
	tb.mu.Unlock()
	tb.wake()
}

func (tb *TrackBuffer) wake() {
	tb.mu.Lock()
	rs := append([]*Reader(nil), tb.readers...)
	tb.mu.Unlock()
	for _, r := range rs {
		if w := r.wakeFn(); w != nil {
			w()
		}
	}
}

// evict removes frames to bring the buffer down by need bytes, keeping
// what is near cur: first whole GOPs ending before cur-keepBehind, then
// GOPs starting after cur+keepAhead from the end backwards. It returns the
// bytes freed.
func (tb *TrackBuffer) evict(need int, cur time.Duration) int {
	const keepBehind = 3 * time.Second
	const keepAhead = 10 * time.Second
	tb.mu.Lock()
	before := tb.bytes
	// front: drop GOP by GOP while their frames all end before cur-keepBehind
	for tb.bytes > before-need && len(tb.frames) > 0 {
		// GOP = frames[0 .. next key)
		j := 1
		for j < len(tb.frames) && !tb.frames[j].Key {
			j++
		}
		ok := true
		for k := 0; k < j; k++ {
			if tb.frames[k].end() > cur-keepBehind {
				ok = false
				break
			}
		}
		if !ok {
			break
		}
		for k := 0; k < j; k++ {
			tb.bytes -= len(tb.frames[k].Data)
		}
		tb.frames = append(tb.frames[:0], tb.frames[j:]...)
	}
	// back: drop trailing GOPs that start after cur+keepAhead
	for tb.bytes > before-need && len(tb.frames) > 0 {
		j := len(tb.frames) - 1
		for j > 0 && !tb.frames[j].Key {
			j--
		}
		if tb.frames[j].PTS <= cur+keepAhead {
			break
		}
		for k := j; k < len(tb.frames); k++ {
			tb.bytes -= len(tb.frames[k].Data)
			tb.frames[k] = codedFrame{}
		}
		tb.frames = tb.frames[:j]
		// later appends continue from scratch
		tb.lastDTSSet, tb.highestEndSet, tb.needRAP = false, false, true
	}
	freed := before - tb.bytes
	tb.mu.Unlock()
	return freed
}

// ---------------------------------------------------------------------------
// Readers (the playback pipeline's view of a track buffer)

// ReadStatus aliases media.ReadStatus.
type ReadStatus = media.ReadStatus

const (
	ReadOK   = media.ReadOK
	ReadWait = media.ReadWait
	ReadEOF  = media.ReadEOF
)

// Reader reads a track buffer in decode order from a seek position. It
// is used by one pipeline goroutine; the track buffer may change under it
// (appends, removals) and the reader follows: it continues after the
// last frame it returned (by decode timestamp) as long as the next frame
// is contiguous, and waits at gaps.
type Reader struct {
	tb      *TrackBuffer
	mu      sync.Mutex
	wake    func()
	started bool
	lastDTS time.Duration
	lastEnd time.Duration // PTS end of the last frame returned
	target  time.Duration // seek target before the first frame
	cfg     *media.Track
}

// NewReader returns a reader positioned at time 0.
func (tb *TrackBuffer) NewReader() *Reader {
	r := &Reader{tb: tb}
	tb.mu.Lock()
	tb.readers = append(tb.readers, r)
	tb.mu.Unlock()
	return r
}

// SetWake installs the function called (from any goroutine) when frames
// were added or removed, so a waiting consumer can retry.
func (r *Reader) SetWake(f func()) {
	r.mu.Lock()
	r.wake = f
	r.mu.Unlock()
}

func (r *Reader) wakeFn() func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wake
}

// Close detaches the reader.
func (r *Reader) Close() {
	tb := r.tb
	tb.mu.Lock()
	for i, x := range tb.readers {
		if x == r {
			tb.readers = append(tb.readers[:i], tb.readers[i+1:]...)
			break
		}
	}
	tb.mu.Unlock()
}

// Seek positions the reader so that the next frame is the random access
// point at or before t (in the range containing t).
func (r *Reader) Seek(t time.Duration) {
	r.mu.Lock()
	r.started = false
	r.target = t
	r.mu.Unlock()
}

// Kind returns the track kind.
func (r *Reader) Kind() media.TrackKind { return r.tb.kind }

// Config returns the track configuration of the last frame returned (or
// the buffer's latest before the first).
func (r *Reader) Config() *media.Track {
	r.mu.Lock()
	c := r.cfg
	r.mu.Unlock()
	if c == nil {
		return r.tb.Config()
	}
	return c
}

// Next returns the next frame in decode order and the track
// configuration it was coded with.
func (r *Reader) Next() (media.Sample, *media.Track, ReadStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tb := r.tb
	tb.mu.Lock()
	defer tb.mu.Unlock()
	fs := tb.frames
	if !r.started {
		// last key frame with PTS <= target, within a contiguous run
		// reaching the target
		idx := -1
		tol := tb.tolerance()
		covered := false
		for i := range fs {
			f := &fs[i]
			// (a run starting just after the target, within the gap
			// tolerance, covers it: Chromium's seek fudge room)
			if f.PTS <= r.target+tol/2 && f.end()+tol > r.target {
				covered = true
			}
			// the last key frame at or before the target, else the
			// first one just after it (within the fudge room)
			if f.Key && f.PTS <= r.target+tol/2 {
				switch {
				case idx < 0:
					idx = i
				case f.PTS <= r.target:
					if fs[idx].PTS > r.target || f.PTS >= fs[idx].PTS {
						idx = i
					}
				case fs[idx].PTS > r.target && f.PTS < fs[idx].PTS:
					idx = i
				}
			}
		}
		if idx < 0 || !covered {
			if tb.eos && (len(fs) == 0 || r.target >= tb.maxEndLocked()) {
				return media.Sample{}, nil, ReadEOF
			}
			return media.Sample{}, nil, ReadWait
		}
		// the run from idx must reach the target without a gap
		if !tb.contiguousLocked(idx, r.target) {
			return media.Sample{}, nil, ReadWait
		}
		r.started = true
		return r.take(&fs[idx]), r.cfg, ReadOK
	}
	i := sort.Search(len(fs), func(i int) bool { return fs[i].DTS > r.lastDTS })
	if i >= len(fs) {
		if tb.eos {
			return media.Sample{}, nil, ReadEOF
		}
		return media.Sample{}, nil, ReadWait
	}
	f := &fs[i]
	// a gap in presentation time: wait for it to be filled (unless the
	// stream ended, then playback stops at the gap's start)
	if f.PTS > r.lastEnd+tb.tolerance() {
		if tb.eos {
			return media.Sample{}, nil, ReadEOF
		}
		return media.Sample{}, nil, ReadWait
	}
	return r.take(f), r.cfg, ReadOK
}

func (r *Reader) take(f *codedFrame) media.Sample {
	r.lastDTS = f.DTS
	if e := f.end(); e > r.lastEnd || !r.started {
		r.lastEnd = e
	}
	r.cfg = f.cfg
	return f.Sample
}

func (tb *TrackBuffer) maxEndLocked() time.Duration {
	var e time.Duration
	for i := range tb.frames {
		if v := tb.frames[i].end(); v > e {
			e = v
		}
	}
	return e
}

// contiguousLocked reports whether the frames from decode index idx on
// cover presentation time up to t without a gap larger than tolerance.
func (tb *TrackBuffer) contiguousLocked(idx int, t time.Duration) bool {
	end := tb.frames[idx].end()
	tol := tb.tolerance()
	for i := idx + 1; i < len(tb.frames) && end+tol <= t; i++ {
		f := &tb.frames[i]
		if f.PTS > end+tol {
			return false
		}
		if e := f.end(); e > end {
			end = e
		}
	}
	return end+tol > t
}
