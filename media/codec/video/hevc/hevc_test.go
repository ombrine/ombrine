package hevc

import (
	"io"
	"os"
	"testing"

	"browser/media/codec/video/h264"
	"browser/media/container/mp4"
)

// testdata/hevc8.hevc and hevc8.mp4: 96x64 Main, 8 frames, keyint 4
// (ffmpeg testsrc + libx265).

func TestAnnexBStream(t *testing.T) {
	data, err := os.ReadFile("testdata/hevc8.hevc")
	if err != nil {
		t.Fatal(err)
	}
	nals, err := h264.SplitNALs(nil, data, h264.AnnexB, 1000, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var sps *SPS
	ppsN, slices, irap := 0, 0, 0
	for _, n := range nals {
		switch tp := NALType(n.Data); {
		case tp == NALVPS:
			if _, err := ParseVPSID(n.Data); err != nil {
				t.Fatal(err)
			}
		case tp == NALSPS:
			if sps, err = ParseSPS(n.Data, 4096, 4096, 1<<24); err != nil {
				t.Fatal(err)
			}
		case tp == NALPPS:
			if id, sid, err := ParsePPSIDs(n.Data); err != nil || id != 0 || sid != 0 {
				t.Fatalf("PPS ids %d %d: %v", id, sid, err)
			}
			ppsN++
		case IsVCL(tp):
			s, err := ParseSliceStart(n.Data)
			if err != nil {
				t.Fatal(err)
			}
			if s.FirstSliceSegmentInPic {
				slices++
			}
			if IsIRAP(tp) {
				irap++
			}
		}
	}
	if sps == nil || ppsN == 0 {
		t.Fatal("no SPS/PPS")
	}
	if w, h := sps.Size(); w != 96 || h != 64 || sps.ProfileIDC != 1 || sps.BitDepthLuma != 8 || sps.ChromaFormatIDC != 1 {
		t.Fatalf("SPS %dx%d profile %d depth %d chroma %d", w, h, sps.ProfileIDC, sps.BitDepthLuma, sps.ChromaFormatIDC)
	}
	if slices != 8 || irap < 2 {
		t.Fatalf("%d pictures, %d IRAP", slices, irap)
	}
	if _, err := ParseSPS(nals[1].Data, 64, 64, 1<<20); err == nil && NALType(nals[1].Data) == NALSPS {
		t.Error("96x64 accepted with a 64-pixel width limit")
	}
}

func TestHVCC(t *testing.T) {
	data, err := os.ReadFile("testdata/hevc8.mp4")
	if err != nil {
		t.Fatal(err)
	}
	dm, err := mp4.Open(mem(data))
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseConfig(dm.Tracks()[0].Config)
	if err != nil {
		t.Fatal(err)
	}
	if c.LengthSize != 4 {
		t.Fatalf("length size %d", c.LengthSize)
	}
}

type mem []byte

func (m mem) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
func (m mem) Size() (int64, bool) { return int64(len(m)), true }

func FuzzHEVCParse(f *testing.F) {
	if b, err := os.ReadFile("testdata/hevc8.hevc"); err == nil {
		f.Add(b)
	}
	if b, err := os.ReadFile("testdata/hevc8.mp4"); err == nil {
		f.Add(b[:min(len(b), 2048)])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		ParseConfig(data)
		nals, _ := h264.SplitNALs(nil, data, h264.AnnexB, 256, 1<<20)
		for _, n := range nals {
			if len(n.Data) < 2 {
				continue
			}
			ParseSPS(n.Data, 8192, 8192, 1<<25)
			ParsePPSIDs(n.Data)
			ParseVPSID(n.Data)
			ParseSliceStart(n.Data)
		}
	})
}
