package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// secureTouchWin wraps syncWin with TouchEventer, Scaler and WindowSecurer
// so phone-layout private tab tests can observe FLAG_SECURE.
type secureTouchWin struct {
	*syncWin
	scale  float64
	mu     sync.Mutex
	secure bool
}

func (w *secureTouchWin) ScaleFactor() float64 { return w.scale }
func (w *secureTouchWin) SetTouchEvents(bool)  {}
func (w *secureTouchWin) SetSecure(on bool) {
	w.mu.Lock()
	w.secure = on
	w.mu.Unlock()
}
func (w *secureTouchWin) isSecure() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.secure
}

var (
	_ platform.TouchEventer  = (*secureTouchWin)(nil)
	_ platform.WindowSecurer = (*secureTouchWin)(nil)
	_ platform.Scaler        = (*secureTouchWin)(nil)
)

func TestAndroidPrivateTabs(t *testing.T) {
	prevSingle := singleWindowPlatform
	singleWindowPlatform = func() bool { return true }
	defer func() { singleWindowPlatform = prevSingle }()

	var favPNG bytes.Buffer
	im := image.NewRGBA(image.Rect(0, 0, 16, 16))
	im.SetRGBA(0, 0, color.RGBA{R: 0xde, G: 0xad, B: 0xbe, A: 0xff})
	_ = png.Encode(&favPNG, im)

	const marker = "privmarker987654"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/favicon.ico":
			w.Header().Set("Content-Type", "image/png")
			w.Write(favPNG.Bytes())
			return
		case "/set":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: marker, Path: "/", MaxAge: 3600})
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><head><link rel="icon" href="/favicon.ico"><title>Private Test</title></head><body>` +
			`<script>localStorage.setItem("k","` + marker + `");</script>` +
			`cookies:` + r.Header.Get("Cookie") + `</body>`))
	}))
	defer srv.Close()
	srvURL, _ := url.Parse(srv.URL)

	// Use a real on-disk profile directory (and cache dir inside it) so we
	// can verify that closing a private tab leaves zero traces on disk.
	profDir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: profDir, CacheDir: filepath.Join(profDir, "cache")})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()

	sw := &syncWin{Window: headless.New(720, 1280), ev: make(chan platform.Event)}
	win := &secureTouchWin{syncWin: sw, scale: 2}
	h := &bh{t: t, win: sw, done: make(chan error, 1)}
	cfg := Config{Profile: prof, Window: win, Width: 720, Height: 1280, Scripting: true, Quiet: true}
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)

	// Verify phone layout and "New private tab" in the ⋮ menu.
	var phoneOn, hasNewPrivate bool
	h.call(func() {
		phoneOn = h.b.phoneLayout()
		for _, it := range h.b.phoneMenuItems() {
			if it.id == "newprivate" {
				hasNewPrivate = true
			}
		}
	})
	if !phoneOn {
		t.Fatal("expected phone layout on 360x640dp touch window")
	}
	if !hasNewPrivate {
		t.Fatal("New private tab missing from Android phone menu")
	}

	// Open a private tab: theme switches to private, FLAG_SECURE turns on,
	// and profile/loader are isolated from the regular profile.
	var pt *tab
	var pprof *profile.Profile
	var sameLoader bool
	var themeName string
	h.call(func() {
		pt = h.b.openNewPrivateTab()
		if pt != nil {
			pprof = h.b.tabProfile(pt)
			sameLoader = h.b.tabLoader(pt) == h.b.loader
			themeName = h.b.chromeTheme().Name
			h.b.navigateInput(pt, srv.URL+"/set?q="+marker)
		}
	})
	if pt == nil || !pt.priv {
		t.Fatal("private tab not created")
	}
	if pprof == prof || !pprof.Private() || !pprof.InMemory() {
		t.Fatal("private tab profile not isolated memory-only private profile")
	}
	if sameLoader {
		t.Fatal("private tab shares regular network loader")
	}
	if themeName != "private" {
		t.Fatalf("expected private chrome theme, got %q", themeName)
	}
	if !win.isSecure() {
		t.Fatal("FLAG_SECURE not set while private tab is active")
	}

	waitUntil(t, "private tab loaded", func() bool {
		var title string
		h.call(func() { title = pt.title })
		return title == "Private Test"
	})

	// Exercise site zoom, favicon and site-info toggles inside the private
	// tab; none may write to the regular on-disk profile.
	h.call(func() {
		pt.zoom = 1.5 * h.b.cfg.DPR
		h.b.rememberSiteZoom(pt)
		h.b.pop.tab = pt
		h.b.pop.url = pt.url
		h.b.setSiteToggle("images", false, true)
	})

	// Cookies and history stay in the private profile, never in regular.
	if got := len(pprof.Cookies().Cookies(srvURL)); got != 1 {
		t.Fatalf("private cookies = %d, want 1", got)
	}
	if got := len(prof.Cookies().Cookies(srvURL)); got != 0 {
		t.Fatalf("regular cookies = %d, want 0", got)
	}
	if pprof.History().Len() != 1 || prof.History().Len() != 0 {
		t.Fatalf("history: private=%d regular=%d", pprof.History().Len(), prof.History().Len())
	}
	if prof.Favicons().Get(favOrigin(srv.URL)) != nil {
		t.Fatal("private tab favicon leaked into regular profile")
	}

	// Session snapshot excludes private tabs.
	var leaked bool
	h.call(func() {
		snap := h.b.sessionSnapshot()
		for _, st := range snap.Tabs {
			if st.URL == srv.URL+"/set?q="+marker {
				leaked = true
			}
		}
	})
	if leaked {
		t.Fatal("private tab leaked into sessionSnapshot")
	}

	// Switching to regular tab clears FLAG_SECURE and takes NO snapshot of
	// the private tab.
	var curPriv, hasSnap bool
	h.call(func() {
		h.b.switchTab(0)
		curPriv = h.b.curPrivate()
		themeName = h.b.chromeTheme().Name
		pt.mu.Lock()
		hasSnap = pt.snap != nil
		pt.mu.Unlock()
	})
	if curPriv {
		t.Fatal("regular tab reported private")
	}
	if win.isSecure() {
		t.Fatal("FLAG_SECURE still set on regular tab")
	}
	if themeName == "private" {
		t.Fatal("regular tab kept private theme")
	}
	if hasSnap {
		t.Fatal("private tab snapshot must not be captured")
	}

	// Opening the tab switcher while a private tab exists sets FLAG_SECURE
	// and shows the "New private tab" and "Close private tabs" actions.
	var swSecure, hasNew, hasClosePriv, afterSecure bool
	h.call(func() {
		h.b.openTabSwitcher()
		swSecure = win.isSecure()
		h.b.ph.sw.menu = true
		_, rows := h.b.swMenuLayout()
		for _, r := range rows {
			if r.kind == swPlusPriv {
				hasNew = true
			}
			if r.kind == swClosePrivate {
				hasClosePriv = true
			}
		}
		h.b.closeTabSwitcher()
		afterSecure = win.isSecure()
	})
	if !swSecure {
		t.Fatal("FLAG_SECURE must be on in tab switcher while a private tab exists")
	}
	if !hasNew || !hasClosePriv {
		t.Fatalf("tab switcher menu missing private actions: new=%v closePriv=%v", hasNew, hasClosePriv)
	}
	if afterSecure {
		t.Fatal("FLAG_SECURE still on after closing switcher onto regular tab")
	}

	// Closing the last private tab drops the private profile and does NOT
	// record it in recently closed tabs.
	var closedLen int
	h.call(func() {
		if i := h.b.tabIndex(pt); i >= 0 {
			h.b.closeTab(i)
		}
		h.b.saveSession(true)
		closedLen = len(h.b.fx.closed)
	})
	if closedLen != 0 {
		t.Fatalf("private tab recorded in recently closed tabs (%d)", closedLen)
	}
	h.b.app.mu.Lock()
	gone := h.b.app.priv == nil
	h.b.app.mu.Unlock()
	if !gone {
		t.Fatal("private profile not cleared after last private tab closed")
	}

	// Flush regular profile and verify NOTHING from the private tab was
	// persisted anywhere in the profile directory on disk.
	prof.Flush()
	needles := [][]byte{[]byte(marker), []byte(srvURL.Host)}
	if err := filepath.WalkDir(profDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, needle := range needles {
			if bytes.Contains(data, needle) {
				t.Errorf("private tab data %q leaked to disk file %s", needle, path)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Opening a new private tab gets a fresh empty profile.
	var p2 *profile.Profile
	h.call(func() {
		pt2 := h.b.openNewPrivateTab()
		p2 = h.b.tabProfile(pt2)
	})
	if p2 == pprof || p2.History().Len() != 0 || len(p2.Cookies().Cookies(srvURL)) != 0 {
		t.Fatal("new private tab saw data from previous private session")
	}
}
