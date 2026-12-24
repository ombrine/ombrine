package h264syntax

import "testing"

// Regression tests for fuzzer findings.

// A frame_num gap whose sliding window evicts the last real reference
// must not release the ID the non-existing frames borrow from it.
func TestGapKeepsBorrowedID(t *testing.T) {
	data := []byte("\x00\x00\x01'000\xe9ZЀ0000000\a110\x00\x00\x01(\xce80000000\x00\x00\x01A707\x00\x00\x01A\xe900")
	s := NewSession(fuzzLimits)
	next := 0
	s.AllocID = func(*Picture) int { next++; return next }
	released := map[int]bool{}
	b := data
	for {
		nal, rest, ok := NextAnnexB(b)
		if !ok {
			break
		}
		b = rest
		evs, _ := s.Push(nal)
		for _, e := range evs {
			if e.Kind == EventRelease {
				released[e.ID] = true
			}
			if e.Kind == EventSlice {
				for _, r := range e.RefList0 {
					if r.ID >= 0 && released[r.ID] {
						t.Fatalf("slice references released ID %d", r.ID)
					}
				}
			}
		}
	}
}

// A VUI truncated inside an Exp-Golomb code must not keep the partial
// value (it made cpb_cnt 2^31 and the writer loop for ever).
func TestTruncatedUEInVUI(t *testing.T) {
	nal := []byte("'0007\xba\x7f0\xac00000001\x00\x00\x00\x01\x00\x87\x13")
	s, err := ParseSPS(nal, fuzzLimits)
	if err != nil {
		t.Fatal(err)
	}
	if s.VUI.NALHRD.CpbCnt > 32 {
		t.Fatalf("cpb_cnt %d", s.VUI.NALHRD.CpbCnt)
	}
}
