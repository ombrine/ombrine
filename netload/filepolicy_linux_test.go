//go:build linux

package netload

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// The O_PATH walk (Android) opens files below directories that may be
// searched but not read, where os.OpenRoot fails, and keeps the
// no-symlink guarantees of the os.Root walk.
func TestOpenResolvedOPath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// a search-only directory on the way, like "/" and /data for an
	// Android app
	locked := filepath.Join(dir, "locked")
	os.MkdirAll(filepath.Join(locked, "sub"), 0o700)
	a := filepath.Join(locked, "sub", "a.html")
	os.WriteFile(a, []byte("A"), 0o600)
	if err := os.Chmod(locked, 0o100); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o700)
	if os.Geteuid() != 0 {
		if r, err := os.OpenRoot(locked); err == nil {
			r.Close()
			t.Fatal("search-only directory opened for reading")
		}
	}
	f, err := openResolvedOPath(a, os.O_RDONLY|oNonblock)
	if err != nil {
		t.Fatalf("open below a search-only directory: %v", err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "A" {
		t.Fatalf("read %q", b)
	}
	// directories open too (listings)
	f, err = openResolvedOPath(filepath.Join(locked, "sub"), os.O_RDONLY)
	if err != nil {
		t.Fatalf("directory: %v", err)
	}
	if st, err := f.Stat(); err != nil || !st.IsDir() {
		t.Fatalf("directory stat: %v", err)
	}
	f.Close()
	if _, err := openResolvedOPath(filepath.Join(locked, "sub", "missing"), os.O_RDONLY); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := openResolvedOPath("relative/path", os.O_RDONLY); !errors.Is(err, ErrProtectedPath) {
		t.Fatalf("relative: %v", err)
	}
	if f, err := openResolvedOPath("/", os.O_RDONLY); err == nil {
		f.Close()
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("/: %v", err)
	}
	os.Chmod(locked, 0o700)

	// swaps after the check: the file, then a parent directory, become
	// symlinks to a protected file
	prof := filepath.Join(dir, "profile")
	os.MkdirAll(filepath.Join(prof, "sub"), 0o700)
	secret := filepath.Join(prof, "sub", "a.html")
	os.WriteFile(secret, []byte("SECRET"), 0o600)
	os.Rename(a, a+".old")
	if err := os.Symlink(secret, a); err != nil {
		t.Skip(err)
	}
	if f, err := openResolvedOPath(a, os.O_RDONLY); !errors.Is(err, ErrProtectedPath) {
		if f != nil {
			f.Close()
		}
		t.Errorf("swapped file accepted: %v", err)
	}
	os.Rename(a+".old", a)
	sub := filepath.Join(locked, "sub")
	os.Rename(sub, sub+".old")
	os.Symlink(filepath.Join(prof, "sub"), sub)
	if f, err := openResolvedOPath(a, os.O_RDONLY); !errors.Is(err, ErrProtectedPath) {
		if f != nil {
			f.Close()
		}
		t.Errorf("swapped directory accepted: %v", err)
	}
	// a file where a directory was expected
	if _, err := openResolvedOPath(filepath.Join(sub+".old", "a.html", "x"), os.O_RDONLY); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("file as directory: %v", err)
	}
}
