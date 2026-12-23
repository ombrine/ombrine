package shell

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrUnsupported is returned when the platform has no mechanism for the
// requested action.
var ErrUnsupported = errors.New("shell: not supported on this platform")

// callTimeout bounds each public call (socket deadlines, waits on system
// calls run in helper goroutines). A variable so tests can shorten it.
var callTimeout = 5 * time.Second

// maxPathLen bounds the paths accepted (bytes).
const maxPathLen = 32 << 10

// checkPath validates a path argument: non-empty, absolute, already
// cleaned, no NUL bytes.
func checkPath(path string) error {
	switch {
	case path == "":
		return errors.New("shell: empty path")
	case len(path) > maxPathLen:
		return errors.New("shell: path too long")
	case strings.IndexByte(path, 0) >= 0:
		return errors.New("shell: path contains a NUL byte")
	case !filepath.IsAbs(path):
		return errors.New("shell: path is not absolute")
	case filepath.Clean(path) != path:
		return errors.New("shell: path is not clean")
	}
	if runtime.GOOS == "windows" && (strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`)) {
		return errors.New("shell: device namespace paths are not accepted")
	}
	return nil
}

// fileURI returns the file:// URI of an absolute slash-separated path,
// percent-encoding every byte outside the RFC 3986 unreserved set (and
// '/'), so spaces, '%', '#', '?' and non-ASCII names survive.
func fileURI(path string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len("file://") + len(path)*3)
	b.WriteString("file://")
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c == '/' || c == '-' || c == '.' || c == '_' || c == '~' ||
			'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&15])
	}
	return b.String()
}

// sanitizeURL prepares a URL for storage in file metadata: control
// characters (CR, LF, NUL...) are removed and the result is cut to at
// most max bytes on a UTF-8 boundary.
func sanitizeURL(u string, max int) string {
	u = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(u, ""))
	if len(u) > max {
		i := max
		for i > 0 && u[i]&0xC0 == 0x80 {
			i--
		}
		u = u[:i]
	}
	return u
}

// pathError reports a failed operation on a path.
type pathError struct {
	op, path string
	err      error
}

func (e *pathError) Error() string { return "shell: " + e.op + " " + e.path + ": " + e.err.Error() }
func (e *pathError) Unwrap() error { return e.err }

var (
	errRefusedADS      = errors.New("shell: refusing to open an alternate data stream")
	errRefusedTrailing = errors.New("shell: refusing to open a name with trailing dots or spaces")
)

// refusedType is returned by OpenFile for executable types.
func refusedType(ext string) error {
	return errors.New("shell: refusing to open executable type " + ext + " (use ShowInFolder)")
}
