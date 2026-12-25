package h264syntax

import (
	"testing"
	"time"
)

// TestSecH264SyntaxFillFrameNumGapDoS verifies that repeated large frame_num
// gaps with POC type 1 and 255-entry POC cycle run in O(1) for skipped gap
// entries instead of 65535*255 (~16.7M) iterations per tiny P-slice.
func TestSecH264SyntaxFillFrameNumGapDoS(t *testing.T) {
	sps := &SPS{
		ProfileIdc: 77, ConstraintFlags: 0x40, LevelIdc: 31, ID: 0,
		ChromaFormatIdc: 1, BitDepthLuma: 8, BitDepthChroma: 8,
		Log2MaxFrameNum:        16, // MaxFrameNum = 65536
		PicOrderCntType:        1,
		NumRefFramesInPOCCycle: 255,
		MaxNumRefFrames:        1,
		GapsInFrameNumAllowed:  true,
		PicWidthInMbs:          2,
		PicHeightInMapUnits:    2,
		FrameMbsOnly:           true,
		Direct8x8Inference:     true,
	}
	for i := 0; i < 255; i++ {
		sps.OffsetForRefFrame[i] = 0
	}
	pps := &PPS{ID: 0, SPSID: 0, NumSliceGroups: 1, NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26}
	nalSPS, err := WriteSPS(sps)
	if err != nil {
		t.Fatal(err)
	}
	nalPPS, err := WritePPS(pps, sps)
	if err != nil {
		t.Fatal(err)
	}
	mkSlice := func(h *SliceHeader) []byte {
		var w BitWriter
		if err := WriteSliceHeader(&w, h, sps, pps); err != nil {
			t.Fatal(err)
		}
		w.UE(0)
		w.TrailingBits()
		return Escape(nil, w.Bytes())
	}

	sess := NewSession(Limits{})
	nextID := 0
	sess.AllocID = func(*Picture) int { id := nextID; nextID++; return id }

	idr := mkSlice(&SliceHeader{
		NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, SliceTypeRaw: 7, SliceType: SliceI, FrameNum: 0,
	})
	if _, err := sess.PushAccessUnit(AppendAnnexB(nil, nalSPS, nalPPS, idr), true); err != nil {
		t.Fatalf("IDR: %v", err)
	}

	// 15 tiny P-slices each creating a gap of 65534 frames (~15 * 65534 * 128 ops before fix).
	t0 := time.Now()
	fn := 0
	for i := 0; i < 15; i++ {
		fn = (fn + 65535) % 65536 // gap of 65534
		sl := mkSlice(&SliceHeader{
			NALRefIdc: 2, NALType: NALSlice, SliceTypeRaw: 5, SliceType: SliceP, FrameNum: fn, NumRefIdxL0Active: 1,
		})
		if _, err := sess.PushAccessUnit(AppendAnnexB(nil, sl), true); err != nil {
			t.Fatalf("slice %d: %v", i, err)
		}
	}
	el := time.Since(t0)
	t.Logf("15 max-gap POC-type-1 slices took %v", el)
	if el > 100*time.Millisecond {
		t.Fatalf("fillFrameNumGap took %v for 15 slices (O(gap*pocCycle) DoS)", el)
	}
}

// TestSecH264SyntaxPushAccessUnitMaxNALs verifies PushAccessUnit enforces
// Limits.MaxNALsPerAU instead of iterating unboundedly over tiny NAL units.
func TestSecH264SyntaxPushAccessUnitMaxNALs(t *testing.T) {
	lim := Limits{MaxNALsPerAU: 32}
	sess := NewSession(lim)
	var buf []byte
	aud := WriteAUD(0)
	for i := 0; i < 64; i++ {
		buf = AppendAnnexB(buf, aud)
	}
	if _, err := sess.PushAccessUnit(buf, true); err == nil {
		t.Fatalf("PushAccessUnit accepted 64 NALs when MaxNALsPerAU=32")
	}
}
