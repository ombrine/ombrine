package ui

import (
	"context"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"browser/download"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/pagesave"
	"browser/platform/shell"
)

// "Save page as…" (Ctrl+S) with a format choice in the save dialog, and
// "Save as PDF" straight from the menus (the remembered print settings,
// no preview). The files are produced by engine.Page.SavePage /
// PrintToPDF and get the mark of the web like downloads.

// savePageFormat is one entry of the dialog's format row.
type savePageFormat struct {
	label  string   // English (msg.Src)
	msg    i18n.Msg // the label, translated when shown
	ext    string
	format engine.SaveFormat
}

func pageFormat(m i18n.Msg, ext string, format engine.SaveFormat) savePageFormat {
	return savePageFormat{label: m.Src, msg: m, ext: ext, format: format}
}

// name is the format's label in the current language.
func (f savePageFormat) name() string { return f.msg.String() }

var savePageFormats = []savePageFormat{
	pageFormat(i18n.M("savepage.fmt_complete", "Webpage, complete"), ".html", engine.SaveComplete),
	pageFormat(i18n.M("savepage.fmt_mhtml", "Single file (.mhtml)"), ".mhtml", engine.SaveMHTML),
	pageFormat(i18n.M("savepage.fmt_html", "HTML only"), ".html", engine.SaveHTMLOnly),
	pageFormat(i18n.M("savepage.fmt_text", "Text only"), ".txt", engine.SaveText),
}

// pageSaveChoice is the format state of a "Save page as" dialog.
type pageSaveChoice struct {
	sel   int
	hover int // -1: none
	rects []geom.Rect
}

// savePageLast is the format chosen last (this session).
var savePageLast = 0

const (
	savePageTimeout = 2 * time.Minute
	saveFmtH        = 30.0
	saveFmtLabelH   = 18.0 // the "Format" label above the chips
)

// savePageBackend is what saving needs from a tab's page (tests replace it).
type savePageBackend interface {
	SavePage(ctx context.Context, opts engine.SaveOptions) (*engine.SavedPage, error)
	PrintToPDF(ctx context.Context, s engine.PrintSettings) ([]byte, engine.PrintInfo, error)
}

var savePageBackendFor = func(t *tab) savePageBackend { return t.page }

// shellMarkFromWeb applies OS Mark-of-the-Web metadata (tests replace it).
var shellMarkFromWeb = shell.MarkFromWeb

// markSavedFromWeb gives a saved file the mark of the web (tests replace it).
var markSavedFromWeb = func(path, src string) {
	switch {
	case strings.HasPrefix(src, "http:"), strings.HasPrefix(src, "https:"):
		_ = shellMarkFromWeb(path, src, "")
	case src == "", strings.HasPrefix(src, "blob:"), strings.HasPrefix(src, "data:"):
		// Private windows pass src == "" (never write private URLs to disk),
		// and blob:/data: saves still come from untrusted web content.
		_ = shellMarkFromWeb(path, "", "")
	}
}

// savedMOTWSrc returns the URL to record in Mark-of-the-Web metadata for tab t
// ("" for private windows or private tabs so browsing history is not leaked to xattrs/ADS).
func (b *Browser) savedMOTWSrc(t *tab, src string) string {
	if b.isTabPrivate(t) || (b.prof != nil && b.prof.Private()) {
		return ""
	}
	return src
}

// savePageName is the suggested file name stem for t: its title, else
// its host.
func savePageName(title, pageURL string) string {
	base := ""
	if s := strings.TrimSpace(title); s != "" && s != "New Tab" && s != pageURL {
		base = download.SanitizeFilename(shortLabel(s, 100))
	}
	if base == "" {
		if u, err := url.Parse(pageURL); err == nil && u.Hostname() != "" {
			base = download.SanitizeFilename(u.Hostname())
		}
	}
	if base == "" {
		base = "page"
	}
	return base
}

// savePageAs opens the save dialog with the format row for t's page.
func (b *Browser) savePageAs(t *tab) {
	if t == nil || !b.hasTab(t) || b.dl.save != nil || b.dl.native {
		return
	}
	choice := &pageSaveChoice{sel: savePageLast, hover: -1}
	f := savePageFormats[choice.sel]
	stem := savePageName(t.title, t.url)
	src := b.savedMOTWSrc(t, t.url)
	page := savePageBackendFor(t)
	r := download.SaveRequest{Dir: b.downloadDir(), Name: stem + f.ext, Reply: func(path string, ok bool) {
		if !ok {
			return
		}
		f := savePageFormats[choice.sel]
		savePageLast = choice.sel
		go b.writeSavedPageFor(t, page, f.format, path, src)
	}}
	b.startDialog(saveQueued{req: r, page: choice}) // filedialogs.go
}

// writeSavedPage saves page in format to path (and its folder).
func (b *Browser) writeSavedPage(page savePageBackend, format engine.SaveFormat, path, src string) {
	b.writeSavedPageFor(nil, page, format, path, src)
}

// writeSavedPageFor saves t's page in format to path (and its folder),
// attributing the saved file to t's download session when t is non-nil.
func (b *Browser) writeSavedPageFor(t *tab, page savePageBackend, format engine.SaveFormat, path, src string) {
	ctx, cancel := context.WithTimeout(context.Background(), savePageTimeout)
	defer cancel()
	folder := pagesave.FolderName(filepath.Base(path))
	sp, err := page.SavePage(ctx, engine.SaveOptions{Format: format, Folder: folder})
	n := 0
	if err == nil {
		n, err = writeSavedFiles(path, folder, sp)
	}
	b.postUser(func() {
		if err != nil {
			b.showPrintToast(i18n.T("savepage.failed", "Could not save the page: {error}", "error", clipRunes(cleanDialogText(err.Error(), true), 160)))
			return
		}
		motwSrc := b.savedMOTWSrc(t, src)
		markSavedFromWeb(path, motwSrc)
		if format == engine.SaveComplete && n > 0 {
			dir := filepath.Join(filepath.Dir(path), folder)
			for _, f := range sp.Files {
				markSavedFromWeb(filepath.Join(dir, f.Name), motwSrc)
			}
		}
		if printSaved != nil {
			printSaved(b, t, path, int64(len(sp.Data)))
		}
		msg := i18n.T("print.saved_path", "Saved {path}", "path", path)
		if sp.Skipped > 0 && format != engine.SaveText && format != engine.SaveHTMLOnly {
			msg = i18n.T("savepage.saved_skipped", "Saved {path} ({n, plural, one {# resource left online} other {# resources left online}})",
				"path", path, "n", sp.Skipped)
		}
		b.showPrintToast(msg)
	})
}

// writeSavedFiles writes the saved page to path and, for "complete", its
// resources into folder next to it. It returns the resource count.
func writeSavedFiles(path, folder string, sp *engine.SavedPage) (int, error) {
	if !filepath.IsAbs(path) {
		return 0, errors.New("not an absolute path")
	}
	if err := writePrintFile(path, sp.Data); err != nil { // printsave.go
		return 0, err
	}
	if len(sp.Files) == 0 {
		return 0, nil
	}
	if folder != filepath.Base(folder) || folder == "." || folder == ".." {
		return 0, errors.New("bad folder name")
	}
	dir := filepath.Join(filepath.Dir(path), folder)
	if fi, err := os.Lstat(dir); err == nil && !fi.IsDir() {
		return 0, errors.New(i18n.T("savepage.not_folder_exists", "{path} exists and is not a folder", "path", dir))
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !os.IsExist(err) {
		return 0, err
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return 0, errors.New(i18n.T("savepage.not_folder", "{path} is not a folder", "path", dir))
	}
	// files are written through an os.Root of the folder, so a link
	// swapped in later can neither redirect the folder nor a file in it
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	if rfi, err := root.Stat("."); err != nil || !os.SameFile(fi, rfi) {
		return 0, errors.New(i18n.T("savepage.changed", "{path} changed while saving", "path", dir))
	}
	n := 0
	for _, f := range sp.Files {
		// names come from pagesave.Namer; check anyway: never outside dir
		if f.Name == "" || f.Name != filepath.Base(f.Name) || strings.ContainsAny(f.Name, `/\:`) || strings.HasPrefix(f.Name, ".") {
			continue
		}
		if fi, err := root.Lstat(f.Name); err == nil && !fi.Mode().IsRegular() {
			continue // never write through a link (or to a device) planted in the folder
		}
		if err := writeRootFile(root, f.Name, f.Data); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// writeRootFile writes data to name in root (replacing a regular file),
// not following a symlink at name.
func writeRootFile(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|oNoFollow, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// companionFolder is the resource folder a save as base writes besides
// the file ("" when the chosen format has none).
func (c *pageSaveChoice) companionFolder(base string) string {
	if c == nil || c.sel < 0 || c.sel >= len(savePageFormats) || savePageFormats[c.sel].format != engine.SaveComplete {
		return ""
	}
	return pagesave.FolderName(base)
}

// pickSaveFormat selects format i in the open dialog and changes the
// file name's extension to match.
func (b *Browser) pickSaveFormat(i int) {
	d := b.dl.save
	if d == nil || d.page == nil || i < 0 || i >= len(savePageFormats) {
		return
	}
	old := savePageFormats[d.page.sel].ext
	d.page.sel = i
	nu := savePageFormats[i].ext
	p := string(d.field)
	if strings.HasSuffix(strings.ToLower(p), old) {
		p = p[:len(p)-len(old)] + nu
	} else if filepath.Ext(p) == "" {
		p += nu
	}
	d.setField(p)
	d.refreshList()
	b.dl.dirty, b.dirtyPg = true, true
}

// saveFormatLayout lays the format chips out in r.
func (c *pageSaveChoice) layout(p *painter, r geom.Rect) {
	c.rects = c.rects[:0]
	x := r.Min.X
	for _, f := range savePageFormats {
		w := p.measure(f.name()) + 20
		if x+w > r.Max.X {
			w = math.Max(40, r.Max.X-x)
		}
		c.rects = append(c.rects, geom.RectXYWH(x, r.Min.Y+3, w, r.H()-6))
		x += w + 6
	}
}

// paintSaveFormats draws the format row of a "Save page as" dialog.
func (b *Browser) paintSaveFormats(p *painter, c *pageSaveChoice, r geom.Rect) {
	c.layout(p, r)
	for i, f := range savePageFormats {
		rr := c.rects[i]
		if rr.Min.X >= r.Max.X {
			break
		}
		bg, fg := colField, colText
		if i == c.sel {
			bg, fg = colFocus, colField
		}
		p.round(rr, 4, bg)
		if i != c.sel {
			p.strokeRound(rr.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
			if i == c.hover {
				p.round(rr, 4, colHover)
			}
		}
		p.text(f.name(), rr.Min.X+10, p.baseline(rr.Min.Y, rr.H()), rr.W()-12, fg)
	}
}

// saveFormatAt returns the chip under pt (-1: none).
func (c *pageSaveChoice) at(pt geom.Point) int {
	for i, rr := range c.rects {
		if rr.Contains(pt) {
			return i
		}
	}
	return -1
}

// ---------------------------------------------------------------------------
// Save as PDF without the preview

// quickPDFSettings are the print settings of "Save as PDF" from the menus:
// the remembered print options on their paper (a printer's paper name
// falls back to the locale's paper).
func quickPDFSettings(o printOptions) engine.PrintSettings {
	var s engine.PrintSettings
	ps := paperSizes[0]
	if usesLetter() {
		ps = paperSizes[paperIndex("Letter")]
	} else {
		ps = paperSizes[paperIndex("A4")]
	}
	if i := paperIndex(o.Paper); i >= 0 {
		ps = paperSizes[i]
	}
	s.PaperWidth, s.PaperHeight = ps.w, ps.h
	s.Landscape = o.Landscape
	s.Margins = engine.MarginsType(o.Margins)
	if s.Margins == engine.MarginsCustom {
		s.MarginTop, s.MarginRight, s.MarginBottom, s.MarginLeft = o.Custom[0], o.Custom[1], o.Custom[2], o.Custom[3]
	}
	s.Scale = 1
	if o.ScalePct >= 10 && o.ScalePct <= 200 {
		s.Scale = float64(o.ScalePct) / 100
	}
	s.PreferCSSPageSize = true
	s.Background = o.Background
	s.HeaderFooter = o.HeaderFooter && s.Margins != engine.MarginsNone
	return s
}

// saveAsPDF prints t's page to PDF with the remembered settings and asks
// where to save it.
func (b *Browser) saveAsPDF(t *tab) {
	if t == nil || !b.hasTab(t) || t.print != nil || b.dl.save != nil {
		return
	}
	page := savePageBackendFor(t)
	s := quickPDFSettings(b.loadPrintOptions())
	motwSrc := b.savedMOTWSrc(t, t.url)
	name := pdfFileName(cleanDialogText(t.title, true), t.url) // printfile.go
	dir := b.downloadDir()
	b.showPrintToast(i18n.T("savepage.saving_pdf", "Saving as PDF…"))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), printSaveTimeout)
		defer cancel()
		data, _, err := page.PrintToPDF(ctx, s)
		b.postUser(func() {
			if err != nil {
				b.showPrintToast(i18n.T("savepage.pdf_failed", "Could not save as PDF: {error}", "error", clipRunes(cleanDialogText(err.Error(), true), 160)))
				return
			}
			if dir != "" {
				_ = os.MkdirAll(dir, 0o755)
				name = uniquePrintName(dir, name) // printsave.go
			}
			b.queueSaveDialog(download.SaveRequest{Dir: dir, Name: name, Reply: func(path string, ok bool) {
				if !ok {
					return
				}
				go func() {
					err := writePrintFile(path, data)
					b.postUser(func() {
						if err != nil {
							b.showPrintToast(i18n.T("printsave.failed", "Could not save: {error}", "error", clipRunes(cleanDialogText(err.Error(), true), 160)))
							return
						}
						markSavedFromWeb(path, motwSrc)
						if printSaved != nil {
							printSaved(b, t, path, int64(len(data)))
						}
						b.showPrintToast(i18n.T("print.saved_path", "Saved {path}", "path", path))
					})
				}()
			}})
		})
	}()
}
