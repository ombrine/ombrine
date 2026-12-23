package download

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestParseContentDisposition(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte("foo-ä.html"))
	tests := []struct {
		h          string
		attachment bool
		filename   string
	}{
		// RFC 6266 section 5 examples.
		{`Attachment; filename=example.html`, true, "example.html"},
		{`INLINE; FILENAME= "an example.html"`, false, "an example.html"},
		{`attachment; filename*= UTF-8''%e2%82%ac%20rates`, true, "€ rates"},
		{`attachment; filename="EURO rates"; filename*=utf-8''%e2%82%ac%20rates`, true, "€ rates"},

		// greenbytes.de/tech/tc2231, with Chromium's results.
		{`inline`, false, ""},
		{`"inline"`, false, ""},
		{`inline; filename="foo.html"`, false, "foo.html"},
		{`inline; filename="Not an attachment!"`, false, "Not an attachment!"},
		{`attachment`, true, ""},
		{`"attachment"`, false, ""},
		{`ATTACHMENT`, true, ""},
		{`attachment; filename="foo.html"`, true, "foo.html"},
		{`attachment; filename="f\oo.html"`, true, "foo.html"},
		{`attachment; filename="\"quoting\" tested.html"`, true, `"quoting" tested.html`},
		{`attachment; filename="Here's a semicolon;.html"`, true, "Here's a semicolon;.html"},
		{`attachment; foo="bar"; filename="foo.html"`, true, "foo.html"},
		{`attachment; foo="\"\\";filename="foo.html"`, true, "foo.html"},
		{`attachment; FILENAME="foo.html"`, true, "foo.html"},
		{`attachment; filename=foo.html`, true, "foo.html"},
		{`attachment; filename=foo,bar.html`, true, "foo,bar.html"},
		{`attachment; filename=foo.html ;`, true, "foo.html"},
		{`attachment; ;filename=foo`, true, "foo"},
		{`attachment; filename=foo bar.html`, true, "foo bar.html"},
		{`attachment; filename='foo.bar'`, true, "'foo.bar'"},
		{"attachment; filename=\"foo-\xe4.html\"", true, "foo-ä.html"},
		{"attachment; filename=\"foo-\xc3\xa4.html\"", true, "foo-ä.html"},
		{`attachment; filename="foo-%41.html"`, true, "foo-A.html"},
		{`attachment; filename="50%.html"`, true, "50%.html"},
		{`attachment; filename="foo-%\41.html"`, true, "foo-A.html"},
		{`attachment; name="foo-%41.html"`, true, ""},
		{"attachment; filename=\"\xe4-%41.html\"", true, "ä-%41.html"},
		{`attachment; filename="foo-%c3%a4-%e2%82%ac.html"`, true, "foo-ä-€.html"},
		{`attachment; filename ="foo.html"`, true, "foo.html"},
		{`attachment; filename="foo.html"; filename="bar.html"`, true, "foo.html"},
		{`attachment; filename=foo[1](2).html`, true, "foo[1](2).html"},
		{"attachment; filename=foo-\xe4.html", true, "foo-ä.html"},
		{"attachment; filename=foo-\xc3\xa4.html", true, "foo-ä.html"},
		{`filename=foo.html`, false, "foo.html"},
		{`x=y; filename=foo.html`, false, "foo.html"},
		{`"foo; filename=bar;baz"; filename=qux`, false, ""},
		{`filename=foo.html, filename=bar.html`, false, "foo.html, filename=bar.html"},
		{`; filename=foo.html`, false, "foo.html"},
		{`: inline; attachment; filename=foo.html`, false, ""},
		{`inline; attachment; filename=foo.html`, false, ""},
		{`attachment; inline; filename=foo.html`, true, ""},
		{`attachment; filename="foo.html".txt`, true, `foo.html".txt`},
		{`attachment; filename="bar`, true, "bar"},
		{`attachment; filename=foo"bar;baz"qux`, true, `foo"bar;baz"qux`},
		{`attachment; filename=foo.html, attachment; filename=bar.html`, true, "foo.html, attachment"},
		{`attachment; foo=foo filename=bar`, true, ""},
		{`attachment; filename=bar foo=foo`, true, "bar foo=foo"},
		{`attachment filename=bar`, false, ""},
		{`filename=foo.html; attachment`, false, "foo.html"},
		{`attachment; xfilename=foo.html`, true, ""},
		{`attachment; filename="/foo.html"`, true, "/foo.html"},
		{`attachment; filename="\\foo.html"`, true, `\foo.html`},
		{`attachment; creation-date="Wed, 12 Feb 1997 16:29:51 -0500"`, true, ""},
		{`foobar`, true, ""},
		{`attachment; example="filename=example.txt"`, true, ""},
		{`attachment; filename*=iso-8859-1''foo-%E4.html`, true, "foo-ä.html"},
		{`attachment; filename*=UTF-8''foo-%c3%a4-%e2%82%ac.html`, true, "foo-ä-€.html"},
		{`attachment; filename*=''foo-%c3%a4-%e2%82%ac.html`, true, ""},
		{`attachment; filename*=UTF-8''foo-a%cc%88.html`, true, "foo-ä.html"}, // NFC
		{`attachment; filename*=iso-8859-1''foo-%c3%a4.html`, true, "foo-Ã¤.html"},
		{`attachment; filename*=utf-8''foo-%E4.html`, true, ""},
		{`attachment; filename *=UTF-8''foo-%c3%a4.html`, true, ""},
		{`attachment; filename*= UTF-8''foo-%c3%a4.html`, true, "foo-ä.html"},
		{`attachment; filename* =UTF-8''foo-%c3%a4.html`, true, "foo-ä.html"},
		{`attachment; filename*="UTF-8''foo-%c3%a4.html"`, true, ""},
		{`attachment; filename*="foo%20bar.html"`, true, ""},
		{`attachment; filename*=UTF-8'foo-%c3%a4.html`, true, ""},
		{`attachment; filename*=UTF-8''A-%2541.html`, true, "A-%41.html"},
		{`attachment; filename*=UTF-8'en'%e2%82%ac.txt`, true, "€.txt"},
		{"attachment; filename*=UTF-8''\xc3\xa4.html", true, ""}, // must be ASCII
		{`attachment; filename*0="foo."; filename*1="html"`, true, ""},
		{`attachment; filename*0*=UTF-8''foo-%c3%a4; filename*1=".html"`, true, ""},
		{`attachment; filename*=UTF-8''foo-%c3%a4.html; filename="foo-ae.html"`, true, "foo-ä.html"},
		{`attachment; filename="foo-ae.html"; filename*=UTF-8''foo-%c3%a4.html`, true, "foo-ä.html"},
		{`attachment; filename*=utf-8''bad-%E4; filename*=utf-8''good.txt`, true, "good.txt"},
		{`attachment; filename*=windows-1252''%80.txt`, true, "€.txt"},
		{`attachment; filename*=no-such-charset''x.txt; filename=y.txt`, true, "y.txt"},

		// RFC 2047 encoded-words (Chromium accepts them).
		{`attachment; filename="=?ISO-8859-1?Q?foo-=E4.html?="`, true, "foo-ä.html"},
		{`attachment; filename="=?utf-8?Q?foo_bar.html?="`, true, "foo bar.html"},
		{`attachment; filename="=?UTF-8?B?` + b64 + `?="`, true, "foo-ä.html"},
		{`attachment; filename="=?UTF-8?B?` + b64 + `?= =?UTF-8?Q?x?="`, true, "foo-ä.htmlx"},
		{`attachment; filename="=?UTF-8?B?` + b64 + `?= tail"`, true, "foo-ä.htmltail"}, // Chromium drops the blank after an encoded-word
		{`attachment; filename="=?UTF-8?B?!!!?="`, true, ""},                            // bad base64
		{`attachment; filename="=?UTF-8?Q?a=ZZ?="`, true, ""},                           // bad Q
		{`attachment; filename="=?UTF-8?B?/w==?="`, true, ""},                           // invalid UTF-8
		{`attachment; filename="=?UTF-8?B?` + b64 + `?"`, true, ""},                     // no "?=" end
		{`attachment; filename="=?UTF-8?X?abc?="`, true, "=?UTF-8?X?abc?="},             // not B/Q: plain
		{`attachment; filename="a%ff.txt"`, true, ""},                                   // %-decoded invalid UTF-8

		// Whitespace inside the plain value.
		{"attachment; filename=\"a\tb.txt\"", true, "a b.txt"},
		{"attachment; filename=\"  a.txt\"", true, "a.txt"},

		// Empty values end parsing (Chromium).
		{`attachment; filename=; filename=foo`, true, ""},
		{`attachment; filename=""; filename=foo`, true, "foo"},
		{``, false, ""},
		{`   `, false, ""},
		{`;;;;`, false, ""},
		{`attachment;`, true, ""},
	}
	for _, tc := range tests {
		got := ParseContentDisposition(tc.h)
		if got.Attachment != tc.attachment || got.Filename != tc.filename {
			t.Errorf("ParseContentDisposition(%q) = {%v, %q}, want {%v, %q}",
				tc.h, got.Attachment, got.Filename, tc.attachment, tc.filename)
		}
	}
}

func TestParseContentDispositionHostile(t *testing.T) {
	start := time.Now()
	big := "attachment; filename=\"" + strings.Repeat("a", 1<<20) + "\""
	d := ParseContentDisposition(big)
	if !d.Attachment || len(d.Filename) > maxHeaderBytes {
		t.Errorf("1 MB header: attachment=%v len=%d", d.Attachment, len(d.Filename))
	}

	many := "attachment" + strings.Repeat("; x=y", 100000) + "; filename=late.txt"
	if d := ParseContentDisposition(many); d.Filename != "" {
		t.Errorf("filename beyond the 16 KiB cap was parsed: %q", d.Filename)
	}
	manyEmpty := "attachment" + strings.Repeat(`; filename=""`, 1000) + "; filename=ok.txt"
	if d := ParseContentDisposition(manyEmpty); d.Filename != "ok.txt" {
		t.Errorf("many empty filenames: got %q", d.Filename)
	}
	quotes := "attachment; filename=" + strings.Repeat(`"\`, 50000)
	ParseContentDisposition(quotes)
	words := "attachment; filename=\"" + strings.Repeat("=?utf-8?q?a?= ", 5000) + "\""
	ParseContentDisposition(words)
	qs := "attachment; filename=\"" + strings.Repeat("?", 1<<15) + "\""
	ParseContentDisposition(qs)
	nul := ParseContentDisposition("attachment; filename=\"a\x00b\"")
	if nul.Filename != "a\x00b" {
		t.Errorf("NUL: got %q (sanitizing is SanitizeFilename's job)", nul.Filename)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Errorf("hostile headers took %v", el)
	}
}
