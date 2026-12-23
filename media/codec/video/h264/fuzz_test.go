package h264

import (
	"os"
	"testing"
)

func addSeeds(f *testing.F) {
	for _, p := range []string{"testdata/cb.h264", "testdata/high.h264"} {
		data, err := os.ReadFile(p)
		if err != nil {
			f.Fatal(err)
		}
		for i, au := range splitAUs(f, data) {
			if i < 4 {
				f.Add(au)
			}
		}
		f.Add(data)
	}
}

// FuzzH264Validate drives the validator over arbitrary Annex B input,
// including multi-AU state (parameter sets then pictures).
func FuzzH264Validate(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		v := NewValidator(Limits{MaxWidth: 4096, MaxHeight: 4096, MaxPixels: 4096 * 2304})
		// Feed the input as one AU, then once more split in halves to
		// exercise state carried between calls.
		if au, err := v.Parse(data, AnnexB); err == nil {
			out := au.AppendAnnexB(nil, true)
			if _, err := au.AppendAVCC(nil, 4, true); err != nil {
				t.Fatal(err)
			}
			_ = out
			if au.SPS != nil {
				au.SPS.Size()
				au.SPS.ReorderDepth()
				au.SPS.MaxDpbFrames()
			}
		}
		for _, au := range SplitAccessUnits(data, 64) {
			v.Parse(au, AnnexB)
		}
		h := len(data) / 2
		v.Parse(data[:h], AnnexB)
		v.Parse(data[h:], AVCC4)
		v.Parse(data[h:], AVCC2)
	})
}

// FuzzH264SPSPPS parses parameter sets directly (the first byte of the
// input picks SPS or PPS framing).
func FuzzH264SPSPPS(f *testing.F) {
	f.Add([]byte{0x67, 0x42, 0xc0, 0x1e, 0xd9, 0x00, 0xa0, 0x47, 0xfe, 0xc8})
	f.Add([]byte{0x68, 0xce, 0x38, 0x80})
	addSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		var spss [32]*SPS
		get := func(id int) *SPS { return spss[id] }
		nals, _ := SplitNALs(nil, data, AnnexB, 64, 1<<20)
		if len(nals) == 0 && len(data) > 0 {
			nals = []NAL{{Type: data[0] & 31, Data: data}}
		}
		for _, n := range nals {
			switch n.Type {
			case NALSPS:
				if s, err := ParseSPS(n.Data, Limits{}); err == nil {
					spss[s.ID] = s
					s.Size()
					s.CropRect()
				}
			case NALPPS:
				ParsePPS(n.Data, get)
			}
		}
		ParseAVCConfig(data)
	})
}

// FuzzH264SliceHeader parses slice headers against the parameter sets of
// the test streams, so the fuzzer reaches deep header syntax quickly.
func FuzzH264SliceHeader(f *testing.F) {
	data, err := os.ReadFile("testdata/high.h264")
	if err != nil {
		f.Fatal(err)
	}
	nals, _ := SplitNALs(nil, data, AnnexB, 1<<16, 1<<24)
	v := NewValidator(Limits{})
	for _, n := range nals {
		switch n.Type {
		case NALSPS, NALPPS:
			if err := v.AddParameterSets(n.Data); err != nil {
				f.Fatal(err)
			}
		case NALSlice, NALSliceIDR:
			f.Add(n.Data)
		}
	}
	f.Fuzz(func(t *testing.T, nal []byte) {
		ParseSliceHeader(nal, v.PPSByID, v.SPSByID)
	})
}
