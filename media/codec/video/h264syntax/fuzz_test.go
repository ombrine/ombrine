package h264syntax

import (
	"os"
	"path/filepath"
	"testing"
)

func fuzzSeedNALs() [][]byte {
	var nals [][]byte
	b := buildSynthetic()
	for {
		nal, rest, ok := NextAnnexB(b)
		if !ok {
			break
		}
		nals = append(nals, nal)
		b = rest
	}
	return nals
}

// fuzzLimits keeps fuzzing iterations cheap.
var fuzzLimits = Limits{MaxNALSize: 1 << 16, MaxFrameMBs: 8192, MaxDimensionMBs: 256}

// FuzzParseNAL pushes one NAL unit into a Session that already holds a
// valid SPS and PPS and has decoded a few pictures (fields, B frames,
// long-term references), then a follow-up picture.
func FuzzParseNAL(f *testing.F) {
	for _, n := range fuzzSeedNALs() {
		f.Add(n)
	}
	f.Fuzz(func(t *testing.T, nal []byte) {
		s := NewSession(fuzzLimits)
		next := 0
		s.AllocID = func(*Picture) int { next++; return next }
		seeds := fuzzSeedNALs()
		for _, n := range seeds[:8] {
			s.Push(n)
		}
		s.Push(nal)
		s.Push(seeds[len(seeds)-1])
		s.Flush()
		// Direct parsers on the same input.
		sps, _ := ParseSPS(nal, fuzzLimits)
		if sps != nil {
			ParsePPS(nal, sps, fuzzLimits)
			if _, err := WriteSPS(sps); err != nil {
				t.Fatalf("parsed SPS cannot be written: %v", err)
			}
		}
		if p := s.PPSByID(0); p != nil {
			var h SliceHeader
			ParseSliceHeader(&h, nal, p, p.SPS)
		}
	})
}

// FuzzSession splits an arbitrary byte stream into NAL units and drives
// a Session with it, checking event invariants.
func FuzzSession(f *testing.F) {
	f.Add(buildSynthetic())
	if dir := os.Getenv("BROWSERGO_JVT_DIR"); dir != "" {
		// Optional: seed with the start of local conformance streams.
		matches, _ := filepath.Glob(filepath.Join(dir, "*", "*.264"))
		for _, m := range matches {
			if b, err := os.ReadFile(m); err == nil {
				if len(b) > 1<<14 {
					b = b[:1<<14]
				}
				f.Add(b)
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		s := NewSession(fuzzLimits)
		next := 0
		s.AllocID = func(*Picture) int { next++; return next }
		live := map[int]bool{}
		check := func(evs []Event) {
			if len(evs) > 200 {
				t.Fatalf("%d events for one call", len(evs))
			}
			for _, e := range evs {
				switch e.Kind {
				case EventPictureStart:
					if !e.Pic.SecondField {
						if live[e.Pic.ID] {
							t.Fatalf("ID %d reused while live", e.Pic.ID)
						}
						live[e.Pic.ID] = true
					}
				case EventRelease:
					if !live[e.ID] {
						t.Fatalf("release of unknown ID %d", e.ID)
					}
					delete(live, e.ID)
				case EventSlice:
					for _, r := range append(append([]RefPic{}, e.RefList0...), e.RefList1...) {
						if r.ID >= 0 && !live[r.ID] {
							t.Fatalf("reference to released ID %d", r.ID)
						}
					}
				}
			}
			if len(s.dpb) > MaxDPBFrames+1 {
				t.Fatalf("DPB holds %d frames", len(s.dpb))
			}
		}
		b := data
		for {
			nal, rest, ok := NextAnnexB(b)
			if !ok {
				break
			}
			b = rest
			evs, _ := s.Push(nal)
			check(evs)
		}
		evs, _ := s.Flush()
		check(evs)
		if len(live) != 0 {
			t.Fatalf("IDs never released after Flush: %v", live)
		}
	})
}

// FuzzAVCC exercises the avcC and length-prefixed parsers.
func FuzzAVCC(f *testing.F) {
	sps, _ := WriteSPS(baseSPS())
	pps, _ := WritePPS(basePPS(), baseSPS())
	rec := []byte{1, 100, 0, 40, 0xFF, 0xE1, 0, byte(len(sps))}
	rec = append(rec, sps...)
	rec = append(rec, 1, 0, byte(len(pps)))
	rec = append(rec, pps...)
	f.Add(rec, uint8(4))
	f.Add([]byte{0, 0, 0, 2, 0x65, 0x88, 0, 0, 0, 1, 0x41}, uint8(4))
	f.Add([]byte{2, 0x65, 0x88, 1, 0x41}, uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, ls uint8) {
		if c, err := ParseAVCConfig(data, fuzzLimits); err == nil {
			for _, s := range c.SPS {
				ParseSPS(s, fuzzLimits)
			}
			c.AnnexBParamSets(nil)
		}
		n := int(ls % 5)
		if _, err := SplitAVCC(nil, data, n, fuzzLimits); err == nil {
			ab, err := AVCCToAnnexB(nil, data, n, fuzzLimits)
			if err != nil {
				t.Fatal(err)
			}
			SplitAnnexB(nil, ab, fuzzLimits)
		}
		SplitAnnexB(nil, data, fuzzLimits)
		Unescape(nil, data)
	})
}
