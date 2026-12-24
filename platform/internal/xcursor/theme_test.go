package xcursor

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeCursor(t *testing.T, dir, theme, name string, sizes ...int) {
	t.Helper()
	d := filepath.Join(dir, theme, "cursors")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	var imgs []Image
	for _, s := range sizes {
		// The first pixel tells the theme and name apart in tests.
		img := solid(s, s, 1, 1, 0, 0)
		img.Pix[0] = uint32(len(theme))<<8 | uint32(len(name))
		imgs = append(imgs, img)
	}
	if err := os.WriteFile(filepath.Join(d, name), Encode(imgs, sizes), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeIndex(t *testing.T, dir, theme, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, theme), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, theme, "index.theme"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestThemeInheritsChain(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	// child (in d1) inherits mid (d2), which inherits base and itself
	// (a cycle). default inherits fallback.
	writeIndex(t, d1, "child", "[Icon Theme]\nName=Child\nInherits = mid\n")
	writeIndex(t, d2, "child", "[Icon Theme]\nInherits=ignored\n") // only the first index.theme counts
	writeIndex(t, d2, "mid", "[Icon Theme]\nInherits=base;mid, child\n")
	writeIndex(t, d2, "default", "[Icon Theme]\nInherits=fallback\n")
	writeCursor(t, d1, "child", "text", 24)
	writeCursor(t, d2, "mid", "left_ptr", 24, 32)
	writeCursor(t, d2, "base", "hand2", 24)
	writeCursor(t, d2, "base", "default", 24) // a CSS name in a later theme
	writeCursor(t, d1, "fallback", "watch", 24)

	l := NewLoader([]string{d1, d2})
	if got, want := l.Chain("child"), []string{"child", "mid", "base", "default", "fallback"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("chain %v, want %v", got, want)
	}
	check := func(css string, theme, name string, size int) {
		t.Helper()
		c := l.Load("child", Names(css), size)
		if theme == "" {
			if c != nil {
				t.Errorf("%s: found %#x", css, c.Frames[0].Pix[0])
			}
			return
		}
		if c == nil {
			t.Fatalf("%s: not found", css)
		}
		if want := uint32(len(theme))<<8 | uint32(len(name)); c.Frames[0].Pix[0] != want {
			t.Errorf("%s: pixel %#x, want %s/%s", css, c.Frames[0].Pix[0], theme, name)
		}
		if c.Size != size {
			t.Errorf("%s: size %d, want %d", css, c.Size, size)
		}
	}
	check("text", "child", "text", 24)
	// The alias left_ptr in mid wins over the CSS name "default" in base:
	// every name is tried in a theme before its parents.
	check("default", "mid", "left_ptr", 32)
	check("pointer", "base", "hand2", 24)
	check("wait", "fallback", "watch", 24)
	check("zoom-in", "", "", 0)
	if c := l.Load("child", nil, 24); c != nil {
		t.Error("no names: found")
	}
	// Misses are cached until Flush.
	writeCursor(t, d1, "child", "zoom-in", 24)
	check("zoom-in", "", "", 0)
	l.Flush()
	check("zoom-in", "child", "zoom-in", 24)
}

func TestThemeDepthAndCycles(t *testing.T) {
	d := t.TempDir()
	for i := 0; i < 20; i++ {
		writeIndex(t, d, fmt.Sprintf("t%d", i), fmt.Sprintf("[Icon Theme]\nInherits=t%d,t0\n", i+1))
	}
	writeCursor(t, d, "t15", "left_ptr", 24)
	writeCursor(t, d, "t5", "text", 24)
	l := NewLoader([]string{d})
	ch := l.Chain("t0")
	if len(ch) != MaxInheritDepth+2 || ch[MaxInheritDepth] != "t10" || ch[len(ch)-1] != "default" {
		t.Fatalf("chain %v", ch)
	}
	if l.Load("t0", Names("default"), 24) != nil {
		t.Error("cursor beyond the depth limit found")
	}
	if l.Load("t0", Names("text"), 24) == nil {
		t.Error("cursor within the depth limit not found")
	}
}

func TestThemeSymlinksAndOddFiles(t *testing.T) {
	d := t.TempDir()
	writeCursor(t, d, "th", "pointer", 24)
	cur := filepath.Join(d, "th", "cursors")
	if err := os.Symlink("pointer", filepath.Join(cur, "hand2")); err != nil {
		t.Skip("no symlinks:", err)
	}
	// A directory, a dangling link and a garbage file under cursor names
	// are skipped and the next name is tried.
	os.Mkdir(filepath.Join(cur, "default"), 0o755)
	os.Symlink("nowhere", filepath.Join(cur, "left_ptr"))
	os.WriteFile(filepath.Join(cur, "top_left_arrow"), []byte("not a cursor"), 0o644)
	writeCursor(t, d, "th", "arrow", 24)
	l := NewLoader([]string{d})
	if c := l.Load("th", []string{"hand2"}, 24); c == nil || c.Frames[0].Pix[0] != uint32(len("th"))<<8|uint32(len("pointer")) {
		t.Errorf("symlinked alias: %+v", c)
	}
	if c := l.Load("th", Names("default"), 24); c == nil || c.Frames[0].Pix[0]&0xff != uint32(len("arrow")) {
		t.Errorf("fallback past odd files: %+v", c)
	}
	// Theme names that would leave the search directories are refused.
	if c := l.Load("../"+filepath.Base(d)+"/th", []string{"pointer"}, 24); c != nil {
		t.Error("path traversal theme accepted")
	}
}

func TestParseInherits(t *testing.T) {
	for in, want := range map[string][]string{
		"[Icon Theme]\nInherits=a,b;c d\n":     {"a", "b", "c", "d"},
		"Inherits\t =  breeze\n":               {"breeze"},
		"InheritsX=a\nInherits=b\n":            {"b"},
		"Name=x\n":                             nil,
		"Inherits=../evil,ok,..,/abs\n":        {"ok"},
		"Inherits=" + strings.Repeat("a", 300): nil,
	} {
		got := parseInherits(strings.NewReader(in))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestResolveSettings(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tc := range []struct {
		env      map[string]string
		resTheme string
		resSize  int
		dpi      float64
		want     Settings
	}{
		{nil, "", 0, 0, Settings{"default", 24}},
		{nil, "breeze_cursors", 42, 168, Settings{"breeze_cursors", 42}},
		{nil, "breeze_cursors", 0, 168, Settings{"breeze_cursors", 37}},
		{nil, "", 0, 144, Settings{"default", 32}},
		{map[string]string{"XCURSOR_THEME": "Adwaita", "XCURSOR_SIZE": "48"}, "breeze_cursors", 42, 168, Settings{"Adwaita", 48}},
		{map[string]string{"XCURSOR_SIZE": "junk", "XCURSOR_THEME": "../x"}, "a/b", 30, 0, Settings{"default", 30}},
		{map[string]string{"XCURSOR_SIZE": "100000"}, "", 0, 0, Settings{"default", MaxSize}},
		{map[string]string{"XCURSOR_SIZE": "-3"}, "", -1, -96, Settings{"default", 24}},
	} {
		if got := Resolve(env(tc.env), tc.resTheme, tc.resSize, tc.dpi); got != tc.want {
			t.Errorf("%v %q %d %v: %+v, want %+v", tc.env, tc.resTheme, tc.resSize, tc.dpi, got, tc.want)
		}
	}
}

func TestSearchPath(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	got := SearchPath(env(map[string]string{"HOME": "/home/u"}))
	want := []string{"/home/u/.local/share/icons", "/home/u/.icons", "/usr/local/share/icons", "/usr/share/icons", "/usr/share/pixmaps"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("default path %v", got)
	}
	got = SearchPath(env(map[string]string{"HOME": "/h", "XDG_DATA_HOME": "/xdg", "XDG_DATA_DIRS": "/opt/share::/usr/share"}))
	want = []string{"/xdg/icons", "/h/.icons", "/opt/share/icons", "/usr/share/icons", "/usr/share/pixmaps"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("xdg path %v", got)
	}
	got = SearchPath(env(map[string]string{"HOME": "/h", "XCURSOR_PATH": "~/cur:relative:/a:/a/:~"}))
	want = []string{"/h/cur", "/a", "/h"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("XCURSOR_PATH %v", got)
	}
}

func TestNames(t *testing.T) {
	for _, k := range []string{"default", "pointer", "text", "wait", "progress", "crosshair", "move", "not-allowed",
		"grab", "grabbing", "col-resize", "row-resize", "n-resize", "s-resize", "e-resize", "w-resize",
		"ne-resize", "nw-resize", "se-resize", "sw-resize", "ew-resize", "ns-resize", "nesw-resize",
		"nwse-resize", "help", "zoom-in", "zoom-out", "copy", "alias", "context-menu", "cell",
		"vertical-text", "all-scroll", "no-drop"} {
		n := Names(k)
		if len(n) == 0 || n[0] != k {
			t.Errorf("%s: %v", k, n)
		}
		for _, x := range n {
			if !validTheme(x) {
				t.Errorf("%s: bad name %q", k, x)
			}
		}
	}
	has := func(css, alias string) {
		for _, x := range Names(css) {
			if x == alias {
				return
			}
		}
		t.Errorf("%s lacks alias %s", css, alias)
	}
	for css, alias := range map[string]string{"default": "left_ptr", "pointer": "hand2", "text": "xterm",
		"wait": "watch", "progress": "left_ptr_watch", "move": "fleur", "not-allowed": "crossed_circle",
		"grab": "openhand", "grabbing": "closedhand", "help": "question_arrow"} {
		has(css, alias)
	}
	has("pointer", "pointing_hand")
	if Names("none") != nil {
		t.Error("none has names")
	}
	if n := Names("bogus"); n[0] != "default" {
		t.Errorf("unknown keyword: %v", n)
	}
	if len(Keywords()) != len(cssNames) {
		t.Error("Keywords")
	}
}
