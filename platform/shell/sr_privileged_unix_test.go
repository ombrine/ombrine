//go:build linux || freebsd || openbsd || netbsd || dragonfly

package shell

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestSRPrivilegedPortalOpenRejectsSymlink verifies that openForPortal does
// not follow symlinks when opening a file for the desktop portal.
func TestSRPrivilegedPortalOpenRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(realFile, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(realFile, link); err != nil {
		t.Fatal(err)
	}
	if fd, err := openForPortal(link, false); err == nil {
		syscall.Close(fd)
		t.Error("openForPortal(symlink) succeeded, want error (O_NOFOLLOW missing)")
	}
}
