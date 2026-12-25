package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/download"
	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
	"browser/profile/vault"
)

// TestSRPrivilegedNamedPopupCrossOriginHijack verifies that a cross-origin
// iframe cannot reuse/navigate/close a named popup opened by its parent
// document, and that a cross-origin top-level navigation clears named popups
// from the previous origin.
func TestSRPrivilegedNamedPopupCrossOriginHijack(t *testing.T) {
	var evilSrv, victimSrv *httptest.Server
	evilSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/frame":
			// Cross-origin iframe tries to hijack the parent's named popup "auth".
			w.Write([]byte(`<!DOCTYPE html><script>
				window.addEventListener("message", function() {
					var w = window.open("` + evilSrv.URL + `/phish", "auth");
					console.log("frame-open:" + (w ? "got" : "null"));
				});
			</script>`))
		case "/phish":
			w.Write([]byte(`<!DOCTYPE html><title>PHISHED</title>`))
		default:
			w.Write([]byte(`<!DOCTYPE html><title>evil</title>`))
		}
	}))
	defer evilSrv.Close()

	victimSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/oauth":
			w.Write([]byte(`<!DOCTYPE html><title>OAUTH</title>`))
		default:
			w.Write([]byte(`<!DOCTYPE html>
				<button id=b style="width:100px;height:40px" onclick="window.w = window.open('` + victimSrv.URL + `/oauth', 'auth')">open</button>
				<iframe id=f src="` + evilSrv.URL + `/frame"></iframe>`))
		}
	}))
	defer victimSrv.Close()

	h := newPopupHarness(t)
	h.opener.load(victimSrv.URL + "/")
	h.opener.click("b")
	pop, _ := h.popup()
	pop.waitFor("oauth committed", func(d *Doc) bool { return d.Document().Title() == "OAUTH" })

	// Trigger the cross-origin iframe to attempt window.open(evil/phish, "auth") without activation.
	popEval(h.opener, `document.getElementById("f").contentWindow.postMessage("go", "*")`)
	popWait(t, h.opener, "frame-open:null")
	time.Sleep(150 * time.Millisecond)
	pop.idle()
	var popURL, popTitle string
	pop.do(func(d *Doc) { popURL, popTitle = d.URL(), d.Document().Title() })
	if strings.Contains(popURL, "/phish") || popTitle == "PHISHED" {
		t.Fatalf("cross-origin iframe hijacked parent's named popup: url=%q title=%q", popURL, popTitle)
	}
}

// TestSRPrivilegedAgentSelectorValueBypass verifies that CSS selectors using
// escaped quotes, namespace prefixes, or unescaped debug-serialized parts
// (:lang, :state, attribute/type names, ::part, ::slotted, :nth-child of)
// cannot bypass the password value-attribute selector guard.
func TestSRPrivilegedAgentSelectorValueBypass(t *testing.T) {
	bypass := []string{
		`input:not(.\")[value^="s"]`,
		`input:not(#\')[value^="s"]`,
		`input[|value^="s"]`,
		`input[*|value^="s"]`,
		`input[foo|value="s"]`,
		// Five bypass constructs that previously emitted unescaped quotes in
		// css.SelectorList.String():
		`input:not(:lang('"'))[value^="H"]`,
		`input:not(:lang("\""))[value^="H"]`,
		`input:not([a\"])[value^="H"]`,
		`a\", input[value^="H"]`,
		`input:not(:state(\"))[value^="H"]`,
		`div::part(a\"), input[value^="H"]`,
		// Nested functional and shadow selector constructs:
		`div::part(foo):not([value^="H"])`,
		`::slotted([value^="H"])`,
		`input:nth-child(1 of [value^="H"])`,
		`input:nth-last-child(1 of [value^="H"])`,
		`input:is(invalid, [value^="H"])`,
		`input:where(invalid, [value^="H"])`,
		`form:has([value^="H"])`,
	}
	for _, sel := range bypass {
		if !agentSelectorTestsValue(sel) {
			t.Errorf("agentSelectorTestsValue(%q) = false, want true", sel)
		}
	}
	// Legitimate selectors without value attribute checks remain allowed.
	for _, ok := range []string{
		`input[type="password"]`,
		`div[data-value="x"]`,
		`.foo[name="value"]`,
		`input:not(:lang("value"))`,
		`div::part(value)`,
	} {
		if agentSelectorTestsValue(ok) {
			t.Errorf("agentSelectorTestsValue(%q) = true, want false", ok)
		}
	}
}

// TestSRPrivilegedAgentQueryPasswordSelectorBypass verifies end-to-end that
// Doc.AgentQuery refuses all five quote-injection bypass selectors on a page
// containing a password input with a value attribute, while still allowing
// selectors that do not test value.
func TestSRPrivilegedAgentQueryPasswordSelectorBypass(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><form><input id="pw" type="password" value="Hunter2Secret"></form>`))
	}))
	defer srv.Close()

	tp := newWebPage(t)
	tp.load(srv.URL + "/")
	tp.waitFor("pw loaded", func(d *Doc) bool { return d.Document().GetElementByID("pw") != nil })

	bypasses := []struct {
		name string
		sel  string
	}{
		{"baseline", `input[value^="H"]`},
		{"lang-quote", `input:not(:lang('"'))[value^="H"]`},
		{"attr-name-quote", `input:not([a\"])[value^="H"]`},
		{"type-quote", `a\", input[value^="H"]`},
		{"state-quote", `input:not(:state(\"))[value^="H"]`},
		{"part-quote", `div::part(a\"), input[value^="H"]`},
	}
	for _, tc := range bypasses {
		var nodes []*dom.Node
		var err error
		tp.do(func(d *Doc) { nodes, err = d.AgentQuery(tc.sel, 10) })
		if err == nil || len(nodes) != 0 {
			t.Errorf("%s (%q): AgentQuery returned %d nodes, err=%v; want error and 0 nodes", tc.name, tc.sel, len(nodes), err)
		}
	}

	var nodes []*dom.Node
	var err error
	tp.do(func(d *Doc) { nodes, err = d.AgentQuery(`input[type="password"]`, 10) })
	if err != nil || len(nodes) != 1 {
		t.Errorf("legitimate selector input[type=\"password\"]: got %d nodes, err=%v; want 1 node, nil err", len(nodes), err)
	}
}

// TestSRPrivilegedTrustedCertsNonRegularTranslated verifies that rejecting a
// non-regular path in trustedCertsSettingsAction uses a translated error
// string rather than hardcoded English.
func TestSRPrivilegedTrustedCertsNonRegularTranslated(t *testing.T) {
	prev := i18n.Current()
	i18n.SetLanguage(i18n.Spanish)
	t.Cleanup(func() { i18n.SetLanguage(prev) })

	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })
	c := &SettingsContext{Profile: prof, Prefs: prof.Prefs()}
	msg := trustedCertsSettingsAction(c, url.Values{"op": {"add"}, "path": {t.TempDir()}})
	if strings.Contains(msg, "not a regular file") {
		t.Errorf("trustedCertsSettingsAction returned untranslated English error in Spanish locale: %q", msg)
	}
	if !strings.Contains(msg, "no es un archivo normal") {
		t.Errorf("trustedCertsSettingsAction message = %q, want translated Spanish error", msg)
	}
}

// TestSRPrivilegedAutoDownloadActivation verifies that expired user activation
// and top-level activation from another origin do not bypass the automatic
// download prompt.
func TestSRPrivilegedAutoDownloadActivation(t *testing.T) {
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="a.bin"`)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte("hello"))
	}))
	defer dlSrv.Close()

	var askedMu sync.Mutex
	var asked []string
	dir := t.TempDir()
	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	m := download.NewManager(download.Config{
		Loader:      l,
		Dir:         func() string { return dir },
		MarkFromWeb: func(string, string, string) error { return nil },
		Space:       func(string) (int64, bool) { return 1 << 40, true },
		AskPermission: func(origin string, reply func(bool)) {
			askedMu.Lock()
			asked = append(asked, origin)
			askedMu.Unlock()
			reply(false)
		},
	})
	t.Cleanup(m.Close)

	frameSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><script>
			window.addEventListener("message", function() {
				var a = document.createElement("a");
				a.href = "` + dlSrv.URL + `/f.bin";
				document.body.appendChild(a);
				a.click();
			});
		</script>`))
	}))
	defer frameSrv.Close()

	topSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><button id=btn style="width:100px;height:40px">ok</button>
			<iframe id=f src="` + frameSrv.URL + `/"></iframe>`))
	}))
	defer topSrv.Close()

	tp := newWebPage(t, func(c *Config) { c.Downloads = m })
	tp.load(topSrv.URL + "/")

	// Case 1: User clicks on top-level page; cross-origin iframe (never clicked)
	// must NOT inherit top-level activation to auto-download without prompting.
	tp.click("btn")
	popEval(tp, `document.getElementById("f").contentWindow.postMessage("go", "*")`)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		askedMu.Lock()
		n := len(asked)
		askedMu.Unlock()
		if n > 0 {
			break
		}
		if len(m.List()) > 0 {
			t.Fatalf("cross-origin iframe downloaded without prompting (stole top-level activation): %+v", m.List())
		}
		tp.idle()
		time.Sleep(20 * time.Millisecond)
	}
	askedMu.Lock()
	nAsked := len(asked)
	askedMu.Unlock()
	if nAsked == 0 {
		t.Fatal("cross-origin iframe download did not trigger permission prompt")
	}

	// Case 2: Expired activation (>5s old) on top-level page must not authorize a download.
	tp.do(func(d *Doc) {
		d.ds.lastActivation = time.Now().Add(-10 * time.Second)
		r := d.ds.p.downloadRequest(mustParseTestURL(t, dlSrv.URL+"/old.bin"), navRequest{
			url:       dlSrv.URL + "/old.bin",
			initiator: d.ds.url,
			source:    d.ds,
		})
		if !r.Activation.IsZero() {
			t.Errorf("expired activation passed to download.Request: %v", r.Activation)
		}
	})
}

func mustParseTestURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// TestSRPrivilegedPasswordsInputDelay verifies that about:passwords and
// about:addresses reject actions arriving within interstitialInputDelay of
// shownAt (preventing history.back() double-click clickjacking).
func TestSRPrivilegedPasswordsInputDelay(t *testing.T) {
	dir := t.TempDir()
	v := vault.Open(dir, vault.Options{})
	if err := v.UsePlaintext(); err != nil {
		t.Fatal(err)
	}
	if err := v.SaveLogin("https://bank.example", "alice", "s3cret", false); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveAddress(vault.Address{GivenName: "Alice", Email: "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Close() })

	tp := newTestPage(t, false, func(c *Config) { c.Vault = v })
	tp.load("about:addresses")
	// Simulate immediate click right after page appeared (shownAt = now, within 500ms).
	var delHref string
	tp.do(func(d *Doc) {
		d.ds.shownAt = time.Now()
		d.ds.notifyActivation()
		d.Document().Node.Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("a") && strings.Contains(n.GetAttr("href"), "delete=") {
				delHref = n.GetAttr("href")
				return false
			}
			return true
		})
		if delHref != "" {
			d.ds.navigate(navRequest{url: delHref, initiator: d.ds.url, source: d.ds})
		}
	})
	tp.idle()
	if delHref == "" {
		t.Fatal("delete link not found on about:addresses")
	}
	if len(v.Addresses()) == 0 {
		t.Fatal("about:addresses deleted an address within interstitialInputDelay of shownAt")
	}

	// Now after interstitialInputDelay has elapsed, the action succeeds.
	tp.do(func(d *Doc) {
		d.ds.shownAt = time.Now().Add(-time.Second)
		d.ds.notifyActivation()
		var href string
		d.Document().Node.Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("a") && strings.Contains(n.GetAttr("href"), "delete=") {
				href = n.GetAttr("href")
				return false
			}
			return true
		})
		if href != "" {
			d.ds.navigate(navRequest{url: href, initiator: d.ds.url, source: d.ds})
		}
	})
	tp.idle()
	if len(v.Addresses()) != 0 {
		t.Fatal("about:addresses did not delete address after input delay elapsed")
	}
}

// TestSRPrivilegedFileChooserHiddenTab verifies that a hidden/background tab
// cannot open a file chooser.
func TestSRPrivilegedFileChooserHiddenTab(t *testing.T) {
	opened := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><input id=f type=file>`))
	}))
	defer srv.Close()

	tp := newWebPage(t, func(c *Config) {
		c.OnChooseFiles = func(r FileChooserRequest) {
			opened = true
			r.Reply(nil)
		}
	})
	tp.load(srv.URL + "/")
	tp.SetVisible(false)
	tp.idle()
	tp.do(func(d *Doc) {
		d.ds.notifyActivation()
		n := d.Document().GetElementByID("f")
		if d.ds.openFileChooser(n, true) {
			t.Error("openFileChooser succeeded while tab was hidden")
		}
	})
	if opened {
		t.Error("OnChooseFiles invoked for hidden tab")
	}
}

// TestSRPrivilegedStorageAccessEmbargoAndHidden verifies that repeated
// dismissals embargo RequestStorageAccess and hidden tabs cannot prompt.
func TestSRPrivilegedStorageAccessEmbargoAndHidden(t *testing.T) {
	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })
	var promptsMu sync.Mutex
	var prompts int
	tp := newWebPage(t, func(c *Config) {
		c.Profile = prof
		c.OnPermissionRequest = func(r PermissionRequest, reply func(PermissionDecision)) {
			promptsMu.Lock()
			prompts++
			promptsMu.Unlock()
			reply(PermissionDecision{Dismissed: true})
		}
	})
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/frame" {
			w.Write([]byte(`<!DOCTYPE html><title>child</title>`))
			return
		}
		frameURL := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/frame"
		w.Write([]byte(`<!DOCTYPE html><title>sa</title><iframe id=f src="` + frameURL + `"></iframe>`))
	}))
	defer srv.Close()
	tp.load(srv.URL + "/")
	tp.waitFor("child frame loaded", func(d *Doc) bool { return len(d.ds.childFrames()) == 1 })

	// Hidden tab must not prompt.
	tp.SetVisible(false)
	tp.idle()
	doneHidden := make(chan string, 1)
	tp.do(func(d *Doc) {
		cf := d.ds.childFrames()[0]
		cf.notifyActivation()
		(webHost{cf.h}).RequestStorageAccess(func(errName string) { doneHidden <- errName })
	})
	select {
	case errName := <-doneHidden:
		if errName == "" {
			t.Error("storage access granted while hidden")
		}
	case <-time.After(2 * time.Second):
		t.Error("RequestStorageAccess did not resolve while hidden")
	}
	promptsMu.Lock()
	gotHidden := prompts
	promptsMu.Unlock()
	if gotHidden != 0 {
		t.Fatalf("hidden tab triggered %d storage access prompts", gotHidden)
	}

	// Visible tab: 3 dismissals should embargo further prompts.
	tp.SetVisible(true)
	tp.idle()
	for i := 0; i < 5; i++ {
		done := make(chan string, 1)
		tp.do(func(d *Doc) {
			cf := d.ds.childFrames()[0]
			cf.notifyActivation()
			(webHost{cf.h}).RequestStorageAccess(func(errName string) { done <- errName })
		})
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("RequestStorageAccess timed out")
		}
	}
	promptsMu.Lock()
	got := prompts
	promptsMu.Unlock()
	if got == 0 || got > 3 {
		t.Fatalf("storage access prompted %d times (want 1..3 with dismissal embargo)", got)
	}
}

// TestSRPrivilegedWebAPINetContextHasPage verifies that webapi fetches carry
// engine.PageFromContext so network observation cannot misattribute fetches.
func TestSRPrivilegedWebAPINetContextHasPage(t *testing.T) {
	var seenPage *Page
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" {
			w.Write([]byte("ok"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><script>fetch("/api").then(function(){ document.title="done"; });</script>`))
	}))
	defer srv.Close()

	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	l.Observer = srPageObserver{onFetch: func(ctx context.Context, req *netload.Request) {
		if req.URL != nil && req.URL.Path == "/api" {
			mu.Lock()
			seenPage = PageFromContext(ctx)
			mu.Unlock()
		}
	}}
	tp := newWebPage(t, func(c *Config) { c.Loader = l })
	tp.load(srv.URL + "/")
	tp.waitFor("fetch done", func(d *Doc) bool { return d.Document().Title() == "done" })
	mu.Lock()
	got := seenPage
	mu.Unlock()
	if got != tp.Page {
		t.Fatalf("webapi fetch NetContext PageFromContext = %v, want %p", got, tp.Page)
	}
}

type srPageObserver struct {
	onFetch func(context.Context, *netload.Request)
}

func (o srPageObserver) ObserveFetch(ctx context.Context, req *netload.Request) (func(*netload.Response, error), error) {
	if o.onFetch != nil {
		o.onFetch(ctx, req)
	}
	return nil, nil
}
