package netload

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Protected local paths: page-initiated file: loads (subresources and
// frames of file: documents, links followed from them) may never reach
// the browser's own data (profile: cookies, localStorage, history, cache)
// or the kernel's pseudo file systems (/proc/self/environ, /proc/self/mem,
// /sys, /dev), whatever path tricks the URL uses: "..", symlinks, or
// /proc/self/root and /proc/self/cwd. The check is made on the lexical
// path, again on the path with every symlink resolved, and after opening
// on the opened file's identity (so a symlink swapped between check and
// open is detected).

// ErrProtectedPath is returned for file: URLs naming a protected path.
var ErrProtectedPath = errors.New("netload: file: access to a protected path not allowed")

// systemProtectedRoots are always protected (pseudo file systems).
func systemProtectedRoots(goos string) []string {
	switch goos {
	case "windows", "plan9", "js", "wasip1":
		return nil
	case "linux", "android":
		return []string{"/proc", "/sys", "/dev"}
	}
	return []string{"/dev", "/proc", "/sys"} // BSDs, macOS: harmless if absent
}

// defaultDataDirs are the browser's default data directories
// ($XDG_DATA_HOME/browser-go, ~/.local/share/browser-go: see
// profile.DefaultDir), protected even when the loader was not configured
// with the profile.
func defaultDataDirs() []string {
	var out []string
	if x := os.Getenv("XDG_DATA_HOME"); x != "" && filepath.IsAbs(x) {
		out = append(out, filepath.Join(x, "browser-go"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		out = append(out, filepath.Join(home, ".local", "share", "browser-go"))
	}
	return out
}

func (l *Loader) protectedRoots() []string {
	roots := append(systemProtectedRoots(runtime.GOOS), defaultDataDirs()...)
	for _, p := range l.ProtectedPaths {
		if p != "" {
			if a, err := filepath.Abs(p); err == nil {
				roots = append(roots, a)
			}
		}
	}
	// Each root also in its symlink-resolved form.
	n := len(roots)
	for _, r := range roots[:n] {
		if rr, err := filepath.EvalSymlinks(r); err == nil && rr != r {
			roots = append(roots, rr)
		}
	}
	return roots
}

func foldPaths() bool { return runtime.GOOS == "windows" || runtime.GOOS == "darwin" }

// underRoot reports whether path p is root or inside it (both cleaned,
// absolute).
func underRoot(p, root string) bool {
	if foldPaths() {
		p, root = strings.ToLower(p), strings.ToLower(root)
	}
	if p == root {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(root, sep) {
		root += sep
	}
	return strings.HasPrefix(p, root)
}

func underAny(p string, roots []string) bool {
	for _, r := range roots {
		if underRoot(p, r) {
			return true
		}
	}
	return false
}

// checkProtectedPath decides, before opening, whether p may be opened by
// a page-initiated load. It returns the symlink-resolved path to compare
// the opened file with ("" if p does not exist: opening then fails).
func (l *Loader) checkProtectedPath(p string, roots []string) (string, error) {
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) || underAny(clean, roots) {
		return "", ErrProtectedPath
	}
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", ErrProtectedPath // unresolvable (loops, permissions): fail closed
	}
	if real, err = filepath.Abs(real); err != nil || underAny(real, roots) {
		return "", ErrProtectedPath
	}
	return real, nil
}

// checkOpenedFile verifies that the opened file is the one that was
// checked (no symlink swap in between).
func checkOpenedFile(st os.FileInfo, real string) error {
	if real == "" {
		// p did not exist when checked but was opened: something created
		// it in between; refuse rather than guess.
		return ErrProtectedPath
	}
	rst, err := os.Stat(real)
	if err != nil || !os.SameFile(st, rst) {
		return ErrProtectedPath
	}
	return nil
}
