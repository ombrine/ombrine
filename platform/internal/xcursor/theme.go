package xcursor

import (
	"bufio"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Theme lookup limits.
const (
	MaxInheritDepth = 10       // Inherits= nesting followed
	maxThemes       = 64       // themes in one resolved chain
	maxIndexBytes   = 64 << 10 // index.theme bytes read
	maxPathDirs     = 64       // search path entries
	maxCacheEntries = 512      // loaded cursors kept per Loader
	// DefaultSize is the cursor size without any setting.
	DefaultSize = 24
	// MaxSize bounds the requested size (larger settings are clamped).
	MaxSize = MaxDim
)

// Settings are the cursor theme and nominal size in device pixels.
type Settings struct {
	Theme string
	Size  int
}

// Resolve applies libXcursor's priorities. Theme: $XCURSOR_THEME, the
// Xcursor.theme resource (resTheme), then "default". Size:
// $XCURSOR_SIZE, the Xcursor.size resource (resSize), Xft.dpi×16/72
// (dpi), then DefaultSize. getenv is os.Getenv outside tests; zero or
// empty arguments mean "not set".
func Resolve(getenv func(string) string, resTheme string, resSize int, dpi float64) Settings {
	if getenv == nil {
		getenv = os.Getenv
	}
	s := Settings{Theme: "default", Size: DefaultSize}
	if t := strings.TrimSpace(getenv("XCURSOR_THEME")); validTheme(t) {
		s.Theme = t
	} else if t := strings.TrimSpace(resTheme); validTheme(t) {
		s.Theme = t
	}
	if n, err := strconv.Atoi(strings.TrimSpace(getenv("XCURSOR_SIZE"))); err == nil && n > 0 {
		s.Size = n
	} else if resSize > 0 {
		s.Size = resSize
	} else if dpi > 0 && !math.IsInf(dpi, 0) && !math.IsNaN(dpi) {
		if n := int(dpi * 16 / 72); n > 0 {
			s.Size = n
		}
	}
	s.Size = max(1, min(s.Size, MaxSize))
	return s
}

// validTheme reports whether a theme name can be used as one path
// component (names come from the environment, X resources and
// index.theme files).
func validTheme(t string) bool {
	return t != "" && t != "." && t != ".." && len(t) <= 255 &&
		!strings.ContainsAny(t, "/\\\x00")
}

// SearchPath returns the directories searched for cursor themes:
// $XCURSOR_PATH (colon separated), else libXcursor's default
// ~/.local/share/icons (or $XDG_DATA_HOME/icons), ~/.icons,
// $XDG_DATA_DIRS/icons (default /usr/local/share:/usr/share),
// /usr/share/pixmaps. A leading ~ is the home directory.
func SearchPath(getenv func(string) string) []string {
	if getenv == nil {
		getenv = os.Getenv
	}
	home := getenv("HOME")
	var raw []string
	if p := getenv("XCURSOR_PATH"); p != "" {
		raw = strings.Split(p, ":")
	} else {
		dataHome := getenv("XDG_DATA_HOME")
		if dataHome == "" && home != "" {
			dataHome = filepath.Join(home, ".local", "share")
		}
		if dataHome != "" {
			raw = append(raw, filepath.Join(dataHome, "icons"))
		}
		raw = append(raw, "~/.icons")
		dataDirs := getenv("XDG_DATA_DIRS")
		if dataDirs == "" {
			dataDirs = "/usr/local/share:/usr/share"
		}
		for _, d := range strings.Split(dataDirs, ":") {
			if d != "" {
				raw = append(raw, filepath.Join(d, "icons"))
			}
		}
		raw = append(raw, "/usr/share/icons", "/usr/share/pixmaps")
	}
	var out []string
	seen := map[string]bool{}
	for _, d := range raw {
		if d == "~" || strings.HasPrefix(d, "~/") {
			if home == "" {
				continue
			}
			d = filepath.Join(home, d[1:])
		}
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		d = filepath.Clean(d)
		if seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
		if len(out) == maxPathDirs {
			break
		}
	}
	return out
}

// parseInherits returns the themes listed by the Inherits key of an
// index.theme (libXcursor's _XcursorThemeInherits: separated by commas,
// semicolons or white space).
func parseInherits(r io.Reader) []string {
	sc := bufio.NewScanner(io.LimitReader(r, maxIndexBytes))
	sc.Buffer(make([]byte, 0, 4096), maxIndexBytes)
	for sc.Scan() {
		ln := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(ln, "Inherits") {
			continue
		}
		rest := strings.TrimLeft(ln[len("Inherits"):], " \t")
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		var out []string
		for _, f := range strings.FieldsFunc(rest[1:], func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '\t' || r == ':'
		}) {
			if validTheme(f) {
				out = append(out, f)
			}
		}
		return out
	}
	return nil
}

// Loader finds and decodes cursors in themes, caching the results.
// It is safe for concurrent use.
type Loader struct {
	path []string

	mu       sync.Mutex
	cache    map[cacheKey]*Cursor // nil value: known miss
	inherits map[string][]string  // theme -> Inherits of its first index.theme
}

type cacheKey struct {
	theme, name string
	size        int
}

// NewLoader returns a loader over the given search path (SearchPath(nil)
// when nil).
func NewLoader(path []string) *Loader {
	if path == nil {
		path = SearchPath(nil)
	}
	return &Loader{path: path, cache: map[cacheKey]*Cursor{}, inherits: map[string][]string{}}
}

var (
	defaultLoaderOnce sync.Once
	defaultLoader     *Loader
)

// Default returns the process-wide loader over SearchPath(nil).
func Default() *Loader {
	defaultLoaderOnce.Do(func() { defaultLoader = NewLoader(nil) })
	return defaultLoader
}

// Path returns the loader's search path.
func (l *Loader) Path() []string { return append([]string(nil), l.path...) }

// Flush drops the cached cursors and theme inheritance (after a theme
// change, or to see files installed since).
func (l *Loader) Flush() {
	l.mu.Lock()
	l.cache = map[cacheKey]*Cursor{}
	l.inherits = map[string][]string{}
	l.mu.Unlock()
}

// Chain returns the themes searched for theme, in order: the theme, the
// themes it inherits from (depth first, at most MaxInheritDepth deep,
// each theme once), then the same for "default".
func (l *Loader) Chain(theme string) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(t string, depth int)
	walk = func(t string, depth int) {
		if depth > MaxInheritDepth || seen[t] || len(out) >= maxThemes || !validTheme(t) {
			return
		}
		seen[t] = true
		out = append(out, t)
		for _, p := range l.themeInherits(t) {
			walk(p, depth+1)
		}
	}
	walk(theme, 0)
	walk("default", 0)
	return out
}

// themeInherits reads the Inherits list of the first index.theme of t
// along the search path (as libXcursor does).
func (l *Loader) themeInherits(t string) []string {
	l.mu.Lock()
	inh, ok := l.inherits[t]
	l.mu.Unlock()
	if ok {
		return inh
	}
	for _, dir := range l.path {
		f := l.openRegular(filepath.Join(dir, t, "index.theme"), maxIndexBytes*16)
		if f == nil {
			continue
		}
		inh = parseInherits(f)
		f.Close()
		break
	}
	l.mu.Lock()
	if len(l.inherits) < 4*maxThemes {
		l.inherits[t] = inh
	}
	l.mu.Unlock()
	return inh
}

// openRegular opens name if it is (or links to) a regular file of at most
// limit bytes: devices, FIFOs (whose open would block), directories and
// dangling links are skipped.
func (l *Loader) openRegular(name string, limit int64) *os.File {
	fi, err := os.Stat(name) // follows symlinks: themes alias names with them
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil
	}
	f, err := os.Open(name)
	if err != nil {
		return nil
	}
	return f
}

// Load finds the first of names in theme's chain (Chain) and decodes
// it at the nominal size closest to size. In each theme, every name is
// tried before moving on to the inherited themes, so the user's theme
// wins over a legacy alias in a fallback theme. It returns nil when no
// theme has any of the names.
func (l *Loader) Load(theme string, names []string, size int) *Cursor {
	if len(names) == 0 {
		return nil
	}
	size = max(1, min(size, MaxSize))
	key := cacheKey{theme, names[0], size}
	l.mu.Lock()
	if c, ok := l.cache[key]; ok {
		l.mu.Unlock()
		return c
	}
	l.mu.Unlock()
	c := l.load(theme, names, size)
	l.mu.Lock()
	if len(l.cache) >= maxCacheEntries {
		l.cache = map[cacheKey]*Cursor{}
	}
	l.cache[key] = c
	l.mu.Unlock()
	return c
}

func (l *Loader) load(theme string, names []string, size int) *Cursor {
	for _, t := range l.Chain(theme) {
		for _, n := range names {
			if !validTheme(n) {
				continue
			}
			for _, dir := range l.path {
				f := l.openRegular(filepath.Join(dir, t, "cursors", n), MaxFileSize)
				if f == nil {
					continue
				}
				fi, err := f.Stat()
				var c *Cursor
				if err == nil {
					c, err = Decode(f, fi.Size(), size)
				}
				f.Close()
				if err == nil && c != nil {
					return c
				}
			}
		}
	}
	return nil
}
