package download

import (
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzContentDisposition(f *testing.F) {
	for _, s := range []string{
		`attachment; filename="foo.html"`,
		`attachment; filename*=UTF-8''foo-%c3%a4.html`,
		`inline; filename="=?UTF-8?B?Zm9v?="`,
		`attachment; filename="=?ISO-8859-1?Q?foo-=E4.html?="`,
		`"foo; filename=bar;baz"; filename=qux`,
		`attachment; filename=foo"bar;baz"qux`,
		"attachment; filename=\"\xe4\xff\"",
		`filename*=iso-8859-1'en'%A3%20rates`,
		`attachment; filename="../../etc/passwd"`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, h string) {
		d := ParseContentDisposition(h)
		if len(d.Filename) > 4*maxHeaderBytes {
			t.Fatalf("filename of %d bytes from a %d-byte header", len(d.Filename), len(h))
		}
		name := SuggestFilename(NameInput{Disposition: h, URL: &url.URL{Scheme: "https", Host: "e.com", Path: "/x"}, MIME: "text/plain"})
		checkName(t, name)
		if name == "" {
			t.Fatal("empty suggestion")
		}
	})
}

func FuzzSanitizeFilename(f *testing.F) {
	for _, s := range []string{
		"report.pdf", "../../etc/passwd", `..\x`, "CON.txt", "evil\u202etxt.exe",
		".bashrc", "a\x00b", "\xff\xfe", "x.lnk", "~a~", "e\u0301", strings.Repeat("é", 120) + ".tar.gz",
		"a" + strings.Repeat("\u0301", 40), "com¹", " . . ",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got := SanitizeFilename(in)
		checkName(t, got)
		if again := SanitizeFilename(got); again != got {
			t.Fatalf("not idempotent: %q -> %q -> %q", in, got, again)
		}
		u := UniqueName(got, func(n string) bool { return n == got })
		if len(u) > MaxNameBytes+30 || !utf8.ValidString(u) {
			t.Fatalf("UniqueName(%q) = %q", got, u)
		}
		_ = DangerOf(got)
		_ = IsExecutable(in)
	})
}

func checkName(t *testing.T, got string) {
	t.Helper()
	if !utf8.ValidString(got) {
		t.Fatalf("invalid UTF-8: %q", got)
	}
	if strings.ContainsAny(got, "/\\\x00") {
		t.Fatalf("separator or NUL: %q", got)
	}
	if strings.HasPrefix(got, ".") {
		t.Fatalf("leading dot: %q", got)
	}
	if len(got) > MaxNameBytes {
		t.Fatalf("%d bytes > %d", len(got), MaxNameBytes)
	}
}
