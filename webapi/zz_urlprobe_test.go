package webapi

import "testing"

// TestURLParseFailedBase: "http:" is not a valid URL (special scheme
// without host), so it cannot serve as a base for relative input.
func TestURLParseFailedBase(t *testing.T) {
	if _, ok := parseURL("http:", nil); ok {
		t.Fatal(`parseURL("http:") succeeded`)
	}
	b, _ := parseURL("http://h/p", nil)
	if u, ok := parseURL("?00", b); !ok || u.String() != "http://h/p?00" {
		t.Fatalf("relative query: %v %v", ok, u)
	}
	if u, ok := parseURL("?00", nil); ok || u != nil {
		t.Fatalf("relative input without base: %v %v", ok, u)
	}
}
