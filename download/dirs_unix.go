//go:build !windows && !darwin && !(js && wasm)

package download

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// DefaultDir returns the OS Downloads folder (absolute; it may not exist
// yet): XDG_DOWNLOAD_DIR from $XDG_CONFIG_HOME/user-dirs.dirs (default
// ~/.config/user-dirs.dirs; only "$HOME/..." and absolute values are
// accepted, like xdg-user-dirs; at most 64 KiB is read), else
// $HOME/Downloads. "" if no home directory is known.
func DefaultDir() string {
	home := os.Getenv("HOME")
	if home == "" || !filepath.IsAbs(home) {
		return ""
	}
	home = filepath.Clean(home)
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" || !filepath.IsAbs(cfg) {
		cfg = filepath.Join(home, ".config")
	}
	if data := readUserDirs(filepath.Join(cfg, "user-dirs.dirs")); data != nil {
		// xdg-user-dirs points a missing folder at $HOME itself; like
		// Chromium, never drop downloads loose into the home directory
		if d := parseUserDirsDownload(data, home); d != "" && d != home {
			return d
		}
	}
	return filepath.Join(home, "Downloads")
}

// readUserDirs reads at most maxUserDirsBytes of a regular file. O_NONBLOCK
// keeps a FIFO planted at the path from blocking the open.
func readUserDirs(path string) []byte {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, maxUserDirsBytes))
	if err != nil {
		return nil
	}
	return data
}
