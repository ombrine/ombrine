package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/profile"
)

func TestSiteKindLocalhost(t *testing.T) {
	for u, want := range map[string]siteKind{
		"http://localhost:8080/":    siteLocal,
		"http://app.localhost/":     siteLocal,
		"http://127.0.0.1:3000/x":   siteLocal,
		"http://127.1.2.3/":         siteLocal,
		"http://[::1]:9/":           siteLocal,
		"http://192.168.1.1/":       siteInsecure, // another machine: not a secure context
		"http://example.com/":       siteInsecure,
		"http://localhost.evil.com": siteInsecure,
		"https://example.com/":      siteSecure,
	} {
		if got := siteKindOf(u); got != want {
			t.Errorf("siteKindOf(%s) = %d, want %d", u, got, want)
		}
	}
}

// The site information popup of a localhost page shows no warning and
// offers the third-party cookie exception; the Storage Access prompt is
// the permission bubble with Block and Allow.
func TestSiteInfoPrivacy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Local app</title><body style="background:#eee">local</body>`))
	}))
	defer srv.Close()
	win := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "page loaded", func() bool { return strings.HasPrefix(win.Title(), "Local app") })
	var tpcRow [2]int
	var secLabel string
	click(win, int(addrX+16), int(tabH+toolH/2))
	waitUntil(t, "site info open", func() bool {
		var ok bool
		onUI(t, b, func() {
			ok = b.pop.kind == popupSiteInfo
			items := b.popupItems()
			_, rows := b.popupRect(items)
			for i, it := range items {
				switch {
				case it.kind == itemSecurity:
					secLabel = it.label
					if it.icon != siteLocal {
						t.Errorf("security icon %d, want siteLocal", it.icon)
					}
				case it.id == "tpc":
					tpcRow = [2]int{int(rows[i].Min.X + 60), int(rows[i].Min.Y + rows[i].H()/2)}
				}
			}
		})
		return ok && tpcRow[1] > 0
	})
	if strings.Contains(secLabel, "not secure") {
		t.Errorf("localhost labelled %q", secLabel)
	}
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "siteinfo-localhost.png")
	click(win, tpcRow[0], tpcRow[1])
	waitUntil(t, "exception stored", func() bool {
		ss, _ := prof.Prefs().Site("127.0.0.1")
		return ss.ThirdPartyCookies == profile.ToggleAllow
	})

	// the Storage Access prompt
	got := make(chan engine.PermissionDecision, 1)
	onUI(t, b, func() {
		b.closePopup()
		b.permGotRequest(b.cur(), engine.PermissionRequest{ID: 1, StorageAccess: true,
			Origin: "https://login.idp.example", TopOrigin: "https://app.example"},
			func(d engine.PermissionDecision) { got <- d })
	})
	var shown bool
	waitUntil(t, "storage access bubble", func() bool {
		onUI(t, b, func() { shown = b.perm.bubble != nil })
		return shown
	})
	time.Sleep(permInputDelay + 100*time.Millisecond)
	saveShot(t, win, "storage-access-prompt.png")
	onUI(t, b, func() {
		bb := b.perm.bubble
		if c := bb.controls(); strings.Join(c, ",") != "block,once,close" {
			t.Errorf("controls %v", c)
		}
		b.permActivate(bb, "once")
	})
	select {
	case d := <-got:
		if !d.Allow {
			t.Fatalf("decision %+v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no decision")
	}
	// the settings sections (screenshots for visual checks)
	if os.Getenv("UI_SHOT_DIR") != "" {
		for _, q := range []string{"site+data", "HTTPS-Only"} {
			onUI(t, b, func() { b.navigateInput(b.cur(), "about:settings?search="+q) })
			waitUntil(t, "settings loaded", func() bool { return strings.HasPrefix(win.Title(), "Settings") })
			time.Sleep(400 * time.Millisecond)
			saveShot(t, win, "settings-"+strings.ToLower(strings.ReplaceAll(q, "+", "-"))+".png")
		}
	}
	quitUI(t, win, done)
}

// TestSiteInfoCameraRows: the site-info popup shows camera/microphone
// rows only while the site has a decision; the switch blocks, and
// "Reset permissions" forgets the decisions.
func TestSiteInfoCameraRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Cam app</title><body>cam</body>`))
	}))
	defer srv.Close()
	win := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "page loaded", func() bool { return strings.HasPrefix(win.Title(), "Cam app") })
	ids := func() (out []string, items []popItem) {
		onUI(t, b, func() {
			b.openPopup(popupSiteInfo, false)
			items = b.popupItems()
			for _, it := range items {
				if strings.HasPrefix(it.id, "perm-") {
					out = append(out, it.id+"="+it.hint)
				}
			}
		})
		return
	}
	if got, _ := ids(); len(got) != 0 {
		t.Fatalf("rows without a decision: %v", got)
	}
	ps := prof.PermissionPrefs()
	if err := engine.SetMediaPermission(ps, srv.URL, engine.PermissionCamera, profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	got, items := ids()
	if strings.Join(got, ",") != "perm-camera=Allowed,perm-reset=" {
		t.Fatalf("rows %v", got)
	}
	for _, it := range items {
		if it.id == "perm-camera" {
			onUI(t, b, it.act)
		}
	}
	if v := engine.MediaPermission(ps, srv.URL, engine.PermissionCamera); v != profile.ToggleBlock {
		t.Fatalf("after the switch: %q", v)
	}
	got, items = ids()
	if strings.Join(got, ",") != "perm-camera=Blocked,perm-reset=" {
		t.Fatalf("rows after block %v", got)
	}
	for _, it := range items {
		if it.id == "perm-reset" {
			onUI(t, b, it.act)
		}
	}
	if v := engine.MediaPermission(ps, srv.URL, engine.PermissionCamera); v != profile.ToggleDefault {
		t.Fatalf("after reset: %q", v)
	}
}
