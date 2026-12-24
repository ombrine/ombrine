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
	// register once: the flag set is process-global and -count=N reruns
	// the test in the same process
	if flag.Lookup("test-bool-flag") == nil {
		flag.Bool("test-bool-flag", false, "")
	}
	f := flag.Lookup("test-bool-flag")
	f.Value.Set("false")
	if boolFlag("test-bool-flag") {
		t.Fatal("default false read as true")
	}
	f.Value.Set("true")
	defer f.Value.Set("false")
	if !boolFlag("test-bool-flag") {
		t.Fatal("set flag read as false")
	}
}
