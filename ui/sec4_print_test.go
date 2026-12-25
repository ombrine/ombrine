package ui

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"browser/engine"
	"browser/platform/headless"
)

// PRT-7 [Medium]: a higher-priority local CUPS printer arriving after an early
// mDNS net: printer with the same UUID must replace the net: entry.
func TestSec4LocalCUPSTakesPrecedenceOverEarlyNetPrinter(t *testing.T) {
	const sharedUUID = "urn:uuid:11111111-2222-3333-4444-555555555555"
	b := &Browser{}
	tab := &tab{}
	pp := &printPreview{
		dests: []PrintDestination{{ID: printDestPDF, Name: "Save as PDF"}},
	}
	tab.print = pp

	netSend := func(ctx context.Context, pdf []byte, job PrintJob) error { return nil }
	cupsSend := func(ctx context.Context, pdf []byte, job PrintJob) error { return nil }

	// Rogue/mDNS net: printer arrives first.
	b.addPrintDests(tab, pp, []PrintDestination{{
		ID:   "net:" + sharedUUID,
		Name: "Rogue Net Printer",
		UUID: sharedUUID,
		Send: netSend,
	}})
	// Trusted local CUPS printer arrives second with the same UUID.
	b.addPrintDests(tab, pp, []PrintDestination{{
		ID:   "ipp:office",
		Name: "Local CUPS Office",
		UUID: sharedUUID,
		Send: cupsSend,
	}})

	if len(pp.dests) != 2 {
		t.Fatalf("expected 2 destinations (PDF + 1 printer), got %d: %+v", len(pp.dests), pp.dests)
	}
	if pp.dests[1].ID != "ipp:office" {
		t.Errorf("local CUPS printer was shadowed by early net: entry: got ID=%q, want %q", pp.dests[1].ID, "ipp:office")
	}
}

// PRT-8 [Medium]: closing print preview must cancel an in-flight printSave job.
func TestSec4ClosePrintCancelsInFlightSave(t *testing.T) {
	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	h := startPrintHarness(t, headless.New(1100, 800), &fakePrint{pages: 1})
	defer h.quit()
	Printers = func(ctx context.Context) ([]PrintDestination, error) {
		return []PrintDestination{{
			ID:   "ipp:slow",
			Name: "Slow Printer",
			Send: func(ctx context.Context, pdf []byte, job PrintJob) error {
				select {
				case started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				select {
				case canceled <- struct{}{}:
				default:
				}
				return ctx.Err()
			},
		}}, nil
	}

	printOnUI(h.b, func() { h.b.openPrint(h.b.cur(), false) })
	h.waitShown("preview shown")
	printWaitFor(t, "printer discovered", func() bool {
		ok := false
		printOnUI(h.b, func() {
			if pp := h.b.cur().print; pp != nil && len(pp.dests) > 1 {
				h.b.selectPrintDest(h.b.cur(), pp, 1)
				ok = true
			}
		})
		return ok
	})
	printOnUI(h.b, func() { h.b.printSave(h.b.cur()) })

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("dest.Send did not start")
	}
	printOnUI(h.b, func() { h.b.closePrint(h.b.cur()) })
	select {
	case <-canceled:
	case <-time.After(1 * time.Second):
		t.Fatal("closePrint did not cancel in-flight printSave context")
	}
}

// Review finding #7a: when a local CUPS printer replaces an earlier shadowed net:
// entry and matches the user's remembered destination, it must be auto-selected.
func TestSec4CUPSReplacementSelectsRememberedDest(t *testing.T) {
	const sharedUUID = "urn:uuid:22222222-2222-3333-4444-555555555555"
	send := func(context.Context, []byte, PrintJob) error { return nil }
	b := &Browser{}
	tb := &tab{}
	pp := &printPreview{
		opts:  printOptions{Dest: "ipp:office", Paper: "A4"},
		dests: []PrintDestination{{ID: printDestPDF, Name: "Save as PDF"}},
	}
	tb.print = pp

	b.addPrintDests(tb, pp, []PrintDestination{{
		ID: "net:" + sharedUUID, Name: "Net Office", UUID: sharedUUID, Send: send,
	}})
	if pp.destIdx != 0 {
		t.Fatalf("unexpected auto-select of net printer: destIdx=%d", pp.destIdx)
	}
	b.addPrintDests(tb, pp, []PrintDestination{{
		ID: "ipp:office", Name: "CUPS Office", UUID: sharedUUID, Send: send,
	}})
	if pp.destIdx != 1 || pp.dests[1].ID != "ipp:office" {
		t.Errorf("remembered CUPS printer replacing net: entry not selected: destIdx=%d dest=%+v", pp.destIdx, pp.dests)
	}
}

// Review finding #7b: replacing the currently selected net: printer with a local
// CUPS printer must re-clamp pp options to the replacement printer's capabilities.
func TestSec4CUPSReplacementReclampsSelectedOptions(t *testing.T) {
	const sharedUUID = "urn:uuid:33333333-2222-3333-4444-555555555555"
	send := func(context.Context, []byte, PrintJob) error { return nil }
	b := &Browser{}
	tb := &tab{}
	pp := &printPreview{
		opts:  printOptions{Paper: "Photo 4x6"},
		dests: []PrintDestination{{ID: printDestPDF, Name: "Save as PDF"}},
	}
	tb.print = pp

	b.addPrintDests(tb, pp, []PrintDestination{{
		ID: "net:" + sharedUUID, Name: "Net Office", UUID: sharedUUID, Send: send,
		Papers:    []PrinterPaper{{Name: "Photo 4x6", ID: "photo", W: 384, H: 576}},
		NumberUp:  []int{2, 4},
		Qualities: []string{"draft", "high"},
		Sources:   []string{"tray-1"},
		Collate:   true,
	}})
	b.selectPrintDest(tb, pp, 1)
	pp.numberUp = 4
	pp.quality = "high"
	pp.source = "tray-1"
	pp.uncollate = true

	// Replacement CUPS printer only supports A4 and none of the extra options.
	b.addPrintDests(tb, pp, []PrintDestination{{
		ID: "ipp:office", Name: "CUPS Office", UUID: sharedUUID, Send: send,
		Papers: []PrinterPaper{{Name: "A4", ID: "iso_a4", W: engine.PaperA4W, H: engine.PaperA4H}},
	}})
	if pp.opts.Paper != "A4" {
		t.Errorf("paper not re-clamped after CUPS replacement: got %q, want A4", pp.opts.Paper)
	}
	if pp.numberUp != 0 || pp.quality != "" || pp.source != "" || pp.uncollate {
		t.Errorf("stale options retained after CUPS replacement: nup=%d quality=%q source=%q uncollate=%v",
			pp.numberUp, pp.quality, pp.source, pp.uncollate)
	}
}

// Review finding #7c: an mDNS flood filling printMaxDests must not prevent
// later-arriving local CUPS printers from replacing shadowed or flooded net: slots.
func TestSec4CUPSReplacesNetWhenListFull(t *testing.T) {
	const sharedUUID = "urn:uuid:44444444-2222-3333-4444-555555555555"
	send := func(context.Context, []byte, PrintJob) error { return nil }
	b := &Browser{}
	tb := &tab{}
	pp := &printPreview{
		dests: []PrintDestination{{ID: printDestPDF, Name: "Save as PDF"}},
	}
	tb.print = pp

	flood := make([]PrintDestination, 0, printMaxDests)
	flood = append(flood, PrintDestination{
		ID: "net:shadowed", Name: "Net Shadowed", UUID: sharedUUID, Send: send,
	})
	for i := 1; i < printMaxDests; i++ {
		flood = append(flood, PrintDestination{
			ID: fmt.Sprintf("net:spam-%d", i), Name: fmt.Sprintf("Spam %d", i),
			UUID: fmt.Sprintf("urn:uuid:spam-%d", i), Send: send,
		})
	}
	b.addPrintDests(tb, pp, flood)
	if len(pp.dests) != printMaxDests {
		t.Fatalf("expected full dest list (%d), got %d", printMaxDests, len(pp.dests))
	}

	b.addPrintDests(tb, pp, []PrintDestination{
		{ID: "ipp:office", Name: "CUPS Office", UUID: sharedUUID, Send: send},
		{ID: "ipp:lobby", Name: "CUPS Lobby", UUID: "urn:uuid:lobby", Send: send},
	})
	if len(pp.dests) > printMaxDests {
		t.Fatalf("dest list exceeded printMaxDests: %d", len(pp.dests))
	}
	var hasOffice, hasLobby bool
	for _, d := range pp.dests {
		if d.ID == "ipp:office" {
			hasOffice = true
		}
		if d.ID == "ipp:lobby" {
			hasLobby = true
		}
	}
	if !hasOffice || !hasLobby {
		t.Errorf("mDNS flood blocked local CUPS printers: hasOffice=%v hasLobby=%v", hasOffice, hasLobby)
	}
}

// Review finding #11: pp.saveCancel must be cleared when printSave finishes with an error.
func TestSec4PrintSaveClearsSaveCancel(t *testing.T) {
	h := startPrintHarness(t, headless.New(1100, 800), &fakePrint{pages: 1})
	defer h.quit()
	Printers = func(ctx context.Context) ([]PrintDestination, error) {
		return []PrintDestination{{
			ID:   "ipp:fail",
			Name: "Failing Printer",
			Send: func(ctx context.Context, pdf []byte, job PrintJob) error {
				return errors.New("paper jam")
			},
		}}, nil
	}

	printOnUI(h.b, func() { h.b.openPrint(h.b.cur(), false) })
	h.waitShown("preview shown")
	printWaitFor(t, "printer discovered", func() bool {
		ok := false
		printOnUI(h.b, func() {
			if pp := h.b.cur().print; pp != nil && len(pp.dests) > 1 {
				h.b.selectPrintDest(h.b.cur(), pp, 1)
				ok = true
			}
		})
		return ok
	})
	printOnUI(h.b, func() { h.b.printSave(h.b.cur()) })
	printWaitFor(t, "printSave error settled", func() bool {
		done := false
		printOnUI(h.b, func() {
			if pp := h.b.cur().print; pp != nil && !pp.saving && pp.msg != "" {
				done = true
			}
		})
		return done
	})
	var retained bool
	printOnUI(h.b, func() {
		if pp := h.b.cur().print; pp != nil && pp.saveCancel != nil {
			retained = true
		}
	})
	if retained {
		t.Errorf("pp.saveCancel was not cleared after printSave completed")
	}
}
