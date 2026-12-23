package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/profile"
)

// The toolbar shield counts the requests blocked on the page; its popup
// turns blocking off for the site (a site override, then a reload) and
// back on.
func TestShieldBadgeAndPopup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Shielded</title><body style="background:#eef"><img src="http://ads.test/a.png" width=20 height=20>
<script src="http://tracker.test/t.js"></script><img src="http://ads.test/b.png"><div class="ad-box" style="height:50px;background:red">ad</div><p>content</p>`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	pol := contentblock.PolicyFromPrefs(prof.Prefs())
	svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n||tracker.test^\n##.ad-box\n", Policy: &pol})
	win := newFancy(900, 600, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true, ContentBlock: svc})
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "Shielded") })
	state := func() (n int, en, act bool) {
		onUI(t, b, func() {
			if c := b.cur(); c != nil && c.page != nil {
				n, en, act = c.page.ContentBlocking()
			}
		})
		return
	}
	waitUntil(t, "3 requests blocked", func() bool { n, en, act := state(); return n == 3 && en && act })
	var sr [2]int
	onUI(t, b, func() {
		if !b.shieldShown() {
			t.Error("no shield with a content blocker")
		}
		r := b.shieldRect()
		sr = [2]int{int(r.Min.X + r.W()/2), int(r.Min.Y + r.H()/2)}
		if ar := b.addressRect(); ar.Max.X > r.Min.X || b.starRect().Max.X > r.Min.X || r.Max.X > b.menuButtonRect().Min.X {
			t.Errorf("shield %v overlaps address %v / star %v / menu %v", r, ar, b.starRect(), b.menuButtonRect())
		}
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "shield.png")

	click(win, sr[0], sr[1])
	var row [2]int
	waitUntil(t, "shield popup", func() bool {
		var ok bool
		onUI(t, b, func() {
			ok = b.pop.kind == popupShield
			items := b.popupItems()
			_, rows := b.popupRect(items)
			for i, it := range items {
				if it.id == "cb" {
					row = [2]int{int(rows[i].Min.X + 60), int(rows[i].Min.Y + rows[i].H()/2)}
				}
				if it.id == "cbcount" && !strings.HasPrefix(it.label, "3 requests") {
					t.Errorf("count row %q", it.label)
				}
			}
		})
		return ok && row[1] > 0
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "shield-popup.png")

	// off for the site: an override, reload, nothing blocked
	click(win, row[0], row[1])
	waitUntil(t, "reloaded unblocked", func() bool { n, en, act := state(); return n == 0 && !en && act })
	if ss, _ := prof.Prefs().Site("http://127.0.0.1"); ss.ContentBlocking != profile.ToggleBlock {
		t.Fatalf("site settings: %+v", ss)
	}
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "shield-off.png")
	// on again: the override goes away
	onUI(t, b, func() {
		if b.pop.kind != popupShield {
			b.openPopup(popupShield, false)
		}
	})
	click(win, row[0], row[1])
	waitUntil(t, "blocking again", func() bool { n, en, _ := state(); return n == 3 && en })
	if ss, ok := prof.Prefs().Site("http://127.0.0.1"); ok && ss.ContentBlocking != profile.ToggleDefault {
		t.Fatalf("override kept: %+v", ss)
	}
	// internal pages: no toggle
	onUI(t, b, func() {
		b.closePopup()
		b.cur().url = "about:settings"
		b.openPopup(popupShield, false)
		for _, it := range b.popupItems() {
			if it.kind == itemToggle {
				t.Errorf("toggle %q on an internal page", it.id)
			}
		}
		b.closePopup()
	})
	// the settings section
	onUI(t, b, func() { b.openSettings("about:settings#content-blocking") })
	waitUntil(t, "settings", func() bool { return strings.HasPrefix(win.Title(), "Settings") })
	time.Sleep(300 * time.Millisecond)
	saveShot(t, win, "shield-settings.png")
	quitUI(t, win, done)
}

// Without a content blocker (tests, Config.ContentBlock nil with a
// window) there is no shield and the address bar keeps its width.
func TestNoShieldWithoutBlocker(t *testing.T) {
	win := newFancy(900, 600, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: "about:blank", Profile: profile.OpenInMemory(), Quiet: true})
	onUI(t, b, func() {
		if b.shieldShown() || b.shieldSpace() != 0 {
			t.Error("shield without a blocker")
		}
	})
	quitUI(t, win, done)
}
