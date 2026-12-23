package printoracle

import (
	"context"
	"strings"
	"testing"
	"time"
)

// shortCases run with -short.
var shortCases = map[string]bool{"flow-paragraphs": true, "break-before-page": true, "table-thead-tfoot": true, "page-size-a5": true}

// TestOursAgainstChromium prints every case with our engine and compares
// the pages with the summaries recorded from Chromium
// (testdata/print/expect, `go run ./cmd/printoracle -update -ours=false`).
// Cases with known_failure are reported, not failed (XPASS is logged so
// the annotation gets removed).
func TestOursAgainstChromium(t *testing.T) {
	const dir = "../../testdata/print"
	cases, err := LoadCases(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	for _, c := range cases {
		if testing.Short() && !shortCases[c.Name] {
			continue
		}
		want, err := LoadExpect(dir, c.Name)
		if err != nil {
			t.Errorf("%s: no expectation: %v", c.Name, err)
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			pdf, err := RunOurs(ctx, srv, c)
			if err != nil {
				if strings.Contains(err.Error(), "not implemented") {
					t.Skip("printing not implemented yet")
				}
				t.Fatal(err)
			}
			got, _, err := Summarize(pdf)
			if err != nil {
				t.Fatalf("reading our PDF: %v", err)
			}
			diffs := Compare(want, got, c.Spec.Compare, 0)
			switch {
			case len(diffs) == 0 && c.Spec.KnownFailure != "":
				t.Logf("XPASS (remove known_failure: %s)", c.Spec.KnownFailure)
			case len(diffs) > 0 && c.Spec.KnownFailure != "":
				t.Logf("XFAIL (%s): %s", c.Spec.KnownFailure, diffs[0])
			case len(diffs) > 0:
				t.Errorf("%d differences from Chromium:\n  %s", len(diffs), strings.Join(diffs, "\n  "))
			}
		})
	}
}
