package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// The site information camera and microphone rows of a container tab
// read and write the container's own permission decisions, not the
// root profile's (regression).
func TestContainerTabSitePermissions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<title>cam</title>ok`))
	}))
	defer srv.Close()

	prof := profile.OpenInMemory()
	h := startTabs(t, Config{Profile: prof}, true)
	work, _ := prof.Containers().Open("work")

	// Allow camera in Work container ONLY; root profile has default (ask).
	if err := engine.SetMediaPermission(work.PermissionPrefs(), srv.URL, engine.PermissionCamera, profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}

	var wt *tab
	h.on(func() { wt = h.b.newTabIn(srv.URL, "work") })
	waitUntil(t, "work tab loaded", func() bool {
		ti := ""
		h.on(func() { ti = wt.title })
		return ti == "cam"
	})

	var shownVal profile.Toggle
	h.on(func() {
		if i := h.b.tabIndex(wt); i >= 0 {
			h.b.switchTab(i)
		}
		rows := h.b.sitePermissionRows()
		if len(rows) > 0 {
			shownVal = rows[0].Value
		}
		// User clicks "Block" on Camera in site info while viewing the Work container tab.
		_ = h.b.setSitePermission(engine.PermissionCamera, profile.ToggleBlock)
	})

	workAfter := engine.MediaPermission(work.PermissionPrefs(), srv.URL, engine.PermissionCamera)
	rootAfter := engine.MediaPermission(prof.Prefs(), srv.URL, engine.PermissionCamera)

	t.Logf("Work tab sitePermissionRows showed Camera=%q (actual Work=%q); after setSitePermission(block): Work=%q Root=%q",
		shownVal, profile.ToggleAllow, workAfter, rootAfter)

	if shownVal != profile.ToggleAllow {
		t.Errorf("sitePermissionRows on Work container tab read root prefs (%q) instead of Work container (%q)", shownVal, profile.ToggleAllow)
	}
	if workAfter != profile.ToggleBlock || rootAfter != profile.ToggleDefault {
		t.Errorf("setSitePermission on Work container tab mutated root (%q) and left Work (%q) untouched!", rootAfter, workAfter)
	}
}

// An <a download> click in a container tab uses the container's cookies
// and stores the response's cookies there (regression: the root jar).
func TestContainerTabLinkDownloadCookies(t *testing.T) {
	var mu sync.Mutex
	var dlCookie string
	dlDone := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><title>dl</title><a id=a href="/file.txt" download="out.txt" style="display:block;width:200px;height:100px">Download</a>`))
		case "/file.txt":
			mu.Lock()
			dlCookie = r.Header.Get("Cookie")
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "from_dl", Value: "leaked", Path: "/", MaxAge: 3600})
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("secret-file"))
			select {
			case dlDone <- struct{}{}:
			default:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	srvURL, _ := url.Parse(srv.URL)
	prof := profile.OpenInMemory()
	dlDir := t.TempDir()
	_ = prof.Prefs().Update(func(p *profile.Prefs) { p.DownloadDir = dlDir; p.AskWhereToSave = false })

	// Set distinct cookies in root profile vs Work container!
	prof.Cookies().SetCookies(srvURL, []*http.Cookie{{Name: "acct", Value: "ROOT_IDENTITY", Path: "/", MaxAge: 3600}})
	work, _ := prof.Containers().Open("work")
	work.Cookies().SetCookies(srvURL, []*http.Cookie{{Name: "acct", Value: "WORK_IDENTITY", Path: "/", MaxAge: 3600}})

	h := startTabs(t, Config{Profile: prof}, true)
	var wt *tab
	h.on(func() { wt = h.b.newTabIn(srv.URL+"/page", "work") })
	waitUntil(t, "dl page loaded", func() bool {
		ti := ""
		h.on(func() { ti = wt.title })
		return ti == "dl"
	})

	// Click the <a download> link in the Work container tab.
	h.on(func() {
		wt.page.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseMove})
		wt.page.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
		wt.page.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	})

	select {
	case <-dlDone:
	case <-time.After(5 * time.Second):
		t.Fatal("download request did not fire")
	}
	time.Sleep(150 * time.Millisecond)

	mu.Lock()
	gotCookie := dlCookie
	mu.Unlock()
	var rootGotFromDL, workGotFromDL bool
	for _, c := range prof.Cookies().Cookies(srvURL) {
		if c.Name == "from_dl" {
			rootGotFromDL = true
		}
	}
	for _, c := range work.Cookies().Cookies(srvURL) {
		if c.Name == "from_dl" {
			workGotFromDL = true
		}
	}

	t.Logf("<a download> clicked in Work container sent Cookie=%q; Set-Cookie from_dl landed in root=%v work=%v",
		gotCookie, rootGotFromDL, workGotFromDL)

	if strings.Contains(gotCookie, "ROOT_IDENTITY") || !strings.Contains(gotCookie, "WORK_IDENTITY") {
		t.Errorf("<a download> in Work container sent ROOT cookies (%q) instead of Work container cookies", gotCookie)
	}
	if rootGotFromDL && !workGotFromDL {
		t.Errorf("Set-Cookie from <a download> in Work container was stored in ROOT cookie jar instead of Work container")
	}
}
