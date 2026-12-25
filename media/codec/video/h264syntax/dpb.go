package h264syntax

import "sort"

// Reference marking of one field.
const (
	refNone  uint8 = 0
	refShort uint8 = 1
	refLong  uint8 = 2
)

// MaxDPBFrames is the largest DPB (in frames) a stream can make a Session
// keep, not counting the picture being decoded.
const MaxDPBFrames = 16

// frameStore is one frame buffer of the DPB: a frame, a complementary
// field pair, or a single field.
type frameStore struct {
	id          int
	pic         *Picture // first decoded picture of the frame (nil for non-existing)
	nonExisting bool
	frameNum    int
	ltIdx       int
	ref         [2]uint8 // marking per field: [0] top, [1] bottom
	has         [2]bool  // field decoded
	poc         [2]int32
	output      bool // needed for output
	direct      bool // non-reference first field waiting for its pair, to be output directly

	frameNumWrap int // derived per picture
}

// reportPOC is the POC pair reported in RefPic. Non-existing frames
// report 0: their POC is unspecified (8.2.5.2) and hardware that
// identifies DPB entries by POC mis-decodes when a non-existing frame's
// computed POC collides with a real one (seen on AMD VCN). The computed
// value (POC types 1 and 2) is still used internally to order B lists.
func (f *frameStore) reportPOC() [2]int32 {
	if f.nonExisting {
		return [2]int32{}
	}
	return f.poc
}

func (f *frameStore) anyRef() bool   { return f.ref[0] != refNone || f.ref[1] != refNone }
func (f *frameStore) anyShort() bool { return f.ref[0] == refShort || f.ref[1] == refShort }
func (f *frameStore) anyLong() bool  { return f.ref[0] == refLong || f.ref[1] == refLong }
func (f *frameStore) shortFrame() bool {
	return f.ref[0] == refShort && f.ref[1] == refShort && f.has[0] && f.has[1]
}
func (f *frameStore) longFrame() bool {
	return f.ref[0] == refLong && f.ref[1] == refLong && f.has[0] && f.has[1]
}

// framePOC is PicOrderCnt of the frame buffer for output and frame lists.
func (f *frameStore) framePOC() int32 {
	switch {
	case f.has[0] && f.has[1]:
		if f.poc[0] < f.poc[1] {
			return f.poc[0]
		}
		return f.poc[1]
	case f.has[1]:
		return f.poc[1]
	}
	return f.poc[0]
}

// refPOC is PicOrderCnt of an entry of refFrameListXShortTerm when
// decoding a field: only fields marked with mark count.
func (f *frameStore) refPOC(mark uint8) int32 {
	t, b := f.ref[0] == mark && f.has[0], f.ref[1] == mark && f.has[1]
	switch {
	case t && b:
		if f.poc[0] < f.poc[1] {
			return f.poc[0]
		}
		return f.poc[1]
	case b:
		return f.poc[1]
	}
	return f.poc[0]
}

// unmark clears the marking of the fields selected by mask (bit 0 top,
// bit 1 bottom) that carry mark.
func (f *frameStore) unmark(mask int, mark uint8) {
	for p := 0; p < 2; p++ {
		if mask&(1<<p) != 0 && f.ref[p] == mark {
			f.ref[p] = refNone
		}
	}
}

// curPic is the decoding state of the current picture.
type curPic struct {
	pic       *Picture
	hdr       SliceHeader // first slice header
	fs        *frameStore // the first field's frame store when SecondField
	parity    int         // 0 top/frame, 1 bottom
	poc       pocInput
	pocRes    pocResult
	slices    int
	lastFirst [3]int // last first_mb_in_slice per colour plane
	seenSlice [3]bool
	mb0       [3]bool // a slice starting at macroblock 0 was seen, per plane
	mmco5     bool
	refMark   uint8 // marking of the current picture after marking
	ltIdx     int
}

// RefPic describes a reference picture for a hardware API.
type RefPic struct {
	// ID is the caller's picture ID. Non-existing frames (frame_num gaps)
	// carry the ID of the last real reference picture decoded before the
	// gap. ID is -1 for "no reference picture" entries of a list.
	// Non-existing frames report TopPOC = BottomPOC = 0.
	ID int
	// FrameIdx is FrameNum for short-term references and
	// LongTermFrameIdx for long-term references.
	FrameIdx int
	// PicNum is PicNum or LongTermPicNum relative to the current picture
	// (list entries only).
	PicNum   int
	LongTerm bool
	// Top and Bottom tell which fields are referenced: both for a frame
	// (or a frame whose two fields are reference fields), one for a
	// field.
	Top, Bottom bool
	NonExisting bool
	// TopPOC and BottomPOC are the field order counts of the referenced
	// fields (0 for a field that is not referenced).
	TopPOC, BottomPOC int32
}

// Picture is a picture being decoded (a frame or a field).
type Picture struct {
	// ID is the caller's identifier, set by the caller while handling the
	// PictureStart event (before the next Session call). For a second
	// field the Session presets it to the first field's ID and it must
	// not be changed. It is -1 until set.
	ID       int
	FrameNum int
	// Field is set for field pictures, Bottom for bottom fields.
	Field, Bottom bool
	// SecondField is set for the second field of a complementary field
	// pair, which shares the frame (and ID) of the first field.
	SecondField bool
	IDR         bool
	RefIdc      int
	// TopPOC and BottomPOC are TopFieldOrderCnt and BottomFieldOrderCnt.
	// For a first field only its own parity is set; for a second field
	// the other parity holds the first field's value.
	TopPOC, BottomPOC int32
	// POC is PicOrderCnt(CurrPic).
	POC int32
	// RefTopPOC and RefBottomPOC are the field order counts the picture
	// keeps in the DPB, as a reference and for output: TopPOC and
	// BottomPOC, except for a picture with MMCO5, whose counts are reset
	// after decoding (8.2.1: the smaller one becomes 0). Hardware that
	// identifies DPB entries by POC (AMD VCN through Mesa) needs these
	// for the current picture, since later pictures reference it with
	// them; TopPOC/BottomPOC are the values the decoding process of the
	// picture itself uses (temporal direct, implicit weights).
	RefTopPOC, RefBottomPOC int32
	// LongTermRef is set when the picture will be marked as a long-term
	// reference (IDR with long_term_reference_flag, or MMCO 6).
	LongTermRef bool
	// MMCO5 is set when the picture carries memory_management_control_
	// operation 5.
	MMCO5 bool
	SPS   *SPS
	PPS   *PPS
	// RefFrames are the DPB's reference frames before the marking of this
	// picture, after frame_num gap handling: VA-API's ReferenceFrames.
	// Non-existing frames are included (NonExisting set); a back end may
	// drop them, since their IDs duplicate a real reference.
	RefFrames []RefPic
	// Header is the first slice header of the picture.
	Header *SliceHeader
}

// picNumF etc.: list entry identity for modification.
type listEntry struct {
	fs     *frameStore
	parity int // 0 top, 1 bottom, 2 frame
	long   bool
	picNum int // PicNum or LongTermPicNum
}

func (s *Session) computeFrameNumWrap(frameNum int) {
	maxFN := s.active.MaxFrameNum()
	for _, f := range s.dpb {
		if f.frameNum > frameNum {
			f.frameNumWrap = f.frameNum - maxFN
		} else {
			f.frameNumWrap = f.frameNum
		}
	}
}

// ---- reference marking (8.2.5) ----

func (s *Session) numRefFrames() (short, long int) {
	for _, f := range s.dpb {
		if f.anyShort() {
			short++
		}
		if f.anyLong() {
			long++
		}
	}
	return
}

// slidingWindow implements 8.2.5.3 for a current picture with frame_num
// frameNum (the frame_num wraps are computed relative to it).
func (s *Session) slidingWindow(frameNum int) {
	max := s.active.MaxNumRefFrames
	if max < 1 {
		max = 1
	}
	s.computeFrameNumWrap(frameNum)
	for {
		short, long := s.numRefFrames()
		if short+long < max || short == 0 {
			return
		}
		var victim *frameStore
		for _, f := range s.dpb {
			if f.anyShort() && (victim == nil || f.frameNumWrap < victim.frameNumWrap) {
				victim = f
			}
		}
		victim.unmark(3, refShort)
	}
}

// markCurrent runs the reference marking for the current (reference)
// picture before it is stored.
func (s *Session) markCurrent() {
	c := &s.cur
	h := &c.hdr
	if h.IDR {
		for _, f := range s.dpb {
			f.ref = [2]uint8{}
		}
		if h.LongTermReference {
			c.refMark, c.ltIdx = refLong, 0
			s.maxLongTermFrameIdx = 0
		} else {
			c.refMark = refShort
			s.maxLongTermFrameIdx = -1
		}
		return
	}
	c.refMark = refShort
	if !h.AdaptiveRefPicMarking {
		if c.pic.SecondField && c.fs != nil && c.fs.ref[1-c.parity] == refShort {
			return
		}
		s.slidingWindow(h.FrameNum)
		return
	}
	field := h.FieldPic
	currPicNum := h.FrameNum
	if field {
		currPicNum = 2*h.FrameNum + 1
	}
	s.computeFrameNumWrap(h.FrameNum)
	for i := 0; i < h.NumMMCO; i++ {
		m := &h.MMCO[i]
		switch m.Op {
		case 1:
			picNumX := currPicNum - (m.DifferenceOfPicNumsMinus1 + 1)
			if f, mask := s.findShort(picNumX, field); f != nil {
				f.unmark(mask, refShort)
			}
		case 2:
			if f, mask := s.findLong(m.LongTermPicNum, field); f != nil {
				f.unmark(mask, refLong)
			}
		case 3:
			picNumX := currPicNum - (m.DifferenceOfPicNumsMinus1 + 1)
			f, mask := s.findShort(picNumX, field)
			if f == nil || m.LongTermFrameIdx > s.maxLongTermFrameIdx {
				continue // stream error: ignore the operation
			}
			for _, g := range s.dpb {
				if g != f && g.anyLong() && g.ltIdx == m.LongTermFrameIdx {
					g.unmark(3, refLong)
				}
			}
			if f.anyLong() && f.ltIdx != m.LongTermFrameIdx {
				f.unmark(3, refLong)
			}
			for p := 0; p < 2; p++ {
				if mask&(1<<p) != 0 {
					f.ref[p] = refLong
				}
			}
			f.ltIdx = m.LongTermFrameIdx
		case 4:
			s.maxLongTermFrameIdx = m.MaxLongTermFrameIdxPlus1 - 1
			for _, g := range s.dpb {
				if g.anyLong() && g.ltIdx > s.maxLongTermFrameIdx {
					g.unmark(3, refLong)
				}
			}
		case 5:
			for _, g := range s.dpb {
				g.ref = [2]uint8{}
			}
			s.maxLongTermFrameIdx = -1
			c.mmco5 = true
		case 6:
			if m.LongTermFrameIdx > s.maxLongTermFrameIdx {
				continue
			}
			for _, g := range s.dpb {
				if g == c.fs {
					continue
				}
				if g.anyLong() && g.ltIdx == m.LongTermFrameIdx {
					g.unmark(3, refLong)
				}
			}
			if c.fs != nil && c.fs.anyLong() && c.fs.ltIdx != m.LongTermFrameIdx {
				c.fs.unmark(3, refLong)
			}
			c.refMark, c.ltIdx = refLong, m.LongTermFrameIdx
		}
	}
}

// findShort finds the short-term picture with PicNum picNum. The mask
// selects its fields (3 for a frame).
func (s *Session) findShort(picNum int, field bool) (*frameStore, int) {
	if !field {
		for _, f := range s.dpb {
			if f.shortFrame() && f.frameNumWrap == picNum {
				return f, 3
			}
		}
		return nil, 0
	}
	wrap, parity := s.fieldOf(picNum)
	for _, f := range s.dpb {
		if f.ref[parity] == refShort && f.has[parity] && f.frameNumWrap == wrap {
			return f, 1 << parity
		}
	}
	return nil, 0
}

// findLong finds the long-term picture with LongTermPicNum num.
func (s *Session) findLong(num int, field bool) (*frameStore, int) {
	if !field {
		for _, f := range s.dpb {
			if f.longFrame() && f.ltIdx == num {
				return f, 3
			}
		}
		return nil, 0
	}
	idx, parity := s.fieldOf(num)
	for _, f := range s.dpb {
		if f.ref[parity] == refLong && f.has[parity] && f.ltIdx == idx {
			return f, 1 << parity
		}
	}
	return nil, 0
}

// fieldOf splits a field PicNum/LongTermPicNum into the frame value and
// the field parity, relative to the current field.
func (s *Session) fieldOf(n int) (int, int) {
	same := n&1 == 1
	v := n >> 1 // floor division, also for negative n
	if same {
		return v, s.cur.parity
	}
	return v, 1 - s.cur.parity
}

// ---- output and storage (C.4.4, C.4.5) ----

func (s *Session) emit(e Event) { s.events = append(s.events, e) }

// idInUse reports whether a frame store other than skip still uses id.
func (s *Session) idInUse(id int, skip *frameStore) bool {
	for _, f := range s.dpb {
		if f != skip && f.id == id {
			return true
		}
	}
	if s.direct != nil && s.direct != skip && s.direct.id == id {
		return true
	}
	if s.hasCur && s.cur.pic.ID == id {
		return true
	}
	return s.holdID >= 0 && s.holdID == id
}

// removeAt removes dpb[i] and releases its ID when no longer used.
func (s *Session) removeAt(i int) {
	f := s.dpb[i]
	copy(s.dpb[i:], s.dpb[i+1:])
	s.dpb[len(s.dpb)-1] = nil
	s.dpb = s.dpb[:len(s.dpb)-1]
	s.releaseFS(f)
}

func (s *Session) releaseFS(f *frameStore) {
	if s.lastFS == f {
		s.lastFS = nil
	}
	if !s.idInUse(f.id, f) && f.id >= 0 {
		s.emit(Event{Kind: EventRelease, ID: f.id})
	}
}

// removeUnused removes frame stores that are neither referenced nor
// waiting for output.
func (s *Session) removeUnused() {
	for i := 0; i < len(s.dpb); {
		f := s.dpb[i]
		if !f.anyRef() && !f.output {
			s.removeAt(i)
			continue
		}
		i++
	}
}

func (s *Session) outputFS(f *frameStore) {
	f.output = false
	s.emit(Event{Kind: EventOutput, ID: f.id, Pic: f.pic, POC: f.framePOC()})
}

// smallestOutput returns the index of the frame store waiting for output
// with the smallest POC, or -1.
func (s *Session) smallestOutput() int {
	best := -1
	for i, f := range s.dpb {
		if f.output && (best < 0 || f.framePOC() < s.dpb[best].framePOC()) {
			best = i
		}
	}
	return best
}

// bump outputs one picture (C.4.5.3). It reports false when nothing is
// waiting for output.
func (s *Session) bump() bool {
	i := s.smallestOutput()
	if i < 0 {
		return false
	}
	f := s.dpb[i]
	s.outputFS(f)
	if !f.anyRef() {
		s.removeAt(i)
	}
	return true
}

func (s *Session) numOutput() int {
	n := 0
	for _, f := range s.dpb {
		if f.output {
			n++
		}
	}
	return n
}

// flushDPB empties the DPB: with output, by bumping everything; without,
// by dropping pictures still waiting for output.
func (s *Session) flushDPB(output bool) {
	s.flushDirect()
	for _, f := range s.dpb {
		f.ref = [2]uint8{}
		if !output {
			f.output = false
		}
	}
	for s.bump() {
	}
	s.removeUnused()
	s.lastFS = nil
}

// flushDirect outputs a pending direct-output field.
func (s *Session) flushDirect() {
	if f := s.direct; f != nil {
		s.direct = nil
		s.outputFS(f)
		s.releaseFS(f)
	}
}

// dpbCap is the number of frame buffers for storage.
func (s *Session) dpbCap() int {
	n := s.dpbSize
	if n < 1 {
		n = 1
	}
	return n
}

// evictForSpace frees a frame buffer when the DPB is full of reference
// frames that need no output (only possible with a non-conforming
// stream): the short-term (else long-term) frame with the smallest
// FrameNumWrap loses its marking.
func (s *Session) evictForSpace(frameNum int) bool {
	s.computeFrameNumWrap(frameNum)
	var victim *frameStore
	for _, f := range s.dpb {
		if f.anyShort() && (victim == nil || f.frameNumWrap < victim.frameNumWrap) {
			victim = f
		}
	}
	if victim == nil {
		for _, f := range s.dpb {
			if f.anyRef() && (victim == nil || f.ltIdx < victim.ltIdx) {
				victim = f
			}
		}
	}
	if victim == nil {
		return false
	}
	victim.ref = [2]uint8{}
	s.removeUnused()
	return true
}

// storeCurrent stores the decoded current picture (C.4.4 and C.4.5).
func (s *Session) storeCurrent() {
	c := &s.cur
	p := c.pic
	ref := p.RefIdc != 0
	if p.SecondField && c.fs != nil {
		f := c.fs
		f.has[c.parity] = true
		f.poc[c.parity] = refPOCOf(p, c.parity)
		if ref {
			f.ref[c.parity] = c.refMark
			if c.refMark == refLong {
				f.ltIdx = c.ltIdx
			}
		}
		s.lastFS = nil
		if f.direct {
			s.direct = nil
			s.outputFS(f)
			s.releaseFS(f)
			return
		}
		s.reorderBump()
		return
	}
	if p.IDR || c.mmco5 {
		s.flushDPB(!(p.IDR && c.hdr.NoOutputOfPriorPics))
	} else {
		s.removeUnused()
	}
	f := &frameStore{id: p.ID, pic: p, frameNum: p.FrameNum, output: true}
	if c.mmco5 {
		f.frameNum = 0
	}
	if p.Field {
		f.has[c.parity] = true
		f.poc[c.parity] = refPOCOf(p, c.parity)
	} else {
		f.has = [2]bool{true, true}
		f.poc = [2]int32{p.RefTopPOC, p.RefBottomPOC}
	}
	if ref {
		for q := 0; q < 2; q++ {
			if f.has[q] {
				f.ref[q] = c.refMark
			}
		}
		f.ltIdx = c.ltIdx
	}
	for len(s.dpb) >= s.dpbCap() {
		if !ref {
			if i := s.smallestOutput(); i < 0 || f.framePOC() < s.dpb[i].framePOC() {
				// Output directly without storing (C.4.5.2).
				if p.Field {
					f.direct = true
					s.direct = f
					s.lastFS = f
					return
				}
				s.outputFS(f)
				s.releaseFS(f)
				return
			}
		}
		if !s.bump() && !s.evictForSpace(p.FrameNum) {
			break // cannot happen: a full DPB has a reference to evict
		}
	}
	if len(s.dpb) >= MaxDPBFrames+1 {
		// Defensive bound; unreachable with dpbCap <= 16.
		s.outputFS(f)
		s.releaseFS(f)
		return
	}
	s.dpb = append(s.dpb, f)
	if p.Field {
		s.lastFS = f
		return
	}
	s.lastFS = nil
	s.reorderBump()
}

// reorderBump outputs pictures while more than max_num_reorder_frames
// are waiting (when the SPS signals it).
func (s *Session) reorderBump() {
	if s.numReorder < 0 {
		return
	}
	for s.numOutput() > s.numReorder {
		if !s.bump() {
			return
		}
	}
}

func refPOCOf(p *Picture, parity int) int32 {
	if parity == 1 {
		return p.RefBottomPOC
	}
	return p.RefTopPOC
}

// ---- frame_num gaps (8.2.5.2) ----

func (s *Session) fillFrameNumGap(h *SliceHeader) error {
	sps := s.active
	maxFN := sps.MaxFrameNum()
	if s.lastRefID < 0 {
		return nil // no reference decoded yet (stream started mid-way)
	}
	start := (s.prevRefFrameNum + 1) % maxFN
	gap := (h.FrameNum - start + maxFN) % maxFN
	if gap == 0 {
		return nil
	}
	// The non-existing frames borrow lastRefID; keep it from being
	// released while the gap pushes its real frame out.
	id := s.lastRefID
	s.holdID = id
	defer func() {
		s.holdID = -1
		if !s.idInUse(id, nil) {
			s.emit(Event{Kind: EventRelease, ID: id})
		}
	}()
	keep := sps.MaxNumRefFrames
	if keep < 1 {
		keep = 1
	}
	skip := gap - keep
	if skip < 0 {
		skip = 0
	}
	if skip > 0 {
		// The skipped non-existing frames would all leave the sliding
		// window again; they push out every short-term reference.
		for _, f := range s.dpb {
			f.unmark(3, refShort)
		}
		s.removeUnused()
		// Fast-forward POC state across the skipped non-existing frames in O(1)
		// instead of looping up to 65535 times calling POC type 1's cycle sum.
		if sps.PicOrderCntType != 0 {
			// Step i=0 to check/apply any wrap from prevFrameNum to start.
			in0 := pocInput{refIdc: 1, frameNum: start}
			res0, err := s.poc.compute(sps, in0)
			if err != nil {
				return err
			}
			s.poc.update(sps, in0, res0, false, 0)
			if skip > 1 {
				// Over i=1..skip-1, frameNum advances consecutively by 1 mod maxFN,
				// so it wraps from maxFN-1 to 0 at most once iff start+skip-1 >= maxFN.
				if start+skip-1 >= maxFN {
					s.poc.prevFrameNumOffset += int64(maxFN)
				}
				lastSkipped := (start + skip - 1) % maxFN
				s.poc.prevFrameNum = lastSkipped
				// Validate POC at the end of the skipped run so overflows still fail.
				if _, err := s.poc.compute(sps, pocInput{refIdc: 1, frameNum: lastSkipped}); err != nil {
					return err
				}
			}
		}
		s.prevRefFrameNum = (start + skip - 1) % maxFN
	}
	for i := skip; i < gap; i++ {
		fn := (start + i) % maxFN
		in := pocInput{refIdc: 1, frameNum: fn}
		var res pocResult
		if sps.PicOrderCntType != 0 {
			var err error
			if res, err = s.poc.compute(sps, in); err != nil {
				return err
			}
		}
		s.slidingWindow(fn)
		s.removeUnused()
		for len(s.dpb) >= s.dpbCap() {
			if !s.bump() && !s.evictForSpace(fn) {
				break
			}
		}
		// The check is defensive: a full DPB always has a reference to evict.
		if len(s.dpb) < s.dpbCap() {
			s.dpb = append(s.dpb, &frameStore{
				id: id, nonExisting: true, frameNum: fn,
				ref: [2]uint8{refShort, refShort}, has: [2]bool{true, true},
				poc: [2]int32{res.top, res.bottom},
			})
		}
		if sps.PicOrderCntType != 0 {
			s.poc.update(sps, in, res, false, 0)
		}
		s.prevRefFrameNum = fn
	}
	return nil
}

// ---- reference lists (8.2.4) ----

func (s *Session) refPicOf(e listEntry) RefPic {
	if e.fs == nil {
		return RefPic{ID: -1}
	}
	f := e.fs
	r := RefPic{ID: f.id, PicNum: e.picNum, LongTerm: e.long, NonExisting: f.nonExisting}
	poc := f.reportPOC()
	if e.long {
		r.FrameIdx = f.ltIdx
	} else {
		r.FrameIdx = f.frameNum
	}
	switch e.parity {
	case 0:
		r.Top, r.TopPOC = true, poc[0]
	case 1:
		r.Bottom, r.BottomPOC = true, poc[1]
	default:
		r.Top, r.Bottom = true, true
		r.TopPOC, r.BottomPOC = poc[0], poc[1]
	}
	return r
}

// refFrames lists the DPB's reference frames (Picture.RefFrames).
func (s *Session) refFrames(dst []RefPic) []RefPic {
	for _, f := range s.dpb {
		if !f.anyRef() {
			continue
		}
		r := RefPic{ID: f.id, NonExisting: f.nonExisting, FrameIdx: f.frameNum}
		poc := f.reportPOC()
		if f.anyLong() {
			r.LongTerm, r.FrameIdx = true, f.ltIdx
		}
		if f.ref[0] != refNone && f.has[0] {
			r.Top, r.TopPOC = true, poc[0]
		}
		if f.ref[1] != refNone && f.has[1] {
			r.Bottom, r.BottomPOC = true, poc[1]
		}
		dst = append(dst, r)
	}
	return dst
}

// initLists builds the initial reference picture lists for the current
// slice into s.l0/s.l1 (entries, not truncated).
func (s *Session) initLists(h *SliceHeader) {
	s.l0, s.l1 = s.l0[:0], s.l1[:0]
	s.computeFrameNumWrap(h.FrameNum)
	curPOC := s.cur.pic.POC
	if !h.FieldPic {
		var short, long []*frameStore
		for _, f := range s.dpb {
			if f.shortFrame() {
				short = append(short, f)
			} else if f.longFrame() {
				long = append(long, f)
			}
		}
		sort.SliceStable(long, func(i, j int) bool { return long[i].ltIdx < long[j].ltIdx })
		if h.IsP() {
			sort.SliceStable(short, func(i, j int) bool { return short[i].frameNumWrap > short[j].frameNumWrap })
			for _, f := range short {
				s.l0 = append(s.l0, listEntry{fs: f, parity: 2, picNum: f.frameNumWrap})
			}
			for _, f := range long {
				s.l0 = append(s.l0, listEntry{fs: f, parity: 2, long: true, picNum: f.ltIdx})
			}
			return
		}
		before, after := splitByPOC(short, curPOC, false, (*frameStore).framePOC)
		for _, l := range [2]*[]listEntry{&s.l0, &s.l1} {
			a, b := before, after
			if l == &s.l1 {
				a, b = after, before
			}
			for _, f := range a {
				*l = append(*l, listEntry{fs: f, parity: 2, picNum: f.frameNumWrap})
			}
			for _, f := range b {
				*l = append(*l, listEntry{fs: f, parity: 2, picNum: f.frameNumWrap})
			}
			for _, f := range long {
				*l = append(*l, listEntry{fs: f, parity: 2, long: true, picNum: f.ltIdx})
			}
		}
		s.swapIdenticalB(h)
		return
	}
	// Field decoding (8.2.4.2.2, 8.2.4.2.4, 8.2.4.2.5).
	var short, long []*frameStore
	for _, f := range s.dpb {
		if f.anyShort() {
			short = append(short, f)
		}
		if f.anyLong() {
			long = append(long, f)
		}
	}
	sort.SliceStable(long, func(i, j int) bool { return long[i].ltIdx < long[j].ltIdx })
	if h.IsP() {
		sort.SliceStable(short, func(i, j int) bool { return short[i].frameNumWrap > short[j].frameNumWrap })
		s.l0 = s.alternate(s.l0, short, refShort)
		s.l0 = s.alternate(s.l0, long, refLong)
		return
	}
	shortPOC := func(f *frameStore) int32 { return f.refPOC(refShort) }
	before, after := splitByPOC(short, curPOC, true, shortPOC)
	l0 := append(append([]*frameStore{}, before...), after...)
	l1 := append(append([]*frameStore{}, after...), before...)
	s.l0 = s.alternate(s.l0, l0, refShort)
	s.l0 = s.alternate(s.l0, long, refLong)
	s.l1 = s.alternate(s.l1, l1, refShort)
	s.l1 = s.alternate(s.l1, long, refLong)
	s.swapIdenticalB(h)
}

// splitByPOC splits short-term entries into those before the current
// POC (descending POC; "<=" when orEqual) and after it (ascending).
func splitByPOC(list []*frameStore, cur int32, orEqual bool, poc func(*frameStore) int32) (before, after []*frameStore) {
	for _, f := range list {
		p := poc(f)
		if p < cur || (orEqual && p == cur) {
			before = append(before, f)
		} else {
			after = append(after, f)
		}
	}
	sort.SliceStable(before, func(i, j int) bool { return poc(before[i]) > poc(before[j]) })
	sort.SliceStable(after, func(i, j int) bool { return poc(after[i]) < poc(after[j]) })
	return
}

// alternate appends the fields of frames in field-parity alternation,
// starting with the parity of the current field (8.2.4.2.5).
func (s *Session) alternate(dst []listEntry, frames []*frameStore, mark uint8) []listEntry {
	same := s.cur.parity
	idx := [2]int{0, 0} // next frame index per parity
	next := func(par int) *frameStore {
		for idx[par] < len(frames) {
			f := frames[idx[par]]
			idx[par]++
			if f.ref[par] == mark && f.has[par] {
				return f
			}
		}
		return nil
	}
	par := same
	for {
		f := next(par)
		if f == nil {
			// One parity exhausted: append the rest of the other.
			other := 1 - par
			for g := next(other); g != nil; g = next(other) {
				dst = append(dst, s.fieldEntry(g, other, mark))
			}
			return dst
		}
		dst = append(dst, s.fieldEntry(f, par, mark))
		par = 1 - par
	}
}

func (s *Session) fieldEntry(f *frameStore, parity int, mark uint8) listEntry {
	e := listEntry{fs: f, parity: parity, long: mark == refLong}
	base := f.frameNumWrap
	if e.long {
		base = f.ltIdx
	}
	if parity == s.cur.parity {
		e.picNum = 2*base + 1
	} else {
		e.picNum = 2 * base
	}
	return e
}

func (s *Session) swapIdenticalB(h *SliceHeader) {
	if len(s.l1) <= 1 || len(s.l1) != len(s.l0) {
		return
	}
	for i := range s.l1 {
		if s.l1[i].fs != s.l0[i].fs || s.l1[i].parity != s.l0[i].parity {
			return
		}
	}
	s.l1[0], s.l1[1] = s.l1[1], s.l1[0]
}

// modifyList applies ref_pic_list_modification to list (8.2.4.3) and
// returns it truncated/extended to n entries.
func (s *Session) modifyList(list []listEntry, h *SliceHeader, which, n int) []listEntry {
	if len(list) > n {
		list = list[:n]
	}
	for len(list) < n+1 {
		list = append(list, listEntry{})
	}
	if !h.RefPicListModFlag[which] {
		return list[:n]
	}
	field := h.FieldPic
	maxPicNum := s.active.MaxFrameNum()
	currPicNum := h.FrameNum
	if field {
		maxPicNum *= 2
		currPicNum = 2*h.FrameNum + 1
	}
	picNumPred := currPicNum
	refIdx := 0
	for k := 0; k < h.NumRefPicListMod[which] && refIdx <= n; k++ {
		m := h.RefPicListMod[which][k]
		var target listEntry
		var num int
		if m.Idc < 2 {
			d := m.Value + 1
			var noWrap int
			if m.Idc == 0 {
				noWrap = picNumPred - d
				if noWrap < 0 {
					noWrap += maxPicNum
				}
			} else {
				noWrap = picNumPred + d
				if noWrap >= maxPicNum {
					noWrap -= maxPicNum
				}
			}
			picNumPred = noWrap
			num = noWrap
			if num > currPicNum {
				num -= maxPicNum
			}
			if f, mask := s.findShort(num, field); f != nil {
				target = listEntry{fs: f, parity: maskParity(mask), picNum: num}
			}
		} else {
			num = m.Value
			if f, mask := s.findLong(num, field); f != nil {
				target = listEntry{fs: f, parity: maskParity(mask), long: true, picNum: num}
			}
		}
		// Shift and insert (8.2.4.3.1 / 8.2.4.3.2).
		copy(list[refIdx+1:n+1], list[refIdx:n])
		list[refIdx] = target
		refIdx++
		nIdx := refIdx
		for c := refIdx; c <= n; c++ {
			e := list[c]
			if e.fs != nil && e.fs == target.fs && e.parity == target.parity && e.long == target.long {
				continue // the later copy of the inserted picture
			}
			list[nIdx] = e
			nIdx++
		}
		for ; nIdx <= n; nIdx++ {
			list[nIdx] = listEntry{}
		}
	}
	return list[:n]
}

func maskParity(mask int) int {
	switch mask {
	case 1:
		return 0
	case 2:
		return 1
	}
	return 2
}
