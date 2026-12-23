package shell

import (
	"runtime"
	"strings"
	"testing"
)

func TestFileURI(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/a", "file:///a"},
		{"/home/me/Downloads/report.pdf", "file:///home/me/Downloads/report.pdf"},
		{"/tmp/with space/a b.txt", "file:///tmp/with%20space/a%20b.txt"},
		{"/tmp/100%/x#y?z", "file:///tmp/100%25/x%23y%3Fz"},
		{"/tmp/été/日本.txt", "file:///tmp/%C3%A9t%C3%A9/%E6%97%A5%E6%9C%AC.txt"},
		{"/tmp/a;b=c&d+e,f'g\"h", "file:///tmp/a%3Bb%3Dc%26d%2Be%2Cf%27g%22h"},
		{"/tmp/~user/_x-y.z", "file:///tmp/~user/_x-y.z"},
		{"/tmp/\xff\x00", "file:///tmp/%FF%00"},
	}
	for _, c := range cases {
		if got := fileURI(c.in); got != c.want {
			t.Errorf("fileURI(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCheckPath(t *testing.T) {
	bad := []string{"", "relative/x", "x", "/a/../b", "/a/./b", "/a//b", "/a/b/", "/a\x00b", "/" + strings.Repeat("a", maxPathLen)}
	good := []string{"/", "/a", "/home/me/Downloads/x y.pdf"}
	if runtime.GOOS == "windows" {
		bad = []string{"", `a\b`, `C:a`, `C:\a\..\b`, `C:/a`, `\\?\C:\a`, `\\.\pipe\x`, "C:\\a\x00"}
		good = []string{`C:\a`, `C:\Users\me\Downloads\x y.pdf`, `\\server\share\a.txt`}
	}
	for _, p := range bad {
		if checkPath(p) == nil {
			t.Errorf("checkPath(%q) accepted", p)
		}
	}
	for _, p := range good {
		if err := checkPath(p); err != nil {
			t.Errorf("checkPath(%q): %v", p, err)
		}
	}
}

func TestPublicFuncsRejectBadPaths(t *testing.T) {
	for _, p := range []string{"", "rel", "/a/../b"} {
		if ShowInFolder(p) == nil || OpenFile(p) == nil || MarkFromWeb(p, "", "") == nil {
			t.Errorf("path %q accepted", p)
		}
	}
}

func TestSanitizeURL(t *testing.T) {
	if got := sanitizeURL("https://x/\r\nZoneId=0\x00\x7f", 100); got != "https://x/ZoneId=0" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("é", 10) // 20 bytes
	if got := sanitizeURL(long, 5); got != "éé" {
		t.Errorf("cut on rune boundary: got %q", got)
	}
	if got := sanitizeURL("a\xffb", 10); got != "ab" {
		t.Errorf("invalid UTF-8: got %q", got)
	}
}

func TestZoneIdentifier(t *testing.T) {
	if got := zoneIdentifier("", ""); got != "[ZoneTransfer]\r\nZoneId=3\r\n" {
		t.Errorf("private: %q", got)
	}
	got := zoneIdentifier("https://example.com/f.zip\r\nZoneId=0", "https://example.com/")
	want := "[ZoneTransfer]\r\nZoneId=3\r\nReferrerUrl=https://example.com/\r\nHostUrl=https://example.com/f.zipZoneId=0\r\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	got = zoneIdentifier("https://x/"+strings.Repeat("a", 5000), "")
	if n := len(got); n > 2048+64 {
		t.Errorf("not capped: %d bytes", n)
	}
}

func TestCheckOpenableWindows(t *testing.T) {
	pathext := ".COM;.EXE;.BAT;.CMD;.VBS;.VBE;.JS;.JSE;.WSF;.WSH;.MSC;.CPL;FOO"
	refused := []string{
		`C:\d\setup.exe`, `C:\d\SETUP.EXE`, `C:\d\a.Bat`, `C:\d\a.pdf.exe`, `C:\d\x.foo`,
		`C:\d\a.ps1`, `C:\d\a.lnk`, `C:\d\a.url`, `C:\d\a.hta`, `C:\d\a.msi`, `C:\d\a.scr`,
		`C:\d\a.appref-ms`, `C:\d\a.settingcontent-ms`, `C:\d\a.jar`, `C:\d\.exe`,
		`C:\d\a.exe.`, `C:\d\a.exe `, `C:\d\a.txt.`, `C:\d\a.txt:evil.exe`, `C:\d\a.exe::$DATA`,
		`\\srv\share\a.cmd`,
	}
	allowed := []string{`C:\d\report.pdf`, `C:\d\photo.JPG`, `C:\d\archive.zip`, `C:\d\README`, `C:\d\a.exe.txt`, `\\srv\share\a.docx`}
	for _, p := range refused {
		if checkOpenableWindows(p, pathext) == nil {
			t.Errorf("%q not refused", p)
		}
	}
	for _, p := range allowed {
		if err := checkOpenableWindows(p, pathext); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	// Without PATHEXT the built-in list still applies.
	if checkOpenableWindows(`C:\d\a.exe`, "") == nil {
		t.Error("a.exe allowed without PATHEXT")
	}
}

func TestCheckOpenableDarwin(t *testing.T) {
	for _, p := range []string{"/d/Evil.app", "/d/Evil.APP/", "/d/run.command", "/d/x.terminal", "/d/x.fileloc", "/d/x.sh"} {
		if checkOpenableDarwin(p) == nil {
			t.Errorf("%q not refused", p)
		}
	}
	for _, p := range []string{"/d/a.pdf", "/d/a.dmg", "/d/a.zip", "/d/noext", "/d/app.txt"} {
		if err := checkOpenableDarwin(p); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
}
