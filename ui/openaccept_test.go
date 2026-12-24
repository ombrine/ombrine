package ui

import (
	"os"
	"path/filepath"
	"testing"
)

// TestOpenModeAccepts: the browser's own open dialog lists only files
// matching the input's accept tokens (folders always).
func TestOpenModeAccepts(t *testing.T) {
	cases := []struct {
		accept []string
		name   string
		want   bool
	}{
		{nil, "a.exe", true},
		{[]string{".pdf"}, "Report.PDF", true},
		{[]string{".pdf"}, "report.txt", false},
		{[]string{"image/*"}, "photo.JPG", true},
		{[]string{"image/*"}, "photo.heic", true},
		{[]string{"image/*"}, "notes.txt", false},
		{[]string{"image/png", ".txt"}, "notes.txt", true},
		{[]string{"image/png"}, "a.png", true},
		{[]string{"image/png"}, "a.jpg", false},
		{[]string{"video/*"}, "noext", false},
	}
	for _, c := range cases {
		o := &openMode{accept: c.accept}
		if got := o.accepts(c.name); got != c.want {
			t.Errorf("accept %v, %q: %v, want %v", c.accept, c.name, got, c.want)
		}
	}
	if !(*openMode)(nil).accepts("x.bin") || !(&openMode{directory: true, accept: []string{".pdf"}}).accepts("x.bin") {
		t.Error("save dialogs and folder uploads must list every file")
	}

	dir := t.TempDir()
	for _, n := range []string{"a.png", "b.txt", "c.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	d := &saveDialog{field: []rune(dir + string(filepath.Separator)), open: &openMode{accept: []string{"image/*"}}}
	d.refreshList()
	var got []string
	for _, e := range d.entries {
		got = append(got, e.name)
	}
	want := []string{"..", "sub", "a.png", "c.jpg"}
	if len(got) != len(want) {
		t.Fatalf("entries %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entries %v, want %v", got, want)
		}
	}
}
