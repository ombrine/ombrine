package ui

import (
	"image/color"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// Ctrl+T opens the themed new tab page with most-visited tiles; the
// address bar stays empty and keeps the keyboard focus (dogfood report:
// the new tab was a blank white page, also in the dark theme).
func TestNewTabPageUI(t *testing.T) {
	srv := browsePagesServer(t)
	prof := profile.OpenInMemory()
	now := time.Now()
	for i := 0; i < 3; i++ {
		prof.History().Add(srv.URL+"/alpha", "Alpha page", now.Add(-time.Duration(i)*time.Hour))
	}
	prof.Prefs().Update(func(p *profile.Prefs) { p.Theme = profile.ThemeDark })
	h := startBrowse(t, Config{Profile: prof, Home: srv.URL + "/root"})
	h.waitTitle("Page root")
	h.key("t", "t", platform.ModCtrl)
	waitUntil(t, "new tab page", func() bool {
		u := ""
		h.call(func() { u = h.b.cur().url })
		return u == newTabURL
	})
	h.waitTitle("New Tab")
	var u, addr string
	var focus bool
	h.call(func() { u, addr, focus = h.b.cur().url, string(h.b.addr), h.b.addrFocus })
	if u != newTabURL || addr != "" || !focus {
		t.Fatalf("new tab: url %q, address %q, focus %v", u, addr, focus)
	}
	var text string
	var p *engine.Page
	h.call(func() { p = h.b.cur().page })
	p.Do(t.Context(), func(d *engine.Doc) { text = d.Document().Body().TextContent() })
	if !strings.Contains(text, "Alpha page") {
		t.Errorf("no tile for the visited site: %q", text)
	}
	// dark theme: the page is dark (sample left of the centred content)
	waitUntil(t, "dark new tab page", func() bool {
		img := h.win.Image()
		var c color.RGBA
		h.call(func() { c = img.RGBAAt(10, h.b.ch+200) })
		return c.R < 0x40 && c.G < 0x40 && c.B < 0x40
	})
	h.browseShot("newtab-dark.png")
	// typing goes to the address bar
	h.typeText("alp")
	h.call(func() { addr, u = string(h.b.addr), h.b.cur().url })
	if !strings.HasPrefix(addr, "alp") || u != newTabURL {
		t.Errorf("typing on the new tab page: address %q, url %q", addr, u)
	}
	h.key("Escape", "", 0)
	h.key("Escape", "", 0)
	// the new tab page is not part of the saved session
	h.call(func() {
		if s := h.b.sessionSnapshot(); len(s.Tabs) != 1 {
			t.Errorf("session tabs: %+v", s.Tabs)
		}
	})
}
