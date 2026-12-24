package engine

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/dom"
)

// Tests of "Copy as cURL" (inspectcurl.go). The commands are read back
// with small models of the shells (POSIX words; cmd.exe carets and the
// C runtime's argument rules), so a value that could end its word, add
// an argument or run something fails here.

// posixWords splits a command as a POSIX shell would, for the subset
// quotePOSIX and curlCommand write: "# " comment lines first, then words
// of bare [A-Za-z0-9-] characters, '...' and $'...' (\\ \' \n \r \t \xHH),
// separated by blanks and backslash-newline. Anything else (an unquoted
// shell character, an unknown escape, a bare newline) is an error.
func posixWords(s string) (words, comments []string, err error) {
	for strings.HasPrefix(s, "# ") {
		line, rest, ok := strings.Cut(s, "\n")
		if !ok {
			return nil, nil, errors.New("comment without command")
		}
		comments = append(comments, line)
		s = rest
	}
	var cur strings.Builder
	in := false
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
			i++
		case c == '\\' && i+1 < len(s) && s[i+1] == '\n':
			i += 2
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, nil, errors.New("unterminated '")
			}
			cur.WriteString(s[i+1 : i+1+j])
			in = true
			i += j + 2
		case c == '$' && i+1 < len(s) && s[i+1] == '\'':
			i += 2
			for {
				if i >= len(s) {
					return nil, nil, errors.New("unterminated $'")
				}
				if s[i] == '\'' {
					i++
					break
				}
				if s[i] != '\\' {
					cur.WriteByte(s[i])
					i++
					continue
				}
				if i+1 >= len(s) {
					return nil, nil, errors.New("trailing \\")
				}
				switch s[i+1] {
				case '\\', '\'':
					cur.WriteByte(s[i+1])
				case 'n':
					cur.WriteByte('\n')
				case 'r':
					cur.WriteByte('\r')
				case 't':
					cur.WriteByte('\t')
				case 'x':
					if i+3 >= len(s) {
						return nil, nil, errors.New("short \\x")
					}
					var v byte
					for _, h := range []byte(s[i+2 : i+4]) {
						switch {
						case h >= '0' && h <= '9':
							v = v*16 + h - '0'
						case h >= 'a' && h <= 'f':
							v = v*16 + h - 'a' + 10
						default:
							return nil, nil, errors.New("bad \\x")
						}
					}
					cur.WriteByte(v)
					i += 2
				default:
					return nil, nil, errors.New("unknown escape \\" + string(s[i+1]))
				}
				i += 2
			}
			in = true
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-':
			cur.WriteByte(c)
			in = true
			i++
		default:
			return nil, nil, errors.New("shell character " + strconvQuote(string(c)) + " outside quotes")
		}
	}
	if in {
		words = append(words, cur.String())
	}
	return words, comments, nil
}

func strconvQuote(s string) string { return `"` + s + `"` }

// cmdWords splits a command as cmd.exe and then the C runtime would:
// "REM " lines first; carets (^X is X; ^ before a newline drops it and
// takes the next character as it is); an unescaped ", &, |, <, >, % or
// newline is an error (cmd would act on it); then argv by the C runtime
// rules (backslashes before a quote, quotes toggle, blanks split).
func cmdWords(s string) (words, comments []string, err error) {
	for strings.HasPrefix(s, "REM ") {
		line, rest, ok := strings.Cut(s, "\n")
		if !ok {
			return nil, nil, errors.New("comment without command")
		}
		comments = append(comments, line)
		s = rest
	}
	if regexp.MustCompile(`%[A-Za-z0-9_]`).MatchString(s) {
		return nil, nil, errors.New("% before a variable name")
	}
	var line strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '^':
			if i+1 >= len(s) {
				return nil, nil, errors.New("trailing ^")
			}
			if s[i+1] == '\n' {
				i++
				if i+1 < len(s) {
					i++
					line.WriteByte(s[i])
				}
				continue
			}
			i++
			line.WriteByte(s[i])
		case strings.IndexByte("\"&|<>%\n\r", c) >= 0:
			return nil, nil, errors.New("cmd character " + strconvQuote(string(c)) + " unescaped")
		default:
			line.WriteByte(c)
		}
	}
	a := line.String()
	var cur strings.Builder
	in, quoted := false, false
	for i := 0; i < len(a); {
		c := a[i]
		switch {
		case (c == ' ' || c == '\t') && !quoted:
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
			i++
		case c == '\\':
			n := 0
			for i < len(a) && a[i] == '\\' {
				n++
				i++
			}
			if i < len(a) && a[i] == '"' {
				cur.WriteString(strings.Repeat(`\`, n/2))
				if n%2 == 1 {
					cur.WriteByte('"')
					i++
				}
			} else {
				cur.WriteString(strings.Repeat(`\`, n))
			}
			in = true
		case c == '"':
			if quoted && i+1 < len(a) && a[i+1] == '"' {
				cur.WriteByte('"')
				i += 2
			} else {
				quoted = !quoted
				i++
			}
			in = true
		default:
			cur.WriteByte(c)
			in = true
			i++
		}
	}
	if quoted {
		return nil, nil, errors.New("unterminated quote")
	}
	if in {
		words = append(words, cur.String())
	}
	return words, comments, nil
}

// cmdExpect is what quoteCmd promises to deliver of s.
func cmdExpect(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && posixSpecial(r) {
			return -1
		}
		return r
	}, strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\r\n", "\n"))
}

// checkQuoted checks one quoted word both ways.
func checkQuoted(t *testing.T, s string) {
	t.Helper()
	q := quotePOSIX(s)
	w, _, err := posixWords(q)
	if err != nil || len(w) != 1 || w[0] != s {
		t.Fatalf("quotePOSIX(%q) = %q: words %q, %v", s, q, w, err)
	}
	for i := 0; i < len(q); i++ {
		if q[i] < 0x20 || q[i] == 0x7f {
			t.Fatalf("quotePOSIX(%q) = %q holds a control byte", s, q)
		}
	}
	for _, r := range q {
		if posixSpecial(r) {
			t.Fatalf("quotePOSIX(%q) = %q holds %U", s, q, r)
		}
	}
	c := quoteCmd(s)
	w, _, err = cmdWords("curl " + c)
	if want := cmdExpect(s); err != nil || len(w) != 2 || w[1] != want {
		t.Fatalf("quoteCmd(%q) = %q: words %q, %v (want %q)", s, c, w, err, want)
	}
	for _, r := range c {
		if r != '\n' && r != '\t' && posixSpecial(r) {
			t.Fatalf("quoteCmd(%q) = %q holds %U", s, c, r)
		}
	}
}

func TestCurlQuoting(t *testing.T) {
	for _, tc := range []struct{ in, posix, cmd string }{
		{"plain", `'plain'`, `^"plain^"`},
		{"", `''`, `^"^"`},
		{"it's", `$'it\'s'`, `^"it's^"`},
		{"a\nb", `$'a\nb'`, "^\"a^\n\nb^\""},
		{`say "hi" & calc`, `'say "hi" & calc'`, `^"say ^\^"hi^\^" ^& calc^"`},
		{"%PATH% 100%", `'%PATH% 100%'`, `^"^%^PATH^% 100^%^"`},
		{`C:\dir\`, `'C:\dir\'`, `^"C:^\dir^\^\^"`},
		{`a\"b`, `'a\"b'`, `^"a^\^\^\^"b^"`},
		{"héllo ✓", `'héllo ✓'`, "^\"h^é" + "llo ^✓^\""},
		{"x\u202eevil", `$'x\xe2\x80\xaeevil'`, `^"xevil^"`},
		{"bad\xffbyte", `$'bad\xffbyte'`, "^\"bad^\uFFFDbyte^\""},
		{"$(rm -rf ~) `id` !!", `'$(rm -rf ~) ` + "`id`" + ` !!'`, "^\"^$(rm -rf ~) `id` ^!^!^\""},
	} {
		if got := quotePOSIX(tc.in); got != tc.posix {
			t.Errorf("quotePOSIX(%q) = %q, want %q", tc.in, got, tc.posix)
		}
		if got := quoteCmd(tc.in); got != tc.cmd {
			t.Errorf("quoteCmd(%q) = %q, want %q", tc.in, got, tc.cmd)
		}
		checkQuoted(t, tc.in)
	}
	for _, s := range []string{"'", "''", "\\", "\\\\\"", "\x00\x01\x1b[31m", "\r\n\r", "\"", "a\\\\", "^", "^^\"^", "%%", "%_x%", "\u2028\u2029"} {
		checkQuoted(t, s)
	}
}

func TestCurlCommand(t *testing.T) {
	r := curlRequest{Method: "PUT", URL: "https://site.test/api?q=it's&x=[1]", Compressed: true,
		Header: http.Header{
			"Content-Type":   {"application/json"},
			"Authorization":  {"Bearer t0k"},
			"Cookie":         {"sid=abc", "theme=dark"},
			"Content-Length": {"12"},
			"X-Inject":       {"v\r\nEvil: 1"},
			"X-Unicode":      {"café ✓"},
			"X-Empty":        {""},
		},
		Body: []byte("{\"a\":\"it's\"}\n"), BodySize: 13}
	cmd := curlCommand(r, false)
	w, comments, err := posixWords(cmd)
	if err != nil {
		t.Fatalf("%v:\n%s", err, cmd)
	}
	want := []string{"curl", "https://site.test/api?q=it's&x=[1]", "--globoff", "-X", "PUT",
		"-H", "authorization: Bearer t0k", "-H", "content-type: application/json", "-H", "x-empty;",
		"-H", "x-inject: v Evil: 1", "-H", "x-unicode: café ✓", "-b", "sid=abc; theme=dark",
		"--data-raw", "{\"a\":\"it's\"}\n", "--compressed"}
	if strings.Join(w, "\x00") != strings.Join(want, "\x00") || len(comments) != 0 {
		t.Errorf("words\n%q\nwant\n%q\n%s", w, want, cmd)
	}
	if !strings.Contains(cmd, " \\\n  -H ") {
		t.Errorf("not one option per line:\n%s", cmd)
	}
	cw, _, err := cmdWords(curlCommand(r, true))
	if err != nil {
		t.Fatalf("cmd: %v:\n%s", err, curlCommand(r, true))
	}
	if strings.Join(cw, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("cmd words\n%q\nwant\n%q\n%s", cw, want, curlCommand(r, true))
	}

	// GET: no -X; POST with a body: none either
	if c := curlCommand(curlRequest{Method: "GET", URL: "https://a.test/"}, false); c != "curl 'https://a.test/'" {
		t.Errorf("GET: %s", c)
	}
	if c := curlCommand(curlRequest{Method: "POST", URL: "https://a.test/", Body: []byte("a=1"), BodySize: 3}, false); strings.Contains(c, "-X") || !strings.Contains(c, "--data-raw 'a=1'") {
		t.Errorf("POST: %s", c)
	}
	// a body not kept whole is left out, with a comment
	c := curlCommand(curlRequest{Method: "POST", URL: "https://a.test/", Body: []byte("abc"), BodySize: 1 << 20}, false)
	if !strings.HasPrefix(c, "# body truncated") || strings.Contains(c, "--data") || !strings.Contains(c, "-X 'POST'") {
		t.Errorf("truncated body: %s", c)
	}
	if c := curlCommand(curlRequest{Method: "POST", URL: "https://a.test/", BodySize: 5}, true); !strings.HasPrefix(c, "REM body truncated") {
		t.Errorf("truncated body (cmd): %s", c)
	}
	// binary: --data-binary with the exact bytes; NUL: left out
	bin := []byte("\x89PNG\xff\xfe\r\n")
	c = curlCommand(curlRequest{Method: "POST", URL: "https://a.test/", Body: bin, BodySize: int64(len(bin))}, false)
	if w, cm, err := posixWords(c); err != nil || len(cm) != 1 || !strings.Contains(cm[0], "binary") || w[len(w)-1] != string(bin) || w[len(w)-2] != "--data-binary" {
		t.Errorf("binary body: %q %q %v\n%s", w, cm, err, c)
	}
	c = curlCommand(curlRequest{Method: "POST", URL: "https://a.test/", Body: []byte("a\x00b"), BodySize: 3}, false)
	if !strings.HasPrefix(c, "# binary body left out") || strings.Contains(c, "--data") {
		t.Errorf("NUL body: %s", c)
	}
	if c := curlCommand(curlRequest{Method: "POST", URL: "https://a.test/", Body: bin, BodySize: int64(len(bin))}, true); !strings.HasPrefix(c, "REM binary body left out") {
		t.Errorf("binary body (cmd): %s", c)
	}
}

func TestFetchCommand(t *testing.T) {
	r := curlRequest{Method: "POST", URL: "https://site.test/api", Header: http.Header{
		"Content-Type": {"text/plain"}, "Cookie": {"sid=1"}, "User-Agent": {"UA"}, "Referer": {"https://site.test/"},
		"Sec-Fetch-Mode": {"cors"}, "X-Q": {"</script>\u2028\"'"}}, Body: []byte("hi\n"), BodySize: 3}
	got := fetchCommand(r)
	want := "fetch(\"https://site.test/api\", {\n  \"headers\": {\n    \"content-type\": \"text/plain\",\n    \"x-q\": \"</script>\\u2028\\\"'\"\n  },\n" +
		"  \"referrer\": \"https://site.test/\",\n  \"body\": \"hi\\n\",\n  \"method\": \"POST\",\n  \"mode\": \"cors\",\n  \"credentials\": \"include\"\n});"
	if got != want {
		t.Errorf("fetch:\n%s\nwant\n%s", got, want)
	}
	if got := fetchCommand(curlRequest{URL: "https://a.test/", BodySize: 9}); !strings.HasPrefix(got, "// body truncated") || !strings.Contains(got, `"credentials": "omit"`) {
		t.Errorf("fetch, truncated: %s", got)
	}
}

func TestInspectCurlRequest(t *testing.T) {
	target := loadPage(t, `<title>Net</title>`)
	l := target.Page.loader
	u, _ := url.Parse("https://site.test/")
	l.Jar.SetCookies(u, []*http.Cookie{{Name: "sid", Value: "s3cret", Path: "/", Secure: true}})
	r := InspectRequest{ID: 1, Method: "GET", URL: "https://site.test/x", ReqHeaders: http.Header{"Authorization": {"Basic eA=="}, "X-Truncated": {"(more headers omitted)"}},
		Curl: &InspectCurl{CookieSite: "https://site.test/", Referer: "https://site.test/", HdrClipped: true}}
	cr := inspectCurlRequest(l, r)
	if cr.Header.Get("Cookie") != "sid=s3cret" || cr.Header.Get("User-Agent") == "" || cr.Header.Get("Referer") != "https://site.test/" ||
		cr.Header.Get("X-Truncated") != "" || len(cr.Notes) != 1 || !cr.Compressed {
		t.Errorf("request: %+v", cr)
	}
	r.Curl.NoCookies = true
	if cr := inspectCurlRequest(l, r); cr.Header.Get("Cookie") != "" {
		t.Errorf("credentials omit sent cookies: %v", cr.Header)
	}
	r.Curl = nil
	if cr := inspectCurlRequest(l, r); cr.Header.Get("Cookie") != "" || len(cr.Notes) != 1 {
		t.Errorf("older request: %+v", cr)
	}
}

func TestInspectCopyCurl(t *testing.T) {
	target := loadPage(t, `<title>Net</title>`)
	u, _ := url.Parse("https://site.test/")
	target.Page.loader.Jar.SetCookies(u, []*http.Cookie{{Name: "sid", Value: "s3cret", Path: "/"}})
	now := time.Now()
	f := &fakeInspect{page: target.Page, reqs: []InspectRequest{
		{ID: 1, Start: now, Done: true, Method: "POST", URL: "https://site.test/api", Dest: "fetch", Status: 200,
			ReqHeaders: http.Header{"Content-Type": {"application/json"}},
			Curl:       &InspectCurl{Body: []byte(`{"q":"it's"}`), BodySize: 12, CookieSite: "https://site.test/"}},
		{ID: 2, Start: now, Done: true, Method: "GET", URL: "file:///etc/passwd", Dest: "document"},
	}}
	tp := newInspectPage(t, fakeInspectHost{"t1": f}, "tab=t1&view=network")
	waitText(t, tp, "network view", "2 requests")
	// a row's button
	ipAct(tp, formWith("op", "req"), nil, "copy=curl:1")
	tp.waitFor("copied", func(d *Doc) bool { return strings.Contains(toastTextIn(d), "Copied as cURL") })
	if msg := docToast(tp); !strings.Contains(msg, "cookies and credentials") {
		t.Errorf("no credentials note: %q", msg)
	}
	pageClipboard.Lock()
	clip := pageClipboard.text
	pageClipboard.Unlock()
	w, _, err := posixWords(clip)
	if err != nil || len(w) < 2 || w[1] != "https://site.test/api" || !strings.Contains(clip, "-b 'sid=s3cret'") ||
		!strings.Contains(clip, `--data-raw $'{"q":"it\'s"}'`) {
		t.Errorf("clipboard: %v %q\n%s", err, w, clip)
	}
	if strings.Contains(tp.url(), "copy") || strings.Contains(tp.url(), "req=") {
		t.Errorf("copy changed the view: %s", tp.url())
	}
	// no button for file:, and the details offer the three copies
	n := 0
	tp.do(func(d *Doc) {
		d.Document().Walk(func(el *dom.Node) bool {
			if el.GetAttr("name") == "copy" && strings.HasSuffix(el.GetAttr("value"), ":2") {
				n++
			}
			return true
		})
	})
	if n != 0 {
		t.Errorf("file: request offers a copy")
	}
	ipAct(tp, formWith("op", "req"), nil, "req=1")
	waitText(t, tp, "details", "Copy as fetch")
	ipAct(tp, formWith("op", "copy"), nil, "copy=curlcmd:1")
	tp.waitFor("copied cmd", func(d *Doc) bool { return strings.Contains(toastTextIn(d), "Windows cmd") })
	pageClipboard.Lock()
	clip = pageClipboard.text
	pageClipboard.Unlock()
	if w, _, err := cmdWords(clip); err != nil || len(w) < 2 || w[1] != "https://site.test/api" {
		t.Errorf("cmd clipboard: %v %q\n%s", err, w, clip)
	}
	ipAct(tp, formWith("op", "copy"), nil, "copy=fetch:1")
	tp.waitFor("copied fetch", func(d *Doc) bool { return strings.Contains(toastTextIn(d), "Copied as fetch") })
	// a forged copy of the file: request is refused
	tp.do(func(d *Doc) {
		if msg := tp.Page.inspectCopy(d.ds.ipage.insp, f, "curl:2"); !strings.Contains(msg, "Only HTTP") {
			t.Errorf("file: copy: %q", msg)
		}
	})
}

func docToast(tp *testPage) (s string) {
	tp.do(func(d *Doc) { s = toastTextIn(d) })
	return s
}

func FuzzInspectCurlQuote(f *testing.F) {
	for _, s := range []string{"", "it's", "a\nb", `"&|<>^%PATH%!`, "\\\"", "C:\\x\\", "\x00\xff\u202e", "$(id)`id`", "é✓", "\r\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			return
		}
		checkQuoted(t, s)
		// the value as a header and as the body: it stays one argument
		r := curlRequest{Method: "POST", URL: "https://a.test/?" + url.QueryEscape(s),
			Header: http.Header{"X-V": {s}}, Body: []byte(s), BodySize: int64(len(s))}
		wantH := "x-v: " + strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s)
		if strings.TrimSpace(wantH[5:]) == "" {
			wantH = "x-v;"
		}
		cmd := curlCommand(r, false)
		w, _, err := posixWords(cmd)
		if err != nil {
			t.Fatalf("%v:\n%q", err, cmd)
		}
		hi := -1
		for i := range w {
			if w[i] == "-H" && i+1 < len(w) {
				hi = i + 1
			}
		}
		if w[0] != "curl" || hi < 0 || w[hi] != wantH {
			t.Fatalf("header %q: words %q", s, w)
		}
		text := s != "" && !curlBinary([]byte(s))
		if text && (w[len(w)-2] != "--data-raw" || w[len(w)-1] != s) {
			t.Fatalf("body %q: words %q", s, w)
		}
		if bin := s != "" && strings.IndexByte(s, 0) < 0 && !utf8.ValidString(s); bin && (w[len(w)-2] != "--data-binary" || w[len(w)-1] != s) {
			t.Fatalf("binary body %q: words %q", s, w)
		}
		cw, _, err := cmdWords(curlCommand(r, true))
		if err != nil {
			t.Fatalf("cmd %v:\n%q", err, curlCommand(r, true))
		}
		for i := range cw {
			if cw[i] == "-H" && i+1 < len(cw) && cw[i+1] != cmdExpect(wantH) {
				t.Fatalf("cmd header %q: words %q", s, cw)
			}
		}
		_ = fetchCommand(r)
	})
}
