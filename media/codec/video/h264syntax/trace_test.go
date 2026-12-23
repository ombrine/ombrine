package h264syntax

import (
	"fmt"
	"os"
	"strconv"
	"testing"
)

// TestTrace prints the Session's view of an Annex B file, for debugging:
// BROWSERGO_H264_TRACE=file.264 [BROWSERGO_H264_TRACE_FROM=n] go test -run Trace -v
func TestTrace(t *testing.T) {
	path := os.Getenv("BROWSERGO_H264_TRACE")
	if path == "" {
		t.Skip("BROWSERGO_H264_TRACE not set")
	}
	from, _ := strconv.Atoi(os.Getenv("BROWSERGO_H264_TRACE_FROM"))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSession(Limits{})
	next := 0
	s.AllocID = func(*Picture) int { next++; return next - 1 }
	npic := -1
	show := func(evs []Event) {
		for _, e := range evs {
			if e.Kind == EventPictureStart {
				npic++
			}
			if npic < from {
				continue
			}
			switch e.Kind {
			case EventPictureStart:
				p := e.Pic
				h := p.Header
				t.Logf("PIC %d id=%d fn=%d field=%v bot=%v 2nd=%v idr=%v ref=%d poc=%d/%d lt=%v mmco5=%v mmco=%v",
					npic, p.ID, p.FrameNum, p.Field, p.Bottom, p.SecondField, p.IDR, p.RefIdc, p.TopPOC, p.BottomPOC,
					p.LongTermRef, p.MMCO5, h.MMCO[:h.NumMMCO])
				t.Logf("   refframes %s", fmtRefs(p.RefFrames))
			case EventSlice:
				h := e.Header
				t.Logf("   slice type=%d first=%d n=%d/%d mods=%v/%v", h.SliceTypeRaw, h.FirstMbInSlice,
					h.NumRefIdxL0Active, h.NumRefIdxL1Active, h.RefPicListMod[0][:h.NumRefPicListMod[0]], h.RefPicListMod[1][:h.NumRefPicListMod[1]])
				t.Logf("   L0 %s", fmtRefs(e.RefList0))
				if len(e.RefList1) > 0 {
					t.Logf("   L1 %s", fmtRefs(e.RefList1))
				}
			case EventOutput, EventRelease:
				t.Logf("   %s %d poc=%d", e.Kind, e.ID, e.POC)
			case EventNewSequence:
				t.Logf("NEWSEQ dpb=%d reorder=%d", e.DPBSize, e.NumReorder)
			}
		}
	}
	b := data
	for {
		nal, rest, ok := NextAnnexB(b)
		if !ok {
			break
		}
		b = rest
		evs, err := s.Push(nal)
		show(evs)
		if err != nil {
			t.Logf("ERROR %v", err)
		}
	}
	evs, _ := s.Flush()
	show(evs)
	_ = fmt.Sprint
}
