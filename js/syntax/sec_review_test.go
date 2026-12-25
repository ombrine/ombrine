package syntax

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestSecModuleAddRequestQuadratic checks that parsing a module with many
// distinct import specifiers stays linear instead of O(N^2).
func TestSecModuleAddRequestQuadratic(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 60000; i++ {
		fmt.Fprintf(&sb, "import './m%d.js';\n", i)
	}
	src := NewSource("many.js", sb.String())
	start := time.Now()
	reqs, err := ParseModuleRequests(src)
	if err != nil {
		t.Fatalf("ParseModuleRequests: %v", err)
	}
	if len(reqs) != 60000 {
		t.Fatalf("got %d requests, want 60000", len(reqs))
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("ParseModuleRequests took %v (O(N^2))", d)
	}
}
