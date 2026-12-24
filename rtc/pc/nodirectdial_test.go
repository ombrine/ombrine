package pc

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestRTCNoDirectDial (MR-1): no rtc code opens a stream connection or
// resolves a name around netload: every TCP/TLS dial goes through
// systemNet.dialStream (netload's dialer, the user's proxy, fail closed)
// and every lookup through netload.LookupNetIP. Only the route lookup in
// netroute.go (a UDP connect that sends nothing) may use the net package
// directly. netload's TestNoResolverBypass checks the whole repository;
// this keeps the rtc rule with the rtc code.
func TestRTCNoDirectDial(t *testing.T) {
	root := filepath.Join("..")
	if _, err := os.Stat(filepath.Join(root, "net.go")); err != nil {
		t.Skip("rtc directory not found")
	}
	allow := map[string]bool{"pc/netroute.go": true}
	bad := regexp.MustCompile(`\bnet\.Dial\w*\(|\bnet\.Dialer\{|\btls\.Dial\w*\(|\btls\.Dialer\{|\bnet\.DefaultResolver\b|\bnet\.Resolver\{|\bnet\.Lookup[A-Z]\w*\(|\bhttp\.DefaultClient\b|\bhttp\.DefaultTransport\b|\bproxy\.Dial`)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || allow[rel] {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if l := strings.TrimSpace(line); strings.HasPrefix(l, "//") {
				continue
			}
			if m := bad.FindString(line); m != "" {
				t.Errorf("rtc/%s:%d: %s: dial or resolve through systemNet (netload), not directly", rel, i+1, m)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
