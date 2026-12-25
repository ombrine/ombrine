package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"browser/download"
	"browser/internal/i18n"
)

// Save as PDF asks where to save the file with the system's save dialog
// (filedialogs.go: NSSavePanel, IFileSaveDialog, the XDG portal), or the
// browser's own (downloads.go, the one of Prefs.AskWhereToSave) when the
// platform has none, pre-filled with the downloads folder and a name that
// does not exist yet. Cancelling it returns to the print preview.

// printAskWhere: Save as PDF asks for the path (tests of the preview
// itself turn it off and get the downloads folder).
var printAskWhere = true

// uniquePrintName returns name, or "stem (n).ext" when dir/name exists.
func uniquePrintName(dir, name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if _, err := os.Lstat(filepath.Join(dir, n)); errors.Is(err, os.ErrNotExist) {
			return n
		}
	}
	return name
}

// askPrintPath shows the save dialog for the PDF of t's print preview
// and writes it to the chosen path.
func (b *Browser) askPrintPath(t *tab, pp *printPreview, dir, name string, data []byte) {
	if dir != "" {
		_ = os.MkdirAll(dir, 0o755)
		name = uniquePrintName(dir, name)
	}
	src := b.savedMOTWSrc(t, t.url) // the printed page: the PDF gets the mark of the web ("" in private windows/tabs)
	b.queueSaveDialog(download.SaveRequest{Dir: dir, Name: name, Reply: func(path string, ok bool) {
		if !ok {
			b.postUser(func() {
				if t.print == pp {
					pp.saving = false
					b.printDirty(t)
				}
			})
			return
		}
		go func() {
			// the dialog confirmed replacing an existing file
			err := writePrintFile(path, data)
			if err == nil {
				markSavedFromWeb(path, src) // savepage.go
			}
			b.postUser(func() {
				if t.print != pp {
					return
				}
				pp.saving = false
				if err != nil {
					pp.msg = i18n.T("printsave.failed", "Could not save: {error}", "error", clipRunes(cleanDialogText(err.Error(), true), 160))
					b.printDirty(t)
					return
				}
				b.savePrintOptions(pp.opts)
				b.closePrint(t)
				if printSaved != nil {
					printSaved(b, t, path, int64(len(data)))
				}
				b.showPrintToast(i18n.T("print.saved_path", "Saved {path}", "path", path))
			})
		}()
	}})
}

// writePrintFile writes data to path (replacing it), synced.
func writePrintFile(path string, data []byte) error {
	if !filepath.IsAbs(path) {
		return errors.New("not an absolute path")
	}
	// never through a symlink or into a device/FIFO (O_NOFOLLOW where the
	// OS has it; the Lstat covers the rest, nofollow_*.go)
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return errors.New(filepath.Base(path) + " is not a regular file")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|oNoFollow, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if serr := f.Sync(); werr == nil {
		werr = serr
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}
