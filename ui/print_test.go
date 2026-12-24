package ui

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/engine"
	"browser/internal/geom"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

func TestParsePageRanges(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
		ok   bool
	}{
		{"1-5, 8, 11-13", 0, "1-5,8,11-13", true},
		{" 3 ", 5, "3", true},
		{"2-", 5, "2-", true},
		{"-3", 5, "1-3", true},
		{"1,,2", 0, "1,2", true},
		{"5-3", 0, "", false},
		{"0", 0, "", false},
		{"6", 5, "", false},
		{"1-2-3", 0, "", false},
		{"-", 0, "", false},
		{"", 0, "", false},
		{"a", 0, "", false},
		{"99999999999", 0, "", false},
	}
	for _, c := range cases {
		got, err := parsePageRanges(c.in, c.n)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("parsePageRanges(%q, %d) = %q, %v; want %q ok=%v", c.in, c.n, got, err, c.want, c.ok)
		}
	}
	if s := parityRanges(5, 2); s != "2,4" {
		t.Errorf("even of 5 = %q", s)
	}
	if s := parityRanges(5, 1); s != "1,3,5" {
		t.Errorf("odd of 5 = %q", s)
	}
}

func TestSanitizeFileName(t *testing.T) {
	cases := map[string]string{
		"Hello World":            "Hello World",
		"../../etc/passwd":       "_.._etc_passwd",
		`a/b\c:d*e?f"g<h>i|j`:    "a_b_c_d_e_f_g_h_i_j",
		"CON":                    "_CON",
		"com1.txt":               "_com1.txt",
		"trailing dots...  ":     "trailing dots",
		"bidi\u202eexe.pdf":      "bidiexe.pdf",
		"tab\tand\nnewline":      "tab and newline",
		"   ":                    "",
		"\x00\x01ctl":            "ctl",
		"..hidden":               "hidden",
		"Ünïcødé — title":        "Ünïcødé — title",
		strings.Repeat("é", 200): strings.Repeat("é", maxFileNameBytes/2),
	}
	for in, want := range cases {
		if got := sanitizeFileName(in); got != want {
			t.Errorf("sanitizeFileName(%q) = %q, want %q", in, got, want)
		}
	}
	if n := pdfFileName("", "https://example.org/x"); n != "example.org.pdf" {
		t.Errorf("untitled: %q", n)
	}
	if n := pdfFileName("", "about:blank"); n != "document.pdf" {
		t.Errorf("blank: %q", n)
	}
}

func TestWriteUniqueFile(t *testing.T) {
	dir := t.TempDir()
	p1, err := writeUniqueFile(dir, "doc.pdf", []byte("one"))
	if err != nil || filepath.Base(p1) != "doc.pdf" {
		t.Fatal(p1, err)
	}
	p2, err := writeUniqueFile(dir, "doc.pdf", []byte("two"))
	if err != nil || filepath.Base(p2) != "doc (1).pdf" {
		t.Fatal(p2, err)
	}
	if b, _ := os.ReadFile(p1); string(b) != "one" {
		t.Errorf("first file replaced: %q", b)
	}
	sub := filepath.Join(dir, "new", "dir")
	if _, err := writeUniqueFile(sub, "x.pdf", nil); err != nil {
		t.Errorf("missing folder not created: %v", err)
	}
}

func TestPrintThrottle(t *testing.T) {
	b := &Browser{}
	tb := &tab{}
	now := time.Now()
	for i := 0; i < 3; i++ {
		if !b.printAllowed(tb, now) {
			t.Fatalf("print %d refused", i)
		}
	}
	if b.printAllowed(tb, now.Add(100*time.Millisecond)) {
		t.Error("4th print in a row allowed at once")
	}
	if !b.printAllowed(tb, now.Add(1500*time.Millisecond)) {
		t.Error("4th print refused after its delay")
	}
	if !b.printAllowed(tb, now.Add(3*time.Minute)) {
		t.Error("throttle not reset after a pause")
	}
}

func TestLocaleRegion(t *testing.T) {
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_PAPER", "de_DE.UTF-8")
	if r := localeRegion(); r != "DE" || usesLetter() {
		t.Errorf("de_DE: %q letter=%v", r, usesLetter())
	}
	t.Setenv("LC_PAPER", "en_US.UTF-8")
	if !usesLetter() {
		t.Error("en_US does not use Letter")
	}
	if o := defaultPrintOptions(); o.Paper != "Letter" || !o.HeaderFooter || o.Background {
		t.Errorf("defaults %+v", o)
	}
}

// fakePrint is a print backend that renders solid pages.
type fakePrint struct {
	mu       sync.Mutex
	begins   int
	ends     int
	previews []engine.PrintSettings
	pages    int
	pdfErr   error
}

func (f *fakePrint) BeginPrint() { f.mu.Lock(); f.begins++; f.mu.Unlock() }
func (f *fakePrint) EndPrint()   { f.mu.Lock(); f.ends++; f.mu.Unlock() }

func (f *fakePrint) PrintPreview(ctx context.Context, s engine.PrintSettings, scale float64, maxPages int) ([]*image.RGBA, engine.PrintInfo, error) {
	f.mu.Lock()
	f.previews = append(f.previews, s)
	n := f.pages
	f.mu.Unlock()
	w, h := s.PaperWidth, s.PaperHeight
	if s.Landscape {
		w, h = h, w
	}
	sel := []int{}
	if s.PageRanges == "" {
		for i := 0; i < n; i++ {
			sel = append(sel, i)
		}
	} else {
		sel = append(sel, 0, 1)
	}
	var out []*image.RGBA
	for i := range sel {
		if maxPages > 0 && i >= maxPages {
			break
		}
		img := image.NewRGBA(image.Rect(0, 0, int(w*scale), int(h*scale)))
		for p := 0; p < len(img.Pix); p += 4 {
			img.Pix[p], img.Pix[p+1], img.Pix[p+2], img.Pix[p+3] = 255, 255, 255, 255
		}
		// a "text" bar
		for y := img.Rect.Dy() / 8; y < img.Rect.Dy()/8+6 && y < img.Rect.Dy(); y++ {
			for x := img.Rect.Dx() / 8; x < img.Rect.Dx()*7/8; x++ {
				img.SetRGBA(x, y, color.RGBA{60, 60, 60, 255})
			}
		}
		out = append(out, img)
	}
	return out, engine.PrintInfo{Pages: n, Selected: sel, PageWidth: w, PageHeight: h}, nil
}

func (f *fakePrint) PrintToPDF(ctx context.Context, s engine.PrintSettings) ([]byte, engine.PrintInfo, error) {
	if f.pdfErr != nil {
		return nil, engine.PrintInfo{}, f.pdfErr
	}
	return []byte("%PDF-1.7\n% fake\n"), engine.PrintInfo{Pages: f.pages}, nil
}

func (f *fakePrint) last() (engine.PrintSettings, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.previews) == 0 {
		return engine.PrintSettings{}, 0
	}
	return f.previews[len(f.previews)-1], len(f.previews)
}

// onUI runs fn on the browser's UI goroutine and waits.
func printOnUI(b *Browser, fn func()) {
	done := make(chan struct{})
	b.postUser(func() { fn(); close(done) })
	select {
	case <-done:
	case <-time.After(uiWait):
	}
}

// waitShown waits until the print preview shows the pages of its current
// settings: before that, Save and Enter do nothing (printSave).
func (h *printHarness) waitShown(what string) {
	h.t.Helper()
	printWaitFor(h.t, what, func() bool {
		ok := false
		printOnUI(h.b, func() {
			p := h.b.cur().print
			ok = p != nil && len(p.pages) > 0 && !p.loading && p.err == nil
		})
		return ok
	})
}

func printWaitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(uiWait)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// shotDir is where tests save screenshots (PRINT_SHOT_DIR), "" for none.
func printShot(t *testing.T, img *image.RGBA, name string) {
	dir := os.Getenv("PRINT_SHOT_DIR")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Log(err)
		return
	}
	defer f.Close()
	png.Encode(f, img)
}

type printHarness struct {
	t    *testing.T
	b    *Browser
	win  platform.Window
	img  func() *image.RGBA
	inj  func(platform.Event)
	fake *fakePrint
	dir  string
	done chan error
}

func startPrintHarness(t *testing.T, win interface {
	platform.Window
	Inject(platform.Event) error
	Image() *image.RGBA
	Title() string
}, fake *fakePrint) *printHarness {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Quarterly Report: Q3/2026</title><body><h1>Report</h1><p>Hello</p>`))
	}))
	t.Cleanup(srv.Close)
	if fake != nil {
		old := printBackendFor
		printBackendFor = func(*tab) printBackend { return fake }
		t.Cleanup(func() { printBackendFor = old })
	}
	oldPrinters := Printers
	Printers = nil // no system print server in tests
	oldDelay, oldAsk := printActivationDelay, printAskWhere
	printActivationDelay = 0 // tests press Enter right away (sec3_print_test.go covers the delay)
	printAskWhere = false    // saved straight to the downloads folder (printsave_test.go covers the dialog)
	t.Cleanup(func() { printActivationDelay, printAskWhere = oldDelay, oldAsk })
	t.Cleanup(func() { Printers = oldPrinters })
	dir := t.TempDir()
	prefs := profile.DefaultPrefs()
	prefs.DownloadDir = dir
	prof := profile.OpenInMemoryWithPrefs(prefs, nil)
	h := &printHarness{t: t, win: win, fake: fake, dir: dir, done: make(chan error, 1),
		img: win.Image, inj: func(e platform.Event) { win.Inject(e) }}
	started := make(chan *Browser, 1)
	go func() {
		h.done <- run(Config{Window: win, Home: srv.URL + "/", Profile: prof}, func(b *Browser) { started <- b })
	}()
	h.b = <-started
	printWaitFor(t, "title", func() bool { return strings.HasPrefix(win.Title(), "Quarterly Report") })
	return h
}

func (h *printHarness) key(k, text string, m platform.Mods) {
	h.inj(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
	h.inj(platform.KeyEvent{Key: k, Mods: m})
}

func (h *printHarness) click(pt geom.Point) {
	x, y := int(pt.X*h.b.scale), int(pt.Y*h.b.scale)
	h.inj(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.inj(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.inj(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
}

func printCenter(r geom.Rect) geom.Point { return geom.Pt(r.Min.X+r.W()/2, r.Min.Y+r.H()/2) }

// ctlRect returns the rectangle of control id of the open preview.
func (h *printHarness) ctlRect(id string) geom.Rect {
	var r geom.Rect
	deadline := time.Now().Add(3 * time.Second)
	for r.Empty() && time.Now().Before(deadline) {
		printOnUI(h.b, func() {
			if t := h.b.cur(); t != nil && t.print != nil {
				l := h.b.printLayout(t.print)
				if c := l.ctl(id); c != nil {
					r = c.r
				}
			}
		})
		time.Sleep(5 * time.Millisecond)
	}
	if r.Empty() {
		h.t.Fatalf("no control %q", id)
	}
	return r
}

// choose opens select id with the mouse and picks option i.
func (h *printHarness) choose(id string, i int) {
	h.click(printCenter(h.ctlRect(id)))
	var dr geom.Rect
	// injected events and printOnUI race on the UI loop: poll
	deadline := time.Now().Add(3 * time.Second)
	for dr.Empty() && time.Now().Before(deadline) {
		printOnUI(h.b, func() {
			t := h.b.cur()
			if t == nil || t.print == nil {
				return
			}
			l := h.b.printLayout(t.print)
			if c := l.ctl(id); c != nil && t.print.drop == id {
				dr = h.b.dropRect(l, c)
			}
		})
		time.Sleep(5 * time.Millisecond)
	}
	if dr.Empty() {
		h.t.Fatalf("menu of %q not open", id)
	}
	h.click(geom.Pt(dr.Min.X+20, dr.Min.Y+4+(float64(i)+0.5)*printMenuRow))
}

func (h *printHarness) open() bool {
	var open bool
	printOnUI(h.b, func() { open = h.b.cur() != nil && h.b.cur().print != nil })
	return open
}

func (h *printHarness) quit() {
	h.key("q", "q", accelMod())
	select {
	case err := <-h.done:
		if err != nil {
			h.t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		h.t.Fatal("did not quit")
	}
}

func TestPrintPreviewUI(t *testing.T) {
	t.Setenv("LC_ALL", "en_US.UTF-8")
	fake := &fakePrint{pages: 3}
	h := startPrintHarness(t, headless.New(1000, 700), fake)
	defer h.quit()

	h.key("p", "p", accelMod())
	printWaitFor(t, "preview opened", func() bool { _, n := fake.last(); return h.open() && n > 0 })
	s, _ := fake.last()
	if s.PaperWidth != engine.PaperLetterW || s.Landscape || s.Background || !s.HeaderFooter || s.Scale != 1 {
		t.Errorf("default settings %+v", s)
	}
	fake.mu.Lock()
	if fake.begins != 1 {
		t.Errorf("BeginPrint called %d times", fake.begins)
	}
	fake.mu.Unlock()
	// pages drawn in the preview pane, panel on the right
	printWaitFor(t, "preview painted", func() bool {
		var ok bool
		printOnUI(h.b, func() { ok = h.b.cur().print != nil && len(h.b.cur().print.pages) == 3 && !h.b.cur().print.loading })
		return ok
	})
	time.Sleep(100 * time.Millisecond)
	img := h.img()
	if c := img.RGBAAt(10, img.Rect.Dy()-10); c != (color.RGBA{218, 220, 224, 255}) {
		t.Errorf("preview pane pixel %v", c)
	}
	if c := img.RGBAAt(img.Rect.Dx()-10, img.Rect.Dy()/2); c != (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("panel pixel %v", c)
	}
	printShot(t, img, "print-preview.png")

	// the page gets no input while the preview is open
	h.key("Tab", "", 0)

	// landscape and A4 through the menus, background graphics checkbox
	h.choose("layout", 1)
	printWaitFor(t, "landscape", func() bool { s, _ := fake.last(); return s.Landscape })
	h.choose("paper", 2)
	printWaitFor(t, "A4", func() bool { s, _ := fake.last(); return s.PaperWidth == engine.PaperA4W })
	h.click(printCenter(h.ctlRect("bg")).Add(geom.Pt(-h.ctlRect("bg").W()/2+7, 0)))
	printWaitFor(t, "background", func() bool { s, _ := fake.last(); return s.Background })
	// margins none disables headers and footers
	h.choose("margins", 1)
	printWaitFor(t, "no margins", func() bool { s, _ := fake.last(); return s.Margins == engine.MarginsNone && !s.HeaderFooter })
	h.choose("margins", 3)
	printWaitFor(t, "custom margins", func() bool { s, _ := fake.last(); return s.Margins == engine.MarginsCustom && s.MarginTop > 0 })
	// scale 50%
	h.choose("scale", 1)
	h.click(printCenter(h.ctlRect("scalef")))
	h.key("End", "", 0)
	for i := 0; i < 3; i++ {
		h.key("Backspace", "", 0)
	}
	h.key("5", "5", 0)
	h.key("0", "0", 0)
	printWaitFor(t, "scale 50%", func() bool { s, _ := fake.last(); return s.Scale == 0.5 })

	// custom page ranges, with validation
	h.choose("pages", pagesCustom)
	for _, r := range "3-1" {
		h.key(string(r), string(r), 0)
	}
	var msg string
	printWaitFor(t, "range error", func() bool {
		printOnUI(h.b, func() { msg = h.b.cur().print.msg })
		return msg == errPageRange.Error()
	})
	time.Sleep(50 * time.Millisecond)
	printShot(t, h.img(), "print-preview-invalid-range.png")
	h.key("Enter", "", 0) // invalid: nothing is saved
	time.Sleep(100 * time.Millisecond)
	if ents, _ := os.ReadDir(h.dir); len(ents) != 0 {
		t.Fatalf("saved with an invalid range: %v", ents)
	}
	for i := 0; i < 3; i++ {
		h.key("Backspace", "", 0)
	}
	for _, r := range "1-2" {
		h.key(string(r), string(r), 0)
	}
	printWaitFor(t, "range", func() bool { s, _ := fake.last(); return s.PageRanges == "1-2" })
	time.Sleep(100 * time.Millisecond)
	printShot(t, h.img(), "print-preview-custom.png")

	// Enter saves to the downloads folder and closes the preview
	h.waitShown("range previewed")
	h.key("Enter", "", 0)
	want := filepath.Join(h.dir, "Quarterly Report_ Q3_2026.pdf")
	printWaitFor(t, "PDF saved", func() bool { _, err := os.Stat(want); return err == nil && !h.open() })
	if b, _ := os.ReadFile(want); !strings.HasPrefix(string(b), "%PDF") {
		t.Errorf("saved %q", b)
	}
	fake.mu.Lock()
	if fake.ends != 1 {
		t.Errorf("EndPrint called %d times", fake.ends)
	}
	fake.mu.Unlock()
	var toast bool
	printOnUI(h.b, func() { toast = h.b.toastShown() })
	if !toast {
		t.Error("no save notice")
	}
	time.Sleep(100 * time.Millisecond)
	printShot(t, h.img(), "print-saved-toast.png")

	// settings are remembered: landscape A4 again; Esc closes
	h.key("p", "p", accelMod())
	printWaitFor(t, "reopened", func() bool { _, n := fake.last(); return h.open() && n > 0 })
	printWaitFor(t, "sticky settings", func() bool {
		s, _ := fake.last()
		return s.Landscape && s.PaperWidth == engine.PaperA4W && s.Background && s.Scale == 0.5 && s.PageRanges == ""
	})
	h.key("Escape", "", 0)
	printWaitFor(t, "closed", func() bool { return !h.open() })

	// a save error is shown and keeps the preview open
	fake.pdfErr = errors.New("disk on fire")
	h.key("p", "p", accelMod())
	h.waitShown("reopened")
	h.click(printCenter(h.ctlRect("save")))
	printWaitFor(t, "error", func() bool {
		printOnUI(h.b, func() {
			msg = ""
			if p := h.b.cur().print; p != nil {
				msg = p.msg
			}
		})
		return strings.Contains(msg, "disk on fire")
	})
	h.click(printCenter(h.ctlRect("cancel")))
	printWaitFor(t, "cancelled", func() bool { return !h.open() })
	if ents, _ := os.ReadDir(h.dir); len(ents) != 1 {
		t.Errorf("files in downloads: %v", ents)
	}
}

// TestPrintScripted: window.print() (Config.OnPrint) opens the preview,
// throttled when a page keeps calling it.
func TestPrintScripted(t *testing.T) {
	fake := &fakePrint{pages: 1}
	h := startPrintHarness(t, headless.New(800, 600), fake)
	defer h.quit()
	opened := 0
	for i := 0; i < 5; i++ {
		printOnUI(h.b, func() { h.b.openPrint(h.b.cur(), true) })
		if h.open() {
			opened++
		}
		h.key("Escape", "", 0)
		printWaitFor(t, "closed", func() bool { return !h.open() })
	}
	if opened != 3 {
		t.Errorf("window.print() opened %d previews in a row, want 3", opened)
	}
	// Ctrl+P is never throttled
	h.key("p", "p", accelMod())
	printWaitFor(t, "opened by Ctrl+P", h.open)
	// closing the tab drops the preview
	printOnUI(h.b, func() { h.b.newTab("") })
	printOnUI(h.b, func() { h.b.closeTab(0) })
	fake.mu.Lock()
	ends := fake.ends
	fake.mu.Unlock()
	if ends != 4 {
		t.Errorf("EndPrint called %d times, want 4", ends)
	}
}

// TestPrintHiDPI renders the preview at 2x (screenshot).
func TestPrintHiDPI(t *testing.T) {
	fake := &fakePrint{pages: 2}
	win := newFancy(1200, 800, 2)
	h := startPrintHarness(t, win, fake)
	defer h.quit()
	h.key("p", "p", accelMod())
	printWaitFor(t, "preview", func() bool {
		var ok bool
		printOnUI(h.b, func() { p := h.b.cur().print; ok = p != nil && len(p.pages) == 2 && !p.loading })
		return ok
	})
	h.click(printCenter(h.ctlRect("paper")))
	time.Sleep(100 * time.Millisecond)
	printShot(t, win.Image(), "print-preview-2x-menu.png")
	h.key("Escape", "", 0) // closes the menu only
	if !h.open() {
		t.Fatal("Escape in a menu closed the preview")
	}
	h.key("Escape", "", 0)
	printWaitFor(t, "closed", func() bool { return !h.open() })
}

// TestPrintRealEngine prints a real page through the engine (skipped
// while the engine's print pipeline is not available).
func TestPrintRealEngine(t *testing.T) {
	h := startPrintHarness(t, headless.New(1000, 700), nil)
	defer h.quit()
	h.key("p", "p", accelMod())
	var pp *printPreview
	printWaitFor(t, "preview rendered", func() bool {
		var done bool
		printOnUI(h.b, func() {
			pp = h.b.cur().print
			done = pp != nil && !pp.loading
		})
		return done
	})
	var perr error
	var n int
	printOnUI(h.b, func() { perr, n = pp.err, len(pp.pages) })
	if perr != nil && strings.Contains(perr.Error(), "not implemented") {
		h.key("Escape", "", 0)
		t.Skip("engine printing not implemented yet")
	}
	if perr != nil || n == 0 {
		t.Fatalf("preview: %d pages, %v", n, perr)
	}
	time.Sleep(100 * time.Millisecond)
	printShot(t, h.img(), "print-preview-real.png")
	h.key("Enter", "", 0)
	want := filepath.Join(h.dir, "Quarterly Report_ Q3_2026.pdf")
	printWaitFor(t, "PDF saved", func() bool { _, err := os.Stat(want); return err == nil && !h.open() })
	if b, _ := os.ReadFile(want); !strings.HasPrefix(string(b), "%PDF-") {
		t.Errorf("not a PDF: %q", b[:min(len(b), 16)])
	}
}

// TestPrintToPrinter: a printer destination shows Copies, Color and
// Two-sided, and gets the PDF with the job options.
func TestPrintToPrinter(t *testing.T) {
	fake := &fakePrint{pages: 2}
	h := startPrintHarness(t, headless.New(1000, 760), fake)
	defer h.quit()
	got := make(chan PrintJob, 1)
	Printers = func(ctx context.Context) ([]PrintDestination, error) {
		return []PrintDestination{{ID: "ipp:office", Name: "Office laser", MaxCopies: 10, Duplex: true, Color: true,
			Send: func(ctx context.Context, pdf []byte, job PrintJob) error {
				if !strings.HasPrefix(string(pdf), "%PDF") {
					return errors.New("not a PDF")
				}
				got <- job
				return nil
			}}}, nil
	}
	h.key("p", "p", accelMod())
	printWaitFor(t, "printer listed", func() bool {
		var n int
		printOnUI(h.b, func() {
			if p := h.b.cur().print; p != nil {
				n = len(p.dests)
			}
		})
		return n == 2
	})
	h.choose("dest", 1)
	h.click(printCenter(h.ctlRect("copies")))
	h.key("End", "", 0)
	h.key("Backspace", "", 0)
	h.key("3", "3", 0)
	h.choose("color", 1)
	r := h.ctlRect("duplex")
	h.click(geom.Pt(r.Min.X+7, r.Min.Y+12))
	printWaitFor(t, "duplex", func() bool {
		var ok bool
		printOnUI(h.b, func() { p := h.b.cur().print; ok = p != nil && p.twoSided && p.mono })
		return ok
	})
	time.Sleep(50 * time.Millisecond)
	printShot(t, h.img(), "print-printer.png")
	h.waitShown("printer previewed")
	h.key("Enter", "", 0)
	select {
	case job := <-got:
		if job.Copies != 3 || !job.TwoSided || job.Color || job.Title != "Quarterly Report: Q3/2026" {
			t.Errorf("job %+v", job)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("printer got no job")
	}
	printWaitFor(t, "closed", func() bool { return !h.open() })
	if ents, _ := os.ReadDir(h.dir); len(ents) != 0 {
		t.Errorf("printing wrote files: %v", ents)
	}
}
