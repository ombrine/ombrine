package h264syntax

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// buildSynthetic returns a small decodable Annex B stream made with the
// writer: 32x32 Main profile, CAVLC, POC type 0, I_PCM IDR pictures and
// all-skip P and B pictures in I P B P B P B order (14 frames, two IDR
// periods), with access unit delimiters and a VUI asking for one frame
// of reordering.
func buildSynthetic() []byte {
	sps := &SPS{
		ProfileIdc: 77, ConstraintFlags: 0x40, LevelIdc: 10, ID: 0,
		ChromaFormatIdc: 1, BitDepthLuma: 8, BitDepthChroma: 8,
		Log2MaxFrameNum: 4, PicOrderCntType: 0, Log2MaxPOCLsb: 5,
		MaxNumRefFrames: 2, PicWidthInMbs: 2, PicHeightInMapUnits: 2,
		FrameMbsOnly: true, Direct8x8Inference: true, VUIPresent: true,
	}
	sps.VUI = WebRTCVUI(30, 2)
	sps.VUI.MaxNumReorderFrames = 1
	setFlat(&sps.ScalingList4x4, &sps.ScalingList8x8)
	pps := &PPS{NumSliceGroups: 1, NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26}
	spsNAL, err := WriteSPS(sps)
	if err != nil {
		panic(err)
	}
	ppsNAL, err := WritePPS(pps, sps)
	if err != nil {
		panic(err)
	}
	var out []byte
	slice := func(h *SliceHeader, data func(w *BitWriter)) []byte {
		var w BitWriter
		if err := WriteSliceHeader(&w, h, sps, pps); err != nil {
			panic(err)
		}
		data(&w)
		w.TrailingBits()
		return Escape(nil, w.Bytes())
	}
	pcm := func(seed int) func(w *BitWriter) {
		return func(w *BitWriter) {
			for mb := 0; mb < 4; mb++ {
				w.UE(25) // I_PCM
				w.AlignZero()
				for i := 0; i < 256; i++ {
					w.U(8, uint32(16+(seed*37+mb*50+i)%200))
				}
				for i := 0; i < 128; i++ {
					w.U(8, uint32(64+(seed*11+mb*20+i/2)%128))
				}
			}
		}
	}
	skipAll := func(w *BitWriter) { w.UE(4) } // mb_skip_run covering all 4 macroblocks
	for period := 0; period < 2; period++ {
		out = AppendAnnexB(out, WriteAUD(0), spsNAL, ppsNAL)
		out = AppendAnnexB(out, slice(&SliceHeader{
			NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, SliceTypeRaw: 7, SliceType: SliceI, IDRPicID: period,
		}, pcm(period)))
		fn := 0
		for k := 1; k <= 3; k++ {
			fn++
			out = AppendAnnexB(out, WriteAUD(1), slice(&SliceHeader{
				NALRefIdc: 2, NALType: NALSlice, SliceTypeRaw: 5, SliceType: SliceP, FrameNum: fn,
				PicOrderCntLsb: 4 * k, NumRefIdxL0Active: 1,
			}, skipAll))
			out = AppendAnnexB(out, WriteAUD(2), slice(&SliceHeader{
				NALRefIdc: 0, NALType: NALSlice, SliceTypeRaw: 6, SliceType: SliceB, FrameNum: fn + 1,
				PicOrderCntLsb: 4*k - 2, DirectSpatialMvPred: true, NumRefIdxL0Active: 1, NumRefIdxL1Active: 1,
			}, skipAll))
		}
	}
	return out
}

func TestSyntheticStream(t *testing.T) {
	data := buildSynthetic()
	path := filepath.Join("testdata", "synthetic_main_32x32.264")
	if os.Getenv("BROWSERGO_H264SYNTAX_UPDATE") != "" {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(disk, data) {
		t.Fatalf("%s differs from buildSynthetic (rerun with BROWSERGO_H264SYNTAX_UPDATE=1)", path)
	}
	s := NewSession(Limits{})
	next := 0
	s.AllocID = func(*Picture) int { next++; return next - 1 }
	var pocs []int32
	var slices int
	b := disk
	collect := func(evs []Event) {
		for _, e := range evs {
			switch e.Kind {
			case EventOutput:
				pocs = append(pocs, e.POC)
			case EventSlice:
				slices++
				if e.Header.IsB() && (len(e.RefList0) != 1 || len(e.RefList1) != 1 || e.RefList0[0].ID < 0 || e.RefList1[0].ID < 0) {
					t.Errorf("B slice lists %s / %s", fmtRefs(e.RefList0), fmtRefs(e.RefList1))
				}
			}
		}
	}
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
		collect(evs)
	}
	evs, _ := s.Flush()
	collect(evs)
	want := []int32{0, 2, 4, 6, 8, 10, 12, 0, 2, 4, 6, 8, 10, 12}
	if slices != 14 || len(pocs) != len(want) {
		t.Fatalf("%d slices, outputs %v", slices, pocs)
	}
	for i := range want {
		if pocs[i] != want[i] {
			t.Fatalf("output POCs %v, want %v", pocs, want)
		}
	}
}
