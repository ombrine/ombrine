package ui

import (
	"context"
	"errors"
	"sync"
	"time"

	"browser/internal/ipp"
)

// Printers from the system print server (CUPS, IPP over HTTP; see
// internal/ipp), merged with the other printer sources (the Windows
// spooler in printwin_windows.go, driverless network printers found by
// DNS-SD in printnet.go). Without any the preview offers Save as PDF only.

const ippListTimeout = 2 * time.Second

// printerSources are queried concurrently by Printers each time the
// preview opens; their lists are concatenated in this order, the
// default printer of the first source first, and a destination whose ID
// or UUID an earlier one has is dropped. Sources register in init.
var printerSources []func(ctx context.Context) ([]PrintDestination, error)

func init() {
	printerSources = append(printerSources, ippPrinters)
	Printers = allPrinters
}

func allPrinters(ctx context.Context) ([]PrintDestination, error) {
	srcs := printerSources
	partial := printerPartial(ctx)
	res := make([][]PrintDestination, len(srcs))
	errs := make([]error, len(srcs))
	var wg sync.WaitGroup
	for i, f := range srcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs[i] = errors.New("printer source failed")
				}
			}()
			res[i], errs[i] = f(ctx)
			if partial != nil && len(res[i]) > 0 {
				partial(res[i])
			}
		}()
	}
	wg.Wait()
	out := mergeDestinations(res)
	if len(out) == 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// mergeDestinations concatenates the lists, dropping later duplicates
// (same ID or same non-empty UUID).
func mergeDestinations(lists [][]PrintDestination) []PrintDestination {
	var out []PrintDestination
	ids := map[string]bool{}
	uuids := map[string]bool{}
	for _, l := range lists {
		for _, d := range l {
			if d.ID == "" || ids[d.ID] || d.UUID != "" && uuids[d.UUID] {
				continue
			}
			ids[d.ID] = true
			if d.UUID != "" {
				uuids[d.UUID] = true
			}
			out = append(out, d)
			if len(out) >= printMaxDests {
				return out
			}
		}
	}
	return out
}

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
		d := ippDestination(p, "ipp:"+p.Name, p.DisplayName(), func(ctx context.Context, data []byte, o ipp.JobOptions) error {
			_, err := c.PrintPDF(ctx, p.Name, data, o)
			return err
		})
		if p.Default {
			out = append([]PrintDestination{d}, out...)
		} else {
			out = append(out, d)
		}
	}
	return out, nil
}
