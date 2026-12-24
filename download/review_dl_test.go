package download

// Regression tests from an external review of the download manager
// (resume offsets, truncation, finalize races, cancel/pause state machine,
// protected directories, URL file names, subscriber serialization).

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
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

// Review finding 1: Resuming when the partial .crdownload file on disk is shorter
// than the recorded Received offset must NOT write the 206 tail at offset 0
// and finalize a corrupted file as StateComplete.
func TestReviewResumeTruncatedPartialCorruptsFile(t *testing.T) {
	dir := t.TempDir()
	data := payload(200 << 10)
	fs := &fileServer{data: data, name: "movie.bin", ranges: true}
	srv := httptest.NewServer(fs)
	defer srv.Close()

	// Create a persisted interrupted download whose recorded Received (100 KiB)
	// is larger than what is actually on disk (40 KiB, e.g. crash before flush).
	target := filepath.Join(canonical(dir), "movie.bin")
	tmp := target + partialExt
	if err := os.WriteFile(tmp, data[:40<<10], 0o644); err != nil {
		t.Fatal(err)
	}
	store := &memStore{}
	m1, _ := newTestManager(t, dir, func(c *Config) { c.Store = store })
	m1.mu.Lock()
	j := m1.newJobLocked(Request{URL: mustParse(t, srv.URL+"/movie.bin"), UserInitiated: true})
	j.dir = canonical(dir)
	j.tmp = tmp
	j.it.Name = "movie.bin"
	j.it.Path = target
	j.it.Received = 100 << 10
	j.it.Total = int64(len(data))
	j.it.State = StateFailed
	j.it.Err = "Interrupted"
	j.etag = `"v1"`
	j.resumable = true
	m1.mu.Unlock()
	m1.saveDirty = true
	m1.saveNow()
	m1.Close()

	m2, _ := newTestManager(t, dir, func(c *Config) { c.Store = store })
	id := lastID(m2)
	if err := m2.Retry(id); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	it := waitItem(t, m2, id, finished)
	if it.State != StateComplete {
		t.Fatalf("state=%v err=%q", it.State, it.Err)
	}
	got, err := os.ReadFile(it.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("CORRUPT COMPLETED FILE: StateComplete with len=%d (want %d), starts with data[100KiB:]? %v",
			len(got), len(data), bytes.Equal(got, data[100<<10:]))
	}
}

// Review finding 1b: If the .crdownload file was removed before Retry, Retry should
// restart from 0 rather than failing permanently with ENOENT.
func TestReviewRetryAfterDeletedPartialFile(t *testing.T) {
	dir := t.TempDir()
	data := payload(64 << 10)
	fs := &fileServer{data: data, name: "doc.bin", ranges: true}
	srv := httptest.NewServer(fs)
	defer srv.Close()

	target := filepath.Join(canonical(dir), "doc.bin")
	tmp := target + partialExt
	store := &memStore{}
	m1, _ := newTestManager(t, dir, func(c *Config) { c.Store = store })
	m1.mu.Lock()
	j := m1.newJobLocked(Request{URL: mustParse(t, srv.URL+"/doc.bin"), UserInitiated: true})
	j.dir = canonical(dir)
	j.tmp = tmp // intentionally NOT created on disk
	j.it.Name = "doc.bin"
	j.it.Path = target
	j.it.Received = 32 << 10
	j.it.Total = int64(len(data))
	j.it.State = StateFailed
	j.etag = `"v1"`
	j.resumable = true
	m1.mu.Unlock()
	m1.saveDirty = true
	m1.saveNow()
	m1.Close()

	m2, _ := newTestManager(t, dir, func(c *Config) { c.Store = store })
	id := lastID(m2)
	for try := 1; try <= 2; try++ {
		if err := m2.Retry(id); err != nil {
			t.Fatalf("Retry #%d: %v", try, err)
		}
		it := waitItem(t, m2, id, finished)
		if it.State == StateComplete {
			return
		}
		t.Logf("Retry #%d failed: state=%v err=%q", try, it.State, it.Err)
	}
	t.Fatalf("download remains permanently un-retryable after .crdownload disappears")
}

// Review finding 2: Truncated small download (connection drops after <1 KiB of a larger
// Content-Length) must fail or resume, NOT silently complete with a truncated file.
func TestReviewSmallTruncatedDownloadSilentlyCompletes(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="smallcut.bin"`)
		w.Header().Set("Content-Length", "50000")
		w.Write(bytes.Repeat([]byte("A"), 500))
		w.(http.Flusher).Flush()
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
			}
		}
	}))
	defer srv.Close()

	m, _ := newTestManager(t, dir, nil)
	if err := m.Start(Request{URL: mustParse(t, srv.URL+"/smallcut.bin"), UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	it := waitItem(t, m, lastID(m), finished)
	if it.State == StateComplete {
		got, _ := os.ReadFile(it.Path)
		t.Fatalf("TRUNCATED FILE COMPLETED: got StateComplete with %d bytes on disk (Content-Length was 50000), it.Total=%d",
			len(got), it.Total)
	}
}

// Review finding 3a: Keep() on a completed StateWarning download must persist StateComplete
// so that after Close() + reload, the download is StateComplete (not stuck back in StateWarning).
func TestReviewKeepWarningNotPersisted(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(1000), name: "tool.exe"})
	defer srv.Close()
	store := &memStore{}
	m, _ := newTestManager(t, dir, func(c *Config) { c.Store = store })
	if err := m.Start(Request{URL: mustParse(t, srv.URL+"/tool.exe"), UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	id := lastID(m)
	waitItem(t, m, id, func(it Item) bool { return it.State == StateWarning })
	// Flush the StateWarning save (like a normal browser idle > 1s).
	m.saveNow()

	if err := m.Keep(id); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	it := waitItem(t, m, id, func(it Item) bool { return it.State == StateComplete })
	if _, err := os.Stat(it.Path); err != nil {
		t.Fatalf("expected finalized file: %v", err)
	}
	m.Close()

	// Reload from store.
	m2, _ := newTestManager(t, dir, func(c *Config) { c.Store = store })
	reloaded, ok := m2.Get(id)
	if !ok {
		t.Fatal("download missing after reload")
	}
	if reloaded.State != StateComplete {
		// Also show what happens if user clicks Keep again after reload.
		_ = m2.Keep(id)
		afterKeep, _ := m2.Get(id)
		t.Fatalf("Keep() was not persisted: reloaded state=%v (want StateComplete); clicking Keep again yields state=%v err=%q",
			reloaded.State, afterKeep.State, afterKeep.Err)
	}
}

// Review finding 3b: ClearHistory() / Remove() racing with complete()->finalize() deletes
// an actively completing download because complete() clears j.running before finalize().
func TestReviewClearHistoryRacesWithFinalize(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(4096), name: "race.bin"})
	defer srv.Close()

	// Use concurrent ClearHistory calls while downloads complete.
	m, _ := newTestManager(t, dir, nil)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				m.ClearHistory()
			}
		}
	}()
	const N = 25
	var lost int
	for i := 0; i < N; i++ {
		if err := m.Start(Request{URL: mustParse(t, srv.URL+"/r"+strconv.Itoa(i)+".bin"), UserInitiated: true}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	// Wait for all active slots to drain.
	deadline := time.Now().Add(5 * time.Second)
	for m.ActiveCount() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	// Count completed files on disk.
	names := dirNames(t, dir)
	for _, n := range names {
		if strings.HasSuffix(n, partialExt) {
			t.Errorf("leftover partial file: %s", n)
		}
	}
	if len(names) < N {
		lost = N - len(names)
		t.Fatalf("ClearHistory() raced with finalize(): only %d/%d completed files survived on disk (%d lost)",
			len(names), N, lost)
	}
}

// Review finding 3c: Cancel/Discard racing with Keep()->finalize() on a StateWarning download.
func TestReviewDiscardRacesWithKeepFinalize(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(1024), name: "warn.exe"})
	defer srv.Close()

	inMark := make(chan struct{}, 1)
	releaseMark := make(chan struct{})
	m, _ := newTestManager(t, dir, func(c *Config) {
		c.MarkFromWeb = func(p, s, r string) error {
			select {
			case inMark <- struct{}{}:
			default:
			}
			<-releaseMark
			return nil
		}
	})
	defer close(releaseMark)
	// Test Keep vs Discard concurrency: run Discard while Keep is finalizing.
	var races int
	for i := 0; i < 20; i++ {
		m2, _ := newTestManager(t, t.TempDir(), nil)
		m2.Start(Request{URL: mustParse(t, srv.URL), UserInitiated: true})
		id := lastID(m2)
		waitItem(t, m2, id, func(it Item) bool { return it.State == StateWarning })
		var wg sync.WaitGroup
		var keepErr, discErr error
		wg.Add(2)
		go func() { defer wg.Done(); keepErr = m2.Keep(id) }()
		go func() { defer wg.Done(); discErr = m2.Discard(id) }()
		wg.Wait()
		it, _ := m2.Get(id)
		_, statErr := os.Stat(it.Path)
		if keepErr == nil && discErr == nil {
			races++
			t.Logf("iter %d: BOTH Keep() and Discard() returned nil! final state=%v err=%q fileExists=%v",
				i, it.State, it.Err, statErr == nil)
		}
		m2.Close()
	}
	_ = m
	if races > 0 {
		t.Fatalf("Keep() and Discard() both succeeded concurrently in %d/20 iterations (missing j.final guard)", races)
	}
}

// Review finding 4a: Cancelling a download waiting for multiple-downloads permission leaves
// it stuck in StateInProgress and makes Close() block for the full 3s timeout.
func TestReviewCancelWhileWaitingForPermissionStucksAndBlocksClose(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100), name: "a.bin"})
	defer srv.Close()

	asked := make(chan func(bool), 1)
	m, _ := newTestManager(t, dir, func(c *Config) {
		c.AskPermission = func(origin string, reply func(bool)) {
			asked <- reply
		}
		c.OneFreeDownload = func() bool { return true } // Chromium's limit (opt-in)
	})
	tab := new(int)
	page := mustParse(t, "https://site.example/")
	req := Request{URL: mustParse(t, srv.URL+"/a.bin"), Initiator: page, Tab: tab}
	// First download uses the free slot.
	m.Start(req)
	waitItem(t, m, lastID(m), finished)

	// Second download enters limitAsk.
	m.Start(req)
	id := lastID(m)
	<-asked
	if err := m.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	it, _ := m.Get(id)
	if it.State != StateCancelled {
		start := time.Now()
		m.Close()
		elapsed := time.Since(start)
		t.Fatalf("Cancel() while waiting for permission left state=%v (want StateCancelled); Close() blocked for %v",
			it.State, elapsed)
	}
}

// Review finding 4b: A complete-body handover (StartResponse with st==nil) cancelled while
// waiting for permission (or queued) still writes the file and completes as StateComplete!
func TestReviewCancelledHandoverStillCompletes(t *testing.T) {
	dir := t.TempDir()
	asked := make(chan func(bool), 1)
	m, _ := newTestManager(t, dir, func(c *Config) {
		c.AskPermission = func(origin string, reply func(bool)) { asked <- reply }
		c.OneFreeDownload = func() bool { return true } // Chromium's limit (opt-in)
	})
	tab := new(int)
	page := mustParse(t, "https://site.example/")
	u := mustParse(t, "https://site.example/doc.txt")
	resp := &netload.Response{URL: u, Status: 200, ContentType: "text/plain", Header: http.Header{}, Body: []byte("secret body")}
	// First uses free slot.
	m.StartResponse(Request{URL: u, Initiator: page, Tab: tab}, resp, nil, nil)
	waitItem(t, m, lastID(m), finished)

	// Second waits for permission; user cancels it; later permission is allowed.
	m.StartResponse(Request{URL: u, Initiator: page, Tab: tab}, resp, nil, nil)
	id := lastID(m)
	reply := <-asked
	if err := m.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	reply(true)
	it := waitItem(t, m, id, finished)
	if it.State == StateComplete {
		t.Fatalf("CANCELLED HANDOVER COMPLETED: Cancel() was called before transfer, yet download ended StateComplete at %s", it.Path)
	}
}

// Review finding 4c: A paused resumable download whose connection drops auto-resumes and
// completes in the background while paused!
func TestReviewPausedDownloadAutoResumesAndCompletes(t *testing.T) {
	dir := t.TempDir()
	data := payload(80 << 10)
	var hits atomic.Int32
	pausedReady := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="pause.bin"`)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"v1"`)
		if n == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			// Write 70 KiB so remaining is 10 KiB (< streamPrefixMax 16 KiB!).
			w.Write(data[:70<<10])
			w.(http.Flusher).Flush()
			<-pausedReady
			// Drop connection while paused (simulating idle timeout on server).
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
				}
			}
			return
		}
		// Second request: Range resume for last 10 KiB.
		w.Header().Set("Content-Range", "bytes "+strconv.Itoa(70<<10)+"-"+strconv.Itoa(len(data)-1)+"/"+strconv.Itoa(len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)-(70<<10)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[70<<10:])
	}))
	defer srv.Close()

	m, _ := newTestManager(t, dir, nil)
	m.Start(Request{URL: mustParse(t, srv.URL+"/pause.bin"), UserInitiated: true})
	id := lastID(m)
	waitItem(t, m, id, func(it Item) bool { return it.Received >= 70<<10 && it.CanPause })
	if err := m.Pause(id); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	close(pausedReady)
	// Wait past auto-resume backoff (1s).
	time.Sleep(1500 * time.Millisecond)
	it, _ := m.Get(id)
	if it.State == StateComplete || hits.Load() > 1 {
		t.Fatalf("PAUSED DOWNLOAD AUTO-RESUMED: hits=%d state=%v (never called Resume!)", hits.Load(), it.State)
	}
}

// Review finding 5a: Tampered persisted history record targeting a ProtectedDir bypasses
// ProtectedDirs on Keep() and writes directly into the profile directory!
func TestReviewPersistBypassesProtectedDirs(t *testing.T) {
	prof := t.TempDir()
	target := filepath.Join(canonical(prof), "injected.txt")
	tmp := target + partialExt
	if err := os.WriteFile(tmp, []byte("from-history"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc := `{"version":1,"items":[{"id":1,"url":"https://evil.example/x","name":"injected.txt","path":` +
		strconv.Quote(target) + `,"tmp":` + strconv.Quote(tmp) +
		`,"received":12,"total":12,"state":2,"warning":1}]}`
	store := &memStore{data: []byte(doc)}
	m, _ := newTestManager(t, t.TempDir(), func(c *Config) {
		c.Store = store
		c.ProtectedDirs = []string{prof}
	})
	if len(m.List()) > 0 {
		_ = m.Keep(1)
		if _, err := os.Stat(target); err == nil {
			t.Fatalf("PROTECTED DIR BYPASS: tampered history finalized %s inside ProtectedDirs (%s)", target, prof)
		}
	}
}

// Review finding 5b: CheckDir accepts a non-existent subdirectory beneath a symlink to
// ProtectedDirs, and prepareDir creates subdirectories inside ProtectedDirs
// before rejecting the download.
func TestReviewProtectedDirSymlinkAndMkdir(t *testing.T) {
	prof := t.TempDir()
	link := filepath.Join(t.TempDir(), "link-to-prof")
	if err := os.Symlink(prof, link); err != nil {
		t.Skip("no symlinks")
	}
	nonExistentSub := filepath.Join(link, "created_inside_profile")
	if err := CheckDir(nonExistentSub, prof); err == nil {
		t.Errorf("CheckDir(%q, %q) returned nil (should reject symlinked protected ancestor)", nonExistentSub, prof)
	}
	srv := httptest.NewServer(&fileServer{data: []byte("x"), name: "a.txt"})
	defer srv.Close()
	m, _ := newTestManager(t, nonExistentSub, func(c *Config) { c.ProtectedDirs = []string{prof} })
	m.Start(Request{URL: mustParse(t, srv.URL+"/a.txt"), UserInitiated: true})
	waitItem(t, m, lastID(m), finished)
	if _, err := os.Stat(filepath.Join(prof, "created_inside_profile")); err == nil {
		t.Errorf("prepareDir created directory %q inside ProtectedDirs before checking protection",
			filepath.Join(prof, "created_inside_profile"))
	}
}

// Review finding 9: nameFromURL strips ';' before splitting on '/', destroying filenames
// when a parent path segment contains a semicolon (e.g. ;jsessionid=).
func TestReviewNameFromURLParentSemicolon(t *testing.T) {
	cases := []struct {
		rawURL string
		mime   string
		want   string
	}{
		{"https://example.com/app;jsessionid=ABC123/report.pdf", "application/pdf", "report.pdf"},
		{"https://example.com/v1;format=bin/files/archive.zip", "application/zip", "archive.zip"},
		{"https://example.com/files/archive.zip;a=1;b=2", "application/zip", "archive.zip"},
	}
	for _, tc := range cases {
		got := SuggestFilename(NameInput{URL: mustParse(t, tc.rawURL), MIME: tc.mime})
		if got != tc.want {
			t.Errorf("SuggestFilename(%q) = %q, want %q", tc.rawURL, got, tc.want)
		}
	}
}

// Review finding 13: Subscribe() promises callback is "never concurrently with itself
// through this manager", but notify() invokes subscribers after releasing notifyMu.
func TestReviewSubscribeConcurrentCallback(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(1024), name: "x.bin"})
	defer srv.Close()
	m, _ := newTestManager(t, dir, nil)
	var inCallback atomic.Int32
	var concurrent atomic.Bool
	unsub := m.Subscribe(func() {
		if inCallback.Add(1) > 1 {
			concurrent.Store(true)
		}
		time.Sleep(10 * time.Millisecond)
		inCallback.Add(-1)
	})
	defer unsub()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.notify()
		}()
	}
	wg.Wait()
	if concurrent.Load() {
		t.Fatalf("Subscribe callback invoked concurrently with itself, violating documented guarantee")
	}
}

// Review finding 14: Limiter originOf collapses distinct opaque/about/data/file pages
// into a single global site key.
func TestReviewLimiterOpaqueOriginCollision(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(64), name: "f.bin"})
	defer srv.Close()
	m, _ := newTestManager(t, dir, func(c *Config) {
		c.AskPermission = func(origin string, reply func(bool)) { go reply(false) }
		c.OneFreeDownload = func() bool { return true } // Chromium's limit (opt-in)
	})
	// One about:srcdoc iframe gets blocked.
	tab1 := new(int)
	srcdoc := mustParse(t, "about:srcdoc")
	m.Start(Request{URL: mustParse(t, srv.URL+"/1.bin"), Initiator: srcdoc, Tab: tab1})
	waitItem(t, m, lastID(m), finished)
	m.Start(Request{URL: mustParse(t, srv.URL+"/2.bin"), Initiator: srcdoc, Tab: tab1})
	time.Sleep(50 * time.Millisecond)

	// A completely unrelated about:blank page in a brand-new tab is now blocked
	// on its VERY FIRST download because originOf("about:srcdoc") == originOf("about:blank") == "about:".
	tab2 := new(int)
	blank := mustParse(t, "about:blank")
	if err := m.Start(Request{URL: mustParse(t, srv.URL+"/3.bin"), Initiator: blank, Tab: tab2}); err != nil {
		t.Fatalf("unrelated about:blank tab blocked by about:srcdoc decision (shared key %q): %v",
			"about:", err)
	}
}

// Ensure context import is used even if tests change.
var _ = context.Background

// nf-textfmt F05: Windows ignores any number of trailing spaces in a
// reserved stem ("CON" + 30 spaces + ".txt" opens the console).
func TestReviewReservedNameManyTrailingSpaces(t *testing.T) {
	for _, raw := range []string{"CON" + strings.Repeat(" ", 30) + ".txt", "lpt1" + strings.Repeat(" ", 100) + ".pdf"} {
		got := SanitizeFilename(raw)
		stem := strings.ToLower(got)
		if i := strings.IndexByte(stem, '.'); i >= 0 {
			stem = stem[:i]
		}
		if s := strings.TrimRight(stem, " "); s == "con" || s == "lpt1" {
			t.Errorf("SanitizeFilename(%q) = %q: reserved device name", raw, got)
		}
	}
	if isReservedWindowsName(strings.Repeat("x", 40) + ".txt") {
		t.Error("long ordinary name reported reserved")
	}
}
