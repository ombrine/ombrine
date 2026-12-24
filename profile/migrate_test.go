package profile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"browser/netload"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func wantFile(t *testing.T, p, data string) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil || string(b) != data {
		t.Errorf("%s = %q, %v; want %q", p, b, err, data)
	}
}

func wantMissing(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists (%v)", p, err)
	}
}

var legacyFiles = map[string]string{
	"cookies.json":        "C",
	"history.jsonl":       "H",
	"localstorage/a.json": "L",
	"storage/idb/x/b.idb": "I",
	"cache/marker":        "M",
}

func TestMigrateLegacyRename(t *testing.T) {
	tmp := t.TempDir()
	old := filepath.Join(tmp, ".local", "share", "browser-go", "profile")
	nd := filepath.Join(tmp, "Library", "Application Support", "browser-go", "profile")
	writeTree(t, old, legacyFiles)
	dir, held, err := migrateLegacy(nd, old)
	if err != nil || dir != nd {
		t.Fatalf("migrateLegacy = %q, %v", dir, err)
	}
	if lockSurvivesRename != (held != nil) {
		t.Errorf("held lock = %v", held)
	}
	if held != nil {
		if filepath.Base(held.Name()) != "lock" {
			t.Errorf("held = %s", held.Name())
		}
		held.Close()
	}
	wantFile(t, filepath.Join(nd, "cookies.json"), "C")
	wantFile(t, filepath.Join(nd, "storage", "idb", "x", "b.idb"), "I")
	wantMissing(t, old)
	// once: the new profile exists now
	writeTree(t, old, map[string]string{"cookies.json": "OLD"})
	if dir, held, err := migrateLegacy(nd, old); err != nil || dir != nd || held != nil {
		t.Fatalf("second migrateLegacy = %q, %v, %v", dir, held, err)
	}
	wantFile(t, filepath.Join(nd, "cookies.json"), "C")
	wantFile(t, filepath.Join(old, "cookies.json"), "OLD")
	// the migrated profile opens (with its lock free again)
	p, err := Open(Options{Dir: nd, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
}

// A profile that cannot be renamed (another volume) is copied, and the
// old directory is left as it was.
func TestMigrateLegacyCopy(t *testing.T) {
	tmp := t.TempDir()
	old := filepath.Join(tmp, "old", "profile")
	nd := filepath.Join(tmp, "new", "browser-go", "User Data")
	writeTree(t, old, legacyFiles)
	writeTree(t, filepath.Dir(nd), map[string]string{"User Data.migrating/stale": "S"}) // interrupted earlier copy
	defer func(f func(string, string) error) { renameProfile = f }(renameProfile)
	renameProfile = func(string, string) error { return errors.New("cross-device link") }
	dir, held, err := migrateLegacy(nd, old)
	if err != nil || dir != nd || held != nil {
		t.Fatalf("migrateLegacy = %q, %v, %v", dir, held, err)
	}
	wantFile(t, filepath.Join(nd, "localstorage", "a.json"), "L")
	wantMissing(t, filepath.Join(nd, "cache"))
	wantMissing(t, filepath.Join(nd, "stale"))
	wantMissing(t, nd+".migrating")
	wantFile(t, filepath.Join(old, "cookies.json"), "C")
	wantFile(t, filepath.Join(old, "cache", "marker"), "M")
}

func TestMigrateLegacySkips(t *testing.T) {
	tmp := t.TempDir()
	nd := filepath.Join(tmp, "new", "profile")
	// nothing there, or not a profile: the new location, untouched old
	if dir, _, err := migrateLegacy(nd, filepath.Join(tmp, "none")); err != nil || dir != nd {
		t.Errorf("missing old: %q %v", dir, err)
	}
	junk := filepath.Join(tmp, "junk")
	writeTree(t, junk, map[string]string{"notes.txt": "x"})
	if dir, _, err := migrateLegacy(nd, junk); err != nil || dir != nd {
		t.Errorf("not a profile: %q %v", dir, err)
	}
	wantFile(t, filepath.Join(junk, "notes.txt"), "x")
	wantMissing(t, nd)
	if dir, _, err := migrateLegacy(nd, ""); err != nil || dir != nd {
		t.Errorf("no legacy dir: %q %v", dir, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	// a symlinked old profile is not followed
	real := filepath.Join(tmp, "real")
	writeTree(t, real, legacyFiles)
	link := filepath.Join(tmp, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if dir, _, err := migrateLegacy(nd, link); err != nil || dir != nd {
		t.Errorf("symlink: %q %v", dir, err)
	}
	wantMissing(t, nd)
	// an older version holding the old profile: ErrLocked, nothing moved
	lf, err := lockDir(real)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if _, _, err := migrateLegacy(nd, real); !errors.Is(err, ErrLocked) {
		t.Errorf("locked: err = %v", err)
	}
	wantMissing(t, nd)
	wantFile(t, filepath.Join(real, "cookies.json"), "C")
}

func TestCopyProfile(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	writeTree(t, src, legacyFiles)
	writeTree(t, src, map[string]string{"lock": "", "sub/cache/keep": "K"})
	if runtime.GOOS != "windows" {
		if err := os.Symlink("/etc/passwd", filepath.Join(src, "localstorage", "evil")); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(tmp, "dst")
	if err := copyProfile(src, dst); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dst, "cookies.json"), "C")
	wantFile(t, filepath.Join(dst, "localstorage", "a.json"), "L")
	wantFile(t, filepath.Join(dst, "storage", "idb", "x", "b.idb"), "I")
	wantFile(t, filepath.Join(dst, "sub", "cache", "keep"), "K") // only the top-level cache is skipped
	wantMissing(t, filepath.Join(dst, "lock"))
	wantMissing(t, filepath.Join(dst, "cache"))
	wantMissing(t, filepath.Join(dst, "localstorage", "evil"))
	wantFile(t, filepath.Join(src, "cookies.json"), "C") // a copy: the source stays
	if err := copyProfile(src, dst); err == nil {
		t.Error("copy into an existing directory succeeded")
	}
}

func TestMigrateCache(t *testing.T) {
	tmp := t.TempDir()
	prof := filepath.Join(tmp, "profile")
	writeTree(t, prof, map[string]string{"cache/marker": "M"})
	cd := filepath.Join(tmp, "caches", "browser-go", "cache")
	migrateCache(prof, cd)
	wantFile(t, filepath.Join(cd, "marker"), "M")
	wantMissing(t, filepath.Join(prof, "cache"))
	// the new cache exists: an old one is left alone
	writeTree(t, prof, map[string]string{"cache/marker": "M2"})
	migrateCache(prof, cd)
	wantFile(t, filepath.Join(prof, "cache", "marker"), "M2")
	wantFile(t, filepath.Join(cd, "marker"), "M")
}

// Open with the default directories: the profile and the disk cache go
// to the OS's folders (internal/appdirs), a profile left in the oldest
// location (~/.local/share/browser-go/profile) is migrated, and the cache
// moves out of the profile.
func TestOpenDefaultDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	writeTree(t, filepath.Join(home, ".local", "share", "browser-go", "profile"), legacyFiles)
	pd, err1 := DefaultDir()
	cd, err2 := DefaultCacheDir()
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if got := defaultDirForRead(); got != filepath.Join(home, ".local", "share", "browser-go", "profile") {
		t.Errorf("defaultDirForRead before migration = %q", got)
	}
	p, err := Open(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Dir() != pd {
		t.Errorf("Dir = %q, want %q", p.Dir(), pd)
	}
	if p.DiskCache() == nil || p.DiskCache().dir != cd {
		t.Errorf("disk cache dir = %v, want %q", p.DiskCache(), cd)
	}
	wantFile(t, filepath.Join(pd, "cookies.json"), "C")
	wantFile(t, filepath.Join(cd, "marker"), "M")
	wantMissing(t, filepath.Join(pd, "cache"))
	if got := defaultDirForRead(); got != pd {
		t.Errorf("defaultDirForRead = %q", got)
	}
	// the cache folder is protected from page file: loads too
	l := netload.NewLoader()
	p.ConfigureLoader(l)
	protected := l.ProtectedPaths
	found := false
	for _, x := range protected {
		found = found || x == cd
	}
	if !found {
		t.Errorf("ProtectedPaths %q lack the cache %q", protected, cd)
	}
}
