package engine

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/download"
	"browser/netload"
	"browser/profile"
)

// A download started by a cross-site frame is a nested navigation for
// cookies: with third-party cookies blocked the frame's site gets no
// cookies and cannot set any, and SameSite=Strict/Lax cookies are never
// sent from a cross-site frame. The same download from a top-level page
// is a top-level navigation and carries them (fable-sec2 CK-4).
func TestFrameDownloadCookieContext(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{} // path -> Cookie header ("-" for none)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/seed":
			for _, c := range []string{"strict=1; SameSite=Strict", "lax=1; SameSite=Lax", "none=1"} {
				w.Header().Add("Set-Cookie", c+"; Path=/")
			}
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>seeded</title>`))
		case "/top":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>top</title><iframe src="` + r.URL.Query().Get("f") + `"></iframe>`))
		case "/frame":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<a id=dl download href="/dl/` + r.URL.Query().Get("n") + `.bin">d</a><script>document.getElementById('dl').click()</script>`))
		default:
			if strings.HasPrefix(r.URL.Path, "/dl/") {
				c := r.Header.Get("Cookie")
				if c == "" {
					c = "-"
				}
				mu.Lock()
				seen[r.URL.Path] = c
				mu.Unlock()
				w.Header().Set("Set-Cookie", "set_"+strings.TrimSuffix(r.URL.Path[4:], ".bin")+"=1; Path=/")
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Write([]byte("data"))
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndexByte(srv.URL, ':'):]
	A, T := "http://127.0.0.1"+port, "http://localhost"+port
	prof := profile.OpenInMemory()
	start := func() *testPage {
		dir := t.TempDir()
		dm := download.NewManager(download.Config{Loader: prof.NewLoader(), Dir: func() string { return dir },
			MarkFromWeb:     func(string, string, string) error { return nil },
			Space:           func(string) (int64, bool) { return 1 << 40, true },
			OneFreeDownload: func() bool { return true }}) // Chromium's limit (the frame's own download)
		t.Cleanup(dm.Close)
		return newWebPage(t, withProfile(prof), func(c *Config) { c.Downloads = dm })
	}
	cookie := func(p string) string {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			c, ok := seen[p]
			mu.Unlock()
			if ok {
				return c
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s never requested", p)
		return ""
	}
	stored := func(name string) bool {
		tu, _ := url.Parse(T + "/")
		for _, c := range prof.Cookies().CookiesForRequest(tu, netload.CookieContext{}) {
			if c.Name == name {
				return true
			}
		}
		return false
	}
	tp := start()
	tp.load(T + "/seed")

	// third-party cookies allowed: a cross-site frame's download gets no
	// SameSite=Strict or Lax cookie (none=1 is Lax by default; a
	// SameSite=None cookie needs https)
	tp.load(A + "/top?f=" + url.QueryEscape(T+"/frame?n=allow"))
	if c := cookie("/dl/allow.bin"); strings.Contains(c, "strict=") || strings.Contains(c, "lax=") || strings.Contains(c, "none=") {
		t.Errorf("cross-site frame download, third-party cookies allowed: Cookie %q, want no SameSite Lax/Strict cookies", c)
	}

	// blocked: nothing sent, nothing stored
	prof.Prefs().Update(func(p *profile.Prefs) { p.ThirdPartyCookies = profile.CookiesBlock })
	tp2 := start()
	tp2.load(A + "/top?f=" + url.QueryEscape(T+"/frame?n=block"))
	if c := cookie("/dl/block.bin"); c != "-" {
		t.Errorf("cross-site frame download, third-party cookies blocked: Cookie %q", c)
	}
	time.Sleep(100 * time.Millisecond)
	if stored("set_block") {
		t.Error("cross-site frame download stored a cookie while third-party cookies are blocked")
	}

	// same site at top level: a top-level navigation, all cookies
	tp3 := start()
	tp3.load(T + "/frame?n=top")
	if c := cookie("/dl/top.bin"); !strings.Contains(c, "strict=1") || !strings.Contains(c, "lax=1") || !strings.Contains(c, "none=1") {
		t.Errorf("top-level download: Cookie %q, want all three", c)
	}
	// a same-site frame keeps its first-party cookies
	tp4 := start()
	tp4.load(T + "/top?f=" + url.QueryEscape(T+"/frame?n=samesite"))
	if c := cookie("/dl/samesite.bin"); !strings.Contains(c, "strict=1") || !strings.Contains(c, "none=1") {
		t.Errorf("same-site frame download: Cookie %q, want first-party cookies", c)
	}
}
