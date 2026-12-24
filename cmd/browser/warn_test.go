package main

import (
	"bytes"
	"errors"
	"testing"

	"browser/internal/brand"
)

// TestWarnPrefix: stderr messages start with the program name, not the
// module's "browser".
func TestWarnPrefix(t *testing.T) {
	var b bytes.Buffer
	warnOut = &b
	defer func() { warnOut = nil }()
	warn("saving profile:", errors.New("disk full"))
	warn(errors.New("plain"))
	warnf("wrote %d pages to %s\n", 3, "a.pdf")
	want := brand.Program + ": saving profile: disk full\n" + brand.Program + ": plain\n" + brand.Program + ": wrote 3 pages to a.pdf\n"
	if b.String() != want || brand.Program != "ombrine" {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}
