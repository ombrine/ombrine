package profile

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/profile/idb/kv"
)

// Never write a state file the profile did not load: a store whose file
// is unreadable is never saved over it; one whose file is corrupt (or of
// another format version) keeps a copy aside before its first save.

// TestMain keeps the reports of files set aside (many tests feed corrupt
// files on purpose) off the test output; PROFILE_LOG=1 shows them.
func TestMain(m *testing.M) {
	if os.Getenv("PROFILE_LOG") == "" {
		Logf = func(string, ...any) {}
		kv.Logf = Logf
	}
	os.Exit(m.Run())
}

// quietLogf silences Logf for a test and returns what was logged.
func quietLogf(t *testing.T) *[]string {
	var got []string
	old, oldKV := Logf, kv.Logf
	Logf = func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) }
	kv.Logf = Logf
	t.Cleanup(func() { Logf, kv.Logf = old, oldKV })
	return &got
}

// unreadable makes path unreadable (skips where permissions do not
// apply: Windows, root).
func unreadable(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("file permissions do not stop this user")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o600) })
}

func asideCopies(t *testing.T, path string) []string {
	t.Helper()
	m, err := filepath.Glob(path + asideSuffix + "*")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func openDir(t *testing.T, dir string) *Profile {
	t.Helper()
	p, err := Open(Options{Dir: dir, CacheBytes: -1, SaveDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const lsOrigin = "https://ls.example"

func lsPath(dir string) string {
	return filepath.Join(dir, "localstorage", storageFileName(lsOrigin))
}

// TestLocalStorageUnreadableNeverWritten: an area whose file cannot be
// read stays usable in memory, but neither a write nor Close touches the
// file, and clearing the area's site data still removes it.
func TestLocalStorageUnreadableNeverWritten(t *testing.T) {
	quietLogf(t)
	dir := t.TempDir()
	p := openDir(t, dir)
	p.LocalStorage(lsOrigin).Set("token", "secret")
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	path := lsPath(dir)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	unreadable(t, path)

	p = openDir(t, dir)
	s := p.LocalStorage(lsOrigin)
	if _, ok := s.Get("token"); ok {
		t.Fatal("an unreadable file loaded")
	}
	if err := s.Set("other", "x"); err != nil {
		t.Fatal(err) // the page still works, in memory
	}
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	os.Chmod(path, 0o600)
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("unloaded area written: %q (err %v), was %q", after, err, before)
	}

	// clearing the site's data removes the file even so
	unreadable(t, path)
	p = openDir(t, dir)
	p.LocalStorage(lsOrigin)
	p.ClearAllSiteData()
	p.Close()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("cleared area's file still there: %v", err)
	}
}

// TestLocalStorageCorruptKeptAside: a corrupt area file, one of another
// format version and one of another origin are copied aside before the
// area saves over them; Clear all site data removes the copies.
func TestLocalStorageCorruptKeptAside(t *testing.T) {
	logs := quietLogf(t)
	for _, c := range []struct{ name, data string }{
		{"garbage", "{\"version\":1,\"origin\":\"https://ls.example\",\"items\":[{\"k\":\"tok"},
		{"version", `{"version":99,"origin":"https://ls.example","items":[{"k":"token","v":"secret"}]}`},
		{"origin", `{"version":1,"origin":"https://other.example","items":[{"k":"token","v":"secret"}]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := lsPath(dir)
			os.MkdirAll(filepath.Dir(path), 0o700)
			os.WriteFile(path, []byte(c.data), 0o600)
			p := openDir(t, dir)
			s := p.LocalStorage(lsOrigin)
			if s.Len() != 0 {
				t.Fatal("corrupt file loaded")
			}
			s.Set("new", "1")
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			copies := asideCopies(t, path)
			if len(copies) != 1 {
				t.Fatalf("copies aside = %v", copies)
			}
			if b, _ := os.ReadFile(copies[0]); string(b) != c.data {
				t.Errorf("copy = %q", b)
			}
			if b, _ := os.ReadFile(path); !strings.Contains(string(b), `"new"`) {
				t.Errorf("area not saved: %q", b)
			}
			p = openDir(t, dir)
			p.ClearAllSiteData()
			p.Close()
			if m := asideCopies(t, path); len(m) != 0 {
				t.Errorf("copies left after clearing site data: %v", m)
			}
		})
	}
	if len(*logs) == 0 {
		t.Error("nothing logged")
	}
}

// TestLocalStorageItemsOverQuotaKeptAside: a file holding more than the
// quota (written by another version, say) loads in part; the whole file
// is kept aside before the partial area saves over it.
func TestLocalStorageItemsOverQuotaKeptAside(t *testing.T) {
	quietLogf(t)
	dir := t.TempDir()
	path := lsPath(dir)
	os.MkdirAll(filepath.Dir(path), 0o700)
	big := strings.Repeat("x", StorageQuotaUnits-10)
	data := fmt.Sprintf(`{"version":1,"origin":%q,"items":[{"k":"a","v":%q},{"k":"b","v":"over the quota by far"}]}`, lsOrigin, big)
	os.WriteFile(path, []byte(data), 0o600)
	p := openDir(t, dir)
	s := p.LocalStorage(lsOrigin)
	if _, ok := s.Get("b"); ok {
		t.Fatal("item over the quota loaded")
	}
	s.Remove("a")
	p.Close()
	copies := asideCopies(t, path)
	if len(copies) != 1 {
		t.Fatalf("copies = %v", copies)
	}
	if b, _ := os.ReadFile(copies[0]); string(b) != data {
		t.Error("copy differs")
	}
}

// TestLocalStorageFailedSaveRetried: an area whose save failed stays
// dirty and is written by the next flush (it was dropped before).
func TestLocalStorageFailedSaveRetried(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("directory permissions do not stop this user")
	}
	dir := t.TempDir()
	p := openDir(t, dir)
	s := p.LocalStorage(lsOrigin)
	sdir := filepath.Join(dir, "localstorage")
	os.Chmod(sdir, 0o500)
	s.Set("k", "v")
	if err := p.Flush(); err == nil {
		t.Fatal("save into a read-only directory succeeded")
	}
	os.Chmod(sdir, 0o700)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(lsPath(dir)); err != nil || !strings.Contains(string(b), `"k"`) {
		t.Fatalf("not retried: %q %v", b, err)
	}
}

var cookieURL, _ = url.Parse("https://c.example/")

func setCookie(p *Profile, name, value string) {
	p.Cookies().SetCookies(cookieURL, []*http.Cookie{{Name: name, Value: value, MaxAge: 3600, Path: "/"}})
}

func cookieValue(p *Profile, name string) string {
	for _, c := range p.Cookies().Cookies(cookieURL) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// TestCookiesHSTSUnreadableNeverWritten: cookies.json and hsts.json that
// cannot be read are never saved over.
func TestCookiesHSTSUnreadableNeverWritten(t *testing.T) {
	quietLogf(t)
	for _, name := range []string{"cookies.json", "hsts.json"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			orig := []byte(`{"version":1,"cookies":[],"entries":[]}`)
			os.WriteFile(path, orig, 0o600)
			unreadable(t, path)
			p := openDir(t, dir)
			setCookie(p, "s", "1")
			hu, _ := url.Parse("https://h.example/")
			p.HSTS().ProcessHeader(hu, []string{"max-age=3600"})
			p.Flush()
			p.Close()
			os.Chmod(path, 0o600)
			if b, _ := os.ReadFile(path); !bytes.Equal(b, orig) {
				t.Errorf("%s written: %q", name, b)
			}
		})
	}
}

// TestCookiesCorruptKeptAside: a corrupt cookies.json is kept aside
// before the jar saves over it.
func TestCookiesCorruptKeptAside(t *testing.T) {
	quietLogf(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "cookies.json")
	os.WriteFile(path, []byte(`{"version":1,"cookies":[{"name":"session","va`), 0o600)
	p := openDir(t, dir)
	setCookie(p, "s", "1")
	p.Close()
	if m := asideCopies(t, path); len(m) != 1 {
		t.Fatalf("copies = %v", m)
	}
	p = openDir(t, dir)
	defer p.Close()
	if cookieValue(p, "s") != "1" {
		t.Error("new cookie not saved")
	}
}

// TestSessionCorruptKeptAside: a session file that does not decode is
// kept aside (the next save replaces it).
func TestSessionCorruptKeptAside(t *testing.T) {
	quietLogf(t)
	dir := t.TempDir()
	p := openDir(t, dir)
	defer p.Close()
	os.WriteFile(p.sessionPath(), []byte(`{"version":1,"tabs":[{"url":"https://a.exa`), 0o600)
	if st := p.LoadSessionState(); len(st.Windows) != 0 {
		t.Fatal("corrupt session loaded")
	}
	if m := asideCopies(t, p.sessionPath()); len(m) != 1 {
		t.Fatalf("copies = %v", m)
	}
}

// TestKeepAsideKeepsNewest: at most maxAside copies of a file are kept.
func TestKeepAsideKeepsNewest(t *testing.T) {
	quietLogf(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	for i := 0; i < maxAside+3; i++ {
		if !keepAside(path, []byte(strconv.Itoa(i)), "test") {
			t.Fatal("keepAside failed")
		}
		time.Sleep(time.Millisecond)
	}
	m := asideCopies(t, path)
	if len(m) != maxAside {
		t.Fatalf("copies = %v", m)
	}
	if b, _ := os.ReadFile(m[len(m)-1]); string(b) != strconv.Itoa(maxAside+2) {
		t.Errorf("newest copy = %q", b)
	}
}

// --- kill during writes ---

// TestKillDuringWrites runs a child process that keeps changing
// localStorage, cookies and IndexedDB of a profile and flushing them,
// kills it at random moments, and checks after every kill that each
// store reloads whole and consistent: every write is atomic, so two
// values always written together are equal, nothing is set aside, and
// the counter never goes back.
func TestKillDuringWrites(t *testing.T) {
	if os.Getenv("PROFILE_KILL_CHILD") != "" {
		killChild(os.Getenv("PROFILE_KILL_CHILD"))
		return
	}
	if testing.Short() {
		t.Skip("spawns processes")
	}
	if runtime.GOOS == "js" || runtime.GOOS == "android" || runtime.GOOS == "ios" {
		t.Skip("no subprocesses")
	}
	logs := quietLogf(t)
	dir := t.TempDir()
	rnd := rand.New(rand.NewSource(1))
	last := -1
	for round := 0; round < 12; round++ {
		// the test binary itself (os.StartProcess: no os/exec in the module)
		out, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		proc, err := os.StartProcess(os.Args[0], []string{os.Args[0], "-test.run=^TestKillDuringWrites$"}, &os.ProcAttr{
			Env:   append(os.Environ(), "PROFILE_KILL_CHILD="+dir),
			Files: []*os.File{nil, w, os.Stderr},
		})
		w.Close()
		if err != nil {
			out.Close()
			t.Fatal(err)
		}
		// wait until the child writes, then kill it a moment later
		buf := make([]byte, 1)
		if _, err := out.Read(buf); err != nil {
			proc.Kill()
			proc.Wait()
			out.Close()
			t.Fatalf("child did not start: %v", err)
		}
		time.Sleep(time.Duration(rnd.Intn(40)) * time.Millisecond)
		proc.Kill()
		proc.Wait()
		out.Close()

		p := openDir(t, dir)
		s := p.LocalStorage(lsOrigin)
		a, _ := s.Get("a")
		b, _ := s.Get("b")
		if a != b {
			t.Fatalf("round %d: localStorage torn: a=%q b=%q", round, a, b)
		}
		if c1, c2 := cookieValue(p, "c1"), cookieValue(p, "c2"); c1 != c2 {
			t.Fatalf("round %d: cookies torn: %q %q", round, c1, c2)
		}
		st, err := kv.Open(filepath.Join(dir, "kill.kv"), kv.Options{})
		if err != nil {
			t.Fatalf("round %d: IndexedDB store: %v", round, err)
		}
		ia, _, _ := st.Get([]byte("a"))
		ib, _, _ := st.Get([]byte("b"))
		st.Close()
		if string(ia) != string(ib) {
			t.Fatalf("round %d: IndexedDB store torn: %q %q", round, ia, ib)
		}
		n, _ := strconv.Atoi(a)
		if a != "" && n < last {
			t.Fatalf("round %d: localStorage went back: %d < %d", round, n, last)
		}
		if a != "" {
			last = n
		}
		p.Close()
	}
	if last < 0 {
		t.Error("the child never saved anything")
	}
	if len(*logs) != 0 {
		t.Errorf("a store was set aside after a kill: %q", *logs)
	}
}

// killChild is the child of TestKillDuringWrites: it continues the
// counter stored in dir and writes until killed.
func killChild(dir string) {
	p, err := Open(Options{Dir: dir, CacheBytes: -1, SaveDelay: time.Hour})
	if err != nil {
		os.Exit(3)
	}
	s := p.LocalStorage(lsOrigin)
	v, _ := s.Get("a")
	n, _ := strconv.Atoi(v)
	pad := strings.Repeat("p", 64<<10) // bigger files: longer writes to interrupt
	// IndexedDB's storage layer (each database is one kv log)
	st, err := kv.Open(filepath.Join(dir, "kill.kv"), kv.Options{CompactMinBytes: 1 << 20})
	if err != nil {
		os.Exit(3)
	}
	first := true
	for i := n + 1; i < n+1000000; i++ {
		v := strconv.Itoa(i)
		s.Set("pad", pad+v)
		s.Set("a", v)
		s.Set("b", v)
		setCookie(p, "c1", v)
		setCookie(p, "c2", v)
		tx := st.Begin()
		tx.Put([]byte("pad"), []byte(pad))
		tx.Put([]byte("a"), []byte(v))
		tx.Put([]byte("b"), []byte(v))
		tx.Commit(true)
		p.Flush()
		if first {
			os.Stdout.Write([]byte{'.'})
			first = false
		}
	}
	os.Exit(0)
}

// TestOpenLockWait: Open with LockWait waits for a holder that is
// closing the profile (a browser exiting, or killed and not yet gone)
// instead of failing at once; it still fails with ErrLocked if the
// lock stays held.
func TestOpenLockWait(t *testing.T) {
	if runtime.GOOS == "js" || runtime.GOOS == "plan9" || runtime.GOOS == "wasip1" {
		t.Skip("no profile lock on this platform")
	}
	dir := t.TempDir()
	held := openDir(t, dir)
	start := time.Now()
	if _, err := Open(Options{Dir: dir, CacheBytes: -1, LockWait: 300 * time.Millisecond}); !errors.Is(err, ErrLocked) {
		t.Fatalf("held lock: %v", err)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 5*time.Second {
		t.Errorf("gave up after %v, want about 300ms", d)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		held.Close() // the previous instance exits
	}()
	p, err := Open(Options{Dir: dir, CacheBytes: -1, LockWait: 10 * time.Second})
	if err != nil {
		t.Fatalf("lock released by the exiting holder not taken: %v", err)
	}
	p.Close()
}

// TestBookmarksPrefsUnreadableNeverWritten: bookmarks.json and the
// prefs file that cannot be read are not saved over (changes stay in
// memory for the run).
func TestBookmarksPrefsUnreadableNeverWritten(t *testing.T) {
	quietLogf(t)
	dir := t.TempDir()
	p := openDir(t, dir)
	p.Bookmarks().Add("https://kept.example/", "Kept")
	p.Prefs().Update(func(pr *Prefs) { pr.Theme = "dark" })
	p.Close()
	paths := []string{filepath.Join(dir, "bookmarks.json"), filepath.Join(dir, prefsFileName)}
	var before [][]byte
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before = append(before, b)
		unreadable(t, path)
	}
	p = openDir(t, dir)
	p.Bookmarks().Add("https://new.example/", "New")
	p.Prefs().Update(func(pr *Prefs) { pr.Theme = "light" })
	p.Flush()
	p.Close()
	for i, path := range paths {
		os.Chmod(path, 0o600)
		if b, _ := os.ReadFile(path); !bytes.Equal(b, before[i]) {
			t.Errorf("%s written over: %q", filepath.Base(path), b)
		}
	}
}

// TestLockAcrossProcesses: a profile open in another process is locked
// (flock on Unix, LockFileEx on Windows), and the lock goes with the
// process when it is killed.
func TestLockAcrossProcesses(t *testing.T) {
	if dir := os.Getenv("PROFILE_LOCK_CHILD"); dir != "" {
		if _, err := Open(Options{Dir: dir, CacheBytes: -1}); err != nil {
			os.Exit(3)
		}
		os.Stdout.Write([]byte{'.'})
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	if runtime.GOOS == "js" || runtime.GOOS == "plan9" || runtime.GOOS == "wasip1" || runtime.GOOS == "ios" {
		t.Skip("no profile lock or subprocesses here")
	}
	dir := t.TempDir()
	out, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	proc, err := os.StartProcess(os.Args[0], []string{os.Args[0], "-test.run=^TestLockAcrossProcesses$"}, &os.ProcAttr{
		Env: append(os.Environ(), "PROFILE_LOCK_CHILD="+dir), Files: []*os.File{nil, w, os.Stderr},
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(make([]byte, 1)); err != nil {
		proc.Kill()
		proc.Wait()
		t.Fatal("child did not open the profile")
	}
	if p, err := Open(Options{Dir: dir, CacheBytes: -1}); !errors.Is(err, ErrLocked) {
		if p != nil {
			p.Close()
		}
		proc.Kill()
		proc.Wait()
		t.Fatalf("profile open in another process: %v", err)
	}
	proc.Kill() // a crash: the lock is released with the process
	proc.Wait()
	p, err := Open(Options{Dir: dir, CacheBytes: -1, LockWait: 5 * time.Second})
	if err != nil {
		t.Fatalf("after the holder died: %v", err)
	}
	p.Close()
}
