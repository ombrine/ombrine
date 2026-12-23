//go:build linux

package shell

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func getxattr(t *testing.T, path, name string) (string, bool) {
	t.Helper()
	buf := make([]byte, 4096)
	n, err := syscall.Getxattr(path, name, buf)
	if err == syscall.ENOTSUP || err == syscall.EOPNOTSUPP {
		t.Skip("no user xattrs on", filepath.Dir(path))
	}
	if err != nil {
		return "", false
	}
	return string(buf[:n]), true
}

func TestMarkFromWeb(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.zip")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MarkFromWeb(p, "https://example.com/f.zip\r\n", "https://example.com/page"); err != nil {
		t.Fatal(err)
	}
	if v, ok := getxattr(t, p, "user.xdg.origin.url"); !ok {
		t.Skip("xattrs not stored on this file system")
	} else if v != "https://example.com/f.zip" {
		t.Errorf("origin %q", v)
	}
	if v, _ := getxattr(t, p, "user.xdg.referrer.url"); v != "https://example.com/page" {
		t.Errorf("referrer %q", v)
	}

	// Private mode: nothing recorded.
	q := filepath.Join(t.TempDir(), "g.zip")
	os.WriteFile(q, []byte("x"), 0o644)
	if err := MarkFromWeb(q, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := getxattr(t, q, "user.xdg.origin.url"); ok {
		t.Error("origin recorded in private mode")
	}
	if MarkFromWeb(filepath.Join(t.TempDir(), "missing"), "https://x/", "") == nil {
		t.Error("missing file: no error")
	}
}
