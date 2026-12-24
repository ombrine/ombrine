package main

import "testing"

// TestHeadlessWithoutOutput: -headless alone is a usage error; with an
// output (or without -headless) it is not.
func TestHeadlessWithoutOutput(t *testing.T) {
	if !headlessWithoutOutput(true, "", false, "") {
		t.Error("-headless alone accepted")
	}
	for _, c := range []struct {
		headless bool
		out      string
		dom      bool
		pdf      string
	}{{true, "a.png", false, ""}, {true, "", true, ""}, {true, "", false, "a.pdf"}, {false, "", false, ""}} {
		if headlessWithoutOutput(c.headless, c.out, c.dom, c.pdf) {
			t.Errorf("%+v rejected", c)
		}
	}
}
