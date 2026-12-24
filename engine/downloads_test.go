package engine

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/download"
	"browser/netload"
)

func TestCanRenderMustDownload(t *testing.T) {
	render := []string{"", "text/html", "text/plain", "application/json", "image/png", "image/svg+xml", "application/xhtml+xml",
		"text/css", "application/javascript", "application/ld+json", "application/pdf"}
	for _, ct := range render {
		if !canRender(ct) {
			t.Errorf("canRender(%q) = false", ct)
		}
	}
	for _, ct := range []string{"application/zip", "application/octet-stream", "text/csv", "text/calendar",
		"image/x-photoshop", "video/mp4", "application/x-msdownload"} {
		if canRender(ct) {
			t.Errorf("canRender(%q) = true", ct)
		}
	}
	resp := func(status int, ct, cd string) *netload.Response {
		h := http.Header{}
		if cd != "" {
			h.Set("Content-Disposition", cd)
		}
		return &netload.Response{Status: status, ContentType: ct, Header: h}
	}
	cases := []struct {
		r    *netload.Response
		want bool
	}{
		{resp(200, "text/html", "attachment; filename=a.html"), true},
		{resp(200, "text/html", "inline; filename=a.html"), false},
		{resp(200, "text/html", "filename=a.html"), false},
		{resp(200, "text/html", "foo"), true}, // unknown disposition types are attachments
		{resp(200, "application/zip", ""), true},
		{resp(404, "application/zip", "attachment"), false},
		{resp(204, "application/zip", ""), false},
		{resp(200, "text/plain", ""), false},
		{nil, false},
	}
	for i, c := range cases {
		if got := mustDownload(c.r); got != c.want {
			t.Errorf("case %d: mustDownload = %v", i, got)
		}
	}
}

// downloadServer serves pages and files for the download tests.
func downloadServer(t *testing.T, pages map[string]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file.zip":
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("PK\x03\x04zipdata"))
			return
		case "/attach":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Disposition", `attachment; filename="report.html"`)
			w.Write([]byte("<p>report</p>"))
			return
		case "/doc.txt":
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte("plain text"))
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

func newDownloadManager(t *testing.T) (*download.Manager, string) {
	dir := t.TempDir()
	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	m := download.NewManager(download.Config{Loader: l, Dir: func() string { return dir },
		MarkFromWeb: func(string, string, string) error { return nil },
		Space:       func(string) (int64, bool) { return 1 << 40, true },
		// the test harness keeps Chromium's limit (one download per tab
		// without a gesture); the browser's default is off
		// (downloads_auto_test.go)
		OneFreeDownload: func() bool { return true }})
	t.Cleanup(m.Close)
	return m, dir
}

func waitDownloads(t *testing.T, m *download.Manager, n int) []download.Item {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for {
		l := m.List()
		done := 0
		for _, it := range l {
			if it.State != download.StateInProgress {
				done++
			}
		}
		if len(l) >= n && done == len(l) {
			return l
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %d downloads: %+v", n, l)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readDownload(t *testing.T, it download.Item) string {
	t.Helper()
	b, err := os.ReadFile(it.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNavigationBecomesDownload(t *testing.T) {
	srv := downloadServer(t, map[string]string{"/": `<title>home</title><p>home`})
	m, dir := newDownloadManager(t)
	tp := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/")
	tp.load(srv.URL + "/file.zip")
	l := waitDownloads(t, m, 1)
	if l[0].State != download.StateComplete || l[0].Name != "file.zip" || readDownload(t, l[0]) != "PK\x03\x04zipdata" {
		t.Fatalf("download %+v", l[0])
	}
	if u := tp.url(); u != srv.URL+"/" {
		t.Errorf("page navigated to %s", u)
	}
	// Content-Disposition: attachment wins over a renderable type
	tp.load(srv.URL + "/attach")
	l = waitDownloads(t, m, 2)
	if l[0].Name != "report.html" || readDownload(t, l[0]) != "<p>report</p>" {
		t.Fatalf("attachment %+v", l[0])
	}
	if filepath.Dir(l[0].Path) != canonicalDir(dir) {
		t.Errorf("saved in %s", l[0].Path)
	}
	// renderable responses still navigate
	tp.load(srv.URL + "/doc.txt")
	if u := tp.url(); u != srv.URL+"/doc.txt" {
		t.Errorf("text navigation: %s", u)
	}
	// without a manager a download is refused, never rendered (security
	// review 3 DL-7; Chromium headless: download behaviour "deny")
	tp2 := newTestPage(t, false)
	tp2.load(srv.URL + "/file.zip")
	if u := tp2.url(); u == srv.URL+"/file.zip" {
		t.Errorf("no manager: the download was shown as a document at %s", u)
	}
}

func canonicalDir(d string) string {
	if r, err := filepath.EvalSymlinks(d); err == nil {
		return r
	}
	return d
}

func TestDownloadAttribute(t *testing.T) {
	other := downloadServer(t, map[string]string{"/elsewhere": `<title>elsewhere</title>`})
	srv := downloadServer(t, map[string]string{"/": `<title>home</title><style>a{display:block;height:30px}</style>
<a id=same href="/doc.txt" download="nice name.txt">same</a>
<a id=bad href="/doc.txt" download="../../.bashrc">bad</a>
<a id=cross href="` + other.URL + `/elsewhere" download="x.txt">cross</a>
<a id=data href="data:text/plain,hello%20data" download>data</a>`})
	m, _ := newDownloadManager(t)
	tp := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/")
	tp.click("same")
	l := waitDownloads(t, m, 1)
	if l[0].Name != "nice name.txt" || readDownload(t, l[0]) != "plain text" {
		t.Fatalf("download attribute: %+v", l[0])
	}
	tp.click("bad")
	l = waitDownloads(t, m, 2)
	if strings.ContainsAny(l[0].Name, `/\`) || strings.HasPrefix(l[0].Name, ".") {
		t.Fatalf("unsafe name %q", l[0].Name)
	}
	tp.click("data")
	l = waitDownloads(t, m, 3)
	if readDownload(t, l[0]) != "hello data" {
		t.Fatalf("data: download %+v", l[0])
	}
	if u := tp.url(); u != srv.URL+"/" {
		t.Fatalf("navigated to %s", u)
	}
	// a cross-origin download attribute is ignored: the link navigates
	tp.click("cross")
	tp.waitFor("cross-origin navigation", func(d *Doc) bool { return d.URL() == other.URL+"/elsewhere" })
	if n := len(m.List()); n != 3 {
		t.Errorf("%d downloads", n)
	}
}

func TestDownloadSandboxedFrame(t *testing.T) {
	srv := downloadServer(t, map[string]string{
		"/blocked": `<iframe sandbox="allow-scripts" src="/file.zip"></iframe>`,
		"/allowed": `<iframe sandbox="allow-downloads" src="/file.zip"></iframe>`,
		"/plain":   `<iframe src="/file.zip"></iframe>`,
	})
	for _, c := range []struct {
		path string
		want int
	}{{"/blocked", 0}, {"/allowed", 1}, {"/plain", 1}} {
		m, _ := newDownloadManager(t)
		tp := newTestPage(t, false, func(cfg *Config) { cfg.Downloads = m })
		tp.load(srv.URL + c.path)
		time.Sleep(50 * time.Millisecond)
		tp.idle()
		if c.want > 0 {
			waitDownloads(t, m, c.want)
		}
		if n := len(m.List()); n != c.want {
			t.Errorf("%s: %d downloads, want %d", c.path, n, c.want)
		}
		if c.want == 0 && !tp.logs.has("error "+sandboxDownloadMsg) {
			t.Errorf("%s: no console message: %v", c.path, tp.logs.get(""))
		}
	}
}

// A script-generated file: blob URL, download attribute, a.click() and
// an immediate revokeObjectURL (the common web app pattern).
func TestDownloadBlobScript(t *testing.T) {
	m, _ := newDownloadManager(t)
	srv := downloadServer(t, map[string]string{"/": `<title>app</title><script>
function save(){
  var a=document.createElement('a');
  a.href=URL.createObjectURL(new Blob(['col1,col2\n1,2\n'],{type:'text/csv'}));
  a.download='export.csv';
  document.body.appendChild(a);
  a.click();
  URL.revokeObjectURL(a.href);
}
</script>`})
	tp := newWebPage(t, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/")
	tp.Eval("save()")
	l := waitDownloads(t, m, 1)
	if l[0].State != download.StateComplete || l[0].Name != "export.csv" || readDownload(t, l[0]) != "col1,col2\n1,2\n" {
		t.Fatalf("blob download %+v", l[0])
	}
	// a second automatic download without a user gesture needs
	// permission (no AskPermission: refused)
	tp.Eval("save()")
	tp.idle()
	time.Sleep(50 * time.Millisecond)
	if n := len(m.List()); n != 1 {
		t.Errorf("second automatic download allowed (%d downloads)", n)
	}
}

func TestAboutDownloadsPage(t *testing.T) {
	srv := downloadServer(t, map[string]string{"/link": `<a id=l href="about:downloads" style="display:block;height:30px">x</a>`})
	m, _ := newDownloadManager(t)
	tp := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/file.zip")
	waitDownloads(t, m, 1)
	tp.load("about:downloads")
	var html string
	tp.do(func(d *Doc) { html = d.Document().DocumentElement().TextContent() })
	if !strings.Contains(html, "file.zip") || !strings.Contains(html, "Show in folder") || !strings.Contains(html, "Done") {
		t.Fatalf("about:downloads: %q", html)
	}
	// an action URL typed or replayed (no internal initiator) does nothing
	id := m.List()[0].ID
	tp.load("about:downloads?do=remove&id=" + itoa(int(id)) + "&token=00000000000000000000000000000000")
	if len(m.List()) != 1 {
		t.Error("untrusted action ran")
	}
	// web pages cannot open it
	tp.load(srv.URL + "/link")
	tp.click("l")
	time.Sleep(50 * time.Millisecond)
	tp.idle()
	if strings.HasPrefix(tp.url(), "about:downloads") {
		t.Error("a web page navigated to about:downloads")
	}
}
