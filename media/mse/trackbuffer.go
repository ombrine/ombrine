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

// end saturates: PTS and Duration come from the byte stream and the
// timestamp offset, either of which may be near the int64 limit.
func (f *codedFrame) end() time.Duration { return satAdd(f.PTS, f.Duration) }

// frameOverhead is the memory a stored frame costs besides its payload:
// its slot in the frames slice (88 bytes, plus append growth slack) and
// the allocation header/rounding of its own Data. It is charged against
// the SourceBuffer quota with the payload so that tiny frames cannot
// retain far more memory than the quota allows (security review 3, M2:
// 1-byte frames retained ~135 bytes each while 1 byte was charged).
const frameOverhead = 160

// cost is what a frame is charged against the quota.
func (f *codedFrame) cost() int { return len(f.Data) + frameOverhead }

// maxAppendWork bounds the frame visits and moves the overlap removal and
// out-of-order insertion of one appendBuffer may spend (the common
// sequential case costs O(1) per frame and never comes near it). A
// stream that exceeds it is treated as a parse error (append error
// algorithm) rather than blocking the page's event loop.
const maxAppendWork = 1 << 26

// TrackBuffer holds the coded frames of one track of a SourceBuffer
// (MSE "track buffer"), in decode order. It is written on the event loop
// (appendBuffer, remove) and read by the playback pipeline's decode
// worker through Readers, so it has its own lock.
type TrackBuffer struct {
	mu     sync.Mutex
	kind   media.TrackKind
	cfg    *media.Track
	cfgs   map[*media.Track]int // refcount of pinned configs (tb.cfg + stored frames)
	frames []codedFrame         // decode order (DTS ascending)
	bytes  int
	maxDur time.Duration // largest frame duration seen (gap tolerance)

	// Ranges cache: the media element asks for buffered on every frame it
	// paints (controls, MediaElementState), and computing it sorts every
	// frame held (thousands for a minute of YouTube video).
	gen       uint64 // bumped by every change of frames
	rngGen    uint64 // gen the cache was computed at (+1: 0 = none)
	rngMaxDur time.Duration
	rng       media.Ranges

	// coded frame processing state (event loop only)
	lastDTS, lastDur, highestEnd time.Duration
	lastDTSSet, highestEndSet    bool
	needRAP                      bool

	readers []*Reader
	eos     bool // the MediaSource is ended (no more frames will come)

	// Bounds over the stored frames, used to skip or narrow the overlap
	// removal scans (they made appends quadratic: security review 3,
	// M2). minPTS/maxPTS/maxEnd/maxFrameDur are exact or conservative
	// (never narrower than the frames); minOff/maxOff bound PTS-DTS so
	// a PTS range maps to a DTS (index) range. Recomputed exactly by
	// every full pass.
	minPTS, maxPTS, maxEnd time.Duration
	maxFrameDur            time.Duration
	minOff, maxOff         time.Duration

	// work counts the frame visits/moves of the current append
	// (reset by SourceBuffer.Append; see maxAppendWork).
	work int
}

func newTrackBuffer(t *media.Track) *TrackBuffer {
	tb := &TrackBuffer{kind: t.Kind, cfg: t, cfgs: map[*media.Track]int{}, needRAP: true}
	tb.pinCfgLocked(t)
	return tb
}

func (tb *TrackBuffer) pinCfgLocked(c *media.Track) {
	if c == nil {
		return
	}
	if tb.cfgs == nil {
		tb.cfgs = map[*media.Track]int{}
	}
	if tb.cfgs[c] == 0 {
		tb.bytes += len(c.Config)
	}
	tb.cfgs[c]++
}

func (tb *TrackBuffer) unpinCfgLocked(c *media.Track) {
	if c == nil || tb.cfgs == nil {
		return
	}
	n := tb.cfgs[c] - 1
	if n <= 0 {
		if tb.cfgs[c] > 0 {
			tb.bytes -= len(c.Config)
		}
		delete(tb.cfgs, c)
		return
	}
	tb.cfgs[c] = n
}

func (tb *TrackBuffer) setCfg(c *media.Track) int {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	before := tb.bytes
	tb.unpinCfgLocked(tb.cfg)
	tb.cfg = c
	tb.pinCfgLocked(c)
	return tb.bytes - before
}

func (tb *TrackBuffer) shrinkFramesLocked() {
	if len(tb.frames) == 0 {
		tb.frames = nil
		return
	}
	if cap(tb.frames) > 4*len(tb.frames)+4096 {
		shrunk := make([]codedFrame, len(tb.frames))
		copy(shrunk, tb.frames)
		tb.frames = shrunk
	}
}

func (tb *TrackBuffer) release() {
	tb.mu.Lock()
	tb.frames = nil
	tb.rng = nil
	tb.rngGen = 0
	tb.cfg = nil
	tb.cfgs = nil
	tb.bytes = 0
	tb.gen++
	tb.recomputeBoundsLocked()
	tb.mu.Unlock()
	tb.wake()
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
	if tb.rngGen == tb.gen+1 && tb.rngMaxDur == tb.maxDur {
		return append(media.Ranges(nil), tb.rng...)
	}
	r := tb.computeRangesLocked()
	tb.rng, tb.rngGen, tb.rngMaxDur = r, tb.gen+1, tb.maxDur
	return append(media.Ranges(nil), r...)
}

func (tb *TrackBuffer) computeRangesLocked() media.Ranges {
	// frames sorted by PTS
	type iv struct{ s, e time.Duration }
	ivs := make([]iv, len(tb.frames))
	for i := range tb.frames {
		f := &tb.frames[i]
		e := f.end()
		if f.Duration <= 0 {
			e = satAdd(f.PTS, time.Microsecond)
		}
		ivs[i] = iv{f.PTS, e}
	}
	sort.Slice(ivs, func(i, j int) bool { return ivs[i].s < ivs[j].s })
	tol := tb.tolerance()
	var out media.Ranges
	cur := media.Range{Start: ivs[0].s, End: ivs[0].e}
	for _, v := range ivs[1:] {
		if v.s <= satAdd(cur.End, tol) {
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

// Bytes returns the memory charged for the frames held: payload plus
// frameOverhead per frame.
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

// insertLocked adds a frame keeping decode order.
func (tb *TrackBuffer) insertLocked(f codedFrame) {
	tb.gen++
	n := len(tb.frames)
	if n == 0 || tb.frames[n-1].DTS <= f.DTS {
		tb.frames = append(tb.frames, f)
	} else {
		i := sort.Search(n, func(i int) bool { return tb.frames[i].DTS > f.DTS })
		tb.frames = append(tb.frames, codedFrame{})
		copy(tb.frames[i+1:], tb.frames[i:])
		tb.frames[i] = f
		tb.work += n - i
	}
	tb.bytes += f.cost()
	tb.pinCfgLocked(f.cfg)
	if f.Duration > tb.maxDur && f.Duration < 10*time.Second {
		tb.maxDur = f.Duration
	}
	tb.widenLocked(&f, n == 0)
}

// widenLocked extends the bounds to cover f (first: the buffer was empty).
func (tb *TrackBuffer) widenLocked(f *codedFrame, first bool) {
	off := satSub(f.PTS, f.DTS)
	if first {
		tb.minPTS, tb.maxPTS, tb.maxEnd = f.PTS, f.PTS, f.end()
		tb.maxFrameDur = f.Duration
		tb.minOff, tb.maxOff = off, off
		return
	}
	tb.minPTS = min(tb.minPTS, f.PTS)
	tb.maxPTS = max(tb.maxPTS, f.PTS)
	tb.maxEnd = max(tb.maxEnd, f.end())
	tb.maxFrameDur = max(tb.maxFrameDur, f.Duration)
	tb.minOff = min(tb.minOff, off)
	tb.maxOff = max(tb.maxOff, off)
}

// recomputeBoundsLocked recomputes the bounds exactly.
func (tb *TrackBuffer) recomputeBoundsLocked() {
	if len(tb.frames) == 0 {
		tb.minPTS, tb.maxPTS, tb.maxEnd, tb.maxFrameDur, tb.minOff, tb.maxOff = 0, 0, 0, 0, 0, 0
	}
	for i := range tb.frames {
		tb.widenLocked(&tb.frames[i], i == 0)
	}
	tb.work += len(tb.frames)
}

// removeWhereLocked removes the frames for which drop reports true, and
// then the frames that depend on a removed one (up to the next random
// access point in decode order). It reports whether anything was removed.
func (tb *TrackBuffer) removeWhereLocked(drop func(f *codedFrame) bool) bool {
	return tb.removeSpanLocked(0, len(tb.frames), drop)
}

// removeSpanLocked is removeWhereLocked for the frames of decode index
// [i0, i1): only those are tested with drop (the dependants of a removed
// frame may lie beyond i1). The frames before the first removed one are
// not moved.
func (tb *TrackBuffer) removeSpanLocked(i0, i1 int, drop func(f *codedFrame) bool) bool {
	fs := tb.frames
	r := -1
	for i := i0; i < i1; i++ {
		if drop(&fs[i]) {
			r = i
			break
		}
	}
	tb.work += max(r, i1) - i0
	if r < 0 {
		return false
	}
	out := fs[:r]
	depRemoved := false
	i := r
	for ; i < len(fs); i++ {
		f := &fs[i]
		if i < i1 && drop(f) {
			depRemoved = true
			tb.bytes -= f.cost()
			tb.unpinCfgLocked(f.cfg)
			continue
		}
		if depRemoved {
			if f.Key {
				depRemoved = false
			} else {
				tb.bytes -= f.cost()
				tb.unpinCfgLocked(f.cfg)
				continue
			}
		}
		if i >= i1 {
			break // nothing more to test or cascade: move the tail at once
		}
		out = append(out, *f)
	}
	tb.work += i - r
	if i < len(fs) {
		n := copy(fs[len(out):], fs[i:])
		tb.work += n
		out = fs[:len(out)+n]
	}
	for k := len(out); k < len(fs); k++ {
		fs[k] = codedFrame{} // drop references
	}
	tb.frames = out
	tb.shrinkFramesLocked()
	tb.gen++
	// (the bounds stay conservative: removal never needs them narrower)
	return true
}

// removePTSLocked removes the frames with lo <= PTS < hi for which drop
// (if not nil) also reports true, and their dependants. The frames are
// in decode order; PTS-DTS lies within [minOff, maxOff], so only the
// decode index range of DTS in [lo-maxOff, hi-minOff) is tested.
func (tb *TrackBuffer) removePTSLocked(lo, hi time.Duration, drop func(f *codedFrame) bool) {
	if len(tb.frames) == 0 || hi <= lo || lo > tb.maxPTS || hi <= tb.minPTS {
		return
	}
	dlo, dhi := satAdd(lo, -tb.maxOff), satAdd(hi, -tb.minOff)
	fs := tb.frames
	i0 := sort.Search(len(fs), func(i int) bool { return fs[i].DTS >= dlo })
	i1 := sort.Search(len(fs), func(i int) bool { return fs[i].DTS > dhi })
	tb.work += 2 * searchCost(len(fs))
	tb.removeSpanLocked(i0, i1, func(o *codedFrame) bool {
		return o.PTS >= lo && o.PTS < hi && (drop == nil || drop(o))
	})
}

func searchCost(n int) int {
	b := 1
	for n > 1 {
		n >>= 1
		b++
	}
	return b
}

// removeRange implements the coded frame removal algorithm for one track
// buffer: frames with start <= PTS < end, then their dependants up to the
// next random access point.
func (tb *TrackBuffer) removeRange(start, end time.Duration) {
	tb.mu.Lock()
	if tb.removeWhereLocked(func(f *codedFrame) bool { return f.PTS >= start && f.PTS < end }) {
		tb.recomputeBoundsLocked()
	}
	tb.mu.Unlock()
	tb.wake()
}

// add runs the overlap removal of the coded frame processing algorithm
// and stores f. Each removal is a PTS range: it is skipped when no
// stored frame can fall in it and otherwise narrowed to a decode index
// range, so sequential appends cost O(1) per frame (security review 3,
// M2: the full rescans made one 16 KiB append block for seconds).
func (tb *TrackBuffer) add(f codedFrame) {
	frameEnd := f.end()
	tb.mu.Lock()
	if !tb.lastDTSSet && len(tb.frames) > 0 && f.PTS < tb.maxEnd {
		// a frame whose presentation interval contains the start of f:
		// audio frames are removed (Chromium trims them; dropping the
		// whole frame is the simple splice), video frames only when f
		// starts within 1 µs of them (the remove window timestamp)
		lo := satAdd(f.PTS, -tb.maxFrameDur)
		if tb.kind != media.KindAudio {
			lo = max(lo, f.PTS-time.Microsecond+1)
		}
		tb.removePTSLocked(lo, f.PTS, func(o *codedFrame) bool { return o.end() > f.PTS })
	}
	if tb.highestEndSet && tb.highestEnd <= f.PTS {
		tb.removePTSLocked(tb.highestEnd, frameEnd, nil)
	} else if !tb.highestEndSet {
		tb.removePTSLocked(f.PTS, frameEnd, nil)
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
	// front: drop GOP by GOP while their frames all end before
	// cur-keepBehind (cut index found first, then one move: GOP-by-GOP
	// moves were quadratic with all-key streams)
	cut := 0
	for tb.bytes > before-need && cut < len(tb.frames) {
		// GOP = frames[cut .. next key)
		j := cut + 1
		for j < len(tb.frames) && !tb.frames[j].Key {
			j++
		}
		ok := true
		for k := cut; k < j; k++ {
			if tb.frames[k].end() > cur-keepBehind {
				ok = false
				break
			}
		}
		if !ok {
			break
		}
		for k := cut; k < j; k++ {
			tb.bytes -= tb.frames[k].cost()
			tb.unpinCfgLocked(tb.frames[k].cfg)
		}
		cut = j
	}
	if cut > 0 {
		n := copy(tb.frames, tb.frames[cut:])
		for k := n; k < len(tb.frames); k++ {
			tb.frames[k] = codedFrame{}
		}
		tb.frames = tb.frames[:n]
		tb.gen++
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
			tb.bytes -= tb.frames[k].cost()
			tb.unpinCfgLocked(tb.frames[k].cfg)
			tb.frames[k] = codedFrame{}
		}
		tb.frames = tb.frames[:j]
		tb.gen++
		// later appends continue from scratch
		tb.lastDTSSet, tb.highestEndSet, tb.needRAP = false, false, true
	}
	freed := before - tb.bytes
	if freed > 0 {
		tb.shrinkFramesLocked()
		tb.recomputeBoundsLocked()
	}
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
			if f.PTS <= satAdd(r.target, tol/2) && satAdd(f.end(), tol) > r.target {
				covered = true
			}
			// the last key frame at or before the target, else the
			// first one just after it (within the fudge room)
			if f.Key && f.PTS <= satAdd(r.target, tol/2) {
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
	// stream ended, then playback stops at the gap's start). With
	// B-frames the next frame in decode order is often presented several
	// frames later (H.264 I0 P4 B2 B1 B3): only a jump in decode time
	// too is a gap (Chromium detects discontinuities on DTS).
	if tol := tb.tolerance(); f.PTS > satAdd(r.lastEnd, tol) && f.DTS > satAdd(r.lastDTS, tol) {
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
	dts := tb.frames[idx].DTS
	tol := tb.tolerance()
	for i := idx + 1; i < len(tb.frames) && satAdd(end, tol) <= t; i++ {
		f := &tb.frames[i]
		// (reordered frames jump ahead in PTS, not in DTS: see Next)
		if f.PTS > satAdd(end, tol) && f.DTS > satAdd(dts, tol) {
			return false
		}
		dts = f.DTS
		if e := f.end(); e > end {
			end = e
		}
	}
	return satAdd(end, tol) > t
}
