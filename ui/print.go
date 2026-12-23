package ui

// Print preview (Ctrl+P, window.print()).
//
// A tab-modal overlay drawn by us over the page area, like Chromium's:
// page previews on the left (engine.Page.PrintPreview, rendered off the
// UI goroutine, debounced, stale renders dropped), the settings on the
// right (destination, pages, layout, paper size, margins, scale,
// headers and footers, background graphics) and Save / Cancel. The
// engine print session (beforeprint/afterprint) spans the time the
// preview is open. "Save as PDF" writes engine.Page.PrintToPDF to the
// downloads folder (printfile.go); printers plug into the destination
// list through Printers. The layout, painting and input handling of the
// overlay are in printdraw.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"browser/engine"
)

// PrintDestination is a print target listed in the preview's
// Destination menu besides "Save as PDF".
type PrintDestination struct {
	ID   string // stable identifier (remembered as the last destination)
	Name string // shown in the menu
	// Send prints the PDF document. It runs off the UI goroutine.
	Send func(ctx context.Context, pdf []byte, job PrintJob) error
	// Capabilities shown as settings when the destination is selected.
	MaxCopies int  // 0: unknown (99 allowed)
	Duplex    bool // two-sided printing
	Color     bool // color printing (else no Color setting)
}

// PrintJob are the job options of a printer destination (the page
// settings are already applied to the PDF by the engine).
type PrintJob struct {
	Title    string
	Copies   int
	TwoSided bool
	Color    bool
	Settings engine.PrintSettings
}

// Printers, if set (printer integration, e.g. IPP/CUPS), lists the
// printers offered by the print preview. It is called off the UI
// goroutine each time the preview opens, with a short timeout.
var Printers func(ctx context.Context) ([]PrintDestination, error)

// printBackend is what the print preview needs of an engine page.
type printBackend interface {
	BeginPrint()
	EndPrint()
	PrintPreview(ctx context.Context, s engine.PrintSettings, scale float64, maxPages int) ([]*image.RGBA, engine.PrintInfo, error)
	PrintToPDF(ctx context.Context, s engine.PrintSettings) ([]byte, engine.PrintInfo, error)
}

// printBackendFor returns the print backend of a tab (tests replace it).
var printBackendFor = func(t *tab) printBackend { return t.page }

// printSaved, if set (downloads list), is told about every PDF the
// print preview saved.
var printSaved func(b *Browser, path string, size int64)

const (
	printDestPDF        = "pdf"
	printFirstPages     = 30  // pages rendered by the first preview
	printMorePages      = 30  // pages added when the preview is scrolled to the end
	printMaxPages       = 500 // previewed pages at most
	printDebounce       = 300 * time.Millisecond
	printRenderTimeout  = 60 * time.Second
	printSaveTimeout    = 120 * time.Second
	printPrinterTimeout = 5 * time.Second
	printRangeMax       = 256 // runes in the custom page range field
	printToastTime      = 4 * time.Second
	printMaxDests       = 64
)

// printActivationDelay protects the preview's default action (Save /
// Print) from input that was meant for the page: like Chromium's
// InputEventActivationProtector (500 ms, used for its browser dialogs),
// an activation sooner than this after the preview opened or its
// destination changed is ignored, and an ignored attempt restarts the
// interval (a held or hammered Enter key never prints). PS-3 of security
// review 3. Tests set it to 0.
var printActivationDelay = 500 * time.Millisecond

// protectPrint (re)starts the activation protection of pp.
func (pp *printPreview) protectPrint(now time.Time) {
	pp.protectUntil = now.Add(printActivationDelay)
}

// printActivationAllowed reports whether input may activate Save now;
// a refused attempt extends the protection.
func (pp *printPreview) printActivationAllowed(now time.Time) bool {
	if now.Before(pp.protectUntil) {
		pp.protectPrint(now)
		return false
	}
	return true
}

// paperSize is a paper size of the Paper size menu (portrait, CSS px).
type paperSize struct {
	name string
	w, h float64
}

var paperSizes = []paperSize{
	{"Letter", engine.PaperLetterW, engine.PaperLetterH},
	{"Legal", engine.PaperLegalW, engine.PaperLegalH},
	{"A4", engine.PaperA4W, engine.PaperA4H},
	{"A3", engine.PaperA3W, engine.PaperA3H},
	{"A5", engine.PaperA5W, engine.PaperA5H},
}

// letterRegions use US paper sizes (and inches for custom margins).
var letterRegions = map[string]bool{"US": true, "CA": true, "MX": true, "CL": true, "CO": true, "CR": true,
	"DO": true, "GT": true, "PA": true, "PH": true, "PR": true, "SV": true, "VE": true, "BZ": true}

// localeRegion returns the region of the user's locale ("US" for
// en_US.UTF-8), "" if unknown.
func localeRegion() string {
	for _, k := range []string{"LC_ALL", "LC_PAPER", "LANG"} {
		v := os.Getenv(k)
		if v == "" {
			continue
		}
		if i := strings.IndexAny(v, ".@"); i >= 0 {
			v = v[:i]
		}
		if i := strings.IndexAny(v, "_-"); i >= 0 && len(v)-i-1 == 2 {
			return strings.ToUpper(v[i+1:])
		}
		if v == "C" || v == "POSIX" {
			return ""
		}
	}
	return ""
}

// usesLetter reports whether the locale uses US paper and inches.
func usesLetter() bool {
	r := localeRegion()
	if r == "" {
		// unknown (C locale, Windows/macOS without LANG): Chromium's
		// printToPDF default
		return true
	}
	return letterRegions[r]
}

// printOptions are the sticky print settings (remembered in the
// profile's prefs as the "print" section; private profiles keep them in
// memory).
type printOptions struct {
	Dest         string     `json:"dest,omitempty"`
	Landscape    bool       `json:"landscape,omitempty"`
	Paper        string     `json:"paper,omitempty"`
	Margins      int        `json:"margins,omitempty"`
	Custom       [4]float64 `json:"custom,omitempty"` // top, right, bottom, left in CSS px
	ScalePct     int        `json:"scale,omitempty"`  // 0: default (100%)
	HeaderFooter bool       `json:"headerFooter"`
	Background   bool       `json:"background,omitempty"`
}

func defaultPrintOptions() printOptions {
	o := printOptions{Dest: printDestPDF, Paper: "A4", HeaderFooter: true}
	if usesLetter() {
		o.Paper = "Letter"
	}
	d := 0.4 * 96
	o.Custom = [4]float64{d, d, d, d}
	return o
}

const prefsPrintKey = "print"

func (b *Browser) loadPrintOptions() printOptions {
	o := defaultPrintOptions()
	if b.prof == nil || b.prof.Prefs() == nil {
		return o
	}
	raw := b.prof.Prefs().Extra(prefsPrintKey)
	if len(raw) == 0 {
		return o
	}
	var v printOptions
	if json.Unmarshal(raw, &v) != nil {
		return o
	}
	if paperIndex(v.Paper) < 0 {
		v.Paper = o.Paper
	}
	if v.Margins < 0 || v.Margins > int(engine.MarginsCustom) {
		v.Margins = 0
	}
	for i, m := range v.Custom {
		if !(m >= 0 && m <= 4*96) {
			v.Custom[i] = o.Custom[i]
		}
	}
	if v.ScalePct != 0 && (v.ScalePct < 10 || v.ScalePct > 200) {
		v.ScalePct = 0
	}
	if len(v.Dest) > 256 {
		v.Dest = printDestPDF
	}
	return v
}

func (b *Browser) savePrintOptions(o printOptions) {
	if b.prof == nil || b.prof.Prefs() == nil {
		return
	}
	if raw, err := json.Marshal(o); err == nil {
		_ = b.prof.Prefs().SetExtra(prefsPrintKey, raw)
	}
}

func paperIndex(name string) int {
	for i, p := range paperSizes {
		if p.name == name {
			return i
		}
	}
	return -1
}

// Pages menu entries.
const (
	pagesAll = iota
	pagesOdd
	pagesEven
	pagesCustom
)

// printField is a one-line text field of the settings panel.
type printField struct {
	r     []rune
	caret int
	max   int
	allow func(rune) bool
}

func (f *printField) set(s string) {
	f.r = []rune(s)
	if f.max > 0 && len(f.r) > f.max {
		f.r = f.r[:f.max]
	}
	f.caret = len(f.r)
}

func (f *printField) String() string { return string(f.r) }

func (f *printField) insert(s string) bool {
	changed := false
	for _, c := range s {
		if c < 0x20 || c == 0x7f || (f.allow != nil && !f.allow(c)) {
			continue
		}
		if f.max > 0 && len(f.r) >= f.max {
			break
		}
		f.r = append(f.r[:f.caret], append([]rune{c}, f.r[f.caret:]...)...)
		f.caret++
		changed = true
	}
	return changed
}

func numberRune(c rune) bool { return c >= '0' && c <= '9' || c == '.' || c == ',' }
func rangeRune(c rune) bool  { return c >= '0' && c <= '9' || c == '-' || c == ',' || c == ' ' }

// printPreview is the print preview of one tab.
type printPreview struct {
	opts      printOptions
	pagesMode int
	ranges    printField
	scaleF    printField
	marg      [4]printField // top, right, bottom, left (inches or mm, see inches)
	inches    bool
	dests     []PrintDestination // [0] is Save as PDF
	destIdx   int
	copies    printField
	twoSided  bool
	mono      bool
	scripted  bool // opened by window.print()

	// protectUntil: Save is not activated by input before this time
	// (printActivationAllowed)
	protectUntil time.Time

	// input state (printdraw.go)
	focus     string // focused control id
	drop      string // control whose menu is open
	dropHover int
	pressed   string
	scroll    float64 // preview pane scroll, chrome px

	// rendering
	gen     uint64
	timer   *time.Timer
	cancel  context.CancelFunc
	pages   []*image.RGBA
	info    engine.PrintInfo
	err     error
	loading bool
	want    int // pages asked of the engine

	saving bool
	msg    string // error shown above the buttons
}

// printUI is the print state of the browser shared by its tabs.
type printUI struct {
	toast      string
	toastUntil time.Time
	throttle   map[*tab]*printThrottle
}

// printThrottle limits window.print() dialogs a page can open in a row
// (Chromium's ScriptedPrintThrottler): three freely, then with a delay
// doubling up to 32 s.
type printThrottle struct {
	count int
	last  time.Time
}

func (b *Browser) printAllowed(t *tab, now time.Time) bool {
	if b.printUI.throttle == nil {
		b.printUI.throttle = map[*tab]*printThrottle{}
	}
	th := b.printUI.throttle[t]
	if th == nil {
		th = &printThrottle{}
		b.printUI.throttle[t] = th
	}
	if now.Sub(th.last) > 60*time.Second {
		th.count = 0
	}
	if th.count >= 3 {
		wait := time.Duration(math.Min(32, math.Pow(2, float64(th.count-3)))) * time.Second
		if now.Sub(th.last) < wait {
			return false
		}
	}
	th.count++
	th.last = now
	return true
}

// openPrint opens the print preview of t (scripted: window.print()).
func (b *Browser) openPrint(t *tab, scripted bool) {
	if t == nil || !b.hasTab(t) || t.print != nil {
		return
	}
	if scripted && !b.printAllowed(t, time.Now()) {
		return
	}
	if b.popupOpen() {
		b.closePopup()
	}
	if b.addrFocus && b.cur() == t {
		b.blurAddress()
	}
	pp := &printPreview{opts: b.loadPrintOptions(), scripted: scripted, want: printFirstPages, inches: usesLetter()}
	pp.dests = []PrintDestination{{ID: printDestPDF, Name: "Save as PDF"}}
	pp.ranges = printField{max: printRangeMax, allow: rangeRune}
	pp.copies = printField{max: 3, allow: func(c rune) bool { return c >= '0' && c <= '9' }}
	pp.copies.set("1")
	pp.scaleF = printField{max: 3, allow: func(c rune) bool { return c >= '0' && c <= '9' }}
	for i := range pp.marg {
		pp.marg[i] = printField{max: 6, allow: numberRune}
		pp.marg[i].set(pp.formatMargin(pp.opts.Custom[i]))
	}
	if pp.opts.ScalePct != 0 {
		pp.scaleF.set(strconv.Itoa(pp.opts.ScalePct))
	} else {
		pp.scaleF.set("100")
	}
	pp.focus = "save"
	pp.protectPrint(time.Now())
	t.print = pp
	printBackendFor(t).BeginPrint()
	if Printers != nil {
		list := Printers
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), printPrinterTimeout)
			defer cancel()
			ds, err := list(ctx)
			if err != nil || len(ds) == 0 {
				return
			}
			b.postUser(func() {
				if t.print != pp {
					return
				}
				for _, d := range ds {
					if len(pp.dests) >= printMaxDests {
						break
					}
					if d.Send == nil || d.ID == "" || d.ID == printDestPDF {
						continue
					}
					d.Name = clipRunes(cleanDialogText(d.Name, true), 80)
					pp.dests = append(pp.dests, d)
					if d.ID == pp.opts.Dest {
						pp.destIdx = len(pp.dests) - 1
						pp.protectPrint(time.Now()) // the destination just changed
					}
				}
				b.printDirty(t)
			})
		}()
	}
	b.schedulePrintRender(t, 0)
	b.printDirty(t)
}

// closePrint closes t's print preview (ends the print session).
func (b *Browser) closePrint(t *tab) {
	if t == nil || t.print == nil {
		return
	}
	pp := t.print
	t.print = nil
	pp.gen++
	if pp.timer != nil {
		pp.timer.Stop()
	}
	if pp.cancel != nil {
		pp.cancel()
	}
	pp.pages = nil
	printBackendFor(t).EndPrint()
	if b.cur() == t {
		b.dirtyPg = true
	}
}

func (b *Browser) printDirty(t *tab) {
	if b.cur() == t {
		b.dirtyPg = true
	}
}

// paper returns the selected paper size, oriented (CSS px).
func (pp *printPreview) paper() (w, h float64) {
	i := paperIndex(pp.opts.Paper)
	if i < 0 {
		i = 0
	}
	w, h = paperSizes[i].w, paperSizes[i].h
	if pp.opts.Landscape {
		w, h = h, w
	}
	return
}

// formatMargin formats a margin (CSS px) in the field unit.
func (pp *printPreview) formatMargin(px float64) string {
	v := px / 96 * 25.4
	if pp.inches {
		v = px / 96
		return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	}
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

// parseMargin parses a margin field into CSS px.
func (pp *printPreview) parseMargin(s string) (float64, bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", ".")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || !(v >= 0) {
		return 0, false
	}
	if pp.inches {
		v *= 96
	} else {
		v = v / 25.4 * 96
	}
	if v > 4*96 {
		return 0, false
	}
	return v, true
}

var errPageRange = errors.New("Invalid page range, use e.g. 1-5, 8, 11-13")

// parsePageRanges validates a custom page range ("1-5, 8, 11-") against
// n pages (0: unknown) and returns it normalized for engine.PrintSettings.
func parsePageRanges(s string, n int) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errPageRange
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi := part, part
		if i := strings.IndexByte(part, '-'); i >= 0 {
			lo, hi = strings.TrimSpace(part[:i]), strings.TrimSpace(part[i+1:])
			if strings.IndexByte(hi, '-') >= 0 || lo == "" && hi == "" {
				return "", errPageRange
			}
		}
		a, b := 1, 0 // b == 0: to the end
		var err error
		if lo != "" {
			if a, err = strconv.Atoi(lo); err != nil || a < 1 || a > 1e6 {
				return "", errPageRange
			}
		}
		if hi != "" {
			if b, err = strconv.Atoi(hi); err != nil || b < 1 || b > 1e6 || b < a {
				return "", errPageRange
			}
		}
		if n > 0 && (a > n || b > n) {
			return "", errPageRange
		}
		switch {
		case lo == hi:
			out = append(out, strconv.Itoa(a))
		case b == 0:
			out = append(out, strconv.Itoa(a)+"-")
		default:
			out = append(out, strconv.Itoa(a)+"-"+strconv.Itoa(b))
		}
	}
	if len(out) == 0 {
		return "", errPageRange
	}
	return strings.Join(out, ","), nil
}

// parityRanges selects the odd (first=1) or even (first=2) pages of n.
func parityRanges(n, first int) string {
	if n <= 0 || n > 100000 {
		n = 100000
	}
	var sb strings.Builder
	for i := first; i <= n; i += 2 {
		if sb.Len() > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.Itoa(i))
	}
	if sb.Len() == 0 {
		return "1" // even pages of a single page: none; print the first
	}
	return sb.String()
}

// settings builds the engine settings from the panel; an error names
// the invalid field.
func (pp *printPreview) settings() (engine.PrintSettings, error) {
	var s engine.PrintSettings
	i := paperIndex(pp.opts.Paper)
	if i < 0 {
		i = 0
	}
	s.PaperWidth, s.PaperHeight = paperSizes[i].w, paperSizes[i].h
	s.Landscape = pp.opts.Landscape
	s.Margins = engine.MarginsType(pp.opts.Margins)
	if s.Margins == engine.MarginsCustom {
		var m [4]float64
		for k := range pp.marg {
			v, ok := pp.parseMargin(pp.marg[k].String())
			if !ok {
				return s, errors.New("Invalid margin")
			}
			m[k] = v
		}
		pw, ph := pp.paper()
		if m[1]+m[3] >= pw-48 || m[0]+m[2] >= ph-48 {
			return s, errors.New("Margins are too large for the paper")
		}
		pp.opts.Custom = m
		s.MarginTop, s.MarginRight, s.MarginBottom, s.MarginLeft = m[0], m[1], m[2], m[3]
	}
	s.Scale = 1
	if pp.opts.ScalePct != 0 {
		v, err := strconv.Atoi(pp.scaleF.String())
		if err != nil || v < 10 || v > 200 {
			return s, errors.New("Scale must be a number between 10 and 200")
		}
		pp.opts.ScalePct = v
		s.Scale = float64(v) / 100
	}
	if pp.destIdx > 0 && pp.destIdx < len(pp.dests) {
		d := pp.dests[pp.destIdx]
		v, err := strconv.Atoi(pp.copies.String())
		maxc := d.MaxCopies
		if maxc <= 0 || maxc > 999 {
			maxc = 99
		}
		if err != nil || v < 1 || v > maxc {
			return s, fmt.Errorf("Copies must be a number between 1 and %d", maxc)
		}
	}
	// Chromium's dialog honors an @page size
	s.PreferCSSPageSize = true
	s.Background = pp.opts.Background
	s.HeaderFooter = pp.opts.HeaderFooter && s.Margins != engine.MarginsNone
	switch pp.pagesMode {
	case pagesOdd:
		s.PageRanges = parityRanges(pp.info.Pages, 1)
	case pagesEven:
		s.PageRanges = parityRanges(pp.info.Pages, 2)
	case pagesCustom:
		r, err := parsePageRanges(pp.ranges.String(), pp.info.Pages)
		if err != nil {
			return s, err
		}
		s.PageRanges = r
	}
	return s, nil
}

// settingsChanged re-renders the preview after a setting changed.
func (b *Browser) settingsChanged(t *tab, debounce bool) {
	pp := t.print
	if pp == nil {
		return
	}
	pp.msg = ""
	pp.want = printFirstPages
	d := time.Duration(0)
	if debounce {
		d = printDebounce
	}
	b.schedulePrintRender(t, d)
	b.printDirty(t)
}

// schedulePrintRender starts a preview render after delay; any render
// scheduled or running before is dropped.
func (b *Browser) schedulePrintRender(t *tab, delay time.Duration) {
	pp := t.print
	if pp == nil {
		return
	}
	pp.gen++
	gen := pp.gen
	if pp.timer != nil {
		pp.timer.Stop()
	}
	if _, err := pp.settings(); err != nil {
		pp.msg = err.Error()
		pp.loading = false
		return
	}
	pp.loading = true
	if delay <= 0 {
		b.startPrintRender(t, gen)
		return
	}
	pp.timer = time.AfterFunc(delay, func() { b.postUser(func() { b.startPrintRender(t, gen) }) })
}

// printThumbW is the preview page width in chrome px for a pane width.
func printThumbW(paneW float64) float64 {
	return math.Max(60, math.Min(paneW-64, 560))
}

func (b *Browser) startPrintRender(t *tab, gen uint64) {
	pp := t.print
	if pp == nil || pp.gen != gen || !b.hasTab(t) {
		return
	}
	s, err := pp.settings()
	if err != nil {
		pp.msg, pp.loading = err.Error(), false
		b.printDirty(t)
		return
	}
	if pp.cancel != nil {
		pp.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), printRenderTimeout)
	pp.cancel = cancel
	l := b.printLayout(pp)
	pw, _ := pp.paper()
	if pp.info.PageWidth > pw {
		// the page size of the last render (an @page size wins over the
		// paper; PS-4 of security review 3: a 50in @page size must not
		// get a 50in-wide thumbnail bitmap)
		pw = pp.info.PageWidth
	}
	// device px per CSS px so a page is printThumbW chrome px wide
	scale := printThumbW(l.pane.W()) * b.scale / pw
	scale = math.Max(0.05, math.Min(scale, 2))
	want := min(pp.want, printMaxPages)
	page := printBackendFor(t)
	go func() {
		imgs, info, err := page.PrintPreview(ctx, s, scale, want)
		cancel()
		b.postUser(func() {
			if t.print != pp || pp.gen != gen {
				return
			}
			if errors.Is(err, engine.ErrPrintDocumentChanged) {
				// the page navigated: the preview no longer shows it
				// (Chromium closes print preview when the page navigates)
				b.closePrint(t)
				return
			}
			pp.loading = false
			pp.err = err
			if err == nil {
				pp.pages, pp.info = imgs, info
			}
			if pp.pagesMode == pagesCustom && err == nil {
				// a range beyond the page count shows its error now
				if _, rerr := parsePageRanges(pp.ranges.String(), info.Pages); rerr != nil {
					pp.msg = rerr.Error()
				}
			}
			b.printDirty(t)
		})
	}()
}

// printTotal is the number of pages that will be printed (known after
// the first render).
func (pp *printPreview) printTotal() int {
	if len(pp.info.Selected) > 0 {
		return len(pp.info.Selected)
	}
	return len(pp.pages)
}

// maybeMorePages renders more pages when the preview is scrolled near
// the end of what was rendered.
func (b *Browser) maybeMorePages(t *tab, contentH, viewH float64) {
	pp := t.print
	if pp == nil || pp.loading || pp.err != nil || len(pp.pages) >= pp.printTotal() || len(pp.pages) < pp.want ||
		pp.want >= printMaxPages {
		return
	}
	if pp.scroll+viewH < contentH-viewH {
		return
	}
	pp.want = min(pp.want+printMorePages, printMaxPages)
	b.schedulePrintRender(t, 0)
}

// printSave prints with the current settings: Save as PDF writes the
// file to the downloads folder, a printer gets the PDF.
func (b *Browser) printSave(t *tab) {
	pp := t.print
	if pp == nil || pp.saving {
		return
	}
	if !pp.printActivationAllowed(time.Now()) {
		return
	}
	if pp.loading || pp.err != nil || len(pp.pages) == 0 {
		// as in Chromium, Print is not available until the preview of
		// the current settings is shown: what is printed is what was
		// previewed (PS-2 of security review 3)
		return
	}
	s, err := pp.settings()
	if err != nil {
		pp.msg = err.Error()
		b.printDirty(t)
		return
	}
	// print the previewed job, not the document as it is now
	s.PreviewJob = pp.info.PreviewJob
	pp.saving, pp.msg = true, ""
	dest := pp.dests[min(pp.destIdx, len(pp.dests)-1)]
	pp.opts.Dest = dest.ID
	// the title and URL of the previewed document (what is printed)
	rawTitle, rawURL := t.title, t.url
	if pp.info.PreviewJob != 0 {
		rawTitle, rawURL = clipRunes(pp.info.Title, maxTitleDisplay), pp.info.URL
	}
	title := cleanDialogText(rawTitle, true)
	name := pdfFileName(title, rawURL)
	dir := b.downloadDir()
	page := printBackendFor(t)
	copies, twoSided, mono := pp.copies.String(), pp.twoSided, pp.mono
	b.printDirty(t)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), printSaveTimeout)
		defer cancel()
		var path string
		data, _, err := page.PrintToPDF(ctx, s)
		if err == nil {
			if dest.Send != nil {
				job := PrintJob{Title: title, Copies: 1, TwoSided: twoSided && dest.Duplex, Color: dest.Color && !mono, Settings: s}
				if v, e := strconv.Atoi(copies); e == nil && v > 0 {
					job.Copies = v
				}
				err = dest.Send(ctx, data, job)
			} else {
				path, err = writeUniqueFile(dir, name, data)
			}
		}
		b.postUser(func() {
			if t.print != pp {
				return
			}
			pp.saving = false
			switch {
			case errors.Is(err, engine.ErrPrintDocumentChanged):
				b.closePrint(t)
				return
			case errors.Is(err, engine.ErrPrintPreviewStale):
				// the preview is out of date: show the current one first
				pp.msg = "The preview changed. Check it and try again."
				b.settingsChanged(t, false)
				pp.msg = "The preview changed. Check it and try again."
				return
			case err != nil:
				pp.msg = "Could not print: " + clipRunes(cleanDialogText(err.Error(), true), 160)
				b.printDirty(t)
				return
			}
			b.savePrintOptions(pp.opts)
			b.closePrint(t)
			if dest.Send != nil {
				b.showPrintToast(fmt.Sprintf("Sent to %s", dest.Name))
				return
			}
			if printSaved != nil {
				printSaved(b, path, int64(len(data)))
			}
			b.showPrintToast(fmt.Sprintf("Saved %s", path))
		})
	}()
}

func (b *Browser) showPrintToast(s string) {
	b.printUI.toast = clipRunes(s, 300)
	b.printUI.toastUntil = time.Now().Add(printToastTime)
	b.dirtyPg = true
	time.AfterFunc(printToastTime+20*time.Millisecond, func() { b.post(func() { b.dirtyPg = true }) })
}

func (b *Browser) toastShown() bool {
	return b.printUI.toast != "" && time.Now().Before(b.printUI.toastUntil)
}

// forgetPrint drops the print state of a closed tab.
func (b *Browser) forgetPrint(t *tab) {
	b.closePrint(t)
	delete(b.printUI.throttle, t)
}
