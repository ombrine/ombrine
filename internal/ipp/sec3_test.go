package ipp

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"
)

// PS-7 (security review 3): job names carry no control characters, and
// "." / ".." are not printer names.
func TestSec3JobNameAndPrinterName(t *testing.T) {
	for _, n := range []string{".", ".."} {
		if validPrinterName(n) == nil {
			t.Errorf("printer name %q accepted", n)
		}
	}
	f, c := newFake(t)
	title := "é\x00\r\nattributes-charset\x1b[31m\u0085x\xff" + strings.Repeat("é", 5000)
	if _, err := c.PrintPDF(context.Background(), "office", []byte("%PDF-1.4\n"), JobOptions{Name: title, Copies: 1}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := false
	for _, r := range f.reqs {
		if r.Code != OpPrintJob {
			continue
		}
		seen = true
		n := r.Group(TagOperationGroup).String("job-name")
		if !utf8.ValidString(n) || len(n) > 255 {
			t.Errorf("job-name %d bytes, valid UTF-8 %v", len(n), utf8.ValidString(n))
		}
		for _, ch := range n {
			if ch < 0x20 || ch >= 0x7f && ch < 0xa0 {
				t.Fatalf("job-name has control character %U: %+q", ch, n[:40])
			}
		}
	}
	if !seen {
		t.Fatal("no Print-Job request")
	}
}
