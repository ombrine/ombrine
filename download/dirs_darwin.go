//go:build darwin

package download

import (
	"os"
	"path/filepath"
)

// DefaultDir returns the OS Downloads folder, $HOME/Downloads (absolute; it
// may not exist yet), or "" if no home directory is known.
func DefaultDir() string {
	home := os.Getenv("HOME")
	if home == "" || !filepath.IsAbs(home) {
		h, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(h) {
			return ""
		}
		home = h
	}
	return filepath.Join(filepath.Clean(home), "Downloads")
}
