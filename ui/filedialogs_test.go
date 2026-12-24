package ui

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
)

func init() {
	// never reach a real desktop's file dialogs (the XDG portal) from
	// tests: headless windows get the browser's own dialogs
	systemFileDialogs = false
}

// dialogWin is a headless window with fake system file dialogs.
type dialogWin struct {
	*headless.Window
	mu        sync.Mutex
	opens     []platform.OpenFileOptions
	saves     []platform.SaveFileOptions
	openPaths []string
	savePath  string
	err       error
}

func (w *dialogWin) OpenFileDialog(o platform.OpenFileOptions, reply func([]string, error)) {
	w.mu.Lock()
	w.opens = append(w.opens, o)
	paths, err := w.openPaths, w.err
	w.mu.Unlock()
	go reply(paths, err)
}

func (w *dialogWin) SaveFileDialog(o platform.SaveFileOptions, reply func(string, error)) {
	w.mu.Lock()
	w.saves = append(w.saves, o)
	path, err := w.savePath, w.err
	w.mu.Unlock()
	go reply(path, err)
}

func (w *dialogWin) lastSave() (platform.SaveFileOptions, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.saves) == 0 {
		return platform.SaveFileOptions{}, 0
	}
	return w.saves[len(w.saves)-1], len(w.saves)
}

func (w *dialogWin) lastOpen() (platform.OpenFileOptions, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.opens) == 0 {
		return platform.OpenFileOptions{}, 0
	}
	return w.opens[len(w.opens)-1], len(w.opens)
}

var _ platform.FileDialoger = (*dialogWin)(nil)

// TestPrintSaveNativeDialog: Save as PDF uses the window's save dialog;
// its path is written and marked as from the web; a failing dialog falls
// back to the browser's.
func TestPrintSaveNativeDialog(t *testing.T) {
	var markMu sync.Mutex
	var marked [][2]string
	oldMark := markSavedFromWeb
	markSavedFromWeb = func(path, src string) { markMu.Lock(); marked = append(marked, [2]string{path, src}); markMu.Unlock() }
	t.Cleanup(func() { markSavedFromWeb = oldMark })
	lastMark := func() ([2]string, int) {
		markMu.Lock()
		defer markMu.Unlock()
		if len(marked) == 0 {
			return [2]string{}, 0
		}
		return marked[len(marked)-1], len(marked)
	}
	win := &dialogWin{Window: headless.New(1000, 760)}
	fake := &fakePrint{pages: 1}
	h := startPrintHarness(t, win, fake)
	defer h.quit()
	printAskWhere = true
	out := filepath.Join(t.TempDir(), "chosen.pdf")
	win.mu.Lock()
	win.savePath = out
	win.mu.Unlock()
	h.key("p", "p", accelMod())
	printWaitFor(t, "preview", func() bool { _, n := fake.last(); return h.open() && n > 0 })
	h.waitShown("preview shown")
	h.key("Enter", "", 0)
	printWaitFor(t, "saved", func() bool { _, err := os.Stat(out); return err == nil && !h.open() })
	o, n := win.lastSave()
	if n != 1 || o.Dir != h.dir || !strings.HasSuffix(o.Name, ".pdf") || len(o.Filters) != 1 || o.Filters[0].Patterns[0] != "*.pdf" {
		t.Errorf("save options = %+v (%d calls)", o, n)
	}
	if m, n := lastMark(); n != 1 || m[0] != out || !strings.HasPrefix(m[1], "http://") {
		t.Errorf("mark of the web = %q (%d calls)", m, n)
	}
	var native bool
	printOnUI(h.b, func() { native = h.b.dl.native || h.b.dl.save != nil })
	if native {
		t.Error("a dialog is still open")
	}
	// no system dialog: the browser's own
	win.mu.Lock()
	win.err = platform.ErrNoFileDialog
	win.mu.Unlock()
	_, before := fake.last()
	h.key("p", "p", accelMod())
	printWaitFor(t, "preview", func() bool { _, n := fake.last(); return h.open() && n > before })
	h.waitShown("preview shown again")
	h.key("Enter", "", 0)
	printWaitFor(t, "browser dialog", func() bool {
		var ok bool
		printOnUI(h.b, func() { ok = h.b.dl.save != nil && !h.b.dl.native })
		return ok
	})
	var field string
	printOnUI(h.b, func() { field = string(h.b.dl.save.field) })
	h.key("Enter", "", 0) // a fresh name in the downloads folder
	printWaitFor(t, "saved by the browser dialog", func() bool { _, err := os.Stat(field); return err == nil && !h.open() })
	if m, n := lastMark(); n != 2 || m[0] != field || !strings.HasPrefix(m[1], "http://") {
		t.Errorf("mark of the web = %q (%d calls)", m, n)
	}
}

// TestFileChooserNative: an input's chooser uses the window's open
// dialog with filters from accept; the files are read and returned.
func TestFileChooserNative(t *testing.T) {
	win := &dialogWin{Window: headless.New(1000, 760)}
	h := startPrintHarness(t, win, nil)
	defer h.quit()
	dir := t.TempDir()
	a, c := filepath.Join(dir, "a.pdf"), filepath.Join(dir, "c.png")
	os.WriteFile(a, []byte("%PDF-1"), 0o644)
	os.WriteFile(c, []byte("png"), 0o644)
	win.mu.Lock()
	win.openPaths = []string{a, c}
	win.mu.Unlock()
	got := make(chan []engine.ChosenFile, 1)
	req := engine.FileChooserRequest{Multiple: true, Accept: []string{".pdf", "image/*"},
		Reply: func(f []engine.ChosenFile) { got <- f }}
	printOnUI(h.b, func() { h.b.chooseFiles(h.b.cur(), req) })
	var files []engine.ChosenFile
	select {
	case files = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("no reply")
	}
	if len(files) != 2 || files[0].Name != "a.pdf" || files[0].Type != "application/pdf" || string(files[1].Data) != "png" {
		t.Errorf("files = %+v", files)
	}
	o, _ := win.lastOpen()
	if !o.Multiple || o.Directory || len(o.Filters) != 1 {
		t.Fatalf("open options = %+v", o)
	}
	f := o.Filters[0]
	if f.Patterns[0] != "*.pdf" || !contains(f.Patterns, "*.png") || !contains(f.MIME, "image/*") || !contains(f.MIME, "application/pdf") {
		t.Errorf("filter = %+v", f)
	}
	// cancelled
	win.mu.Lock()
	win.openPaths = nil
	win.mu.Unlock()
	req.Multiple = false
	printOnUI(h.b, func() { h.b.chooseFiles(h.b.cur(), req) })
	select {
	case files = <-got:
		if files != nil {
			t.Errorf("cancel gave %+v", files)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no reply to the cancel")
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestFileChooserFallback: without system dialogs the browser's open
// dialog picks files (one, several, a folder).
func TestFileChooserFallback(t *testing.T) {
	h := startPrintHarness(t, headless.New(1000, 760), nil)
	defer h.quit()
	dir := t.TempDir()
	a, c := filepath.Join(dir, "a.txt"), filepath.Join(dir, "c.txt")
	os.WriteFile(a, []byte("A"), 0o644)
	os.WriteFile(c, []byte("C"), 0o644)
	got := make(chan []engine.ChosenFile, 4)
	open := func(multiple, directory bool) {
		req := engine.FileChooserRequest{Multiple: multiple, Directory: directory, Reply: func(f []engine.ChosenFile) { got <- f }}
		printOnUI(h.b, func() { h.b.chooseFiles(h.b.cur(), req) })
	}
	wait := func() []engine.ChosenFile {
		select {
		case f := <-got:
			return f
		case <-time.After(10 * time.Second):
			t.Fatal("no reply")
			return nil
		}
	}
	// a single file typed into the field
	open(false, false)
	printOnUI(h.b, func() {
		d := h.b.dl.save
		if d == nil || d.open == nil || !strings.HasSuffix(string(d.field), string(filepath.Separator)) {
			t.Errorf("open dialog = %+v", d)
			return
		}
		d.setField(a)
		h.b.saveDialogAccept()
	})
	if f := wait(); len(f) != 1 || f[0].Name != "a.txt" || string(f[0].Data) != "A" {
		t.Errorf("single = %+v", f)
	}
	// several files picked in the listing
	open(true, false)
	printOnUI(h.b, func() {
		d := h.b.dl.save
		d.setField(dirField(dir))
		d.refreshList()
		for _, e := range d.entries {
			if !e.dir {
				h.b.saveDialogPick(e)
			}
		}
		h.b.saveDialogAccept()
	})
	if f := wait(); len(f) != 2 || f[0].Name != "a.txt" || f[1].Name != "c.txt" {
		t.Errorf("multiple = %+v", f)
	}
	// a folder
	open(false, true)
	printOnUI(h.b, func() {
		d := h.b.dl.save
		d.setField(dirField(dir))
		h.b.saveDialogAccept()
	})
	if f := wait(); len(f) != 2 || f[0].RelativePath != filepath.Base(dir)+"/a.txt" {
		t.Errorf("folder = %+v", f)
	}
	// Escape cancels
	open(false, false)
	h.key("Escape", "", 0)
	if f := wait(); f != nil {
		t.Errorf("cancel = %+v", f)
	}
}

func TestAcceptFilters(t *testing.T) {
	if f := acceptFilters(nil); f != nil {
		t.Errorf("no accept = %+v", f)
	}
	f := acceptFilters([]string{"text/csv", ".json"})
	if len(f) != 1 || f[0].Name != "text/csv, .json" || !contains(f[0].Patterns, "*.json") || !contains(f[0].MIME, "text/csv") {
		t.Errorf("filters = %+v", f)
	}
	if got := pageFormatFor("/x/a.MHTML", 0); got != 1 {
		t.Errorf("pageFormatFor mhtml = %d", got)
	}
	if got := pageFormatFor("/x/a.html", 2); got != 2 {
		t.Errorf("pageFormatFor html keeps HTML only = %d", got)
	}
	if got := saveFilters("report.pdf"); len(got) != 1 || !reflect.DeepEqual(got[0].Patterns, []string{"*.pdf"}) {
		t.Errorf("saveFilters = %+v", got)
	}
}

// TestExternalDragRouting: drags over the page are forwarded, over the
// chrome they leave the page.
func TestExternalDragRouting(t *testing.T) {
	h := startPrintHarness(t, headless.New(1000, 760), nil)
	defer h.quit()
	state := func() (bool, bool) {
		var in, tab bool
		printOnUI(h.b, func() { in, tab = h.b.xdrag.in, h.b.xdrag.tab != nil })
		return in, tab
	}
	// handled on the ui goroutine in order (window events and posted
	// functions arrive on different channels)
	send := func(e platform.DragEvent) { printOnUI(h.b, func() { h.b.handle(e) }) }
	send(platform.DragEvent{Kind: platform.DragEnter, X: 10, Y: 5, HasFiles: true}) // the tab strip
	if in, _ := state(); in {
		t.Error("drag over the chrome went to the page")
	}
	send(platform.DragEvent{Kind: platform.DragOver, X: 300, Y: 400, HasFiles: true})
	if in, tab := state(); !in || !tab {
		t.Error("drag over the page not forwarded")
	}
	send(platform.DragEvent{Kind: platform.DragOver, X: 300, Y: 5, HasFiles: true})
	if in, _ := state(); in {
		t.Error("drag back over the chrome still in the page")
	}
	send(platform.DragEvent{Kind: platform.DragOver, X: 300, Y: 400, HasFiles: true})
	send(platform.DragEvent{Kind: platform.DragDrop, X: 300, Y: 400, Files: []string{"/nonexistent/x"}})
	if in, _ := state(); in {
		t.Error("drop did not end the drag")
	}
}
