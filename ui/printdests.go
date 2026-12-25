package ui

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"browser/internal/i18n"
)

// Print destinations and their optional capabilities in the print
// preview: the destination list filled in as printer sources answer,
// the paper list of the selected printer, and the printer options
// (two-sided flip, collate, pages per sheet, quality, paper source)
// shown under "More settings".

type printerPartialKey struct{}

// withPrinterPartial attaches add to ctx: a Printers implementation that
// collects several sources (allPrinters) passes each source's list to it
// as soon as it is known.
func withPrinterPartial(ctx context.Context, add func([]PrintDestination)) context.Context {
	return context.WithValue(ctx, printerPartialKey{}, add)
}

func printerPartial(ctx context.Context) func([]PrintDestination) {
	f, _ := ctx.Value(printerPartialKey{}).(func([]PrintDestination))
	return f
}

const (
	printMaxPapers  = 64
	printMaxSources = 32
)

// destPriority ranks printer sources so a trusted local queue (CUPS/Win32)
// replaces an earlier-arriving unauthenticated LAN mDNS ("net:") entry
// advertising the same device UUID.
func destPriority(id string) int {
	if strings.HasPrefix(id, "net:") {
		return 1
	}
	return 2
}

// addPrintDests adds printers to the destination menu, skipping invalid
// entries and duplicates (same ID, or same device UUID), and selects
// the remembered destination when it appears.
func (b *Browser) addPrintDests(t *tab, pp *printPreview, ds []PrintDestination) {
	changed := false
	for _, d := range ds {
		if d.Send == nil || d.ID == "" || d.ID == printDestPDF || len(d.ID) > 512 {
			continue
		}
		d = sanitizeDest(d)
		dupIdx := -1
		for i, e := range pp.dests {
			if e.ID == d.ID || d.UUID != "" && strings.EqualFold(e.UUID, d.UUID) {
				dupIdx = i
				break
			}
		}
		if dupIdx >= 0 {
			if dupIdx > 0 && destPriority(d.ID) > destPriority(pp.dests[dupIdx].ID) {
				oldPaper := pp.curPaper()
				pp.dests[dupIdx] = d
				changed = true
				if pp.destIdx == dupIdx {
					b.applyPrintDestCaps(t, pp, oldPaper)
					pp.protectPrint(time.Now())
				} else if d.ID == pp.opts.Dest && pp.destIdx == 0 {
					b.selectPrintDest(t, pp, dupIdx)
					pp.protectPrint(time.Now())
				}
			}
			continue
		}
		if len(pp.dests) >= printMaxDests {
			// Allow a higher-priority source (e.g. local CUPS) to evict an
			// unselected lower-priority mDNS entry when the list is full.
			evictIdx := -1
			for i := len(pp.dests) - 1; i > 0; i-- {
				if i != pp.destIdx && destPriority(d.ID) > destPriority(pp.dests[i].ID) {
					evictIdx = i
					break
				}
			}
			if evictIdx < 0 {
				continue
			}
			pp.dests[evictIdx] = d
			changed = true
			if d.ID == pp.opts.Dest && pp.destIdx == 0 {
				b.selectPrintDest(t, pp, evictIdx)
				pp.protectPrint(time.Now())
			}
			continue
		}
		pp.dests = append(pp.dests, d)
		changed = true
		if d.ID == pp.opts.Dest && pp.destIdx == 0 {
			b.selectPrintDest(t, pp, len(pp.dests)-1)
			pp.protectPrint(time.Now()) // the destination just changed
		}
	}
	if changed {
		b.printDirty(t)
	}
}

// sanitizeDest bounds and cleans what a printer source reported (driver
// and network printer strings are untrusted).
func sanitizeDest(d PrintDestination) PrintDestination {
	d.Name = clipRunes(cleanDialogText(d.Name, true), 80)
	if d.Name == "" {
		d.Name = i18n.T("printdests.printer", "Printer")
	}
	var papers []PrinterPaper
	seen := map[string]bool{}
	for _, p := range d.Papers {
		if len(papers) >= printMaxPapers {
			break
		}
		p.Name = clipRunes(cleanDialogText(p.Name, true), 48)
		// 10 mm .. 2 m, a sane paper
		if p.Name == "" || seen[p.Name] || !(p.W >= 38 && p.W <= 7560) || !(p.H >= 38 && p.H <= 7560) || len(p.ID) > 128 {
			continue
		}
		if p.W > p.H {
			p.W, p.H = p.H, p.W
		}
		seen[p.Name] = true
		papers = append(papers, p)
	}
	d.Papers = papers
	// matched against the cleaned paper names
	if d.DefaultPaper = clipRunes(cleanDialogText(d.DefaultPaper, true), 48); !seen[d.DefaultPaper] {
		d.DefaultPaper = ""
	}
	var ups []int
	for _, n := range d.NumberUp {
		if n > 1 && n <= 16 && len(ups) < 8 && !slices.Contains(ups, n) {
			ups = append(ups, n)
		}
	}
	d.NumberUp = ups
	var qs []string
	for _, q := range d.Qualities {
		if (q == "draft" || q == "normal" || q == "high") && len(qs) < 3 && !slices.Contains(qs, q) {
			qs = append(qs, q)
		}
	}
	if len(qs) < 2 {
		qs = nil
	}
	d.Qualities = qs
	var srcs []string
	for _, s := range d.Sources {
		// sources go back to the printer as they are: one that cleaning
		// would change (controls, bidi overrides, ...) is dropped
		if s != "" && len(s) <= 128 && len(srcs) < printMaxSources && strings.IndexFunc(s, unicode.IsControl) < 0 &&
			cleanDialogText(s, true) == s && !slices.Contains(srcs, s) {
			srcs = append(srcs, s)
		}
	}
	d.Sources = srcs
	return d
}

// curDest returns the selected printer (nil for Save as PDF).
func (pp *printPreview) curDest() *PrintDestination {
	if pp.destIdx > 0 && pp.destIdx < len(pp.dests) {
		return &pp.dests[pp.destIdx]
	}
	return nil
}

// papers is the Paper size menu: the printer's papers, else the built-in
// list.
func (pp *printPreview) papers() []paperSize {
	if d := pp.curDest(); d != nil && len(d.Papers) > 0 {
		out := make([]paperSize, len(d.Papers))
		for i, p := range d.Papers {
			out[i] = paperSize{name: p.Name, w: p.W, h: p.H, id: p.ID}
		}
		return out
	}
	return paperSizes
}

// curPaperIndex is the index of the selected paper in papers(), -1 when
// the remembered name is not offered.
func (pp *printPreview) curPaperIndex() int {
	for i, p := range pp.papers() {
		if p.name == pp.opts.Paper {
			return i
		}
	}
	return -1
}

// curPaper is the selected paper; an unknown name falls back to the
// locale's paper (or the first entry).
func (pp *printPreview) curPaper() paperSize {
	ps := pp.papers()
	if i := pp.curPaperIndex(); i >= 0 {
		return ps[i]
	}
	if i := closestPaper(ps, defaultPrintOptions().Paper); i >= 0 {
		return ps[i]
	}
	return ps[0]
}

// closestPaper finds the entry named name, else one of the same size as
// the built-in paper of that name (within 1 mm).
func closestPaper(ps []paperSize, name string) int {
	for i, p := range ps {
		if p.name == name {
			return i
		}
	}
	for _, b := range paperSizes {
		if b.name == name {
			return sameSizePaper(ps, b.w, b.h)
		}
	}
	return -1
}

func sameSizePaper(ps []paperSize, w, h float64) int {
	const mm = 96 / 25.4
	for i, p := range ps {
		if math.Abs(p.w-w) <= mm && math.Abs(p.h-h) <= mm {
			return i
		}
	}
	return -1
}

// selectPrintDest switches the destination to i, carrying the paper over
// (same name, else same size, else the printer's default) and dropping
// options the new destination does not have. The preview is rendered
// again when the paper size changed.
func (b *Browser) selectPrintDest(t *tab, pp *printPreview, i int) {
	if i < 0 || i >= len(pp.dests) || i == pp.destIdx {
		return
	}
	old := pp.curPaper()
	pp.destIdx = i
	b.applyPrintDestCaps(t, pp, old)
}

// applyPrintDestCaps clamps the panel options to the currently selected
// destination's capabilities and re-renders if the paper dimensions changed.
func (b *Browser) applyPrintDestCaps(t *tab, pp *printPreview, old paperSize) {
	ps := pp.papers()
	j := closestPaper(ps, pp.opts.Paper)
	if j < 0 {
		j = sameSizePaper(ps, old.w, old.h)
	}
	if j < 0 {
		if d := pp.curDest(); d != nil && d.DefaultPaper != "" {
			j = closestPaper(ps, d.DefaultPaper)
		}
	}
	if j < 0 {
		j = closestPaper(ps, defaultPrintOptions().Paper)
	}
	if j < 0 {
		j = 0
	}
	pp.opts.Paper = ps[j].name
	d := pp.curDest()
	if d == nil || !printHasInt(d.NumberUp, pp.numberUp) {
		pp.numberUp = 0
	}
	if d == nil || !printHasStr(d.Qualities, pp.quality) {
		pp.quality = ""
	}
	if d == nil || !printHasStr(d.Sources, pp.source) {
		pp.source = ""
	}
	if d == nil || !d.Collate {
		pp.uncollate = false
	}
	if nw := pp.curPaper(); math.Abs(nw.w-old.w) > 0.5 || math.Abs(nw.h-old.h) > 0.5 {
		b.settingsChanged(t, false)
	}
}

func printHasInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func printHasStr(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// printJobOptions fills the printer options of job from the panel.
func (pp *printPreview) printJobOptions(job *PrintJob) {
	d := pp.curDest()
	if d == nil {
		return
	}
	job.PaperID = pp.curPaper().id
	job.ShortEdge = job.TwoSided && pp.shortEdge
	job.Uncollate = d.Collate && pp.uncollate && job.Copies > 1
	if printHasInt(d.NumberUp, pp.numberUp) {
		job.NumberUp = pp.numberUp
	}
	if printHasStr(d.Qualities, pp.quality) {
		job.Quality = pp.quality
	}
	if printHasStr(d.Sources, pp.source) {
		job.Source = pp.source
	}
}

// hasMoreSettings reports whether the selected printer has options for
// the "More settings" section.
func (pp *printPreview) hasMoreSettings() bool {
	d := pp.curDest()
	return d != nil && (d.Duplex && pp.twoSided || len(d.NumberUp) > 0 || len(d.Qualities) > 0 || len(d.Sources) > 0)
}

var qualityNames = map[string]i18n.Msg{
	"draft":  i18n.M("printdests.quality_draft", "Draft"),
	"normal": i18n.M("printdests.quality_normal", "Normal"),
	"high":   i18n.M("printdests.quality_high", "High"),
}

// sourceLabel turns a paper source keyword ("tray-1", "by-pass-tray")
// into a menu label ("Tray 1", "By pass tray"); names that are not
// keywords (Windows bin names) are shown as given.
func sourceLabel(s string) string {
	if s == "auto" {
		return i18n.T("printdests.source_auto", "Automatic")
	}
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789-_.") != "" {
		return s
	}
	s = strings.NewReplacer("-", " ", "_", " ").Replace(s)
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// printMoreRows adds the "More settings" rows of the selected printer
// (printLayout).
func (pp *printPreview) printMoreRows(row func(pctl)) {
	d := pp.curDest()
	if d == nil {
		return
	}
	if d.Duplex && pp.twoSided {
		sel := 0
		if pp.shortEdge {
			sel = 1
		}
		row(pctl{id: "flip", kind: ctlSelect, label: i18n.T("printdests.flip", "Flip"), opts: []string{i18n.T("printdests.flip_long", "Flip on long edge"), i18n.T("printdests.flip_short", "Flip on short edge")}, sel: sel})
	}
	if len(d.NumberUp) > 0 {
		opts, sel := []string{"1"}, 0
		for k, n := range d.NumberUp {
			opts = append(opts, strconv.Itoa(n))
			if n == pp.numberUp {
				sel = k + 1
			}
		}
		row(pctl{id: "nup", kind: ctlSelect, label: i18n.T("printdests.pages_per_sheet", "Pages per sheet"), opts: opts, sel: sel})
	}
	if len(d.Qualities) > 0 {
		opts, sel := []string{i18n.T("printdests.printer_default", "Printer default")}, 0
		for k, q := range d.Qualities {
			opts = append(opts, qualityNames[q].String())
			if q == pp.quality {
				sel = k + 1
			}
		}
		row(pctl{id: "quality", kind: ctlSelect, label: i18n.T("printdests.quality", "Quality"), opts: opts, sel: sel})
	}
	if len(d.Sources) > 0 {
		opts, sel := []string{i18n.T("printdests.printer_default", "Printer default")}, 0
		for k, s := range d.Sources {
			opts = append(opts, clipRunes(sourceLabel(s), 40))
			if s == pp.source {
				sel = k + 1
			}
		}
		row(pctl{id: "source", kind: ctlSelect, label: i18n.T("printdests.paper_source", "Paper source"), opts: opts, sel: sel})
	}
}

// printSelectMore handles the selects of printMoreRows; it reports
// whether id was one of them. None changes the preview (the printer
// applies them).
func (b *Browser) printSelectMore(t *tab, id string, i int) bool {
	pp := t.print
	d := pp.curDest()
	switch id {
	case "flip":
		pp.shortEdge = i == 1
	case "nup":
		pp.numberUp = 0
		if d != nil && i >= 1 && i <= len(d.NumberUp) {
			pp.numberUp = d.NumberUp[i-1]
		}
	case "quality":
		pp.quality = ""
		if d != nil && i >= 1 && i <= len(d.Qualities) {
			pp.quality = d.Qualities[i-1]
		}
	case "source":
		pp.source = ""
		if d != nil && i >= 1 && i <= len(d.Sources) {
			pp.source = d.Sources[i-1]
		}
	default:
		return false
	}
	b.printDirty(t)
	return true
}
