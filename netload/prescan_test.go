package netload

import (
	"strings"
	"testing"
	"unicode/utf8"

	"browser/internal/fuzzcheck"
)

// Cases from WPT html/syntax/charset and html/syntax/xmldecl.
func TestPrescanWPTCharset(t *testing.T) {
	pad := func(prefix string, to int) string {
		if n := to - len(prefix); n > 0 {
			return prefix + strings.Repeat("\n", n)
		}
		return prefix
	}
	const meta = `<meta charset="windows-1251">`
	for _, tc := range []struct {
		name, body, want string
	}{
		{"baseline", "<!DOCTYPE html>\n<head>\n" + meta, "windows-1251"},
		{"after 1kb in head", pad("<!DOCTYPE html>\n<head>\n", 1100) + meta + "\n</head>", "windows-1251"},
		{"after head in 1kb", pad("<!DOCTYPE html>\n<head>\n</head>", 1023) + meta, "windows-1251"},
		{"after head after 1kb", pad("<!DOCTYPE html>\n<head>\n</head>", 1024) + meta, ""},
		{"after bogus", "<head>\n<bogus>" + meta, "windows-1251"},
		{"after bogus after 1kb", pad("<head>", 1017) + "<bogus>" + meta, ""},
		{"in title", "<head><title>" + meta + "</title>", ""},
		{"in script", "<head><script>" + meta + "</script>", ""},
		{"in style", "<head><style>" + meta + "</style>", ""},
		{"in textarea", "<textarea>" + meta + "</textarea>", ""},
		{"in comment", "<head><!--" + meta + "-->", ""},
		{"in svg cdata", "<body><svg><![CDATA[" + meta + "]]></svg>", ""},
		{"in object", "<head><object>" + meta, "windows-1251"},
		{"in template", "<head><template>" + meta, "windows-1251"},
		{"in template after 1kb", pad("<head>", 1130) + "<template>" + meta, ""},
		{"ncr", `<head><meta charset="&#119;indows-1251">`, "windows-1251"},
		{"hex ncr", `<head><meta charset="&#x77;indows-1251">`, "windows-1251"},
		{"after script end", "<head><script>x</script >" + meta, "windows-1251"},
		{"plaintext", "<plaintext>" + meta, ""},
		{"http-equiv", `<meta http-equiv="content-type" content="text/html; charset=ISO-8859-5">`, "ISO-8859-5"},
		{"http-equiv attribute order", `<meta content="text/html; charset=ISO-8859-5" http-equiv="content-type">`, "ISO-8859-5"},
		{"http-equiv no quotes", `<meta http-equiv=content-type content=text/html;charset=ISO-8859-5>`, "ISO-8859-5"},
		// XML declaration (fallback after <meta>)
		{"xmldecl", `<?xml version="1.0" encoding="windows-1251"?>` + "\n<p>", "windows-1251"},
		{"xmldecl cp1251", `<?xml version="1.0" encoding="cp1251"?>`, "windows-1251"},
		{"xmldecl no version", `<?xmlencoding="windows-1251"<>`, "windows-1251"},
		{"xmldecl nul around equals", "<?xml version=\"1.0\" encoding\x00=\x00\"windows-1251\"?>", "windows-1251"},
		{"xmldecl gt before encoding", `<?xml>encoding="windows-1251"?>`, ""},
		{"xmldecl encodingencoding", `<?xml version="1.0" encodingencoding="windows-1251"?>`, ""},
		{"xmldecl ENCODING", `<?xml version="1.0" ENCODING="windows-1251"?>`, ""},
		{"xmldecl XML", `<?XML version="1.0" encoding="windows-1251"?>`, ""},
		{"xmldecl space before", ` <?xml version="1.0" encoding="windows-1251"?>`, ""},
		{"xmldecl space in label", `<?xml version="1.0" encoding=" windows-1251 "?>`, ""},
		{"xmldecl unmatched quotes", `<?xml version="1.0" encoding="windows-1251'?>`, ""},
		{"xmldecl no quotes", `<?xml version="1.0" encoding=windows-1251?>`, ""},
		{"xmldecl utf-16", `<?xml version="1.0" encoding="UTF-16"?>`, "UTF-8"},
		{"xmldecl and meta", `<?xml version="1.0" encoding="windows-1251"?>` + "\n" + `<meta charset="windows-1253">`, "windows-1253"},
		{"xmldecl kilobyte", pad(`<?xml version="1.0" encoding="windows-1251"`, 1100) + "?>", "windows-1251"},
		{"utf-16le pattern", "<\x00?\x00x\x00m\x00l\x00", "UTF-16LE"},
		{"utf-16be pattern", "\x00<\x00?\x00x\x00m\x00l", "UTF-16BE"},
		{"incomplete utf-16le and meta", "<\x00?\x00x>" + `<meta charset="windows-1253">`, "windows-1253"},
	} {
		if got := prescanEncoding([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestSniffParentEncoding(t *testing.T) {
	body := []byte("<p>caf\xe9</p>")
	if n, _ := SniffHTMLEncodingParent(body, "", "windows-1253"); n != "windows-1253" {
		t.Errorf("inherit: %s", n)
	}
	if n, _ := SniffHTMLEncodingParent(body, "", "UTF-16LE"); n != "windows-1252" {
		t.Errorf("utf-16 parent: %s", n)
	}
	if n, _ := SniffHTMLEncodingParent([]byte(`<meta charset=koi8-r>`), "", "windows-1253"); n != "KOI8-R" {
		t.Errorf("meta beats parent: %s", n)
	}
	if n, _ := SniffHTMLEncodingParent(body, "text/html; charset=iso-8859-2", "windows-1253"); n != "ISO-8859-2" {
		t.Errorf("http beats parent: %s", n)
	}
	s, n, _ := DecodeHTMLParent([]byte(`<?xml version="1.0" encoding="ISO-2022-KR"?><p>x`), "", "", false)
	if n != "replacement" || s != "\uFFFD" {
		t.Errorf("replacement: %q %q", n, s)
	}
}

// The scan is bounded and never panics on truncated markup.
func TestPrescanTruncated(t *testing.T) {
	src := `<!DOCTYPE html><head><!-- c --><title>t</title><script>s</script><meta http-equiv="content-type" content='text/html; charset=koi8-r'>`
	for i := 0; i <= len(src); i++ {
		prescanEncoding([]byte(src[:i]))
	}
	big := []byte("<head>" + strings.Repeat("<link x=y>", 300000))
	if got := PrescanMeta(big); got != "" {
		t.Errorf("big: %q", got)
	}
}

func FuzzPrescan(f *testing.F) {
	f.Add([]byte(`<head><title><meta charset=koi8-r></title><meta charset="&#119;indows-1251">`), "windows-1253")
	f.Add([]byte(`<?xml version="1.0" encoding\x00=\x00"windows-1251"?><!--><meta http-equiv=content-type content='charset=big5'>`), "")
	f.Add([]byte("<\x00?\x00x\x00<script></script ><textarea></textarea><plaintext>"), "utf-16le")
	f.Add([]byte(`<a b=&#x1F600;&#99999999;&amp c='d'/><bogus><!-- -- --!><meta charset=gbk>`), "x-user-defined")
	f.Fuzz(func(t *testing.T, body []byte, parent string) {
		fuzzcheck.Run(t, func() {
			prescanEncoding(body)
			if s, _, err := DecodeHTMLParent(body, "", parent, len(body)%2 == 0); err == nil && !utf8.ValidString(s) {
				t.Fatalf("invalid UTF-8 output")
			}
			if s, _ := DecodeHTMLForXHR(body, parent); !utf8.ValidString(s) {
				t.Fatalf("invalid UTF-8 XHR output")
			}
		}, body, parent)
	})
}
