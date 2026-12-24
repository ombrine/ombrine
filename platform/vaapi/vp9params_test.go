package vaapi

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"browser/media/codec/video"
	"browser/media/codec/video/vp9"
)

// ivfFrames splits an IVF file (test clips) into sample payloads.
func ivfFrames(t testing.TB, path string) [][]byte {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		t.Fatalf("%s: not IVF", path)
	}
	var out [][]byte
	for p := int(binary.LittleEndian.Uint16(data[6:])); p+12 <= len(data); {
		n := int(binary.LittleEndian.Uint32(data[p:]))
		p += 12
		if n > len(data)-p {
			break
		}
		out = append(out, data[p:p+n])
		p += n
	}
	return out
}

func bitsAt(v uint32, pos, n uint) uint32 { return v >> pos & (1<<n - 1) }

// TestVP9ParamsFromParser fills the VA buffers for every frame of the
// VP9 test clips and checks each field against the parser's header.
func TestVP9ParamsFromParser(t *testing.T) {
	clips, _ := filepath.Glob("../../media/codec/video/vp9/testdata/*.ivf")
	if len(clips) == 0 {
		t.Skip("no clips")
	}
	checked := 0
	for _, clip := range clips {
		p := vp9.NewHeaderParser(video.Options{})
		var frames [][]byte
		for si, sample := range ivfFrames(t, clip) {
			var err error
			frames, err = vp9.Frames(frames[:0], sample)
			if err != nil {
				t.Fatal(err)
			}
			for _, fr := range frames {
				var h vp9.FrameHeader
				if err := p.Parse(fr, &h); err != nil {
					t.Fatalf("%s %d: %v", clip, si, err)
				}
				if h.ShowExisting {
					continue
				}
				supported := vp9CheckSupported(&h, 8192, 8192) == nil
				if (h.Profile == 0 || h.Profile == 2) && h.SubX == 1 && h.SubY == 1 && h.BitDepth <= 10 && !supported {
					t.Fatalf("%s %d: supported frame refused: %v", clip, si, vp9CheckSupported(&h, 8192, 8192))
				}
				refs := [8]uint32{10, 11, 12, 13, 14, 15, 16, invalidID}
				var pp vaDecPictureParameterBufferVP9
				fillVP9PicParams(&pp, &h, &refs)
				f := pp.PicFields
				want := []struct {
					name      string
					got, want uint32
				}{
					{"width", uint32(pp.FrameWidth), uint32(h.Width)},
					{"height", uint32(pp.FrameHeight), uint32(h.Height)},
					{"ssx", bitsAt(f, vp9PicSubsamplingX, 1), uint32(h.SubX)},
					{"ssy", bitsAt(f, vp9PicSubsamplingY, 1), uint32(h.SubY)},
					{"frame_type", bitsAt(f, vp9PicFrameType, 1), b32(!h.KeyFrame)},
					{"show_frame", bitsAt(f, vp9PicShowFrame, 1), b32(h.ShowFrame)},
					{"error_res", bitsAt(f, vp9PicErrorResilient, 1), b32(h.ErrorRes)},
					{"intra_only", bitsAt(f, vp9PicIntraOnly, 1), b32(h.IntraOnly)},
					{"hp", bitsAt(f, vp9PicAllowHighPrecMV, 1), b32(h.AllowHP && !h.KeyFrame)},
					{"filter", bitsAt(f, vp9PicMcompFilterType, 3), uint32(h.InterpFilter)},
					{"parallel", bitsAt(f, vp9PicFrameParallel, 1), b32(h.ParallelMode)},
					{"reset", bitsAt(f, vp9PicResetFrameContext, 2), uint32(h.ResetContext)},
					{"refresh_ctx", bitsAt(f, vp9PicRefreshFrameContext, 1), b32(h.RefreshContext)},
					{"ctx_idx", bitsAt(f, vp9PicFrameContextIdx, 2), uint32(h.ContextIdx)},
					{"seg", bitsAt(f, vp9PicSegEnabled, 1), b32(h.SegEnabled)},
					{"seg_temporal", bitsAt(f, vp9PicSegTemporalUpdate, 1), b32(h.SegTemporalUpdate)},
					{"seg_map", bitsAt(f, vp9PicSegUpdateMap, 1), b32(h.SegUpdateMap)},
					{"lossless", bitsAt(f, vp9PicLosslessFlag, 1), b32(h.Lossless)},
					{"filter_level", uint32(pp.FilterLevel), uint32(h.FilterLevel)},
					{"sharpness", uint32(pp.SharpnessLevel), uint32(h.Sharpness)},
					{"tile_rows", uint32(pp.Log2TileRows), uint32(h.Log2TileRows)},
					{"tile_cols", uint32(pp.Log2TileColumns), uint32(h.Log2TileCols)},
					{"header_len", uint32(pp.FrameHeaderLengthInBytes), uint32(h.HeaderSize)},
					{"first_partition", uint32(pp.FirstPartitionSize), uint32(h.CompressedSize)},
					{"profile", uint32(pp.Profile), uint32(h.Profile)},
					{"bit_depth", uint32(pp.BitDepth), uint32(h.BitDepth)},
				}
				if !h.KeyFrame && !h.IntraOnly {
					want = append(want, []struct {
						name      string
						got, want uint32
					}{
						{"last", bitsAt(f, vp9PicLastRefFrame, 3), uint32(h.RefIdx[0])},
						{"last_bias", bitsAt(f, vp9PicLastRefSignBias, 1), b32(h.SignBias[0])},
						{"golden", bitsAt(f, vp9PicGoldenRefFrame, 3), uint32(h.RefIdx[1])},
						{"golden_bias", bitsAt(f, vp9PicGoldenRefSignBias, 1), b32(h.SignBias[1])},
						{"alt", bitsAt(f, vp9PicAltRefFrame, 3), uint32(h.RefIdx[2])},
						{"alt_bias", bitsAt(f, vp9PicAltRefSignBias, 1), b32(h.SignBias[2])},
					}...)
				}
				for _, w := range want {
					if w.got != w.want {
						t.Fatalf("%s sample %d: %s = %d, want %d", clip, si, w.name, w.got, w.want)
					}
				}
				if pp.ReferenceFrames != refs || pp.MbSegmentTreeProbs != h.SegTreeProbs || pp.SegmentPredProbs != h.SegPredProbs {
					t.Fatalf("%s sample %d: refs/probs", clip, si)
				}
				var sp vaSliceParameterBufferVP9
				fillVP9SliceParams(&sp, &h, len(fr))
				if sp.SliceDataSize != uint32(len(fr)) || sp.SliceDataOffset != 0 || sp.SliceDataFlag != sliceDataFlagAll {
					t.Fatalf("slice data fields")
				}
				for i, g := range sp.SegParam {
					s := &h.Segments[i]
					if g.LumaDCQuantScale != s.Dequant[0][0] || g.LumaACQuantScale != s.Dequant[0][1] ||
						g.ChromaDCQuantScale != s.Dequant[1][0] || g.ChromaACQuantScale != s.Dequant[1][1] ||
						g.FilterLevel != s.FilterLevel ||
						g.SegmentFlags != uint16(b32(s.RefEnabled))|uint16(s.Ref)<<1|uint16(b32(s.Skip))<<3 {
						t.Fatalf("%s sample %d: segment %d: %+v from %+v", clip, si, i, g, *s)
					}
					if s.Dequant[0][1] <= 0 {
						t.Fatalf("%s sample %d: zero dequantiser", clip, si)
					}
				}
				checked++
			}
		}
	}
	if checked == 0 {
		t.Fatal("no frames checked")
	}
}

// TestVP9KeyFrameGolden pins the buffers for the first key frame of the
// 66x50 profile 0 clip (testdata/README).
func TestVP9KeyFrameGolden(t *testing.T) {
	fr := ivfFrames(t, "../../media/codec/video/vp9/testdata/tiny-420.ivf")
	p := vp9.NewHeaderParser(video.Options{})
	frames, err := vp9.Frames(nil, fr[0])
	if err != nil {
		t.Fatal(err)
	}
	var h vp9.FrameHeader
	if err := p.Parse(frames[0], &h); err != nil {
		t.Fatal(err)
	}
	var refs [8]uint32
	for i := range refs {
		refs[i] = invalidID
	}
	var pp vaDecPictureParameterBufferVP9
	fillVP9PicParams(&pp, &h, &refs)
	if pp.FrameWidth != 66 || pp.FrameHeight != 50 || bitsAt(pp.PicFields, vp9PicFrameType, 1) != 0 ||
		bitsAt(pp.PicFields, vp9PicSubsamplingX, 2) != 3 || pp.Profile != 0 || pp.BitDepth != 8 ||
		pp.Log2TileColumns != 0 || pp.FrameHeaderLengthInBytes == 0 || pp.FirstPartitionSize == 0 {
		t.Fatalf("key frame params: %+v", pp)
	}
	if bitsAt(pp.PicFields, vp9PicLastRefFrame, 12) != 0 {
		t.Fatal("reference indices set on a key frame")
	}
}

// FuzzVP9Params runs hostile samples through everything that happens
// before a VP9 frame is submitted: superframe split, header parse,
// support check and buffer filling.
func FuzzVP9Params(f *testing.F) {
	clips, _ := filepath.Glob("../../media/codec/video/vp9/testdata/*.ivf")
	for _, clip := range clips {
		for i, s := range ivfFrames(f, clip) {
			if i < 3 {
				f.Add(s)
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p := vp9.NewHeaderParser(video.Options{MaxWidth: 4096, MaxHeight: 4096})
		frames, err := vp9.Frames(nil, data)
		if err != nil {
			return
		}
		refs := [8]uint32{1, 2, 3, 4, 5, 6, 7, 8}
		for _, fr := range frames {
			var h vp9.FrameHeader
			if p.Parse(fr, &h) != nil || vp9CheckSupported(&h, 4096, 4096) != nil {
				continue
			}
			var pp vaDecPictureParameterBufferVP9
			var sp vaSliceParameterBufferVP9
			fillVP9PicParams(&pp, &h, &refs)
			fillVP9SliceParams(&sp, &h, len(fr))
			if h.ShowExisting {
				continue
			}
			if int(pp.FrameHeaderLengthInBytes)+int(pp.FirstPartitionSize) >= len(fr) || pp.FrameWidth == 0 {
				t.Fatalf("inconsistent buffers accepted: %+v", h)
			}
		}
	})
}
