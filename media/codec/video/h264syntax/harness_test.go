package h264syntax

import (
	"fmt"
	"testing"
)

// harness drives a Session with streams built by the writer.
type harness struct {
	t      *testing.T
	s      *Session
	sps    *SPS
	pps    *PPS
	nextID int
	events []Event // copies of all events
	slices []Event // slice events with copied lists
	pics   []*Picture
	outIDs []int
	outPOC []int32
	rels   []int
}

func baseSPS() *SPS {
	s := &SPS{
		ProfileIdc: 100, LevelIdc: 40, ID: 0,
		ChromaFormatIdc: 1, BitDepthLuma: 8, BitDepthChroma: 8,
		Log2MaxFrameNum: 4, PicOrderCntType: 0, Log2MaxPOCLsb: 8,
		MaxNumRefFrames: 4, PicWidthInMbs: 4, PicHeightInMapUnits: 4,
		FrameMbsOnly: true, Direct8x8Inference: true,
	}
	setFlat(&s.ScalingList4x4, &s.ScalingList8x8)
	return s
}

func basePPS() *PPS {
	return &PPS{NumSliceGroups: 1, NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26}
}

func newHarness(t *testing.T, spsMod func(*SPS), ppsMod func(*PPS)) *harness {
	t.Helper()
	sps := baseSPS()
	if spsMod != nil {
		spsMod(sps)
	}
	pps := basePPS()
	if ppsMod != nil {
		ppsMod(pps)
	}
	h := &harness{t: t, s: NewSession(Limits{})}
	h.setParams(sps, pps)
	return h
}

func (h *harness) setParams(sps *SPS, pps *PPS) {
	h.t.Helper()
	nal, err := WriteSPS(sps)
	if err != nil {
		h.t.Fatal(err)
	}
	h.push(nal)
	nal, err = WritePPS(pps, sps)
	if err != nil {
		h.t.Fatal(err)
	}
	h.push(nal)
	h.sps = h.s.SPSByID(sps.ID)
	h.pps = h.s.PPSByID(pps.ID)
}

func (h *harness) record(evs []Event) {
	for _, e := range evs {
		switch e.Kind {
		case EventPictureStart:
			if !e.Pic.SecondField {
				e.Pic.ID = h.nextID
				h.nextID++
			}
			h.pics = append(h.pics, e.Pic)
		case EventSlice:
			c := e
			c.RefList0 = append([]RefPic(nil), e.RefList0...)
			c.RefList1 = append([]RefPic(nil), e.RefList1...)
			hc := *e.Header
			c.Header = &hc
			h.slices = append(h.slices, c)
		case EventOutput:
			h.outIDs = append(h.outIDs, e.ID)
			h.outPOC = append(h.outPOC, e.POC)
		case EventRelease:
			h.rels = append(h.rels, e.ID)
		}
		h.events = append(h.events, e)
	}
}

func (h *harness) push(nal []byte) {
	h.t.Helper()
	evs, err := h.s.Push(nal)
	h.record(evs)
	if err != nil {
		h.t.Fatalf("Push: %v", err)
	}
}

// slice describes a test slice; zero fields take defaults.
type slice struct {
	typ      int // SliceP etc.
	idr      bool
	ref      int // nal_ref_idc
	fn       int
	lsb      int
	field    bool
	bottom   bool
	n0, n1   int // num_ref_idx active
	mods     [2][]RefPicListMod
	mmco     []MMCO
	ltRef    bool // long_term_reference_flag (IDR)
	noOutput bool
	firstMb  int
	idrID    int
}

func (h *harness) header(sl slice) *SliceHeader {
	sh := &SliceHeader{
		NALRefIdc: sl.ref, NALType: NALSlice, IDR: sl.idr,
		FirstMbInSlice: sl.firstMb, SliceTypeRaw: sl.typ, SliceType: sl.typ, PPSID: h.pps.ID,
		FrameNum: sl.fn, FieldPic: sl.field, BottomField: sl.bottom, IDRPicID: sl.idrID,
		PicOrderCntLsb: sl.lsb, LongTermReference: sl.ltRef, NoOutputOfPriorPics: sl.noOutput,
	}
	if sl.idr {
		sh.NALType = NALSliceIDR
	}
	if sl.typ != SliceI && sl.typ != SliceSI {
		sh.NumRefIdxActiveOverride = true
		sh.NumRefIdxL0Active = max(sl.n0, 1)
		if sl.typ == SliceB {
			sh.NumRefIdxL1Active = max(sl.n1, 1)
		}
	}
	for l := 0; l < 2; l++ {
		if len(sl.mods[l]) > 0 {
			sh.RefPicListModFlag[l] = true
			sh.NumRefPicListMod[l] = copy(sh.RefPicListMod[l][:], sl.mods[l])
		}
	}
	if len(sl.mmco) > 0 {
		sh.AdaptiveRefPicMarking = true
		sh.NumMMCO = copy(sh.MMCO[:], sl.mmco)
	}
	return sh
}

func (h *harness) sliceNAL(sl slice) []byte {
	h.t.Helper()
	var w BitWriter
	if err := WriteSliceHeader(&w, h.header(sl), h.sps, h.pps); err != nil {
		h.t.Fatal(err)
	}
	w.TrailingBits()
	return Escape(nil, w.Bytes())
}

// pic pushes one slice and returns its Slice event.
func (h *harness) pic(sl slice) Event {
	h.t.Helper()
	h.push(h.sliceNAL(sl))
	return h.slices[len(h.slices)-1]
}

func (h *harness) endAU() {
	evs, err := h.s.EndAccessUnit()
	h.record(evs)
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) flush() {
	evs, err := h.s.Flush()
	h.record(evs)
	if err != nil {
		h.t.Fatal(err)
	}
}

func ids(l []RefPic) []int {
	out := make([]int, len(l))
	for i, r := range l {
		out[i] = r.ID
	}
	return out
}

func eqInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (h *harness) wantIDs(what string, got []RefPic, want ...int) {
	h.t.Helper()
	if !eqInts(ids(got), want) {
		h.t.Errorf("%s: IDs %v, want %v (%s)", what, ids(got), want, fmtRefs(got))
	}
}

func fmtRefs(l []RefPic) string {
	s := ""
	for _, r := range l {
		f := "F"
		switch {
		case r.Top && !r.Bottom:
			f = "T"
		case r.Bottom && !r.Top:
			f = "B"
		}
		lt := ""
		if r.LongTerm {
			lt = "L"
		}
		ne := ""
		if r.NonExisting {
			ne = "!"
		}
		s += fmt.Sprintf("[%d%s%s%s fi=%d pn=%d poc=%d/%d] ", r.ID, f, lt, ne, r.FrameIdx, r.PicNum, r.TopPOC, r.BottomPOC)
	}
	return s
}
