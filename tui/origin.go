package tui

import (
	"net/url"
	"strings"

	"browser/engine"
	"browser/tui/vt"
)

// utf8Locale reports whether the terminal's locale is UTF-8 (see
// engine.TerminalUTF8). Elsewhere the screen writes ASCII only.
func utf8Locale(getenv func(string) string) bool { return engine.TerminalUTF8(getenv) }

// originText is the browser-owned display form of the page's location
// for the title row, as Chromium's omnibox shows it when it elides the
// URL: the host (with a non-default port) for https, "http://host" for
// other network schemes so that an insecure page is marked, the inner
// origin of blob: URLs, "about:x", "data:" and "file://path" otherwise.
// It never contains page-chosen text other than the URL itself; anything
// that is not printable ASCII is percent-escaped (hosts are punycode
// already), so no Unicode lookalike or bidi control can appear.
func originText(raw string) string { return originTextDepth(raw, 0) }

// maxOriginNest bounds blob:/view-source: nesting (page-chosen URLs).
const maxOriginNest = 4

func originTextDepth(raw string, depth int) string {
	if raw == "" {
		return ""
	}
	if depth > maxOriginNest {
		return "..."
	}
	u, err := url.Parse(raw)
	if err != nil {
		return asciiOnly(raw, 200)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
		return asciiOnly(u.Host, 300)
	case "http", "ws", "wss", "ftp":
		return asciiOnly(scheme+"://"+u.Host, 300)
	case "blob":
		if inner := originTextDepth(u.Opaque, depth+1); inner != "" {
			return "blob:" + inner
		}
		return "blob:"
	case "view-source":
		return "view-source:" + originTextDepth(u.Opaque, depth+1)
	case "file":
		return asciiOnly("file://"+u.Host+u.EscapedPath(), 300)
	case "about":
		return asciiOnly("about:"+u.Opaque, 60)
	case "":
		return asciiOnly(raw, 60)
	}
	return asciiOnly(scheme+":", 40)
}

// asciiOnly percent-escapes everything that is not printable ASCII and
// caps the result at about n bytes.
func asciiOnly(s string, n int) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < n; i++ {
		c := s[i]
		if c >= 0x21 && c < 0x7f {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// elideLeft fits s into w cells by cutting it on the left ("…" first),
// so the end of a host (its registrable domain) always shows.
func elideLeft(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if textWidth(s) <= w {
		return s
	}
	r := []rune(s)
	n, i := 0, len(r)
	for i > 0 {
		rw := max(1, vt.RuneWidth(r[i-1]))
		if n+rw > w-1 {
			break
		}
		n += rw
		i--
	}
	return "…" + string(r[i:])
}
