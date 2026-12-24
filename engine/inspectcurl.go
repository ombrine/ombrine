package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"browser/internal/i18n"
	"browser/netload"
)

// "Copy as cURL", "Copy as cURL (Windows cmd)" and "Copy as fetch" for
// the network view of about:inspect, after Chrome DevTools
// (front_end/panels/network/NetworkLogView.ts: generateCurlCommand,
// generateFetchCall). The command is built from what the recorder kept
// of the request plus the headers the loader adds itself (Cookie from
// the jar at copy time, User-Agent, Referer, Accept-Encoding as
// --compressed). A body the recorder did not keep whole is left out
// with a "# body truncated" comment, never copied wrong.

// curlRequest is what the commands need of a request.
type curlRequest struct {
	Method string
	URL    string
	Header http.Header // request headers, Cookie included
	Body   []byte
	// BodySize is the size of the body that was sent; a Body shorter
	// than it was not kept whole.
	BodySize int64
	// Compressed adds --compressed (the loader asked for compressed
	// responses: Accept-Encoding).
	Compressed bool
	// Notes are comment lines put before the command (fixed texts, no
	// page data).
	Notes []string
}

// curlSkipHeaders are not copied as -H, as in Chrome: HTTP/2 pseudo
// headers, Host, Content-Length (curl computes them) and Accept-Encoding
// (--compressed).
var curlSkipHeaders = map[string]bool{"host": true, "content-length": true, "accept-encoding": true, "method": true,
	"path": true, "scheme": true, "version": true, "authority": true, "protocol": true}

// curlBodyKept reports whether r's body was kept whole.
func (r curlRequest) curlBodyKept() bool { return int64(len(r.Body)) >= r.BodySize }

// curlBinary reports bodies that are not text (Chrome copies those with
// --data-binary).
func curlBinary(b []byte) bool {
	return !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0
}

// curlHeaderLines returns h as sorted lower-case [name, value] pairs, the
// Cookie header joined apart. CR and LF, which no sent header can hold,
// become spaces, so no value can add a header line of its own.
func curlHeaderLines(h http.Header) (lines [][2]string, cookie string) {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	flat := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")
	for _, k := range keys {
		name := strings.TrimPrefix(strings.ToLower(flat.Replace(k)), ":")
		if name == "" || curlSkipHeaders[name] {
			continue
		}
		for _, v := range h[k] {
			v = flat.Replace(v)
			if name == "cookie" {
				if v = strings.TrimSpace(v); v != "" {
					if cookie != "" {
						cookie += "; "
					}
					cookie += v
				}
				continue
			}
			lines = append(lines, [2]string{name, v})
		}
	}
	return lines, cookie
}

// curlBodyNote is the comment line of a body that is not copied.
func curlBodyNote(r curlRequest) string {
	return "body truncated: the console kept " + strconv.Itoa(len(r.Body)) + " of " +
		strconv.FormatInt(r.BodySize, 10) + " bytes, so the body is left out"
}

// curlCommand builds the curl command line of r: POSIX shell quoting, or
// Windows cmd quoting when windows is set.
func curlCommand(r curlRequest, windows bool) string {
	quote, cont, comment := quotePOSIX, " \\\n  ", "# "
	if windows {
		quote, cont, comment = quoteCmd, " ^\n  ", "REM "
	}
	notes := append([]string(nil), r.Notes...)
	method := strings.ToUpper(strings.TrimSpace(r.Method))
	if method == "" {
		method = "GET"
	}
	var data string
	switch {
	case r.BodySize > 0 && !r.curlBodyKept():
		notes = append(notes, curlBodyNote(r))
	case len(r.Body) > 0 && bytes.IndexByte(r.Body, 0) >= 0:
		notes = append(notes, "binary body left out: it holds NUL bytes, which no shell argument can")
	case len(r.Body) > 0 && windows && curlBinary(r.Body):
		notes = append(notes, "binary body left out: cmd cannot quote it (use Copy as cURL for a POSIX shell)")
	case len(r.Body) > 0 && curlBinary(r.Body):
		notes = append(notes, "binary body: copied with --data-binary, bytes escaped")
		data = "--data-binary " + quote(string(r.Body))
	case len(r.Body) > 0:
		data = "--data-raw " + quote(string(r.Body))
	}
	parts := []string{quote(r.URL)}
	if strings.ContainsAny(r.URL, "[]{}") {
		// curl globs [] and {} in URLs; Chrome escapes them with \, which
		// a \ before them in the URL turns back into a glob
		parts = append(parts, "--globoff")
	}
	// -X unless curl infers the method (GET; POST with data)
	inferred := "GET"
	if data != "" {
		inferred = "POST"
	}
	if method != inferred {
		parts = append(parts, "-X "+quote(method))
	}
	lines, cookie := curlHeaderLines(r.Header)
	for _, l := range lines {
		if strings.TrimSpace(l[1]) == "" {
			parts = append(parts, "-H "+quote(l[0]+";")) // curl: send the header empty
		} else {
			parts = append(parts, "-H "+quote(l[0]+": "+l[1]))
		}
	}
	if cookie != "" {
		parts = append(parts, "-b "+quote(cookie))
	}
	if data != "" {
		parts = append(parts, data)
	}
	if r.Compressed {
		parts = append(parts, "--compressed")
	}
	var b strings.Builder
	for _, n := range notes {
		b.WriteString(comment + n + "\n")
	}
	sep := " "
	if len(parts) >= 2 {
		sep = cont
	}
	b.WriteString("curl " + strings.Join(parts, sep))
	return b.String()
}

// posixSpecial reports characters quotePOSIX writes as escapes: C0 and
// C1 controls, DEL, bidi controls and the line/paragraph separators
// (nothing invisible or terminal-controlling reaches the user's shell).
func posixSpecial(r rune) bool {
	return r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || agentBidiControl(r) || r == 0x2028 || r == 0x2029
}

// quotePOSIX quotes s as one POSIX shell word, as Chrome's
// escapeStringPosix: '...' for plain strings; ANSI-C quoting ($'...',
// bash, zsh, ksh, POSIX.1-2024) when s holds a ', a control or bidi
// character or invalid UTF-8, with \\, \', \n, \r, \t and \xHH escapes
// (bytes, so the string is reproduced exactly: \xHH rather than Chrome's
// \uHHHH, which older shells lack). No value can end the word early.
func quotePOSIX(s string) string {
	plain := utf8.ValidString(s)
	if plain {
		for _, r := range s {
			if r == '\'' || posixSpecial(r) {
				plain = false
				break
			}
		}
	}
	if plain {
		return "'" + s + "'"
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteString("$'")
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			b.WriteString(hexByte(s[i]))
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\'':
			b.WriteString(`\'`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case posixSpecial(r):
			for j := 0; j < n; j++ {
				b.WriteString(hexByte(s[i+j]))
			}
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	b.WriteString("'")
	return b.String()
}

func hexByte(c byte) string {
	const hx = "0123456789abcdef"
	return `\x` + string([]byte{hx[c>>4], hx[c&15]})
}

// quoteCmd quotes s for cmd.exe and the C runtime's argument parser as
// Chrome's escapeStringWin: ^"...^" around; " written ^\^" (\" for the C
// runtime, caret-escaped for cmd) and \ doubled before a quote; every
// character outside a safe set caret-escaped, so &, |, <, >, ^, ! and %
// never act; % before a variable name character followed by ^ as well;
// a newline written ^ and two newlines. Unlike Chrome, control and bidi
// characters other than newline and tab, which cmd cannot escape, are
// dropped, invalid UTF-8 becomes U+FFFD, and a backslash is doubled only
// where the C runtime reads it as an escape (Chrome doubles every one).
func quoteCmd(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteString(`^"`)
	// controls go first, so what follows a backslash is known
	s = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && posixSpecial(r) {
			return -1
		}
		return r
	}, strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\r\n", "\n"))
	double, runEnd := false, 0
	for i, c := range s {
		switch {
		case c == '\\':
			// the C runtime reads backslashes as escapes only before a
			// quote (here a \" or the closing quote); others are literal
			if i >= runEnd {
				for runEnd = i; runEnd < len(s) && s[runEnd] == '\\'; runEnd++ {
				}
				double = runEnd == len(s) || s[runEnd] == '"'
			}
			b.WriteString(`^\`)
			if double {
				b.WriteString(`^\`)
			}
		case c == '"':
			b.WriteString(`^\^"`)
		case c == '%':
			b.WriteString("^%")
			if i+1 < len(s) && cmdVarChar(s[i+1]) {
				b.WriteString("^")
			}
		case c == '\n':
			b.WriteString("^\n\n")
		case c == ' ', c == '\t', c < 0x80 && cmdSafe(byte(c)):
			b.WriteRune(c)
		default:
			b.WriteString("^")
			b.WriteRune(c)
		}
	}
	b.WriteString(`^"`)
	return b.String()
}

func cmdVarChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// cmdSafe is Chrome's unescaped set: [a-zA-Z0-9\s_\-:=+~'\/.',?;()*`].
func cmdSafe(c byte) bool {
	return cmdVarChar(c) || strings.IndexByte("-:=+~'/.,?;()*`", c) >= 0
}

// fetchForbidden are the request headers a page's fetch() may not set
// (Fetch "forbidden request-header" names): Chrome leaves them out of
// "Copy as fetch" (credentials: "include" sends the cookies).
var fetchForbidden = map[string]bool{"accept-charset": true, "accept-encoding": true, "access-control-request-headers": true,
	"access-control-request-method": true, "connection": true, "content-length": true, "cookie": true, "cookie2": true,
	"date": true, "dnt": true, "expect": true, "host": true, "keep-alive": true, "origin": true, "referer": true, "te": true,
	"trailer": true, "transfer-encoding": true, "upgrade": true, "user-agent": true, "via": true, "set-cookie": true}

// jsString is s as a JavaScript string literal (JSON, which escapes
// U+2028/2029 and every control character; invalid UTF-8 becomes U+FFFD).
func jsString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(strings.ToValidUTF8(s, "\uFFFD")) != nil {
		return `""`
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// fetchCommand builds Chrome's "Copy as fetch" call for r.
func fetchCommand(r curlRequest) string {
	method := strings.ToUpper(strings.TrimSpace(r.Method))
	if method == "" {
		method = "GET"
	}
	var b strings.Builder
	for _, n := range r.Notes {
		b.WriteString("// " + n + "\n")
	}
	body := "null"
	switch {
	case r.BodySize > 0 && !r.curlBodyKept():
		b.WriteString("// " + curlBodyNote(r) + "\n")
	case len(r.Body) > 0 && curlBinary(r.Body):
		b.WriteString("// binary body left out\n")
	case len(r.Body) > 0:
		body = jsString(string(r.Body))
	}
	b.WriteString("fetch(" + jsString(r.URL) + ", {\n  \"headers\": {")
	lines, cookie := curlHeaderLines(r.Header)
	n := 0
	for _, l := range lines {
		if fetchForbidden[l[0]] || strings.HasPrefix(l[0], "sec-") || strings.HasPrefix(l[0], "proxy-") {
			continue
		}
		if n > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n    " + jsString(l[0]) + ": " + jsString(l[1]))
		n++
	}
	if n > 0 {
		b.WriteString("\n  ")
	}
	b.WriteString("},\n")
	if ref := r.Header.Get("Referer"); ref != "" {
		b.WriteString("  \"referrer\": " + jsString(ref) + ",\n")
	}
	creds := "omit"
	if cookie != "" {
		creds = "include"
	}
	b.WriteString("  \"body\": " + body + ",\n  \"method\": " + jsString(method) +
		",\n  \"mode\": \"cors\",\n  \"credentials\": " + jsString(creds) + "\n});")
	return b.String()
}

// inspectCopyKinds are the copy actions: op value → toast name.
var inspectCopyKinds = map[string]string{"curl": "cURL", "curlcmd": "cURL (Windows cmd)", "fetch": "fetch"}

// inspectCopyOK reports whether r can be copied as a command: http(s)
// requests only (never internal pages, data: or file:).
func inspectCopyOK(r InspectRequest) bool {
	u, err := url.Parse(r.URL)
	return err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https"))
}

// inspectCopy copies request n of the inspected tab as a command (v is
// "kind:n"). The inspected page is asked, on its loop, whether it is an
// internal page (never copied); the command then goes to the clipboard
// through the browser's own path (sysClipWrite), never page script.
func (p *Page) inspectCopy(st *inspectDoc, tgt InspectTarget, v string) string {
	kind, ns, _ := strings.Cut(v, ":")
	name, ok := inspectCopyKinds[kind]
	n, err := strconv.ParseInt(ns, 10, 64)
	if !ok || err != nil || n <= 0 || st == nil {
		return ""
	}
	if tgt == nil {
		return i18n.T("inspectcurl.tab_gone", "The inspected tab is gone.")
	}
	tp := tgt.Page()
	if tp == nil {
		return i18n.T("inspectcurl.no_page", "The inspected tab has no page.")
	}
	r, ok := tgt.Request(n)
	if !ok {
		return i18n.T("inspectcurl.gone", "That request is no longer in the log.")
	}
	if !inspectCopyOK(r) {
		return i18n.T("inspectcurl.http_only", "Only HTTP requests can be copied as a command.")
	}
	ds := p.cur
	go func() {
		internal := true
		ctx, cancel := context.WithTimeout(context.Background(), inspectSnapTimeout)
		answered := tp.Do(ctx, func(d *Doc) {
			internal = d.ds == nil || agentInternal(d.ds)
		})
		cancel()
		msg := ""
		var text string
		switch {
		case !answered:
			msg = i18n.T("inspectcurl.no_answer", "The page did not answer.")
		case internal:
			msg = i18n.T("inspectcurl.internal", "Requests of internal browser pages cannot be copied.")
		default:
			cr := inspectCurlRequest(tp.loader, r)
			switch kind {
			case "curl":
				text = curlCommand(cr, false)
			case "curlcmd":
				text = curlCommand(cr, true)
			default:
				text = fetchCommand(cr)
			}
			msg = i18n.T("inspectcurl.copied", "Copied as {name}.", "name", name)
			if cr.Header.Get("Cookie") != "" || cr.Header.Get("Authorization") != "" {
				msg = i18n.T("inspectcurl.copied_creds", "Copied as {name}. It includes your cookies and credentials: share it with care.", "name", name)
			}
		}
		ds.post("internal-page", func() {
			if !ds.channelOK() || ds.ipage.insp != st {
				return
			}
			if text != "" {
				if err := ds.sysClipWrite(text); err != nil {
					msg = i18n.T("inspectcurl.no_clipboard", "Could not copy: the clipboard is not available.")
				}
			}
			ds.inspectToast(msg)
		})
	}()
	return ""
}

// inspectCurlRequest rebuilds the request as sent: the recorded request
// headers (the page's own, Authorization included), then what the loader
// adds (netload/http.go): User-Agent, Referer, Cookie (read from the jar
// now, with the request's cookie rules) and Accept-Encoding, which
// becomes --compressed.
func inspectCurlRequest(l *netload.Loader, r InspectRequest) curlRequest {
	cr := curlRequest{Method: r.Method, URL: r.URL, Header: r.ReqHeaders.Clone(), Compressed: true}
	if cr.Header == nil {
		cr.Header = http.Header{}
	}
	cr.Header.Del("X-Truncated") // the recorder's marker
	c := r.Curl
	if c == nil {
		// older than the recorder keeps such details
		cr.Notes = append(cr.Notes, "details not kept for this older request: cookies, Referer and any body left out")
	} else {
		cr.Body, cr.BodySize = c.Body, c.BodySize
		if c.URLClipped {
			if c.URL == "" {
				cr.Notes = append(cr.Notes, "URL truncated: the console kept only its start")
			} else {
				cr.URL = c.URL
			}
		}
		if c.HdrClipped {
			cr.Notes = append(cr.Notes, "headers truncated: the console kept only some of them")
		}
		if c.Referer != "" && cr.Header.Get("Referer") == "" {
			cr.Header.Set("Referer", c.Referer)
		}
	}
	if l != nil {
		if cr.Header.Get("User-Agent") == "" {
			ua := l.UserAgent
			if ua == "" {
				ua = netload.DefaultUserAgent
			}
			cr.Header.Set("User-Agent", ua)
		}
		if c != nil && !c.NoCookies && l.Jar != nil {
			if u, err := url.Parse(cr.URL); err == nil {
				if ch := inspectCookieHeader(l, u, r.Method, c); ch != "" {
					cr.Header.Set("Cookie", ch)
				}
			}
		}
	}
	return cr
}

// inspectCookieHeader is the Cookie header the loader would send now for
// a request to u, as netload/http.go builds it.
func inspectCookieHeader(l *netload.Loader, u *url.URL, method string, c *InspectCurl) string {
	if j, ok := l.Jar.(*netload.CookieJar); ok {
		cctx := netload.CookieContext{TopLevelNav: c.TopNav, Method: method}
		if c.CookieSite != "" {
			if s, err := url.Parse(c.CookieSite); err == nil {
				cctx.SiteForCookies = s
			}
		}
		return j.CookieHeader(u, cctx)
	}
	var parts []string
	for _, ck := range l.Jar.Cookies(u) {
		parts = append(parts, ck.Name+"="+ck.Value)
	}
	return strings.Join(parts, "; ")
}
