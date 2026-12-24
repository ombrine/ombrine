package agent

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Untrusted content: everything a page controls (text, names, titles,
// URLs, console output, network data, evaluation results, dialog
// messages) reaches the agent inside a tagged block:
//
//	<untrusted-page-content id="3f9a1c0b" origin="https://example.com">
//	...
//	</untrusted-page-content id="3f9a1c0b">
//
// The id is random per block, so a page cannot forge the closing tag,
// and the tag name itself is defanged inside the payload. Tool output
// outside these blocks is written by the browser.

const untrustedTag = "untrusted-page-content"

// wrapUntrusted returns payload in an untrusted block. origin is shown
// for context (it is itself page-influenced, so it is sanitized).
func wrapUntrusted(origin, payload string) string {
	id := randomID(4)
	var b strings.Builder
	b.Grow(len(payload) + 128)
	b.WriteString("<" + untrustedTag + ` id="` + id + `"`)
	if origin != "" {
		b.WriteString(` origin="` + attrSafe(origin) + `"`)
	}
	b.WriteString(">\n")
	b.WriteString(defang(payload))
	if !strings.HasSuffix(payload, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString("</" + untrustedTag + ` id="` + id + `">`)
	return b.String()
}

// defang neutralizes the tag name inside page text (any case) so the
// payload can neither close nor open an untrusted block, and strips
// characters that could reorder or hide text (bidi controls, C0/C1
// controls other than tab and newline, invalid UTF-8).
func defang(s string) string {
	s = sanitizeText(s)
	// ASCII-only case folding: strings.ToLower changes the byte length
	// of some runes (U+023A, U+212A, ...), so its offsets would not be
	// offsets into s; the tag is ASCII, and only ASCII letters spell it
	low := asciiLower(s)
	if !strings.Contains(low, untrustedTag) {
		return s
	}
	var b strings.Builder
	for {
		i := strings.Index(low, untrustedTag)
		if i < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i])
		b.WriteString(strings.ReplaceAll(s[i:i+len(untrustedTag)], "-", "_"))
		s, low = s[i+len(untrustedTag):], low[i+len(untrustedTag):]
	}
	return b.String()
}

// Page titles and URLs in results are cut (a page controls both: a
// megabyte title must not blow every result's size budget).
const (
	maxShownTitle = 500  // runes
	maxShownURL   = 4096 // bytes
)

func showTitle(s string) string { return oneLine(s, maxShownTitle) }
func showURL(s string) string   { return clipString(oneLine(s, maxShownURL), maxShownURL) }

// asciiLower lowers ASCII letters only (same length as s).
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// sanitizeText drops control and bidi formatting characters (keeping tab
// and newline) and replaces invalid UTF-8.
func sanitizeText(s string) string {
	clean := true
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && n == 1) || badRune(r) {
			clean = false
			break
		}
		i += n
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		switch {
		case r == utf8.RuneError && n == 1:
			b.WriteRune(utf8.RuneError)
		case badRune(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func badRune(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	if r < 0x20 || (r >= 0x7f && r < 0xa0) {
		return true
	}
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
		return true
	}
	return false
}

// oneLine makes s safe for a single line of tool output: sanitized,
// whitespace collapsed, cut at n runes.
func oneLine(s string, n int) string {
	s = sanitizeText(s)
	s = strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
	if utf8.RuneCountInString(s) > n {
		r := []rune(s)
		s = string(r[:n]) + "…"
	}
	return s
}

func attrSafe(s string) string {
	s = oneLine(s, 200)
	s = strings.NewReplacer(`"`, "%22", "<", "%3C", ">", "%3E").Replace(s)
	return defang(s)
}

func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b)
}
