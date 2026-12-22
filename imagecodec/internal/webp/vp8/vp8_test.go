package vp8

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

// vp8Chunks extracts every "VP8 " payload from a WebP file, including those
// nested in ANMF chunks.
func vp8Chunks(b []byte) [][]byte {
	var out [][]byte
	var walk func(b []byte)
	walk = func(b []byte) {
		for len(b) >= 8 {
			id := string(b[:4])
			sz := int(binary.LittleEndian.Uint32(b[4:8]))
			if sz > len(b)-8 {
				return
			}
			p := b[8 : 8+sz]
			switch id {
			case "VP8 ":
				out = append(out, p)
			case "ANMF":
				if len(p) > 16 {
					walk(p[16:])
				}
			}
			b = b[8+sz+sz&1:]
		}
	}
	if len(b) > 12 {
		walk(b[12:])
	}
	return out
}

func corpus(t testing.TB) [][]byte {
	files, _ := filepath.Glob("../../../testdata/webp/*.webp")
	var out [][]byte
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		out = append(out, vp8Chunks(b)...)
	}
	if len(out) == 0 {
		t.Skip("no corpus")
	}
	return out
}

// TestCoverage checks that the test corpus exercises the decoder's
// features: both loop filters, sharpness, segmentation, multiple token
// partitions and every intra prediction mode.
func TestCoverage(t *testing.T) {
	var st stats
	filterTypes := map[int]int{}
	parts := map[int]int{}
	seg, sharp, lfDelta, skipProb := 0, 0, 0, 0
	l := common.DefaultLimits()
	for _, c := range corpus(t) {
		f, d, err := decode(c, l, &st)
		if err != nil || f == nil {
			t.Fatalf("decode: %v", err)
		}
		filterTypes[d.filterType]++
		parts[d.partMask+1]++
		if d.useSegment && d.updateMap {
			seg++
		}
		if d.sharpness > 0 {
			sharp++
		}
		if d.useLfDelta {
			lfDelta++
		}
		if d.useSkip {
			skipProb++
		}
	}
	t.Logf("filter types %v, partitions %v, segmented %d, sharpness %d, lfdelta %d, skip %d", filterTypes, parts, seg, sharp, lfDelta, skipProb)
	t.Logf("ymodes %v bmodes %v uvmodes %v i4 %d skips %d", st.ymodes[:4], st.bmodes, st.uvmodes[:4], st.i4, st.skips)
	for ft := 0; ft <= 2; ft++ {
		if filterTypes[ft] == 0 {
			t.Errorf("filter type %d not covered", ft)
		}
	}
	if len(parts) < 2 {
		t.Errorf("multiple partitions not covered: %v", parts)
	}
	if seg == 0 || sharp == 0 {
		t.Errorf("segmentation/sharpness not covered")
	}
	for m := 0; m < 4; m++ {
		if st.ymodes[m] == 0 || st.uvmodes[m] == 0 {
			t.Errorf("16x16/chroma mode %d not covered", m)
		}
	}
	for m := 0; m < numBModes; m++ {
		if st.bmodes[m] == 0 {
			t.Errorf("4x4 mode %d not covered", m)
		}
	}
}

func TestTruncatedPartitions(t *testing.T) {
	l := common.DefaultLimits()
	for _, c := range corpus(t) {
		for n := 0; n < len(c); n += len(c)/23 + 1 {
			f, err := Decode(c[:n], l)
			if err == nil && n < len(c) {
				// Allowed only if the encoder padded the stream.
				continue
			}
			if f != nil && f.Rows <= 0 {
				t.Errorf("partial frame without rows")
			}
		}
	}
}

func TestBoolDecoderEOF(t *testing.T) {
	var b boolDec
	b.init([]byte{0xff})
	for i := 0; i < 1000; i++ {
		b.getBit(uint8(i))
	}
	if !b.eof {
		t.Error("eof not flagged")
	}
	b.init(nil)
	b.getValue(16)
	if !b.eof {
		t.Error("eof not flagged on empty input")
	}
}

// TestDump prints header parameters of the files in $VP8_DUMP (dev aid).
func TestDump(t *testing.T) {
	for _, p := range filepath.SplitList(os.Getenv("VP8_DUMP")) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range vp8Chunks(b) {
			_, d, err := decode(c, common.DefaultLimits(), nil)
			if d == nil {
				t.Fatalf("%s: %v", p, err)
			}
			t.Logf("%s: filter %d sharp %d parts %d seg %v/%v skip %v err %v", p, d.filterType, d.sharpness, d.partMask+1, d.useSegment, d.updateMap, d.useSkip, err)
		}
	}
}

func FuzzVP8(f *testing.F) {
	for _, c := range corpus(f) {
		if len(c) <= 8<<10 {
			f.Add(c)
		}
	}
	l := common.Limits{MaxPixels: 1 << 22, MaxWidth: 4096, MaxHeight: 4096}.Normalize()
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			fr, err := Decode(data, l)
			if fr == nil {
				if err == nil {
					t.Fatal("nil frame without error")
				}
				return
			}
			if fr.Rows <= 0 || fr.Rows > fr.Height {
				t.Fatalf("rows %d of %d", fr.Rows, fr.Height)
			}
			fr.ToImage(nil, true)
			fr.ToImage(make([]byte, fr.Width*fr.Height), false)
		}, data)
	})
}
