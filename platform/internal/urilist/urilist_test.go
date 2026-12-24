package urilist

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	host, _ := os.Hostname()
	in := "# comment\r\nfile:///home/me/a%20b.txt\r\n\r\nfile://localhost/tmp/x\r\n" +
		"https://example.org/p?q=1\r\nfile://" + host + "/srv/y\nfile://otherhost.invalid/z\n" +
		"file:relative\nnot a uri\nfile:///with%00nul\n  file:///trim/me  \nmailto:a@b.c\n" +
		"file:///a/../etc/../b\n"
	files, uris := Parse(in, 100)
	wantF := []string{"/home/me/a b.txt", "/tmp/x"}
	if host != "" {
		wantF = append(wantF, "/srv/y")
	}
	wantF = append(wantF, "/trim/me", "/b")
	if fmt.Sprint(files) != fmt.Sprint(wantF) {
		t.Errorf("files %q want %q", files, wantF)
	}
	if fmt.Sprint(uris) != fmt.Sprint([]string{"https://example.org/p?q=1", "mailto:a@b.c"}) {
		t.Errorf("uris %q", uris)
	}
}

func TestParseBounds(t *testing.T) {
	big := strings.Repeat("file:///tmp/f\r\n", 100000)
	files, _ := Parse(big, 1000)
	if len(files) != 1000 {
		t.Errorf("got %d files", len(files))
	}
	if f, u := Parse(big, 0); f != nil || u != nil {
		t.Error("max 0")
	}
	long := "file:///" + strings.Repeat("a", MaxURILen) + "\nfile:///ok\n"
	if files, _ := Parse(long, 10); len(files) != 1 || files[0] != "/ok" {
		t.Errorf("long line: %q", files)
	}
	// Past MaxBytes nothing is read.
	tail := strings.Repeat("#", MaxBytes) + "\nfile:///late\n"
	if files, _ := Parse(tail, 10); len(files) != 0 {
		t.Errorf("read past MaxBytes: %q", files)
	}
	if _, ok := FilePath("http://x/y"); ok {
		t.Error("http accepted")
	}
	if _, ok := FilePath("file://user@localhost/x"); ok {
		t.Error("userinfo accepted")
	}
}

func FuzzParse(f *testing.F) {
	f.Add("file:///a\r\nhttp://b\n#c\n")
	f.Fuzz(func(t *testing.T, s string) {
		files, uris := Parse(s, 50)
		if len(files)+len(uris) > 50 {
			t.Fatal("bound")
		}
		for _, p := range files {
			if !strings.HasPrefix(p, "/") || strings.IndexByte(p, 0) >= 0 {
				t.Fatalf("bad path %q", p)
			}
		}
	})
}
