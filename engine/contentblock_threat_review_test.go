package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/contentblock"
	"browser/dom"
	"browser/download"
	"browser/netload"
	"browser/platform"
)

// Regression tests for the review of the phishing and malware
// protection (threat lists).

// threatService returns a started blocker with the URLhaus threat list
// enabled (list served by a fake fetch) and the own filter rules.
func threatService(t *testing.T, list, rules string) *contentblock.Service {
	t.Helper()
	urlhaus, _ := contentblock.LookupList("urlhaus")
	fetch := func(ctx context.Context, u string) ([]byte, error) {
		if u == urlhaus.URL {
			return []byte(list), nil
		}
		return nil, errors.New("404")
	}
	pol := contentblock.Policy{Enabled: true, Lists: []string{contentblock.BuiltinID, "urlhaus"}}
	svc := contentblock.New(contentblock.Options{Fetch: fetch, Policy: &pol, Rules: rules})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	svc.Start(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for svc.ThreatIndex().Empty() {
		if time.Now().After(deadline) {
			t.Fatal("threat list not loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return svc
}

// openDetails opens the warning page's Details expander.
func openDetails(tp *testPage) {
	tp.do(func(d *Doc) {
		d.Document().Root().Walk(func(e *dom.Node) bool {
			if e.IsHTMLElement("details") {
				e.SetAttribute("open", "")
			}
			return true
		})
	})
}

// A host on a threat list and on a $document rule: "continue anyway"
// on the warning leads to the ordinary block page, whose "Proceed"
// leads to the site (it used to show the warning again forever).
func TestThreatAndDocumentRuleProceed(t *testing.T) {
	svc := threatService(t, "# Title: test\n127.0.0.1\n", "||127.0.0.1^$document\n")
	l := netload.NewLoader()
	l.Blocker = svc
	tp := newWebPage(t, func(c *Config) { c.Loader = l })
	s := newServer(t, map[string]string{"/p": `<!doctype html><title>REAL</title><p id=real>real</p>`})
	tp.load(s.URL + "/p")
	tp.waitFor("warning", func(d *Doc) bool { return strings.Contains(cbDocText(d.Document()), "contains malware") })
	if !markClass(tp, "unsafe", "unsafe") {
		t.Fatal("no continue link")
	}
	openDetails(tp)
	waitInputDelay(t, tp)
	tp.click("unsafe")
	tp.waitFor("block page", func(d *Doc) bool { return d.Document().Title() == "Page blocked" })
	if !markClass(tp, "btn", "proceed") {
		t.Fatal("no Proceed button")
	}
	waitInputDelay(t, tp)
	tp.click("proceed")
	tp.waitFor("real page", func(d *Doc) bool { return hasBox(d, "real") })
}

// Error and block pages commit the URL without its credentials.
func TestBlockedPageHidesUserinfo(t *testing.T) {
	svc := threatService(t, "# Title: test\n127.0.0.1\n", "")
	l := netload.NewLoader()
	l.Blocker = svc
	var mu sync.Mutex
	var seen []string
	tp := newWebPage(t, func(c *Config) {
		c.Loader = l
		c.OnURL = func(u string) { mu.Lock(); seen = append(seen, u); mu.Unlock() }
	})
	// Port 8, not 9: 9 (discard) is a bad port, refused before the threat
	// check, so it would show the bad-port error instead of the warning.
	tp.load("http://accounts.google.com:verify@127.0.0.1:8/login")
	tp.waitFor("warning", func(d *Doc) bool { return strings.Contains(cbDocText(d.Document()), "contains malware") })
	tp.idle()
	var committed, text string
	tp.do(func(d *Doc) { committed, text = d.URL(), cbDocText(d.Document()) })
	if strings.Contains(committed, "@") || strings.Contains(committed, "verify") || committed != "http://127.0.0.1:8/login" {
		t.Errorf("committed URL %q", committed)
	}
	if strings.Contains(text, "verify@") {
		t.Errorf("credentials on the page: %s", text)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, u := range seen {
		if strings.Contains(u, "verify") {
			t.Errorf("OnURL(%q)", u)
		}
	}
}

// Downloads stay refused after "continue anyway": data: and blob: links
// of a listed page, a redirect through a listed host, a frame that
// redirects from a listed host.
func TestThreatDownloadBypasses(t *testing.T) {
	svc := threatService(t, "# Title: test\n127.0.0.1\n", "")
	dlDir := t.TempDir()
	l := netload.NewLoader()
	l.Blocker = svc
	dm := download.NewManager(download.Config{Loader: l, Dir: func() string { return dlDir }})
	t.Cleanup(dm.Close)
	tp := newWebPage(t, func(c *Config) { c.Loader = l; c.Downloads = dm })

	payload := base64.StdEncoding.EncodeToString([]byte("PAYLOAD"))
	var mu sync.Mutex
	var listed, other string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hu, lu := listed, other
		mu.Unlock()
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><title>evil</title>
<a id=dldata href="data:application/octet-stream;base64,` + payload + `" download="drop-data.txt">data</a>
<a id=dlblob href="#" download="drop-blob.txt">blob</a>
<script>document.getElementById("dlblob").href = URL.createObjectURL(new Blob(["BLOB"]))</script>`))
		case "/redir":
			http.Redirect(w, r, lu+"/payload?n=drop-redir.txt", http.StatusFound)
		case "/start":
			http.Redirect(w, r, hu+"/redir", http.StatusFound)
		case "/payload":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", `attachment; filename="`+r.URL.Query().Get("n")+`"`)
			w.Write([]byte("PAYLOAD"))
		case "/frame-redir":
			http.Redirect(w, r, lu+"/payload?n=drop-frame.txt", http.StatusFound)
		case "/frame":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><iframe src="` + hu + `/frame-redir"></iframe>`))
		}
	}))
	defer srv.Close()
	mu.Lock()
	listed, other = srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	mu.Unlock()
	svc.AllowThreat(cbURL(listed + "/page")) // "continue anyway"

	refused := func(what string, n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(tp.logs.get("error Download of ")) < n && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := len(tp.logs.get("error Download of ")); got < n {
			t.Errorf("%s: %d refusals logged, want %d (%q)", what, got, n, tp.logs.get("error "))
		}
	}
	tp.load(listed + "/page")
	tp.waitFor("listed page", func(d *Doc) bool { return hasBox(d, "dldata") })
	tp.click("dldata")
	refused("data: link", 1)
	tp.click("dlblob")
	refused("blob: link", 2)
	tp.load(other + "/start") // other -> listed -> other (attachment)
	refused("redirect through a listed host", 3)
	tp2 := newWebPage(t, func(c *Config) { c.Loader = l; c.Downloads = dm })
	tp2.load(other + "/frame")
	deadline := time.Now().Add(5 * time.Second)
	for len(tp2.logs.get("error Download of ")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(tp2.logs.get("error Download of ")) == 0 {
		t.Errorf("frame redirect from a listed host: no refusal (%q)", tp2.logs.get("error "))
	}
	time.Sleep(100 * time.Millisecond)
	for _, f := range []string{"drop-data.txt", "drop-blob.txt", "drop-redir.txt", "drop-frame.txt"} {
		if _, err := os.Stat(filepath.Join(dlDir, f)); err == nil {
			t.Errorf("%s was downloaded", f)
		}
	}
}

// The interstitial input delay counts from when the page is visible: a
// block page laid out in a background tab ignores a click that comes
// right after the tab is shown.
func TestInterstitialDelayAfterShown(t *testing.T) {
	tp, _ := cbTestPage(t, "||127.0.0.1^$document\n", nil)
	s := newServer(t, map[string]string{"/malware": `<!doctype html><title>MALWARE</title><p id=real>blocked site content</p>`})
	tp.SetVisible(false)
	tp.load(s.URL + "/malware")
	tp.waitFor("block page", func(d *Doc) bool { return d.Document().Title() == "Page blocked" })
	time.Sleep(interstitialInputDelay + 50*time.Millisecond)
	var shown bool
	tp.do(func(d *Doc) { shown = !d.ds.shownAt.IsZero() })
	if shown {
		t.Error("shownAt set while the tab is hidden")
	}
	tp.SetVisible(true)
	if !markClass(tp, "btn", "proceed") {
		t.Fatal("no Proceed button")
	}
	tp.waitFor("shown", func(d *Doc) bool { return !d.ds.shownAt.IsZero() })
	x, y := tp.center("proceed")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	var title string
	tp.do(func(d *Doc) { title = d.Document().Title() })
	if title != "Page blocked" {
		t.Fatalf("a click right after the tab was shown went past the block page: %q", title)
	}
	// hidden again: the delay counts anew
	tp.SetVisible(false)
	tp.idle()
	tp.do(func(d *Doc) { shown = !d.ds.shownAt.IsZero() })
	if shown {
		t.Error("shownAt kept while hidden")
	}
	tp.SetVisible(true)
	waitInputDelay(t, tp)
	tp.click("proceed")
	tp.waitFor("site", func(d *Doc) bool { return d.Document().Title() == "MALWARE" })
}

// "Proceed" on the block page of a view-source: navigation shows the
// source, not the page.
func TestBlockPageProceedKeepsViewSource(t *testing.T) {
	tp, _ := cbTestPage(t, "||127.0.0.1^$document\n", nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><title>REAL</title><p id=real>real</p>`})
	tp.load("view-source:" + s.URL + "/p")
	tp.waitFor("block page", func(d *Doc) bool { return d.Document().Title() == "Page blocked" })
	if !markClass(tp, "btn", "proceed") {
		t.Fatal("no Proceed button")
	}
	waitInputDelay(t, tp)
	tp.click("proceed")
	tp.waitFor("source", func(d *Doc) bool { return strings.Contains(cbDocText(d.Document()), "<title>REAL</title>") })
	tp.do(func(d *Doc) {
		if !d.ds.viewSource || hasBox(d, "real") {
			t.Error("the page was rendered, not its source")
		}
	})
}
