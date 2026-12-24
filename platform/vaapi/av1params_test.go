package vaapi

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"browser/imagecodec/av1video"
)

// av1Clips are the AV1 IVF clips the parameter tests run on (the media
// tree's, and with $AV1_VECTORS the libaom vectors).
func av1Clips() []string {
	clips, _ := filepath.Glob("../../media/codec/video/av1/testdata/*.ivf")
	if dir := os.Getenv("AV1_VECTORS"); dir != "" {
		more, _ := filepath.Glob(filepath.Join(dir, "*.ivf"))
		clips = append(clips, more...)
	}
	return clips
}

// checkAV1Params fills the VA buffers for one frame and checks each field
// against the parsed header.
func checkAV1Params(t *testing.T, where string, seq *av1video.SeqHeader, fr *av1video.ParsedFrame, tuLen int) {
	h := &fr.Header
	var refs [8]uint32
	for i := range refs {
		refs[i] = uint32(100 + i)
	}
	var pp vaDecPictureParameterBufferAV1
	fillAV1PicParams(&pp, seq, h, 7, 8, &refs)
	bad := func(field string, got, want any) {
		t.Errorf("%s: %s = %v, want %v", where, field, got, want)
	}
	if int(pp.FrameWidthMinus1)+1 != h.UpscaledWidth || int(pp.FrameHeightMinus1)+1 != h.FrameHeight {
		bad("frame size", [2]int{int(pp.FrameWidthMinus1) + 1, int(pp.FrameHeightMinus1) + 1}, [2]int{h.UpscaledWidth, h.FrameHeight})
	}
	if pp.CurrentFrame != 7 || pp.CurrentDisplayPicture != 8 {
		bad("surfaces", pp.CurrentFrame, 7)
	}
	if bd := map[int]uint8{8: 0, 10: 1, 12: 2}[seq.BitDepth]; pp.BitDepthIdx != bd {
		bad("bit_depth_idx", pp.BitDepthIdx, bd)
	}
	if got := int(bitsAt(pp.PicInfoFields, av1PicFrameType, 2)); got != h.FrameType {
		bad("frame_type", got, h.FrameType)
	}
	if got := bitsAt(pp.PicInfoFields, av1PicShowFrame, 1) == 1; got != h.ShowFrame {
		bad("show_frame", got, h.ShowFrame)
	}
	if got := bitsAt(pp.PicInfoFields, av1PicUseSuperres, 1) == 1; got != h.UseSuperres {
		bad("use_superres", got, h.UseSuperres)
	}
	if got := bitsAt(pp.SeqInfoFields, av1SeqEnableCdef, 1) == 1; got != seq.EnableCdef {
		bad("enable_cdef", got, seq.EnableCdef)
	}
	if got := bitsAt(pp.SeqInfoFields, av1SeqUse128x128SB, 1) == 1; got != seq.Use128x128Superblock {
		bad("use_128x128_superblock", got, seq.Use128x128Superblock)
	}
	for i := range refs {
		want := refs[i]
		if h.FrameType == 0 && h.ShowFrame {
			want = invalidID
		}
		if pp.RefFrameMap[i] != want {
			bad("ref_frame_map", pp.RefFrameMap[i], want)
		}
	}
	if h.FrameType == 1 || h.FrameType == 3 {
		for i, r := range h.RefFrameIdx {
			if int(pp.RefFrameIdx[i]) != r {
				bad("ref_frame_idx", pp.RefFrameIdx[i], r)
			}
		}
	}
	if int(pp.TileCols) != h.TileCols || int(pp.TileRows) != h.TileRows || int(pp.TileCountMinus1)+1 != h.TileCols*h.TileRows {
		bad("tiles", [2]uint8{pp.TileCols, pp.TileRows}, [2]int{h.TileCols, h.TileRows})
	}
	for i, w := range h.TileWidthSb {
		if int(pp.WidthInSbsMinus1[i])+1 != w {
			bad("width_in_sbs", pp.WidthInSbsMinus1[i], w-1)
		}
	}
	if int(pp.BaseQIndex) != h.BaseQIdx || int(pp.UDcDeltaQ) != h.DeltaQUDc || int(pp.VAcDeltaQ) != h.DeltaQVAc {
		bad("quantizer", pp.BaseQIndex, h.BaseQIdx)
	}
	if int(pp.FilterLevel[0]) != h.LoopFilterLevel[0] || int(pp.FilterLevel[1]) != h.LoopFilterLevel[1] ||
		int(pp.FilterLevelU) != h.LoopFilterLevel[2] || int(pp.FilterLevelV) != h.LoopFilterLevel[3] {
		bad("filter_level", pp.FilterLevel, h.LoopFilterLevel)
	}
	for i := range pp.RefDeltas {
		if int(pp.RefDeltas[i]) != h.LoopFilterRefDeltas[i] {
			bad("ref_deltas", pp.RefDeltas, h.LoopFilterRefDeltas)
		}
	}
	if int(pp.CdefDampingMinus3)+3 != h.CdefDamping || int(pp.CdefBits) != h.CdefBits {
		bad("cdef", pp.CdefDampingMinus3, h.CdefDamping)
	}
	for i := 0; i < 1<<uint(h.CdefBits); i++ {
		sec := int(pp.CdefYStrengths[i] & 3)
		if sec == 3 {
			sec = 4
		}
		if int(pp.CdefYStrengths[i]>>2) != h.CdefYPriStrength[i] || sec != h.CdefYSecStrength[i] {
			bad("cdef_y_strengths", pp.CdefYStrengths[i], [2]int{h.CdefYPriStrength[i], h.CdefYSecStrength[i]})
		}
	}
	for p := 0; p < 3; p++ {
		if got := int(pp.LoopRestorationFields>>uint(2*p)) & 3; got != h.FrameRestorationType[p] {
			bad("frame_restoration_type", got, h.FrameRestorationType[p])
		}
	}
	if h.FrameRestorationType != [3]int{} {
		if got := 64 << (pp.LoopRestorationFields >> 6 & 3); int(got) != h.LoopRestorationSize[0] {
			bad("lr_unit_shift", got, h.LoopRestorationSize[0])
		}
		if got := h.LoopRestorationSize[0] >> (pp.LoopRestorationFields >> 8 & 1); got != h.LoopRestorationSize[1] {
			bad("lr_uv_shift", got, h.LoopRestorationSize[1])
		}
	}
	if got := int(bitsAt(pp.ModeControlFields, av1ModeTxMode, 2)); got != h.TxMode {
		bad("tx_mode", got, h.TxMode)
	}
	if h.SegmentationEnabled {
		for i := 0; i < 8; i++ {
			for j := 0; j < 8; j++ {
				if (pp.SegInfo.FeatureMask[i]>>uint(j)&1 == 1) != h.FeatureEnabled[i][j] || int(pp.SegInfo.FeatureData[i][j]) != h.FeatureData[i][j] {
					bad("segmentation feature", [2]int{i, j}, h.FeatureData[i][j])
				}
			}
		}
	}
	for i := range pp.WM {
		if int(pp.WM[i].WMType) != h.GmType[i+1] || (pp.WM[i].Invalid == 1) == h.GmValid[i+1] {
			bad("wm", pp.WM[i], h.GmType[i+1])
		}
	}
	if g := &h.FilmGrain; seq.FilmGrainParamsPresent && g.ApplyGrain {
		fg := &pp.FilmGrainInfo
		if fg.FilmGrainInfoFields&1 == 0 || int(fg.GrainSeed) != g.GrainSeed || int(fg.NumYPoints) != g.NumYPoints ||
			int(fg.ArCoeffsY[0]) != g.ArCoeffsYPlus128[0]-128 {
			bad("film grain", fg.GrainSeed, g.GrainSeed)
		}
	}
	if len(fr.Tiles) > 0 {
		sps := make([]vaSliceParameterBufferAV1, len(fr.Tiles))
		base := fr.Tiles[0].Offset
		fillAV1SliceParams(sps, fr.Tiles, base)
		for i, tl := range fr.Tiles {
			sp := sps[i]
			if int(sp.SliceDataOffset)+base != tl.Offset || int(sp.SliceDataSize) != tl.Size ||
				int(sp.TileRow) != tl.Row || int(sp.TileColumn) != tl.Col || tl.Offset+tl.Size > tuLen {
				bad("slice", sp, tl)
			}
		}
	}
}

// TestAV1ParamsFromParser fills the VA buffers for every frame of the
// AV1 clips and checks the fields against the parser's headers.
func TestAV1ParamsFromParser(t *testing.T) {
	clips := av1Clips()
	if len(clips) == 0 {
		t.Skip("no clips")
	}
	checked := 0
	for _, clip := range clips {
		p := av1video.NewHeaderParser(av1video.Options{})
		data, err := os.ReadFile(clip)
		if err != nil || len(data) < 32 || string(data[:4]) != "DKIF" {
			continue
		}
		for i, tu := range ivfFrames(t, clip) {
			res, err := p.Parse(tu)
			if err != nil {
				t.Fatalf("%s TU %d: %v", clip, i, err)
			}
			for j := range res.Frames {
				fr := &res.Frames[j]
				if fr.Header.ShowExistingFrame {
					continue
				}
				where := filepath.Base(clip) + " TU " + strconv.Itoa(i)
				if n := res.Seq.OperatingPointIdc >> 8; res.Seq.Profile == 0 && !res.Seq.MonoChrome && n&(n-1) == 0 {
					if err := av1CheckSupported(res.Seq, &fr.Header, 1<<16, 1<<16); err != nil && fr.Header.UpscaledWidth >= av1MinSize && fr.Header.FrameHeight >= av1MinSize {
						t.Errorf("%s: rejected: %v", where, err)
					}
				}
				checkAV1Params(t, where, res.Seq, fr, len(tu))
				checked++
			}
			if t.Failed() {
				return
			}
		}
	}
	t.Logf("%d frames checked", checked)
}

// FuzzAV1Params runs the pre-submission path (parse, check, fill) on
// arbitrary temporal units.
func FuzzAV1Params(f *testing.F) {
	for _, clip := range av1Clips() {
		for i, tu := range ivfFrames(f, clip) {
			if i < 2 {
				f.Add(tu)
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p := av1video.NewHeaderParser(av1video.Options{MaxWidth: 4096, MaxHeight: 4096, MaxPixels: 1 << 24})
		res, err := p.Parse(data)
		if err != nil {
			return
		}
		var refs [8]uint32
		for i := range res.Frames {
			fr := &res.Frames[i]
			if av1CheckSupported(res.Seq, &fr.Header, 8192, 8192) != nil {
				continue
			}
			var pp vaDecPictureParameterBufferAV1
			fillAV1PicParams(&pp, res.Seq, &fr.Header, 1, 1, &refs)
			if len(fr.Tiles) > 0 {
				sps := make([]vaSliceParameterBufferAV1, len(fr.Tiles))
				fillAV1SliceParams(sps, fr.Tiles, fr.Tiles[0].Offset)
			}
		}
	})
}
