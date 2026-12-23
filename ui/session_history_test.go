package ui

import (
	"testing"

	"browser/profile"
)

// Session restore keeps each tab's back/forward list, records no new
// history visits, and so does not bring back entries the user deleted
// (dogfood report: Back/Forward disabled in every restored tab, each
// restored tab re-added as a visit, Shift+Delete undone).
func TestSessionRestoreBackForward(t *testing.T) {
	srv := titleServer(t)
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	prof.Prefs().Update(func(p *profile.Prefs) { p.StartupMode = profile.StartupRestore })
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/b") })
	h.waitTitle("T/b")
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/c") })
	h.waitTitle("T/c")
	h.call(func() { h.b.cur().page.Back() })
	h.waitTitle("T/b")
	waitUntil(t, "session history cached", func() bool {
		ok := false
		h.call(func() { t := h.b.cur(); ok = len(t.x.sess) == 3 && t.x.sessIdx == 1 })
		return ok
	})
	h.quit()
	prof.Close()

	prof2, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof2.Close()
	s := prof2.LoadSession()
	if len(s.Tabs) != 1 || len(s.Tabs[0].History) != 3 || s.Tabs[0].Index != 1 || s.Tabs[0].History[0].URL != srv.URL+"/a" {
		t.Fatalf("saved session = %+v", s)
	}
	// the user removes /c from the history (Shift+Delete in the omnibox)
	prof2.History().Delete(srv.URL + "/c")
	visits := prof2.History().Len()

	h2 := startUIWith(t, Config{Profile: prof2})
	h2.waitTitle("T/b")
	waitUntil(t, "back and forward enabled", func() bool {
		var bk, fw bool
		h2.call(func() { t := h2.b.cur(); bk, fw = t.back, t.fwd })
		return bk && fw
	})
	h2.call(func() { h2.b.cur().page.Forward() })
	h2.waitTitle("T/c")
	h2.call(func() { h2.b.cur().page.Back() })
	h2.waitTitle("T/b")
	h2.call(func() { h2.b.cur().page.Back() })
	h2.waitTitle("T/a")
	if n := prof2.History().Len(); n != visits {
		t.Errorf("restore added %d history visits", n-visits)
	}
	if v, _, _ := prof2.History().URLInfo(srv.URL + "/c"); v != 0 {
		t.Errorf("deleted entry came back with %d visits", v)
	}
	h2.quit()
}

// A reopened tab (Ctrl+Shift+T) comes back with its back/forward list and
// adds no history visits (a discarded tab uses the same path,
// restoreSavedHistory).
func TestReopenedTabBackForward(t *testing.T) {
	srv := titleServer(t)
	prof := profile.OpenInMemory()
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/b") })
	h.waitTitle("T/b")
	waitUntil(t, "session history cached", func() bool {
		ok := false
		h.call(func() { ok = len(h.b.cur().x.sess) == 2 })
		return ok
	})
	h.call(func() { h.b.newTab(srv.URL + "/c") })
	h.waitTitle("T/c")
	visits := prof.History().Len()
	h.call(func() { h.b.closeTab(0) })
	h.call(func() { h.b.reopenClosedTab() })
	h.waitTitle("T/b")
	waitUntil(t, "back enabled", func() bool {
		bk := false
		h.call(func() { bk = h.b.cur().back })
		return bk
	})
	h.call(func() { h.b.cur().page.Back() })
	h.waitTitle("T/a")
	if n := prof.History().Len(); n != visits {
		t.Errorf("reopening added %d visits", n-visits)
	}
}
