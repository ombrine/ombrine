package download

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
)

type memStore struct {
	mu   sync.Mutex
	data []byte
}

func (s *memStore) Load() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.data...)
}
func (s *memStore) Save(d []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = append([]byte(nil), d...)
	return nil
}

type marks struct {
	mu    sync.Mutex
	calls [][3]string
}

func (mk *marks) mark(p, src, ref string) error {
	mk.mu.Lock()
	defer mk.mu.Unlock()
	mk.calls = append(mk.calls, [3]string{p, src, ref})
	return nil
}

func testLoader() *netload.Loader {
	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	return l
}

func newTestManager(t *testing.T, dir string, mod func(*Config)) (*Manager, *marks) {
	t.Helper()
	mk := &marks{}
	cfg := Config{Loader: testLoader(), Dir: func() string { return dir }, MarkFromWeb: mk.mark,
		Space: func(string) (int64, bool) { return 1 << 40, true }}
	if mod != nil {
		mod(&cfg)
	}
	m := NewManager(cfg)
	t.Cleanup(m.Close)
	return m, mk
}

func mustParse(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// waitState waits until download id reaches a state accepted by ok.
func waitItem(t *testing.T, m *Manager, id int64, ok func(Item) bool) Item {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		it, found := m.Get(id)
		if found && ok(it) {
			return it
		}
		if time.Now().After(deadline) {
			t.Fatalf("download %d: timed out in state %v (%s) %+v", id, it.State, it.Err, it)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func finished(it Item) bool {
	return it.State != StateInProgress && it.State != StatePaused
}

func lastID(m *Manager) int64 {
	ids := m.sortedIDs()
	if len(ids) == 0 {
		return 0
	}
	return ids[len(ids)-1]
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// fileServer serves data with optional Range support.
type fileServer struct {
	data     []byte
	name     string // Content-Disposition filename
	ctype    string
	ranges   bool
	cutAfter int64 // first plain response: close the connection after this many bytes
	slow     chan struct{}
	gotRange atomic.Value
	gotIf    atomic.Value
	hits     atomic.Int32
}

func (fs *fileServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := fs.hits.Add(1)
	ct := fs.ctype
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	if fs.name != "" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+fs.name+`"`)
	}
	if fs.ranges {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"v1"`)
	}
	rg := r.Header.Get("Range")
	fs.gotRange.Store(rg)
	fs.gotIf.Store(r.Header.Get("If-Range"))
	if fs.ranges && strings.HasPrefix(rg, "bytes=") && r.Header.Get("If-Range") == `"v1"` {
		start, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"), 10, 64)
		if start >= int64(len(fs.data)) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.Itoa(len(fs.data)-1)+"/"+strconv.Itoa(len(fs.data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(fs.data)-int(start)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(fs.data[start:])
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(fs.data)))
	if fs.cutAfter > 0 && n == 1 {
		w.Write(fs.data[:fs.cutAfter])
		w.(http.Flusher).Flush()
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
			}
		}
		return
	}
	if fs.slow != nil {
		half := len(fs.data) / 2
		w.Write(fs.data[:half])
		w.(http.Flusher).Flush()
		select {
		case <-fs.slow:
		case <-r.Context().Done():
			return
		}
		w.Write(fs.data[half:])
		return
	}
	w.Write(fs.data)
}

func payload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}
	return b
}

func TestDownloadBasic(t *testing.T) {
	dir := t.TempDir()
	fs := &fileServer{data: payload(200 << 10), name: "report.pdf", ctype: "application/pdf"}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	store := &memStore{}
	m, mk := newTestManager(t, dir, func(c *Config) { c.Store = store })
	started := make(chan Item, 1)
	m.cfg.OnStart = func(it Item) { started <- it }
	if err := m.Start(Request{URL: mustParse(t, srv.URL+"/x?id=1"), UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	<-started
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete || it.Name != "report.pdf" || it.Total != int64(len(fs.data)) || it.Received != it.Total {
		t.Fatalf("item %+v", it)
	}
	got, err := os.ReadFile(filepath.Join(dir, "report.pdf"))
	if err != nil || !bytes.Equal(got, fs.data) {
		t.Fatalf("file: %v (%d bytes)", err, len(got))
	}
	if names := dirNames(t, dir); len(names) != 1 {
		t.Errorf("dir holds %v", names)
	}
	if len(mk.calls) != 1 || mk.calls[0][1] != srv.URL+"/x?id=1" {
		t.Errorf("mark of the web: %v", mk.calls)
	}
	// a second download of the same name is deduplicated
	m.Start(Request{URL: mustParse(t, srv.URL+"/x?id=2"), UserInitiated: true})
	it2 := waitItem(t, m, lastID(m), finished)
	if it2.Name != "report (1).pdf" {
		t.Errorf("dedup name %q", it2.Name)
	}
	// the list survives a restart
	m.Close()
	m2, _ := newTestManager(t, dir, func(c *Config) { c.Store = store })
	l := m2.List()
	if len(l) != 2 || l[0].Name != "report (1).pdf" || l[1].State != StateComplete {
		t.Fatalf("reloaded list %+v", l)
	}
	// removed files show as missing
	os.Remove(filepath.Join(dir, "report.pdf"))
	m2.Refresh()
	if it, _ := m2.Get(l[1].ID); !it.Missing {
		t.Error("missing file not detected")
	}
}

func TestDownloadPrivateNoURLs(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(1000), name: "a.bin"})
	defer srv.Close()
	m, mk := newTestManager(t, dir, func(c *Config) { c.Private = true })
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	waitItem(t, m, lastID(m), finished)
	if len(mk.calls) != 1 || mk.calls[0][1] != "" || mk.calls[0][2] != "" {
		t.Errorf("private mark: %v", mk.calls)
	}
}

// A navigation response handed over with its stream.
func TestDownloadHandover(t *testing.T) {
	dir := t.TempDir()
	fs := &fileServer{data: payload(3 << 20), ctype: "application/zip"}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	l := testLoader()
	l.MaxBodySize = 1 << 20 // smaller than the file
	ctx, cancel := context.WithCancel(context.Background())
	resp, st, err := l.FetchStream(ctx, netload.Request{URL: mustParse(t, srv.URL+"/files/archive.zip"), Dest: netload.DestDocument})
	if err != nil || st == nil {
		t.Fatalf("fetch: %v", err)
	}
	m, _ := newTestManager(t, dir, nil)
	if err := m.StartResponse(Request{UserInitiated: true}, resp, st, cancel); err != nil {
		t.Fatal(err)
	}
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete || it.Name != "archive.zip" {
		t.Fatalf("item %+v", it)
	}
	got, _ := os.ReadFile(it.Path)
	if !bytes.Equal(got, fs.data) || fs.hits.Load() != 1 {
		t.Errorf("content %d bytes, %d requests", len(got), fs.hits.Load())
	}
}

// A complete body (blob:, data:).
func TestDownloadBody(t *testing.T) {
	dir := t.TempDir()
	m, _ := newTestManager(t, dir, nil)
	u := mustParse(t, "data:text/csv,a,b")
	resp := &netload.Response{URL: u, Status: 200, ContentType: "text/csv", Header: http.Header{}, Body: []byte("a,b\n")}
	m.StartResponse(Request{URL: u, Suggested: "../../etc/passwd", UserInitiated: true}, resp, nil, nil)
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete || filepath.Dir(it.Path) != canonical(dir) || strings.Contains(it.Name, "/") {
		t.Fatalf("item %+v", it)
	}
	if b, _ := os.ReadFile(it.Path); string(b) != "a,b\n" {
		t.Errorf("content %q", b)
	}
}

func TestDownloadAutoResume(t *testing.T) {
	dir := t.TempDir()
	fs := &fileServer{data: payload(1 << 20), name: "big.iso", ranges: true, cutAfter: 300 << 10}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	m, _ := newTestManager(t, dir, nil)
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete {
		t.Fatalf("item %+v", it)
	}
	if rg := fs.gotRange.Load(); rg != "bytes=307200-" || fs.gotIf.Load() != `"v1"` {
		t.Errorf("resume request Range %v If-Range %v", rg, fs.gotIf.Load())
	}
	got, _ := os.ReadFile(it.Path)
	if !bytes.Equal(got, fs.data) {
		t.Errorf("resumed content differs (%d bytes)", len(got))
	}
}

// Without range support a cut connection fails the download (no corrupt
// file is completed) and Retry starts over.
func TestDownloadTruncatedRetry(t *testing.T) {
	dir := t.TempDir()
	fs := &fileServer{data: payload(500 << 10), name: "t.bin", cutAfter: 100 << 10}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	m, _ := newTestManager(t, dir, nil)
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	id := lastID(m)
	it := waitItem(t, m, id, finished)
	if it.State != StateFailed || !it.CanRetry {
		t.Fatalf("item %+v", it)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Errorf("partial file left: %v", names)
	}
	if err := m.Retry(id); err != nil {
		t.Fatal(err)
	}
	it = waitItem(t, m, id, finished)
	got, _ := os.ReadFile(it.Path)
	if it.State != StateComplete || !bytes.Equal(got, fs.data) {
		t.Fatalf("retry: %+v (%d bytes)", it, len(got))
	}
}

func TestDownloadPauseResumeCancel(t *testing.T) {
	dir := t.TempDir()
	fs := &fileServer{data: payload(400 << 10), name: "p.bin", slow: make(chan struct{})}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	m, _ := newTestManager(t, dir, nil)
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	id := lastID(m)
	waitItem(t, m, id, func(it Item) bool { return it.Received > 0 && it.CanPause })
	if err := m.Pause(id); err != nil {
		t.Fatal(err)
	}
	close(fs.slow)
	time.Sleep(100 * time.Millisecond)
	it, _ := m.Get(id)
	if it.State != StatePaused || it.Received >= int64(len(fs.data)) {
		t.Fatalf("paused: %+v", it)
	}
	if err := m.Resume(id); err != nil {
		t.Fatal(err)
	}
	it = waitItem(t, m, id, finished)
	if it.State != StateComplete {
		t.Fatalf("resumed: %+v", it)
	}

	// cancel removes the partial file
	fs2 := &fileServer{data: payload(400 << 10), name: "c.bin", slow: make(chan struct{})}
	srv2 := httptest.NewServer(fs2)
	defer srv2.Close()
	defer close(fs2.slow)
	m.Start(Request{URL: mustParse(t, srv2.URL), UserInitiated: true})
	id = lastID(m)
	waitItem(t, m, id, func(it Item) bool { return it.Received > 0 })
	if _, err := os.Stat(filepath.Join(dir, "c.bin.crdownload")); err != nil {
		t.Errorf("partial file: %v", err)
	}
	m.Cancel(id)
	it = waitItem(t, m, id, finished)
	if it.State != StateCancelled {
		t.Fatalf("cancelled: %+v", it)
	}
	if _, err := os.Lstat(filepath.Join(dir, "c.bin.crdownload")); err == nil {
		t.Error("partial file left after cancel")
	}
}

func TestDownloadDangerousKeepDiscard(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(1000), name: "setup.exe"})
	defer srv.Close()
	m, _ := newTestManager(t, dir, nil)
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	id := lastID(m)
	it := waitItem(t, m, id, finished)
	if it.State != StateWarning || it.Warning != WarnDangerous || !it.Executable {
		t.Fatalf("item %+v", it)
	}
	if _, err := os.Lstat(filepath.Join(dir, "setup.exe")); err == nil {
		t.Fatal("dangerous file completed without Keep")
	}
	if err := m.Open(id, true); err == nil {
		t.Error("opened a file awaiting a decision")
	}
	m.Keep(id)
	it = waitItem(t, m, id, func(it Item) bool { return it.State == StateComplete })
	if _, err := os.Lstat(filepath.Join(dir, "setup.exe")); err != nil {
		t.Fatal(err)
	}
	if err := m.Open(id, true); err != ErrExecutable {
		t.Errorf("Open executable: %v", err)
	}
	// discard
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	id = lastID(m)
	waitItem(t, m, id, finished)
	m.Discard(id)
	it, _ = m.Get(id)
	if it.State != StateCancelled {
		t.Fatalf("discarded: %+v", it)
	}
	if names := dirNames(t, dir); len(names) != 1 {
		t.Errorf("dir holds %v", names)
	}
}

func TestDownloadInsecure(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(1000), name: "doc.txt"})
	defer srv.Close()
	m, _ := newTestManager(t, dir, nil)
	// http://127.0.0.1 is potentially trustworthy (loopback): use a
	// handover with a non-local http URL in the redirect chain
	resp := &netload.Response{URL: mustParse(t, "http://files.example/doc.txt"), Status: 200, ContentType: "text/plain",
		Header: http.Header{}, Body: []byte("x")}
	m.StartResponse(Request{Initiator: mustParse(t, "https://secure.example/"), UserInitiated: true}, resp, nil, nil)
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateWarning || it.Warning != WarnInsecure {
		t.Fatalf("insecure: %+v", it)
	}
	// same from an http page: fine
	m.StartResponse(Request{Initiator: mustParse(t, "http://plain.example/"), UserInitiated: true}, resp, nil, nil)
	if it := waitItem(t, m, lastID(m), finished); it.State != StateComplete {
		t.Fatalf("http page: %+v", it)
	}
}

func TestDownloadProtectedDir(t *testing.T) {
	prof := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(10), name: "cookies.json"})
	defer srv.Close()
	for _, d := range []string{prof, filepath.Join(prof, "sub")} {
		m, _ := newTestManager(t, d, func(c *Config) { c.ProtectedDirs = []string{prof} })
		m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
		it := waitItem(t, m, lastID(m), finished)
		if it.State != StateFailed {
			t.Fatalf("%s: %+v", d, it)
		}
	}
	if names := dirNames(t, prof); len(names) > 1 {
		t.Errorf("profile dir written: %v", names)
	}
	// a symlink to the profile dir is resolved
	link := filepath.Join(t.TempDir(), "dl")
	if err := os.Symlink(prof, link); err == nil {
		m, _ := newTestManager(t, link, func(c *Config) { c.ProtectedDirs = []string{prof} })
		m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
		if it := waitItem(t, m, lastID(m), finished); it.State != StateFailed {
			t.Fatalf("symlinked profile: %+v", it)
		}
	}
	if err := CheckDir(filepath.Join(prof, "x"), prof); err == nil {
		t.Error("CheckDir accepted the profile dir")
	}
	if err := CheckDir("relative/dir"); err == nil {
		t.Error("CheckDir accepted a relative dir")
	}
}

// A symlink planted at the partial or final name is never written
// through.
func TestDownloadSymlinkPlanted(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(outside, []byte("keep"), 0o600)
	if err := os.Symlink(outside, filepath.Join(dir, "a.txt.crdownload")); err != nil {
		t.Skip("no symlinks")
	}
	os.Symlink(outside, filepath.Join(dir, "a (1).txt"))
	srv := httptest.NewServer(&fileServer{data: []byte("evil"), name: "a.txt", ctype: "text/plain"})
	defer srv.Close()
	m, _ := newTestManager(t, dir, nil)
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete || it.Name != "a (2).txt" {
		t.Fatalf("item %+v", it)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatalf("wrote through a symlink: %q", b)
	}
}

func TestDownloadLimiter(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100)})
	defer srv.Close()
	asked := make(chan string, 4)
	var answer atomic.Bool
	m, _ := newTestManager(t, dir, func(c *Config) {
		c.AskPermission = func(origin string, reply func(bool)) { asked <- origin; go reply(answer.Load()) }
		c.OneFreeDownload = func() bool { return true } // Chromium's limit (opt-in)
	})
	tab := new(int)
	page := mustParse(t, "https://site.example/page")
	req := func(act time.Time) Request {
		return Request{URL: mustParse(t, srv.URL), Initiator: page, Tab: tab, Activation: act}
	}
	// first download without a gesture: allowed
	m.Start(req(time.Time{}))
	waitItem(t, m, lastID(m), finished)
	// second: asks; denied -> dropped
	m.Start(req(time.Time{}))
	if o := <-asked; o != "https://site.example" {
		t.Errorf("asked for %q", o)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(m.List()) != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(m.List()); n != 1 {
		t.Errorf("denied download listed (%d items)", n)
	}
	// the answer is remembered: blocked without asking
	if err := m.Start(req(time.Time{})); err == nil {
		t.Error("blocked site started a download")
	}
	// a new user activation allows one more, even for a blocked site? No:
	// the site decision wins (as Chromium's content setting)
	if err := m.Start(req(time.Now())); err == nil {
		t.Error("blocked site downloaded after a gesture")
	}
	// another tab/site: one per gesture
	tab2 := new(int)
	page2 := mustParse(t, "https://other.example/")
	answer.Store(true)
	act := time.Now()
	r2 := Request{URL: mustParse(t, srv.URL), Initiator: page2, Tab: tab2, Activation: act}
	m.Start(r2)
	waitItem(t, m, lastID(m), finished)
	m.Start(r2) // same gesture: asks, allowed
	<-asked
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete {
		t.Fatalf("allowed download: %+v", it)
	}
	if allow, ok := m.SiteDecision("https://other.example"); !allow || !ok {
		t.Error("allow not remembered")
	}
	// user-initiated downloads are never limited
	if err := m.Start(Request{URL: mustParse(t, srv.URL), Initiator: page, Tab: tab, UserInitiated: true}); err != nil {
		t.Errorf("user-initiated: %v", err)
	}
}

func TestDownloadConcurrencyCap(t *testing.T) {
	dir := t.TempDir()
	fs := &fileServer{data: payload(64 << 10), slow: make(chan struct{})}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	m, _ := newTestManager(t, dir, func(c *Config) { c.MaxActive = 1 })
	m.Start(Request{URL: mustParse(t, srv.URL+"/one.bin"), UserInitiated: true})
	first := lastID(m)
	waitItem(t, m, first, func(it Item) bool { return it.Received > 0 })
	m.Start(Request{URL: mustParse(t, srv.URL+"/two.bin"), UserInitiated: true})
	second := lastID(m)
	waitItem(t, m, second, func(it Item) bool { return it.Waiting == "Queued" })
	close(fs.slow)
	waitItem(t, m, second, func(it Item) bool { return it.State == StateComplete })
}

func TestDownloadDiskFull(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(1 << 20), name: "f.bin"})
	defer srv.Close()
	m, _ := newTestManager(t, dir, func(c *Config) { c.Space = func(string) (int64, bool) { return 10 << 20, true } })
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateFailed || it.Err != "Disk full" {
		t.Fatalf("item %+v", it)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Errorf("left %v", names)
	}
}

func TestDownloadAskWhereToSave(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100), name: "x.txt", ctype: "text/plain"})
	defer srv.Close()
	var reply atomic.Value
	m, _ := newTestManager(t, dir, func(c *Config) {
		c.AskWhereToSave = func() bool { return true }
		c.AskSave = func(r SaveRequest) {
			if r.Name != "x.txt" || r.Dir != dir {
				t.Errorf("save request %+v", r)
			}
			p := reply.Load().(string)
			go r.Reply(p, p != "")
		}
	})
	reply.Store(filepath.Join(other, "chosen name.txt"))
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete || it.Path != filepath.Join(canonical(other), "chosen name.txt") {
		t.Fatalf("item %+v", it)
	}
	// replacing an existing file chosen by the user
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	it = waitItem(t, m, lastID(m), finished)
	if it.Name != "chosen name.txt" {
		t.Errorf("replace: %+v", it)
	}
	// cancel
	reply.Store("")
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	if it := waitItem(t, m, lastID(m), finished); it.State != StateCancelled {
		t.Fatalf("cancelled save: %+v", it)
	}
	if n := len(dirNames(t, dir)); n != 0 {
		t.Errorf("default dir written (%d files)", n)
	}
}

// A save-as download (context menu "Save … as") asks even when the
// preference says not to.
func TestDownloadSaveAsAlwaysAsks(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100), name: "x.txt", ctype: "text/plain"})
	defer srv.Close()
	var asked atomic.Int32
	m, _ := newTestManager(t, dir, func(c *Config) {
		c.AskWhereToSave = func() bool { return false }
		c.AskSave = func(r SaveRequest) {
			asked.Add(1)
			go r.Reply(filepath.Join(other, r.Name), true)
		}
	})
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	if it := waitItem(t, m, lastID(m), finished); it.State != StateComplete || asked.Load() != 0 {
		t.Fatalf("plain download asked (%d): %+v", asked.Load(), it)
	}
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true, SaveAs: true})
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete || asked.Load() != 1 || filepath.Dir(it.Path) != canonical(other) {
		t.Fatalf("save as (asked %d): %+v", asked.Load(), it)
	}
}

func TestDownloadHTTPError(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	m, _ := newTestManager(t, dir, nil)
	m.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateFailed || it.Err != "No file" {
		t.Fatalf("item %+v", it)
	}
}

// A hostile or corrupt history document is ignored or sanitized.
func TestDownloadHistoryHostile(t *testing.T) {
	dir := t.TempDir()
	docs := []string{
		``, `{`, `null`, `{"version":1,"items":null}`, `{"version":2,"items":[{"id":1}]}`,
		`{"version":1,"items":[{"id":1,"state":3,"name":"../x","path":"/tmp/../x"}]}`,
		`{"version":1,"items":[{"id":2,"state":3,"name":"a","path":"relative/a"}]}`,
		`{"version":1,"items":[{"id":3,"state":5,"name":"b","path":"` + filepath.ToSlash(filepath.Join(dir, "b")) + `","tmp":"/etc/passwd","received":5}]}`,
		`{"version":1,"items":[{"id":-4,"state":99}]}`,
	}
	for _, d := range docs {
		st := &memStore{data: []byte(d)}
		m, _ := newTestManager(t, dir, func(c *Config) { c.Store = st })
		for _, it := range m.List() {
			if it.Path != "" && (!filepath.IsAbs(it.Path) || filepath.Base(it.Path) != it.Name) {
				t.Errorf("%s: kept %+v", d, it)
			}
		}
		m.mu.Lock()
		for _, j := range m.jobs {
			if j.tmp != "" && j.tmp != j.it.Path+partialExt {
				t.Errorf("%s: tmp %q", d, j.tmp)
			}
		}
		m.mu.Unlock()
		m.Close()
	}
}

func TestParseContentRange(t *testing.T) {
	cases := []struct {
		in           string
		start, total int64
		ok           bool
	}{
		{"bytes 0-9/10", 0, 10, true}, {"bytes 5-9/*", 5, -1, true}, {"bytes 5-4/10", 0, 0, false},
		{"bytes 0-9/9", 0, 0, false}, {"items 0-1/2", 0, 0, false}, {"bytes -1-2/3", 0, 0, false}, {"", 0, 0, false},
	}
	for _, c := range cases {
		s, tot, ok := parseContentRange(c.in)
		if ok != c.ok || ok && (s != c.start || tot != c.total) {
			t.Errorf("%q: %d %d %v", c.in, s, tot, ok)
		}
	}
	if strongETag(`W/"x"`) != "" || strongETag(`"x"`) != `"x"` {
		t.Error("strongETag")
	}
}
