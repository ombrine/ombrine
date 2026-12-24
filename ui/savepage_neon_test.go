package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"browser/download"
	"browser/engine"
)

// writePrintFile never writes through a symlink at the target path.
func TestWritePrintFileRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges")
	}
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	os.WriteFile(outside, []byte("keep"), 0o644)
	link := filepath.Join(dir, "Page.pdf")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip(err)
	}
	if err := writePrintFile(link, []byte("new")); err == nil {
		t.Error("wrote through a symlink")
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Errorf("symlink target changed: %q", b)
	}
	// a regular file is replaced
	reg := filepath.Join(dir, "r.pdf")
	os.WriteFile(reg, []byte("old"), 0o644)
	if err := writePrintFile(reg, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(reg); string(b) != "new" {
		t.Errorf("regular file = %q", b)
	}
}

// A resource folder that is a symlink is refused (nothing is written
// where it points).
func TestWriteSavedFilesFolderSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges")
	}
	dir := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(dir, "Page_files")); err != nil {
		t.Skip(err)
	}
	sp := &engine.SavedPage{Data: []byte("<p>x"), Files: []engine.SavedFile{{Name: "a.png", Data: []byte("A")}}}
	if _, err := writeSavedFiles(filepath.Join(dir, "Page.html"), "Page_files", sp); err == nil {
		t.Error("wrote into a symlinked folder")
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "a.png")); err == nil {
		t.Error("a resource was written through the folder link")
	}
}

// "Webpage, complete" asks before writing into an existing _files folder,
// even when the page file itself is new.
func TestSaveDialogAsksForExistingFolder(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "Page_files"), 0o755)
	p := filepath.Join(dir, "Page.html")
	b := &Browser{}
	d := &saveDialog{req: download.SaveRequest{Dir: dir, Name: "Page.html"}, page: &pageSaveChoice{sel: 0, hover: -1}}
	d.setField(p)
	b.dl.save = d
	b.saveDialogAccept()
	if b.dl.save == nil || !strings.Contains(d.err, "Page_files") || d.replace != p {
		t.Fatalf("no prompt for the existing folder: err=%q replace=%q", d.err, d.replace)
	}
	// other formats write no folder: no prompt
	if f := (&pageSaveChoice{sel: 1}).companionFolder("Page.mhtml"); f != "" {
		t.Errorf("MHTML companion folder %q", f)
	}
}
