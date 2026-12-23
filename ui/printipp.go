package ui

import (
	"context"
	"errors"
	"time"

	"browser/internal/ipp"
)

// Printers from the system print server (CUPS, IPP over HTTP; see
// internal/ipp). Without a server the preview offers Save as PDF only.

const ippListTimeout = 2 * time.Second

func init() { Printers = ippPrinters }

func ippPrinters(ctx context.Context) ([]PrintDestination, error) {
	ctx, cancel := context.WithTimeout(ctx, ippListTimeout)
	defer cancel()
	c := ipp.NewClient()
	ps, err := c.Printers(ctx)
	if err != nil {
		if errors.Is(err, ipp.ErrNoServer) {
			return nil, nil
		}
		return nil, err
	}
	var out []PrintDestination
	for _, p := range ps {
		if !p.Accepting || !p.SupportsPDF() {
			continue
		}
		name := p.Name
		d := PrintDestination{ID: "ipp:" + name, Name: p.DisplayName(), MaxCopies: p.MaxCopies, Duplex: p.Duplex, Color: p.Color}
		d.Send = func(ctx context.Context, pdf []byte, job PrintJob) error {
			o := ipp.JobOptions{Name: job.Title, Copies: job.Copies, Landscape: job.Settings.Landscape}
			if w, h := job.Settings.PaperWidth, job.Settings.PaperHeight; w > 0 && h > 0 {
				o.Media = ipp.MediaName(w/96*25.4, h/96*25.4)
			}
			if p.Duplex {
				o.Sides = ipp.SidesOneSided
				if job.TwoSided {
					o.Sides = ipp.SidesLongEdge
					if job.Settings.Landscape {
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
			_, err := c.PrintPDF(ctx, name, pdf, o)
			return err
		}
		if p.Default {
			out = append([]PrintDestination{d}, out...)
		} else {
			out = append(out, d)
		}
	}
	return out, nil
}
