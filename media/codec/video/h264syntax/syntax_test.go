package h264syntax

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
)

func TestBitsRoundTrip(t *testing.T) {
	var w BitWriter
	ues := []uint32{0, 1, 2, 3, 7, 8, 255, 65535, 1<<31 - 1, 1 << 31, 0xFFFFFFFE, 0xFFFFFFFF}
	ses := []int32{0, 1, -1, 2, -2, 127, -128, 1<<31 - 1, -(1 << 31) + 1}
	for _, v := range ues {
		w.UE(v)
	}
	for _, v := range ses {
		w.SE(v)
	}
	w.U(5, 21)
	w.U(32, 0xDEADBEEF)
	w.Flag(true)
	w.TrailingBits()
	r := NewBitReader(w.Bytes())
	for _, v := range ues {
		if got := r.UE(); got != v {
			t.Fatalf("UE %d -> %d (%v)", v, got, r.Err())
		}
	}
	for _, v := range ses {
		if got := r.SE(); got != v {
			t.Fatalf("SE %d -> %d (%v)", v, got, r.Err())
		}
	}
	if r.U(5) != 21 || r.U(32) != 0xDEADBEEF || !r.Flag() {
		t.Fatal("U mismatch")
	}
	if r.MoreRBSPData() {
		t.Error("MoreRBSPData before the stop bit")
	}
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
}

func TestBitsErrors(t *testing.T) {
	// 33 leading zeros: error, sticky.
	r := NewBitReader([]byte{0, 0, 0, 0, 0x40, 0xFF})
	if r.UE(); r.Err() == nil {
		t.Fatal("33 leading zeros accepted")
	}
	if !errors.Is(r.Err(), ErrCorrupt) {
		t.Errorf("error %v does not wrap ErrCorrupt", r.Err())
	}
	if r.U(8) != 0 || r.Err() == nil {
		t.Error("error not sticky")
	}
	// 32 leading zeros with a non-zero suffix overflows.
	var w BitWriter
	w.U(32, 0)
	w.U(1, 1)
	w.U(32, 1)
	r = NewBitReader(w.Bytes())
	if r.UE(); r.Err() == nil {
		t.Error("ue overflow accepted")
	}
	// Truncation.
	r = NewBitReader([]byte{0x00})
	if r.UE(); r.Err() == nil {
		t.Error("truncated ue accepted")
	}
	if r := NewBitReader(nil); r.U(33) != 0 || r.Err() == nil {
		t.Error("u(33) accepted")
	}
}

func TestEscapedReader(t *testing.T) {
	rbsp := []byte{0x65, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x03, 0xAA, 0x80}
	esc := Escape(nil, rbsp)
	un, n := Unescape(nil, esc)
	if !bytes.Equal(un, rbsp) || n != 3 {
		t.Fatalf("Escape/Unescape: %x -> %x -> %x (%d)", rbsp, esc, un, n)
	}
	r := NewEscapedBitReader(esc)
	for i, b := range rbsp {
		if got := r.U(8); byte(got) != b {
			t.Fatalf("byte %d: %x want %x", i, got, b)
		}
	}
	if r.EPBCount() != 3 || r.BitPos() != 8*len(rbsp) {
		t.Errorf("EPB %d bits %d", r.EPBCount(), r.BitPos())
	}
	// A trailing zero gets a final 0x03.
	if e := Escape(nil, []byte{1, 0}); !bytes.Equal(e, []byte{1, 0, 3}) {
		t.Errorf("trailing zero: %x", e)
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 2000; i++ {
		b := make([]byte, rng.Intn(40))
		for j := range b {
			if rng.Intn(3) == 0 {
				b[j] = byte(rng.Intn(4))
			}
		}
		e := Escape(nil, b)
		if findStartCode(e) >= 0 {
			t.Fatalf("start code in escaped %x", e)
		}
		u, _ := Unescape(nil, e)
		if len(u) == len(b)+1 {
			u = u[:len(u)-1] // an appended 0x03 after a single zero byte is not an EPB
		}
		if !bytes.Equal(u, b) {
			t.Fatalf("round trip %x -> %x -> %x", b, e, u)
		}
	}
}

func TestSplitAnnexB(t *testing.T) {
	s := []byte{0xFF, 0, 0, 1, 0x67, 1, 2, 0, 0, 0, 1, 0x68, 3, 0, 0, 0, 0, 1, 0x65, 4, 0, 0}
	nals, err := SplitAnnexB(nil, s, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]byte{{0x67, 1, 2}, {0x68, 3}, {0x65, 4}}
	if !reflect.DeepEqual(nals, want) {
		t.Fatalf("got %x", nals)
	}
	if _, err := SplitAnnexB(nil, s, Limits{MaxNALsPerAU: 2}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("NAL count limit: %v", err)
	}
	if _, err := SplitAnnexB(nil, s, Limits{MaxNALSize: 2}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("NAL size limit: %v", err)
	}
	if nals, _ := SplitAnnexB(nil, []byte{0, 0, 0, 0}, Limits{}); len(nals) != 0 {
		t.Error("NAL in zeros")
	}
}

func TestAVCC(t *testing.T) {
	for _, ls := range []int{1, 2, 4} {
		var b []byte
		for _, n := range [][]byte{{0x65, 1, 2}, {0x41, 9}} {
			for i := ls - 1; i >= 0; i-- {
				b = append(b, byte(len(n)>>(8*i)))
			}
			b = append(b, n...)
		}
		nals, err := SplitAVCC(nil, b, ls, Limits{})
		if err != nil || len(nals) != 2 || !bytes.Equal(nals[1], []byte{0x41, 9}) {
			t.Fatalf("lengthSize %d: %x %v", ls, nals, err)
		}
		ab, err := AVCCToAnnexB(nil, b, ls, Limits{})
		if err != nil || !bytes.Equal(ab, []byte{0, 0, 0, 1, 0x65, 1, 2, 0, 0, 0, 1, 0x41, 9}) {
			t.Fatalf("AVCCToAnnexB %x %v", ab, err)
		}
		if _, err := SplitAVCC(nil, b[:len(b)-1], ls, Limits{}); err == nil {
			t.Error("truncated AVCC accepted")
		}
	}
	if _, err := SplitAVCC(nil, []byte{0}, 3, Limits{}); err == nil {
		t.Error("length size 3 accepted")
	}
	sps, _ := WriteSPS(baseSPS())
	pps, _ := WritePPS(basePPS(), baseSPS())
	rec := []byte{1, 100, 0, 40, 0xFF, 0xE1, 0, byte(len(sps))}
	rec = append(rec, sps...)
	rec = append(rec, 1, 0, byte(len(pps)))
	rec = append(rec, pps...)
	rec = append(rec, 0xFD, 0xF8, 0xF8, 0)
	c, err := ParseAVCConfig(rec, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if c.LengthSize != 4 || len(c.SPS) != 1 || len(c.PPS) != 1 || !c.HasExt || c.ChromaFormat != 1 || c.BitDepthLuma != 8 {
		t.Errorf("avcC %+v", c)
	}
	if !bytes.Equal(c.AnnexBParamSets(nil), AppendAnnexB(nil, sps, pps)) {
		t.Error("AnnexBParamSets")
	}
	for i := 0; i < len(rec)-4; i++ {
		if _, err := ParseAVCConfig(rec[:i], Limits{}); err == nil {
			t.Errorf("truncated avcC (%d bytes) accepted", i)
		}
	}
}

func TestSPSRoundTrip(t *testing.T) {
	variants := map[string]func(*SPS){
		"baseline": func(s *SPS) { s.ProfileIdc = 66; s.ConstraintFlags = 0xC0; s.LevelIdc = 31 },
		"poc1": func(s *SPS) {
			s.PicOrderCntType = 1
			s.OffsetForNonRefPic = -7
			s.OffsetForTopToBottomField = 3
			s.NumRefFramesInPOCCycle = 3
			s.OffsetForRefFrame[0], s.OffsetForRefFrame[1], s.OffsetForRefFrame[2] = 2, -1, 1<<31-1
		},
		"poc2-crop-interlaced": func(s *SPS) {
			s.PicOrderCntType = 2
			s.FrameMbsOnly = false
			s.MbAdaptiveFrameField = true
			s.FrameCropping = true
			s.CropRight, s.CropBottom = 4, 3
		},
		"high10-422-scaling": func(s *SPS) {
			s.ProfileIdc = 122
			s.ChromaFormatIdc = 2
			s.BitDepthLuma, s.BitDepthChroma = 10, 9
			s.SeqScalingMatrixPresent = true
			for i := range s.ScalingList4x4 {
				for j := range s.ScalingList4x4[i] {
					s.ScalingList4x4[i][j] = uint8(4 + i + 3*j)
				}
			}
			for i := 0; i < 2; i++ {
				for j := range s.ScalingList8x8[i] {
					s.ScalingList8x8[i][j] = uint8(255 - i - 2*j)
				}
			}
		},
		"444-planes": func(s *SPS) {
			s.ProfileIdc = 244
			s.ChromaFormatIdc = 3
			s.SeparateColourPlane = true
			s.BitDepthLuma, s.BitDepthChroma = 14, 14
			s.QpprimeYZeroTransBypass = true
		},
		"vui": func(s *SPS) {
			s.VUIPresent = true
			s.VUI = VUI{
				AspectRatioInfoPresent: true, AspectRatioIdc: 255, SarWidth: 4, SarHeight: 3,
				OverscanInfoPresent: true, OverscanAppropriate: true,
				VideoSignalTypePresent: true, VideoFormat: 5, VideoFullRange: true,
				ColourDescriptionPresent: true, ColourPrimaries: 9, TransferCharacteristics: 16, MatrixCoefficients: 9,
				ChromaLocInfoPresent: true, ChromaSampleLocTop: 2, ChromaSampleLocBottom: 5,
				TimingInfoPresent: true, NumUnitsInTick: 1001, TimeScale: 60000, FixedFrameRate: true,
				NALHRDPresent: true, NALHRD: HRD{CpbCnt: 3, BitRateScale: 4, CpbSizeScale: 5, InitialCpbRemovalDelayLength: 24, CpbRemovalDelayLength: 22, DpbOutputDelayLength: 20, TimeOffsetLength: 24},
				VCLHRDPresent: true, VCLHRD: HRD{CpbCnt: 1, InitialCpbRemovalDelayLength: 1, CpbRemovalDelayLength: 1, DpbOutputDelayLength: 1},
				LowDelayHRD: true, PicStructPresent: true,
				BitstreamRestriction: true, MotionVectorsOverPicBoundaries: true, MaxBytesPerPicDenom: 2,
				MaxBitsPerMbDenom: 1, Log2MaxMvLengthHorizontal: 15, Log2MaxMvLengthVertical: 13,
				MaxNumReorderFrames: 2, MaxDecFrameBuffering: 4,
			}
		},
	}
	for name, mod := range variants {
		s := baseSPS()
		mod(s)
		nal, err := WriteSPS(s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := ParseSPS(nal, Limits{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got.Raw = nil
		if !s.SeqScalingMatrixPresent || s.ChromaFormatIdc != 3 {
			// Lists 2..5 of 8x8 are derived by fall-back rules.
			for i := 2; i < 6; i++ {
				s.ScalingList8x8[i] = got.ScalingList8x8[i]
			}
		}
		if s.PicOrderCntType == 1 {
			s.ExpectedDeltaPerPOCCycle = got.ExpectedDeltaPerPOCCycle
		}
		if s.PicOrderCntType != 0 {
			s.Log2MaxPOCLsb = 0
		}
		if !reflect.DeepEqual(s, got) {
			t.Errorf("%s: round trip differs: %s", name, diffFields(*got, *s))
		}
	}
}

func TestScalingFallback(t *testing.T) {
	// SPS: only list 0 (explicit) and list 6 (default via delta) coded.
	var w BitWriter
	w.U(8, 0x67)
	w.U(8, 100)
	w.U(8, 0)
	w.U(8, 40)
	w.UE(0) // id
	w.UE(1) // chroma
	w.UE(0)
	w.UE(0)
	w.Flag(false)
	w.Flag(true) // seq_scaling_matrix_present
	for i := 0; i < 8; i++ {
		switch i {
		case 0:
			w.Flag(true)
			writeScalingList(&w, []uint8{20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20})
		case 6:
			w.Flag(true)
			w.SE(-8) // nextScale 0 at j=0: useDefaultScalingMatrixFlag
		default:
			w.Flag(false)
		}
	}
	w.UE(0) // log2_max_frame_num_minus4
	w.UE(2) // poc type
	w.UE(1)
	w.Flag(false)
	w.UE(0)
	w.UE(0)
	w.Flag(true)
	w.Flag(true)
	w.Flag(false)
	w.Flag(false)
	w.TrailingBits()
	sps, err := ParseSPS(Escape(nil, w.Bytes()), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if sps.ScalingList4x4[0][5] != 20 || sps.ScalingList4x4[1] != sps.ScalingList4x4[0] || sps.ScalingList4x4[2] != sps.ScalingList4x4[0] {
		t.Error("rule A: lists 1, 2 must copy list 0")
	}
	if sps.ScalingList4x4[3] != defaultScaling4x4[1] || sps.ScalingList4x4[5] != defaultScaling4x4[1] {
		t.Error("rule A: list 3 default inter, 4-5 copy")
	}
	if sps.ScalingList8x8[0] != defaultScaling8x8[0] || sps.ScalingList8x8[1] != defaultScaling8x8[1] {
		t.Error("8x8 defaults")
	}
	// Table 7-3 values in scan order.
	want := [16]uint8{6, 13, 13, 20, 20, 20, 28, 28, 28, 28, 32, 32, 32, 37, 37, 42}
	if defaultScaling4x4[0] != want {
		t.Errorf("Default_4x4_Intra %v", defaultScaling4x4[0])
	}
	if r := ScanToRaster4x4(&defaultScaling4x4[0]); r != defaultScaling4x4Raster[0] {
		t.Error("ScanToRaster4x4")
	}
	// PPS with rule B: list 0 absent -> SPS list 0; list 1 absent -> PPS list 0.
	p := basePPS()
	p.Transform8x8Mode = true
	p.PicScalingMatrixPresent = true
	var pw BitWriter
	pw.U(8, 0x68)
	pw.UE(0)
	pw.UE(0)
	pw.Flag(false)
	pw.Flag(false)
	pw.UE(0)
	pw.UE(0)
	pw.UE(0)
	pw.Flag(false)
	pw.U(2, 0)
	pw.SE(0)
	pw.SE(0)
	pw.SE(0)
	pw.Flag(false)
	pw.Flag(false)
	pw.Flag(false)
	pw.Flag(true) // transform_8x8_mode
	pw.Flag(true) // pic_scaling_matrix_present
	for i := 0; i < 8; i++ {
		if i == 3 {
			pw.Flag(true)
			writeScalingList(&pw, []uint8{9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9})
		} else {
			pw.Flag(false)
		}
	}
	pw.SE(-3)
	pw.TrailingBits()
	pps, err := ParsePPS(Escape(nil, pw.Bytes()), sps, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if pps.ScalingList4x4[0] != sps.ScalingList4x4[0] || pps.ScalingList4x4[1] != pps.ScalingList4x4[0] {
		t.Error("rule B lists 0/1")
	}
	if pps.ScalingList4x4[3][0] != 9 || pps.ScalingList4x4[4] != pps.ScalingList4x4[3] {
		t.Error("rule B lists 3/4")
	}
	if pps.ScalingList8x8[0] != sps.ScalingList8x8[0] || pps.SecondChromaQPIndexOffset != -3 || !pps.Transform8x8Mode {
		t.Error("rule B 8x8 / tail")
	}
}

func TestSPSRejects(t *testing.T) {
	bad := map[string]func(*SPS){
		"crop":      func(s *SPS) { s.FrameCropping = true; s.CropRight = 32 },
		"direct8x8": func(s *SPS) { s.FrameMbsOnly = false; s.Direct8x8Inference = false },
		"huge":      func(s *SPS) { s.PicWidthInMbs = 1000; s.PicHeightInMapUnits = 1000 },
		"reorder>dpb": func(s *SPS) {
			s.VUIPresent = true
			s.VUI.BitstreamRestriction = true
			s.VUI.MaxNumReorderFrames = 3
			s.VUI.MaxDecFrameBuffering = 2
		},
		"dpb>16": func(s *SPS) { s.VUIPresent = true; s.VUI.BitstreamRestriction = true; s.VUI.MaxDecFrameBuffering = 17 },
	}
	for name, mod := range bad {
		s := baseSPS()
		mod(s)
		nal, err := WriteSPS(s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := ParseSPS(nal, Limits{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Bit depth 15 cannot be written; hand-build it.
	var w BitWriter
	w.U(8, 0x67)
	w.U(8, 110)
	w.U(8, 0)
	w.U(8, 40)
	w.UE(0)
	w.UE(1)
	w.UE(7)
	w.TrailingBits()
	if _, err := ParseSPS(w.Bytes(), Limits{}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("bit depth 15: %v", err)
	}
	// Truncated VUI is tolerated.
	s := baseSPS()
	s.VUIPresent = true
	s.VUI = WebRTCVUI(30, 1)
	nal, _ := WriteSPS(s)
	got, err := ParseSPS(nal[:len(nal)-4], Limits{})
	if err != nil || !got.VUI.Truncated || got.VUI.BitstreamRestriction {
		t.Errorf("truncated VUI: %v %+v", err, got)
	}
}

func TestPPSRoundTripAndFMO(t *testing.T) {
	sps := baseSPS()
	p := basePPS()
	p.ID, p.EntropyCodingMode, p.BottomFieldPicOrderInFramePresent = 7, true, true
	p.NumRefIdxL0DefaultActive, p.NumRefIdxL1DefaultActive = 32, 3
	p.WeightedPred, p.WeightedBipredIdc = true, 2
	p.PicInitQP, p.PicInitQS, p.ChromaQPIndexOffset = 10, 40, -12
	p.DeblockingFilterControlPresent, p.ConstrainedIntraPred, p.RedundantPicCntPresent = true, true, true
	p.Transform8x8Mode, p.SecondChromaQPIndexOffset = true, 12
	nal, err := WritePPS(p, sps)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParsePPS(nal, sps, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	p.SPS, p.Raw = sps, got.Raw
	p.ScalingList4x4, p.ScalingList8x8 = sps.ScalingList4x4, sps.ScalingList8x8
	if !reflect.DeepEqual(p, got) {
		t.Errorf("PPS round trip differs: %s", diffFields(*got, *p))
	}
	// FMO: every map type parses.
	for mt := 0; mt <= 6; mt++ {
		var w BitWriter
		w.U(8, 0x68)
		w.UE(1)
		w.UE(0)
		w.Flag(false)
		w.Flag(false)
		w.UE(2) // three slice groups
		w.UE(uint32(mt))
		switch mt {
		case 0:
			for i := 0; i < 3; i++ {
				w.UE(4)
			}
		case 2:
			w.UE(0)
			w.UE(5)
			w.UE(1)
			w.UE(6)
		case 3, 4, 5:
			w.Flag(true)
			w.UE(1)
		case 6:
			w.UE(15)
			for i := 0; i < 16; i++ {
				w.U(2, uint32(i%3))
			}
		}
		w.UE(0)
		w.UE(0)
		w.Flag(false)
		w.U(2, 0)
		w.SE(0)
		w.SE(0)
		w.SE(0)
		w.Flag(false)
		w.Flag(false)
		w.Flag(false)
		w.TrailingBits()
		got, err := ParsePPS(Escape(nil, w.Bytes()), sps, Limits{})
		if err != nil {
			t.Fatalf("map type %d: %v", mt, err)
		}
		if got.NumSliceGroups != 3 || got.SliceGroupMapType != mt {
			t.Errorf("map type %d: %+v", mt, got)
		}
	}
}

func TestSliceHeaderRoundTrip(t *testing.T) {
	sps := baseSPS()
	sps.FrameMbsOnly = false
	sps.PicOrderCntType = 0
	pps := basePPS()
	pps.EntropyCodingMode, pps.BottomFieldPicOrderInFramePresent = true, true
	pps.WeightedPred, pps.WeightedBipredIdc = true, 1
	pps.RedundantPicCntPresent, pps.DeblockingFilterControlPresent = true, true
	spsP, err := ParseSPS(mustSPS(t, sps), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	ppsP, err := ParsePPS(mustPPS(t, pps, sps), spsP, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	h := &SliceHeader{
		NALRefIdc: 2, NALType: NALSlice, FirstMbInSlice: 3, SliceTypeRaw: 6, SliceType: 1,
		FrameNum: 9, FieldPic: true, BottomField: true, PicOrderCntLsb: 77, RedundantPicCnt: 0,
		DirectSpatialMvPred: true, NumRefIdxActiveOverride: true, NumRefIdxL0Active: 3, NumRefIdxL1Active: 2,
		HasPredWeightTable: true, LumaLog2WeightDenom: 5, ChromaLog2WeightDenom: 3,
		AdaptiveRefPicMarking: true, CabacInitIdc: 2, SliceQPDelta: -4,
		DisableDeblockingFilterIdc: 2, SliceAlphaC0OffsetDiv2: -6, SliceBetaOffsetDiv2: 6,
	}
	h.RefPicListModFlag = [2]bool{true, true}
	h.RefPicListMod[0][0] = RefPicListMod{Idc: 0, Value: 4}
	h.RefPicListMod[0][1] = RefPicListMod{Idc: 2, Value: 1}
	h.NumRefPicListMod[0] = 2
	h.RefPicListMod[1][0] = RefPicListMod{Idc: 1, Value: 0}
	h.NumRefPicListMod[1] = 1
	for l, n := range []int{3, 2} {
		for i := 0; i < n; i++ {
			h.PredWeight[l].LumaWeight[i] = 32
			h.PredWeight[l].ChromaWeight[i] = [2]int16{8, 8}
		}
	}
	h.PredWeight[0].LumaWeightFlag[1] = true
	h.PredWeight[0].LumaWeight[1], h.PredWeight[0].LumaOffset[1] = -128, 127
	h.PredWeight[1].ChromaWeightFlag[0] = true
	h.PredWeight[1].ChromaWeight[0] = [2]int16{1, -2}
	h.PredWeight[1].ChromaOffset[0] = [2]int16{-3, 4}
	h.MMCO[0] = MMCO{Op: 1, DifferenceOfPicNumsMinus1: 3}
	h.MMCO[1] = MMCO{Op: 2, LongTermPicNum: 5}
	h.MMCO[2] = MMCO{Op: 3, DifferenceOfPicNumsMinus1: 1, LongTermFrameIdx: 2}
	h.MMCO[3] = MMCO{Op: 4, MaxLongTermFrameIdxPlus1: 3}
	h.MMCO[4] = MMCO{Op: 6, LongTermFrameIdx: 1}
	h.NumMMCO = 5
	var w BitWriter
	if err := WriteSliceHeader(&w, h, spsP, ppsP); err != nil {
		t.Fatal(err)
	}
	bits := w.BitLen()
	w.U(1, 1)
	w.U(16, 0) // slice data with zeros, to force emulation prevention after the header
	w.TrailingBits()
	nal := Escape(nil, w.Bytes())
	var got SliceHeader
	if err := ParseSliceHeader(&got, nal, ppsP, spsP); err != nil {
		t.Fatal(err)
	}
	if got.HeaderBits != bits {
		t.Errorf("HeaderBits %d, want %d", got.HeaderBits, bits)
	}
	h.HeaderBits, h.HeaderEPB, h.DecRefPicMarkingBits = got.HeaderBits, got.HeaderEPB, got.DecRefPicMarkingBits
	if !reflect.DeepEqual(h, &got) {
		t.Errorf("slice header round trip differs: %s", diffFields(got, *h))
	}
	if got.DecRefPicMarkingBits == 0 {
		t.Error("DecRefPicMarkingBits not measured")
	}
}

func TestSliceHeaderEPBCount(t *testing.T) {
	// first_mb_in_slice = 0 ("1"), slice_type I ... craft a header whose
	// bytes contain 00 00 0x: a large frame_num field of zeros.
	sps := baseSPS()
	sps.Log2MaxFrameNum = 16
	sps.PicOrderCntType = 0
	sps.Log2MaxPOCLsb = 16
	spsP, _ := ParseSPS(mustSPS(t, sps), Limits{})
	ppsP, _ := ParsePPS(mustPPS(t, basePPS(), sps), spsP, Limits{})
	h := &SliceHeader{NALRefIdc: 0, NALType: NALSlice, SliceTypeRaw: 2, SliceType: 2, FrameNum: 0, PicOrderCntLsb: 0}
	var w BitWriter
	if err := WriteSliceHeader(&w, h, spsP, ppsP); err != nil {
		t.Fatal(err)
	}
	bits := w.BitLen()
	w.TrailingBits()
	nal := Escape(nil, w.Bytes())
	var got SliceHeader
	if err := ParseSliceHeader(&got, nal, ppsP, spsP); err != nil {
		t.Fatal(err)
	}
	if got.HeaderBits != bits || got.HeaderEPB == 0 {
		t.Errorf("bits %d (want %d), EPB %d; nal %x", got.HeaderBits, bits, got.HeaderEPB, nal)
	}
}

func TestSliceHeaderRejects(t *testing.T) {
	sps := baseSPS()
	spsP, _ := ParseSPS(mustSPS(t, sps), Limits{})
	ppsP, _ := ParsePPS(mustPPS(t, basePPS(), sps), spsP, Limits{})
	cases := map[string]*SliceHeader{
		"IDR P":         {NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, SliceTypeRaw: 0, SliceType: 0, NumRefIdxL0Active: 1},
		"IDR frame_num": {NALRefIdc: 3, NALType: NALSliceIDR, IDR: true, SliceTypeRaw: 2, SliceType: 2, FrameNum: 1},
		"first_mb":      {NALRefIdc: 1, NALType: NALSlice, SliceTypeRaw: 2, SliceType: 2, FirstMbInSlice: 16},
		"refidx>16":     {NALRefIdc: 1, NALType: NALSlice, SliceTypeRaw: 0, SliceType: 0, NumRefIdxActiveOverride: true, NumRefIdxL0Active: 17},
		"qp":            {NALRefIdc: 1, NALType: NALSlice, SliceTypeRaw: 2, SliceType: 2, SliceQPDelta: 26},
	}
	for name, h := range cases {
		var w BitWriter
		if err := WriteSliceHeader(&w, h, spsP, ppsP); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		w.TrailingBits()
		var got SliceHeader
		if err := ParseSliceHeader(&got, Escape(nil, w.Bytes()), ppsP, spsP); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Data partitioning is unsupported.
	if err := ParseSliceHeader(&SliceHeader{}, []byte{0x22, 0x80}, ppsP, spsP); !errors.Is(err, ErrUnsupported) {
		t.Errorf("data partitioning: %v", err)
	}
	// MMCO list longer than 66 entries.
	var w BitWriter
	h := &SliceHeader{NALRefIdc: 1, NALType: NALSlice, SliceTypeRaw: 2, SliceType: 2, FrameNum: 1}
	WriteSliceHeader(&w, h, spsP, ppsP)
	b := w.Bytes()
	// Rebuild by hand: same prefix, then adaptive flag and 67 MMCO 4 ops.
	var w2 BitWriter
	w2.U(8, 0x21)
	w2.UE(0)
	w2.UE(2)
	w2.UE(0)
	w2.U(4, 1)
	w2.U(8, 0) // poc lsb
	w2.Flag(true)
	for i := 0; i < 67; i++ {
		w2.UE(4)
		w2.UE(0)
	}
	w2.UE(0)
	w2.SE(0)
	w2.TrailingBits()
	_ = b
	if err := ParseSliceHeader(&SliceHeader{}, Escape(nil, w2.Bytes()), ppsP, spsP); !errors.Is(err, ErrCorrupt) {
		t.Errorf("67 MMCOs: %v", err)
	}
}

func mustSPS(t *testing.T, s *SPS) []byte {
	t.Helper()
	b, err := WriteSPS(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustPPS(t *testing.T, p *PPS, s *SPS) []byte {
	t.Helper()
	b, err := WritePPS(p, s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAUD(t *testing.T) {
	a := WriteAUD(2)
	if !bytes.Equal(a, []byte{0x09, 0x50}) {
		t.Errorf("AUD %x", a)
	}
}

func TestPOC(t *testing.T) {
	sps0 := baseSPS()
	sps0.Log2MaxPOCLsb = 4 // MaxPicOrderCntLsb 16
	var st pocState
	// Type 0: lsb wraps 14 -> 2 means msb += 16.
	seq := []struct {
		lsb  int
		want int32
	}{{0, 0}, {6, 6}, {14, 14}, {2, 18}, {10, 26}, {4, 20}}
	for i, s := range seq {
		in := pocInput{idr: i == 0, refIdc: 1, lsb: s.lsb}
		r, err := st.compute(sps0, in)
		if err != nil || r.top != s.want || r.bottom != s.want {
			t.Fatalf("type 0 step %d: %d/%d %v, want %d", i, r.top, r.bottom, err, s.want)
		}
		st.update(sps0, in, r, false, 0)
	}
	// Backwards wrap: from msb 16, lsb 2 after lsb 12 -> msb 32? no: 12 -> 2 is +6 forward.
	// Field: bottom field uses its own lsb; frame uses delta_bottom.
	r, _ := st.compute(sps0, pocInput{refIdc: 1, lsb: 5, deltaBottom: 1})
	if r.top != 21 || r.bottom != 22 {
		t.Errorf("type 0 delta bottom: %d/%d", r.top, r.bottom)
	}
	r, _ = st.compute(sps0, pocInput{refIdc: 1, lsb: 5, field: true, bottom: true})
	if r.bottom != 21 || r.top != 0 {
		t.Errorf("type 0 bottom field: %d/%d", r.top, r.bottom)
	}
	// MMCO5 resets prevLsb to the top POC after reset.
	st.update(sps0, pocInput{refIdc: 1, lsb: 5}, pocResult{top: 21, bottom: 21, msb: 16}, true, 0)
	r, _ = st.compute(sps0, pocInput{refIdc: 1, lsb: 3})
	if r.top != 3 {
		t.Errorf("type 0 after MMCO5: %d", r.top)
	}

	// Type 2.
	sps2 := baseSPS()
	sps2.PicOrderCntType = 2
	st.reset()
	fns := []struct {
		fn, ref int
		want    int32
	}{{0, 1, 0}, {1, 1, 2}, {2, 0, 3}, {2, 1, 4}, {15, 1, 30}, {0, 1, 32}, {1, 0, 33}}
	for i, f := range fns {
		in := pocInput{idr: i == 0, refIdc: f.ref, frameNum: f.fn}
		r, err := st.compute(sps2, in)
		if err != nil || r.top != f.want {
			t.Fatalf("type 2 step %d: %d %v, want %d", i, r.top, err, f.want)
		}
		st.update(sps2, in, r, false, 0)
	}

	// Type 1 with a 3-frame cycle: offsets 2, 3, -1 (ExpectedDelta 4),
	// offset_for_non_ref_pic -5, offset_for_top_to_bottom_field 1.
	sps1 := baseSPS()
	sps1.PicOrderCntType = 1
	sps1.NumRefFramesInPOCCycle = 3
	sps1.OffsetForRefFrame[0], sps1.OffsetForRefFrame[1], sps1.OffsetForRefFrame[2] = 2, 3, -1
	sps1.ExpectedDeltaPerPOCCycle = 4
	sps1.OffsetForNonRefPic = -5
	sps1.OffsetForTopToBottomField = 1
	st.reset()
	steps := []struct {
		fn, ref int
		top     int32
	}{
		{0, 1, 0}, // IDR: abs 0
		{1, 1, 2}, // abs 1: cycle 0, in 0 -> 2
		{2, 1, 5}, // abs 2: 2+3
		{3, 1, 4}, // abs 3: 2+3-1
		{4, 1, 6}, // abs 4: cycle 1 -> 4+2
		{5, 0, 4}, // non-ref: abs 5-1=4 -> 6, -5 -> 1? see below
	}
	for i, s := range steps[:5] {
		in := pocInput{idr: i == 0, refIdc: s.ref, frameNum: s.fn}
		r, err := st.compute(sps1, in)
		if err != nil || r.top != s.top || r.bottom != s.top+1 {
			t.Fatalf("type 1 step %d: %d/%d %v, want %d", i, r.top, r.bottom, err, s.top)
		}
		st.update(sps1, in, r, false, 0)
	}
	// Non-reference frame_num 5: absFrameNum 5-1 = 4 -> expected 6, + (-5) = 1.
	r, _ = st.compute(sps1, pocInput{refIdc: 0, frameNum: 5})
	if r.top != 1 {
		t.Errorf("type 1 non-ref: %d", r.top)
	}
	// Bottom field: expected + offset_for_top_to_bottom_field + delta[0].
	r, _ = st.compute(sps1, pocInput{refIdc: 1, frameNum: 5, field: true, bottom: true, delta: [2]int32{2, 0}})
	if r.bottom != 2+3+4+1+2 {
		t.Errorf("type 1 bottom field: %d", r.bottom)
	}
	// Overflow is an error, not a wrap.
	sps1.OffsetForRefFrame[0] = 1<<31 - 1
	sps1.ExpectedDeltaPerPOCCycle = 1<<31 - 1 + 3 - 1
	st.prevFrameNumOffset = 1 << 20
	if _, err := st.compute(sps1, pocInput{refIdc: 1, frameNum: 1}); err == nil {
		t.Error("POC overflow accepted")
	}
}

func TestLevelDPB(t *testing.T) {
	s := baseSPS()
	s.LevelIdc, s.PicWidthInMbs, s.PicHeightInMapUnits = 30, 45, 36 // 720x576 at level 3: 8100/1620 = 5
	if n := s.MaxDpbFrames(); n != 5 {
		t.Errorf("MaxDpbFrames %d", n)
	}
	s.LevelIdc, s.ProfileIdc, s.ConstraintFlags = 11, 66, 0x10 // level 1b
	s.PicWidthInMbs, s.PicHeightInMapUnits = 11, 9
	if n := s.MaxDpbFrames(); n != 4 {
		t.Errorf("level 1b MaxDpbFrames %d", n)
	}
	s.VUIPresent, s.VUI.BitstreamRestriction, s.VUI.MaxDecFrameBuffering = true, true, 1
	s.MaxNumRefFrames = 2
	if s.DPBSize() != 2 {
		t.Errorf("DPBSize clamps to max_num_ref_frames: %d", s.DPBSize())
	}
}

// diffFields lists the top-level fields that differ between two structs.
func diffFields(a, b any) string {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	out := ""
	for i := 0; i < va.NumField(); i++ {
		if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			out += fmt.Sprintf(" %s: got %v want %v;", va.Type().Field(i).Name, va.Field(i).Interface(), vb.Field(i).Interface())
		}
	}
	return out
}
