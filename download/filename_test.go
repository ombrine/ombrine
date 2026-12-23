package download

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSanitizeFilename(t *testing.T) {
	tests := []struct{ in, want string }{
		{"report.pdf", "report.pdf"},
		{"../../etc/passwd", "_.._etc_passwd"},
		{`..\x`, "_x"},
		{"/etc/passwd", "_etc_passwd"},
		{`C:\Windows\x.exe`, "C__Windows_x.exe"},
		{"a\x00b.txt", "a_b.txt"},
		{"evil\u202Etxt.exe", "evil_txt.exe"},
		{"a\u2066b\u2069\u200E\u200F\u061C.txt", "a_b____.txt"},
		{"zero\u200Bwidth\u200D\uFEFF.txt", "zero_width__.txt"},
		{"line\u2028sep\u2029.txt", "line_sep_.txt"},
		{"non\uFDD0char\U0001FFFE.txt", "non_char_.txt"},
		{"hangul\u3164filler.txt", "hangul_filler.txt"},
		{"a\xffb.txt", "a_b.txt"},
		{"\x80\x81", "_"},
		{"c1\u0085\u009b.txt", "c1__.txt"},
		{`a<b>c:d"e|f?g*h`, "a_b_c_d_e_f_g_h"},
		{"CON.txt", "_CON.txt"},
		{"con", "_con"},
		{"lpt1", "_lpt1"},
		{"LPT9.tar.gz", "_LPT9.tar.gz"},
		{"COM0", "_COM0"},
		{"com¹.log", "_com¹.log"},
		{"nul .txt", "_nul .txt"},
		{"CONIN$", "_CONIN$"},
		{"conout$.x", "_conout$.x"},
		{"clock$", "_clock$"},
		{"Desktop.ini", "_Desktop.ini"},
		{"thumbs.db", "_thumbs.db"},
		{"console.txt", "console.txt"},
		{"com10", "com10"},
		{"prn_x", "prn_x"},
		{".", ""},
		{"..", ""},
		{"...", ""},
		{" . . ", ""},
		{"", ""},
		{"   ", ""},
		{".bashrc", "bashrc"},
		{"..hidden.txt", "hidden.txt"},
		{"name. . ", "name"},
		{"evil.exe.", "evil.exe"},
		{"evil.exe   ", "evil.exe"},
		{" \t name.txt \n", "name.txt"},
		{"\u3000wide space\u00a0", "wide space"},
		{"~tilde~", "_tilde_"},
		{"~", "_"},
		{"foo.lnk", "foo.lnk.download"},
		{"foo.LOCAL", "foo.LOCAL.download"},
		{"x.{20D04FE0-3AEA-1069-A2D8-08002B30309D}", "x.{20D04FE0-3AEA-1069-A2D8-08002B30309D}.download"},
		{"x.crdownload", "x.crdownload.download"},
		{"X.CRDOWNLOAD", "X.CRDOWNLOAD.download"},
		{"e\u0301te\u0301.txt", "été.txt"}, // NFC
		{"日本語.txt", "日本語.txt"},
		{"emoji 👍🏽.png", "emoji 👍🏽.png"},
		{"a/b\\c", "a_b_c"},
	}
	for _, tc := range tests {
		if got := SanitizeFilename(tc.in); got != tc.want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
		checkSanitized(t, tc.in, SanitizeFilename(tc.in))
	}
}

// checkSanitized verifies the invariants of a SanitizeFilename result.
func checkSanitized(t *testing.T, in, got string) {
	t.Helper()
	if !utf8.ValidString(got) {
		t.Errorf("SanitizeFilename(%q) = %q: invalid UTF-8", in, got)
	}
	if strings.ContainsAny(got, "/\\\x00") {
		t.Errorf("SanitizeFilename(%q) = %q: separator or NUL", in, got)
	}
	if strings.HasPrefix(got, ".") {
		t.Errorf("SanitizeFilename(%q) = %q: leading dot", in, got)
	}
	if len(got) > MaxNameBytes {
		t.Errorf("SanitizeFilename(%q) = %d bytes > %d", in, len(got), MaxNameBytes)
	}
	if again := SanitizeFilename(got); again != got {
		t.Errorf("SanitizeFilename not idempotent: %q -> %q -> %q", in, got, again)
	}
}

func TestSanitizeFilenameLength(t *testing.T) {
	long := strings.Repeat("a", 10000) + ".pdf"
	got := SanitizeFilename(long)
	if len(got) != MaxNameBytes || !strings.HasSuffix(got, ".pdf") {
		t.Errorf("10 kB name: len %d, %q...", len(got), got[len(got)-10:])
	}
	checkSanitized(t, long, got)

	multi := strings.Repeat("é", 300) + ".txt"
	got = SanitizeFilename(multi)
	if len(got) > MaxNameBytes || !strings.HasSuffix(got, ".txt") || !utf8.ValidString(got) {
		t.Errorf("multibyte name: len %d valid %v %q", len(got), utf8.ValidString(got), got)
	}
	checkSanitized(t, multi, got)

	// A long "extension" is not kept whole.
	longExt := "a." + strings.Repeat("b", 500)
	got = SanitizeFilename(longExt)
	if len(got) != MaxNameBytes || !strings.HasPrefix(got, "a.bbb") {
		t.Errorf("long extension: len %d %q", len(got), got[:10])
	}

	// Truncation that leaves trailing spaces or dots trims them.
	spaced := strings.Repeat("x", MaxNameBytes-2) + "   ...  y"
	got = SanitizeFilename(spaced)
	if got != strings.Repeat("x", MaxNameBytes-2) {
		t.Errorf("truncated name keeps trailing junk: %q", got[len(got)-5:])
	}
	checkSanitized(t, spaced, got)

	// Combining marks and huge input.
	marks := "a" + strings.Repeat("\u0301", 5000) + ".txt"
	checkSanitized(t, marks, SanitizeFilename(marks))
	huge := strings.Repeat("\u202e", 1<<20)
	if got := SanitizeFilename(huge); strings.Trim(got, "_") != "" {
		t.Errorf("1 MB of RLO: %q", got)
	}
	checkSanitized(t, "lnk", SanitizeFilename(strings.Repeat("z", 400)+".lnk"))
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", s, err)
	}
	return u
}

func TestSuggestFilename(t *testing.T) {
	tests := []struct {
		name string
		in   NameInput
		want string
	}{
		{"cd wins", NameInput{Disposition: `attachment; filename="cd.pdf"`, Suggested: "attr.pdf", URL: mustURL(t, "https://e.com/url.pdf")}, "cd.pdf"},
		{"cd inline filename", NameInput{Disposition: `inline; filename="cd.pdf"`, URL: mustURL(t, "https://e.com/url.pdf")}, "cd.pdf"},
		{"cd ext star", NameInput{Disposition: `attachment; filename*=UTF-8''%e2%82%ac.txt`}, "€.txt"},
		{"cd without name", NameInput{Disposition: "attachment", Suggested: "attr.pdf", URL: mustURL(t, "https://e.com/url.pdf")}, "attr.pdf"},
		{"cd no extension added", NameInput{Disposition: `attachment; filename=report`, MIME: "application/pdf"}, "report"},
		{"cd unusable", NameInput{Disposition: `attachment; filename="..."`, URL: mustURL(t, "https://e.com/url.pdf")}, "url.pdf"},
		{"cd traversal", NameInput{Disposition: `attachment; filename="../../.bashrc"`}, "_.._.bashrc"},
		{"attr", NameInput{Suggested: "attr", MIME: "application/pdf", URL: mustURL(t, "https://e.com/url.pdf")}, "attr.pdf"},
		{"attr only dashes", NameInput{Suggested: "-__-", URL: mustURL(t, "https://e.com/url.pdf")}, "url.pdf"},
		{"url decoded", NameInput{URL: mustURL(t, "https://e.com/path/report%20final.pdf?x=1#f")}, "report final.pdf"},
		{"url latin1", NameInput{URL: mustURL(t, "https://e.com/%E9t%E9.txt")}, "été.txt"},
		{"url utf8", NameInput{URL: mustURL(t, "https://e.com/%C3%A9t%C3%A9.txt")}, "été.txt"},
		{"url encoded slash", NameInput{URL: mustURL(t, "https://e.com/a%2Fb.txt")}, "a_b.txt"},
		{"url params", NameInput{URL: mustURL(t, "https://e.com/dir/file.zip;jsessionid=1")}, "file.zip"},
		{"url mime ext", NameInput{URL: mustURL(t, "https://e.com/get"), MIME: "application/zip"}, "get.zip"},
		{"url keeps ext", NameInput{URL: mustURL(t, "https://e.com/a.jpeg"), MIME: "image/jpeg"}, "a.jpeg"},
		{"url html", NameInput{URL: mustURL(t, "https://e.com/download"), MIME: "text/html"}, "download.html"},
		{"url dots", NameInput{URL: mustURL(t, "https://e.com/a/.."), MIME: "application/zip"}, "e.com.zip"},
		{"host", NameInput{URL: mustURL(t, "https://Example.COM:8080/")}, "example.com"},
		{"host mime", NameInput{URL: mustURL(t, "https://example.com/"), MIME: "application/zip"}, "example.com.zip"},
		{"host ipv6", NameInput{URL: mustURL(t, "http://[::1]/")}, "__1"},
		{"file url", NameInput{URL: mustURL(t, "file:///home/u/x.txt")}, "x.txt"},
		{"data url", NameInput{URL: mustURL(t, "data:application/pdf;base64,AAAA/evil.exe"), MIME: "application/pdf"}, "download.pdf"},
		{"blob url", NameInput{URL: mustURL(t, "blob:https://e.com/0f2c-uuid"), MIME: "image/png"}, "download.png"},
		{"about", NameInput{URL: mustURL(t, "about:blank")}, "download"},
		{"javascript", NameInput{URL: mustURL(t, "javascript:alert(1)/x.exe")}, "download"},
		{"nil url", NameInput{}, "download"},
		{"nil url mime", NameInput{MIME: "Application/PDF; charset=binary"}, "download.pdf"},
		{"octet-stream", NameInput{URL: mustURL(t, "https://e.com/blob"), MIME: "application/octet-stream"}, "blob"},
		{"reserved url", NameInput{URL: mustURL(t, "https://e.com/con"), MIME: "text/plain"}, "_con.txt"},
		{"lnk", NameInput{Suggested: "x.lnk"}, "x.lnk.download"},
	}
	for _, tc := range tests {
		got := SuggestFilename(tc.in)
		if got != tc.want {
			t.Errorf("%s: SuggestFilename = %q, want %q", tc.name, got, tc.want)
		}
		if got == "" || SanitizeFilename(got) != got {
			t.Errorf("%s: result %q is not a sanitized name", tc.name, got)
		}
	}
}

func TestSuggestFilenameLongURL(t *testing.T) {
	u := &url.URL{Scheme: "https", Host: "e.com", Path: "/" + strings.Repeat("x/", 50000) + strings.Repeat("y", 1000) + ".bin"}
	got := SuggestFilename(NameInput{URL: u})
	if len(got) > MaxNameBytes || !strings.HasSuffix(got, ".bin") {
		t.Errorf("long URL: %d bytes %q", len(got), got)
	}
}

func TestEnsureSafeExtension(t *testing.T) {
	tests := []struct{ name, mime, want string }{
		{"a", "application/pdf", "a.pdf"},
		{"a.txt", "application/pdf", "a.txt"},
		{"a", "", "a"},
		{"a", "application/octet-stream", "a"},
		{"", "image/png", "download.png"},
		{"Mr. Smith", "text/plain", "Mr. Smith.txt"},
		{strings.Repeat("n", 300), "application/pdf", strings.Repeat("n", MaxNameBytes-4) + ".pdf"},
	}
	for _, tc := range tests {
		if got := EnsureSafeExtension(tc.name, tc.mime); got != tc.want {
			t.Errorf("EnsureSafeExtension(%q, %q) = %q, want %q", tc.name, tc.mime, got, tc.want)
		}
	}
}

func TestExtensionForMIME(t *testing.T) {
	tests := map[string]string{
		"application/pdf":                         ".pdf",
		"APPLICATION/PDF":                         ".pdf",
		"text/plain; charset=utf-8":               ".txt",
		"text/html":                               ".html",
		"application/zip":                         ".zip",
		"application/gzip":                        ".gz",
		"application/x-tar":                       ".tar",
		"application/x-7z-compressed":             ".7z",
		"application/x-rar-compressed":            ".rar",
		"application/octet-stream":                "",
		"application/json":                        ".json",
		"text/csv":                                ".csv",
		"image/jpeg":                              ".jpg",
		"image/svg+xml":                           ".svg",
		"image/x-icon":                            ".ico",
		"video/mp4":                               ".mp4",
		"audio/mpeg":                              ".mp3",
		"application/msword":                      ".doc",
		"application/epub+zip":                    ".epub",
		"application/wasm":                        ".wasm",
		"application/x-msdownload":                ".exe",
		"application/x-apple-diskimage":           ".dmg",
		"application/vnd.android.package-archive": ".apk",
		"application/x-debian-package":            ".deb",
		"application/x-rpm":                       ".rpm",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document": ".docx",
		"":           "",
		"nonsense/x": "",
	}
	for in, want := range tests {
		if got := ExtensionForMIME(in); got != want {
			t.Errorf("ExtensionForMIME(%q) = %q, want %q", in, got, want)
		}
	}
	for m, ext := range mimeExtensions {
		if m != strings.ToLower(m) || !strings.HasPrefix(ext, ".") || SanitizeFilename("a"+ext) != "a"+ext {
			t.Errorf("bad table entry %q -> %q", m, ext)
		}
	}
}

func TestUniqueName(t *testing.T) {
	defer func(f func() time.Time) { now = f }(now)
	now = func() time.Time { return time.Date(2026, 12, 23, 15, 4, 5, 123e6, time.Local) }

	existing := map[string]bool{}
	calls := 0
	exists := func(n string) bool { calls++; return existing[n] }

	if got := UniqueName("a.txt", exists); got != "a.txt" {
		t.Errorf("free name: %q", got)
	}
	existing["a.txt"] = true
	if got := UniqueName("a.txt", exists); got != "a (1).txt" {
		t.Errorf("got %q, want a (1).txt", got)
	}
	existing["a (1).txt"] = true
	if got := UniqueName("a.txt", exists); got != "a (2).txt" {
		t.Errorf("got %q, want a (2).txt", got)
	}
	for _, tc := range []struct{ in, want string }{
		{"a.tar.gz", "a (1).tar.gz"},
		{"a.TAR.BZ2", "a (1).TAR.BZ2"},
		{"a.tar.xz", "a (1).tar.xz"},
		{"script.user.js", "script (1).user.js"},
		{"photo.backup.gz", "photo.backup (1).gz"},
		{"noext", "noext (1)"},
		{"Mr. Smith", "Mr. Smith (1)"},
	} {
		existing[tc.in] = true
		if got := UniqueName(tc.in, exists); got != tc.want {
			t.Errorf("UniqueName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// All numbered names taken: timestamp.
	existing = map[string]bool{"f.pdf": true}
	for i := 1; i <= 100; i++ {
		existing["f ("+strconv.Itoa(i)+").pdf"] = true
	}
	calls = 0
	if got := UniqueName("f.pdf", exists); got != "f - 2026-12-23T150405.123.pdf" {
		t.Errorf("timestamp fallback: %q", got)
	}
	// Everything taken: bounded calls, still returns a name.
	everything := func(string) bool { calls++; return true }
	calls = 0
	got := UniqueName("f.pdf", everything)
	if calls > 110 || got == "" {
		t.Errorf("all taken: %d calls, %q", calls, got)
	}

	// Names at the length limit stay below 255 bytes with .crdownload.
	long := strings.Repeat("é", 300) + ".tar.gz"
	n := SanitizeFilename(long)
	if got := UniqueName(n, everything); len(got)+len(".crdownload") > 255 || !utf8.ValidString(got) {
		t.Errorf("long name: %d bytes", len(got))
	}
	if got := UniqueName(strings.Repeat("x", 5000), everything); len(got) > MaxNameBytes+30 {
		t.Errorf("unsanitized long name: %d bytes", len(got))
	}
	if got := UniqueName("", func(string) bool { return false }); got != "download" {
		t.Errorf("empty name: %q", got)
	}
}

// An image named after its URL gets the extension of the format it is:
// a WebP served for a .jpg URL is saved as .webp.
func TestImageExtensionFromContentType(t *testing.T) {
	u := func(s string) *url.URL { p, _ := url.Parse(s); return p }
	webp := []byte("RIFF\x10\x00\x00\x00WEBPVP8 ....")
	cases := []struct {
		in   NameInput
		body []byte
		want string
	}{
		{NameInput{URL: u("https://cdn.example/photo.jpg"), MIME: "image/webp"}, nil, "photo.webp"},
		{NameInput{URL: u("https://cdn.example/photo.jpg"), MIME: "image/jpeg"}, webp, "photo.webp"},
		{NameInput{URL: u("https://cdn.example/photo.jpg"), MIME: "application/octet-stream"}, webp, "photo.webp"},
		{NameInput{URL: u("https://cdn.example/photo.jpeg"), MIME: "image/jpeg"}, nil, "photo.jpeg"},
		{NameInput{URL: u("https://cdn.example/photo.JPG"), MIME: "image/avif"}, nil, "photo.avif"},
		{NameInput{URL: u("https://cdn.example/photo"), MIME: "image/webp"}, nil, "photo.webp"},
		{NameInput{URL: u("https://cdn.example/report.pdf"), MIME: "image/webp"}, nil, "report.pdf"}, // not an image extension
		{NameInput{URL: u("https://cdn.example/a.jpg"), MIME: "text/html"}, webp, "a.jpg"},           // HTML is not re-sniffed
		{NameInput{Disposition: `attachment; filename="x.jpg"`, MIME: "image/webp"}, nil, "x.jpg"},   // the server's explicit name wins
		{NameInput{URL: u("https://cdn.example/a.png"), MIME: "image/x-unknown"}, nil, "a.png"},
	}
	for _, c := range cases {
		in := c.in
		in.MIME = nameMIME(in.MIME, c.body)
		if got := SuggestFilename(in); got != c.want {
			t.Errorf("%+v body %d: %q, want %q", c.in, len(c.body), got, c.want)
		}
	}
}
