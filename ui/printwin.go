package ui

import (
	"context"
	"strconv"

	"browser/internal/winprint"
)

// Windows spooler printers (internal/winprint, GDI): the mapping between
// winprint's printers and the print preview's destinations. The source
// registers itself on Windows only (printwin_windows.go); the mapping is
// portable so it is tested everywhere.

// winDestination maps a spooler printer to a destination; send prints
// (winprint.Print, replaced in tests).
func winDestination(p winprint.Printer, send func(ctx context.Context, printer string, pdf []byte, o winprint.JobOptions) error) PrintDestination {
	d := PrintDestination{
		ID:        "win:" + p.Name,
		Name:      p.Name,
		MaxCopies: p.MaxCopies, // 0 (the driver cannot): Print repeats the document, 99 allowed
		Duplex:    p.Duplex,
		Color:     p.Color,
		Collate:   p.Collate,
	}
	for _, pp := range p.Papers {
		d.Papers = append(d.Papers, PrinterPaper{Name: pp.Name, ID: strconv.Itoa(pp.ID), W: pp.W / 25.4 * 96, H: pp.H / 25.4 * 96})
		if pp.ID == p.DefaultPaper && d.DefaultPaper == "" {
			d.DefaultPaper = pp.Name
		}
	}
	if len(p.Resolutions) >= 2 {
		d.Qualities = []string{"draft", "normal", "high"}
	}
	for _, b := range p.Bins {
		d.Sources = append(d.Sources, b.Name)
	}
	d.Send = func(ctx context.Context, pdf []byte, job PrintJob) error {
		return send(ctx, p.Name, pdf, winJobOptions(p, job))
	}
	return d
}

// winJobOptions turns the dialog's job options into winprint's.
func winJobOptions(p winprint.Printer, job PrintJob) winprint.JobOptions {
	o := winprint.JobOptions{
		Title:     job.Title,
		Copies:    job.Copies,
		Uncollate: job.Uncollate && p.Collate,
		Landscape: job.Settings.Landscape,
		PaperW:    job.Settings.PaperWidth / 96 * 25.4,
		PaperH:    job.Settings.PaperHeight / 96 * 25.4,
		Duplex:    -1,
	}
	if id, err := strconv.Atoi(job.PaperID); err == nil {
		for _, pp := range p.Papers {
			if pp.ID == id {
				o.PaperID = id
				break
			}
		}
	}
	if p.Duplex {
		switch {
		case !job.TwoSided:
			o.Duplex = winprint.DuplexOff
		case job.ShortEdge:
			o.Duplex = winprint.DuplexShort
		default:
			o.Duplex = winprint.DuplexLong
		}
	}
	if p.Color {
		o.SetColor, o.Color = true, job.Color
	}
	if n := len(p.Resolutions); n >= 2 {
		switch job.Quality {
		case "draft":
			o.DPI = p.Resolutions[0]
		case "high":
			o.DPI = p.Resolutions[n-1]
		}
	}
	if job.Source != "" {
		for _, b := range p.Bins {
			if b.Name == job.Source {
				o.Bin = b.ID
				break
			}
		}
	}
	return o
}

// winPrinters lists the spooler's printers, the default one first.
func winPrinters(ctx context.Context) ([]PrintDestination, error) {
	ps, err := winprint.Printers(ctx)
	if err != nil {
		return nil, err
	}
	var out []PrintDestination
	for _, p := range ps {
		d := winDestination(p, winprint.Print)
		if p.Default {
			out = append([]PrintDestination{d}, out...)
		} else {
			out = append(out, d)
		}
	}
	return out, nil
}
