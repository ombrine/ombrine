//go:build !windows

package winprint

import "context"

// Printers returns no printers outside Windows.
func Printers(ctx context.Context) ([]Printer, error) { return nil, nil }

// Print is not available outside Windows.
func Print(ctx context.Context, printer string, pdf []byte, o JobOptions) error {
	return ErrUnsupported
}
