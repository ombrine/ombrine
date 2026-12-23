package netload

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func resolveFile(t *testing.T, s string) (string, string, error) {
	t.Helper()
	u, err := Resolve(nil, s)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", s, err)
	}
	w, werr := filePathFor(u, "windows")
	p, perr := filePathFor(u, "linux")
	if werr != nil {
		w = ""
	}
	if perr != nil {
		p = ""
	}
	return w, p, werr
}

func TestFileURLToPathWindows(t *testing.T) {
	for in, want := range map[string]string{
		"file:///C:/Users/x/a.html":                 `C:\Users\x\a.html`,
		"file:///c:/":                               `C:\`,
		"file:///C:":                                `C:\`,
		"file:///C:/a%20b/%E2%82%AC%23.html":        `C:\a b\€#.html`,
		"file:///C:/dir/":                           `C:\dir\`,
		"file://localhost/C:/x":                     `C:\x`,
		"file://C:/x/y":                             `C:\x\y`,
		"file:///C|/x":                              `C:\x`,
		"file:C:/x":                                 `C:\x`,
		"file:///C:\\x\\y.html":                     `C:\x\y.html`,
		"file:///C:/x%5Cy.html":                     `C:\x\y.html`,
		"file://server/share/x/y.html":              `\\server\share\x\y.html`,
		"file://Server.example/share/":              `\\server.example\share\`, // hosts are lowercased (UNC names are case-insensitive)
		"file:////server/share/x":                   `\\server\share\x`,
		"file:///Users/x/a.html":                    `\Users\x\a.html`,
		"file:///C:/console.txt":                    `C:\console.txt`,
		"file:///C:/x/COM10":                        `C:\x\COM10`,
		"file:///C:/auxiliary/nul_dir/conx.html":    `C:\auxiliary\nul_dir\conx.html`,
		"file:///C:/x/a.html?q=1#frag":              `C:\x\a.html`,
		"file:///C:/Program%20Files%20(x86)/a.html": `C:\Program Files (x86)\a.html`,
	} {
		got, _, err := resolveFile(t, in)
		if err != nil || got != want {
			t.Errorf("%s -> %q (%v), want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"file://server/",                   // UNC without share
		"file://server",                    // ditto
		"file://./C:/x",                    // \\.\C:\x
		"file:///%5C%5C.%5CPhysicalDrive0", // \\.\PhysicalDrive0
		"file:///%5C%5C%3F%5CC:%5Cx",       // \\?\C:\x
		"file:///C:/x/NUL",                 // device names, any directory/extension/case
		"file:///C:/con.txt",
		"file:///C:/x/CoM1.log",
		"file:///C:/x/lpt9",
		"file:///C:/x/nul%20.txt",
		"file:///C:/x/nul.tar.gz",
		"file:///C:/CONIN$",
		"file:///C:/x/COM%C2%B9", // COM¹
		"file:///NUL",
		"file:///C:/a.html:stream", // alternate data streams
		"file:///C:/a.html::$DATA",
		"file:///C:/a%3Cb.html", // reserved characters
		"file:///C:/a%22b.html",
		"file:///C:/a%2A.html",
		"file:///C:/a%01b.html",     // control characters
		"file://server:445/share/x", // port
		"file://nul/share/x",
		"file:///Cx:/a", // not a drive: "Cx:" has a colon
	} {
		u, err := Resolve(nil, in)
		if err != nil {
			continue // rejected by the URL parser: fine too
		}
		if got, err := filePathFor(u, "windows"); err == nil {
			t.Errorf("%s -> %q, want an error", in, got)
		}
	}
	u, _ := Resolve(nil, "file:///C:/x/NUL")
	if _, err := filePathFor(u, "windows"); !errors.Is(err, ErrDevicePath) {
		t.Errorf("NUL: %v, want ErrDevicePath", err)
	}
}

func TestFileURLToPathUnix(t *testing.T) {
	for in, want := range map[string]string{
		"file:///home/x/a%20b.html":  "/home/x/a b.html",
		"file://localhost/etc/hosts": "/etc/hosts",
		"file:///C:/x":               "/C:/x",     // a plain directory name off Windows
		"file:///tmp/a%5Cb":          "/tmp/a\\b", // an encoded backslash is part of the name
		"file:///tmp/%E2%82%AC/":     "/tmp/€/",
		"file:///tmp/NUL":            "/tmp/NUL",
	} {
		_, got, _ := resolveFile(t, in)
		if got != want {
			t.Errorf("%s -> %q, want %q", in, got, want)
		}
	}
	u, _ := Resolve(nil, "file://server/share/x")
	if _, err := filePathFor(u, "linux"); err == nil {
		t.Error("remote file host accepted off Windows")
	}
}

func TestFilePathToURL(t *testing.T) {
	win := map[string]string{
		`C:\Users\x\a.html`:              "file:///C:/Users/x/a.html",
		`c:/Users/x/a b#1%.html`:         "file:///C:/Users/x/a%20b%231%25.html",
		`C:\dir\`:                        "file:///C:/dir/",
		`C:\`:                            "file:///C:/",
		`C:\€?.html`:                     "",
		`C:\€.html`:                      "file:///C:/%E2%82%AC.html",
		`C:\Program Files (x86)\a;b.htm`: "file:///C:/Program%20Files%20(x86)/a;b.htm",
		`\\server\share\x\y.html`:        "file://server/share/x/y.html",
		`//server/share/x`:               "file://server/share/x",
		`\\?\C:\very\long`:               "file:///C:/very/long",
		`\\?\UNC\srv\sh\x`:               "file://srv/sh/x",
		`\x\y`:                           "file:///x/y",
		`\\.\PhysicalDrive0`:             "",
		`\\?\GLOBALROOT\Device\x`:        "",
		`C:\x\NUL`:                       "",
		`C:\a.html:ads`:                  "",
		`\\server`:                       "",
		`\\server\`:                      "",
		`relative\a.html`:                "",
		``:                               "",
	}
	for in, want := range win {
		if got := filePathToURLFor(in, "windows"); got != want {
			t.Errorf("windows %q -> %q, want %q", in, got, want)
		}
	}
	unix := map[string]string{
		"/home/x/a b.html":  "file:///home/x/a%20b.html",
		"/tmp/a\\b#?%.html": "file:///tmp/a%5Cb%23%3F%25.html",
		"/tmp/€/":           "file:///tmp/%E2%82%AC/",
		"/":                 "file:///",
		"rel/a.html":        "",
		"/a\x00b":           "",
	}
	for in, want := range unix {
		if got := filePathToURLFor(in, "linux"); got != want {
			t.Errorf("unix %q -> %q, want %q", in, got, want)
		}
	}
}

// TestFilePathURLRoundTrip: path -> URL -> Resolve -> path is the identity
// (for canonical paths) under both rule sets.
func TestFilePathURLRoundTrip(t *testing.T) {
	for _, p := range []string{`C:\Users\x\a.html`, `D:\a b\c#d%e\€.txt`, `\\srv\share\dir\f.html`, `C:\dir\`,
		`Z:\tmp\page.html`, `C:\a&b=c;d@e+f.html`} {
		s := filePathToURLFor(p, "windows")
		u, err := Resolve(nil, s)
		if err != nil {
			t.Errorf("%q -> %q: %v", p, s, err)
			continue
		}
		if got, err := filePathFor(u, "windows"); err != nil || got != p {
			t.Errorf("windows %q -> %q -> %q (%v)", p, s, got, err)
		}
	}
	for _, p := range []string{"/home/x/a b.html", "/tmp/c#d%e/€.txt", "/tmp/a&b=c;d@e+f:g.html", "/tmp/dir/"} {
		s := filePathToURLFor(p, "linux")
		u, err := Resolve(nil, s)
		if err != nil {
			t.Errorf("%q -> %q: %v", p, s, err)
			continue
		}
		if got, err := filePathFor(u, "linux"); err != nil || got != p {
			t.Errorf("unix %q -> %q -> %q (%v)", p, s, got, err)
		}
	}
}

// TestFilePathToURLFetch fetches a local file through FilePathToURL on the
// host OS, including a relative path.
func TestFilePathToURLFetch(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "a b#1%€.html")
	if err := os.WriteFile(name, []byte("<p>ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := FilePathToURL(name)
	if !strings.HasPrefix(s, "file:///") {
		t.Fatalf("FilePathToURL(%q) = %q", name, s)
	}
	resp, err := get(t, NewLoader(), s)
	if err != nil || string(resp.Body) != "<p>ok" {
		t.Fatalf("fetch %q: %v", s, err)
	}
	if runtime.GOOS != "windows" {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if got, want := FilePathToURL("x/y.html"), filePathToURLFor(filepath.Join(wd, "x/y.html"), runtime.GOOS); got != want {
			t.Errorf("relative: %q, want %q", got, want)
		}
	}
	if FilePathToURL("") != "" {
		t.Error("empty path")
	}
}

func TestUNCInitiatorPolicy(t *testing.T) {
	u := func(s string) *url.URL {
		v, err := Resolve(nil, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	unc := `\\srv\share\x.html`
	for _, c := range []struct {
		p    string
		init *url.URL
		goos string
		want bool
	}{
		{unc, nil, "windows", true},
		{unc, u("file:///C:/Users/x/evil.html"), "windows", false},
		{unc, u("https://example.com/"), "windows", false},
		{unc, u("file://srv/share/index.html"), "windows", true},
		{unc, u("file://SRV/other/index.html"), "windows", true},
		{unc, u("file://attacker/share/index.html"), "windows", false},
		{`C:\x.html`, u("file:///C:/y.html"), "windows", true},
		{"/x", u("file:///y"), "linux", true},
	} {
		if got := uncAllowed(c.p, c.init, c.goos); got != c.want {
			t.Errorf("uncAllowed(%q, %v, %s) = %v", c.p, c.init, c.goos, got)
		}
	}
}
