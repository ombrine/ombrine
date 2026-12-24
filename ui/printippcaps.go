package ui

import (
	"context"
	"math"
	"strconv"
	"strings"

	"browser/internal/ipp"
)

// IPP printer capabilities (internal/ipp.Printer) as print preview
// destination options, and print preview job options as IPP job
// attributes. Used for CUPS queues (printipp.go) and driverless network
// printers (printnet.go).

// ippMaxPapers bounds the paper sizes taken from media-supported.
const ippMaxPapers = 40

// pwgPaperNames are the menu names of common PWG media.
var pwgPaperNames = map[string]string{
	"iso_a3_297x420mm": "A3", "iso_a4_210x297mm": "A4", "iso_a5_148x210mm": "A5", "iso_a6_105x148mm": "A6",
	"iso_b5_176x250mm": "B5", "jis_b5_182x257mm": "JIS B5", "jis_b4_257x364mm": "JIS B4",
	"na_letter_8.5x11in": "Letter", "na_legal_8.5x14in": "Legal", "na_ledger_11x17in": "Tabloid", // i18n:ignore (paper names double as IDs)
	"na_executive_7.25x10.5in": "Executive", "na_index-4x6_4x6in": "4 x 6 in", "na_5x7_5x7in": "5 x 7 in", // i18n:ignore (paper names double as IDs)
	"na_index-3x5_3x5in": "3 x 5 in", "na_govt-letter_8x10in": "8 x 10 in", "iso_c5_162x229mm": "Envelope C5", // i18n:ignore (paper names double as IDs)
	"iso_dl_110x220mm": "Envelope DL", "na_number-10_4.125x9.5in": "Envelope #10", "na_monarch_3.875x7.5in": "Envelope Monarch", // i18n:ignore (paper names double as IDs)
	"oe_photo-l_3.5x5in": "L (3.5 x 5 in)", "om_small-photo_100x150mm": "100 x 150 mm", "jpn_hagaki_100x148mm": "Hagaki", // i18n:ignore (paper names double as IDs)
}

// ippPaperName is the menu name of a PWG media name: a known name, else
// its dimensions ("100 x 150 mm", "4 x 6 in").
func ippPaperName(media string, wmm, hmm float64) string {
	if n, ok := pwgPaperNames[media]; ok {
		return n
	}
	if strings.HasSuffix(media, "in") {
		f := func(v float64) string { return strconv.FormatFloat(math.Round(v/25.4*100)/100, 'f', -1, 64) }
		return f(wmm) + " x " + f(hmm) + " in"
	}
	f := func(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }
	return f(wmm) + " x " + f(hmm) + " mm"
}

// ippPapers converts media-supported into menu papers (skipping custom
// ranges, rolls and duplicates).
func ippPapers(media []string, def string) (papers []PrinterPaper, defName string) {
	seen := map[string]bool{}
	for _, m := range media {
		if len(papers) >= ippMaxPapers {
			break
		}
		if strings.HasPrefix(m, "custom_") || strings.HasPrefix(m, "roll_") {
			continue
		}
		w, h, ok := ipp.MediaSize(m)
		if !ok {
			continue
		}
		if w > h {
			w, h = h, w
		}
		name := ippPaperName(m, w, h)
		if seen[name] {
			continue
		}
		seen[name] = true
		papers = append(papers, PrinterPaper{Name: name, ID: m, W: w / 25.4 * 96, H: h / 25.4 * 96})
		if m == def {
			defName = name
		}
	}
	return papers, defName
}

// ippDestination builds the destination of printer p; send submits the
// PDF with the IPP job options.
func ippDestination(p ipp.Printer, id, name string, send func(ctx context.Context, pdf []byte, o ipp.JobOptions) error) PrintDestination {
	d := PrintDestination{ID: id, Name: name, MaxCopies: p.MaxCopies, Duplex: p.Duplex, Color: p.Color,
		Collate: p.Collate, NumberUp: p.NumberUp, Qualities: p.Qualities, Sources: p.Sources, UUID: p.UUID}
	d.Papers, d.DefaultPaper = ippPapers(p.Media, p.DefaultMedia)
	d.Send = func(ctx context.Context, pdf []byte, job PrintJob) error {
		return send(ctx, pdf, ippJobOptions(p, job))
	}
	return d
}

// ippJobOptions maps a print preview job to IPP job attributes.
func ippJobOptions(p ipp.Printer, job PrintJob) ipp.JobOptions {
	o := ipp.JobOptions{Name: job.Title, Copies: job.Copies, Landscape: job.Settings.Landscape,
		Uncollated: job.Uncollate, NumberUp: job.NumberUp, Quality: job.Quality, Source: job.Source}
	switch {
	case job.PaperID != "":
		o.Media = job.PaperID
	default:
		if w, h := job.Settings.PaperWidth, job.Settings.PaperHeight; w > 0 && h > 0 {
			o.Media = ipp.MediaName(w/96*25.4, h/96*25.4)
		}
	}
	if p.Duplex {
		o.Sides = ipp.SidesOneSided
		if job.TwoSided {
			o.Sides = ipp.SidesLongEdge
			if job.ShortEdge {
				o.Sides = ipp.SidesShortEdge
			}
		}
	}
	if p.Color {
		o.ColorMode = "monochrome"
		if job.Color {
			o.ColorMode = "color"
		}
	}
	return o
}
