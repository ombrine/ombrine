package h264syntax

import "testing"

func idr(lsb int) slice { return slice{typ: SliceI, idr: true, ref: 3, lsb: lsb} }

func pRef(fn, lsb, n int) slice { return slice{typ: SliceP, ref: 2, fn: fn, lsb: lsb, n0: n} }

func TestPListAndSlidingWindow(t *testing.T) {
	h := newHarness(t, func(s *SPS) { s.MaxNumRefFrames = 2 }, nil)
	h.pic(idr(0))             // ID 0, fn 0
	h.pic(pRef(1, 2, 1))      // ID 1
	e := h.pic(pRef(2, 4, 2)) // ID 2: refs 1, 0
	h.wantIDs("P2 L0", e.RefList0, 1, 0)
	e = h.pic(pRef(3, 6, 2)) // sliding window dropped ID 0
	h.wantIDs("P3 L0", e.RefList0, 2, 1)
	h.wantIDs("P3 RefFrames", h.pics[3].RefFrames, 1, 2)
	// More active entries than references: padded with ID -1.
	e = h.pic(pRef(4, 8, 4))
	h.wantIDs("P4 L0", e.RefList0, 3, 2, -1, -1)
	if e.RefList0[0].FrameIdx != 3 || e.RefList0[0].PicNum != 3 || e.RefList0[0].TopPOC != 6 {
		t.Errorf("RefPic fields: %+v", e.RefList0[0])
	}
}

func TestFrameNumWrap(t *testing.T) {
	// log2_max_frame_num = 4: frame_num wraps after 15.
	h := newHarness(t, nil, nil)
	h.pic(idr(0))
	for fn := 1; fn < 18; fn++ {
		h.pic(pRef(fn%16, (2*fn)%256, 4))
	}
	// Last picture: fn 17%16 = 1; references fn 0 (16), 15, 14, 13.
	e := h.slices[len(h.slices)-1]
	h.wantIDs("wrapped L0", e.RefList0, 16, 15, 14, 13)
	if e.RefList0[0].PicNum != 0 || e.RefList0[1].PicNum != -1 {
		t.Errorf("PicNum after wrap: %s", fmtRefs(e.RefList0))
	}
}

func TestMMCO1And2And3And4(t *testing.T) {
	h := newHarness(t, func(s *SPS) { s.MaxNumRefFrames = 8 }, nil)
	h.pic(idr(0))                                           // 0 fn0
	h.pic(pRef(1, 2, 1))                                    // 1 fn1
	sl := pRef(2, 4, 2)                                     // 2 fn2
	sl.mmco = []MMCO{{Op: 1, DifferenceOfPicNumsMinus1: 1}} // drop picNum 0 (ID 0)
	h.pic(sl)
	e := h.pic(pRef(3, 6, 2))
	h.wantIDs("after MMCO1", e.RefList0, 2, 1)

	// MMCO4 then MMCO3: ID 1 (picNum 1, relative to fn 4) becomes long-term idx 0.
	sl = pRef(4, 8, 3)
	sl.mmco = []MMCO{{Op: 4, MaxLongTermFrameIdxPlus1: 2}, {Op: 3, DifferenceOfPicNumsMinus1: 2, LongTermFrameIdx: 0}}
	h.pic(sl) // ID 4
	e = h.pic(pRef(5, 10, 4))
	h.wantIDs("after MMCO3", e.RefList0, 4, 3, 2, 1)
	if !e.RefList0[3].LongTerm || e.RefList0[3].FrameIdx != 0 || e.RefList0[3].PicNum != 0 {
		t.Errorf("long-term entry: %s", fmtRefs(e.RefList0))
	}
	// ID 5 carries MMCO6 (current -> long-term idx 1).
	sl = pRef(6, 12, 4)
	sl.mmco = []MMCO{{Op: 6, LongTermFrameIdx: 1}}
	h.pic(sl) // ID 6
	e = h.pic(pRef(7, 14, 5))
	// Short-term (desc PicNum): 5, 4, 3, 2; long-term (asc idx): 1 (idx 0), 6 (idx 1).
	h.wantIDs("after MMCO6", e.RefList0, 5, 4, 3, 2, 1)
	if !h.pics[6].LongTermRef {
		t.Error("MMCO6 picture not flagged LongTermRef")
	}
	// MMCO2 drops long-term pic num 0 (ID 1).
	sl = pRef(8, 16, 4)
	sl.mmco = []MMCO{{Op: 2, LongTermPicNum: 0}}
	h.pic(sl) // ID 8
	e = h.pic(pRef(9, 18, 8))
	h.wantIDs("after MMCO2", e.RefList0, 8, 7, 5, 4, 3, 2, 6, -1)
	// MMCO4 with 0: no long-term frames remain.
	sl = pRef(10, 20, 4)
	sl.mmco = []MMCO{{Op: 4, MaxLongTermFrameIdxPlus1: 0}}
	h.pic(sl) // ID 10
	e = h.pic(pRef(11, 22, 8))
	for _, r := range e.RefList0 {
		if r.LongTerm {
			t.Errorf("long-term reference survived MMCO4(0): %s", fmtRefs(e.RefList0))
		}
	}
}

func TestMMCO5(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.pic(idr(0))         // 0 POC 0
	h.pic(pRef(1, 10, 1)) // 1 POC 10
	sl := pRef(2, 20, 2)  // 2 POC 20 -> 0 after MMCO5
	sl.mmco = []MMCO{{Op: 5}}
	h.pic(sl)
	if p := h.pics[2]; !p.MMCO5 || p.TopPOC != 20 || p.RefTopPOC != 0 {
		t.Errorf("MMCO5 picture POC %d ref %d", p.TopPOC, p.RefTopPOC)
	}
	e := h.pic(slice{typ: SliceP, ref: 2, fn: 1, lsb: 4, n0: 2})
	h.wantIDs("after MMCO5", e.RefList0, 2, -1)
	if p := h.pics[3]; p.TopPOC != 4 {
		t.Errorf("POC after MMCO5 = %d, want 4", p.TopPOC)
	}
	h.flush()
	if !eqInts(h.outIDs, []int{0, 1, 2, 3}) {
		t.Errorf("output order %v", h.outIDs)
	}
}

func TestIDRLongTermAndNoOutput(t *testing.T) {
	h := newHarness(t, nil, nil)
	s := idr(0)
	s.ltRef = true
	h.pic(s)
	e := h.pic(pRef(1, 2, 1))
	if !e.RefList0[0].LongTerm || e.RefList0[0].ID != 0 {
		t.Errorf("IDR long-term: %s", fmtRefs(e.RefList0))
	}
	// A new IDR with no_output_of_prior_pics drops pictures not yet output.
	s = idr(0)
	s.noOutput = true
	s.idrID = 1
	h.pic(s)
	h.flush()
	for _, id := range h.outIDs {
		if id == 0 || id == 1 {
			// With the level DPB (16 frames) nothing was output before the IDR.
			t.Errorf("picture %d output despite no_output_of_prior_pics", id)
		}
	}
	if !eqInts(h.outIDs, []int{2}) {
		t.Errorf("outputs %v, want [2]", h.outIDs)
	}
	if len(h.rels) != 3 {
		t.Errorf("releases %v, want 3", h.rels)
	}
}

func TestFrameNumGap(t *testing.T) {
	h := newHarness(t, func(s *SPS) { s.GapsInFrameNumAllowed = true; s.MaxNumRefFrames = 3 }, nil)
	h.pic(idr(0))             // ID 0
	h.pic(pRef(1, 2, 1))      // ID 1
	e := h.pic(pRef(4, 8, 3)) // gap: fn 2, 3 non-existing with ID 1
	h.wantIDs("gap L0", e.RefList0, 1, 1, 1)
	if !e.RefList0[0].NonExisting || !e.RefList0[1].NonExisting || e.RefList0[2].NonExisting {
		t.Errorf("non-existing flags: %s", fmtRefs(e.RefList0))
	}
	if e.RefList0[0].FrameIdx != 3 || e.RefList0[2].FrameIdx != 1 || e.RefList0[0].TopPOC != 0 {
		t.Errorf("gap frame_idx/POC: %s", fmtRefs(e.RefList0))
	}
	if h.s.Features()&FeatureFrameNumGap == 0 {
		t.Error("gap not reported")
	}
	// ID 1 must not be released while non-existing frames still use it.
	for _, r := range h.rels {
		if r == 1 {
			t.Fatal("ID 1 released while referenced by non-existing frames")
		}
	}
	h.pic(pRef(5, 10, 3))
	h.pic(pRef(6, 12, 3))
	h.pic(pRef(7, 14, 3))
	h.flush()
	released := map[int]int{}
	for _, r := range h.rels {
		released[r]++
	}
	for id := 0; id < h.nextID; id++ {
		if released[id] != 1 {
			t.Errorf("ID %d released %d times", id, released[id])
		}
	}
}

func TestLargeGapBounded(t *testing.T) {
	h := newHarness(t, func(s *SPS) { s.GapsInFrameNumAllowed = true; s.Log2MaxFrameNum = 16 }, nil)
	h.pic(idr(0))
	e := h.pic(pRef(65000, 2, 4))
	for i, r := range e.RefList0 {
		if !r.NonExisting || r.FrameIdx != 64999-i {
			t.Fatalf("large gap list: %s", fmtRefs(e.RefList0))
		}
	}
}

func TestBListInit(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.pic(idr(0))         // 0 POC 0
	h.pic(pRef(1, 16, 1)) // 1 POC 16
	h.pic(pRef(2, 32, 2)) // 2 POC 32
	b := func(lsb int) Event {
		return h.pic(slice{typ: SliceB, ref: 0, fn: 3, lsb: lsb, n0: 3, n1: 3})
	}
	e := b(8) // between 0 and 16
	h.wantIDs("B8 L0", e.RefList0, 0, 1, 2)
	h.wantIDs("B8 L1", e.RefList1, 1, 2, 0)
	e = b(24)
	h.wantIDs("B24 L0", e.RefList0, 1, 0, 2)
	h.wantIDs("B24 L1", e.RefList1, 2, 1, 0)
	e = b(40) // all references before: identical lists, L1 swapped
	h.wantIDs("B40 L0", e.RefList0, 2, 1, 0)
	h.wantIDs("B40 L1", e.RefList1, 1, 2, 0)
}

func TestBListLongTerm(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.pic(idr(0))
	sl := pRef(1, 16, 1)
	sl.mmco = []MMCO{{Op: 4, MaxLongTermFrameIdxPlus1: 1}, {Op: 6, LongTermFrameIdx: 0}}
	h.pic(sl)             // ID 1 long-term
	h.pic(pRef(2, 32, 2)) // ID 2
	e := h.pic(slice{typ: SliceB, ref: 0, fn: 3, lsb: 8, n0: 3, n1: 3})
	h.wantIDs("L0", e.RefList0, 0, 2, 1)
	h.wantIDs("L1", e.RefList1, 2, 0, 1)
	if !e.RefList0[2].LongTerm {
		t.Error("long-term not last")
	}
}

func TestListModification(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.pic(idr(0))
	h.pic(pRef(1, 2, 1))
	h.pic(pRef(2, 4, 2))
	sl := pRef(3, 6, 3)
	// picNumPred 3: idc 0 diff 3 -> picNum 0 (ID 0); idc 1 diff 2 -> 2 (ID 2).
	sl.mods[0] = []RefPicListMod{{Idc: 0, Value: 2}, {Idc: 1, Value: 1}}
	e := h.pic(sl)
	h.wantIDs("modified", e.RefList0, 0, 2, 1)
	// Long-term modification.
	sl = pRef(4, 8, 2)
	sl.mmco = []MMCO{{Op: 4, MaxLongTermFrameIdxPlus1: 1}, {Op: 3, DifferenceOfPicNumsMinus1: 3, LongTermFrameIdx: 0}} // ID 0 -> LT 0
	h.pic(sl)
	sl = pRef(5, 10, 3)
	sl.mods[0] = []RefPicListMod{{Idc: 2, Value: 0}}
	e = h.pic(sl)
	h.wantIDs("long-term first", e.RefList0, 0, 4, 3)
	// Modification to a picture that does not exist: an ID -1 entry.
	sl = pRef(6, 12, 2)
	sl.mods[0] = []RefPicListMod{{Idc: 2, Value: 5}}
	e = h.pic(sl)
	h.wantIDs("missing", e.RefList0, -1, 5)
	// Duplicate: the same picture twice.
	sl = pRef(7, 14, 3)
	sl.mods[0] = []RefPicListMod{{Idc: 0, Value: 0}, {Idc: 0, Value: 0}, {Idc: 1, Value: 0}}
	e = h.pic(sl)
	h.wantIDs("duplicate", e.RefList0, 6, 5, 6)
}

func TestBumpingOrder(t *testing.T) {
	// max_dec_frame_buffering 2, max_num_reorder_frames 1: I0 P8 B4 P16 B12.
	h := newHarness(t, func(s *SPS) {
		s.MaxNumRefFrames = 2
		s.VUIPresent = true
		s.VUI.BitstreamRestriction = true
		s.VUI.MaxDecFrameBuffering = 2
		s.VUI.MaxNumReorderFrames = 1
	}, nil)
	h.pic(idr(0))                                                   // 0
	h.pic(pRef(1, 8, 1))                                            // 1
	h.pic(slice{typ: SliceB, ref: 0, fn: 2, lsb: 4, n0: 1, n1: 1})  // 2
	h.pic(pRef(2, 16, 2))                                           // 3
	h.pic(slice{typ: SliceB, ref: 0, fn: 3, lsb: 12, n0: 1, n1: 1}) // 4
	h.endAU()
	beforeFlush := len(h.outIDs)
	h.flush()
	if !eqInts(h.outIDs, []int{0, 2, 1, 4, 3}) {
		t.Errorf("output order %v", h.outIDs)
	}
	if beforeFlush != 4 {
		t.Errorf("%d outputs before flush, want 4", beforeFlush)
	}
}

func TestReorderZeroOutputsImmediately(t *testing.T) {
	h := newHarness(t, func(s *SPS) {
		s.VUIPresent = true
		s.VUI = WebRTCVUI(30, 4)
	}, nil)
	h.pic(idr(0))
	h.endAU()
	if len(h.outIDs) != 1 {
		t.Fatalf("outputs %v", h.outIDs)
	}
	h.pic(pRef(1, 2, 1))
	h.push(WriteAUD(0))
	if !eqInts(h.outIDs, []int{0, 1}) {
		t.Fatalf("outputs %v, want [0 1] after the second picture ends", h.outIDs)
	}
}

func fieldSPS(s *SPS) { s.FrameMbsOnly = false; s.PicHeightInMapUnits = 2 }

func TestFieldPairs(t *testing.T) {
	h := newHarness(t, fieldSPS, nil)
	top := slice{typ: SliceI, idr: true, ref: 3, field: true, lsb: 0}
	h.pic(top)
	bot := slice{typ: SliceP, ref: 3, field: true, bottom: true, lsb: 1, n0: 1}
	e := h.pic(bot)
	if !e.Pic.SecondField || e.Pic.ID != 0 {
		t.Fatalf("second field not paired: %+v", e.Pic)
	}
	h.wantIDs("2nd field L0", e.RefList0, 0)
	if !e.RefList0[0].Top || e.RefList0[0].Bottom || e.RefList0[0].PicNum != 0 {
		t.Errorf("2nd field ref: %s", fmtRefs(e.RefList0))
	}
	if e.Pic.TopPOC != 0 || e.Pic.BottomPOC != 1 {
		t.Errorf("pair POCs %d/%d", e.Pic.TopPOC, e.Pic.BottomPOC)
	}
	// Next frame, top field P: same parity first.
	e = h.pic(slice{typ: SliceP, ref: 2, fn: 1, field: true, lsb: 4, n0: 2})
	h.wantIDs("top P L0", e.RefList0, 0, 0)
	if !e.RefList0[0].Top || !e.RefList0[1].Bottom || e.RefList0[0].PicNum != 1 || e.RefList0[1].PicNum != 0 {
		t.Errorf("top P: %s", fmtRefs(e.RefList0))
	}
	// Its bottom field: bottom of frame 0, top of frame 1, top of frame 0.
	e = h.pic(slice{typ: SliceP, ref: 2, fn: 1, field: true, bottom: true, lsb: 5, n0: 3})
	h.wantIDs("bottom P L0", e.RefList0, 0, 1, 0)
	if !e.RefList0[0].Bottom || !e.RefList0[1].Top || !e.RefList0[2].Top {
		t.Errorf("bottom P: %s", fmtRefs(e.RefList0))
	}
	if n := len(h.pics[3].RefFrames); n != 2 {
		t.Errorf("RefFrames of 2nd field: %d entries", n)
	}
	// A frame picture after field pairs uses both as frames.
	e = h.pic(slice{typ: SliceP, ref: 2, fn: 2, lsb: 8, n0: 2})
	h.wantIDs("frame after fields", e.RefList0, 1, 0)
	h.flush()
	if !eqInts(h.outIDs, []int{0, 1, 2}) {
		t.Errorf("outputs %v", h.outIDs)
	}
}

func TestFieldBList(t *testing.T) {
	h := newHarness(t, fieldSPS, nil)
	h.pic(slice{typ: SliceI, idr: true, ref: 3, field: true, lsb: 0})                  // 0T POC 0
	h.pic(slice{typ: SliceP, ref: 3, field: true, bottom: true, lsb: 1, n0: 1})        // 0B POC 1
	h.pic(slice{typ: SliceP, ref: 2, fn: 1, field: true, lsb: 8, n0: 2})               // 1T POC 8
	h.pic(slice{typ: SliceP, ref: 2, fn: 1, field: true, bottom: true, lsb: 9, n0: 2}) // 1B POC 9
	e := h.pic(slice{typ: SliceB, ref: 0, fn: 2, field: true, lsb: 4, n0: 4, n1: 4})   // B top POC 4
	// L0: frames with POC <= 4 desc (frame 0), then > 4 asc (frame 1); fields alternate from top.
	h.wantIDs("B field L0", e.RefList0, 0, 0, 1, 1)
	if !e.RefList0[0].Top || !e.RefList0[1].Bottom || !e.RefList0[2].Top || !e.RefList0[3].Bottom {
		t.Errorf("B field L0 parities: %s", fmtRefs(e.RefList0))
	}
	h.wantIDs("B field L1", e.RefList1, 1, 1, 0, 0)
}

func TestUnpairedField(t *testing.T) {
	h := newHarness(t, fieldSPS, nil)
	h.pic(slice{typ: SliceI, idr: true, ref: 3, field: true, lsb: 0}) // top only
	// A frame picture: the top field stays unpaired.
	e := h.pic(slice{typ: SliceP, ref: 2, fn: 1, lsb: 4, n0: 1})
	if e.Pic.SecondField {
		t.Fatal("frame paired with a field")
	}
	h.flush()
	if !eqInts(h.outIDs, []int{0, 1}) {
		t.Errorf("outputs %v", h.outIDs)
	}
}

func TestNewSequenceAndResend(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.pic(idr(0))
	h.pic(pRef(1, 2, 1))
	n := 0
	countSeq := func() int {
		c := 0
		for _, e := range h.events {
			if e.Kind == EventNewSequence {
				c++
			}
		}
		return c
	}
	n = countSeq()
	if n != 1 {
		t.Fatalf("%d NewSequence events", n)
	}
	// Identical re-send: no new sequence.
	h.setParams(baseSPS(), basePPS())
	h.pic(idr(0))
	if countSeq() != 1 {
		t.Error("identical SPS re-send started a new sequence")
	}
	// Changed size: new sequence, all old pictures output first.
	s := baseSPS()
	s.PicWidthInMbs = 8
	h.setParams(s, basePPS())
	outBefore := len(h.outIDs)
	sl := idr(0)
	sl.idrID = 1
	h.pic(sl)
	if countSeq() != 2 {
		t.Fatal("changed SPS did not start a new sequence")
	}
	if len(h.outIDs)-outBefore != 1 {
		t.Errorf("old pictures not flushed before NewSequence: outputs %v", h.outIDs)
	}
	// NewSequence must come after the flush outputs.
	last := -1
	for i, e := range h.events {
		if e.Kind == EventNewSequence {
			last = i
		}
	}
	for _, e := range h.events[last:] {
		if e.Kind == EventOutput && e.ID < 3 {
			t.Error("old picture output after NewSequence")
		}
	}
}

func TestPictureBoundaries(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.pic(idr(0))
	s2 := idr(0)
	s2.firstMb = 8
	h.pic(s2) // same picture, second slice
	if len(h.pics) != 1 {
		t.Fatalf("%d pictures, want 1", len(h.pics))
	}
	h.pic(idr(0)) // first_mb 0 again, same everything: a new picture
	if len(h.pics) != 2 {
		t.Fatalf("%d pictures, want 2", len(h.pics))
	}
	// Different POC lsb: new picture.
	h.pic(slice{typ: SliceP, ref: 0, fn: 1, lsb: 2, n0: 1})
	h.pic(slice{typ: SliceP, ref: 0, fn: 1, lsb: 4, n0: 1, firstMb: 4})
	if len(h.pics) != 4 {
		t.Fatalf("%d pictures, want 4", len(h.pics))
	}
	// ASO: decreasing first_mb within a picture.
	h.pic(slice{typ: SliceP, ref: 0, fn: 1, lsb: 6, n0: 1, firstMb: 8})
	h.pic(slice{typ: SliceP, ref: 0, fn: 1, lsb: 6, n0: 1, firstMb: 4})
	if h.s.Features()&FeatureASO == 0 {
		t.Error("ASO not detected")
	}
}

func TestAllocIDAndPushAccessUnit(t *testing.T) {
	h := newHarness(t, nil, nil)
	next := 100
	h.s.AllocID = func(*Picture) int { next++; return next }
	var au []byte
	au = AppendAnnexB(au, WriteAUD(0), h.sliceNAL(idr(0)))
	evs, err := h.s.PushAccessUnit(au, true)
	if err != nil {
		t.Fatal(err)
	}
	var start, end bool
	for _, e := range evs {
		if e.Kind == EventPictureStart && e.Pic.ID == 101 {
			start = true
		}
		if e.Kind == EventPictureEnd {
			end = true
		}
	}
	if !start || !end {
		t.Errorf("events %v", evs)
	}
}
