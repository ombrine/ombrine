//go:build windows

package winprint

import (
	"context"
	"testing"
	"time"
)

// Smoke test against the machine's spooler (no job is sent): listing
// must not fail or hang, whatever printers are installed.
func TestPrintersSmoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ps, err := Printers(ctx)
	if err != nil {
		t.Fatalf("Printers: %v", err)
	}
	for _, p := range ps {
		t.Logf("%q default=%v papers=%d duplex=%v color=%v collate=%v copies=%d res=%v bins=%d",
			p.Name, p.Default, len(p.Papers), p.Duplex, p.Color, p.Collate, p.MaxCopies, p.Resolutions, len(p.Bins))
	}
	if err := Print(ctx, "", []byte("%PDF"), JobOptions{}); err == nil {
		t.Error("empty printer name accepted")
	}
	if err := Print(ctx, "no such printer \u2603", []byte("%PDF-1.4"), JobOptions{}); err == nil {
		t.Error("unknown printer accepted")
	}
}
