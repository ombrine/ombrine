package netload

import (
	"strings"
	"testing"
)

func TestSniffHTMLEncoding(t *testing.T) {
	pad := strings.Repeat(" ", 1100)
	for _, tc := range []struct {
		name, body, ct, want string
		conf                 Confidence
	}{
		{"utf8 bom", "\xef\xbb\xbf<meta charset=latin1>", "text/html; charset=shift_jis", "UTF-8", Certain},
		{"utf16le bom", "\xff\xfe<\x00", "", "UTF-16LE", Certain},
		{"utf16be bom", "\xfe\xff\x00<", "", "UTF-16BE", Certain},
		{"content-type", "<meta charset=utf-8>", "text/html; charset=ISO-8859-2", "ISO-8859-2", Certain},
		{"content-type quoted", "", `text/html; charset="koi8-r"`, "KOI8-R", Certain},
		{"bad content-type label falls through", "<meta charset=euc-kr>", "text/html; charset=bogus", "EUC-KR", Tentative},
		{"meta charset", "<!doctype html><html><head><meta charset=\"shift_jis\">", "text/html", "Shift_JIS", Tentative},
		{"meta charset single quotes", "<meta charset='gb2312'>", "", "GBK", Tentative},
		{"meta charset unquoted slash", "<META CHARSET=windows-1251 />", "", "windows-1251", Tentative},
		{"meta http-equiv", `<meta http-equiv="Content-Type" content="text/html; charset=euc-jp">`, "", "EUC-JP", Tentative},
		{"meta content order", `<meta content="text/html; charset=iso-8859-7" http-equiv="content-type">`, "", "ISO-8859-7", Tentative},
		{"meta content without pragma", `<meta content="text/html; charset=iso-8859-7">`, "", "windows-1252", Tentative},
		{"meta content charset quoted", `<meta http-equiv=content-type content="text/html;charset='big5'">`, "", "Big5", Tentative},
		{"comment skipped", "<!-- <meta charset=koi8-r> --><meta charset=iso-8859-5>", "", "ISO-8859-5", Tentative},
		{"comment edge", "<!--><meta charset=iso-8859-5>", "", "ISO-8859-5", Tentative},
		{"attribute in other tag", `<div title="<meta charset=koi8-r>"><meta charset=iso-8859-4>`, "", "ISO-8859-4", Tentative},
		{"utf-16 meta becomes utf-8", "<meta charset=utf-16le>", "", "UTF-8", Tentative},
		{"x-user-defined", "<meta charset=x-user-defined>", "", "windows-1252", Tentative},
		{"duplicate attr ignored", "<meta charset=koi8-r charset=big5>", "", "KOI8-R", Tentative},
		{"beyond 1024 bytes in head", pad + "<meta charset=koi8-r>", "", "KOI8-R", Tentative},
		{"beyond 1024 bytes after body", "<body>" + pad + "<meta charset=koi8-r>", "", "windows-1252", Tentative},
		{"processing instruction", "<?xml version='1.0'?><meta charset=koi8-u>", "", "KOI8-U", Tentative},
		{"end tag attrs", "</p foo='<meta charset=koi8-r>'><meta charset=ibm866>", "", "IBM866", Tentative},
		{"utf8 autodetect", "<p>héllo</p>", "", "UTF-8", Tentative},
		{"fallback", "<p>h\xe9llo</p>", "", "windows-1252", Tentative},
		{"latin1 label", "<meta charset=latin1>", "", "windows-1252", Tentative},
		{"unterminated", "<meta charset=\"koi8-r", "", "windows-1252", Tentative},
	} {
		got, conf := SniffHTMLEncoding([]byte(tc.body), tc.ct)
		if got != tc.want || conf != tc.conf {
			t.Errorf("%s: got %s/%d want %s/%d", tc.name, got, conf, tc.want, tc.conf)
		}
	}
}

func TestDecodeHTML(t *testing.T) {
	s, err := DecodeHTML([]byte("<meta charset=windows-1251><p>\xcf\xf0\xe8\xe2\xe5\xf2</p>"), "")
	if err != nil || !strings.Contains(s, "Привет") {
		t.Errorf("cp1251: %q %v", s, err)
	}
	s, _ = DecodeHTML([]byte("caf\xe9 \x80"), "text/html")
	if s != "café €" {
		t.Errorf("1252 fallback: %q", s)
	}
	s, _ = DecodeHTML([]byte("\xff\xfeh\x00i\x00"), "")
	if s != "hi" {
		t.Errorf("utf16le: %q", s)
	}
	s, _ = DecodeHTML([]byte("\xfe\xff\x00h\x00i\x00"), "") // odd trailing byte
	if s != "hi\uFFFD" {
		t.Errorf("utf16be odd: %q", s)
	}
	s, _ = DecodeHTML([]byte("\xef\xbb\xbfok"), "")
	if s != "ok" {
		t.Errorf("bom strip: %q", s)
	}
	_, name, _ := DecodeHTMLWithName([]byte("x"), "text/html;charset=utf8")
	if name != "UTF-8" {
		t.Errorf("name %q", name)
	}
	s, _ = DecodeHTML([]byte("abc"), "text/html; charset=iso-2022-kr") // replacement encoding
	if s != "\uFFFD" {
		t.Errorf("replacement: %q", s)
	}
}

func TestDecodeText(t *testing.T) {
	for _, tc := range []struct {
		in, label, want string
		err             bool
	}{
		{"caf\xe9", "latin1", "café", false},
		{"caf\xe9", "ISO-8859-1", "café", false},
		{"caf\xc3\xa9", "", "café", false},
		{"\x82\xa0", "sjis", "あ", false},
		{"\xa4\xa2", "euc-jp", "あ", false},
		{"\xef\xbb\xbfx", "latin1", "x", false}, // BOM wins
		{"x", "no-such-label", "", true},
		{"a\xffb", "utf-8", "a\uFFFDb", false},
		{"\x80", "  WINDOWS-1252 ", "€", false},
	} {
		got, err := DecodeText([]byte(tc.in), tc.label)
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("DecodeText(%q,%q)=%q,%v", tc.in, tc.label, got, err)
		}
	}
}

func TestDecodeUTF8MaximalSubpart(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"\xe2\x82", "\uFFFD"},
		{"\xe2\x82x", "\uFFFDx"},
		{"\xf0\x9f\x98", "\uFFFD"},
		{"\xc0\xaf", "\uFFFD\uFFFD"},
		{"\xed\xa0\x80", "\uFFFD\uFFFD\uFFFD"}, // surrogate
		{"\xf4\x90\x80\x80", "\uFFFD\uFFFD\uFFFD\uFFFD"},
		{"a\x80b", "a\uFFFDb"},
		{"ok☺", "ok☺"},
	} {
		if got := DecodeUTF8([]byte(tc.in)); got != tc.want {
			t.Errorf("DecodeUTF8(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
}

func TestCSSEncoding(t *testing.T) {
	for _, tc := range []struct{ body, proto, env, want string }{
		{"\xef\xbb\xbf@charset \"koi8-r\";", "", "", "UTF-8"},
		{"@charset \"koi8-r\"; a{}", "", "", "KOI8-R"},
		{"@charset \"koi8-r\"; a{}", "iso-8859-5", "", "ISO-8859-5"},
		{"@charset \"utf-16le\";", "", "", "UTF-8"},
		{"@charset 'koi8-r';", "", "", "UTF-8"},   // must be double quotes
		{"@CHARSET \"koi8-r\";", "", "", "UTF-8"}, // exact bytes
		{"a{}", "", "shift_jis", "Shift_JIS"},
		{"a{}", "bogus", "", "UTF-8"},
		{"@charset \"bogus\";", "", "big5", "Big5"},
	} {
		if got := CSSEncoding([]byte(tc.body), tc.proto, tc.env); got != tc.want {
			t.Errorf("CSSEncoding(%q,%q,%q)=%q want %q", tc.body, tc.proto, tc.env, got, tc.want)
		}
	}
	s, err := DecodeCSS([]byte("@charset \"windows-1252\"; a::after{content:\"\x80\"}"), "", "")
	if err != nil || !strings.Contains(s, "€") {
		t.Errorf("DecodeCSS: %q %v", s, err)
	}
}

func TestLookupEncoding(t *testing.T) {
	for label, want := range map[string]string{
		"utf8": "UTF-8", "unicode-1-1-utf-8": "UTF-8", "ascii": "windows-1252", "us-ascii": "windows-1252",
		"cp1252": "windows-1252", "x-sjis": "Shift_JIS", "gb2312": "GBK", "korean": "EUC-KR",
		"iso8859-15": "ISO-8859-15", "utf-16": "UTF-16LE", "koi": "KOI8-R",
	} {
		if _, n, ok := LookupEncoding(label); !ok || n != want {
			t.Errorf("LookupEncoding(%q)=%q,%v want %q", label, n, ok, want)
		}
	}
	for _, bad := range []string{"", "   ", "utf-7", strings.Repeat("a", 100), "\x00"} {
		if _, _, ok := LookupEncoding(bad); ok {
			t.Errorf("LookupEncoding(%q) succeeded", bad)
		}
	}
}
