package contentblock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUserStylesStoreAndReload(t *testing.T) {
	dir := t.TempDir()
	s := New(Options{Dir: dir})
	called := 0
	s.OnEngineChange(func() bool { called++; return true })
	if err := s.SetUserStyle("https://www.example.com/page", "body{color:red}"); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("listeners called %d times", called)
	}
	if s.UserStyle("example.com") != "body{color:red}" || s.UserStyle("sub.example.com") != "body{color:red}" {
		t.Fatal("style not found by site")
	}
	g := s.UserStylesGen()
	sh, gen := s.UserStyleSheet("news.example.com")
	if sh == nil || gen != g || len(sh.Rules) != 1 {
		t.Fatalf("sheet %v gen %d/%d", sh, gen, g)
	}
	if sh2, _ := s.UserStyleSheet("example.com"); sh2 != sh {
		t.Fatal("sheet not cached")
	}
	if sh, _ := s.UserStyleSheet("other.org"); sh != nil {
		t.Fatal("style applied to another site")
	}
	if err := s.SetUserStyle("bad host name", "x"); err != ErrUserStyleSite {
		t.Fatalf("bad site: %v", err)
	}
	if err := s.SetUserStyle("example.org", strings.Repeat("a", MaxUserStyleBytes+1)); err != ErrUserStyleTooLarge {
		t.Fatalf("large: %v", err)
	}

	s2 := New(Options{Dir: dir})
	if s2.UserStyle("example.com") != "body{color:red}" {
		t.Fatal("not reloaded")
	}
	// a private window reads them, never writes
	p := New(Options{ReadOnlyDir: dir})
	if p.UserStyle("example.com") == "" {
		t.Fatal("private window lacks styles")
	}
	p.SetUserStyle("example.com", "")
	if New(Options{Dir: dir}).UserStyle("example.com") == "" {
		t.Fatal("private window changed the profile")
	}
	if err := s.SetUserStyle("example.com", ""); err != nil {
		t.Fatal(err)
	}
	if len(New(Options{Dir: dir}).UserStyles()) != 0 {
		t.Fatal("not removed")
	}
}

func TestUserStylesHostileFile(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{`{`, `[]`, `{"version":2,"styles":{"a.com":"x"}}`, `{"version":1,"styles":{"":"x","bad host":"y","a.com":"","b.com":"p{}"}}`} {
		os.WriteFile(filepath.Join(dir, userStylesFile), []byte(body), 0o600)
		s := New(Options{Dir: dir})
		for k := range s.UserStyles() {
			if k != "b.com" {
				t.Fatalf("%s: kept %q", body, k)
			}
		}
	}
	n, err := New(Options{}).ImportUserStyles(map[string]string{"WWW.Example.COM": "a{}", "x y": "b{}"}, false)
	if err != nil || n != 1 {
		t.Fatalf("import %d %v", n, err)
	}
}

func TestCheckUserCSS(t *testing.T) {
	css := `/* comment */
body { color: red; colr: blue; }

p { width: bluish !important }
@import url(x.css);
@media screen { a { margin: 1px; foo: 1 } }
div >> p { color: red }
.ok { --custom: anything }
ul { color: green`
	got := CheckUserCSS(css)
	want := []struct {
		line int
		msg  string
	}{
		{2, "Unknown property “colr”"},
		{4, "Invalid or unsupported value for “width”"},
		{5, "@import"},
		{6, "Unknown property “foo”"},
		{7, "Syntax error"},
		{9, "Missing closing brace"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d issues: %+v", len(got), got)
	}
	for i, w := range want {
		if got[i].Line != w.line || !strings.Contains(got[i].Message, w.msg) {
			t.Errorf("issue %d = %+v, want line %d %q", i, got[i], w.line, w.msg)
		}
	}
	if is := CheckUserCSS("a{color:red}\n\n/* x */\nb{margin:0}"); len(is) != 0 {
		t.Fatalf("clean CSS: %+v", is)
	}
}

func FuzzCheckUserCSS(f *testing.F) {
	f.Add("body{color:red}")
	f.Add("/* unterminated")
	f.Add("a{b:'unterminated\n}")
	f.Add("}}}{{{;;;@media{a{b:c}}")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > MaxUserStyleBytes {
			return
		}
		is := CheckUserCSS(s)
		if len(is) > maxCSSIssues {
			t.Fatal("too many issues")
		}
		for _, x := range is {
			if x.Line < 1 || x.Line > strings.Count(s, "\n")+1 {
				t.Fatalf("line %d out of range: %+v", x.Line, x)
			}
		}
	})
}

// Hostile styles of the maximum size are checked quickly.
func TestCheckUserCSSBounded(t *testing.T) {
	for _, unit := range []string{"a{", "@media screen{", "a{\\63olr:red;", "a{x:1}", "/*", "'", "a{b{c{d{", "}"} {
		s := strings.Repeat(unit, MaxUserStyleBytes/len(unit))
		start := time.Now()
		is := CheckUserCSS(s)
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%q: %v", unit, d)
		}
		if len(is) > maxCSSIssues {
			t.Errorf("%q: %d issues", unit, len(is))
		}
	}
}
