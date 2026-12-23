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
// path, on every symlink met while resolving it (a link to the kernel's
// magic links /proc/self/exe or /proc/self/fd/N resolves to a path
// outside /proc), on the path with every symlink resolved, and the
// resolved path is then opened one component at a time without
// following symlinks (openResolved), so a file or directory swapped for
// a symlink between the check and the open is refused.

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
	if err := checkSymlinkChain(clean, roots); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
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

// maxSymlinks bounds symlink expansions while resolving a path (Linux
// allows 40; macOS 32).
const maxSymlinks = 255

func splitPath(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r < 0x80 && os.IsPathSeparator(uint8(r)) })
}

// checkSymlinkChain resolves the absolute, clean path p component by
// component and refuses (ErrProtectedPath) if any component or symlink
// target on the way is inside a protected root. filepath.EvalSymlinks
// alone only shows the final target, and kernel magic links
// (/proc/self/exe, /proc/self/cwd, /proc/self/fd/N) resolve to paths
// outside /proc. A missing component returns an os.ErrNotExist error.
func checkSymlinkChain(p string, roots []string) error {
	vol := filepath.VolumeName(p)
	resolved := vol + string(filepath.Separator)
	pending := splitPath(p[len(vol):])
	links := 0
	for steps := 0; len(pending) > 0; steps++ {
		if steps > 1<<16 {
			return ErrProtectedPath
		}
		c := pending[0]
		pending = pending[1:]
		switch c {
		case ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, c)
		if underAny(next, roots) {
			return ErrProtectedPath
		}
		fi, err := os.Lstat(next)
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if links++; links > maxSymlinks {
			return ErrProtectedPath
		}
		target, err := os.Readlink(next)
		if err != nil {
			return err
		}
		dest := filepath.Join(resolved, target)
		if filepath.IsAbs(target) {
			dest = filepath.Clean(target)
			tv := filepath.VolumeName(target)
			resolved = tv + string(filepath.Separator)
			target = target[len(tv):]
		}
		if underAny(dest, roots) {
			return ErrProtectedPath
		}
		pending = append(splitPath(target), pending...)
		if len(pending) > 1<<12 {
			return ErrProtectedPath
		}
	}
	return nil
}

// openResolved opens the symlink-resolved, absolute path real for
// reading without following any symlink: each directory is opened
// relative to the previous one (os.Root, which never leaves the
// directory it was opened on), and every component must be the
// directory or file that a no-follow stat saw at that name. A component
// swapped for a symlink (to a protected file) after checkProtectedPath
// fails with ErrProtectedPath instead of being followed.
func openResolved(real string, flag int) (*os.File, error) {
	vol := filepath.VolumeName(real)
	root, err := os.OpenRoot(vol + string(filepath.Separator))
	if err != nil {
		return nil, err
	}
	defer func() { root.Close() }()
	parts := splitPath(real[len(vol):])
	if len(parts) == 0 {
		return root.OpenFile(".", flag, 0)
	}
	for _, c := range parts[:len(parts)-1] {
		fi, err := root.Lstat(c)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			return nil, ErrProtectedPath // a symlink (resolved paths have none) or not a directory
		}
		next, err := root.OpenRoot(c)
		if err != nil {
			return nil, err
		}
		if st, err := next.Stat("."); err != nil || !os.SameFile(fi, st) {
			next.Close()
			return nil, ErrProtectedPath
		}
		root.Close()
		root = next
	}
	base := parts[len(parts)-1]
	fi, err := root.Lstat(base)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, ErrProtectedPath
	}
	f, err := root.OpenFile(base, flag, 0)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !os.SameFile(fi, st) {
		f.Close()
		return nil, ErrProtectedPath
	}
	return f, nil
}
