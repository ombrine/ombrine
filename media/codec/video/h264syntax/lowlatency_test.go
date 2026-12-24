package h264syntax

import "testing"

func TestRealTimeReorder(t *testing.T) {
	for _, c := range []struct {
		name string
		sps  SPS
		want int
	}{
		{"baseline", SPS{ProfileIdc: 66}, 0},
		{"constrained baseline", SPS{ProfileIdc: 66, ConstraintFlags: 0xe0}, 0},
		{"main declaring baseline conformance", SPS{ProfileIdc: 77, ConstraintFlags: 0xc0}, 0},
		{"high, POC type 2", SPS{ProfileIdc: 100, PicOrderCntType: 2}, 0},
		{"high", SPS{ProfileIdc: 100}, -1},
		{"main", SPS{ProfileIdc: 77, ConstraintFlags: 0x40}, -1},
		{"VUI says 2", SPS{ProfileIdc: 66, VUIPresent: true, VUI: VUI{BitstreamRestriction: true, MaxNumReorderFrames: 2, MaxDecFrameBuffering: 2}}, 2},
		{"VUI says 0", SPS{ProfileIdc: 100, VUIPresent: true, VUI: VUI{BitstreamRestriction: true}}, 0},
	} {
		if got := c.sps.RealTimeReorder(); got != c.want {
			t.Errorf("%s: RealTimeReorder %d, want %d", c.name, got, c.want)
		}
	}
}

// baselineAUs is a 32x32 Constrained Baseline stream without VUI (as
// WebRTC encoders send it): an I_PCM IDR then all-skip P pictures, POC
// type 0, one access unit per element.
func baselineAUs(t *testing.T, n int) [][]byte {
	t.Helper()
	sps := &SPS{
		ProfileIdc: 66, ConstraintFlags: 0xe0, LevelIdc: 10, ID: 0,
		ChromaFormatIdc: 1, BitDepthLuma: 8, BitDepthChroma: 8,
		Log2MaxFrameNum: 4, PicOrderCntType: 0, Log2MaxPOCLsb: 6,
		MaxNumRefFrames: 1, PicWidthInMbs: 2, PicHeightInMapUnits: 2,
		FrameMbsOnly: true, Direct8x8Inference: true,
	}
	setFlat(&sps.ScalingList4x4, &sps.ScalingList8x8)
	pps := &PPS{NumSliceGroups: 1, NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26}
	spsNAL, err := WriteSPS(sps)
	if err != nil {
		t.Fatal(err)
	}
	ppsNAL, err := WritePPS(pps, sps)
	if err != nil {
		t.Fatal(err)
	}
	slice := func(h *SliceHeader, data func(w *BitWriter)) []byte {
		var w BitWriter
		if err := WriteSliceHeader(&w, h, sps, pps); err != nil {
			t.Fatal(err)
		}
		data(&w)
		w.TrailingBits()
		return Escape(nil, w.Bytes())
	}
	pcm := func(w *BitWriter) {
		for mb := 0; mb < 4; mb++ {
			w.UE(25) // I_PCM
			w.AlignZero()
			for i := 0; i < 384; i++ {
				w.U(8, uint32(16+(mb*50+i)%200))
			}
		}
	}
	skipAll := func(w *BitWriter) { w.UE(4) }
	aus := [][]byte{AppendAnnexB(nil, spsNAL, ppsNAL, slice(&SliceHeader{
		NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, SliceTypeRaw: 7, SliceType: SliceI}, pcm))}
	for k := 1; k < n; k++ {
		aus = append(aus, AppendAnnexB(nil, slice(&SliceHeader{
			NALRefIdc: 2, NALType: NALSlice, SliceTypeRaw: 5, SliceType: SliceP, FrameNum: k % 16,
			PicOrderCntLsb: (2 * k) % 64, NumRefIdxL0Active: 1}, skipAll)))
	}
	return aus
}

// TestLowLatencyOutput: with LowLatency a Baseline stream without
// bitstream_restriction outputs every picture in the access unit that
// decoded it; without, pictures wait for the DPB (16 frames at this size
// and level), which is the ~0.5 s WebRTC lag this mode removes.
func TestLowLatencyOutput(t *testing.T) {
	const n = 10
	aus := baselineAUs(t, n)
	for _, low := range []bool{false, true} {
		s := NewSession(Limits{})
		s.LowLatency = low
		next := 0
		s.AllocID = func(*Picture) int { next++; return next - 1 }
		outputs := 0
		var pocs []int32
		count := func(evs []Event) {
			for _, e := range evs {
				if e.Kind == EventOutput {
					outputs++
					pocs = append(pocs, e.POC)
				}
			}
		}
		for i, au := range aus {
			b := au
			for {
				nal, rest, ok := NextAnnexB(b)
				if !ok {
					break
				}
				b = rest
				evs, err := s.Push(nal)
				if err != nil {
					t.Fatal(err)
				}
				count(evs)
			}
			evs, err := s.EndAccessUnit()
			if err != nil {
				t.Fatal(err)
			}
			count(evs)
			if low && outputs != i+1 {
				t.Fatalf("low latency: %d outputs after %d access units", outputs, i+1)
			}
		}
		if !low && outputs != 0 {
			t.Fatalf("default: %d outputs before the DPB filled, want 0", outputs)
		}
		evs, _ := s.Flush()
		count(evs)
		if outputs != n {
			t.Fatalf("low=%v: %d outputs, want %d", low, outputs, n)
		}
		for i := 1; i < len(pocs); i++ {
			if pocs[i] <= pocs[i-1] {
				t.Fatalf("low=%v: output POCs out of order: %v", low, pocs)
			}
		}
	}
}
