package profile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"browser/internal/appdirs"
)

// The product was renamed from browser-go: the default profile and its
// disk cache under the old name are moved to the new folders, a new
// profile uses the new name, and the old profile stays in use when it
// cannot be moved.

func renameEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	return home
}

func openDefault(t *testing.T) *Profile {
	t.Helper()
	p, err := Open(Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func TestOpenNewProfileUsesNewName(t *testing.T) {
	renameEnv(t)
	pd, _ := DefaultDir()
	if filepath.Base(filepath.Dir(pd)) == appdirs.LegacyName {
		t.Fatalf("DefaultDir %q uses the old name", pd)
	}
	p := openDefault(t)
	if p.Dir() != pd {
		t.Errorf("Dir = %q, want %q", p.Dir(), pd)
	}
	for _, old := range appdirs.LegacyProfileDirs() {
		wantMissing(t, old)
	}
	wantMissing(t, appdirs.LegacyCacheDir())
}

func TestOpenMigratesOldName(t *testing.T) {
	renameEnv(t)
	olds := appdirs.LegacyProfileDirs()
	oldCache := appdirs.LegacyCacheDir()
	if len(olds) == 0 || oldCache == "" {
		t.Fatal("no legacy directories")
	}
	writeTree(t, olds[0], map[string]string{"cookies.json": "C", "localstorage/a.json": "L"})
	writeTree(t, oldCache, map[string]string{"marker": "M"})
	if len(olds) > 1 { // an even older copy: the most recent one wins
		writeTree(t, olds[1], map[string]string{"cookies.json": "OLDER"})
	}
	if got := defaultDirForRead(); got != olds[0] {
		t.Errorf("defaultDirForRead before migration = %q, want %q", got, olds[0])
	}
	pd, _ := DefaultDir()
	cd, _ := DefaultCacheDir()
	p := openDefault(t)
	if p.Dir() != pd {
		t.Errorf("Dir = %q, want %q", p.Dir(), pd)
	}
	wantFile(t, filepath.Join(pd, "cookies.json"), "C")
	wantFile(t, filepath.Join(pd, "localstorage", "a.json"), "L")
	wantFile(t, filepath.Join(cd, "marker"), "M")
	wantMissing(t, olds[0])
	wantMissing(t, oldCache)
	if len(olds) > 1 {
		wantFile(t, filepath.Join(olds[1], "cookies.json"), "OLDER")
	}
	if got := defaultDirForRead(); got != pd {
		t.Errorf("defaultDirForRead = %q", got)
	}
}

// Both exist: the new profile is used and the old one is left alone,
// including its cache.
func TestOpenNewNameWinsOverOld(t *testing.T) {
	renameEnv(t)
	pd, _ := DefaultDir()
	old := appdirs.LegacyProfileDirs()[0]
	oldCache := appdirs.LegacyCacheDir()
	writeTree(t, pd, map[string]string{"cookies.json": "NEW"})
	writeTree(t, old, map[string]string{"cookies.json": "OLD"})
	writeTree(t, oldCache, map[string]string{"marker": "M"})
	p := openDefault(t)
	if p.Dir() != pd {
		t.Errorf("Dir = %q, want %q", p.Dir(), pd)
	}
	wantFile(t, filepath.Join(old, "cookies.json"), "OLD")
	wantFile(t, filepath.Join(oldCache, "marker"), "M")
}

// The old profile can be neither renamed nor copied: it stays the
// profile, nothing is lost or split.
func TestOpenKeepsOldNameWhenItCannotMove(t *testing.T) {
	renameEnv(t)
	pd, _ := DefaultDir()
	old := appdirs.LegacyProfileDirs()[0]
	writeTree(t, old, map[string]string{"cookies.json": "C"})
	// a file where the copy's temporary directory goes
	writeTree(t, filepath.Dir(pd), map[string]string{filepath.Base(pd) + ".migrating": "x"})
	defer func(f func(string, string) error) { renameProfile = f }(renameProfile)
	renameProfile = func(string, string) error { return errors.New("cross-device link") }
	p := openDefault(t)
	if p.Dir() != old {
		t.Errorf("Dir = %q, want the old %q", p.Dir(), old)
	}
	wantFile(t, filepath.Join(old, "cookies.json"), "C")
	if _, err := os.Lstat(pd); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("new profile directory created: %v", err)
	}
}
