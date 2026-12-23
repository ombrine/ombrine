package netload

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
)

// file: URL <-> local path conversion.
//
// The conversions are pure functions of a GOOS string so the Windows rules
// (drive letters, UNC shares, DOS device names) are unit-tested on every
// platform; fetchFile and FilePathToURL pass runtime.GOOS.

// ErrDevicePath is returned for file: URLs that name a Windows device
// (\\.\, \\?\, CON, NUL, COM1, ...) or an NTFS alternate data stream.
var ErrDevicePath = errors.New("netload: file: URL names a device or stream, not a file")

// filePathFor converts a file: URL to a local path using the path rules
// of goos. u.Path is already percent-decoded by net/url.
func filePathFor(u *url.URL, goos string) (string, error) {
	if goos == "windows" {
		return windowsFilePath(u)
	}
	if h := strings.ToLower(u.Host); h != "" && h != "localhost" {
		return "", fmt.Errorf("netload: file: URL with remote host %q", u.Host)
	}
	p := u.Path
	if p == "" {
		p = "/"
	}
	if strings.ContainsRune(p, 0) {
		return "", ErrInvalidURL
	}
	return p, nil
}

func isDriveLetter(s string) bool {
	return len(s) == 2 && isASCIIAlpha(s[0]) && (s[1] == ':' || s[1] == '|')
}

// windowsFilePath maps
//
//	file:///C:/x/y.html      -> C:\x\y.html   (also C|, file://C:/x)
//	file://server/share/x    -> \\server\share\x
//	file:////server/share/x  -> \\server\share\x
//	file:///x/y              -> \x\y (root of the current drive)
//
// and rejects device namespaces, reserved DOS device names, alternate data
// streams and characters Windows does not allow in file names.
func windowsFilePath(u *url.URL) (string, error) {
	host, p := u.Host, u.Path
	if strings.EqualFold(host, "localhost") {
		host = ""
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return "", ErrInvalidURL
		}
	}
	// A decoded %5C is a separator on Windows; treat it as one before the
	// device checks so it cannot hide a "\\.\" prefix.
	p = strings.ReplaceAll(p, `\`, "/")
	if isDriveLetter(host) { // file://C:/x (WHATWG: a drive, not a host)
		p, host = "/"+host[:1]+":"+p, ""
	}
	if host == "" && strings.HasPrefix(p, "//") { // file:////server/share
		rest := strings.TrimLeft(p, "/")
		host, p, _ = strings.Cut(rest, "/")
		p = "/" + p
		if host == "" {
			return "", ErrInvalidURL
		}
	}
	var out string
	if host != "" {
		if u.Port() != "" || strings.ContainsAny(host, `:/\*?"<>|%@[]`) || strings.Trim(host, ".") == "" {
			return "", fmt.Errorf("%w: UNC host %q", ErrDevicePath, host)
		}
		share, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
		if share == "" {
			return "", fmt.Errorf("netload: file: UNC URL without a share: %q", u.String())
		}
		out = `\\` + host + strings.ReplaceAll(p, "/", `\`)
	} else {
		if p == "" {
			p = "/"
		}
		rest := strings.TrimLeft(p, "/")
		if len(rest) >= 2 && isDriveLetter(rest[:2]) && (len(rest) == 2 || rest[2] == '/') {
			drive := strings.ToUpper(rest[:1]) + ":"
			out = drive + `\` + strings.ReplaceAll(strings.TrimLeft(rest[2:], "/"), "/", `\`)
		} else {
			out = `\` + strings.ReplaceAll(rest, "/", `\`)
		}
	}
	if err := checkWindowsPath(out); err != nil {
		return "", err
	}
	return out, nil
}

// reservedDOSNames are device names Windows resolves in any directory
// and with any extension ("C:\x\nul.txt" is the NUL device).
var reservedDOSNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true, "CLOCK$": true,
}

func isReservedDOSName(comp string) bool {
	base, _, _ := strings.Cut(comp, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	if reservedDOSNames[base] {
		return true
	}
	if (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && len(base) > 3 {
		switch d := base[3:]; d {
		case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return true
		}
	}
	return false
}

// checkWindowsPath rejects paths that do not name a regular file system
// object: the \\.\ and \\?\ (and NT \??\) namespaces, reserved device
// names in any component, alternate data streams ("a.html:x", "::$DATA")
// and the wildcard/reserved characters.
func checkWindowsPath(p string) error {
	if len(p) >= 4 {
		pre := strings.ReplaceAll(p[:4], "/", `\`)
		if pre == `\\.\` || pre == `\\?\` || pre == `\??\` {
			return ErrDevicePath
		}
	}
	comps := strings.Split(p, `\`)
	start := 0
	switch {
	case strings.HasPrefix(p, `\\`): // \\host\share\...
		start = 3
		if len(comps) < 4 {
			return ErrDevicePath
		}
		host := comps[2]
		if strings.Trim(host, ".? ") == "" || isReservedDOSName(host) {
			return ErrDevicePath
		}
	case len(p) >= 2 && p[1] == ':':
		start = 1
	}
	for _, c := range comps[start:] {
		if c == "" || c == "." || c == ".." {
			continue
		}
		if strings.ContainsAny(c, `:*?"<>|`) {
			return ErrDevicePath
		}
		if isReservedDOSName(c) {
			return ErrDevicePath
		}
	}
	return nil
}

// FilePathToURL converts a local file path to a file: URL string, using
// the conventions of the running OS. Relative paths are made absolute
// against the working directory. Windows paths may use either separator
// and may be UNC (\\server\share\x) or long-path (\\?\C:\x) paths. It
// returns "" if the path cannot be expressed as a file: URL (for example
// a Windows device path such as \\.\PhysicalDrive0 or NUL).
func FilePathToURL(path string) string {
	if path == "" || strings.ContainsRune(path, 0) {
		return ""
	}
	if !filepath.IsAbs(path) && !(runtime.GOOS == "windows" && strings.HasPrefix(strings.ReplaceAll(path, "/", `\`), `\\`)) {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
	}
	return filePathToURLFor(path, runtime.GOOS)
}

// filePathToURLFor is FilePathToURL for an absolute path and an explicit
// GOOS ("" result: not representable).
func filePathToURLFor(p, goos string) string {
	if p == "" || strings.ContainsRune(p, 0) {
		return ""
	}
	if goos != "windows" {
		if !strings.HasPrefix(p, "/") {
			return ""
		}
		return "file://" + escapeFilePath(p)
	}
	p = strings.ReplaceAll(p, "/", `\`)
	switch {
	case hasPrefixFoldString(p, `\\?\UNC\`):
		p = `\\` + p[len(`\\?\UNC\`):]
	case strings.HasPrefix(p, `\\?\`) && len(p) >= 6 && isDriveLetter(p[4:6]):
		p = p[4:]
	}
	if checkWindowsPath(p) != nil {
		return ""
	}
	switch {
	case strings.HasPrefix(p, `\\`): // UNC
		host, rest, _ := strings.Cut(p[2:], `\`)
		if host == "" || rest == "" || strings.ContainsAny(host, ` %@[]#/?:`) {
			return ""
		}
		return "file://" + host + escapeFilePath("/"+strings.ReplaceAll(rest, `\`, "/"))
	case len(p) >= 2 && isDriveLetter(p[:2]) && p[1] == ':':
		rest := strings.TrimLeft(p[2:], `\`) // "C:x" (drive-relative) is taken as C:\x
		return "file:///" + strings.ToUpper(p[:1]) + ":/" + escapeFilePath(strings.ReplaceAll(rest, `\`, "/"))
	case strings.HasPrefix(p, `\`): // root of the current drive
		return "file://" + escapeFilePath(strings.ReplaceAll(p, `\`, "/"))
	}
	return ""
}

func hasPrefixFoldString(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// escapeFilePath percent-encodes a slash-separated path for a file: URL:
// everything except unreserved characters, sub-delims, ':', '@' and '/'
// (so '%', '#', '?', spaces, backslashes and non-ASCII are encoded).
func escapeFilePath(p string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		c := p[i]
		if isASCIIAlpha(c) || c >= '0' && c <= '9' || strings.IndexByte("-._~!$&'()*+,;=:@/", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// uncAllowed reports whether the local path p may be opened for a request
// made by initiator. Opening a UNC path (\\server\share\...) makes Windows
// connect to that server over SMB and offer the user's credentials, so a
// local page must not be able to trigger it (by a subresource or by
// navigating): UNC paths are only opened for requests without an
// initiator (typed URLs, command line) or from a document on the same
// server.
func uncAllowed(p string, initiator *url.URL, goos string) bool {
	if goos != "windows" || !strings.HasPrefix(p, `\\`) || initiator == nil {
		return true
	}
	if !strings.EqualFold(initiator.Scheme, "file") {
		return false
	}
	ip, err := filePathFor(initiator, goos)
	if err != nil || !strings.HasPrefix(ip, `\\`) {
		return false
	}
	server := func(s string) string { h, _, _ := strings.Cut(s[2:], `\`); return h }
	return strings.EqualFold(server(ip), server(p))
}
