package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"browser/engine"
	"browser/profile"
)

// The site information popup's "Autoplay" row shows the setting in force
// and opens the autoplay popup; a choice saves the site's exception and
// reloads the page, "Use the default" forgets it, and the link opens
// about:settings at the Autoplay section.
func TestSiteInfoAutoplay(t *testing.T) {
	var loads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		loads.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>AP app</title><body>ap</body>`))
	}))
	defer srv.Close()
	win := newFancy(900, 700, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "page loaded", func() bool { return strings.HasPrefix(win.Title(), "AP app") })
	find := func(items []popItem, id string) (popItem, bool) {
		for _, it := range items {
			if it.id == id {
				return it, true
			}
		}
		return popItem{}, false
	}
	onUI(t, b, func() {
		b.openPopup(popupSiteInfo, false)
		it, ok := find(b.popupItems(), "autoplay")
		if !ok {
			t.Fatal("no Autoplay row in the site information popup")
		}
		if it.hint != "Default: Block audio and video" {
			t.Errorf("row hint %q", it.hint)
		}
		it.act()
		if b.pop.kind != popupAutoplay {
			t.Fatalf("popup %d, want the autoplay popup", b.pop.kind)
		}
		items := b.popupItems()
		if d, ok := find(items, "ap-default"); !ok || !d.on || d.label != "Use the default (Block audio and video)" {
			t.Errorf("default row: %+v", d)
		}
		for _, m := range engine.AutoplayModes {
			if _, ok := find(items, "ap-"+string(m)); !ok {
				t.Errorf("no %s row", m)
			}
		}
		a, _ := find(items, "ap-allow")
		a.act()
		if a2, _ := find(b.popupItems(), "ap-allow"); !a2.on {
			t.Error("Allow not checked after choosing it")
		}
	})
	if got := engine.AutoplaySiteMode(prof.Prefs(), "127.0.0.1"); got != engine.AutoplayAllow {
		t.Fatalf("stored exception %q", got)
	}
	waitUntil(t, "reload after the change", func() bool { return loads.Load() >= 2 })
	onUI(t, b, func() {
		b.openPopup(popupSiteInfo, false)
		if it, _ := find(b.popupItems(), "autoplay"); it.hint != "Allow audio and video" {
			t.Errorf("row hint after the change %q", it.hint)
		}
		b.openAutoplayPopup()
		d, _ := find(b.popupItems(), "ap-default")
		d.act()
	})
	if got := engine.AutoplaySiteMode(prof.Prefs(), "127.0.0.1"); got != engine.AutoplayUnset {
		t.Errorf("exception kept after Use the default: %q", got)
	}
	waitUntil(t, "reload after the reset", func() bool { return loads.Load() >= 3 })
	onUI(t, b, func() {
		b.openAutoplayPopup()
		l, ok := find(b.popupItems(), "ap-settings")
		if !ok {
			t.Fatal("no settings link")
		}
		l.act()
	})
	waitUntil(t, "settings at Autoplay", func() bool {
		var u string
		onUI(t, b, func() { u = b.cur().url })
		return strings.HasPrefix(u, "about:settings") && strings.Contains(u, "autoplay")
	})
}
