package vaapi

import (
	"testing"

	"browser/media/codec/video/h264syntax"
)

// encodedSeed is a small stream from our header writer: SPS, PPS and an
// IDR slice header followed by a few bytes of (meaningless) slice data.
func encodedSeed() []byte {
	h := h264SeqHeader{profileIdc: 100, levelIdc: 31, mbW: 20, mbH: 12, cropBottom: 8,
		log2MaxFrameNum: 8, log2MaxPOCLsb: 8, numUnitsInTick: 1000, timeScale: 60000, cabac: true, transform8x8: true, maxNumRefFrames: 1}
	sps, _ := h.sps()
	pps, _ := h.pps()
	sl, _ := h.slice(h264SliceHeader{idr: true, ref: true, sliceType: 2})
	out := append(append(append([]byte{}, sps...), pps...), sl...)
	out = append(out, 0x80, 0x11, 0x22, 0x33)
	p1, _ := h.slice(h264SliceHeader{ref: true, sliceType: 0, frameNum: 1, pocLsb: 2})
	out = append(out, p1...)
	return append(out, 0x9a, 0x44)
}

// TestHeaderWriterRoundTrip parses the packed headers the encoder sends
// with h264syntax and checks the fields and the header bit counts.
func TestHeaderWriterRoundTrip(t *testing.T) {
	for _, cabac := range []bool{false, true} {
		h := h264SeqHeader{profileIdc: 66, constraintFlags: 0xc0, levelIdc: 31, mbW: 40, mbH: 23, cropBottom: 8,
			log2MaxFrameNum: 8, log2MaxPOCLsb: 8, numUnitsInTick: 1000, timeScale: 60000, maxNumRefFrames: 1}
		if cabac {
			h.profileIdc, h.constraintFlags, h.cabac, h.transform8x8 = 100, 0, true, true
		}
		spsNAL, _ := h.sps()
		ppsNAL, _ := h.pps()
		sps, err := h264syntax.ParseSPS(spsNAL[4:], h264syntax.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if sps.PicWidthInMbs != 40 || sps.PicHeightInMapUnits != 23 || !sps.FrameMbsOnly || sps.CropBottom != 4 ||
			sps.Log2MaxFrameNum != 8 || sps.MaxNumRefFrames != 1 || sps.VUI.MaxNumReorderFrames != 0 {
			t.Fatalf("SPS round trip: %+v", sps)
		}
		pps, err := h264syntax.ParsePPS(ppsNAL[4:], sps, h264syntax.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if pps.EntropyCodingMode != cabac || pps.Transform8x8Mode != h.transform8x8 || !pps.DeblockingFilterControlPresent {
			t.Fatalf("PPS round trip: %+v", pps)
		}
		for _, s := range []h264SliceHeader{
			{idr: true, ref: true, sliceType: 2, idrPicID: 3},
			{ref: true, sliceType: 0, frameNum: 17, pocLsb: 34},
			{sliceType: 0, frameNum: 18, pocLsb: 36, qpDelta: -3},
		} {
			nal, bits := h.slice(s)
			// Append slice data so the parser has bytes after the header.
			full := append(append([]byte{}, nal[4:]...), 0xff, 0xff)
			sh := &h264syntax.SliceHeader{}
			if err := h264syntax.ParseSliceHeader(sh, full, pps, sps); err != nil {
				t.Fatalf("%+v: %v", s, err)
			}
			if sh.IDR != s.idr || sh.SliceType != s.sliceType || sh.FrameNum != int(s.frameNum) || sh.PicOrderCntLsb != int(s.pocLsb) ||
				(sh.NALRefIdc != 0) != s.ref || sh.SliceQPDelta != int(s.qpDelta) || (s.idr && sh.IDRPicID != int(s.idrPicID)) {
				t.Fatalf("slice round trip: wrote %+v, read %+v", s, sh)
			}
			if sh.HeaderBits+8*sh.HeaderEPB != bits-32 {
				t.Fatalf("slice header bits: parser %d (+%d EPB), writer %d", sh.HeaderBits, sh.HeaderEPB, bits-32)
			}
		}
	}
}

// FuzzH264VAParams runs arbitrary streams through the parser and builds
// every VA parameter buffer the decoder would send, checking that each
// value fits its field. No driver is involved: this covers the Go side
// of the bitstream-to-driver path.
func FuzzH264VAParams(f *testing.F) {
	f.Add(encodedSeed())
	f.Add([]byte{0, 0, 1, 0x67, 0x42, 0xc0, 0x1e, 0xda, 0x02, 0x80, 0xbf, 0xe5, 0, 0, 1, 0x68, 0xce, 0x38, 0x80, 0, 0, 1, 0x65, 0x88, 0x84})
	f.Fuzz(func(t *testing.T, data []byte) {
		s := h264syntax.NewSession(h264syntax.Limits{})
		nals, err := h264syntax.SplitAnnexB(nil, data, h264syntax.Limits{})
		if err != nil {
			return
		}
		nextID := 100
		var pp vaPictureParameterBufferH264
		var iq vaIQMatrixBufferH264
		var sp vaSliceParameterBufferH264
		handle := func(evs []h264syntax.Event) {
			for i := range evs {
				ev := &evs[i]
				switch ev.Kind {
				case h264syntax.EventPictureStart:
					if !ev.Pic.SecondField {
						ev.Pic.ID = nextID
						nextID++
					}
					if h264CheckSupported(ev.Pic.SPS, ev.Pic.PPS) != nil {
						continue
					}
					fillH264PicParams(&pp, ev.Pic.SPS, ev.Pic.PPS, ev.Pic.Header)
					fillH264IQMatrix(&iq, ev.Pic.PPS)
					if int(pp.PictureWidthInMbsMinus1)+1 != ev.Pic.SPS.PicWidthInMbs || int(pp.FrameNum) != ev.Pic.Header.FrameNum {
						t.Fatalf("narrowing lost a value: %+v", pp)
					}
					for j := range ev.Pic.RefFrames {
						r := vaRef(&ev.Pic.RefFrames[j])
						if ev.Pic.RefFrames[j].ID >= 0 && r.PictureID != uint32(ev.Pic.RefFrames[j].ID) {
							t.Fatal("ref id")
						}
					}
				case h264syntax.EventSlice:
					fillH264SliceParams(&sp, ev.Header, len(ev.NAL))
					if int(sp.SliceDataBitOffset) != ev.Header.HeaderBits || int(sp.SliceQPDelta) != ev.Header.SliceQPDelta ||
						int(sp.FirstMbInSlice) != ev.Header.FirstMbInSlice || len(ev.RefList0) > 32 || len(ev.RefList1) > 32 {
						t.Fatalf("slice narrowing: %+v", ev.Header)
					}
					for j := range ev.RefList0 {
						vaRef(&ev.RefList0[j])
					}
				}
			}
		}
		for _, n := range nals {
			evs, _ := s.Push(n)
			handle(evs)
		}
		evs, _ := s.Flush()
		handle(evs)
	})
}
