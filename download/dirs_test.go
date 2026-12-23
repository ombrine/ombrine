package download

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseUserDirsDownload(t *testing.T) {
	const home = "/home/u"
	tests := []struct{ data, want string }{
		{"", ""},
		{`XDG_DOWNLOAD_DIR="$HOME/Downloads"`, "/home/u/Downloads"},
		{"# comment\nXDG_DESKTOP_DIR=\"$HOME/Desktop\"\nXDG_DOWNLOAD_DIR=\"$HOME/Téléchargements\"\n", "/home/u/Téléchargements"},
		{`XDG_DOWNLOAD_DIR="/srv/dl"`, "/srv/dl"},
		{"  XDG_DOWNLOAD_DIR = \"$HOME/x\"  # trailing\r\n", "/home/u/x"},
		{`XDG_DOWNLOAD_DIR="$HOME"`, "/home/u"},
		{`XDG_DOWNLOAD_DIR="$HOME/a\"b"`, `/home/u/a"b`},
		{`XDG_DOWNLOAD_DIR="$HOME/../../etc"`, "/etc"},
		{`XDG_DOWNLOAD_DIR=$HOME/unquoted`, ""},
		{`XDG_DOWNLOAD_DIR="relative/dir"`, ""},
		{`XDG_DOWNLOAD_DIR="${HOME}/x"`, ""},
		{`XDG_DOWNLOAD_DIR="$HOMEx/y"`, ""},
		{`XDG_DOWNLOAD_DIR="/no/close`, ""},
		{`XDG_DOWNLOAD_DIRX="/x"`, ""},
		{`#XDG_DOWNLOAD_DIR="/x"`, ""},
		{"XDG_DOWNLOAD_DIR=\"/a\"\nXDG_DOWNLOAD_DIR=\"/b\"", "/b"},
		{"XDG_DOWNLOAD_DIR=\"/a\"\nXDG_DOWNLOAD_DIR=\"bad\"", "/a"},
		{"XDG_DOWNLOAD_DIR=\"/a\x00b\"", ""},
	}
	for _, tc := range tests {
		if got := parseUserDirsDownload([]byte(tc.data), home); got != tc.want {
			t.Errorf("parse(%q) = %q, want %q", tc.data, got, tc.want)
		}
	}
	if got := parseUserDirsDownload([]byte(`XDG_DOWNLOAD_DIR="$HOME/x"`), ""); got != "" {
		t.Errorf("no home: %q", got)
	}
	// Content past the 64 KiB cap is ignored.
	big := strings.Repeat("#", maxUserDirsBytes) + "\nXDG_DOWNLOAD_DIR=\"/late\"\n"
	if got := parseUserDirsDownload([]byte(big), home); got != "" {
		t.Errorf("past cap: %q", got)
	}
}

func TestDefaultDir(t *testing.T) {
	d := DefaultDir()
	if d != "" && !filepath.IsAbs(d) {
		t.Errorf("DefaultDir() = %q, not absolute", d)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" || runtime.GOOS == "plan9" {
		return
	}
	home := t.TempDir()
	cfg := filepath.Join(home, "cfg")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", cfg)
	if got, want := DefaultDir(), filepath.Join(home, "Downloads"); got != want {
		t.Errorf("no user-dirs: %q, want %q", got, want)
	}
	if err := os.WriteFile(filepath.Join(cfg, "user-dirs.dirs"), []byte(`XDG_DOWNLOAD_DIR="$HOME/DL"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := DefaultDir(), filepath.Join(home, "DL"); got != want {
		t.Errorf("user-dirs: %q, want %q", got, want)
	}
	if err := os.WriteFile(filepath.Join(cfg, "user-dirs.dirs"), []byte(`XDG_DOWNLOAD_DIR="$HOME/"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := DefaultDir(), filepath.Join(home, "Downloads"); got != want {
		t.Errorf("user-dirs at $HOME: %q, want %q", got, want)
	}
	t.Setenv("XDG_CONFIG_HOME", "relative")
	if got, want := DefaultDir(), filepath.Join(home, "Downloads"); got != want {
		t.Errorf("relative XDG_CONFIG_HOME: %q, want %q", got, want)
	}
	t.Setenv("HOME", "")
	if got := DefaultDir(); got != "" {
		t.Errorf("no HOME: %q", got)
	}
}
