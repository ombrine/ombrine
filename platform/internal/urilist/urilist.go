// Package urilist parses text/uri-list data (RFC 2483), as sent by file
// managers for drag and drop (XDND, Wayland) and returned by the XDG
// desktop portal's FileChooser, into local file paths and other URIs.
// The input is untrusted: sizes and counts are bounded.
package urilist

import (
	"net/url"
	"os"
	"path"
	"strings"
	"unicode/utf8"
)

// Limits.
const (
	// MaxBytes is the most input Parse looks at.
	MaxBytes = 1 << 20
	// MaxURILen bounds one URI; longer lines are skipped.
	MaxURILen = 16 << 10
)

// Parse splits a text/uri-list: one URI per line (CRLF, LF tolerated),
// lines starting with '#' and blank lines ignored. file: URIs naming a
// local file become absolute paths in files; other absolute URIs (with a
// scheme) go to uris. At most max entries are returned in total (max <= 0
// means none); input past MaxBytes is ignored.
func Parse(data string, max int) (files, uris []string) {
	if len(data) > MaxBytes {
		data = data[:MaxBytes]
	}
	for len(data) > 0 && len(files)+len(uris) < max {
		line := data
		if i := strings.IndexByte(data, '\n'); i >= 0 {
			line, data = data[:i], data[i+1:]
		} else {
			data = ""
		}
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || len(line) > MaxURILen || !utf8.ValidString(line) {
			continue
		}
		if p, ok := FilePath(line); ok {
			files = append(files, p)
			continue
		}
		if u, err := url.Parse(line); err == nil && u.Scheme != "" && !strings.EqualFold(u.Scheme, "file") &&
			!strings.ContainsAny(line, "\x00\r\n\t ") {
			uris = append(uris, line)
		}
	}
	return files, uris
}

// FilePath converts a file: URI to an absolute local path (percent
// escapes decoded). The host must be empty, "localhost" or this
// machine's host name. It returns false for anything else, including
// paths with NUL bytes and relative paths.
func FilePath(uri string) (string, bool) {
	if len(uri) > MaxURILen || len(uri) < 6 || !strings.EqualFold(uri[:5], "file:") {
		return "", false
	}
	u, err := url.Parse(uri)
	if err != nil || !strings.EqualFold(u.Scheme, "file") || u.Opaque != "" || u.User != nil {
		return "", false
	}
	switch h := u.Host; {
	case h == "", strings.EqualFold(h, "localhost"):
	default:
		if host, err := os.Hostname(); err != nil || !strings.EqualFold(h, host) {
			return "", false
		}
	}
	p := u.Path
	if p == "" || p[0] != '/' || strings.IndexByte(p, 0) >= 0 {
		return "", false
	}
	return path.Clean(p), true
}
