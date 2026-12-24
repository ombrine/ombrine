package ui

import (
	"testing"
	"time"

	"browser/download"
)

// The automatic bubble stays open while a download waits for Keep or
// Discard (it closed after dlAutoClose before), and closes once the
// user decided.
func TestDownloadsBubbleWaitsForDecision(t *testing.T) {
	b := &Browser{}
	b.dl.items = []download.Item{{ID: 1, State: download.StateWarning, Warning: download.WarnDangerous}}
	b.dl.open, b.dl.auto, b.dl.opened = true, true, time.Now().Add(-2*dlAutoClose)
	if !b.downloadsNeedDecision() {
		t.Fatal("no pending decision")
	}
	b.downloadsTick()
	if !b.dl.open {
		t.Fatal("bubble closed while a decision is pending")
	}
	// kept while still transferring: no decision pending any more
	b.dl.items = []download.Item{{ID: 1, State: download.StateInProgress, Warning: download.WarnDangerous, Kept: true}}
	if b.downloadsNeedDecision() {
		t.Fatal("kept download still needs a decision")
	}
	if a := dlActions(b.dl.items[0]); len(a) > 0 && a[0][0] == "keep" {
		t.Fatalf("kept download offers %v", a)
	}
	b.downloadsTick()
	if b.dl.open {
		t.Fatal("bubble did not close after the decision")
	}
}
