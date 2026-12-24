package main

import (
	"flag"
	"testing"
)

// runTUI passes -no-first-run on to applyPersonPosture through boolFlag
// (the flag is declared in main).
func TestBoolFlag(t *testing.T) {
	if boolFlag("test-bool-flag-unregistered") {
		t.Fatal("unregistered flag is true")
	}
	v := flag.Bool("test-bool-flag", false, "")
	if boolFlag("test-bool-flag") {
		t.Fatal("default false read as true")
	}
	*v = true
	if !boolFlag("test-bool-flag") {
		t.Fatal("set flag read as false")
	}
}
