package engine

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"browser/download"
	"browser/netload"
	"browser/profile"
)

// Automatic downloads are off by default: a download a page starts
// without a user gesture asks (no free first download, unlike Chromium),
// a link click or a typed URL does not.

type autoDLAsks struct {
	mu   sync.Mutex
	asks []string
	tabs []any
}

func (a *autoDLAsks) list() ([]string, []any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.asks...), append([]any(nil), a.tabs...)
}

// strictDownloadManager is a manager with the browser's defaults: no
// free download; prompts are recorded and refused by the user.
func strictDownloadManager(t *testing.T) (*download.Manager, *autoDLAsks, *profile.PrefStore) {
	dir := t.TempDir()
	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	a := &autoDLAsks{}
	store := profile.NewMemoryPrefs(profile.DefaultPrefs())
	m := download.NewManager(download.Config{Loader: l, Dir: func() string { return dir },
		MarkFromWeb: func(string, string, string) error { return nil },
		Space:       func(string) (int64, bool) { return 1 << 40, true },
		Permissions: store,
		AskTabPermission: func(tab any, origin string, decide func(allow, user bool)) {
			a.mu.Lock()
			a.asks, a.tabs = append(a.asks, origin), append(a.tabs, tab)
			a.mu.Unlock()
			go decide(false, false) // not answered: nothing is remembered
		}})
	t.Cleanup(m.Close)
	return m, a, store
}

func autoDLServer(t *testing.T) *httptest.Server {
	pages := map[string]string{
		"/script": `<title>s</title><script>setTimeout(function(){var a=document.createElement('a');a.href='/file.zip';a.download='x.zip';document.body.appendChild(a);a.click()},0)</script>`,
		"/nav":    `<title>n</title><script>setTimeout(function(){location.href='/file.zip'},0)</script>`,
		"/meta":   `<title>m</title><meta http-equiv="refresh" content="0;url=/redir">`,
		"/link":   `<title>l</title><style>a{display:block;height:30px}</style><a id=l href="/redir">get</a>`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file.zip":
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("PK\x03\x04zipdata"))
			return
		case "/redir":
			http.Redirect(w, r, "/file.zip", http.StatusFound)
			return
		}
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// waitAsked waits for a prompt naming origin and checks it belongs to
// the page's tab and that nothing was downloaded.
func waitAsked(t *testing.T, tp *testPage, m *download.Manager, a *autoDLAsks, origin string) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for {
		asks, tabs := a.list()
		if len(asks) > 0 {
			if asks[0] != origin {
				t.Errorf("asked for %q, want %q", asks[0], origin)
			}
			if tabs[0] != tp.Page {
				t.Errorf("prompt for tab %v, want the page", tabs[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no prompt; downloads: %+v", m.List())
		}
		tp.idle()
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	for _, it := range m.List() {
		if it.State == download.StateComplete {
			t.Errorf("downloaded without permission: %+v", it)
		}
	}
}

func TestAutoDownloadScriptAsks(t *testing.T) {
	srv := autoDLServer(t)
	for _, path := range []string{"/script", "/nav"} {
		t.Run(path, func(t *testing.T) {
			m, a, _ := strictDownloadManager(t)
			tp := newWebPage(t, func(c *Config) { c.Downloads = m })
			tp.load(srv.URL + path)
			waitAsked(t, tp, m, a, srv.URL)
		})
	}
}

func TestAutoDownloadRedirectAsks(t *testing.T) {
	srv := autoDLServer(t)
	m, a, _ := strictDownloadManager(t)
	tp := newWebPage(t, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/meta") // meta refresh to a redirect to a file, no gesture
	waitAsked(t, tp, m, a, srv.URL)
}

func TestAutoDownloadLinkClickDoesNotAsk(t *testing.T) {
	srv := autoDLServer(t)
	m, a, _ := strictDownloadManager(t)
	tp := newWebPage(t, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/link")
	tp.click("l") // a link to a redirect to a file
	l := waitDownloads(t, m, 1)
	if l[0].State != download.StateComplete {
		t.Errorf("link click: %+v", l[0])
	}
	// a typed URL that turns out to be a file: browser-initiated
	tp.Navigate(srv.URL + "/redir")
	l = waitDownloads(t, m, 2)
	if l[len(l)-1].State != download.StateComplete {
		t.Errorf("typed URL: %+v", l[len(l)-1])
	}
	if asks, _ := a.list(); len(asks) != 0 {
		t.Errorf("asked: %v", asks)
	}
}

func TestAutoDownloadStoredDecision(t *testing.T) {
	srv := autoDLServer(t)
	m, a, store := strictDownloadManager(t)
	if err := download.SetAutoDownloadDecision(store, srv.URL, profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	tp := newWebPage(t, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/nav")
	l := waitDownloads(t, m, 1)
	if l[0].State != download.StateComplete {
		t.Errorf("allowed site: %+v", l[0])
	}
	if asks, _ := a.list(); len(asks) != 0 {
		t.Errorf("asked: %v", asks)
	}
}
