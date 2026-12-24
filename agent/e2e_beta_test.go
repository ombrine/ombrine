package agent

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"browser/mcp"
	"browser/profile"
)

// Regression tests for the issues two AI agents found when they
// beta-tested the MCP server (snapshot size, failed navigations,
// timeouts, input types, stale refs, side effects of clicks, scopes,
// attached-mode tab ownership, PDF text).

// betaServer serves the pages of these tests.
func betaServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	html := func(w http.ResponseWriter, s string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, s)
	}
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString("<!doctype html><title>Big</title><h1>Top heading</h1>")
		for i := 0; i < 1500; i++ {
			if i%100 == 0 {
				fmt.Fprintf(&b, "<h2>Section %d</h2>", i/100)
			}
			fmt.Fprintf(&b, `<p><a href="/item?id=%d&tracking=%s">Item number %d</a></p>`, i, strings.Repeat("x", 120), i)
		}
		b.WriteString("<h2>Last section</h2><p>The end.</p>")
		html(w, b.String())
	})
	mux.HandleFunc("/inputs", func(w http.ResponseWriter, r *http.Request) {
		html(w, `<!doctype html><title>Inputs</title>
<label>Start <input type=date id=d></label>
<label>Avatar <input type=file id=f></label>
<label>Secret <input type=password id=p></label>
<div contenteditable=true id=ce>Rich text body</div>
<button id=b onclick="document.getElementById('dlg').showModal()">Open</button>
<dialog id=dlg><p>Modal body</p></dialog>`)
	})
	mux.HandleFunc("/side", func(w http.ResponseWriter, r *http.Request) {
		html(w, `<!doctype html><title>Side effects</title>
<a href="/second" target=_blank id=nt>New tab link</a>
<a href="/dl" id=dl>Download link</a>`)
	})
	mux.HandleFunc("/second", func(w http.ResponseWriter, r *http.Request) {
		html(w, `<!doctype html><title>Second</title><p>Second page.</p>`)
	})
	mux.HandleFunc("/dl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="r.csv"`)
		io.WriteString(w, "a,b\n1,2\n")
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(4 * time.Second):
		case <-r.Context().Done():
			return
		}
		html(w, `<!doctype html><title>Slow</title><p>late</p>`)
	})
	mux.HandleFunc("/upform", func(w http.ResponseWriter, r *http.Request) {
		html(w, `<!doctype html><title>Upload</title><form method=post action=/up enctype=multipart/form-data>
<input type=file name=doc aria-label="Document"><input name=note value=hi><button>Send</button></form>`)
	})
	mux.HandleFunc("/up", func(w http.ResponseWriter, r *http.Request) {
		f, fh, err := r.FormFile("doc")
		if err != nil {
			html(w, "<title>upload error</title>"+err.Error())
			return
		}
		b, _ := io.ReadAll(f)
		html(w, fmt.Sprintf("<title>got %s %d %q %s</title>", fh.Filename, len(b), b, r.FormValue("note")))
	})
	mux.HandleFunc("/doc.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		io.WriteString(w, testPDF)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// testPDF is a one-page PDF with one line of text (xref offsets exact).
var testPDF = func() string {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 144] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		"<< /Length 55 >>\nstream\nBT /F1 18 Tf 20 80 Td (Invoice total: 123.45 EUR) Tj ET\nendstream",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.String()
}()

func TestE2ESnapshotBudget(t *testing.T) {
	h := newHarness(t, testScopes(), ControllerConfig{})
	srv := betaServer(t)
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/big"}, false)
	snap, _ := h.call("browser_snapshot", nil, false)
	if len(snap) > 33000 {
		t.Errorf("default snapshot is %d chars, want at most about 32000", len(snap))
	}
	if strings.Contains(snap, "[url=") || strings.Contains(snap, "tracking=") {
		t.Error("link URLs are in the default snapshot")
	}
	for _, want := range []string{`heading "Top heading"`, "more nodes do not fit", `heading "Last section"`, "cut:"} {
		if !strings.Contains(snap, want) {
			t.Errorf("snapshot lacks %q", want)
		}
	}
	// the summarized headings carry refs that expand their part
	m := regexp.MustCompile(`heading "Section 14" \[level=2\] \[ref=(e\d+)\]`).FindStringSubmatch(snap)
	if m == nil {
		t.Fatalf("no ref for a summarized heading:\n%s", snap[len(snap)-3000:])
	}
	small, _ := h.call("browser_snapshot", map[string]any{"max_chars": 5000}, false)
	if len(small) > 6000 {
		t.Errorf("max_chars 5000 gave %d chars", len(small))
	}
	withURLs, _ := h.call("browser_snapshot", map[string]any{"urls": true, "max_chars": 8000}, false)
	if !strings.Contains(withURLs, "[url=") {
		t.Error("urls:true gives no URLs")
	}
	big, _ := h.call("browser_snapshot", map[string]any{"max_nodes": 20000, "max_chars": 1000000}, false)
	if !strings.Contains(big, `"Item number 1499"`) {
		t.Error("an explicit large budget does not give the whole page")
	}
}

func TestE2ENavigationOutcomes(t *testing.T) {
	h := newHarness(t, testScopes(), ControllerConfig{})
	srv := betaServer(t)
	out, res := h.call("browser_navigate", map[string]any{"url": srv.URL + "/missing"}, false)
	if !strings.Contains(out, "Status: 404") || !strings.Contains(out, "HTTP 404") {
		t.Errorf("404 navigation: %s", out)
	}
	_ = res
	out, _ = h.call("browser_navigate", map[string]any{"url": srv.URL + "/second"}, false)
	if !strings.Contains(out, "Status: 200 OK") || !strings.HasPrefix(out, "Loaded.") {
		t.Errorf("ok navigation: %s", out)
	}
	// connection refused: a closed port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + ln.Addr().String() + "/"
	ln.Close()
	_, res = h.call("browser_navigate", map[string]any{"url": dead}, true)
	if txt := res.Text(); !strings.Contains(txt, "Navigation failed: connection refused") || strings.Contains(txt, "netload") {
		t.Errorf("refused: %s", txt)
	}
	// TLS: an untrusted certificate
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hi") }))
	defer tlsSrv.Close()
	_, res = h.call("browser_navigate", map[string]any{"url": tlsSrv.URL + "/"}, true)
	if txt := res.Text(); !strings.Contains(txt, "TLS certificate error") || strings.Contains(txt, "netload") || strings.Contains(txt, "x509") {
		t.Errorf("tls: %s", txt)
	}
	// timeout: loading:true with the URL in flight, not the old page
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/second"}, false)
	out, _ = h.call("browser_navigate", map[string]any{"url": srv.URL + "/slow", "timeout": 1}, false)
	if !strings.Contains(out, "loading: true") || !strings.Contains(out, "/slow") || strings.Contains(out, "Title: Second") {
		t.Errorf("timeout: %s", out)
	}
	// a dialog does not block navigating away
	out, _ = h.call("browser_navigate", map[string]any{"url": "data:text/html,<script>alert('x')</script>"}, false)
	if !strings.Contains(out, "alert") {
		t.Logf("navigate to alert page: %s", out)
	}
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/second"}, false)
}

func TestE2EInputMarksAndRefs(t *testing.T) {
	h := newHarness(t, testScopes(), ControllerConfig{})
	srv := betaServer(t)
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/inputs"}, false)
	snap, _ := h.call("browser_snapshot", nil, false)
	for _, want := range []string{"[type=date]", "[type=file]", "[type=password]", "[editable]", "Rich text body"} {
		if !strings.Contains(snap, want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snap)
		}
	}
	old := ref(t, snap, "button", "Open")
	h.call("browser_click", map[string]any{"ref": old}, false)
	snap2, _ := h.call("browser_snapshot", nil, false)
	if !strings.Contains(snap2, "[modal]") {
		t.Errorf("no [modal] mark:\n%s", snap2)
	}
	// the page behind a modal dialog is inert: the button is not clickable
	if _, res := h.call("browser_click", map[string]any{"ref": old}, true); !strings.Contains(res.Text(), "covered") && !strings.Contains(res.Text(), "inert") && !strings.Contains(res.Text(), "modal") {
		t.Errorf("click behind the modal dialog: %s", res.Text())
	}
	_, res := h.call("browser_click", map[string]any{"ref": "e987654"}, true)
	if !strings.Contains(res.Text(), "no snapshot or query") {
		t.Errorf("never-existing ref: %s", res.Text())
	}
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/second"}, false)
	_, res = h.call("browser_click", map[string]any{"ref": old}, true)
	if !strings.Contains(res.Text(), "stale") || !strings.Contains(res.Text(), "navigated") {
		t.Errorf("stale ref after navigation: %s", res.Text())
	}
}

func TestE2EClickSideEffects(t *testing.T) {
	h := newHarness(t, testScopes(), ControllerConfig{})
	srv := betaServer(t)
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/side"}, false)
	snap, _ := h.call("browser_snapshot", nil, false)
	out, _ := h.call("browser_click", map[string]any{"ref": ref(t, snap, "link", "New tab link")}, false)
	if !strings.Contains(out, "A new tab opened: t2") {
		t.Errorf("click opening a tab: %s", out)
	}
	out, _ = h.call("browser_click", map[string]any{"ref": ref(t, snap, "link", "Download link")}, false)
	if !strings.Contains(out, "download was refused") {
		t.Errorf("click on a download: %s", out)
	}
	out, _ = h.call("browser_tabs", map[string]any{"action": "close", "id": "t2"}, false)
	if !strings.Contains(out, "Closed tab t2") || !strings.Contains(out, "Second") {
		t.Errorf("tab close: %s", out)
	}
}

func TestE2EPDFText(t *testing.T) {
	h := newHarness(t, testScopes(), ControllerConfig{})
	srv := betaServer(t)
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/doc.pdf"}, false)
	h.call("browser_wait_for", map[string]any{"text": "Invoice total", "timeout": 10}, false)
	txt, _ := h.call("browser_text", nil, false)
	if !strings.Contains(txt, "Invoice total: 123.45 EUR") {
		t.Errorf("PDF text missing from browser_text:\n%s", txt)
	}
	snap, _ := h.call("browser_snapshot", nil, false)
	if !strings.Contains(snap, "Invoice total: 123.45 EUR") {
		t.Errorf("PDF text missing from the snapshot:\n%s", snap)
	}
}

// Tools whose permission the stdio session lacks are not listed, and
// the errors name the option that grants them.
func TestE2EScopedToolsList(t *testing.T) {
	h := newHarness(t, DefaultIsolatedScopes(), ControllerConfig{TemporaryProfile: true})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tools, err := h.c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.Name] = true
	}
	for _, hidden := range []string{"browser_evaluate", "browser_upload_file", "browser_history_search", "browser_downloads"} {
		if names[hidden] {
			t.Errorf("%s listed without its permission", hidden)
		}
	}
	for _, shown := range []string{"browser_snapshot", "browser_click", "browser_navigate"} {
		if !names[shown] {
			t.Errorf("%s not listed", shown)
		}
	}
	_, res := h.call("browser_evaluate", map[string]any{"expression": "1"}, true)
	if !strings.Contains(res.Text(), "-mcp-eval") {
		t.Errorf("eval refusal: %s", res.Text())
	}
	_, res = h.call("browser_downloads", nil, true)
	if !strings.Contains(res.Text(), "temporary profile") || strings.Contains(res.Text(), "including browser_data)") {
		t.Errorf("browser_data refusal: %s", res.Text())
	}
}

// In attached mode a session sees only the tabs it opened: tabs of
// ended sessions are not handed to new ones.
func TestAttachedTabOwnership(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	prof := profile.OpenInMemory()
	defer prof.Close()
	host := NewHeadless(HeadlessConfig{Profile: prof, Width: 400, Height: 300})
	defer host.Close()
	ctl := NewController(ControllerConfig{Host: host, Mode: Attached})
	open := func(label string) (*mcp.Client, *mcp.Session, func()) {
		sess := ctl.NewSession("http", label, Scopes{ScopeInspect: true, ScopeInteract: true})
		cr, sw := io.Pipe()
		sr, cw := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		go func() { _ = ctl.Server().ServeStdio(ctx, sr, sw, sess); sw.Close() }()
		c := mcp.NewStdioClient(cr, cw, mcp.Implementation{Name: "same-name", Version: "1"})
		return c, sess, func() { c.Close(); cw.Close(); cancel(); sess.Close() }
	}
	callText := func(c *mcp.Client, name string, args map[string]any) string {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := c.CallTool(ctx, name, args, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Text()
	}
	a, _, endA := open("agent")
	out := callText(a, "browser_tabs", map[string]any{"action": "new"})
	m := regexp.MustCompile(`Opened tab (t\d+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("new tab: %s", out)
	}
	if list := callText(a, "browser_tabs", nil); !strings.Contains(list, m[1]) {
		t.Fatalf("owner does not see its tab: %s", list)
	}
	endA()
	b, _, endB := open("agent")
	defer endB()
	if list := callText(b, "browser_tabs", nil); strings.Contains(list, m[1]) || !strings.HasPrefix(list, "0 tab(s)") {
		t.Errorf("a new session inherited tabs: %s", list)
	}
}


// TestE2EUploadMultipart: browser_upload_file, then a real multipart
// POST carries the file's name and bytes; the snapshot shows the choice.
func TestE2EUploadMultipart(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.txt"), []byte("hello upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	scopes := testScopes()
	scopes[ScopeUpload] = true
	h := newHarness(t, scopes, ControllerConfig{UploadDir: dir})
	srv := betaServer(t)
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/upform"}, false)
	snap, _ := h.call("browser_snapshot", nil, false)
	m := regexp.MustCompile(`button "Document" \[type=file\] \[ref=(e\d+)\]|"Document"[^\n]*\[ref=(e\d+)\]`).FindStringSubmatch(snap)
	if m == nil {
		t.Fatalf("no file input in:\n%s", snap)
	}
	ref := m[1] + m[2]
	h.call("browser_upload_file", map[string]any{"ref": ref, "paths": []string{"report.txt"}}, false)
	snap, _ = h.call("browser_snapshot", nil, false)
	if !strings.Contains(snap, `[files="report.txt"]`) {
		t.Errorf("snapshot does not show the chosen file:\n%s", snap)
	}
	b := regexp.MustCompile(`button "Send" \[ref=(e\d+)\]`).FindStringSubmatch(snap)
	if b == nil {
		t.Fatalf("no Send button:\n%s", snap)
	}
	out, _ := h.call("browser_click", map[string]any{"ref": b[1]}, false)
	if !strings.Contains(out, "got report.txt 12") || !strings.Contains(out, "hello upload") {
		t.Errorf("multipart POST did not carry the file:\n%s", out)
	}
}
