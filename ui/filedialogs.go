package ui

import (
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"browser/download"
	"browser/engine"
	"browser/internal/i18n"
	"browser/platform"
)

// File dialogs: choosing files for <input type=file> (engine
// Config.OnChooseFiles), and where to save downloads ("Save as",
// Prefs.AskWhereToSave), "Save page as" and print's "Save as PDF".
//
// The system's dialogs are used when there is one (platform.OpenFileDialog
// / SaveFileDialog: NSOpenPanel/NSSavePanel on macOS, IFileOpenDialog/
// IFileSaveDialog on Windows, the XDG desktop portal's FileChooser on
// Linux); when the platform has none (ErrNoFileDialog or any error), the
// browser's own dialog (downloads.go, the save dialog with an open mode)
// is shown instead. One dialog is open per window at a time; later
// requests wait in b.dl.saveQ.
//
// Files dropped from another application onto the page are forwarded to
// the page under the pointer (handleDrag, engine Page.ExternalDrag).

// systemFileDialogs enables the platform's dialogs for windows that do
// not implement platform.FileDialoger themselves (the XDG portal on
// Linux). Tests turn it off so that they never reach a real desktop.
var systemFileDialogs = true

// nativeFileDialogs reports whether the window's file dialogs are the
// system's.
func (b *Browser) nativeFileDialogs() bool {
	if _, ok := b.win.(platform.FileDialoger); ok {
		return true
	}
	return systemFileDialogs && b.win != nil
}

// openMode is the state of an open-file request.
type openMode struct {
	multiple, directory bool
	accept              []string
	origin              string               // requesting document's serialized origin
	reply               func(paths []string) // once, on the UI goroutine
	picked              []string             // selected files (multiple)
}

func (o *openMode) baseTitle() string {
	switch {
	case o.directory:
		return i18n.T("filedialogs.choose_folder", "Choose a folder to upload")
	case o.multiple:
		return i18n.T("filedialogs.choose_files", "Choose files to upload")
	default:
		return i18n.T("filedialogs.choose_file", "Choose a file to upload")
	}
}

func (o *openMode) title() string {
	base := o.baseTitle()
	if host := noticeHost(o.origin); host != "" {
		// Left-elide long hostnames so the registrable domain and action label
		// stay visible in native dialog title bars.
		const maxHostRunes = 64
		if r := []rune(host); len(r) > maxHostRunes {
			host = "…" + string(r[len(r)-(maxHostRunes-1):])
		}
		return host + " — " + base
	}
	return base
}

// titleFit returns the open dialog title with long hostnames left-elided to
// fit within maxW pixels using painter p.
func (o *openMode) titleFit(p *painter, maxW float64) string {
	base := o.baseTitle()
	host := noticeHost(o.origin)
	if host == "" {
		return base
	}
	if p != nil && maxW > 0 {
		suffix := " — " + base
		avail := maxW - p.measure(suffix)
		if avail < 60 {
			avail = 60
		}
		host = elideHostLeft(p, host, avail)
		return host + suffix
	}
	return o.title()
}

// accepts reports whether the browser's open dialog lists file name for
// the input's accept tokens (engine.parseAccept: ".ext", "type/*" or a
// MIME type). Every file is listed for a save dialog (o == nil), a folder
// upload or no accept attribute. A name typed into the field is taken
// whatever its type, like a native dialog's "All files" choice.
func (o *openMode) accepts(name string) bool {
	if o == nil || o.directory || len(o.accept) == 0 {
		return true
	}
	lower := strings.ToLower(name)
	ext := strings.ToLower(filepath.Ext(name))
	t := ""
	if ext != "" {
		t = mimeByExt(ext)
	}
	for _, a := range o.accept {
		switch {
		case strings.HasPrefix(a, "."):
			if strings.HasSuffix(lower, a) {
				return true
			}
		case strings.HasSuffix(a, "/*"):
			if t != "" && strings.HasPrefix(t, a[:len(a)-1]) {
				return true
			}
			for _, e := range acceptExtensions[a] {
				if ext == e {
					return true
				}
			}
		default:
			if t != "" && t == a {
				return true
			}
			if ext != "" {
				for _, e := range extsByMIME(a) {
					if ext == e {
						return true
					}
				}
			}
		}
	}
	return false
}

func (o *openMode) isPicked(path string) bool {
	for _, p := range o.picked {
		if p == path {
			return true
		}
	}
	return false
}

// saveQueued is a file dialog request: a save request (with the format
// choice of "Save page as") or an open request.
type saveQueued struct {
	req  download.SaveRequest
	page *pageSaveChoice
	open *openMode
}

func (q saveQueued) cancel() {
	if q.open != nil {
		q.open.reply(nil)
		return
	}
	q.req.Reply("", false)
}

func (d *saveDialog) cancel() { saveQueued{req: d.req, open: d.open}.cancel() }

// queueDialog shows q now, or after the dialog that is open.
func (b *Browser) queueDialog(q saveQueued) {
	if b.dl.save != nil || b.dl.native {
		if len(b.dl.saveQ) >= 16 {
			q.cancel()
			return
		}
		b.dl.saveQ = append(b.dl.saveQ, q)
		return
	}
	b.startDialog(q)
}

// nextDialog shows the next waiting dialog.
func (b *Browser) nextDialog() {
	if b.dl.save != nil || b.dl.native || len(b.dl.saveQ) == 0 {
		return
	}
	next := b.dl.saveQ[0]
	b.dl.saveQ = b.dl.saveQ[1:]
	b.startDialog(next)
}

// startDialog shows q: the system's dialog when there is one, else the
// browser's own.
func (b *Browser) startDialog(q saveQueued) {
	if b.nativeFileDialogs() {
		b.nativeDialog(q)
		return
	}
	b.browserDialog(q)
}

// browserDialog shows q in the browser's own dialog.
func (b *Browser) browserDialog(q saveQueued) {
	b.openSaveDialog(q.req)
	d := b.dl.save
	if d == nil {
		return
	}
	d.page, d.open = q.page, q.open
	if q.open != nil {
		d.setField(dirField(string(d.field)))
		d.refreshList()
	}
}

// dirField is dir with a trailing separator (the field of an open
// dialog showing that folder).
func dirField(dir string) string {
	if strings.HasSuffix(dir, string(filepath.Separator)) {
		return dir
	}
	return dir + string(filepath.Separator)
}

// nativeDialog shows q in the system's dialog; when that cannot be
// shown, the browser's own dialog is used.
func (b *Browser) nativeDialog(q saveQueued) {
	b.dl.native = true
	done := func(fn func()) {
		b.postUser(func() {
			b.dl.native = false
			fn()
			b.nextDialog()
		})
	}
	if o := q.open; o != nil {
		opts := platform.OpenFileOptions{Title: o.title(), Multiple: o.multiple, Directory: o.directory,
			Filters: acceptFilters(o.accept)}
		platform.OpenFileDialog(b.win, opts, func(paths []string, err error) {
			done(func() {
				if err != nil {
					b.browserDialog(q)
					return
				}
				if !o.multiple && len(paths) > 1 {
					paths = paths[:1]
				}
				o.reply(paths)
			})
		})
		return
	}
	r := q.req
	dir := r.Dir
	if dir == "" {
		dir = download.DefaultDir()
	}
	opts := platform.SaveFileOptions{Dir: dir, Name: r.Name, Filters: saveFilters(r.Name)}
	if q.page != nil {
		opts.Title = i18n.T("filedialogs.save_page", "Save page")
		opts.Filters = pageFormatFilters(q.page.sel)
	}
	platform.SaveFileDialog(b.win, opts, func(path string, err error) {
		done(func() {
			switch {
			case err != nil:
				b.browserDialog(q)
			case path == "" || !filepath.IsAbs(path):
				r.Reply("", false)
			default:
				if q.page != nil {
					q.page.sel = pageFormatFor(path, q.page.sel)
				}
				r.Reply(filepath.Clean(path), true)
			}
		})
	})
}

// saveFilters is the type filter of a save dialog for name: its
// extension, when it has one.
func saveFilters(name string) []platform.FileFilter {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" || len(ext) > 16 || strings.ContainsAny(ext, "*?/\\") {
		return nil
	}
	f := platform.FileFilter{Name: i18n.T("filedialogs.ext_file", "{ext} file", "ext", strings.ToUpper(ext[1:])), Patterns: []string{"*" + ext}}
	if t := mimeByExt(ext); t != "" {
		f.MIME = []string{t}
	}
	return []platform.FileFilter{f}
}

// pageFormatFilters are the "Save page as" formats, the selected one
// first.
func pageFormatFilters(sel int) []platform.FileFilter {
	var out []platform.FileFilter
	for i, f := range savePageFormats {
		ff := platform.FileFilter{Name: f.name(), Patterns: []string{"*" + f.ext}}
		if i == sel {
			out = append([]platform.FileFilter{ff}, out...)
		} else {
			out = append(out, ff)
		}
	}
	return out
}

// pageFormatFor picks the "Save page as" format of a chosen path from
// its extension (sel when it fits or nothing matches).
func pageFormatFor(path string, sel int) int {
	ext := strings.ToLower(filepath.Ext(path))
	if sel >= 0 && sel < len(savePageFormats) && savePageFormats[sel].ext == ext {
		return sel
	}
	for i, f := range savePageFormats {
		if f.ext == ext {
			return i
		}
	}
	return sel
}

// acceptExtensions are common extensions of the accept wildcards, for
// dialogs that filter by name.
var acceptExtensions = map[string][]string{
	"image/*": {".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".bmp", ".svg", ".ico", ".tif", ".tiff", ".heic", ".heif"},
	"audio/*": {".mp3", ".m4a", ".aac", ".ogg", ".oga", ".opus", ".wav", ".flac", ".weba"},
	"video/*": {".mp4", ".m4v", ".webm", ".ogv", ".mov", ".mkv", ".avi"},
}

// acceptFilters builds a dialog's type filter from an input's accept
// tokens (engine.FileChooserRequest.Accept): one choice with every
// pattern and MIME type (backends add "All files").
func acceptFilters(accept []string) []platform.FileFilter {
	if len(accept) == 0 {
		return nil
	}
	var pats, mimes []string
	seen := map[string]bool{}
	addPat := func(p string) {
		if !seen[p] && len(pats) < 128 {
			seen[p] = true
			pats = append(pats, p)
		}
	}
	for _, a := range accept {
		switch {
		case strings.HasPrefix(a, "."):
			addPat("*" + a)
			if t := mimeByExt(a); t != "" {
				mimes = append(mimes, t)
			}
		case acceptExtensions[a] != nil:
			mimes = append(mimes, a)
			for _, e := range acceptExtensions[a] {
				addPat("*" + e)
			}
		default: // a MIME type
			mimes = append(mimes, a)
			for _, e := range extsByMIME(a) {
				addPat("*" + e)
			}
		}
	}
	if len(pats) == 0 && len(mimes) == 0 {
		return nil
	}
	name := i18n.T("filedialogs.accepted", "Accepted files")
	if len(accept) <= 4 {
		name = strings.Join(accept, ", ")
	}
	return []platform.FileFilter{{Name: name, Patterns: pats, MIME: mimes}}
}

// ---------------------------------------------------------------------------
// <input type=file>

// fileChooserConfigure adds the file chooser to a tab's engine config.
func (b *Browser) fileChooserConfigure(t *tab, cfg *engine.Config) {
	cfg.OnChooseFiles = func(r engine.FileChooserRequest) {
		t.postUser(func(b *Browser) { b.chooseFiles(t, r) })
	}
}

// chooseFiles shows a file dialog for r, then reads the chosen files and
// completes r.
func (b *Browser) chooseFiles(t *tab, r engine.FileChooserRequest) {
	if !b.hasTab(t) || t != b.cur() {
		r.Reply(nil)
		return
	}
	if b.fullscreen {
		b.escapeFullscreen()
	}
	o := &openMode{multiple: r.Multiple, directory: r.Directory, accept: r.Accept, origin: r.Origin}
	o.reply = func(paths []string) {
		if len(paths) == 0 {
			r.Reply(nil)
			return
		}
		go func() {
			files, err := engine.LoadChosenFiles(paths, r.Directory)
			if err != nil {
				b.postUser(func() {
					b.showToast(i18n.T("filedialogs.upload_failed", "Could not upload: {err}", "err", clipRunes(cleanDialogText(err.Error(), true), 160)))
				})
				r.Reply(nil)
				return
			}
			r.Reply(files)
		}()
	}
	b.queueDialog(saveQueued{req: download.SaveRequest{Dir: chooserDir()}, open: o})
}

// chooserDir is the folder an open dialog starts in: the home folder.
func chooserDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return download.DefaultDir()
}

// openDialogPick handles a click on a listing entry of the browser's
// open dialog: a folder opens, a file is selected (toggled with
// multiple), a double click on a file opens it.
func (b *Browser) openDialogPick(e saveEntry) {
	d := b.dl.save
	o := d.open
	switch {
	case e.name == "..":
		d.setField(dirField(filepath.Dir(d.listDir)))
	case e.dir:
		d.setField(dirField(filepath.Join(d.listDir, e.name)))
	case o.directory:
		return // files are shown but a folder is chosen
	default:
		path := filepath.Join(d.listDir, e.name)
		double := d.lastPick == e.name && time.Since(d.pickedAt) < 500*time.Millisecond
		d.lastPick, d.pickedAt = e.name, time.Now()
		if o.multiple {
			if double {
				if d.early() {
					return
				}
				if !o.isPicked(path) {
					o.picked = append(o.picked, path)
				}
				b.openDialogAccept()
				return
			}
			if o.isPicked(path) {
				for i, p := range o.picked {
					if p == path {
						o.picked = append(o.picked[:i:i], o.picked[i+1:]...)
						break
					}
				}
			} else if len(o.picked) < 1000 {
				o.picked = append(o.picked, path)
			}
			b.dl.dirty = true
			return
		}
		d.setField(path)
		if double && !d.early() {
			b.openDialogAccept()
			return
		}
	}
	d.refreshList()
	b.dl.dirty = true
}

// openDialogAccept answers the browser's open dialog with the selected
// files or the path in its field.
func (b *Browser) openDialogAccept() {
	d := b.dl.save
	if d == nil {
		return
	}
	o := d.open
	b.dl.dirty = true
	if o.multiple && !o.directory && len(o.picked) > 0 {
		paths := append([]string(nil), o.picked...)
		sort.Strings(paths)
		b.openDialogDone(paths)
		return
	}
	p := strings.TrimSpace(string(d.field))
	if strings.HasPrefix(p, "~"+string(filepath.Separator)) {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	if !filepath.IsAbs(p) {
		d.err = i18n.T("filedialogs.full_path", "Enter a full path, such as {example}", "example", filepath.Join(chooserDir(), "file.txt"))
		return
	}
	p = filepath.Clean(p)
	fi, err := os.Stat(p)
	if err != nil {
		d.err = i18n.T("filedialogs.no_such", "There is no file or folder {path}.", "path", p)
		return
	}
	switch {
	case fi.IsDir() && o.directory:
		b.openDialogDone([]string{p})
	case fi.IsDir():
		d.setField(dirField(p))
		d.refreshList()
	case o.directory:
		d.err = i18n.T("filedialogs.choose_a_folder", "Choose a folder.")
	default:
		b.openDialogDone([]string{p})
	}
}

// openDialogDone closes the browser's open dialog with paths.
func (b *Browser) openDialogDone(paths []string) {
	d := b.dl.save
	b.dl.save = nil
	b.dirtyPg, b.dirtyCh = true, true
	d.open.reply(paths)
	b.nextDialog()
}

// mimeByExt is the MIME type of an extension ("" if unknown).
func mimeByExt(ext string) string {
	t := mime.TypeByExtension(ext)
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	return t
}

// extsByMIME are the known extensions of a MIME type (at most 16).
func extsByMIME(t string) []string {
	exts, _ := mime.ExtensionsByType(t)
	if len(exts) > 16 {
		exts = exts[:16]
	}
	return exts
}

// ---------------------------------------------------------------------------
// Drags from other applications

// extDragUI tracks a drag from another application over the window.
type extDragUI struct {
	tab *tab // the page the drag is over
	in  bool
}

// handleDrag forwards a drag from another application to the page under
// the pointer; drags over the browser's own UI (tab strip, toolbar, a
// dialog) are not delivered (the page sees them leave).
func (b *Browser) handleDrag(e platform.DragEvent) {
	t := b.cur()
	pw, ph := b.pageSize()
	px, py := e.X-b.pageX(), e.Y-b.ch
	over := t != nil && t.dialog == nil && t.print == nil && b.dl.save == nil && !b.popupOpen() &&
		px >= 0 && py >= 0 && px < pw && py < ph
	if e.Kind == platform.DragLeave {
		over = false
	}
	if b.xdrag.tab != nil && b.xdrag.tab != t {
		// the tab changed during the drag: it left the old page
		b.xdrag.tab.page.ExternalDrag(platform.DragEvent{Kind: platform.DragLeave})
		b.xdrag.tab, b.xdrag.in = nil, false
	}
	if !over {
		if b.xdrag.in && t != nil {
			t.page.ExternalDrag(platform.DragEvent{Kind: platform.DragLeave, Mods: e.Mods})
		}
		b.xdrag.in, b.xdrag.tab = false, nil
		return
	}
	e.X, e.Y = px, py
	if !b.xdrag.in {
		b.xdrag.in, b.xdrag.tab = true, t
		if e.Kind == platform.DragOver {
			e.Kind = platform.DragEnter // it entered the page from the UI
		}
	}
	if e.Kind == platform.DragDrop {
		b.xdrag.in, b.xdrag.tab = false, nil
	}
	t.page.ExternalDrag(e)
}
