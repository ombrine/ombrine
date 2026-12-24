package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser/platform/headless"
	"browser/profile"
	"browser/ui"
)

// -profile in the one-shot modes (profilerun.go): the run sees and saves
// the profile's localStorage, cookies and IndexedDB, takes the profile
// lock, and without -profile never touches it.

const storagePages = `<!doctype html><body><p id=o>pending</p><script>
var path = location.pathname;
if (path == "/set") {
  localStorage.setItem("k", "v1");
  document.cookie = "c=1; max-age=86400; path=/";
  var r = indexedDB.open("db", 1);
  r.onupgradeneeded = function(e) { e.target.result.createObjectStore("s") };
  r.onsuccess = function(e) {
    var tx = e.target.result.transaction("s", "readwrite");
    tx.objectStore("s").put("val", "key");
    tx.oncomplete = function() { o.textContent = "SET-DONE" };
  };
} else {
  var out = "LS=" + localStorage.getItem("k") + " COOKIE=" + document.cookie;
  var r = indexedDB.open("db");
  r.onupgradeneeded = function() { out += " IDB-NEW" };
  r.onsuccess = function(e) {
    var db = e.target.result;
    if (!db.objectStoreNames.contains("s")) { o.textContent = out + " IDB=none"; return }
    var g = db.transaction("s").objectStore("s").get("key");
    g.onsuccess = function() { o.textContent = out + " IDB=" + g.result };
  };
}
</script>`

func storageServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, storagePages)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// stdoutOf runs fn with stdout in a file and returns what it printed.
func stdoutOf(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	saved := os.Stdout
	os.Stdout = f
	code := fn()
	os.Stdout = saved
	b, _ := os.ReadFile(f.Name())
	return string(b), code
}

// dumpWithProfile is -dump -profile dir (runTextModes's part).
func dumpWithProfile(t *testing.T, dir, url string) (string, int) {
	t.Helper()
	prof, err := openRunProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	dumpProfile = prof
	defer func() { dumpProfile = nil }()
	out, code := dumpTo(t, url, 20*time.Second)
	closeRunProfile(prof)
	return out, code
}

func headlessDOM(t *testing.T, dir, url string) (string, int) {
	t.Helper()
	return stdoutOf(t, func() int {
		return runHeadlessProfile(dir, url, 800, 600, 1, "", 0, 20*time.Second, false, true, true, true, "")
	})
}

// snapshotDir returns the profile's site data files and their contents.
func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, sub := range []string{"localstorage", "storage", "cookies.json"} {
		filepath.Walk(filepath.Join(dir, sub), func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() && !strings.HasSuffix(p, "bucket.json") {
				b, _ := os.ReadFile(p)
				m[p] = string(b)
			}
			return nil
		})
	}
	return m
}

func TestOneShotModesUseProfile(t *testing.T) {
	if testing.Short() {
		t.Skip("loads pages")
	}
	srv := storageServer(t)
	dir := filepath.Join(t.TempDir(), "prof")

	// -dump -profile: the page's localStorage, cookie and IndexedDB
	// writes are saved in the profile
	if out, code := dumpWithProfile(t, dir, srv.URL+"/set"); code != 0 || !strings.Contains(out, "SET-DONE") {
		t.Fatalf("-dump /set: %d %q", code, out)
	}
	files := snapshotDir(t, dir)
	var ls, idb, cookie bool
	for p, b := range files {
		switch {
		case strings.Contains(p, "localstorage") && strings.Contains(b, `"k":"k","v":"v1"`):
			ls = true
		case strings.HasSuffix(p, ".idb"):
			idb = true
		case strings.HasSuffix(p, "cookies.json") && strings.Contains(b, `"name":"c"`):
			cookie = true
		}
	}
	if !ls || !idb || !cookie {
		t.Fatalf("saved: localStorage %v IndexedDB %v cookie %v (%v)", ls, idb, cookie, files)
	}

	// -headless -dump-dom -profile and -dump -profile load all three
	want := "LS=v1 COOKIE=c=1 IDB=val"
	if out, code := headlessDOM(t, dir, srv.URL+"/get"); code != 0 || !strings.Contains(out, want) {
		t.Errorf("-headless -profile: %d, %q lacks %q", code, out, want)
	}
	if out, _ := dumpWithProfile(t, dir, srv.URL+"/get"); !strings.Contains(out, want) {
		t.Errorf("-dump -profile: %q lacks %q", out, want)
	}

	// without -profile: a temporary profile, the directory untouched
	before := snapshotDir(t, dir)
	if out, _ := headlessDOM(t, "", srv.URL+"/get"); !strings.Contains(out, "LS=null") {
		t.Errorf("-headless without -profile saw stored data: %q", out)
	}
	if out, _ := dumpTo(t, srv.URL+"/get", 20*time.Second); !strings.Contains(out, "LS=null") {
		t.Errorf("-dump without -profile saw stored data: %q", out)
	}
	after := snapshotDir(t, dir)
	for p, b := range before {
		if after[p] != b {
			t.Errorf("%s changed by a run without -profile", p)
		}
	}
}

// TestOneShotProfileLocked: a profile held by another instance (the GUI
// takes the same lock) is an error for the one-shot modes, and nothing
// is written to it.
func TestOneShotProfileLocked(t *testing.T) {
	dir := t.TempDir()
	gui, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer gui.Close()
	savedWait := lockWait
	lockWait = 200 * time.Millisecond
	defer func() { lockWait = savedWait }()
	if _, err := openRunProfile(dir); err == nil || !strings.Contains(err.Error(), "in use by another browser instance") {
		t.Fatalf("locked profile: %v", err)
	}
	savedWarn := warnOut
	warnOut = io.Discard
	defer func() { warnOut = savedWarn }()
	if code := runHeadlessProfile(dir, "about:blank", 100, 100, 1, "", 0, time.Second, false, true, true, true, ""); code != 1 {
		t.Errorf("-headless on a locked profile: exit %d", code)
	}
}

// TestSignalSavesProfile: SIGTERM to a run (the GUI, -dump) flushes the
// profile's pending writes before the process exits with 128+15.
func TestSignalSavesProfile(t *testing.T) {
	if dir := os.Getenv("BROWSER_SIGNAL_CHILD"); dir != "" {
		p, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1, SaveDelay: time.Hour})
		if err != nil {
			os.Exit(3)
		}
		closeOnSignal(p)
		p.LocalStorage("https://a.example").Set("late", "kept")
		os.Stdout.Write([]byte{'.'})
		time.Sleep(time.Minute)
		os.Exit(4)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "js" || runtime.GOOS == "android" || runtime.GOOS == "ios" {
		t.Skip("no SIGTERM to a child process here")
	}
	dir := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	proc, err := os.StartProcess(os.Args[0], []string{os.Args[0], "-test.run=^TestSignalSavesProfile$"}, &os.ProcAttr{
		Env: append(os.Environ(), "BROWSER_SIGNAL_CHILD="+dir), Files: []*os.File{nil, w, os.Stderr},
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(make([]byte, 1)); err != nil {
		proc.Kill()
		proc.Wait()
		t.Fatal("child did not start")
	}
	proc.Signal(syscall.SIGTERM)
	st, err := proc.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if st.ExitCode() != 128+15 {
		t.Errorf("exit status %d, want 143", st.ExitCode())
	}
	p, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if v, _ := p.LocalStorage("https://a.example").Get("late"); v != "kept" {
		t.Error("the pending localStorage write was lost")
	}
}

// TestGUIProfileLocked: the GUI's start waits for a profile whose holder
// is exiting (a relaunch right after a kill or an ANR) and opens it; if
// the holder stays, the session is a private one (shown as such), never
// a temporary profile posing as the user's, and nothing is written.
func TestGUIProfileLocked(t *testing.T) {
	if runtime.GOOS == "js" {
		t.Skip("no profile lock on this platform")
	}
	savedWait, savedWarn := lockWait, warnOut
	lockWait = 300 * time.Millisecond
	var msgs strings.Builder
	warnOut = &msgs
	defer func() { lockWait, warnOut = savedWait, savedWarn }()
	dir := t.TempDir()
	holder, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	p := openProfileDir(dir, false)
	if !p.Private() || !p.InMemory() {
		t.Fatal("locked profile: not a private session")
	}
	if !strings.Contains(msgs.String(), "in use by another browser instance") {
		t.Errorf("no warning: %q", msgs.String())
	}
	if lockedProfileDir != dir {
		t.Errorf("lockedProfileDir = %q: the window cannot offer to try again", lockedProfileDir)
	}
	lockedProfileDir = ""
	p.Close()

	lockWait = 10 * time.Second
	go func() {
		time.Sleep(300 * time.Millisecond)
		holder.Close() // the previous instance finishes exiting
	}()
	p = openProfileDir(dir, false)
	defer p.Close()
	if p.InMemory() || p.Dir() == "" {
		t.Fatal("the released profile was not opened")
	}
}

// TestSignalQuitsWindows: in the GUI a signal closes the windows first
// (ui.QuitAll: unload handlers run, the session is written), then main
// saves the profile and exits with 128+N.
func TestSignalQuitsWindows(t *testing.T) {
	if dir := os.Getenv("BROWSER_QUIT_CHILD"); dir != "" {
		p, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1, SaveDelay: time.Hour})
		if err != nil {
			os.Exit(3)
		}
		closing := make(chan struct{})
		quitAll = func() bool { close(closing); return true }
		stop := quitOnSignal(p)
		p.LocalStorage("https://a.example").Set("late", "kept")
		os.Stdout.Write([]byte{'.'})
		select {
		case <-closing: // the windows close: their pages' unload handlers run
			p.LocalStorage("https://a.example").Set("unload", "ran")
		case <-time.After(time.Minute):
			os.Exit(4)
		}
		s := stop() // ui.Run returned
		p.Close()
		os.Exit(signalExitCode(s))
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "js" || runtime.GOOS == "android" || runtime.GOOS == "ios" {
		t.Skip("no SIGTERM to a child process here")
	}
	dir := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	proc, err := os.StartProcess(os.Args[0], []string{os.Args[0], "-test.run=^TestSignalQuitsWindows$"}, &os.ProcAttr{
		Env: append(os.Environ(), "BROWSER_QUIT_CHILD="+dir), Files: []*os.File{nil, w, os.Stderr},
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(make([]byte, 1)); err != nil {
		proc.Kill()
		proc.Wait()
		t.Fatal("child did not start")
	}
	proc.Signal(syscall.SIGTERM)
	st, err := proc.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if st.ExitCode() != 128+15 {
		t.Errorf("exit status %d, want 143", st.ExitCode())
	}
	p, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ls := p.LocalStorage("https://a.example")
	if v, _ := ls.Get("late"); v != "kept" {
		t.Error("the pending write was lost")
	}
	if v, _ := ls.Get("unload"); v != "ran" {
		t.Error("what the closing windows stored was lost")
	}
}

// TestSignalFastShutdownManyTabs sends a real SIGTERM to a child process
// running ui.Run with many tabs (including hanging visibilitychange/pagehide/
// unload handlers) on an on-disk profile, and verifies fast clean exit (143)
// with session, cookies and localStorage intact afterwards.
func TestSignalFastShutdownManyTabs(t *testing.T) {
	if dir := os.Getenv("BROWSER_SHUTDOWN_DIR"); dir != "" {
		baseURL := os.Getenv("BROWSER_SHUTDOWN_URL")
		p, err := profile.Open(profile.Options{Dir: dir, SaveDelay: time.Hour})
		if err != nil {
			os.Exit(3)
		}
		win := headless.New(800, 600)
		stop := quitOnSignal(p)
		go func() {
			// Wait until ui.Run has registered runningApp and opened its first tab.
			urls := make([]string, 0, 24)
			for i := 1; i <= 24; i++ {
				if i%6 == 0 {
					urls = append(urls, fmt.Sprintf("%s/hang-%d", baseURL, i))
				} else {
					urls = append(urls, fmt.Sprintf("%s/tab-%d", baseURL, i))
				}
			}
			for !ui.OpenExternal(urls) {
				time.Sleep(10 * time.Millisecond)
			}
			// Give tabs a moment to load and write storage/cookies.
			time.Sleep(800 * time.Millisecond)
			os.Stdout.Write([]byte{'.'})
		}()
		_ = ui.Run(ui.Config{
			Window:    win,
			Profile:   p,
			Home:      baseURL + "/tab-0",
			Width:     800,
			Height:    530,
			Quiet:     true,
			Scripting: true,
		})
		s := stop()
		_ = p.Close()
		os.Exit(signalExitCode(s))
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "js" || runtime.GOOS == "android" || runtime.GOOS == "ios" {
		t.Skip("no SIGTERM to a child process here")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{
			Name:    "sig_cookie",
			Value:   "alive",
			Path:    "/",
			Expires: time.Now().Add(time.Hour),
		})
		w.Header().Set("Content-Type", "text/html")
		id := strings.TrimPrefix(r.URL.Path, "/")
		if strings.HasPrefix(id, "hang-") {
			io.WriteString(w, fmt.Sprintf(`<title>%s</title><script>
localStorage.setItem("k_%s", "ok");
document.addEventListener("visibilitychange", function() { for (;;) {} });
addEventListener("pagehide", function() { for (;;) {} });
addEventListener("unload", function() { for (;;) {} });
</script>`, id, id))
			return
		}
		io.WriteString(w, fmt.Sprintf(`<title>%s</title><script>
localStorage.setItem("k_%s", "ok");
addEventListener("pagehide", function() { localStorage.setItem("bye_%s", "1"); });
</script>`, id, id, id))
	}))
	defer srv.Close()

	dir := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	proc, err := os.StartProcess(os.Args[0], []string{os.Args[0], "-test.run=^TestSignalFastShutdownManyTabs$"}, &os.ProcAttr{
		Env:   append(os.Environ(), "BROWSER_SHUTDOWN_DIR="+dir, "BROWSER_SHUTDOWN_URL="+srv.URL),
		Files: []*os.File{nil, w, os.Stderr},
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(make([]byte, 1)); err != nil {
		proc.Kill()
		proc.Wait()
		t.Fatal("child did not start")
	}
	start := time.Now()
	proc.Signal(syscall.SIGTERM)
	st, err := proc.Wait()
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	t.Logf("SIGTERM shutdown of 25 tabs (incl. hanging unload) took %v", elapsed)
	if st.ExitCode() != 128+15 {
		t.Errorf("exit status %d, want 143", st.ExitCode())
	}
	if elapsed > 4*time.Second {
		t.Errorf("SIGTERM shutdown took %v (want <= 4s)", elapsed)
	}
	p, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatalf("reopen profile: %v", err)
	}
	defer p.Close()
	sess := p.LoadSessionState()
	if sess.Running {
		t.Error("session still marked Running=true after SIGTERM")
	}
	if len(sess.Windows) == 0 || len(sess.Windows[0].Tabs) < 20 {
		t.Errorf("saved session tabs = %d, want >= 20", func() int {
			if len(sess.Windows) == 0 {
				return 0
			}
			return len(sess.Windows[0].Tabs)
		}())
	}
	if p.Cookies().Len() == 0 {
		t.Error("persistent cookie was lost on SIGTERM")
	}
	if v, _ := p.LocalStorage(strings.TrimSuffix(srv.URL, "/")).Get("k_tab-0"); v != "ok" {
		t.Errorf("localStorage k_tab-0 = %q, want ok", v)
	}
}
