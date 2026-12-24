// browser-go: decoder + validator fuzz target with every implemented
// feature enabled (not from wazero).

package binary

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/wasm/internal/wazero/api"
)

// FuzzDecodeValidate decodes and validates arbitrary input with all
// features (GC, exceptions, relaxed SIMD, ...) and with the Wasm 2.0 set:
// it must never panic. Seeds: the spec suites' modules (every 7th file),
// plus WAZERO_SPECTEST_EXTRA suites.
func FuzzDecodeValidate(f *testing.F) {
	roots := []string{specRoot}
	if extra := os.Getenv("WAZERO_SPECTEST_EXTRA"); extra != "" {
		roots = append(roots, extra)
	}
	n := 0
	for _, root := range roots {
		files, _ := filepath.Glob(filepath.Join(root, "*", "*.wasm"))
		for _, p := range files {
			n++
			if n%7 != 0 && !strings.Contains(p, "gc") {
				continue
			}
			if b, err := os.ReadFile(p); err == nil && len(b) < 1<<16 {
				f.Add(b)
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		for _, feat := range []api.CoreFeatures{featuresAll, api.CoreFeaturesV2} {
			m, err := DecodeModule(data, feat, 65536, false, false)
			if err != nil {
				continue
			}
			_ = m.Validate(feat)
		}
	})
}
