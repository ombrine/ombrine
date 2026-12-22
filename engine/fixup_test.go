package engine

import (
	"runtime"
	"testing"
)

func TestFixupURLPaths(t *testing.T) {
	for in, want := range map[string]bool{`C:\x\a b.html`: true, `c:/x`: true, `\\srv\share\a`: true, `.\a`: true, `..\a`: true,
		`C:`: false, `c:x`: false, `example.com:80`: false, `\\`: false} {
		if got := isWindowsPathInput(in); got != want {
			t.Errorf("isWindowsPathInput(%q) = %v", in, got)
		}
	}
	if runtime.GOOS != "windows" {
		if got := FixupURL("/tmp/a b#c.html"); got != "file:///tmp/a%20b%23c.html" {
			t.Errorf("FixupURL unix path: %q", got)
		}
		return
	}
	if got := FixupURL(`C:\x\a b.html`); got != "file:///C:/x/a%20b.html" {
		t.Errorf("FixupURL drive path: %q", got)
	}
	if got := FixupURL(`\\srv\share\a.html`); got != "file://srv/share/a.html" {
		t.Errorf("FixupURL UNC path: %q", got)
	}
}
