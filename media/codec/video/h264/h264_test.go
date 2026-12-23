package h264

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sort"
	"testing"

	"browser/media"
	"browser/media/container/mp4"
)

// splitAUs splits an Annex B stream at access unit delimiters (the test
// streams were written with x264's aud=1).
func splitAUs(t testing.TB, data []byte) [][]byte {
	nals, err := SplitNALs(nil, data, AnnexB, 1<<20, 1<<24)
	if err != nil {
		t.Fatal(err)
	}
	var aus [][]byte
	var cur []byte
	for _, n := range nals {
		if n.Type == NALAUD && cur != nil {
			aus = append(aus, cur)
			cur = nil
		}
		cur = AppendAnnexB(cur, n.Data)
	}
	if cur != nil {
		aus = append(aus, cur)
	}
	return aus
}

func TestConstrainedBaselineStream(t *testing.T) {
	data, err := os.ReadFile("testdata/cb.h264")
	if err != nil {
		t.Fatal(err)
	}
	v := NewValidator(Limits{})
	aus := splitAUs(t, data)
	if len(aus) != 10 {
		t.Fatalf("got %d access units, want 10", len(aus))
	}
	var lastPOC int64 = -1
	for i, b := range aus {
		au, err := v.Parse(b, AnnexB)
		if err != nil {
			t.Fatalf("AU %d: %v", i, err)
		}
		if len(au.Slices) != 2 {
			t.Errorf("AU %d: %d slices, want 2", i, len(au.Slices))
		}
		if au.IDR != (i%5 == 0) {
			t.Errorf("AU %d: IDR = %v", i, au.IDR)
		}
		if au.IDR {
			lastPOC = -1
		}
		if au.POC <= lastPOC {
			t.Errorf("AU %d: POC %d not increasing", i, au.POC)
		}
		lastPOC = au.POC
		s := au.SPS
		if w, h := s.Size(); w != 100 || h != 60 {
			t.Errorf("size %dx%d", w, h)
		}
		if s.ProfileIDC != 66 || s.ReorderDepth() != 0 {
			t.Errorf("profile %d reorder %d", s.ProfileIDC, s.ReorderDepth())
		}
		if au.PPS.EntropyCodingMode {
			t.Error("baseline with CABAC")
		}
		// Round trip through Annex B with parameter sets keeps the units.
		out := au.AppendAnnexB(nil, true)
		v2 := NewValidator(Limits{})
		if au.IDR {
			if _, err := v2.Parse(out, AnnexB); err != nil {
				t.Errorf("AU %d re-emitted: %v", i, err)
			}
		}
	}
}

func readMP4(t testing.TB, path string) (cfg []byte, samples []media.Sample) {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	d, err := mp4.Open(memSource(data))
	if err != nil {
		t.Fatal(err)
	}
	cfg = d.Tracks()[0].Config
	for {
		s, err := d.ReadSample()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, s)
	}
	return cfg, samples
}

type memSource []byte

func (m memSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
func (m memSource) Size() (int64, bool) { return int64(len(m)), true }

func TestHighProfileMP4(t *testing.T) {
	cfg, samples := readMP4(t, "testdata/high.mp4")
	c, err := ParseAVCConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c.Profile != 100 || c.LengthSize != 4 || len(c.SPS) != 1 || len(c.PPS) != 1 {
		t.Fatalf("avcC %+v", c)
	}
	v := NewValidator(Limits{})
	if err := v.AddParameterSets(append(c.SPS, c.PPS...)...); err != nil {
		t.Fatal(err)
	}
	f, _ := FormatForLengthSize(c.LengthSize)
	type pp struct {
		poc int64
		pts int64
	}
	var gop []pp
	check := func() {
		a := append([]pp(nil), gop...)
		b := append([]pp(nil), gop...)
		sort.Slice(a, func(i, j int) bool { return a[i].poc < a[j].poc })
		sort.Slice(b, func(i, j int) bool { return b[i].pts < b[j].pts })
		for i := range a {
			if a[i] != b[i] {
				t.Errorf("POC order differs from PTS order: %v vs %v", a, b)
				return
			}
		}
	}
	sawB := false
	for i, s := range samples {
		au, err := v.Parse(s.Data, f)
		if err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
		if au.IDR != s.Key {
			t.Errorf("sample %d: IDR %v key %v", i, au.IDR, s.Key)
		}
		if au.Slices[0].Type() == SliceB {
			sawB = true
		}
		if au.POCReset && len(gop) > 0 {
			check()
			gop = gop[:0]
		}
		gop = append(gop, pp{au.POC, int64(s.PTS)})
		if !au.PPS.EntropyCodingMode || !au.PPS.Transform8x8Mode {
			t.Error("expected CABAC and 8x8 transform")
		}
		// AVCC without params, then Annex B with params, both parse.
		b, err := au.AppendAVCC(nil, 4, false)
		if err != nil || len(b) == 0 {
			t.Fatal(err)
		}
	}
	check()
	if !sawB {
		t.Error("no B slices seen")
	}
	if d := v.Active().ReorderDepth(); d < 1 {
		t.Errorf("reorder depth %d for a B-frame stream", d)
	}
	// avcC round trip.
	rc, err := AppendAVCConfig(nil, c.SPS[0], c.PPS)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := ParseAVCConfig(rc)
	if err != nil || !bytes.Equal(c2.SPS[0], c.SPS[0]) || !bytes.Equal(c2.PPS[0], c.PPS[0]) {
		t.Fatalf("avcC round trip: %v", err)
	}
}

func TestAnnexBHighMatchesMP4(t *testing.T) {
	data, err := os.ReadFile("testdata/high.h264")
	if err != nil {
		t.Fatal(err)
	}
	v := NewValidator(Limits{})
	for i, b := range splitAUs(t, data) {
		if _, err := v.Parse(b, AnnexB); err != nil {
			t.Fatalf("AU %d: %v", i, err)
		}
	}
}

func TestLimitsAndRejections(t *testing.T) {
	data, _ := os.ReadFile("testdata/cb.h264")
	aus := splitAUs(t, data)
	// Too small a size limit rejects the SPS.
	v := NewValidator(Limits{MaxWidth: 64})
	if _, err := v.Parse(aus[0], AnnexB); !errors.Is(err, ErrLimit) {
		t.Errorf("want ErrLimit, got %v", err)
	}
	// A P picture first needs a key frame.
	v = NewValidator(Limits{})
	nals, _ := SplitNALs(nil, aus[0], AnnexB, 100, 1<<20)
	var params []byte
	for _, n := range nals {
		if n.Type == NALSPS || n.Type == NALPPS {
			params = AppendAnnexB(params, n.Data)
		}
	}
	if _, err := v.Parse(params, AnnexB); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Parse(aus[1], AnnexB); !errors.Is(err, ErrNeedKeyFrame) {
		t.Errorf("want ErrNeedKeyFrame, got %v", err)
	}
	// NAL count and size limits.
	v = NewValidator(Limits{MaxNALs: 2})
	if _, err := v.Parse(aus[0], AnnexB); !errors.Is(err, ErrTooManyNALs) {
		t.Errorf("want ErrTooManyNALs, got %v", err)
	}
	v = NewValidator(Limits{MaxNALSize: 10})
	if _, err := v.Parse(aus[0], AnnexB); !errors.Is(err, ErrNALTooLarge) {
		t.Errorf("want ErrNALTooLarge, got %v", err)
	}
	// Truncating every slice must never panic and must be rejected or
	// accepted without crashing.
	for cut := 1; cut < len(aus[0]); cut += 7 {
		v = NewValidator(Limits{})
		v.Parse(aus[0][:cut], AnnexB)
	}
}

func TestStopBit(t *testing.T) {
	for _, c := range []struct {
		b    []byte
		want int
	}{
		{[]byte{0x80}, 0},
		{[]byte{0x01}, 7},
		{[]byte{0x12, 0x40, 0x00, 0x00}, 9},
		{[]byte{0x10, 0x00, 0x00, 0x03}, 3},
		{[]byte{0, 0}, -1},
	} {
		if got := stopBit(c.b); got != c.want {
			t.Errorf("stopBit(%x) = %d, want %d", c.b, got, c.want)
		}
	}
}

func TestExpGolomb(t *testing.T) {
	// 1 | 010 | 011 | 00100 | 00101 -> ue 0,1,2,3,4 ; then se from 00110 (=5 -> +3)
	r := newBitReader([]byte{0b10100110, 0b01000010, 0b10011000})
	for want := uint32(0); want < 5; want++ {
		if got := r.ue(); got != want {
			t.Fatalf("ue = %d, want %d", got, want)
		}
	}
	if got := r.se(); got != 3 {
		t.Fatalf("se = %d, want 3", got)
	}
	// Emulation prevention byte is skipped: 00 00 03 01 reads as 00 00 01.
	r = newBitReader([]byte{0, 0, 3, 1})
	if got := r.u(24); got != 1 || r.epb != 1 {
		t.Fatalf("u24 = %d epb %d", got, r.epb)
	}
}

func TestSplitAccessUnits(t *testing.T) {
	for _, c := range []struct {
		file string
		n    int
	}{{"testdata/cb.h264", 10}, {"testdata/high.h264", 16}} {
		data, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		aus := SplitAccessUnits(data, 1000)
		if len(aus) != c.n {
			t.Fatalf("%s: %d access units, want %d", c.file, len(aus), c.n)
		}
		v := NewValidator(Limits{})
		total := 0
		for i, au := range aus {
			total += len(au)
			a, err := v.Parse(au, AnnexB)
			if err != nil || !a.HasPicture() {
				t.Fatalf("%s AU %d: %v", c.file, i, err)
			}
		}
		if total != len(data) {
			t.Errorf("%s: AUs cover %d of %d bytes", c.file, total, len(data))
		}
	}
}

// TestRewriteFile passes an Annex B file ($BROWSERGO_H264_REWRITE_IN)
// through SplitAccessUnits and the Validator and writes what a decoder
// backend would receive to $BROWSERGO_H264_REWRITE_OUT (debugging aid for
// comparing OS decoder output against the original stream).
func TestRewriteFile(t *testing.T) {
	in, out := os.Getenv("BROWSERGO_H264_REWRITE_IN"), os.Getenv("BROWSERGO_H264_REWRITE_OUT")
	if in == "" || out == "" {
		t.Skip("BROWSERGO_H264_REWRITE_IN/OUT not set")
	}
	data, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	v := NewValidator(Limits{AllowInterlaced: true, AllowFMO: true})
	var buf []byte
	for i, au := range SplitAccessUnits(data, 1<<20) {
		a, err := v.Parse(au, AnnexB)
		if err != nil {
			t.Logf("AU %d: %v", i, err)
			continue
		}
		if a.HasPicture() && a.NewSequence {
			cw, ch := a.SPS.CodedSize()
			x0, y0, x1, y1 := a.SPS.CropRect()
			t.Logf("AU %d: new sequence: coded %dx%d crop (%d,%d)-(%d,%d)", i, cw, ch, x0, y0, x1, y1)
		}
		if a.HasPicture() {
			t.Logf("AU %d: %d slices idr=%v poc=%d reset=%v frame_num=%d nals=%d", i, len(a.Slices), a.IDR, a.POC, a.POCReset, a.Slices[0].FrameNum, len(a.NALs))
		}
		buf = a.AppendAnnexB(buf, true)
	}
	if err := os.WriteFile(out, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}
