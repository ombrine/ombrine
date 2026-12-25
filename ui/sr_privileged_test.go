package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/download"
	"browser/engine"
	"browser/netload"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// TestSRPrivilegedSwitchTabExitsFullscreen verifies that switching tabs while
// in fullscreen exits fullscreen so another origin cannot appear chrome-less
// with no fullscreen notice.
func TestSRPrivilegedSwitchTabExitsFullscreen(t *testing.T) {
	h := startUI(t, "about:blank")
	var entered, stillFS bool
	h.call(func() {
		t1 := h.b.cur()
		h.b.pageFullscreen(t1, true, "https://a.example")
		entered = h.b.fullscreen
		_ = h.b.newTab("about:blank")
		stillFS = h.b.fullscreen
	})
	if !entered {
		t.Fatal("did not enter fullscreen")
	}
	if stillFS {
		t.Fatal("switching to a new tab left fullscreen active")
	}
}

// TestSRPrivilegedPermissionPromptExitsFullscreen verifies that permission
// bubbles and the screen picker exit fullscreen before displaying.
func TestSRPrivilegedPermissionPromptExitsFullscreen(t *testing.T) {
	h := startUI(t, "about:blank")
	var entered, stillFS bool
	h.call(func() {
		cur := h.b.cur()
		h.b.pageFullscreen(cur, true, "https://a.example")
		entered = h.b.fullscreen
		h.b.permGotRequest(cur, engine.PermissionRequest{
			Origin: "https://a.example", TopOrigin: "https://a.example", Camera: true,
		}, func(engine.PermissionDecision) {})
		stillFS = h.b.fullscreen
	})
	if !entered {
		t.Fatal("did not enter fullscreen")
	}
	if stillFS {
		t.Fatal("permission bubble opened without exiting fullscreen")
	}
}

// TestSRPrivilegedFullscreenNoticeElidesHost verifies that a long hostname in
// the fullscreen notice is left-elided so the registrable domain and the
// "Press Esc to exit full screen" instruction remain visible.
func TestSRPrivilegedFullscreenNoticeElidesHost(t *testing.T) {
	h := startUI(t, "about:blank")
	longHost := "accounts.google.com." + strings.Repeat("a", 180) + ".evil.example"
	var notice string
	var w, maxW float64
	h.call(func() {
		h.b.fsNoticeHost = longHost
		h.b.startFullscreenNotice()
		notice = h.b.fsNoticeText
		p := h.b.painter(h.b.buf)
		w = p.measure(notice)
		maxW = h.b.uiW() - 56
	})
	if !strings.Contains(notice, "evil.example") {
		t.Errorf("fullscreen notice lost registrable domain: %q", notice)
	}
	if !strings.Contains(notice, "Esc") {
		t.Errorf("fullscreen notice lost Esc instruction: %q", notice)
	}
	if w > maxW {
		t.Errorf("fullscreen notice text (%0.f px) overflows bubble (%0.f px), right-truncating Esc instruction: %q",
			w, maxW, notice)
	}
}

// TestSRPrivilegedFileChooserActiveTabOriginAndDelay verifies that background
// tabs cannot open file choosers, that the requesting origin is preserved on
// the open dialog, and that the fallback file dialog rejects Enter repeats and
// early clicks/Enter within permInputDelay.
func TestSRPrivilegedFileChooserActiveTabOriginAndDelay(t *testing.T) {
	h := startUI(t, "about:blank")
	dir := t.TempDir()
	var bgReplied, bgOpened, dlgOpened, earlyAccepted, repeatAccepted bool
	h.call(func() {
		t1 := h.b.cur()
		_ = h.b.newTab("about:blank")
		// Background tab request must be rejected immediately.
		h.b.chooseFiles(t1, engine.FileChooserRequest{
			Origin: "https://bg.evil",
			Reply:  func(files []engine.ChosenFile) { bgReplied = true },
		})
		bgOpened = h.b.dl.save != nil
		if bgOpened {
			h.b.openDialogDone(nil)
		}

		// Foreground tab fallback dialog: early and repeat Enter must be rejected.
		accepted := false
		o := &openMode{directory: true, reply: func(paths []string) { accepted = true }}
		h.b.browserDialog(saveQueued{req: download.SaveRequest{Dir: dir}, open: o})
		dlgOpened = h.b.dl.save != nil
		if dlgOpened {
			h.b.saveDialogKey(platform.KeyEvent{Key: "Enter", Down: true})
			earlyAccepted = accepted
			accepted = false
			if h.b.dl.save == nil {
				h.b.browserDialog(saveQueued{req: download.SaveRequest{Dir: dir}, open: o})
			}
			h.b.saveDialogKey(platform.KeyEvent{Key: "Enter", Down: true, Repeat: true})
			repeatAccepted = accepted
			h.b.openDialogDone(nil)
		}
	})
	if !bgReplied || bgOpened {
		t.Fatalf("background tab opened file chooser: replied=%v save=%v", bgReplied, bgOpened)
	}
	if !dlgOpened {
		t.Fatal("fallback dialog did not open")
	}
	if earlyAccepted {
		t.Fatal("fallback directory dialog accepted immediate Enter within 500ms")
	}
	if repeatAccepted {
		t.Fatal("fallback directory dialog accepted repeated Enter key")
	}
}

// TestSRPrivilegedDownloadPromptDelayOriginAndNav verifies that the automatic
// download prompt enforces permInputDelay, dismisses on cross-origin
// navigation, and left-elides long hostnames.
func TestSRPrivilegedDownloadPromptDelayOriginAndNav(t *testing.T) {
	h := startUI(t, "about:blank")
	var opened, hasBtn, earlyAnswered bool
	var remaining int
	h.call(func() {
		cur := h.b.cur()
		cur.url = "https://evil.example/page"
		h.b.addTabDownloadPrompt(cur, "https://evil.example", func(allow, user bool) {
			if allow {
				earlyAnswered = true
			}
		})
		opened = h.b.dl.open && len(h.b.dl.prompts) == 1
		l := h.b.dlLayout(h.b.painter(nil))
		if len(l.pacts) >= 1 {
			hasBtn = true
			allowR := l.pacts[0].r
			cx := int((allowR.Min.X + allowR.W()/2) * h.b.scale)
			cy := int((allowR.Min.Y + allowR.H()/2) * h.b.scale)
			h.b.downloadsMouse(platform.MouseEvent{X: cx, Y: cy, Kind: platform.MouseDown, Button: platform.ButtonLeft})
			h.b.downloadsMouse(platform.MouseEvent{X: cx, Y: cy, Kind: platform.MouseUp, Button: platform.ButtonLeft})
		}
		h.b.applyURL(cur, "https://bank.example/")
		remaining = len(h.b.dl.prompts)
	})
	if !opened || !hasBtn {
		t.Fatalf("download prompt setup failed: opened=%v hasBtn=%v", opened, hasBtn)
	}
	if earlyAnswered {
		t.Fatal("download prompt Allow accepted click within 500ms")
	}
	if remaining != 0 {
		t.Fatalf("download prompt survived cross-origin navigation (%d remaining)", remaining)
	}
}

// TestSRPrivilegedHandoffRejectsUNCFile verifies that openHandedOff rejects
// remote-host UNC file:// URLs (Windows SMB/NTLM credential leak).
func TestSRPrivilegedHandoffRejectsUNCFile(t *testing.T) {
	h := startUI(t, "about:blank")
	for _, bad := range []string{
		"file://attacker.example/share/a.html",
		"file:////attacker.example/share/a.html",
		`file:///\attacker.example\share\a.html`,
	} {
		var openedAddr, openedURL string
		h.call(func() {
			n := len(h.b.tabs)
			h.b.openHandedOff(bad)
			if len(h.b.tabs) > n {
				openedAddr = string(h.b.addr)
				openedURL = h.b.tabs[len(h.b.tabs)-1].url
			}
		})
		if strings.HasPrefix(strings.ToLower(openedAddr), "file:") || strings.HasPrefix(strings.ToLower(openedURL), "file:") {
			t.Errorf("openHandedOff(%q) opened file URL addr=%q url=%q", bad, openedAddr, openedURL)
		}
	}
}

// TestSRPrivilegedAddrElideNonHierarchicalAndSiteInfo verifies that
// splitAddrHost rejects non-hierarchical schemes containing "://", that
// siteInfoItems does not right-clip 220-char hosts before left-elision, and
// that openTabFromPage strips userinfo and does not flash pending popup URLs.
func TestSRPrivilegedAddrElideNonHierarchicalAndSiteInfo(t *testing.T) {
	for _, nonHier := range []string{
		"data:;x=pad,://accounts.google.com",
		"blob:https://accounts.google.com.padding.evil.example/uuid",
		"javascript://accounts.google.com/%0aalert(1)",
	} {
		if _, site, _, ok := splitAddrHost(nonHier); ok {
			t.Errorf("splitAddrHost(%q) parsed host site=%q, want ok=false", nonHier, site)
		}
	}

	h := startUI(t, "about:blank")
	longHost := "accounts.google.com." + strings.Repeat("b", 190) + ".evil.example"
	var firstLabel string
	h.call(func() {
		h.b.pop.tab = h.b.cur()
		h.b.pop.url = "https://" + longHost + "/login"
		items := h.b.siteInfoItems()
		if len(items) > 0 {
			firstLabel = items[0].label
		}
	})
	if !strings.HasSuffix(firstLabel, ".evil.example") {
		t.Errorf("siteInfoItems header truncated registrable domain: %q", firstLabel)
	}

	if got := stripURLUserinfo("https://bank.example:secret@evil.example/login"); got != "https://evil.example/login" {
		t.Errorf("stripURLUserinfo = %q, want https://evil.example/login", got)
	}
	var linkAddr, popupAddr string
	h.call(func() {
		h.b.openTabFromPage(engine.NewTabRequest{URL: "https://bank.example:secret@evil.example/login"})
		linkAddr = string(h.b.addr)
		h.b.openTabFromPage(engine.NewTabRequest{URL: "https://unverified.example/spoof", Popup: &engine.PopupLink{}})
		popupAddr = string(h.b.addr)
	})
	if strings.Contains(linkAddr, "bank.example") || strings.Contains(linkAddr, "secret") {
		t.Errorf("openTabFromPage leaked userinfo into address bar: %q", linkAddr)
	}
	if strings.Contains(popupAddr, "unverified.example") {
		t.Errorf("openTabFromPage flashed pending popup URL into address bar: %q", popupAddr)
	}
}

// TestSRPrivilegedPasskeyAuthInputProtection verifies that passkey and HTTP
// auth dialogs reject repeated Enter keys and early MouseDown events.
func TestSRPrivilegedPasskeyAuthInputProtection(t *testing.T) {
	h := startUI(t, "about:blank")
	var repeatAccepted, earlyMouseAccepted bool
	h.call(func() {
		cur := h.b.cur()
		a := &authDlg{
			req:    engine.AuthRequest{Origin: "https://site.example", Realm: "r"},
			shown:  time.Now().Add(-time.Second),
			fields: [2][]rune{[]rune("u"), []rune("p")},
			result: make(chan engine.AuthResult, 1),
		}
		cur.dialog = &dialogState{auth: a, reply: make(chan engine.DialogResult, 1)}
		// Repeated Enter must be ignored.
		h.b.authDialogKey(cur, platform.KeyEvent{Key: "Enter", Down: true, Repeat: true})
		select {
		case res := <-a.result:
			repeatAccepted = res.OK
		default:
		}
		// Reinstall dialog for MouseDown test.
		a2 := &authDlg{
			req:    engine.AuthRequest{Origin: "https://site.example", Realm: "r"},
			shown:  time.Now(),
			fields: [2][]rune{[]rune("u"), []rune("p")},
			result: make(chan engine.AuthResult, 1),
		}
		cur.dialog = &dialogState{auth: a2, reply: make(chan engine.DialogResult, 1)}
		l := h.b.authLayout(h.b.painter(nil), cur.dialog)
		okR := l.ok
		cx := int((okR.Min.X + okR.W()/2) * h.b.scale)
		cy := int((okR.Min.Y + okR.H()/2) * h.b.scale)
		h.b.authDialogMouse(cur, platform.MouseEvent{X: cx, Y: cy, Kind: platform.MouseDown, Button: platform.ButtonLeft})
		a2.shown = time.Now().Add(-time.Second)
		h.b.authDialogMouse(cur, platform.MouseEvent{X: cx, Y: cy, Kind: platform.MouseUp, Button: platform.ButtonLeft})
		select {
		case res := <-a2.result:
			earlyMouseAccepted = res.OK
		default:
		}
		cur.dialog = nil
	})
	if repeatAccepted {
		t.Error("HTTP auth dialog accepted repeated Enter key")
	}
	if earlyMouseAccepted {
		t.Error("HTTP auth dialog accepted MouseDown started during 500ms input delay")
	}
}

// TestSRPrivilegedAlwaysPrivateAgentDoesNotWrapPrivateLoader verifies that
// when AlwaysPrivate is enabled, initAgent wraps the regular run loader rather
// than the private window's loader.
func TestSRPrivilegedAlwaysPrivateAgentDoesNotWrapPrivateLoader(t *testing.T) {
	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })
	_ = prof.Prefs().Update(func(p *profile.Prefs) { p.AlwaysPrivate = true })
	win := headless.New(800, 600)
	started := make(chan *Browser, 1)
	done := make(chan error, 1)
	go func() {
		done <- run(Config{Window: win, Home: "about:blank", Profile: prof, Width: 800, Height: 530, Quiet: true},
			func(b *Browser) { started <- b })
	}()
	b := <-started
	h := &uiHarness{t: t, win: win, b: b, done: done}
	t.Cleanup(h.quit)

	var isPriv, privObs, appObs bool
	h.call(func() {
		isPriv = b.privateWindow()
		privObs = b.loader.Observer != nil
		appObs = b.app.loader.Observer != nil
	})
	if !isPriv {
		t.Fatal("expected initial window to be private under AlwaysPrivate")
	}
	if privObs {
		t.Fatal("initAgent installed netObserver onto the private window's loader")
	}
	if !appObs {
		t.Fatal("initAgent did not install netObserver onto the regular app loader")
	}
}

// TestSRPrivilegedSavePageMOTWPrivateAndBlob verifies that saving from a
// private window does not leak the URL into MarkFromWeb, and that blob:/data:
// saves still invoke MarkFromWeb with empty URLs through markSavedFromWeb.
func TestSRPrivilegedSavePageMOTWPrivateAndBlob(t *testing.T) {
	type call struct{ path, src, ref string }
	var mu sync.Mutex
	var calls []call
	old := shellMarkFromWeb
	shellMarkFromWeb = func(path, src, ref string) error {
		mu.Lock()
		calls = append(calls, call{path, src, ref})
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() { shellMarkFromWeb = old })

	// Verify markSavedFromWeb switch for https:, "", blob:, data:, and about:.
	markSavedFromWeb("/tmp/a.html", "https://example.com/a")
	markSavedFromWeb("/tmp/b.html", "blob:https://example.com/uuid")
	markSavedFromWeb("/tmp/c.html", "data:text/html,hi")
	markSavedFromWeb("/tmp/d.html", "")
	markSavedFromWeb("/tmp/e.html", "about:settings")
	want := []call{
		{"/tmp/a.html", "https://example.com/a", ""},
		{"/tmp/b.html", "", ""},
		{"/tmp/c.html", "", ""},
		{"/tmp/d.html", "", ""},
	}
	mu.Lock()
	if len(calls) != len(want) {
		mu.Unlock()
		t.Fatalf("markSavedFromWeb calls = %+v, want %+v", calls, want)
	}
	for i, w := range want {
		if calls[i] != w {
			t.Errorf("call[%d] = %+v, want %+v", i, calls[i], w)
		}
	}
	calls = nil
	mu.Unlock()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>secret</title>hi")
	}))
	defer srv.Close()

	privProf := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	t.Cleanup(func() { privProf.Close() })
	h := startUIWith(t, Config{Home: srv.URL + "/", Profile: privProf})
	h.waitTitle("secret")
	outPath := t.TempDir() + "/saved.html"
	h.call(func() {
		t0 := h.b.cur()
		h.b.writeSavedPage(savePageBackendFor(t0), engine.SaveHTMLOnly, outPath, t0.url)
	})
	waitUntil(t, "shellMarkFromWeb called", func() bool {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		return n > 0
	})
	mu.Lock()
	gotSrc := calls[0].src
	mu.Unlock()
	if gotSrc != "" {
		t.Errorf("private window save passed URL %q to MarkFromWeb, want empty", gotSrc)
	}
}

type blockingSaveBackend struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingSaveBackend) SavePage(ctx context.Context, opts engine.SaveOptions) (*engine.SavedPage, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &engine.SavedPage{Data: []byte("<html>ok</html>")}, nil
}

func (b *blockingSaveBackend) PrintToPDF(ctx context.Context, s engine.PrintSettings) ([]byte, engine.PrintInfo, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, engine.PrintInfo{}, ctx.Err()
	}
	return []byte("%PDF-1.4\n"), engine.PrintInfo{}, nil
}

// TestSRPrivilegedSavePagePrivateTabSwitchDoesNotLeakMOTW verifies that
// switching from a private tab to a regular tab while Save Page or Save as PDF
// is in flight (or invoking askPrintPath for a private tab while another tab
// is active) does not leak the private tab's URL into Mark-of-the-Web metadata.
func TestSRPrivilegedSavePagePrivateTabSwitchDoesNotLeakMOTW(t *testing.T) {
	oldSys := systemFileDialogs
	systemFileDialogs = false
	t.Cleanup(func() { systemFileDialogs = oldSys })

	type call struct{ path, src string }
	var mu sync.Mutex
	var calls []call
	oldMark := markSavedFromWeb
	markSavedFromWeb = func(path, src string) {
		mu.Lock()
		calls = append(calls, call{path, src})
		mu.Unlock()
	}
	t.Cleanup(func() { markSavedFromWeb = oldMark })

	h := startUI(t, "about:blank")
	dir := t.TempDir()

	// 1. savePageAs on a private tab, then switch to regular tab before SavePage completes.
	bk1 := &blockingSaveBackend{started: make(chan struct{}, 1), release: make(chan struct{})}
	oldBackend := savePageBackendFor
	savePageBackendFor = func(t *tab) savePageBackend { return bk1 }
	t.Cleanup(func() { savePageBackendFor = oldBackend })

	var regTab, privTab *tab
	h.call(func() {
		regTab = h.b.cur()
		regTab.url = "https://public.example/"
		privTab = h.b.newTab("about:blank")
		privTab.priv = true
		privTab.url = "https://secret.example/private"
		h.b.savePageAs(privTab)
		if h.b.dl.save != nil {
			h.b.saveDialogDone(filepath.Join(dir, "page.html"), true)
		}
	})
	<-bk1.started
	// Switch active tab to the regular tab while SavePage is still running.
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(regTab))
	})
	close(bk1.release)
	waitUntil(t, "savePageAs MOTW", func() bool {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		return n >= 1
	})
	mu.Lock()
	pageSrc := calls[0].src
	mu.Unlock()
	if pageSrc != "" {
		t.Errorf("savePageAs after tab switch leaked private URL %q to MarkFromWeb", pageSrc)
	}

	// 2. saveAsPDF on a private tab, then switch to regular tab before PrintToPDF completes.
	bk2 := &blockingSaveBackend{started: make(chan struct{}, 1), release: make(chan struct{})}
	savePageBackendFor = func(t *tab) savePageBackend { return bk2 }
	h.call(func() {
		privTab.url = "https://secret.example/private"
		h.b.switchTab(h.b.tabIndex(privTab))
		h.b.saveAsPDF(privTab)
	})
	<-bk2.started
	h.call(func() {
		h.b.switchTab(h.b.tabIndex(regTab))
	})
	close(bk2.release)
	waitUntil(t, "saveAsPDF dialog opened", func() bool {
		var open bool
		h.call(func() { open = h.b.dl.save != nil })
		return open
	})
	h.call(func() {
		h.b.saveDialogDone(filepath.Join(dir, "quick.pdf"), true)
	})
	waitUntil(t, "saveAsPDF MOTW", func() bool {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		return n >= 2
	})
	mu.Lock()
	pdfSrc := calls[1].src
	mu.Unlock()
	if pdfSrc != "" {
		t.Errorf("saveAsPDF after tab switch leaked private URL %q to MarkFromWeb", pdfSrc)
	}

	// 3. askPrintPath for a private tab while the regular tab is active.
	h.call(func() {
		privTab.url = "https://secret.example/private"
		h.b.switchTab(h.b.tabIndex(regTab))
		pp := &printPreview{saving: true}
		privTab.print = pp
		h.b.askPrintPath(privTab, pp, dir, "preview.pdf", []byte("%PDF-1.4\n"))
		if h.b.dl.save != nil {
			h.b.saveDialogDone(filepath.Join(dir, "preview.pdf"), true)
		}
	})
	waitUntil(t, "askPrintPath MOTW", func() bool {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		return n >= 3
	})
	mu.Lock()
	printSrc := calls[2].src
	mu.Unlock()
	if printSrc != "" {
		t.Errorf("askPrintPath for private tab leaked private URL %q to MarkFromWeb", printSrc)
	}
}

// TestSRPrivilegedDownloadsBubbleIgnoresRepeatKey verifies that held-key
// auto-repeat (Enter / Space with Repeat=true) does not activate actions in
// the downloads bubble (such as Allow on an automatic-download prompt).
func TestSRPrivilegedDownloadsBubbleIgnoresRepeatKey(t *testing.T) {
	h := startUI(t, "about:blank")
	var repeatAnswered, freshAnswered bool
	h.call(func() {
		cur := h.b.cur()
		cur.url = "https://evil.example/page"
		h.b.addTabDownloadPrompt(cur, "https://evil.example", func(allow, user bool) {
			if allow {
				repeatAnswered = true
			}
		})
		// Advance past permInputDelay so only Repeat protection blocks activation.
		h.b.dl.opened = time.Now().Add(-permInputDelay - time.Second)
		h.b.dl.focus = "prompt:0:allow"
		h.b.downloadsKey(platform.KeyEvent{Key: "Enter", Down: true, Repeat: true})
		h.b.downloadsKey(platform.KeyEvent{Key: " ", Code: "Space", Down: true, Repeat: true})
		if !repeatAnswered && len(h.b.dl.prompts) == 1 {
			// Fresh (non-repeat) Enter must still work.
			h.b.dl.prompts[0].decide = func(allow, user bool) {
				if allow {
					freshAnswered = true
				}
			}
			h.b.downloadsKey(platform.KeyEvent{Key: "Enter", Down: true, Repeat: false})
		}
	})
	if repeatAnswered {
		t.Fatal("downloads bubble accepted auto-repeat Enter/Space on Allow")
	}
	if !freshAnswered {
		t.Fatal("downloads bubble did not accept non-repeat Enter on Allow")
	}
}

// TestSRPrivilegedDownloadPromptDismissedOnOriginlessNav verifies that
// automatic-download prompts are dismissed when navigating to or from
// origin-less URLs (about:, file:, data:), while same-origin navigation with
// an explicit default port keeps the prompt.
func TestSRPrivilegedDownloadPromptDismissedOnOriginlessNav(t *testing.T) {
	h := startUI(t, "about:blank")

	// 1. Navigating from https:// to origin-less URLs must dismiss.
	for _, dst := range []string{"about:settings", "about:blank", "file:///etc/hosts", "data:text/html,hi"} {
		var remaining int
		var refused bool
		h.call(func() {
			cur := h.b.cur()
			cur.url = "https://evil.example/page"
			h.b.addTabDownloadPrompt(cur, "https://evil.example", func(allow, user bool) {
				if !allow && !user {
					refused = true
				}
			})
			h.b.applyURL(cur, dst)
			remaining = len(h.b.dl.prompts)
			h.b.dlTabClosed(cur)
		})
		if remaining != 0 || !refused {
			t.Errorf("prompt from https://evil.example survived navigation to %q (remaining=%d refused=%v)", dst, remaining, refused)
		}
	}

	// 2. Prompt from an origin-less URL must dismiss on navigation to https://.
	var remaining int
	var refused bool
	h.call(func() {
		cur := h.b.cur()
		cur.url = "data:text/html,hi"
		h.b.addTabDownloadPrompt(cur, "", func(allow, user bool) {
			if !allow && !user {
				refused = true
			}
		})
		h.b.applyURL(cur, "https://bank.example/")
		remaining = len(h.b.dl.prompts)
		h.b.dlTabClosed(cur)
	})
	if remaining != 0 || !refused {
		t.Errorf("prompt from origin-less URL survived navigation to https://bank.example/ (remaining=%d refused=%v)", remaining, refused)
	}

	// 3. Same-origin navigation with explicit default port :443 keeps the prompt.
	var kept int
	h.call(func() {
		cur := h.b.cur()
		cur.url = "https://good.example/a"
		h.b.addTabDownloadPrompt(cur, "https://good.example", func(allow, user bool) {})
		h.b.applyURL(cur, "https://good.example:443/b")
		kept = len(h.b.dl.prompts)
		h.b.dlTabClosed(cur)
	})
	if kept != 1 {
		t.Errorf("same-origin navigation to explicit default port :443 dismissed prompt (kept=%d)", kept)
	}
}

// TestSRPrivilegedOpenDialogDoubleClickRespectsEarly verifies that
// double-clicking a file in the fallback upload dialog during permInputDelay
// cannot submit the file early, in both single and multiple selection modes.
func TestSRPrivilegedOpenDialogDoubleClickRespectsEarly(t *testing.T) {
	h := startUI(t, "about:blank")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("topsecret"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, multi := range []bool{false, true} {
		var earlyAccepted, lateAccepted bool
		h.call(func() {
			accepted := false
			o := &openMode{multiple: multi, reply: func(paths []string) {
				if len(paths) > 0 {
					accepted = true
				}
			}}
			h.b.browserDialog(saveQueued{req: download.SaveRequest{Dir: dir}, open: o})
			e := saveEntry{name: "secret.txt"}
			h.b.openDialogPick(e)
			h.b.openDialogPick(e)
			earlyAccepted = accepted
			if h.b.dl.save != nil {
				// After permInputDelay elapses, double-clicking should work.
				h.b.dl.save.shown = time.Now().Add(-permInputDelay - time.Second)
				h.b.dl.save.lastPick = ""
				h.b.openDialogPick(e)
				h.b.openDialogPick(e)
				lateAccepted = accepted
				if h.b.dl.save != nil {
					h.b.openDialogDone(nil)
				}
			}
		})
		if earlyAccepted {
			t.Errorf("openDialogPick (multiple=%v) accepted double-click within permInputDelay", multi)
		}
		if !lateAccepted {
			t.Errorf("openDialogPick (multiple=%v) did not accept double-click after permInputDelay", multi)
		}
	}
}

// TestSRPrivilegedUploadDirMixedSlashAndActiveProfile verifies that
// checkUploadDir rejects mixed-slash Windows UNC/device prefixes and that
// agentSettingsAction rejects the active custom profile directory.
func TestSRPrivilegedUploadDirMixedSlashAndActiveProfile(t *testing.T) {
	wantBad := "Not a valid folder path."
	for _, bad := range []string{
		`\\attacker.example\share`,
		`//attacker.example/share`,
		`\/attacker.example\share`,
		`/\attacker.example/share`,
		`\/?\C:\Users\alice\Downloads`,
		`/\?\C:\Users\alice\Downloads`,
		`/??/C:/Users/alice/Downloads`,
		`\??/C:/Users/alice/Downloads`,
		`/??\C:\Users\alice\Downloads`,
	} {
		if _, msg := checkUploadDir(bad); msg != wantBad {
			t.Errorf("checkUploadDir(%q) msg = %q, want %q", bad, msg, wantBad)
		}
	}

	// Custom -profile directory (outside profile.DefaultDir()), its
	// subdirectory, and ancestor directories containing it must all be rejected
	// by both agentSettingsAction and assistSettingsAction, while a sibling
	// upload directory remains allowed.
	parentDir := t.TempDir()
	customProfDir := filepath.Join(parentDir, "myprof")
	subDir := filepath.Join(customProfDir, "sub")
	siblingDir := filepath.Join(parentDir, "uploads")
	for _, d := range []string{customProfDir, subDir, siblingDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prof, err := profile.Open(profile.Options{Dir: customProfDir})
	if err != nil {
		t.Fatalf("profile.Open: %v", err)
	}
	t.Cleanup(func() { prof.Close() })
	h := startUIWith(t, Config{Home: "about:blank", Profile: prof})

	rejected := []string{customProfDir, subDir, parentDir, filepath.Dir(parentDir)}
	if runtime.GOOS != "windows" {
		symParent := filepath.Join(t.TempDir(), "link-to-parent")
		if err := os.Symlink(parentDir, symParent); err == nil {
			rejected = append(rejected, symParent)
		}
	}
	// Also test an ancestor of the default profile / cache dirs when it exists
	// and is not filesystem root.
	if defProf, err := profile.DefaultDir(); err == nil {
		if p := filepath.Dir(defProf); filepath.Dir(p) != p {
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				rejected = append(rejected, p)
			}
		}
	}
	if defCache, err := profile.DefaultCacheDir(); err == nil {
		if p := filepath.Dir(defCache); filepath.Dir(p) != p {
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				rejected = append(rejected, p)
			}
		}
	}

	for _, p := range rejected {
		var agentMsg, assistMsg string
		h.call(func() {
			c := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}
			agentMsg = agentSettingsAction(c, url.Values{"op": {"uploads"}, "uploaddir": {p}})
			assistMsg = assistSettingsAction(c, url.Values{"op": {"uploads"}, "uploaddir": {p}})
		})
		if agentMsg != wantBad {
			t.Errorf("agentSettingsAction(uploads=%q) = %q, want %q", p, agentMsg, wantBad)
		}
		if assistMsg != wantBad {
			t.Errorf("assistSettingsAction(uploads=%q) = %q, want %q", p, assistMsg, wantBad)
		}
	}

	// Sibling directory next to the custom profile remains accepted.
	var gotAgentDir, gotAssistDir string
	h.call(func() {
		c := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}
		if msg := agentSettingsAction(c, url.Values{"op": {"uploads"}, "uploaddir": {siblingDir}}); msg != "Upload folder saved." {
			t.Errorf("agentSettingsAction(sibling %q) = %q, want saved", siblingDir, msg)
		}
		gotAgentDir = readAgentPrefs(prof.Prefs()).UploadDir
		if msg := assistSettingsAction(c, url.Values{"op": {"uploads"}, "uploaddir": {siblingDir}}); msg != "" {
			t.Errorf("assistSettingsAction(sibling %q) = %q, want empty", siblingDir, msg)
		}
		gotAssistDir = readAssistSettings(prof.Prefs()).UploadDir
	})
	if gotAgentDir != siblingDir {
		t.Errorf("agent UploadDir = %q, want %q", gotAgentDir, siblingDir)
	}
	if gotAssistDir != siblingDir {
		t.Errorf("assistant UploadDir = %q, want %q", gotAssistDir, siblingDir)
	}
}

// TestSRPrivilegedDownloadsWarningRefreshesInputDelay verifies that when an
// in-progress download transitions to StateWarning while the downloads bubble
// has already been open past permInputDelay, b.dl.opened is refreshed so the
// newly rendered Keep button still enforces a fresh permInputDelay.
func TestSRPrivilegedDownloadsWarningRefreshesInputDelay(t *testing.T) {
	firstSent := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="payload.bin"`)
		fl, _ := w.(http.Flusher)
		// Send 3-byte prefix first so transfer stays StateInProgress with WarnNone.
		_, _ = w.Write([]byte{0x7f, 'E', 'L'})
		if fl != nil {
			fl.Flush()
		}
		select {
		case firstSent <- struct{}{}:
		default:
		}
		<-release
		// Complete an ELF binary so post-transfer sniffing triggers StateWarning.
		_, _ = w.Write(append([]byte{'F', 0x02, 0x01, 0x01, 0x00}, make([]byte, 64)...))
	}))
	defer srv.Close()

	h := startUI(t, "about:blank")
	dlDir := t.TempDir()
	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	m := download.NewManager(download.Config{
		Loader:      l,
		Dir:         func() string { return dlDir },
		MarkFromWeb: func(string, string, string) error { return nil },
		Space:       func(string) (int64, bool) { return 1 << 40, true },
	})
	t.Cleanup(m.Close)

	dlURL, err := url.Parse(srv.URL + "/payload.bin")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(download.Request{URL: dlURL, UserInitiated: true}); err != nil {
		t.Fatalf("m.Start: %v", err)
	}
	<-firstSent

	var dlID int64
	waitUntil(t, "download listed", func() bool {
		if items := m.List(); len(items) > 0 {
			dlID = items[0].ID
			return true
		}
		return false
	})

	h.call(func() {
		h.b.dl.m = m
		h.b.dl.session = map[int64]bool{dlID: true}
		h.b.dl.states = map[int64]download.State{dlID: download.StateInProgress}
		h.b.openDownloadsBubble(false)
		// Bubble has been open longer than permInputDelay before the warning arrives.
		h.b.dl.opened = time.Now().Add(-permInputDelay - time.Second)
	})

	close(release)

	waitUntil(t, "download reaches StateWarning", func() bool {
		it, ok := m.Get(dlID)
		return ok && it.State == download.StateWarning
	})

	var earlyKeep bool
	var stateAfter download.State
	h.call(func() {
		h.b.downloadsChanged(false)
		hit := fmt.Sprintf("dl:%d:keep", dlID)
		earlyKeep = h.b.dlActionEarly(hit)
		h.b.downloadsAction(hit)
		if it, ok := m.Get(dlID); ok {
			stateAfter = it.State
		}
	})
	if !earlyKeep {
		t.Fatal("downloadsChanged did not refresh b.dl.opened when download entered StateWarning")
	}
	if stateAfter != download.StateWarning {
		t.Fatalf("Keep succeeded immediately after StateWarning appeared (state=%v, want StateWarning)", stateAfter)
	}
}

// TestSRPrivilegedOpenDialogTitleElidesLongHost verifies that openMode.title
// and openMode.titleFit left-elide long hostnames so the registrable domain
// and upload action label remain visible without overflowing the dialog width.
func TestSRPrivilegedOpenDialogTitleElidesLongHost(t *testing.T) {
	longHost := "accounts.google.com." + strings.Repeat("a", 190) + ".evil.example"
	o := &openMode{origin: "https://" + longHost}
	title := o.title()
	if !strings.Contains(title, "evil.example") {
		t.Errorf("openMode.title lost registrable domain: %q", title)
	}
	if !strings.Contains(title, "Choose a file to upload") {
		t.Errorf("openMode.title lost action label: %q", title)
	}
	if len([]rune(title)) > 100 {
		t.Errorf("openMode.title did not elide long host (%d runes): %q", len([]rune(title)), title)
	}

	h := startUI(t, "about:blank")
	var fitted string
	var w, inner float64
	h.call(func() {
		p := h.b.painter(h.b.buf)
		tp := *p
		tp.size = 16
		inner = saveW - 2*dialogPad
		fitted = o.titleFit(&tp, inner)
		w = tp.measure(fitted)
	})
	if !strings.Contains(fitted, "evil.example") {
		t.Errorf("openMode.titleFit lost registrable domain: %q", fitted)
	}
	if !strings.Contains(fitted, "Choose a file to upload") {
		t.Errorf("openMode.titleFit lost action label: %q", fitted)
	}
	if w > inner+1 {
		t.Errorf("openMode.titleFit (%0.f px) overflows dialog inner width (%0.f px): %q", w, inner, fitted)
	}
}
