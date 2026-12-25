package urlpattern

import (
	"strings"
	"testing"
)

// TestSecCanonUserinfoLargeNonASCII verifies that canonUsername /
// canonPassword do not silently fall back to "" when percent-encoding
// expands a large non-ASCII string past whatwgurl.MaxInput.
func TestSecCanonUserinfoLargeNonASCII(t *testing.T) {
	pat, err := NewFromInit(Init{"username": ""}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("é", 3_000_000) // 6 MB UTF-8 -> 18 MB percent-encoded > 8 MiB MaxInput
	ok, err := pat.Test(Input{IsInit: true, Init: Init{"username": big}}, "", false)
	if err == nil && ok {
		t.Fatal("oversized non-ASCII username silently canonicalized to empty string and matched")
	}
}
