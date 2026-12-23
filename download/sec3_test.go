package download

// Regression tests for security review 3 (DL-1 .. DL-6).

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// DL-1: a same-origin <a download=NAME> whose target redirects to another
// origin must not name the cross-origin body (Chromium drops the
// suggested name); a same-origin redirect keeps it.
func TestSec3RedirectDropsSuggestedName(t *testing.T) {
	victim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"error":"<script>alert(document.domain)</script>"}`))
	}))
	defer victim.Close()
	var attacker *httptest.Server
	attacker = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/go":
			http.Redirect(w, r, victim.URL+"/api/v1/user?q=%3Cscript%3E", http.StatusFound)
		case "/same":
			http.Redirect(w, r, "/file", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{}`))
		}
	}))
	defer attacker.Close()
	m, _ := newTestManager(t, t.TempDir(), nil)
	page := mustParse(t, attacker.URL+"/page")
	start := func(path, origin string) Item {
		t.Helper()
		err := m.Start(Request{URL: mustParse(t, attacker.URL+path), Initiator: page, InitiatorOrigin: origin, TopLevel: page,
			Suggested: "statement.html", Tab: new(int), Activation: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		return waitItem(t, m, lastID(m), finished)
	}
	if it := start("/go", ""); it.Name == "statement.html" || it.State != StateComplete {
		t.Errorf("cross-origin redirect: state=%v name=%q url=%q: the download attribute named another origin's body", it.State, it.Name, it.URL)
	}
	// the engine passes the document's origin (about:srcdoc inherits it)
	if it := start("/go", "null"); it.Name == "statement.html" {
		t.Errorf("opaque initiator: name %q kept across origins", it.Name)
	}
	if it := start("/same", ""); it.Name != "statement.html" {
		t.Errorf("same-origin redirect: name %q, want statement.html", it.Name)
	}
}

// DL-2: the automatic-download permission of an about:srcdoc / data:
// document is the top-level site's (Chromium's DownloadRequestLimiter),
// never one key per URL scheme shared by every site.
func TestSec3LimiterOpaqueInitiatorKey(t *testing.T) {
	srv := httptest.NewServer(&fileServer{data: payload(10)})
	defer srv.Close()
	var asked []string
	m, _ := newTestManager(t, t.TempDir(), func(c *Config) {
		c.AskPermission = func(origin string, reply func(bool)) { asked = append(asked, origin); reply(true) }
	})
	srcdoc := mustParse(t, "about:srcdoc")
	tabA := new(int)
	for i := 0; i < 2; i++ {
		m.Start(Request{URL: mustParse(t, srv.URL), Initiator: srcdoc, TopLevel: mustParse(t, "https://a.example/"), Tab: tabA})
		waitItem(t, m, lastID(m), finished)
	}
	if len(asked) != 1 || asked[0] != "https://a.example" {
		t.Fatalf("prompts %q, want one for https://a.example", asked)
	}
	tabB := new(int)
	n := 0
	for i := 0; i < 5; i++ {
		if err := m.Start(Request{URL: mustParse(t, srv.URL), Initiator: srcdoc, TopLevel: mustParse(t, "https://evil.example/"), Tab: tabB}); err == nil {
			n++
		}
		waitItem(t, m, lastID(m), finished)
	}
	if len(asked) < 2 || asked[1] != "https://evil.example" {
		t.Errorf("evil.example's srcdoc frame downloaded %d files on a.example's Allow; prompts %q", n, asked)
	}
	// the initiator's own origin wins over the scheme of its URL
	tabC := new(int)
	asked = nil
	for i := 0; i < 2; i++ {
		m.Start(Request{URL: mustParse(t, srv.URL), Initiator: srcdoc, InitiatorOrigin: "https://c.example", TopLevel: mustParse(t, "https://top.example/"), Tab: tabC})
		waitItem(t, m, lastID(m), finished)
	}
	if len(asked) != 1 || asked[0] != "https://c.example" {
		t.Errorf("prompts %q, want one for https://c.example", asked)
	}
	// no web origin at all (data: top level): the answer stays with the tab
	asked = nil
	data := mustParse(t, "data:text/html,x")
	tabD, tabE := new(int), new(int)
	for _, tab := range []*int{tabD, tabD, tabD, tabE, tabE} {
		m.Start(Request{URL: mustParse(t, srv.URL), Initiator: data, TopLevel: data, Tab: tab})
		waitItem(t, m, lastID(m), finished)
	}
	if len(asked) != 2 {
		t.Errorf("data: top levels in two tabs: %d prompts %q, want 2 (one per tab, remembered for the tab)", len(asked), asked)
	}
	for _, o := range asked {
		if strings.HasPrefix(o, "http") {
			t.Errorf("prompt names %q for a data: page", o)
		}
	}
}

// DL-3: an executable declared type or content is dangerous and never
// opened, whatever the name says.
func TestSec3ContentVsExtension(t *testing.T) {
	mz := []byte("MZ\x90\x00\x03\x00\x00\x00\x04\x00\x00\x00\xff\xff")
	deb := []byte("!<arch>\ndebian-binary   ")
	for _, c := range []struct {
		in   NameInput
		body []byte
	}{
		{NameInput{Disposition: `attachment; filename="Invoice_2026"`, MIME: "application/x-msdownload"}, mz},
		{NameInput{Disposition: `attachment; filename="Invoice_2026.dat"`, MIME: "application/vnd.microsoft.portable-executable"}, mz},
		{NameInput{Disposition: `attachment; filename="update"`, MIME: "application/vnd.debian.binary-package"}, deb},
		{NameInput{URL: mustParse(t, "https://e.example/get/setup.bin"), MIME: "application/x-msdownload"}, mz},
		{NameInput{Disposition: `attachment; filename="data"`, MIME: "application/octet-stream"}, mz},
		{NameInput{Disposition: `attachment; filename="run"`, MIME: "application/octet-stream"}, []byte("#!/bin/sh\nid\n")},
		{NameInput{Disposition: `attachment; filename="launcher.dat"`, MIME: "text/plain"}, []byte("[Desktop Entry]\nExec=x\n")},
	} {
		n := SuggestFilename(c.in)
		if d := DangerOfContent(n, c.in.MIME, c.body); d != DangerFile {
			t.Errorf("name=%q mime=%q: %v, want dangerous", n, c.in.MIME, d)
		}
	}
	for _, c := range []struct{ name, mime, body string }{
		{"notes.txt", "text/plain", "#!/bin/sh\n"}, // a text document: its handler shows it
		{"a.pdf", "application/pdf", "%PDF-1.7"},
		{"photo.jpg", "image/jpeg", "\xff\xd8\xff"},
		{"data", "application/octet-stream", "hello"},
	} {
		if d := DangerOfContent(c.name, c.mime, []byte(c.body)); d != DangerNone {
			t.Errorf("%q %q: %v, want none", c.name, c.mime, d)
		}
	}

	// end to end: the warning, and Open refuses it after Keep
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/declared":
			w.Header().Set("Content-Type", "application/x-msdownload")
			w.Header().Set("Content-Disposition", `attachment; filename="Invoice_2026"`)
			w.Write(mz)
		default: // generic type, the content tells
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", `attachment; filename="update.dat"`)
			w.Write(append([]byte("\x7fELF\x02\x01\x01"), payload(4000)...))
		}
	}))
	defer srv.Close()
	m, _ := newTestManager(t, t.TempDir(), nil)
	for _, p := range []string{"/declared", "/sniffed"} {
		m.Start(Request{URL: mustParse(t, srv.URL+p), UserInitiated: true})
		it := waitItem(t, m, lastID(m), finished)
		if it.State != StateWarning || it.Warning != WarnDangerous || !it.Executable {
			t.Errorf("%s: state=%v warning=%v executable=%v name=%q, want a dangerous-file warning", p, it.State, it.Warning, it.Executable, it.Name)
			continue
		}
		if err := m.Keep(it.ID); err != nil {
			t.Fatal(err)
		}
		it = waitItem(t, m, it.ID, func(it Item) bool { return it.State == StateComplete })
		if err := m.Open(it.ID, true); err != ErrExecutable {
			t.Errorf("%s: Open(%q) = %v, want ErrExecutable", p, it.Name, err)
		}
	}
}

// DL-3: Open looks at the file as it is now.
func TestSec3OpenSniffsFile(t *testing.T) {
	srv := httptest.NewServer(&fileServer{data: []byte("plain text"), name: "readme", ctype: "text/plain"})
	defer srv.Close()
	m, _ := newTestManager(t, t.TempDir(), nil)
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete {
		t.Fatalf("%+v", it)
	}
	if err := os.WriteFile(it.Path, []byte("MZ\x90\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Open(it.ID, true); err != ErrExecutable {
		t.Errorf("Open of a file that became a PE executable: %v", err)
	}
}

// DL-4: closing a private session removes its partial files.
func TestSec3PrivateLeavesNoPartial(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"v1"`)
		w.Write(payload(4096))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	dir := t.TempDir()
	m, _ := newTestManager(t, dir, func(c *Config) { c.Private = true })
	m.Start(Request{URL: mustParse(t, srv.URL+"/secret-report.bin"), UserInitiated: true})
	waitItem(t, m, lastID(m), func(it Item) bool { return it.Received > 0 })
	m.Close()
	for _, n := range dirNames(t, dir) {
		if strings.HasSuffix(n, partialExt) {
			t.Errorf("private session left %s behind", n)
		}
	}
	// a regular profile keeps it for resumption
	dir2 := t.TempDir()
	m2, _ := newTestManager(t, dir2, func(c *Config) { c.Store = &memStore{} })
	m2.Start(Request{URL: mustParse(t, srv.URL+"/report.bin"), UserInitiated: true})
	waitItem(t, m2, lastID(m2), func(it Item) bool { return it.Received > 0 })
	m2.Close()
	if _, err := os.Lstat(filepath.Join(dir2, "report.bin"+partialExt)); err != nil {
		t.Errorf("regular profile: partial file not kept: %v", err)
	}
}

// DL-5: the referrer recorded in the file's metadata is the one the
// request carried (none for rel=noreferrer / no-referrer; the origin
// only for a cross-origin request under the default policy).
func TestSec3ReferrerFollowsPolicy(t *testing.T) {
	var gotReferer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReferer = r.Header.Get("Referer")
		w.Header().Set("Content-Type", "application/zip")
		w.Write([]byte("PK"))
	}))
	defer srv.Close()
	m, mk := newTestManager(t, t.TempDir(), nil)
	page := mustParse(t, srv.URL+"/reset?token=SECRET-TOKEN-123")
	m.Start(Request{URL: mustParse(t, srv.URL+"/f.zip"), Initiator: page, TopLevel: page, NoReferrer: true,
		ReferrerPolicy: "no-referrer", Tab: new(int), Activation: time.Now()})
	it := waitItem(t, m, lastID(m), finished)
	mk.mu.Lock()
	calls := append([][3]string(nil), mk.calls...)
	mk.mu.Unlock()
	if gotReferer != "" || it.Referrer != "" || len(calls) != 1 || calls[0][2] != "" {
		t.Errorf("no-referrer link: header %q, item %q, metadata %q", gotReferer, it.Referrer, calls)
	}
	// cross-origin, default policy: origin only
	other := mustParse(t, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)+"/f.zip")
	m.Start(Request{URL: other, Initiator: page, TopLevel: page, Tab: new(int), Activation: time.Now()})
	it = waitItem(t, m, lastID(m), finished)
	if strings.Contains(it.Referrer, "SECRET") {
		t.Errorf("cross-origin download recorded referrer %q", it.Referrer)
	}
}

// DL-6: types that run, install, connect or register something when
// opened are flagged (or at least never opened by the browser).
func TestSec3ExtensionGaps(t *testing.T) {
	warn := strings.Fields(`rdp appcontent-ms deskthemepack vsto diagcab diagcfg diagpkg appinstaller msu dqy oqy rqy
odc pyd pyzw wsb wll ahk au3 vbscript its afploc ftploc vncloc nfsloc atloc mailloc saver qlgenerator wdgt xip
shortcut mdimporter safariextz mobileprovision provisionprofile kdelnk flatpakrepo vv remmina ovpn nmconnection service`)
	for _, e := range warn {
		if DangerOf("file."+e) != DangerFile || !IsExecutable("file."+e) {
			t.Errorf(".%s: not flagged dangerous", e)
		}
	}
	for _, e := range strings.Fields(`cab cer crt der one docm dotm xlsm xltm xlam pptm potm ppam ppsm sldm`) {
		if !IsExecutable("file." + e) {
			t.Errorf(".%s: opened by the browser", e)
		}
	}
}
