package whatwgurl

import (
	"runtime"
	"strings"
	"testing"
)

// TestSecParseFormBounded verifies that ParseForm caps the number of pairs
// decoded from adversarial x-www-form-urlencoded strings (PARSE-01).
func TestSecParseFormBounded(t *testing.T) {
	const limit = 1 << 20
	in := strings.Repeat("a&", limit+2048)
	pairs := ParseForm(in)
	if len(pairs) > limit {
		t.Fatalf("ParseForm returned %d pairs, exceeding cap %d", len(pairs), limit)
	}
}

// TestSecParseIPv4DotFlood verifies that ParseIPv4 does not allocate a huge
// slice for dot-flooded hostnames (PARSE-01).
func TestSecParseIPv4DotFlood(t *testing.T) {
	in := "http://" + strings.Repeat(".", 200_000) + "1/"
	runtime.GC()
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	_, ok := Parse(in, nil)
	runtime.ReadMemStats(&m2)
	if ok {
		t.Fatal("dot-flooded IPv4 URL unexpectedly parsed")
	}
	if delta := m2.TotalAlloc - m1.TotalAlloc; delta > 4<<20 {
		t.Fatalf("Parse dot-flooded IPv4 allocated %d bytes (expected < 4 MiB)", delta)
	}
}
