package webapi_test

import (
	"strings"
	"testing"

	"browser/webapi"
)

// TestTextDecoderWHATWG covers the Encoding Standard details that WPT
// checks: the exact label table, single-byte fatal mode, legacy decoder
// error recovery and UTF-16 end-of-stream handling.
func TestTextDecoderWHATWG(t *testing.T) {
	e := newEnv(t, ``)
	hex := func(js string) string {
		return `Array.from(` + js + `).map(c => c.codePointAt(0).toString(16)).join(' ')`
	}
	check(t, e,
		cvErr(`new TextDecoder('\vutf-8')`), "RangeError",
		cvErr(`new TextDecoder('utf-8\u2028')`), "RangeError",
		cvErr(`new TextDecoder('replacement')`), "RangeError",
		cvErr(`new TextDecoder('csiso2022kr')`), "RangeError",
		`new TextDecoder(' \t\n\f\rLatin1 ').encoding`, "windows-1252",
		`new TextDecoder('sjis').encoding`, "shift_jis",
		`new TextDecoder('iso-8859-8-i').encoding`, "iso-8859-8-i",
		`new TextDecoder('x-gbk').encoding`, "gbk",
		hex(`new TextDecoder('iso-8859-2', {fatal: true}).decode(new Uint8Array([0x80, 0xa1]))`), "80 104",
		cvErr(`new TextDecoder('windows-874', {fatal: true}).decode(new Uint8Array([0xdb]))`), "TypeError",
		hex(`new TextDecoder('gb18030').decode(new Uint8Array([0x81, 0xff]))`), "fffd",
		hex(`new TextDecoder('gb18030').decode(new Uint8Array([0xfe, 0xfe, 0xa8, 0xbc]))`), "e4c5 1e3f",
		hex(`new TextDecoder('gbk').decode(new Uint8Array([0x80]))`), "20ac",
		hex(`new TextDecoder('euc-jp').decode(new Uint8Array([0xb0, 0xff, 0xb0, 0x41]))`), "fffd fffd 41",
		hex(`new TextDecoder('iso-2022-jp').decode(new Uint8Array([0x0e, 0x1b, 0x28, 0x4a, 0x5c]))`), "fffd a5",
		hex(`new TextDecoder('shift_jis').decode(new Uint8Array([0x80]))`), "80",
		hex(`new TextDecoder('big5').decode(new Uint8Array([0x88, 0x62]))`), "ca 304",
		hex(`new TextDecoder('utf-16le').decode(new Uint8Array([0x00, 0xd8, 0x00]))`), "fffd",
		hex(`new TextDecoder('utf-16be').decode(new Uint8Array([0xfe, 0xff, 0x00, 0x41]))`), "41",
		hex(`new TextDecoder('utf-16le', {ignoreBOM: true}).decode(new Uint8Array([0xff, 0xfe, 0x41, 0x00]))`), "feff 41",
		cvErr(`new TextDecoder('utf-16le', {fatal: true}).decode(new Uint8Array([0x00, 0xdc]))`), "TypeError",
		// streaming keeps the decoder state across calls
		`var sd = new TextDecoder('gb18030'); sd.decode(new Uint8Array([0x81, 0x30]), {stream: true}) + sd.decode(new Uint8Array([0x81, 0x30]))`, "\u0080",
		// a buffer detached by the options getter decodes as empty
		`var db = new Uint8Array([65, 66]); new TextDecoder().decode(db, {get stream() { structuredClone(db.buffer, {transfer: [db.buffer]}); return false }})`, "",
		`var sd2 = new TextDecoder('utf-16le'); sd2.decode(new Uint8Array([0x3d, 0xd8]), {stream: true}) + sd2.decode(new Uint8Array([0x00, 0xde]))`, "\U0001f600",
	)
	e.Run(`var rr; new Blob(['abc']).text(); var fr = new FileReader(); fr.onload = () => { rr = fr.result }; fr.readAsText(new Blob(['abc']), 'csiso2022kr')`)
	e.RunTasks()
	check(t, e, `rr`, "\ufffd")
	noErrors(t, e)
}

// TestURLDocumentEncoding checks that URLs reflected from attributes and
// hyperlink parts encode their query with the document's encoding.
func TestURLDocumentEncoding(t *testing.T) {
	e := newEnv(t, `<a id=a href="https://example.com/?&#xdf;&#x100;"></a><img id=i src="x?&#xe9;">`)
	e.Doc.CharacterSet = "windows-1252"
	check(t, e,
		`document.getElementById('a').search`, "?%DF%26%23256%3B",
		`document.getElementById('a').href`, "https://example.com/?%DF%26%23256%3B",
		`document.getElementById('i').src`, "http://example.test/x?%E9",
		`var a2 = document.createElement('a'); a2.href = 'ws://h/?\u00e9'; a2.search`, "?%C3%A9",
		`new URL('https://example.com/?\u00df').search`, "?%C3%9F",
	)
	e.Doc.CharacterSet = "Shift_JIS"
	check(t, e, `var a3 = document.createElement('a'); a3.href = 'https://example.com/?\u3042\u00a5'; a3.search`, `?%82%A0\`)
	e.Doc.CharacterSet = "UTF-16LE" // output encoding UTF-8
	check(t, e, `document.getElementById('a').search`, "?%C3%9F%C4%80")
	noErrors(t, e)
}

func TestFormEncodingWith(t *testing.T) {
	entries := []webapi.FormEntry{{Name: "q", Value: "\u3042 \u00e9,\u4e04"}, {Name: "\u00e9", Value: "a\nb"}}
	if got := webapi.EncodeFormURLEncodedWith(entries, "EUC-JP"); got != "q=%A4%A2+%26%23233%3B%2C%26%2319972%3B&%26%23233%3B=a%0D%0Ab" {
		t.Errorf("EUC-JP urlencoded = %q", got)
	}
	if got := webapi.EncodeFormURLEncodedWith(entries, "windows-1252"); got != "q=%26%2312354%3B+%E9%2C%26%2319972%3B&%E9=a%0D%0Ab" {
		t.Errorf("windows-1252 urlencoded = %q", got)
	}
	if got, want := webapi.EncodeFormURLEncodedWith(entries, "UTF-8"), webapi.EncodeFormURLEncoded(entries); got != want {
		t.Errorf("UTF-8 urlencoded = %q, want %q", got, want)
	}
	if got := string(webapi.EncodeTextPlainWith(entries, "windows-1252")); got != "q=&#12354; \xe9,&#19972;\r\n\xe9=a\r\nb\r\n" {
		t.Errorf("text/plain = %q", got)
	}
	body, ct := webapi.EncodeMultipartWith(entries, "Shift_JIS")
	if !strings.HasPrefix(ct, "multipart/form-data; boundary=") || !strings.Contains(string(body), "\r\n\r\n\x82\xa0 &#233;,&#19972;\r\n") || !strings.Contains(string(body), `name="&#233;"`) {
		t.Errorf("multipart = %q", body)
	}
}

// TestFormSubmitCharset checks "pick an encoding for the form" and the
// _charset_ control in a GET submission.
func TestFormSubmitCharset(t *testing.T) {
	e := newEnv(t, `<form id=f action="/s" accept-charset="bogus  ISO-8859-2 utf-8"><input name=v value="&#x104;&#x3042;"><input type=hidden name=_charset_></form>`+
		`<form id=g action="/t"><input name=v value="&#xe9;"></form>`)
	e.Doc.CharacterSet = "windows-1252"
	e.Run(`document.getElementById('f').submit(); document.getElementById('g').submit()`)
	e.RunTasks()
	var got []string
	for _, n := range e.Navigations {
		got = append(got, n.URL)
	}
	want := []string{"http://example.test/s?v=%A1%26%2312354%3B&_charset_=ISO-8859-2", "http://example.test/t?v=%E9"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("navigations = %q, want %q", got, want)
	}
}
