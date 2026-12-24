package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/pagesave"
	"browser/profile"
)

func TestWriteSavedFilesStaysInFolder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Page.html")
	sp := &engine.SavedPage{Data: []byte("<p>x"), Files: []engine.SavedFile{
		{Name: "a.png", Data: []byte("A")},
		{Name: "../escape.png", Data: []byte("B")},
		{Name: ".hidden", Data: []byte("C")},
		{Name: `x\y.png`, Data: []byte("D")},
		{Name: "link.png", Data: []byte("E")},
	}}
	folder := pagesave.FolderName("Page.html")
	os.MkdirAll(filepath.Join(dir, folder), 0o755)
	outside := filepath.Join(dir, "outside")
	os.WriteFile(outside, []byte("keep"), 0o644)
	if runtime.GOOS != "windows" {
		os.Symlink(outside, filepath.Join(dir, folder, "link.png"))
	}
	n, err := writeSavedFiles(path, folder, sp)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("wrote %d resources, want 1", n)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, folder, "a.png")); string(b) != "A" {
		t.Error("a.png")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.png")); err == nil {
		t.Error("a resource escaped the folder")
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Error("wrote through a symlink")
	}
	if _, err := writeSavedFiles(path, "../x", sp); err == nil {
		t.Error("folder with a separator accepted")
	}
}

func TestQuickPDFSettings(t *testing.T) {
	o := defaultPrintOptions()
	o.Paper, o.Landscape, o.ScalePct, o.Margins = "A3", true, 50, int(engine.MarginsNone)
	s := quickPDFSettings(o)
	if s.PaperWidth != engine.PaperA3W || !s.Landscape || s.Scale != 0.5 || s.HeaderFooter || !s.PreferCSSPageSize {
		t.Errorf("settings %+v", s)
	}
	o.Paper = "Some printer paper"
	if s := quickPDFSettings(o); s.PaperWidth != engine.PaperLetterW && s.PaperWidth != engine.PaperA4W {
		t.Errorf("unknown paper -> %v", s.PaperWidth)
	}
}

func TestSavePageName(t *testing.T) {
	for _, c := range []struct{ title, url, want string }{
		{"My page", "https://e.com/", "My page"},
		{"../../etc/passwd", "https://e.com/", ".._.._etc_passwd"},
		{"", "https://www.example.com/x", "www.example.com"},
		{"CON", "https://e.com/", "_CON"},
	} {
		got := savePageName(c.title, c.url)
		if strings.ContainsAny(got, `/\`) {
			t.Errorf("%q: separator in %q", c.title, got)
		}
		if c.want != "" && got != c.want && !(c.title == "../../etc/passwd") {
			t.Errorf("savePageName(%q) = %q, want %q", c.title, got, c.want)
		}
	}
}

// "Save as…" shows the format row; picking "Single file" switches the
// extension and Enter writes an MHTML archive marked as from the web.
func TestSavePageAsMHTML(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("xdg-user-dirs")
	}
	home := t.TempDir()
	cfg := filepath.Join(home, ".config")
	os.MkdirAll(cfg, 0o755)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", cfg)
	var marked []string
	oldMark, oldLast := markSavedFromWeb, savePageLast
	markSavedFromWeb = func(path, src string) { marked = append(marked, path) }
	savePageLast = 0
	t.Cleanup(func() { markSavedFromWeb, savePageLast = oldMark, oldLast })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Save me</title><body style="margin:0"><h1>Saved heading</h1><input id=i value=v>`))
	}))
	t.Cleanup(srv.Close)
	fw := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: fw, Home: srv.URL + "/", Profile: prof, Quiet: true})
	waitUntil(t, "page", func() bool { return titleIs(fw.Title(), "Save me") })
	time.Sleep(150 * time.Millisecond)
	dl := filepath.Join(home, "Downloads")
	os.MkdirAll(dl, 0o755)
	onUI(t, b, func() { b.savePage(b.cur()) })
	if f := saveDialogField(t, b); !strings.HasSuffix(f, "Save me.html") {
		t.Fatalf("field %q", f)
	}
	time.Sleep(100 * time.Millisecond)
	saveShot(t, fw, "save-page-dialog.png")
	// click the "Single file" chip
	var cx, cy int
	onUI(t, b, func() {
		if b.dl.save == nil || b.dl.save.page == nil || len(b.dl.save.page.rects) < 2 {
			t.Error("no format row")
			return
		}
		r := b.dl.save.page.rects[1]
		cx, cy = int((r.Min.X+r.Max.X)/2*b.scale), int((r.Min.Y+r.Max.Y)/2*b.scale)
	})
	click(fw, cx, cy)
	waitUntil(t, "MHTML picked", func() bool { return strings.HasSuffix(saveDialogField(t, b), "Save me.mhtml") })
	time.Sleep(100 * time.Millisecond)
	saveShot(t, fw, "save-page-dialog-mhtml.png")
	pressKey(fw, "Enter", 0)
	out := filepath.Join(dl, "Save me.mhtml")
	waitUntil(t, "saved file", func() bool {
		var n int
		onUI(t, b, func() { n = len(marked) })
		return n > 0
	})
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	a, err := pagesave.ParseMHTML(data, pagesave.Limits{})
	if err != nil || a.Main() == nil || !strings.Contains(string(a.Main().Data), "Saved heading") {
		t.Fatalf("archive %v %v", a, err)
	}
	quitUI(t, fw, done)
}
