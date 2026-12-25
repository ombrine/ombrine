package ui

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/assistant"
	"browser/contentblock"
	"browser/download"
	"browser/engine"
	"browser/internal/geom"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// secureTouchWin wraps syncWin with TouchEventer, Scaler and WindowSecurer
// so phone-layout private tab tests can observe FLAG_SECURE and SetTitle.
type secureTouchWin struct {
	*syncWin
	scale  float64
	mu     sync.Mutex
	secure bool
	title  string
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
func (w *secureTouchWin) SetTitle(s string) {
	w.mu.Lock()
	w.title = s
	w.mu.Unlock()
	w.syncWin.SetTitle(s)
}
func (w *secureTouchWin) lastTitle() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.title
}

var (
	_ platform.TouchEventer  = (*secureTouchWin)(nil)
	_ platform.WindowSecurer = (*secureTouchWin)(nil)
	_ platform.Scaler        = (*secureTouchWin)(nil)
)

func TestAndroidPrivateTabs(t *testing.T) {
	prevSingle := singleWindowPlatform
	singleWindowPlatform = func() bool { return true }
	t.Cleanup(func() { singleWindowPlatform = prevSingle })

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

func startPrivateTabHarness(t *testing.T, prep func(*profile.Profile)) (*bh, *profile.Profile, string) {
	t.Helper()
	prevSingle := singleWindowPlatform
	singleWindowPlatform = func() bool { return true }
	t.Cleanup(func() { singleWindowPlatform = prevSingle })

	profDir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: profDir, CacheDir: filepath.Join(profDir, "cache")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prof.Close() })
	if prep != nil {
		prep(prof)
	}

	sw := &syncWin{Window: headless.New(720, 1280), ev: make(chan platform.Event)}
	win := &secureTouchWin{syncWin: sw, scale: 2}
	h := &bh{t: t, win: sw, done: make(chan error, 1)}
	cfg := Config{Profile: prof, Window: win, Width: 720, Height: 1280, Scripting: true, Quiet: true}
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)
	return h, prof, profDir
}

func TestPrivateTabSuggestNoLeak(t *testing.T) {
	const regURL = "https://regular-history.example/"
	const privURL = "https://secret-open-tab.example/"
	h, prof, profDir := startPrivateTabHarness(t, func(p *profile.Profile) {
		p.History().Add(regURL, "Regular Site", time.Now())
		p.Flush()
	})
	histPath := filepath.Join(profDir, "history.jsonl")
	beforeHist, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatal(err)
	}

	var pt, newTabFromSugg *tab
	var regularSuggs []suggestItem
	h.call(func() {
		pt = h.b.newPrivateTab("")
		pt.url = privURL
		pt.title = "Secret Open Tab"

		// Submit via address bar (suggestKey Enter) in the private tab.
		h.b.addrFocus = true
		h.b.addr = []rune(regURL)
		h.b.suggestKey(platform.KeyEvent{Key: "Enter", Down: true})

		// Accept a history suggestion directly, and also in a new tab (Alt+Enter).
		h.b.acceptSuggestion(suggestItem{kind: sHistory, url: regURL, fill: regURL}, false)
		h.b.acceptSuggestion(suggestItem{kind: sHistory, url: "https://alt-enter-priv.example/", fill: "https://alt-enter-priv.example/"}, true)
		newTabFromSugg = h.b.cur()

		// Switch back to regular tab 0 and query omnibox suggestions for the open private tab.
		h.b.switchTab(0)
		regularSuggs = h.b.buildSuggestions("secret-open")
	})

	if newTabFromSugg == nil || !newTabFromSugg.priv {
		t.Fatal("acceptSuggestion(newTab=true) from private tab opened a regular tab")
	}
	for _, it := range regularSuggs {
		if it.kind == sTab && (it.tab == pt || strings.Contains(it.url, "secret-open-tab.example")) {
			t.Fatalf("regular tab suggestions leaked open private tab: %+v", it)
		}
	}
	prof.Flush()
	afterHist, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeHist, afterHist) {
		t.Fatalf("private tab address-bar submit wrote to regular history.jsonl:\nbefore:\n%s\nafter:\n%s", beforeHist, afterHist)
	}
}

func TestPrivateTabSearchDuplicateAndViewSourceStayPrivate(t *testing.T) {
	h, _, _ := startPrivateTabHarness(t, nil)

	var searchTab, dupTab, srcTab *tab
	h.call(func() {
		pt := h.b.newPrivateTab("")
		pt.url = "https://private-origin.example/secret"

		h.b.openSearchTab("private sensitive query")
		searchTab = h.b.cur()

		h.b.duplicateTab(pt)
		dupTab = h.b.cur()

		h.b.viewSource(pt)
		srcTab = h.b.cur()
	})

	if searchTab == nil || !searchTab.priv {
		t.Fatal("openSearchTab from private tab opened a regular tab")
	}
	if dupTab == nil || !dupTab.priv {
		t.Fatal("duplicateTab on private tab opened a regular tab")
	}
	if srcTab == nil || !srcTab.priv {
		t.Fatal("viewSource on private tab opened a regular tab")
	}
}

func TestPrivateTabHiddenFromAgentAndInspect(t *testing.T) {
	h, prof, _ := startPrivateTabHarness(t, nil)

	const privURL = "https://agent-hidden.example/secret"
	var pt, inspTab *tab
	var ptPage *engine.Page
	var privID string
	h.call(func() {
		pt = h.b.newPrivateTab("")
		pt.url = privURL
		pt.title = "Agent Hidden"
		ptPage = pt.page
	})

	// MCP/AI agent host must never list or target in-window private tabs.
	var host *uiHost
	h.call(func() {
		if h.b.ag.aa != nil {
			host = h.b.ag.aa.host
		}
	})
	if host == nil {
		t.Fatal("expected uiHost to be initialized")
	}
	for _, at := range host.Tabs() {
		if at.URL == privURL || at.Page == ptPage {
			t.Fatalf("uiHost.Tabs exposed private tab: %+v", at)
		}
	}
	// Even if a tab entry existed in agentApp.tabs, findTab must refuse private tabs.
	var fakePrivID string
	h.b.ag.aa.mu.Lock()
	fakePrivID = h.b.ag.aa.tabForLocked(pt).id
	h.b.ag.aa.mu.Unlock()
	if err := host.SelectTab(fakePrivID); err == nil {
		t.Fatal("uiHost.SelectTab allowed targeting a private tab")
	}
	if err := host.CloseTab(fakePrivID); err == nil {
		t.Fatal("uiHost.CloseTab allowed targeting a private tab")
	}

	// Opening the inspector on a private tab must open a private inspector tab
	// and isolate its InspectHost from the regular profile.
	h.call(func() {
		h.b.openInspector(pt, "")
		inspTab = h.b.cur()
		inspReg.mu.Lock()
		if e := inspReg.tabs[pt]; e != nil {
			privID = e.id
		}
		inspReg.mu.Unlock()
	})
	if inspTab == nil || inspTab == pt || !inspTab.priv {
		t.Fatal("openInspector on private tab did not open a new private tab")
	}
	if privID == "" {
		t.Fatal("inspector id not registered for private tab")
	}
	if got := (inspectHost{prof: prof}).InspectTab(privID); got != nil {
		t.Fatal("regular profile inspectHost was able to inspect private tab")
	}
	var privProf *profile.Profile
	h.call(func() { privProf = h.b.tabProfile(pt) })
	if got := (inspectHost{prof: privProf}).InspectTab(privID); got == nil {
		t.Fatal("private profile inspectHost could not inspect its own private tab")
	}
}

func TestPrivateTabMuteSiteNoDiskLeak(t *testing.T) {
	h, prof, profDir := startPrivateTabHarness(t, nil)

	const host = "noisy-private.example"
	var ptMuted, rtMuted, reopenedMuted bool
	h.call(func() {
		rt := h.b.tabs[0]
		rt.url = "https://" + host + "/"
		pt := h.b.newPrivateTab("")
		pt.url = "https://" + host + "/watch"

		h.b.setSiteMuted(pt.siteKey(), true)
		ptMuted = h.b.tabMuted(pt)
		rtMuted = h.b.tabMuted(rt)

		// Close private tab and open a new private session: mute must be forgotten.
		if i := h.b.tabIndex(pt); i >= 0 {
			h.b.closeTab(i)
		}
		pt2 := h.b.newPrivateTab("")
		pt2.url = "https://" + host + "/watch"
		reopenedMuted = h.b.tabMuted(pt2)
	})

	if !ptMuted {
		t.Fatal("private tab was not muted after setSiteMuted")
	}
	if rtMuted {
		t.Fatal("muting a site in a private tab muted the regular tab")
	}
	if reopenedMuted {
		t.Fatal("private muted site persisted after closing all private tabs")
	}
	if raw := prof.Prefs().Extra(mutedSitesKey); bytes.Contains(raw, []byte(host)) {
		t.Fatalf("private muted site leaked into regular prefs extra: %s", raw)
	}
	prof.Flush()
	if data, err := os.ReadFile(filepath.Join(profDir, "prefs.json")); err == nil && bytes.Contains(data, []byte(host)) {
		t.Fatalf("private muted site leaked to prefs.json on disk: %s", data)
	}
}

type privTabBlockingSaveBackend struct {
	started chan struct{}
	release chan struct{}
}

func (s *privTabBlockingSaveBackend) SavePage(ctx context.Context, opts engine.SaveOptions) (*engine.SavedPage, error) {
	close(s.started)
	<-s.release
	return &engine.SavedPage{Data: []byte("<html>private saved</html>")}, nil
}

func (s *privTabBlockingSaveBackend) PrintToPDF(ctx context.Context, ps engine.PrintSettings) ([]byte, engine.PrintInfo, error) {
	return []byte("%PDF-1.4\n"), engine.PrintInfo{}, nil
}

func TestPrivateTabDownloadsUIAndSaveAttribution(t *testing.T) {
	dlDir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file.bin":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", `attachment; filename="secret-download.bin"`)
			w.Write([]byte("private-payload-bytes"))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><title>DL Page</title><body>hi</body>`))
		}
	}))
	t.Cleanup(srv.Close)

	h, prof, _ := startPrivateTabHarness(t, func(p *profile.Profile) {
		p.Prefs().Update(func(pr *profile.Prefs) {
			pr.DownloadDir = dlDir
		})
	})

	var pt *tab
	var saveDlgOpened bool
	h.call(func() {
		pt = h.b.newPrivateTab("")
		h.b.navigateInput(pt, srv.URL+"/")
	})
	waitUntil(t, "private DL Page loaded", func() bool {
		var ok bool
		h.call(func() { ok = pt.title == "DL Page" && strings.HasPrefix(pt.url, srv.URL) })
		return ok
	})
	h.call(func() {
		h.b.saveURL(srv.URL+"/file.bin", engine.ContextMenu{PageURL: srv.URL + "/"})
	})

	// SaveAs download in a private tab must open the save dialog (AskSave wired).
	waitUntil(t, "private SaveAs dialog", func() bool {
		h.call(func() { saveDlgOpened = h.b.dl.save != nil })
		return saveDlgOpened
	})
	chosen := filepath.Join(dlDir, "secret-download.bin")
	h.call(func() {
		h.b.dl.save.setField(chosen)
		h.b.saveDialogAccept()
	})

	// Once started/completed, downloads button and bubble items show the private download
	// on the private tab, and hide it on the regular tab.
	waitUntil(t, "private download shown in UI", func() bool {
		var shown bool
		h.call(func() {
			for _, it := range h.b.dl.items {
				if it.Name == "secret-download.bin" && it.State == download.StateComplete {
					shown = true
				}
			}
		})
		return shown
	})
	var btnOnPriv, privInRegularUI, dlPagePriv bool
	h.call(func() {
		btnOnPriv = h.b.downloadsButtonWanted()
		h.b.switchTab(0)
		for _, it := range h.b.dl.items {
			if it.Name == "secret-download.bin" {
				privInRegularUI = true
			}
		}
		// Switch back to private tab showing web URL and open about:downloads.
		if i := h.b.tabIndex(pt); i >= 0 {
			h.b.switchTab(i)
		}
		h.b.openInternal("about:downloads")
		dlPagePriv = h.b.cur() != nil && h.b.cur() != pt && h.b.cur().priv
	})
	if !btnOnPriv {
		t.Fatal("downloads button not wanted for private tab download")
	}
	if privInRegularUI {
		t.Fatal("private download leaked into regular tab downloads UI")
	}
	if !dlPagePriv {
		t.Fatal("openInternal(about:downloads) from private tab opened a regular tab")
	}
	if len(h.b.dl.m.List()) != 0 {
		t.Fatalf("private download leaked into regular download manager: %+v", h.b.dl.m.List())
	}
	if raw := prof.DownloadHistory().Load(); len(raw) > 0 && bytes.Contains(raw, []byte("secret-download.bin")) {
		t.Fatalf("private download leaked into regular download history on disk: %s", raw)
	}

	// Automatic multiple downloads in a private tab must trigger a prompt rather than
	// silently refusing due to nil AskTabPermission.
	u, _ := url.Parse(srv.URL + "/file.bin")
	orig, _ := url.Parse(srv.URL + "/")
	var pm *download.Manager
	h.call(func() {
		if i := h.b.tabIndex(pt); i >= 0 {
			h.b.switchTab(i)
		}
		pm = h.b.tabDownloads(pt)
		// First auto download is the free one; second triggers AskTabPermission.
		_ = pm.Start(download.Request{URL: u, TopLevel: orig, Tab: pt.page})
		_ = pm.Start(download.Request{URL: u, TopLevel: orig, Tab: pt.page})
	})
	waitUntil(t, "private auto-download prompt", func() bool {
		var n int
		h.call(func() { n = len(h.b.dl.prompts) })
		return n > 0
	})
	h.call(func() {
		// Dismiss the prompt cleanly.
		for _, pr := range h.b.dl.prompts {
			pr.decide(false, true)
		}
		h.b.dl.prompts = nil
	})

	// Switching from a private tab to a regular tab while Save page is in flight
	// must NOT record the saved page in the regular download manager.
	oldBackend := savePageBackendFor
	oldMark := markSavedFromWeb
	blk := &privTabBlockingSaveBackend{started: make(chan struct{}), release: make(chan struct{})}
	savePageBackendFor = func(tab *tab) savePageBackend { return blk }
	markSavedFromWeb = func(path, src string) {}
	t.Cleanup(func() {
		savePageBackendFor = oldBackend
		markSavedFromWeb = oldMark
	})

	savedPath := filepath.Join(dlDir, "priv-saved-page.html")
	h.call(func() {
		if i := h.b.tabIndex(pt); i >= 0 {
			h.b.switchTab(i)
		}
		h.b.savePageAs(pt)
		if h.b.dl.save == nil {
			t.Fatal("savePageAs dialog did not open")
		}
		h.b.dl.save.setField(savedPath)
		h.b.saveDialogAccept()
	})
	<-blk.started
	h.call(func() { h.b.switchTab(0) }) // switch to regular tab while save is in flight
	close(blk.release)

	waitUntil(t, "private saved page recorded", func() bool {
		for _, it := range pm.List() {
			if it.Path == savedPath {
				return true
			}
		}
		return false
	})
	for _, it := range h.b.dl.m.List() {
		if it.Path == savedPath {
			t.Fatalf("private saved page leaked into regular download manager after tab switch: %+v", it)
		}
	}
	if raw := prof.DownloadHistory().Load(); bytes.Contains(raw, []byte("priv-saved-page.html")) {
		t.Fatalf("private saved page leaked into regular download history on disk: %s", raw)
	}
}

func TestPrivateTabJSButtonReadsPrivatePrefs(t *testing.T) {
	h, prof, _ := startPrivateTabHarness(t, nil)

	const siteURL = "https://js-private.example/"
	var v jsView
	h.call(func() {
		pt := h.b.newPrivateTab("")
		pt.url = siteURL
		h.b.pop.tab = pt
		h.b.pop.url = pt.url
		h.b.setSiteToggle("js", false, true)
		v = h.b.jsViewOf(pt)
	})

	if v.tier != profile.JSBlocked || v.on {
		t.Fatalf("jsViewOf on private tab disagreed with Site Info toggle: %+v", v)
	}
	if v.canSave {
		t.Fatal("jsViewOf must keep canSave=false on private tabs")
	}
	u, _ := url.Parse(siteURL)
	if !prof.Prefs().For(u).JavaScript {
		t.Fatal("private JS toggle leaked into regular profile prefs")
	}
}

func TestPrivateTabPopupLinksStayPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><title>Popup Test</title><body>hi</body>`))
	}))
	t.Cleanup(srv.Close)

	h, _, _ := startPrivateTabHarness(t, nil)
	svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n"})
	t.Cleanup(func() { svc.Close() })
	h.call(func() { h.b.loader.Blocker = svc })

	var pt *tab
	h.call(func() {
		pt = h.b.openNewPrivateTab()
		h.b.navigateInput(pt, srv.URL+"/secret-path")
	})
	waitUntil(t, "private page with blocker log loaded", func() bool {
		var ok bool
		h.call(func() { ok = pt.title == "Popup Test" && pt.page.ContentBlockLogID() != 0 })
		return ok
	})

	var logTabPriv bool
	var settingsURL, styleURL string
	h.call(func() {
		// Shield "Request log (details)" must open in a private tab.
		h.b.pop.tab = pt
		h.b.pop.url = pt.url
		for _, it := range h.b.shieldItems() {
			if it.id == "cblog" && it.act != nil {
				it.act()
				logTabPriv = h.b.cur() != nil && h.b.cur().priv
			}
		}

		// Site info "Site settings" and "Custom CSS" must not embed the private host in a regular tab URL.
		if i := h.b.tabIndex(pt); i >= 0 {
			h.b.switchTab(i)
		}
		h.b.pop.tab = pt
		h.b.pop.url = pt.url
		for _, it := range h.b.siteInfoItems() {
			if it.id == "sitesettings" && it.act != nil {
				it.act()
				settingsURL = string(h.b.addr)
				if c := h.b.cur(); c != nil && c.url != "" {
					settingsURL = c.url
				}
			}
		}
		if i := h.b.tabIndex(pt); i >= 0 {
			h.b.switchTab(i)
		}
		h.b.pop.tab = pt
		h.b.pop.url = pt.url
		for _, it := range h.b.siteInfoItems() {
			if it.id == "sitestyle" && it.act != nil {
				it.act()
				styleURL = string(h.b.addr)
				if c := h.b.cur(); c != nil && c.url != "" {
					styleURL = c.url
				}
			}
		}
	})

	if !logTabPriv {
		t.Fatal("shield Request log from private tab opened a regular tab")
	}
	srvURL, _ := url.Parse(srv.URL)
	host := srvURL.Hostname()
	if strings.Contains(settingsURL, host) || strings.Contains(settingsURL, "site=") {
		t.Fatalf("site settings link leaked private host into URL: %q", settingsURL)
	}
	if strings.Contains(styleURL, host) || strings.Contains(styleURL, "style=") {
		t.Fatalf("site style link leaked private host into URL: %q", styleURL)
	}
}

func TestClosePrivateTabsAtMaxTabs(t *testing.T) {
	h, _, _ := startPrivateTabHarness(t, nil)

	var quit bool
	var nTabs, privCount int
	var firstPriv bool
	h.call(func() {
		// Open maxTabs-1 private tabs, close the initial regular tab, then open
		// one more private tab so every single slot (maxTabs) is private.
		for len(h.b.tabs) < maxTabs {
			if h.b.newPrivateTab("") == nil {
				t.Fatalf("failed to open private tab at count %d", len(h.b.tabs))
			}
		}
		h.b.closeTab(0) // close initial regular tab
		if h.b.newPrivateTab("") == nil {
			t.Fatal("failed to fill final maxTabs slot with private tab")
		}
		if len(h.b.tabs) != maxTabs || h.b.privTabs.count != maxTabs {
			t.Fatalf("setup: tabs=%d priv=%d want %d", len(h.b.tabs), h.b.privTabs.count, maxTabs)
		}
		h.b.closePrivateTabs()
		quit = h.b.quit
		nTabs = len(h.b.tabs)
		privCount = h.b.privTabs.count
		if len(h.b.tabs) > 0 {
			firstPriv = h.b.tabs[0].priv
		}
	})

	if quit {
		t.Fatal("closePrivateTabs quit the browser when all maxTabs tabs were private")
	}
	if nTabs != 1 || privCount != 0 || firstPriv {
		t.Fatalf("after closePrivateTabs: nTabs=%d privCount=%d firstPriv=%v", nTabs, privCount, firstPriv)
	}
}

func TestPrivateTabAmbiguousDNSUsesPrivateProfile(t *testing.T) {
	h, prof, _ := startPrivateTabHarness(t, nil)

	regRec := &netRec{}
	privRec := &netRec{}
	prof.NetworkState().SetResolver(recResolver{regRec})

	h.call(func() {
		pt := h.b.openNewPrivateTab()
		h.b.tabProfile(pt).NetworkState().SetResolver(recResolver{privRec})
		h.b.navigateInput(pt, "intranet-private-check")
	})

	waitUntil(t, "ambiguous DNS lookup", func() bool {
		_, _, r := regRec.counts()
		_, _, p := privRec.counts()
		return r > 0 || p > 0
	})
	_, _, regLookups := regRec.counts()
	_, _, privLookups := privRec.counts()
	if regLookups != 0 {
		t.Fatalf("private tab ambiguous DNS lookup hit regular NetworkState (%d lookups)", regLookups)
	}
	if privLookups == 0 {
		t.Fatal("private tab ambiguous DNS lookup did not use private NetworkState")
	}
}

func TestPrivateTabAssistantIsolationAndNoChatPersistence(t *testing.T) {
	fm := &fakeModel{steps: []func(string) string{
		func(string) string { return fakeText("private answer about secret") },
		func(string) string { return fakeText("followup on regular tab") },
		func(string) string { return fakeText("fresh regular chat answer") },
	}}
	modelSrv := httptest.NewServer(fm)
	t.Cleanup(modelSrv.Close)

	h, prof, profDir := startPrivateTabHarness(t, nil)
	const privURL = "https://assist-secret.example/private-doc"
	const regURL = "https://assist-regular.example/public-doc"

	// Configure assistant with PrivateWindows=false (default) and SaveChats=true.
	s := assistant.Settings{
		Providers: []assistant.ProviderConfig{{
			ID:      "custom",
			Preset:  "custom",
			Name:    "Fake model",
			BaseURL: modelSrv.URL + "/v1",
			API:     assistant.APIOpenAI,
			Models:  []string{"fake-1"},
		}},
		DefaultProvider: "custom",
		SaveChats:       true,
		PrivateWindows:  false,
	}
	if err := writeAssistSettings(prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}

	var rt, pt *tab
	var ptPage *engine.Page
	var regHost *assistHost
	h.call(func() {
		rt = h.b.tabs[0]
		rt.url = regURL
		rt.title = "Public Doc"
		pt = h.b.newPrivateTab("")
		pt.url = privURL
		pt.title = "Secret Private Doc"
		ptPage = pt.page

		// Switch back to regular tab 0 and create the assistant host.
		h.b.switchTab(0)
		regHost = newAssistHost(h.b)
	})
	if regHost == nil {
		t.Fatal("expected assistHost to be initialized")
	}

	// 1. Regular assistant host (even with PrivateWindows=false) must NOT list
	//    or attach recorders to in-window private tabs.
	for _, at := range regHost.Tabs() {
		if at.URL == privURL || at.Page == ptPage {
			t.Fatalf("regular assistHost.Tabs exposed private tab: %+v", at)
		}
	}
	h.b.ag.aa.mu.Lock()
	_, attachedPriv := h.b.ag.aa.tabs[pt]
	privID := h.b.ag.aa.tabForLocked(pt).id
	regID := h.b.ag.aa.tabForLocked(rt).id
	h.b.ag.aa.mu.Unlock()
	if attachedPriv {
		t.Fatal("regular assistHost.Tabs attached recorder to in-window private tab")
	}
	if err := regHost.SelectTab(privID); err == nil {
		t.Fatal("regular assistHost.SelectTab allowed targeting a private tab")
	}
	if err := regHost.CloseTab(privID); err == nil {
		t.Fatal("regular assistHost.CloseTab allowed closing a private tab")
	}

	// 2. Enable PrivateWindows=true: private assistHost must only see private tabs,
	//    open new tabs privately, and expose private profile & downloads.
	s.PrivateWindows = true
	if err := writeAssistSettings(prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}

	var privHost *assistHost
	var privProf *profile.Profile
	var privDL *download.Manager
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(pt))
		privHost = newAssistHost(h.b)
		privProf = h.b.tabProfile(pt)
		privDL = h.b.privateTabDownloads()
	})
	for _, at := range privHost.Tabs() {
		if at.URL == regURL || at.Page == rt.page {
			t.Fatalf("private assistHost.Tabs exposed regular tab: %+v", at)
		}
	}
	if err := privHost.SelectTab(regID); err == nil {
		t.Fatal("private assistHost.SelectTab allowed targeting a regular tab")
	}
	if err := privHost.CloseTab(regID); err == nil {
		t.Fatal("private assistHost.CloseTab allowed closing a regular tab")
	}
	if got := privHost.Profile(); got != privProf || got == prof {
		t.Fatalf("private assistHost.Profile = %p, want private profile %p (regular=%p)", got, privProf, prof)
	}
	if got := privHost.Downloads(); got != privDL || got == h.b.dl.m {
		t.Fatalf("private assistHost.Downloads = %p, want private dl %p (regular=%p)", got, privDL, h.b.dl.m)
	}
	ntInfo, err := privHost.NewTab(context.Background(), "about:blank")
	if err != nil {
		t.Fatalf("private assistHost.NewTab failed: %v", err)
	}
	var openedPriv bool
	h.call(func() {
		if c := h.b.cur(); c != nil && c.page == ntInfo.Page {
			openedPriv = c.priv
		}
	})
	if !openedPriv {
		t.Fatal("private assistHost.NewTab opened a regular tab instead of a private tab")
	}

	// 3. Clicking a link in the assistant panel from a private tab must open a private tab.
	var linkTabPriv bool
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(pt))
		h.b.as.links = []linkRect{{url: "https://assist-link.example/"}}
		h.b.assistClick(assistLayout{}, "link:0", geom.Point{})
		linkTabPriv = h.b.cur() != nil && h.b.cur().priv
	})
	if !linkTabPriv {
		t.Fatal("clicking a link in assistant panel from a private tab opened a regular tab")
	}

	// 4. Chat isolation & no persistence: a turn run on a private tab must NOT be
	//    saved to disk, and switching to a regular tab gives a separate regular chat
	//    with zero private content (saving only the regular chat to disk).
	waitAssistIdle := func(wantSteps int) {
		t.Helper()
		waitUntil(t, "assistant run finished", func() bool {
			fm.mu.Lock()
			n := fm.n
			fm.mu.Unlock()
			var running bool
			h.call(func() {
				h.b.as.mu.Lock()
				running = h.b.as.running
				h.b.as.mu.Unlock()
			})
			return n >= wantSteps && !running
		})
	}
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(pt))
		h.b.assistSend(assistReq{kind: reqPlain, q: "secret-priv-prompt", shown: "secret-priv-prompt"})
	})
	waitAssistIdle(1)

	chatFile := filepath.Join(profDir, "assistant-chats.json")
	if data, err := os.ReadFile(chatFile); err == nil && len(data) > 0 {
		t.Fatalf("private-tab assistant chat persisted to disk: %s", data)
	}
	if n := assistant.OpenChatStore(profDir).Count(); n != 0 {
		t.Fatalf("ChatStore recorded %d chats after private-tab turn", n)
	}

	var regChatLenBefore int
	h.call(func() {
		h.b.switchTab(0) // back to regular tab: independent regular chat
		h.b.as.mu.Lock()
		regChatLenBefore = len(h.b.as.chat)
		h.b.as.mu.Unlock()
		h.b.assistSend(assistReq{kind: reqPlain, q: "regular-followup", shown: "regular-followup"})
	})
	if regChatLenBefore != 0 {
		t.Fatalf("regular tab saw %d private chat items after switching from private tab", regChatLenBefore)
	}
	waitAssistIdle(2)

	// 5. Closing all private tabs drops the private chat state while keeping the
	//    regular chat intact, and the saved regular chat contains zero private text.
	var privStateNilAfterClose bool
	h.call(func() {
		h.b.closePrivateTabs()
		privStateNilAfterClose = h.b.privTabs.as == nil
	})
	if !privStateNilAfterClose {
		t.Fatal("private assistant state lingered after closing all private tabs")
	}

	h.call(func() {
		h.b.assistSend(assistReq{kind: reqPlain, q: "clean-regular-prompt", shown: "clean-regular-prompt"})
	})
	waitAssistIdle(3)
	waitUntil(t, "clean regular chat saved", func() bool {
		return assistant.OpenChatStore(profDir).Count() > 0
	})
	data, err := os.ReadFile(chatFile)
	if err != nil {
		t.Fatalf("reading %s: %v", chatFile, err)
	}
	if bytes.Contains(data, []byte("secret-priv-prompt")) || bytes.Contains(data, []byte("private answer about secret")) {
		t.Fatalf("private turn leaked into saved chats file: %s", data)
	}
	if !bytes.Contains(data, []byte("clean-regular-prompt")) {
		t.Fatalf("expected clean regular prompt in saved chats file: %s", data)
	}
}

func TestPrivateTabTranslateNoAutoAndNoDiskNever(t *testing.T) {
	var hits atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(fakeText(`[]`)))
	}))
	t.Cleanup(modelSrv.Close)

	h, prof, profDir := startPrivateTabHarness(t, nil)
	s := assistant.Settings{
		Providers: []assistant.ProviderConfig{{
			ID:      "custom",
			Preset:  "custom",
			Name:    "Fake model",
			BaseURL: modelSrv.URL + "/v1",
			API:     assistant.APIOpenAI,
			Models:  []string{"fake-1"},
		}},
		DefaultProvider: "custom",
		TranslateTo:     "en",
		TranslateAutoOK: true,
		PrivateWindows:  false,
	}
	s.SetAlwaysTranslate("fr", true)
	if err := writeAssistSettings(prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}

	const privFR = "https://priv-french.example/article"
	var pt *tab
	var autoOKOff, ranOff, startManualOff bool
	h.call(func() {
		pt = h.b.newPrivateTab("")
		pt.url = privFR
		// Switch to regular tab 0 while the private tab finishes loading in the background.
		h.b.switchTab(0)
		h.b.xlGotInfo(pt, engine.TranslatePageInfo{
			Doc: 1, URL: privFR, Lang: "fr", Allowed: true, Loaded: true,
		})
		autoOKOff = h.b.xlAutoOK(pt)
		ranOff = pt.xl != nil && pt.xl.run != nil
		// Even direct xlStart on background private tab when PrivateWindows=false must refuse.
		h.b.xlStart(pt, false, nil, nil)
		startManualOff = pt.xl != nil && pt.xl.run != nil
	})
	if autoOKOff || ranOff {
		t.Fatalf("background private tab auto-translated (autoOK=%v ran=%v)", autoOKOff, ranOff)
	}
	if startManualOff {
		t.Fatal("xlStart ran on private tab even with PrivateWindows=false")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("background private tab sent %d requests to AI provider", n)
	}

	// Enable PrivateWindows=true: auto-translate must STILL be off for private tabs,
	// and "Never translate this site" must not be offered or write to prefs.json.
	s.PrivateWindows = true
	if err := writeAssistSettings(prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}
	var autoOKOn, offeredAlways, offeredNever bool
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(pt))
		autoOKOn = h.b.xlAutoOK(pt)
		// Attach a synthetic run on pt to inspect the bar state and invoke xlBarDo("never").
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		pt.xl.run = &xlRun{
			doc: 1, page: pt.page, lang: "fr", from: "French", to: "English",
			cancel: cancel, exited: make(chan struct{}), wake: make(chan struct{}, 1),
		}
		_ = ctx
		_, btns := h.b.xlBarState(pt)
		for _, bt := range btns {
			if bt.id == "always" {
				offeredAlways = true
			}
			if bt.id == "never" {
				offeredNever = true
			}
		}
		h.b.xlBarDo(pt, "never")
		pt.xl.run = nil
	})
	if autoOKOn {
		t.Fatal("xlAutoOK returned true for private tab when PrivateWindows=true")
	}
	if offeredAlways || offeredNever {
		t.Fatalf("translate bar in private tab offered always=%v never=%v, want both false", offeredAlways, offeredNever)
	}
	gotSettings := readAssistSettings(prof.Prefs())
	if gotSettings.NeverTranslates("priv-french.example") {
		t.Fatal("xlBarDo(never) in private tab wrote hostname to regular assistant settings")
	}
	prof.Flush()
	if data, err := os.ReadFile(filepath.Join(profDir, "prefs.json")); err == nil && bytes.Contains(data, []byte("priv-french.example")) {
		t.Fatalf("private hostname leaked to prefs.json on disk: %s", data)
	}
}

func TestPrivateTabCloseDownloadsUIAndRestore(t *testing.T) {
	dlDir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		switch r.URL.Path {
		case "/reg.bin":
			w.Header().Set("Content-Disposition", `attachment; filename="regular-file.bin"`)
			_, _ = w.Write([]byte("regular-bytes"))
		case "/priv.bin":
			w.Header().Set("Content-Disposition", `attachment; filename="secret-priv-file.bin"`)
			_, _ = w.Write([]byte("private-bytes"))
		}
	}))
	t.Cleanup(srv.Close)

	h, _, _ := startPrivateTabHarness(t, func(p *profile.Profile) {
		p.Prefs().Update(func(pr *profile.Prefs) { pr.DownloadDir = dlDir })
	})

	// Start a regular download on regular tab 0.
	regURL, _ := url.Parse(srv.URL + "/reg.bin")
	privURL, _ := url.Parse(srv.URL + "/priv.bin")
	h.call(func() {
		_ = h.b.dl.m.Start(download.Request{URL: regURL, UserInitiated: true})
	})
	waitUntil(t, "regular download complete", func() bool {
		var ok bool
		h.call(func() {
			for _, it := range h.b.dl.items {
				if it.Name == "regular-file.bin" && it.State == download.StateComplete {
					ok = true
				}
			}
		})
		return ok
	})
	// Clear regular unseen flag by opening/closing bubble.
	h.call(func() {
		h.b.openDownloadsBubble(false)
		h.b.closeDownloadsBubble()
	})

	// Arrange tabs as [pt0, pt1 (active), reg0] so closing pt1 switches to reg0
	// while pt0 (another private tab) stays open.
	var pt0, pt1, reg0 *tab
	h.call(func() {
		reg0 = h.b.tabs[0]
		pt0 = h.b.newPrivateTab("")
		pt1 = h.b.newPrivateTab("")
		h.b.tabs = []*tab{pt0, pt1, reg0}
		h.b.active = 1
		h.b.switchTab(1)
		pm := h.b.tabDownloads(pt1)
		_ = pm.Start(download.Request{URL: privURL, UserInitiated: true})
	})
	waitUntil(t, "private download complete", func() bool {
		var ok bool
		h.call(func() {
			for _, it := range h.b.dl.items {
				if it.Name == "secret-priv-file.bin" && it.State == download.StateComplete {
					ok = true
				}
			}
		})
		return ok
	})

	// Verify private download completion did not set the regular unseen dot,
	// and switching from private tab with prompt immediately hides the prompt.
	var regUnseenAfterPriv, promptsAfterSwitch int
	h.call(func() {
		h.b.closeDownloadsBubble()
		// Add a pending auto-download prompt on pt1.
		h.b.addTabDownloadPrompt(pt1, "https://priv-prompt.example", func(bool, bool) {})
		// Switch directly to reg0 without running downloadsTick().
		h.b.switchTab(h.b.tabIndex(reg0))
		promptsAfterSwitch = len(h.b.dl.prompts)
		if h.b.dl.unseen {
			regUnseenAfterPriv = 1
		}
		// Switch back to pt1 and open bubble before closing pt1.
		h.b.switchTab(h.b.tabIndex(pt1))
		h.b.openDownloadsBubble(false)
	})
	if promptsAfterSwitch != 0 {
		t.Fatalf("private tab download prompt stayed visible immediately after switchTab (%d prompts)", promptsAfterSwitch)
	}
	if regUnseenAfterPriv != 0 {
		t.Fatal("private download completion bled into regular unseen indicator (b.dl.unseen)")
	}

	// Case A: Close active pt1 while pt0 remains open -> active switches to reg0.
	var bubbleOpenA, hasPrivA, hasRegA bool
	h.call(func() {
		h.b.closeTab(h.b.tabIndex(pt1))
		bubbleOpenA = h.b.dl.open
		for _, it := range h.b.dl.items {
			if it.Name == "secret-priv-file.bin" {
				hasPrivA = true
			}
			if it.Name == "regular-file.bin" {
				hasRegA = true
			}
		}
	})
	if bubbleOpenA || hasPrivA || !hasRegA {
		t.Fatalf("after closing active private tab onto regular tab (with another private tab open): bubbleOpen=%v hasPriv=%v hasReg=%v",
			bubbleOpenA, hasPrivA, hasRegA)
	}

	// Case B: Switch to last remaining private tab pt0, open bubble, close pt0 ->
	// active switches to reg0 and regular downloads must be restored immediately.
	var bubbleOpenB, hasPrivB, hasRegB bool
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(pt0))
		h.b.openDownloadsBubble(false)
		h.b.closeTab(h.b.tabIndex(pt0))
		bubbleOpenB = h.b.dl.open
		for _, it := range h.b.dl.items {
			if it.Name == "secret-priv-file.bin" {
				hasPrivB = true
			}
			if it.Name == "regular-file.bin" {
				hasRegB = true
			}
		}
	})
	if bubbleOpenB || hasPrivB || !hasRegB {
		t.Fatalf("after closing last active private tab onto regular tab: bubbleOpen=%v hasPriv=%v hasReg=%v",
			bubbleOpenB, hasPrivB, hasRegB)
	}
}

func TestPrivateTabPublishDownloadsNoGoroutineLeak(t *testing.T) {
	oldHas := hasSharedDownloads
	oldPub := publishDownloadFn
	hasSharedDownloads = func() bool { return true }
	publishDownloadFn = func(path, name, mime string) error { return nil }
	t.Cleanup(func() {
		hasSharedDownloads = oldHas
		publishDownloadFn = oldPub
	})

	h, _, _ := startPrivateTabHarness(t, nil)

	// Warm up one cycle so one-time runtime/profile goroutines are settled.
	h.call(func() {
		pt := h.b.newPrivateTab("")
		_ = h.b.privateTabDownloads()
		h.b.closeTab(h.b.tabIndex(pt))
	})
	time.Sleep(50 * time.Millisecond)
	runtime.GC()
	base := runtime.NumGoroutine()

	const cycles = 12
	for i := 0; i < cycles; i++ {
		h.call(func() {
			pt := h.b.newPrivateTab("")
			_ = h.b.privateTabDownloads()
			h.b.closeTab(h.b.tabIndex(pt))
		})
	}
	waitUntil(t, "publishDownloads goroutines exit", func() bool {
		return runtime.NumGoroutine() <= base+3
	})
}

func TestPrivateTabSavePageAndPrintNoPrivateURLMark(t *testing.T) {
	dlDir := t.TempDir()
	h, _, _ := startPrivateTabHarness(t, func(p *profile.Profile) {
		p.Prefs().Update(func(pr *profile.Prefs) { pr.DownloadDir = dlDir })
	})

	var markMu sync.Mutex
	var marks [][2]string
	oldMark := markSavedFromWeb
	oldBackend := savePageBackendFor
	markSavedFromWeb = func(path, src string) {
		markMu.Lock()
		marks = append(marks, [2]string{path, src})
		markMu.Unlock()
	}
	savePageBackendFor = func(*tab) savePageBackend {
		return &privTabBlockingSaveBackend{
			started: make(chan struct{}),
			release: func() chan struct{} { ch := make(chan struct{}); close(ch); return ch }(),
		}
	}
	t.Cleanup(func() {
		markSavedFromWeb = oldMark
		savePageBackendFor = oldBackend
	})

	const privURL = "https://secret-save.example/private"
	const regURL = "https://public-save.example/public"

	// 1. Save page as (HTML only) from private tab -> markSavedFromWeb must get empty src.
	privHTML := filepath.Join(dlDir, "priv-page.html")
	h.call(func() {
		pt := h.b.newPrivateTab("")
		pt.url = privURL
		savePageLast = 2 // HTML only
		h.b.savePageAs(pt)
		if h.b.dl.save == nil {
			t.Fatal("savePageAs dialog did not open")
		}
		h.b.dl.save.setField(privHTML)
		h.b.saveDialogAccept()
	})
	waitUntil(t, "private savePageAs marked", func() bool {
		markMu.Lock()
		defer markMu.Unlock()
		return len(marks) >= 1
	})

	// 2. Save as PDF from private tab -> markSavedFromWeb must get empty src.
	privPDF := filepath.Join(dlDir, "priv-quick.pdf")
	h.call(func() {
		pt := h.b.cur()
		pt.url = privURL
		h.b.saveAsPDF(pt)
	})
	waitUntil(t, "private saveAsPDF dialog", func() bool {
		var open bool
		h.call(func() { open = h.b.dl.save != nil })
		return open
	})
	h.call(func() {
		h.b.dl.save.setField(privPDF)
		h.b.saveDialogAccept()
	})
	waitUntil(t, "private saveAsPDF marked", func() bool {
		markMu.Lock()
		defer markMu.Unlock()
		return len(marks) >= 2
	})

	// 3. Print preview Save as PDF (askPrintPath) from private tab -> empty src.
	privPrintPDF := filepath.Join(dlDir, "priv-print.pdf")
	h.call(func() {
		pt := h.b.cur()
		pt.url = privURL
		pp := &printPreview{saving: true}
		pt.print = pp
		h.b.askPrintPath(pt, pp, dlDir, "priv-print.pdf", []byte("%PDF-1.4\n"))
		if h.b.dl.save == nil {
			t.Fatal("askPrintPath dialog did not open")
		}
		h.b.dl.save.setField(privPrintPDF)
		h.b.saveDialogAccept()
	})
	waitUntil(t, "private askPrintPath marked", func() bool {
		markMu.Lock()
		defer markMu.Unlock()
		return len(marks) >= 3
	})

	// 4. Regular tab Save page as -> still records the public URL.
	regHTML := filepath.Join(dlDir, "reg-page.html")
	h.call(func() {
		h.b.switchTab(0)
		rt := h.b.cur()
		rt.url = regURL
		savePageLast = 2
		h.b.savePageAs(rt)
		if h.b.dl.save == nil {
			t.Fatal("regular savePageAs dialog did not open")
		}
		h.b.dl.save.setField(regHTML)
		h.b.saveDialogAccept()
	})
	waitUntil(t, "regular savePageAs marked", func() bool {
		markMu.Lock()
		defer markMu.Unlock()
		return len(marks) >= 4
	})

	markMu.Lock()
	defer markMu.Unlock()
	for i := 0; i < 3; i++ {
		if marks[i][1] != "" {
			t.Errorf("private save #%d (%s) leaked URL %q to markSavedFromWeb", i, marks[i][0], marks[i][1])
		}
	}
	if marks[3][1] != regURL {
		t.Errorf("regular save (%s) marked with %q, want %q", marks[3][0], marks[3][1], regURL)
	}
}

func TestPrivateTabAuditIsolation(t *testing.T) {
	const regHistURL = "https://regular-history-only.example/page"
	const regOpenURL = "https://regular-open-only.example/page"
	h, prof, _ := startPrivateTabHarness(t, func(p *profile.Profile) {
		p.History().Add(regHistURL, "Regular History Only", time.Now())
		_, _ = p.Bookmarks().Add("https://bm-test.example/a", "BM A")
		p.Flush()
	})

	var (
		privSuggs        []suggestItem
		histTabPriv      bool
		settingsTabPriv  bool
		bmNewTabPriv     bool
		rightTabPriv     bool
		regFindPrefill   string
		regSpellStillNew bool
	)
	h.call(func() {
		rt := h.b.tabs[0]
		rt.url = regOpenURL
		rt.title = "Regular Open Only"

		pt := h.b.newPrivateTab("")
		pt.url = "https://private-web.example/"
		pt.title = "Private Web"

		// 1. Suggestions in private tab must not pull regular profile history or regular open tabs.
		privSuggs = h.b.buildSuggestions("regular-")

		// 2. Find in page in private tab must not pollute b.fx.lastFind on regular tabs.
		h.b.openFindBar()
		pf := h.b.findOf(pt)
		pf.field.set("top-secret-find-needle")
		h.b.runFind(pt, pf, false, false)
		h.b.switchTab(0)
		h.b.openFindBar()
		regFindPrefill = h.b.findOf(rt).field.text()

		// 3. Spellcheck Ignore in private tab must not mutate the regular spell manager.
		h.b.switchTab(h.b.tabIndex(pt))
		_ = h.b.spellManager()
		for _, e := range h.b.pageMenuEntries(pt, engine.ContextMenu{Misspelled: "privsecretword"}) {
			if e.label == "Ignore" && e.act != nil {
				e.act()
			}
		}
		if h.b.spell.m != nil {
			regSpellStillNew = h.b.spell.m.IgnoreWord("privsecretword")
		}

		// 4. openInternal("about:history") and openSettings("about:settings") from private tab stay private.
		h.b.switchTab(h.b.tabIndex(pt))
		h.b.openInternal("about:history")
		histTabPriv = h.b.cur() != nil && h.b.cur().priv

		h.b.switchTab(h.b.tabIndex(pt))
		h.b.openSettings("about:settings")
		settingsTabPriv = h.b.cur() != nil && h.b.cur().priv

		// 5. openBookmark(newTab=true) and newTabRightOf from private tab stay private.
		h.b.switchTab(h.b.tabIndex(pt))
		if bm, ok := prof.Bookmarks().Find("https://bm-test.example/a"); ok {
			before := len(h.b.tabs)
			h.b.openBookmark(bm.ID, true)
			if len(h.b.tabs) > before {
				bmNewTabPriv = h.b.tabs[len(h.b.tabs)-1].priv
			}
		}
		h.b.switchTab(h.b.tabIndex(pt))
		h.b.newTabRightOf(pt)
		rightTabPriv = h.b.cur() != nil && h.b.cur().priv
	})

	for _, it := range privSuggs {
		if it.kind == sHistory && it.url == regHistURL {
			t.Errorf("private tab suggestions exposed regular profile history: %+v", it)
		}
		if it.kind == sTab && it.url == regOpenURL {
			t.Errorf("private tab suggestions exposed regular open tab: %+v", it)
		}
	}
	if regFindPrefill == "top-secret-find-needle" {
		t.Fatalf("private tab find query leaked into regular tab find bar: %q", regFindPrefill)
	}
	if !regSpellStillNew {
		t.Fatal("private tab spellcheck Ignore polluted regular profile spell manager")
	}
	if !histTabPriv {
		t.Fatal("openInternal(about:history) from private tab opened a regular tab")
	}
	if !settingsTabPriv {
		t.Fatal("openSettings(about:settings) from private tab opened a regular tab")
	}
	if !bmNewTabPriv {
		t.Fatal("openBookmark(newTab=true) from private tab opened a regular tab")
	}
	if !rightTabPriv {
		t.Fatal("newTabRightOf on private tab opened a regular tab")
	}
}

// TestPrivateTabConflictSecurityInvariants verifies the combined security and
// private-tab isolation invariants across ui/downloads.go, ui/savepage.go, and
// ui/printsave.go:
//  1. Private-tab downloads bubble enforces permInputDelay (dlActionEarly) before
//     routing actions to the private download manager.
//  2. Saving a blob: page from a private tab still marks the file via
//     shellMarkFromWeb with an empty URL and attributes the saved file only to
//     the private download manager even after switching to a regular tab.
//  3. Print-preview Save as PDF (askPrintPath) from a private tab marks via
//     shellMarkFromWeb with an empty URL and attributes the file only to the
//     private download manager.
func TestPrivateTabConflictSecurityInvariants(t *testing.T) {
	oldSys := systemFileDialogs
	systemFileDialogs = false
	t.Cleanup(func() { systemFileDialogs = oldSys })

	dlDir := t.TempDir()
	h, prof, _ := startPrivateTabHarness(t, func(p *profile.Profile) {
		p.Prefs().Update(func(pr *profile.Prefs) { pr.DownloadDir = dlDir })
	})

	// 1. Private-tab downloadsAction enforces dlActionEarly before acting on pm.
	var earlyAllowed, lateAllowed bool
	var pt *tab
	var pm *download.Manager
	h.call(func() {
		pt = h.b.newPrivateTab("")
		pt.url = "https://priv-dl-delay.example/"
		pm = h.b.tabDownloads(pt)
		h.b.addTabDownloadPrompt(pt, "https://priv-dl-delay.example", func(allow, user bool) {
			if allow {
				earlyAllowed = true
			}
		})
		// Within permInputDelay, Allow must be rejected.
		h.b.downloadsAction("prompt:0:allow")
		if !earlyAllowed && len(h.b.dl.prompts) == 1 {
			h.b.dl.opened = time.Now().Add(-permInputDelay - time.Second)
			h.b.dl.prompts[0].decide = func(allow, user bool) {
				if allow {
					lateAllowed = true
				}
			}
			h.b.downloadsAction("prompt:0:allow")
		}
	})
	if earlyAllowed {
		t.Fatal("private tab downloadsAction accepted Allow within permInputDelay")
	}
	if !lateAllowed {
		t.Fatal("private tab downloadsAction did not accept Allow after permInputDelay")
	}

	// Capture real shellMarkFromWeb calls (through markSavedFromWeb).
	type motwCall struct{ path, src, ref string }
	var motwMu sync.Mutex
	var motwCalls []motwCall
	oldShellMark := shellMarkFromWeb
	shellMarkFromWeb = func(path, src, ref string) error {
		motwMu.Lock()
		motwCalls = append(motwCalls, motwCall{path, src, ref})
		motwMu.Unlock()
		return nil
	}
	t.Cleanup(func() { shellMarkFromWeb = oldShellMark })

	// 2. blob: page saved from private tab, switched to regular tab while in flight.
	blk := &privTabBlockingSaveBackend{started: make(chan struct{}), release: make(chan struct{})}
	oldBackend := savePageBackendFor
	savePageBackendFor = func(*tab) savePageBackend { return blk }
	t.Cleanup(func() { savePageBackendFor = oldBackend })

	blobPath := filepath.Join(dlDir, "priv-blob.html")
	h.call(func() {
		pt.url = "blob:https://secret-blob.example/1234"
		h.b.switchTab(h.b.tabIndex(pt))
		savePageLast = 2 // HTML only
		h.b.savePageAs(pt)
		if h.b.dl.save == nil {
			t.Fatal("savePageAs dialog did not open")
		}
		h.b.dl.save.setField(blobPath)
		h.b.saveDialogAccept()
	})
	<-blk.started
	h.call(func() { h.b.switchTab(0) })
	close(blk.release)

	waitUntil(t, "private blob save marked and attributed", func() bool {
		motwMu.Lock()
		n := len(motwCalls)
		motwMu.Unlock()
		if n < 1 {
			return false
		}
		for _, it := range pm.List() {
			if it.Path == blobPath {
				return true
			}
		}
		return false
	})

	// 3. askPrintPath for private tab while regular tab is active.
	pdfPath := filepath.Join(dlDir, "priv-preview.pdf")
	h.call(func() {
		pt.url = "https://secret-print.example/doc"
		h.b.switchTab(0)
		pp := &printPreview{saving: true}
		pt.print = pp
		h.b.askPrintPath(pt, pp, dlDir, "priv-preview.pdf", []byte("%PDF-1.4\n"))
		if h.b.dl.save == nil {
			t.Fatal("askPrintPath dialog did not open")
		}
		h.b.dl.save.setField(pdfPath)
		h.b.saveDialogAccept()
	})
	waitUntil(t, "private print PDF marked and attributed", func() bool {
		motwMu.Lock()
		n := len(motwCalls)
		motwMu.Unlock()
		if n < 2 {
			return false
		}
		for _, it := range pm.List() {
			if it.Path == pdfPath {
				return true
			}
		}
		return false
	})

	motwMu.Lock()
	defer motwMu.Unlock()
	if len(motwCalls) != 2 {
		t.Fatalf("shellMarkFromWeb calls = %+v, want 2", motwCalls)
	}
	for i, c := range motwCalls {
		if c.src != "" || c.ref != "" {
			t.Errorf("shellMarkFromWeb[%d] = %+v, want empty src and ref", i, c)
		}
	}
	for _, it := range h.b.dl.m.List() {
		if it.Path == blobPath || it.Path == pdfPath {
			t.Fatalf("private saved file leaked into regular download manager: %+v", it)
		}
	}
	if raw := prof.DownloadHistory().Load(); bytes.Contains(raw, []byte("priv-blob.html")) || bytes.Contains(raw, []byte("priv-preview.pdf")) {
		t.Fatalf("private saved file leaked into regular download history on disk: %s", raw)
	}
}

// TestPrivateTabAssistantNoAuditLeakAndChatIsolation verifies HIGH-1:
//  1. Running the AI assistant in an in-window private tab (Summarize page /
//     browser tools) never writes private URLs to regular agentApp.audits or
//     registers private sessions on the regular agentApp.
//  2. Private-tab and regular-tab assistant chats, conversations and panel
//     visibility are strictly isolated so switching to a regular tab never
//     shows private chat content (preserving FLAG_SECURE semantics) and never
//     reuses private conversation context against regular browser tools.
func TestPrivateTabAssistantNoAuditLeakAndChatIsolation(t *testing.T) {
	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><head><title>Secret Medical Page</title></head><body><p>top-secret-diagnosis-xyz</p></body>`))
	}))
	t.Cleanup(pageSrv.Close)

	var reqMu sync.Mutex
	var reqBodies []string
	fm := &fakeModel{steps: []func(string) string{
		func(body string) string {
			reqMu.Lock()
			reqBodies = append(reqBodies, body)
			reqMu.Unlock()
			return fakeToolCall("c1", "browser_tabs", `{}`)
		},
		func(body string) string {
			reqMu.Lock()
			reqBodies = append(reqBodies, body)
			reqMu.Unlock()
			return fakeText("private summary of top-secret-diagnosis-xyz")
		},
		func(body string) string {
			reqMu.Lock()
			reqBodies = append(reqBodies, body)
			reqMu.Unlock()
			return fakeText("clean regular answer")
		},
	}}
	modelSrv := httptest.NewServer(fm)
	t.Cleanup(modelSrv.Close)

	h, prof, profDir := startPrivateTabHarness(t, nil)
	s := assistant.Settings{
		Providers: []assistant.ProviderConfig{{
			ID:      "custom",
			Preset:  "custom",
			Name:    "Fake model",
			BaseURL: modelSrv.URL + "/v1",
			API:     assistant.APIOpenAI,
			Models:  []string{"fake-1"},
		}},
		DefaultProvider:  "custom",
		SaveChats:        true,
		PrivateWindows:   true,
		ActWithoutAsking: true, // allow read-only tool call without confirmation
	}
	if err := writeAssistSettings(prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}

	var pt *tab
	h.call(func() {
		pt = h.b.openNewPrivateTab()
		h.b.navigateInput(pt, pageSrv.URL+"/patient-chart")
	})
	waitUntil(t, "private page loaded", func() bool {
		var ok bool
		h.call(func() { ok = pt.title == "Secret Medical Page" && strings.HasPrefix(pt.url, pageSrv.URL) })
		return ok
	})

	waitAssistIdle := func(wantSteps int) {
		t.Helper()
		waitUntil(t, "assistant run finished", func() bool {
			fm.mu.Lock()
			n := fm.n
			fm.mu.Unlock()
			var running bool
			h.call(func() {
				h.b.as.mu.Lock()
				running = h.b.as.running
				h.b.as.mu.Unlock()
			})
			return n >= wantSteps && !running
		})
	}

	// 1. Open assistant on private tab and invoke Summarize page (triggers
	//    PageContext -> OnHelperAudit and browser_tabs -> OnAudit + OnActing).
	h.call(func() {
		h.b.setAssistOpen(true)
		h.b.assistSend(assistReq{kind: reqPage})
	})
	waitAssistIdle(2)

	// Regular agentApp must have ZERO audit entries or sessions from the private run.
	if audits := h.b.ag.aa.audit(100); len(audits) != 0 {
		t.Fatalf("private assistant run leaked %d entries into regular agentApp.audits: %+v", len(audits), audits)
	}
	if st := h.b.ag.aa.status(); len(st.sessions) != 0 {
		t.Fatalf("private assistant run leaked sessions into regular agentApp: %+v", st.sessions)
	}

	// 2. Switch to regular tab 0 while the private tab remains open:
	//    the panel must not show private chat content or reuse the private conversation.
	var regOpen bool
	var regChatLen int
	var regHasConv bool
	h.call(func() {
		h.b.switchTab(0)
		regOpen = h.b.as.open
		h.b.as.mu.Lock()
		regChatLen = len(h.b.as.chat)
		regHasConv = h.b.as.conv != nil && len(h.b.as.conv.Messages) > 0
		h.b.as.mu.Unlock()
	})
	if regOpen {
		t.Fatal("private assistant panel stayed open when switching to regular tab (FLAG_SECURE gap)")
	}
	if regChatLen != 0 || regHasConv {
		t.Fatalf("private chat bled onto regular tab: chatLen=%d hasConv=%v", regChatLen, regHasConv)
	}

	// Send a message on the regular tab: model request must NOT contain private content.
	h.call(func() {
		h.b.setAssistOpen(true)
		h.b.assistSend(assistReq{kind: reqPlain, q: "hello regular", shown: "hello regular"})
	})
	waitAssistIdle(3)

	reqMu.Lock()
	var regReqBody string
	if len(reqBodies) >= 3 {
		regReqBody = reqBodies[2]
	}
	reqMu.Unlock()
	if strings.Contains(regReqBody, "Secret Medical Page") || strings.Contains(regReqBody, "top-secret-diagnosis-xyz") || strings.Contains(regReqBody, "private summary") {
		t.Fatalf("regular assistant turn received private conversation context: %s", regReqBody)
	}

	// 3. Switch back to private tab: private chat is still intact; closing all private
	//    tabs clears the private chat without affecting the regular chat or saving private text.
	var privChatLen, regChatAfterClose int
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(pt))
		h.b.as.mu.Lock()
		privChatLen = len(h.b.as.chat)
		h.b.as.mu.Unlock()
		h.b.closePrivateTabs()
		h.b.as.mu.Lock()
		regChatAfterClose = len(h.b.as.chat)
		h.b.as.mu.Unlock()
	})
	if privChatLen == 0 {
		t.Fatal("private tab lost its chat while private tab remained open")
	}
	if regChatAfterClose == 0 {
		t.Fatal("closing private tabs wiped the regular tab's independent chat")
	}
	waitUntil(t, "regular chat saved", func() bool {
		return assistant.OpenChatStore(profDir).Count() > 0
	})
	data, err := os.ReadFile(filepath.Join(profDir, "assistant-chats.json"))
	if err != nil {
		t.Fatalf("reading assistant-chats.json: %v", err)
	}
	if bytes.Contains(data, []byte("Secret Medical Page")) || bytes.Contains(data, []byte("top-secret-diagnosis-xyz")) {
		t.Fatalf("private assistant content leaked into assistant-chats.json: %s", data)
	}
}

// TestPrivateTabAssistantConcurrentSwitchNoCrossWrite verifies that a private
// assistant run finishing while the user has switched to a regular tab writes
// only to the private assistWin and never races with or leaks into the regular chat.
func TestPrivateTabAssistantConcurrentSwitchNoCrossWrite(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	fm := &fakeModel{steps: []func(string) string{
		func(string) string {
			close(started)
			<-release
			return fakeText("late-private-stream-reply")
		},
	}}
	modelSrv := httptest.NewServer(fm)
	t.Cleanup(modelSrv.Close)

	h, prof, _ := startPrivateTabHarness(t, nil)
	s := assistant.Settings{
		Providers: []assistant.ProviderConfig{{
			ID:      "custom",
			Preset:  "custom",
			Name:    "Fake model",
			BaseURL: modelSrv.URL + "/v1",
			API:     assistant.APIOpenAI,
			Models:  []string{"fake-1"},
		}},
		DefaultProvider: "custom",
		PrivateWindows:  true,
	}
	if err := writeAssistSettings(prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}

	var pt *tab
	h.call(func() {
		pt = h.b.openNewPrivateTab()
		h.b.setAssistOpen(true)
		h.b.assistSend(assistReq{kind: reqPlain, q: "slow-private-q", shown: "slow-private-q"})
	})
	<-started

	// Switch to regular tab 0 while the private run is still in flight, then let it finish.
	h.call(func() { h.b.switchTab(0) })
	close(release)

	waitUntil(t, "background private assistant run finished", func() bool {
		var done bool
		h.call(func() {
			if pas := h.b.privTabs.as; pas != nil {
				pas.mu.Lock()
				done = !pas.running && len(pas.chat) >= 2
				pas.mu.Unlock()
			}
		})
		return done
	})

	var regLen, privLen int
	var privHasReply bool
	h.call(func() {
		h.b.asReg.mu.Lock()
		regLen = len(h.b.asReg.chat)
		h.b.asReg.mu.Unlock()
		if pas := h.b.privTabs.as; pas != nil {
			pas.mu.Lock()
			privLen = len(pas.chat)
			for _, it := range pas.chat {
				if strings.Contains(it.text, "late-private-stream-reply") {
					privHasReply = true
				}
			}
			pas.mu.Unlock()
		}
		_ = pt
	})
	if regLen != 0 {
		t.Fatalf("background private run wrote %d items into regular chat", regLen)
	}
	if privLen < 2 || !privHasReply {
		t.Fatalf("background private run did not record reply in private chat (len=%d hasReply=%v)", privLen, privHasReply)
	}
}

// TestPrivateTabNoContainerMenusOrDiskLeak verifies HIGH-2:
// container menus ("Open link in container", "Reopen in container",
// "Always open <site> in") must never appear on in-window private tabs,
// and reopenInContainer must refuse private tabs.
func TestPrivateTabNoContainerMenusOrDiskLeak(t *testing.T) {
	h, prof, profDir := startPrivateTabHarness(t, nil)

	const privHost = "secret-bank.example"
	const privURL = "https://" + privHost + "/account"
	var pt *tab
	var pageEntries, tabEntries []menuEntry
	var stillPriv bool
	var tabCountAfter int
	h.call(func() {
		pt = h.b.newPrivateTab("")
		pt.url = privURL
		pt.title = "Secret Bank"

		pageEntries = h.b.pageMenuEntries(pt, engine.ContextMenu{
			LinkURL:  "https://" + privHost + "/transfer",
			PageURL:  privURL,
			FrameURL: privURL,
		})
		tabEntries = h.b.tabMenuEntries(pt)

		before := len(h.b.tabs)
		h.b.reopenInContainer(pt, "work")
		tabCountAfter = len(h.b.tabs) - before
		stillPriv = h.b.tabIndex(pt) >= 0 && pt.priv && pt.ctr.id == ""
	})

	for _, e := range pageEntries {
		if strings.Contains(strings.ToLower(e.label), "container") {
			t.Fatalf("pageMenuEntries exposed container action %q on private tab", e.label)
		}
	}
	for _, e := range tabEntries {
		if strings.Contains(strings.ToLower(e.label), "container") || strings.Contains(e.label, privHost) {
			t.Fatalf("tabMenuEntries exposed container action %q on private tab", e.label)
		}
	}
	if !stillPriv || tabCountAfter != 0 {
		t.Fatalf("reopenInContainer mutated private tab: stillPriv=%v deltaTabs=%d", stillPriv, tabCountAfter)
	}
	u, _ := url.Parse(privURL)
	if assigned := prof.Containers().AssignedTo(u); assigned != "" {
		t.Fatalf("private site was assigned to container %q", assigned)
	}
	if data, err := os.ReadFile(filepath.Join(profDir, "containers.json")); err == nil && bytes.Contains(data, []byte(privHost)) {
		t.Fatalf("private host leaked to containers.json: %s", data)
	}
}

// TestPrivateTabShieldPauseIsolatedFromRegular verifies MEDIUM-1:
// "Pause everywhere" in a private tab's shield popup must pause only the
// private content blocker, leaving the regular blocker active.
func TestPrivateTabShieldPauseIsolatedFromRegular(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>Shield Pause</title><body>hi</body>`))
	}))
	t.Cleanup(srv.Close)

	h, _, _ := startPrivateTabHarness(t, nil)
	regSvc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n"})
	t.Cleanup(func() { regSvc.Close() })
	h.call(func() { h.b.loader.Blocker = regSvc })

	var pt, rt *tab
	h.call(func() {
		rt = h.b.tabs[0]
		h.b.navigateInput(rt, srv.URL+"/reg")
		pt = h.b.openNewPrivateTab()
		h.b.navigateInput(pt, srv.URL+"/priv")
	})
	waitUntil(t, "both pages loaded", func() bool {
		var ok bool
		h.call(func() {
			_, _, ra := rt.page.ContentBlocking()
			_, _, pa := pt.page.ContentBlocking()
			ok = rt.title == "Shield Pause" && pt.title == "Shield Pause" && ra && pa
		})
		return ok
	})

	var privSvc *contentblock.Service
	var privHasResume, regHasPause bool
	h.call(func() {
		privSvc, _ = h.b.tabLoader(pt).Blocker.(*contentblock.Service)
		h.b.pop.tab = pt
		h.b.pop.url = pt.url
		for _, it := range h.b.shieldItems() {
			if it.id == "cbpause" && it.act != nil {
				it.act()
			}
		}
		h.b.pop.tab = pt
		h.b.pop.url = pt.url
		for _, it := range h.b.shieldItems() {
			if it.id == "cbresume" {
				privHasResume = true
			}
		}
		h.b.pop.tab = rt
		h.b.pop.url = rt.url
		for _, it := range h.b.shieldItems() {
			if it.id == "cbpause" {
				regHasPause = true
			}
		}
	})
	if privSvc == nil || privSvc == regSvc {
		t.Fatalf("expected distinct private contentblock.Service (priv=%p reg=%p)", privSvc, regSvc)
	}
	if p, _ := privSvc.Paused(); !p {
		t.Fatal("pausing from private tab shield did not pause the private content blocker")
	}
	if p, _ := regSvc.Paused(); p {
		t.Fatal("pausing from private tab shield paused the regular content blocker")
	}
	if !privHasResume {
		t.Fatal("private tab shield popup did not show Resume after pausing")
	}
	if !regHasPause {
		t.Fatal("regular tab shield popup wrongly showed paused state after private tab pause")
	}
}

// TestPrivateTabAndroidTaskTitleRedacted verifies MEDIUM-2:
// on single-window platforms (Android), active private tab page titles
// must not be passed to Window.SetTitle (which feeds Recent Apps TaskDescription).
func TestPrivateTabAndroidTaskTitleRedacted(t *testing.T) {
	prevSingle := singleWindowPlatform
	singleWindowPlatform = func() bool { return true }
	t.Cleanup(func() { singleWindowPlatform = prevSingle })

	const secretTitle = "Confidential Private Page Title"
	const publicTitle = "Public Regular Page Title"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/private" {
			_, _ = w.Write([]byte(`<!doctype html><head><title>` + secretTitle + `</title></head><body>secret</body>`))
			return
		}
		_, _ = w.Write([]byte(`<!doctype html><head><title>` + publicTitle + `</title></head><body>public</body>`))
	}))
	t.Cleanup(srv.Close)

	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })

	sw := &syncWin{Window: headless.New(720, 1280), ev: make(chan platform.Event)}
	win := &secureTouchWin{syncWin: sw, scale: 2}
	h := &bh{t: t, win: sw, done: make(chan error, 1)}
	cfg := Config{Profile: prof, Window: win, Width: 720, Height: 1280, Quiet: true}
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)

	h.call(func() {
		h.b.navigateInput(h.b.tabs[0], srv.URL+"/public")
	})
	waitUntil(t, "regular page title set", func() bool {
		var ok bool
		h.call(func() {
			if h.b.tabs[0].title == publicTitle {
				h.b.render()
				ok = true
			}
		})
		return ok
	})
	if got := win.lastTitle(); !strings.Contains(got, publicTitle) {
		t.Fatalf("regular tab title = %q, want containing %q", got, publicTitle)
	}

	var pt *tab
	h.call(func() {
		pt = h.b.newPrivateTab("")
		h.b.navigateInput(pt, srv.URL+"/private")
	})
	waitUntil(t, "private page loaded", func() bool {
		var ok bool
		h.call(func() {
			if pt.title == secretTitle {
				h.b.render()
				ok = true
			}
		})
		return ok
	})
	if got := win.lastTitle(); strings.Contains(got, secretTitle) {
		t.Fatalf("private tab page title leaked to Window.SetTitle: %q", got)
	}
	if got := win.lastTitle(); !strings.Contains(got, "Private") {
		t.Fatalf("private tab generic Window.SetTitle = %q, want Private indicator", got)
	}

	// Switching back to regular tab restores the regular title, and back to private redacts again.
	h.call(func() {
		h.b.switchTab(0)
		h.b.render()
	})
	if got := win.lastTitle(); !strings.Contains(got, publicTitle) {
		t.Fatalf("regular tab title after switch = %q, want containing %q", got, publicTitle)
	}
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(pt))
		h.b.render()
	})
	if got := win.lastTitle(); strings.Contains(got, secretTitle) {
		t.Fatalf("private tab title leaked after switching back: %q", got)
	}
}

// TestPrivateTabTabletChromeAndSecureFlag verifies LOW-1:
// on Android tablet layout (singleWindowPlatform() && !phoneLayout()),
// menuItems() offers "New private tab", Ctrl+Shift+N opens a private tab,
// and FLAG_SECURE stays active while any private tab is visible in the tab strip.
func TestPrivateTabTabletChromeAndSecureFlag(t *testing.T) {
	prevSingle := singleWindowPlatform
	singleWindowPlatform = func() bool { return true }
	t.Cleanup(func() { singleWindowPlatform = prevSingle })

	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })

	// 2048x1400 at scale 2 = 1024x700dp -> tablet layout (!phoneLayout()).
	sw := &syncWin{Window: headless.New(2048, 1400), ev: make(chan platform.Event)}
	win := &secureTouchWin{syncWin: sw, scale: 2}
	h := &bh{t: t, win: sw, done: make(chan error, 1)}
	cfg := Config{Profile: prof, Window: win, Width: 2048, Height: 1400, Quiet: true}
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)

	var isPhone, hasNewPriv bool
	h.call(func() {
		isPhone = h.b.phoneLayout()
		for _, it := range h.b.menuItems() {
			if it.id == "newprivate" {
				hasNewPriv = true
			}
		}
	})
	if isPhone {
		t.Fatal("expected tablet layout (!phoneLayout()) on 1024x700dp window")
	}
	if !hasNewPriv {
		t.Fatal("New private tab missing from tablet menuItems()")
	}

	// Ctrl+Shift+N opens an in-window private tab on single-window platforms.
	var pt *tab
	h.call(func() {
		h.b.tabShortcut(platform.KeyEvent{Key: "N", Mods: platform.ModCtrl | platform.ModShift, Down: true})
		pt = h.b.cur()
	})
	if pt == nil || !pt.priv {
		t.Fatal("Ctrl+Shift+N did not open a private tab in tablet layout")
	}
	if !win.isSecure() {
		t.Fatal("FLAG_SECURE not set on active private tab in tablet layout")
	}

	// Switching to regular tab 0 while pt remains in the visible tablet tab strip
	// must keep FLAG_SECURE on; closing pt clears it.
	h.call(func() {
		h.b.switchTab(0)
		h.b.render()
	})
	if !win.isSecure() {
		t.Fatal("FLAG_SECURE dropped in tablet layout while private tab remained visible in tab strip")
	}
	h.call(func() {
		h.b.closeTab(h.b.tabIndex(pt))
	})
	if win.isSecure() {
		t.Fatal("FLAG_SECURE stayed on after last private tab closed in tablet layout")
	}
}

// TestPrivateTabDownloadsCloseNoLazyInitAndCacheProtected verifies LOW-2 & LOW-3:
// dlTabClosed on a private tab when b.privTabs.dl == nil must not lazily create
// b.privTabs.dl, and privateTabDownloads protects profile.DefaultCacheDir().
func TestPrivateTabDownloadsCloseNoLazyInitAndCacheProtected(t *testing.T) {
	h, _, _ := startPrivateTabHarness(t, nil)

	var dlAfterClose *download.Manager
	var cacheBlocked bool
	h.call(func() {
		pt1 := h.b.newPrivateTab("")
		_ = h.b.newPrivateTab("")
		// Simulate no active private download manager when dlTabClosed runs.
		if h.b.privTabs.dlStop != nil {
			h.b.privTabs.dlStop()
			h.b.privTabs.dlStop = nil
		}
		if h.b.privTabs.dl != nil {
			h.b.privTabs.dl.Close()
			h.b.privTabs.dl = nil
		}
		h.b.dlTabClosed(pt1)
		dlAfterClose = h.b.privTabs.dl
	})
	if dlAfterClose != nil {
		t.Fatal("dlTabClosed on a private tab lazily allocated b.privTabs.dl")
	}

	// Point XDG_CACHE_HOME at a temp dir so even a failing pre-fix run never
	// writes outside t.TempDir().
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cacheDir, err := profile.DefaultCacheDir()
	if err != nil {
		t.Skipf("no DefaultCacheDir on this platform: %v", err)
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="cache-blocked.txt"`)
		_, _ = w.Write([]byte("should-not-land-in-cache"))
	}))
	t.Cleanup(srv.Close)

	var pm *download.Manager
	h.call(func() {
		pt := h.b.cur()
		h.b.tabProfile(pt).Prefs().Update(func(pr *profile.Prefs) { pr.DownloadDir = cacheDir })
		pm = h.b.privateTabDownloads()
	})
	u, _ := url.Parse(srv.URL + "/file.txt")
	_ = pm.Start(download.Request{
		URL:           u,
		UserInitiated: true,
	})
	waitUntil(t, "protected cache dir download finished", func() bool {
		for _, it := range pm.List() {
			if it.State == download.StateFailed {
				cacheBlocked = true
				return true
			}
			if it.State == download.StateComplete || it.State == download.StateCancelled {
				return true
			}
		}
		return false
	})
	if !cacheBlocked {
		t.Fatalf("privateTabDownloads did not reject download into DefaultCacheDir %q", cacheDir)
	}
}

// TestPrivateTabAssistantSaveChatConcurrentRace verifies MEDIUM-1:
// a regular assistant run finishing with SaveChats:true (calling assistSaveChat
// on the run goroutine) must not race with the UI goroutine allocating or
// clearing b.privTabs.as as private tabs open and close.
func TestPrivateTabAssistantSaveChatConcurrentRace(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(fakeText("regular-saved-reply")))
	}))
	t.Cleanup(modelSrv.Close)

	h, prof, profDir := startPrivateTabHarness(t, nil)
	s := assistant.Settings{
		Providers: []assistant.ProviderConfig{{
			ID:      "custom",
			Preset:  "custom",
			Name:    "Fake model",
			BaseURL: modelSrv.URL + "/v1",
			API:     assistant.APIOpenAI,
			Models:  []string{"fake-1"},
		}},
		DefaultProvider: "custom",
		SaveChats:       true,
		PrivateWindows:  true,
	}
	if err := writeAssistSettings(prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}

	var pt *tab
	h.call(func() {
		// Open a private tab first so b.privTabs.as is allocated, then switch
		// back to regular tab 0 and start a regular assistant run with SaveChats.
		pt = h.b.newPrivateTab("")
		h.b.switchTab(0)
		h.b.setAssistOpen(true)
		h.b.assistSend(assistReq{kind: reqPlain, q: "hello regular", shown: "hello regular"})
	})
	if pt == nil {
		t.Fatal("private tab not created")
	}
	<-started

	// Release the model response from inside the UI goroutine and immediately
	// close the last private tab: releasePrivateTab writes b.privTabs.as = nil
	// before acquiring app.mu, concurrently with the run goroutine reading
	// b.privTabs.as in assistSaveChat (also before any shared lock).
	h.call(func() {
		close(release)
		h.b.closeTab(h.b.tabIndex(pt))
	})

	waitUntil(t, "regular assistant run finished and saved", func() bool {
		var running bool
		h.call(func() {
			h.b.asReg.mu.Lock()
			running = h.b.asReg.running
			h.b.asReg.mu.Unlock()
		})
		return !running && assistant.OpenChatStore(profDir).Count() > 0
	})
}

// resizableSecureTouchWin adds mutable Size() to secureTouchWin so tests can
// simulate foldable unfold / split-screen resize transitions between phone and
// tablet layouts.
type resizableSecureTouchWin struct {
	*secureTouchWin
	sizeMu sync.Mutex
	w, h   int
}

func (w *resizableSecureTouchWin) Size() (int, int) {
	w.sizeMu.Lock()
	defer w.sizeMu.Unlock()
	return w.w, w.h
}

func (w *resizableSecureTouchWin) setSize(width, height int) {
	w.sizeMu.Lock()
	w.w, w.h = width, height
	w.sizeMu.Unlock()
}

// TestPrivateTabFoldableResizeUpdatesSecureFlag verifies LOW-1:
// transitioning between phone layout and tablet layout via phoneSync() must
// update FLAG_SECURE when a regular tab is active and a private tab exists
// in the background.
func TestPrivateTabFoldableResizeUpdatesSecureFlag(t *testing.T) {
	prevSingle := singleWindowPlatform
	singleWindowPlatform = func() bool { return true }
	t.Cleanup(func() { singleWindowPlatform = prevSingle })

	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })

	// Start in phone layout: 720x1280 at scale 2 (360x640dp < 600dp).
	sw := &syncWin{Window: headless.New(720, 1280), ev: make(chan platform.Event)}
	base := &secureTouchWin{syncWin: sw, scale: 2}
	win := &resizableSecureTouchWin{secureTouchWin: base, w: 720, h: 1280}
	h := &bh{t: t, win: sw, done: make(chan error, 1)}
	cfg := Config{Profile: prof, Window: win, Width: 720, Height: 1280, Quiet: true}
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)

	// Open a private tab, then switch back to regular tab 0 with switcher closed.
	var pt *tab
	var isPhone bool
	h.call(func() {
		pt = h.b.newPrivateTab("")
		h.b.switchTab(0)
		isPhone = h.b.phoneLayout()
	})
	if pt == nil || !isPhone {
		t.Fatalf("expected phone layout with private tab (pt=%v isPhone=%v)", pt != nil, isPhone)
	}
	if win.isSecure() {
		t.Fatal("FLAG_SECURE unexpectedly on in phone layout with background private tab and closed switcher")
	}

	// Unfold to tablet layout: 2048x1400 at scale 2 (1024x700dp >= 600dp).
	// The inactive private tab's title is now visible in the tablet tab strip,
	// so FLAG_SECURE must turn on immediately.
	win.setSize(2048, 1400)
	h.call(func() {
		h.b.handle(platform.ResizeEvent{W: 2048, H: 1400})
		isPhone = h.b.phoneLayout()
	})
	if isPhone {
		t.Fatal("expected tablet layout after unfolding to 1024x700dp")
	}
	if !win.isSecure() {
		t.Fatal("FLAG_SECURE stayed off after phone-to-tablet transition with background private tab")
	}

	// Fold back to phone layout: inactive private tab leaves the screen,
	// so FLAG_SECURE turns back off.
	win.setSize(720, 1280)
	h.call(func() {
		h.b.handle(platform.ResizeEvent{W: 720, H: 1280})
		isPhone = h.b.phoneLayout()
	})
	if !isPhone {
		t.Fatal("expected phone layout after folding back to 360x640dp")
	}
	if win.isSecure() {
		t.Fatal("FLAG_SECURE stayed on after tablet-to-phone transition with background private tab")
	}
}

// TestAssistAppChangedNilAsNoPanic verifies LOW-2:
// assistApp.changed() must tolerate windows whose Browser.as is nil (e.g.,
// zero-value Browser structs in tests) while still marking open panels dirty.
func TestAssistAppChangedNilAsNoPanic(t *testing.T) {
	nilWin := &Browser{wake: make(chan struct{}, 1)}
	openWin := &Browser{wake: make(chan struct{}, 1)}
	openWin.asReg.open = true
	openWin.as = &openWin.asReg

	x := &assistApp{a: &app{wins: []*Browser{nilWin, openWin}}}
	x.changed()

	nilWin.runUserQ()
	openWin.runUserQ()
	if !openWin.as.dirty {
		t.Fatal("assistApp.changed() did not mark open assistant panel dirty")
	}
}
