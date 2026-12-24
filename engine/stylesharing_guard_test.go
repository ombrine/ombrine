package engine

import (
	"testing"

	"browser/css"
)

// A field added to css.ComputedStyle (or to one of its groups) without
// regenerating css/styldiff_gen.go silently turns off the sharing of
// style groups between elements: nothing breaks, but every element then
// holds about 1.5 KB more (some 200 MB with ten tabs open). The css
// package has the precise test (TestStyleDiffGenerated); this one makes
// the test runs of this package fail too.
func TestStyleSharingActive(t *testing.T) {
	if !css.StyleSharingActive() {
		t.Fatal("css/styldiff_gen.go is stale, so computed styles no longer share their groups; regenerate it: go test ./css -run TestStyleDiffGenerated -gen-styldiff")
	}
}
