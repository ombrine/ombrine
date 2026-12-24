package pagesave

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMHTMLRoundTrip(t *testing.T) {
	html := "<!DOCTYPE html><p>caf\u00e9 = 3D long line " + strings.Repeat("x", 200) + "</p>\n"
	png := []byte("\x89PNG\r\n\x1a\n\x00\x01\x02-----MultipartBoundary--")
	a := &Archive{
		Subject:          "T\u00eftle \"quoted\"\r\nInjected: header",
		Date:             time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC),
		SnapshotLocation: "https://example.com/a/page.html",
		Parts: []*Part{
			{ContentType: "text/html", Charset: "utf-8", Location: "https://example.com/a/page.html", Data: []byte(html)},
			{ContentType: "image/png", Location: "https://example.com/i.png", Data: png},
			{ContentType: "text/css", Location: "cid:css-1@ombrine", ContentID: "css-1@ombrine", Data: []byte("p{color:red}")},
		},
	}
	var buf bytes.Buffer
	if err := WriteMHTML(&buf, a); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "\r\nInjected:") {
		t.Fatal("header injection through the subject")
	}
	b, err := ParseMHTML(buf.Bytes(), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Parts) != 3 {
		t.Fatalf("parts = %d", len(b.Parts))
	}
	if string(b.Parts[0].Data) != html || b.Parts[0].Charset != "utf-8" {
		t.Errorf("html part = %q", b.Parts[0].Data)
	}
	if !bytes.Equal(b.Parts[1].Data, png) {
		t.Errorf("png part = %q", b.Parts[1].Data)
	}
	if b.Main() != b.Parts[0] {
		t.Error("main part")
	}
	if p := b.Lookup("https://EXAMPLE.com/i.png#frag"); p != b.Parts[1] {
		t.Error("lookup by location")
	}
	if p := b.Lookup("cid:css-1@ombrine"); p != b.Parts[2] {
		t.Error("lookup by content id")
	}
	if b.Lookup("https://example.com/missing.png") != nil {
		t.Error("lookup of a missing part")
	}
	if !strings.HasPrefix(b.Subject, "T\u00eftle") || !b.Date.Equal(a.Date) || b.SnapshotLocation != a.SnapshotLocation {
		t.Errorf("headers: %q %v %q", b.Subject, b.Date, b.SnapshotLocation)
	}
}

// A Chromium archive (shape of Page.captureSnapshot output).
const chromeSample = "From: <Saved by Blink>\r\n" +
	"Snapshot-Content-Location: http://127.0.0.1:8000/index.html\r\n" +
	"Subject: Save probe\r\n" +
	"Date: Wed, 23 Dec 2026 20:12:56 GMT\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/related;\r\n\ttype=\"text/html\";\r\n\tboundary=\"----MultipartBoundary--abc----\"\r\n\r\n\r\n" +
	"------MultipartBoundary--abc----\r\n" +
	"Content-Type: text/html\r\n" +
	"Content-ID: <frame-1@mhtml.blink>\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"Content-Location: http://127.0.0.1:8000/index.html\r\n\r\n" +
	"<!DOCTYPE html><html lang=3D\"en\"><link rel=3D\"stylesheet\" href=3D\"cid:css-2@mhtml.blink\"=\r\n /><p>hi</p>\r\n" +
	"------MultipartBoundary--abc----\r\n" +
	"Content-Type: image/png\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"Content-Location: http://127.0.0.1:8000/small.png\r\n\r\n" +
	"iVBORw0KGgo=\r\n\r\n" +
	"------MultipartBoundary--abc----\r\n" +
	"Content-Type: text/css\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"Content-Location: cid:css-2@mhtml.blink\r\n\r\n" +
	"h1 { color: green; }\r\n" +
	"------MultipartBoundary--abc------\r\n"

func TestParseChromeMHTML(t *testing.T) {
	a, err := ParseMHTML([]byte(chromeSample), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	m := a.Main()
	if m == nil || !strings.Contains(string(m.Data), `<link rel="stylesheet" href="cid:css-2@mhtml.blink" />`) {
		t.Fatalf("main = %+v", m)
	}
	if a.Lookup("cid:frame-1@mhtml.blink") != m {
		t.Error("frame content id")
	}
	if p := a.Lookup("cid:css-2@mhtml.blink"); p == nil || !strings.Contains(string(p.Data), "green") {
		t.Error("css by cid location")
	}
	if p := a.Lookup("http://127.0.0.1:8000/small.png"); p == nil || string(p.Data[:4]) != "\x89PNG" {
		t.Errorf("png = %v", p)
	}
}

func TestParseLimits(t *testing.T) {
	var b strings.Builder
	b.WriteString("Content-Type: multipart/related; boundary=\"B\"\r\n\r\n")
	for range 50 {
		b.WriteString("--B\r\nContent-Type: text/plain\r\n\r\n" + strings.Repeat("y", 1000) + "\r\n")
	}
	b.WriteString("--B--\r\n")
	a, err := ParseMHTML([]byte(b.String()), Limits{MaxParts: 10})
	if err != nil || len(a.Parts) != 10 {
		t.Fatalf("max parts: %v %d", err, len(a.Parts))
	}
	a, err = ParseMHTML([]byte(b.String()), Limits{MaxBytes: 5500})
	if err != nil || len(a.Parts) > 6 {
		t.Fatalf("max bytes: %v %d", err, len(a.Parts))
	}
	for _, bad := range []string{"", "hello", "Content-Type: text/html\r\n\r\n<p>", "Content-Type: multipart/related\r\n\r\n--x\r\n"} {
		if _, err := ParseMHTML([]byte(bad), Limits{}); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestRewriteCSSURLs(t *testing.T) {
	cases := []struct{ in, want string }{
		{`a{background:url(x.png)}`, `a{background:url("X:x.png")}`},
		{`a{background:URL( "x y.png" ) no-repeat}`, `a{background:url("X:x y.png") no-repeat}`},
		{`@import "i.css"; @import url('j.css') screen;`, `@import "X:i.css"; @import url("X:j.css") screen;`},
		{`/* url(c.png) */ b{c:myurl(d)}`, `/* url(c.png) */ b{c:myurl(d)}`},
		{`s{content:"url(e.png)"}`, `s{content:"url(e.png)"}`},
		{`f{src:url(a\29 b.woff)}`, `f{src:url("X:a)b.woff")}`},
		{`g{x:url("q\"r")}`, `g{x:url("X:q\22 r")}`},
		{`h{x:url(bad"x)}`, `h{x:url(bad"x)}`},
		{`i{x:url(unterminated`, `i{x:url(unterminated`},
		{`j{x:url(data:image/png;base64,AAAA)}`, `j{x:url(data:image/png;base64,AAAA)}`},
	}
	for _, c := range cases {
		got := RewriteCSSURLs(c.in, func(raw string) (string, bool) {
			if strings.HasPrefix(raw, "data:") {
				return "", false
			}
			return "X:" + raw, true
		})
		if got != c.want {
			t.Errorf("RewriteCSSURLs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNamer(t *testing.T) {
	n := NewNamer()
	got := []string{
		n.Name("https://e.com/img/logo.png?x=1", "image/png"),
		n.Name("https://e.com/other/LOGO.png", "image/png"),
		n.Name("https://e.com/a/../../etc/passwd", ""),
		n.Name("https://e.com/con.css", "text/css"),
		n.Name("https://e.com/", "text/html"),
		n.Name("https://e.com/evil.exe", ""),
		n.Name("https://e.com/x.php", "image/jpeg"),
		n.Name("data:image/png;base64,AAAA", "image/png"),
		n.Name("https://e.com/%2e%2e%2f..%5cfoo.svg", "image/svg+xml"),
		n.Name("https://e.com/.htaccess", ""),
	}
	want := []string{"logo.png", "LOGO-2.png", "passwd.bin", "_con.css", "file.html", "evil.bin", "x.jpg", "file.png", "foo.svg", "file.bin"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("name %d = %q, want %q", i, got[i], want[i])
		}
	}
	if FolderName("My page.html") != "My page_files" || FolderName("../x/..html") != "_x_._files" && FolderName("../x/..html") == "" {
		t.Errorf("folder = %q / %q", FolderName("My page.html"), FolderName("../x/..html"))
	}
	if f := FolderName(".html"); f != "page_files" {
		t.Errorf("folder of .html = %q", f)
	}
}

func TestParseRealChromeArchive(t *testing.T) {
	// optional: a Chromium archive saved by hand ($PAGESAVE_SAMPLE)
	p := os.Getenv("PAGESAVE_SAMPLE")
	if p == "" {
		t.Skip("PAGESAVE_SAMPLE not set")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	a, err := ParseMHTML(data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Main() == nil {
		t.Fatal("no main part")
	}
	t.Logf("%d parts, subject %q", len(a.Parts), a.Subject)
}

func TestFolderNameWindowsReserved(t *testing.T) {
	for in, want := range map[string]string{
		"CON.foo.html":     "_CON.foo_files",
		"nul.1.html":       "_nul.1_files",
		"COM1.doc.html":    "_COM1.doc_files",
		"LPT\u00b9.x.html": "_LPT\u00b9.x_files",
		"CLOCK$.a.html":    "_CLOCK$.a_files",
		"Console.html":     "Console_files",
		"COM10.html":       "COM10_files",
	} {
		if got := FolderName(in); got != want {
			t.Errorf("FolderName(%q) = %q, want %q", in, got, want)
		}
	}
}
