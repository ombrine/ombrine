package h264syntax

import "bytes"

// EventKind tells what an Event reports.
type EventKind uint8

const (
	// EventNewSequence: a new (or changed) SPS was activated. All
	// pictures of the previous sequence have been output or released
	// before this event. Event.SPS is the new SPS; DPBSize the number
	// of frame buffers the DPB may hold (the caller needs DPBSize+1
	// surfaces, plus whatever it keeps for display).
	EventNewSequence EventKind = iota + 1
	// EventPictureStart: a new picture begins. The caller sets Pic.ID
	// (unless Pic.SecondField) before calling the Session again.
	EventPictureStart
	// EventSlice: one slice of the current picture, with its header,
	// NAL unit (escaped, as passed to Push) and reference lists.
	EventSlice
	// EventPictureEnd: all slices of Pic have been delivered.
	EventPictureEnd
	// EventOutput: the frame with ID is next in output (display) order.
	// Pic is the first decoded picture of that frame (nil never).
	EventOutput
	// EventRelease: the frame with ID is no longer needed by the DPB
	// (output done, not referenced); the caller may reuse the ID.
	EventRelease
)

func (k EventKind) String() string {
	switch k {
	case EventNewSequence:
		return "NewSequence"
	case EventPictureStart:
		return "PictureStart"
	case EventSlice:
		return "Slice"
	case EventPictureEnd:
		return "PictureEnd"
	case EventOutput:
		return "Output"
	case EventRelease:
		return "Release"
	}
	return "?"
}

// Event is one step of the decoding process for the caller. Pointers and
// slices in an Event are valid until the next call into the Session,
// except Pic (and the SPS/PPS it points to), which stays valid.
type Event struct {
	Kind EventKind
	// NewSequence
	SPS        *SPS
	DPBSize    int
	NumReorder int // max_num_reorder_frames (with LowLatency: SPS.RealTimeReorder), -1 when unknown
	// PictureStart, Slice, PictureEnd, Output
	Pic *Picture
	// Slice
	Header   *SliceHeader
	NAL      []byte
	RefList0 []RefPic // num_ref_idx_l0_active entries (0 for I slices)
	RefList1 []RefPic // num_ref_idx_l1_active entries (B slices)
	// Output, Release
	ID int
	// Output: PicOrderCnt of the frame (the smaller field POC).
	POC int32
}

// Features records stream properties hardware decoders often lack.
type Features uint32

const (
	FeatureFMO              Features = 1 << iota // slice groups (num_slice_groups > 1)
	FeatureASO                                   // arbitrary slice order
	FeatureRedundantSlices                       // redundant_pic_cnt > 0 (dropped)
	FeatureDataPartitioning                      // NAL types 2-4 (rejected)
	Feature444                                   // chroma_format_idc 3
	Feature422                                   // chroma_format_idc 2
	FeatureMonochrome                            // chroma_format_idc 0
	FeatureHighBitDepth                          // bit depth > 8
	FeatureSeparatePlanes                        // separate_colour_plane_flag
	FeatureInterlaced                            // field pictures or MBAFF
	FeatureFrameNumGap                           // frame_num gaps filled
	FeatureSPSwitching                           // SP/SI slices
	FeatureMVC                                   // SVC/MVC/3D NAL units skipped
)

// Session tracks parameter sets and the decoded picture buffer of one
// stream and turns NAL units into Events. It is driven by one goroutine.
type Session struct {
	lim Limits
	sps [32]*SPS
	pps [256]*PPS

	active     *SPS
	dpbSize    int
	numReorder int

	hasCur bool
	cur    curPic
	hdr    SliceHeader // header of the slice being parsed
	r      BitReader

	poc                 pocState
	prevRefFrameNum     int
	lastRefID           int
	maxLongTermFrameIdx int // -1: no long-term frame indices

	dpb    []*frameStore
	holdID int         // ID kept alive during frame_num gap filling, or -1
	lastFS *frameStore // frame store of a first field waiting for its pair
	direct *frameStore // non-reference first field to be output directly

	events []Event
	l0, l1 []listEntry
	ref0   []RefPic
	ref1   []RefPic

	features Features

	// AllocID, when set, is called at every PictureStart that is not a
	// second field and returns the picture's ID (Picture.ID is set from
	// it before the event is emitted). It is needed with PushAccessUnit,
	// which processes further NAL units before the caller sees the
	// events. Without it the caller assigns Pic.ID while handling the
	// PictureStart event, before its next call into the Session.
	AllocID func(*Picture) int

	// LowLatency (real-time streams such as WebRTC): when the SPS does
	// not signal max_num_reorder_frames, pictures of a stream that cannot
	// reorder in practice (SPS.RealTimeReorder) are output as soon as
	// they are decoded instead of when the DPB fills. Set it before the
	// first NAL unit.
	LowLatency bool
}

// NewSession returns a Session with the given limits (zero fields take
// the defaults).
func NewSession(l Limits) *Session {
	return &Session{
		lim:                 l.withDefaults(),
		lastRefID:           -1,
		holdID:              -1,
		maxLongTermFrameIdx: -1,
		numReorder:          -1,
		dpb:                 make([]*frameStore, 0, MaxDPBFrames+1),
	}
}

// Features returns the features seen so far.
func (s *Session) Features() Features { return s.features }

// ActiveSPS returns the active SPS, or nil.
func (s *Session) ActiveSPS() *SPS { return s.active }

// SPSByID and PPSByID return stored parameter sets, or nil.
func (s *Session) SPSByID(id int) *SPS {
	if id < 0 || id >= len(s.sps) {
		return nil
	}
	return s.sps[id]
}

func (s *Session) PPSByID(id int) *PPS {
	if id < 0 || id >= len(s.pps) {
		return nil
	}
	return s.pps[id]
}

// PushAccessUnit splits an Annex B access unit (or any Annex B chunk)
// and pushes every NAL unit, then ends the access unit when endAU is
// set (as for one MP4 sample or one hw.AccessUnit). Processing stops at
// the first error; the events produced so far are returned with it.
// Because the caller sees the events only afterwards, PushAccessUnit
// requires AllocID to be set when picture IDs matter (an Output or
// reference list entry may name a picture started in the same call).
func (s *Session) PushAccessUnit(annexB []byte, endAU bool) (evs []Event, err error) {
	defer recoverErr(&err)
	var all []Event
	nals := 0
	for {
		nal, rest, ok := NextAnnexB(annexB)
		if !ok {
			break
		}
		annexB = rest
		nals++
		if nals > s.lim.MaxNALsPerAU {
			return all, unsupportedf("more than %d NAL units in access unit", s.lim.MaxNALsPerAU)
		}
		if len(nal) > s.lim.MaxNALSize {
			return all, unsupportedf("NAL unit of %d bytes exceeds limit %d", len(nal), s.lim.MaxNALSize)
		}
		ev, err := s.Push(nal)
		all = append(all, ev...)
		if err != nil {
			return all, err
		}
	}
	if endAU {
		ev, err := s.EndAccessUnit()
		all = append(all, ev...)
		if err != nil {
			return all, err
		}
	}
	return all, nil
}

// Push processes one NAL unit (escaped, without start code). The
// returned events are valid until the next call. An error leaves the
// Session usable: the offending NAL unit is dropped.
func (s *Session) Push(nal []byte) (evs []Event, err error) {
	s.events = s.events[:0]
	defer func() {
		if r := recover(); r != nil {
			err = corruptf("internal error: %v", r)
		}
		evs = s.events
	}()
	if len(nal) > s.lim.MaxNALSize {
		return nil, unsupportedf("NAL unit of %d bytes exceeds limit %d", len(nal), s.lim.MaxNALSize)
	}
	nh, err := ParseNALHeader(nal)
	if err != nil {
		return nil, err
	}
	switch nh.Type {
	case NALSlice, NALSliceIDR:
		return nil, s.handleSlice(nal)
	case NALSliceDPA, NALSliceDPB, NALSliceDPC:
		s.features |= FeatureDataPartitioning
		return nil, unsupportedf("data partitioning (NAL type %d)", nh.Type)
	case NALSPS:
		s.finishPicture()
		return nil, s.handleSPS(nal)
	case NALPPS:
		s.finishPicture()
		return nil, s.handlePPS(nal)
	case NALSEI, NALAUD, NALEndOfSeq, NALEndOfStream, NALSubsetSPS, 16, 17, 18:
		if nh.Type == NALSubsetSPS {
			s.features |= FeatureMVC
		}
		s.finishPicture()
	case NALPrefix, NALSliceExt, NALSliceExtDepth:
		s.features |= FeatureMVC
	}
	return nil, nil
}

// EndAccessUnit tells the Session that the current access unit is
// complete (for example at the end of an MP4 sample), so the current
// picture ends without waiting for the next NAL unit.
func (s *Session) EndAccessUnit() (evs []Event, err error) {
	s.events = s.events[:0]
	defer func() {
		if r := recover(); r != nil {
			err = corruptf("internal error: %v", r)
		}
		evs = s.events
	}()
	s.finishPicture()
	return nil, nil
}

// Flush ends the current picture and outputs and releases every picture
// in the DPB (end of stream, or before a seek). The next picture should
// be an IDR picture.
func (s *Session) Flush() (evs []Event, err error) {
	s.events = s.events[:0]
	defer func() {
		if r := recover(); r != nil {
			err = corruptf("internal error: %v", r)
		}
		evs = s.events
	}()
	s.finishPicture()
	s.flushDPB(true)
	s.lastRefID = -1
	return nil, nil
}

func (s *Session) handleSPS(nal []byte) error {
	sps, err := ParseSPS(nal, s.lim)
	if err != nil {
		return err
	}
	if old := s.sps[sps.ID]; old != nil && bytes.Equal(old.Raw, sps.Raw) {
		return nil // identical re-send
	}
	s.sps[sps.ID] = sps
	return nil
}

func (s *Session) handlePPS(nal []byte) error {
	if len(nal) > s.lim.MaxParamSetSize {
		return unsupportedf("PPS of %d bytes", len(nal))
	}
	_, spsID, err := PPSRefSPSID(nal)
	if err != nil {
		return err
	}
	sps := s.sps[spsID]
	if sps == nil {
		return corruptf("PPS refers to missing SPS %d", spsID)
	}
	pps, err := ParsePPS(nal, sps, s.lim)
	if err != nil {
		return err
	}
	if old := s.pps[pps.ID]; old != nil && old.SPS == sps && bytes.Equal(old.Raw, pps.Raw) {
		return nil
	}
	s.pps[pps.ID] = pps
	return nil
}

func hasMMCO5(h *SliceHeader) bool {
	for i := 0; i < h.NumMMCO; i++ {
		if h.MMCO[i].Op == 5 {
			return true
		}
	}
	return false
}

func hasMMCO6(h *SliceHeader) bool {
	for i := 0; i < h.NumMMCO; i++ {
		if h.MMCO[i].Op == 6 {
			return true
		}
	}
	return false
}

// newPicture implements the first-slice detection of 7.4.1.2.4.
func (s *Session) newPicture(h *SliceHeader, sps *SPS) bool {
	if !s.hasCur {
		return true
	}
	p := &s.cur.hdr
	if h.FrameNum != p.FrameNum || h.PPSID != p.PPSID || h.FieldPic != p.FieldPic ||
		h.BottomField != p.BottomField || (h.NALRefIdc == 0) != (p.NALRefIdc == 0) ||
		h.IDR != p.IDR || s.cur.pic.SPS != sps {
		return true
	}
	if sps.PicOrderCntType == 0 && (h.PicOrderCntLsb != p.PicOrderCntLsb || h.DeltaPicOrderCntBottom != p.DeltaPicOrderCntBottom) {
		return true
	}
	if sps.PicOrderCntType == 1 && (h.DeltaPicOrderCnt != p.DeltaPicOrderCnt) {
		return true
	}
	if h.IDR && h.IDRPicID != p.IDRPicID {
		return true
	}
	// A second primary slice starting at macroblock 0 of the same colour
	// plane can only belong to a new picture.
	return h.FirstMbInSlice == 0 && s.cur.mb0[h.ColourPlaneID]
}

func (s *Session) handleSlice(nal []byte) error {
	ppsID, err := SliceHeaderPPSID(nal)
	if err != nil {
		return err
	}
	pps := s.pps[ppsID]
	if pps == nil {
		return corruptf("slice refers to missing PPS %d", ppsID)
	}
	sps := s.sps[pps.SPSID]
	if sps == nil {
		return corruptf("PPS %d refers to missing SPS %d", ppsID, pps.SPSID)
	}
	if pps.SPS != sps {
		// The SPS was replaced since the PPS arrived: reinterpret it.
		np, err := parsePPSRBSP(pps.Raw, sps)
		if err != nil {
			s.pps[ppsID] = nil
			return err
		}
		pps = np
		s.pps[ppsID] = pps
	}
	h := &s.hdr
	if err := parseSliceHeader(&s.r, h, nal, pps, sps); err != nil {
		return err
	}
	s.noteFeatures(sps, pps, h)
	if h.RedundantPicCnt > 0 {
		s.features |= FeatureRedundantSlices
		return nil
	}
	if s.newPicture(h, sps) {
		s.finishPicture()
		if err := s.startPicture(h, pps, sps); err != nil {
			return err
		}
	} else {
		plane := h.ColourPlaneID
		if s.cur.seenSlice[plane] && h.FirstMbInSlice < s.cur.lastFirst[plane] {
			s.features |= FeatureASO
		}
	}
	c := &s.cur
	if c.slices >= s.lim.MaxSlicesPerPicture {
		return unsupportedf("more than %d slices in a picture", s.lim.MaxSlicesPerPicture)
	}
	c.slices++
	plane := h.ColourPlaneID
	c.seenSlice[plane] = true
	c.lastFirst[plane] = h.FirstMbInSlice
	if h.FirstMbInSlice == 0 {
		c.mb0[plane] = true
	}
	ev := Event{Kind: EventSlice, Pic: c.pic, Header: h, NAL: nal}
	if !h.IsI() {
		s.initLists(h)
		l0 := s.modifyList(s.l0, h, 0, h.NumRefIdxL0Active)
		s.ref0 = s.ref0[:0]
		for _, e := range l0 {
			s.ref0 = append(s.ref0, s.refPicOf(e))
		}
		ev.RefList0 = s.ref0
		if h.IsB() {
			l1 := s.modifyList(s.l1, h, 1, h.NumRefIdxL1Active)
			s.ref1 = s.ref1[:0]
			for _, e := range l1 {
				s.ref1 = append(s.ref1, s.refPicOf(e))
			}
			ev.RefList1 = s.ref1
		}
	}
	s.emit(ev)
	return nil
}

func (s *Session) noteFeatures(sps *SPS, pps *PPS, h *SliceHeader) {
	switch sps.ChromaFormatIdc {
	case 0:
		s.features |= FeatureMonochrome
	case 2:
		s.features |= Feature422
	case 3:
		s.features |= Feature444
	}
	if sps.SeparateColourPlane {
		s.features |= FeatureSeparatePlanes
	}
	if sps.BitDepthLuma > 8 || sps.BitDepthChroma > 8 {
		s.features |= FeatureHighBitDepth
	}
	if h.FieldPic || h.MbaffFrame(sps) {
		s.features |= FeatureInterlaced
	}
	if pps.NumSliceGroups > 1 {
		s.features |= FeatureFMO
	}
	if h.SliceType == SliceSP || h.SliceType == SliceSI {
		s.features |= FeatureSPSwitching
	}
}

// activate makes sps the active SPS, starting a new sequence when its
// content differs from the previous one.
func (s *Session) activate(sps *SPS, h *SliceHeader) {
	if s.active == sps {
		return
	}
	if s.active != nil && bytes.Equal(s.active.Raw, sps.Raw) {
		s.active = sps
		return
	}
	if s.active != nil {
		s.flushDPB(!(h.IDR && h.NoOutputOfPriorPics))
	}
	s.active = sps
	s.dpbSize = sps.DPBSize()
	if s.dpbSize > MaxDPBFrames {
		s.dpbSize = MaxDPBFrames
	}
	s.numReorder = sps.NumReorderFrames()
	if s.LowLatency {
		s.numReorder = sps.RealTimeReorder()
	}
	s.poc.reset()
	s.prevRefFrameNum = 0
	s.lastRefID = -1
	s.maxLongTermFrameIdx = -1
	s.emit(Event{Kind: EventNewSequence, SPS: sps, DPBSize: s.dpbSize, NumReorder: s.numReorder})
}

func (s *Session) startPicture(h *SliceHeader, pps *PPS, sps *SPS) error {
	s.activate(sps, h)
	mmco5 := hasMMCO5(h)
	parity := 0
	if h.BottomField {
		parity = 1
	}
	// Pairing with a waiting first field.
	var pair *frameStore
	if f := s.lastFS; f != nil {
		if h.FieldPic && !h.IDR && !mmco5 && !f.nonExisting && f.has[1-parity] && !f.has[parity] &&
			f.frameNum == h.FrameNum && f.pic != nil && (f.pic.RefIdc != 0) == (h.NALRefIdc != 0) {
			pair = f
		} else {
			// Unpaired field: it is complete as it is.
			s.lastFS = nil
			if s.direct == f {
				s.flushDirect()
			} else {
				s.reorderBump()
			}
		}
	}
	if pair == nil && !h.IDR {
		maxFN := sps.MaxFrameNum()
		if h.FrameNum != s.prevRefFrameNum && h.FrameNum != (s.prevRefFrameNum+1)%maxFN {
			if s.lastRefID >= 0 {
				s.features |= FeatureFrameNumGap
			}
			if err := s.fillFrameNumGap(h); err != nil {
				return err
			}
		}
	}
	in := pocInput{
		idr: h.IDR, refIdc: h.NALRefIdc, frameNum: h.FrameNum, field: h.FieldPic, bottom: h.BottomField,
		lsb: h.PicOrderCntLsb, deltaBottom: h.DeltaPicOrderCntBottom, delta: h.DeltaPicOrderCnt,
	}
	res, err := s.poc.compute(sps, in)
	if err != nil {
		return err
	}
	p := &Picture{
		ID: -1, FrameNum: h.FrameNum, Field: h.FieldPic, Bottom: h.BottomField,
		IDR: h.IDR, RefIdc: h.NALRefIdc, SPS: sps, PPS: pps,
		LongTermRef: (h.IDR && h.LongTermReference) || hasMMCO6(h), MMCO5: mmco5,
	}
	switch {
	case !h.FieldPic:
		p.TopPOC, p.BottomPOC = res.top, res.bottom
		p.POC = min(res.top, res.bottom)
	case h.BottomField:
		p.BottomPOC, p.POC = res.bottom, res.bottom
	default:
		p.TopPOC, p.POC = res.top, res.top
	}
	p.RefTopPOC, p.RefBottomPOC = p.TopPOC, p.BottomPOC
	if mmco5 {
		// 8.2.1: after decoding, tempPicOrderCnt is subtracted.
		switch {
		case !h.FieldPic:
			t := min(p.TopPOC, p.BottomPOC)
			p.RefTopPOC, p.RefBottomPOC = p.TopPOC-t, p.BottomPOC-t
		case h.BottomField:
			p.RefBottomPOC = 0
		default:
			p.RefTopPOC = 0
		}
	}
	if pair != nil {
		p.SecondField = true
		p.ID = pair.id
		if parity == 1 {
			p.TopPOC, p.RefTopPOC = pair.poc[0], pair.poc[0]
		} else {
			p.BottomPOC, p.RefBottomPOC = pair.poc[1], pair.poc[1]
		}
	}
	if pair == nil && s.AllocID != nil {
		p.ID = s.AllocID(p)
	}
	p.RefFrames = s.refFrames(make([]RefPic, 0, len(s.dpb)))
	s.cur = curPic{pic: p, hdr: *h, fs: pair, parity: parity, poc: in, pocRes: res, mmco5: mmco5}
	p.Header = &s.cur.hdr
	s.hasCur = true
	s.emit(Event{Kind: EventPictureStart, Pic: p})
	return nil
}

// finishPicture ends the current picture: marking, POC state and DPB
// storage with output.
func (s *Session) finishPicture() {
	if !s.hasCur {
		return
	}
	c := &s.cur
	p := c.pic
	s.emit(Event{Kind: EventPictureEnd, Pic: p})
	if p.RefIdc != 0 {
		s.markCurrent()
	}
	s.poc.update(s.active, c.poc, c.pocRes, c.mmco5, p.RefTopPOC)
	if p.RefIdc != 0 {
		if c.mmco5 {
			s.prevRefFrameNum = 0
		} else {
			s.prevRefFrameNum = p.FrameNum
		}
		s.lastRefID = p.ID
	}
	s.hasCur = false
	s.storeCurrent()
}
