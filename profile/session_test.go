package profile

import (
	"fmt"
	"testing"
)

// Each tab's back/forward entries survive a save/load, bounded and
// filtered like the tabs' own URLs.
func TestSessionTabHistory(t *testing.T) {
	p, err := Open(Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var long []SessionEntry
	for i := 0; i < 100; i++ {
		long = append(long, SessionEntry{URL: fmt.Sprintf("https://l.example/%d", i)})
	}
	err = p.SaveSession(Session{Tabs: []SessionTab{
		{URL: "https://b.example/", Index: 2, History: []SessionEntry{
			{URL: "https://a.example/", Title: "A"},
			{URL: "javascript:alert(1)"},
			{URL: "https://b.example/", Title: "B"},
			{URL: "https://c.example/", Title: "C"},
		}},
		// current entry does not match the tab: history dropped
		{URL: "https://x.example/", Index: 0, History: []SessionEntry{{URL: "https://y.example/"}, {URL: "https://z.example/"}}},
		{URL: "https://l.example/90", Index: 90, History: long},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s := p.LoadSession()
	if len(s.Tabs) != 3 {
		t.Fatalf("tabs: %+v", s.Tabs)
	}
	h := s.Tabs[0]
	if len(h.History) != 3 || h.Index != 1 || h.History[0].Title != "A" || h.History[2].URL != "https://c.example/" {
		t.Errorf("tab 0 history: %+v index %d", h.History, h.Index)
	}
	if len(s.Tabs[1].History) != 0 {
		t.Errorf("mismatched history kept: %+v", s.Tabs[1].History)
	}
	l := s.Tabs[2]
	if len(l.History) != MaxSessionHistory || l.History[l.Index].URL != "https://l.example/90" {
		t.Errorf("long history: %d entries, current %+v", len(l.History), l.History[l.Index])
	}
}
