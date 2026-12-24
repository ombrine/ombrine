// browser-go: validation-only spec test runner (not from wazero).

package binary

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/wasm"
)

// The spec test suites are wast2json-style scripts (JSON plus .wasm files)
// under testdata/spectest/<suite>. This runner only checks decoding and
// validation: `module` commands (and the modules of assert_unlinkable /
// assert_uninstantiable) must decode and validate, binary assert_invalid and
// assert_malformed modules must be rejected. Text-format modules are
// skipped. WAZERO_SPECTEST_EXTRA may name another directory of suites
// (same layout) to run as well.

const specRoot = "../../testdata/spectest"

// featuresAll is what Chromium 156 enables (minus threads, whose suite is
// run separately).
const featuresAll = api.CoreFeaturesV2 | api.CoreFeaturesTailCall | api.CoreFeaturesExtendedConst |
	api.CoreFeaturesExceptionHandling | api.CoreFeaturesTypedFunctionReferences |
	api.CoreFeaturesRelaxedSIMD | api.CoreFeaturesGC | api.CoreFeaturesMultiMemory |
	api.CoreFeaturesMemory64

// suiteFeatures returns the features a suite is run with.
func suiteFeatures(suite string) api.CoreFeatures {
	switch suite {
	case "v2":
		return api.CoreFeaturesV2
	case "threads":
		return api.CoreFeaturesV2 | api.CoreFeaturesThreads
	}
	return featuresAll
}

// specSkip lists script files (per suite, without .json) that need features
// this validator does not implement yet. Their results are reported but do
// not fail the test.
var specSkip = map[string]bool{}

// specKnownDiffs are single commands (script:line, any suite) where this
// validator deliberately differs from the spec, as Chromium does.
var specKnownDiffs = map[string]string{
	// Tables above the JS API limit (10000000 entries) are rejected at
	// compile time, as V8 does.
	"table:9":   "table size above the implementation limit",
	"table64:9": "table size above the implementation limit",
}

func isUnimplementedScript(suite, name string) bool {
	return specSkip[suite+"/"+name]
}

type specCommand struct {
	Type       string `json:"type"`
	Line       int    `json:"line"`
	Filename   string `json:"filename"`
	ModuleType string `json:"module_type"`
	Text       string `json:"text"`
}

type specScript struct {
	Commands []specCommand `json:"commands"`
}

type specCounts struct{ pass, fail int }

func validateBinary(bin []byte, f api.CoreFeatures) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("PANIC: %v", r)
		}
	}()
	m, err := DecodeModule(bin, f, wasm.MemoryLimitPages, false, false)
	if err != nil {
		return err
	}
	return m.Validate(f)
}

func runSpecSuite(t *testing.T, dir, suite string) (specCounts, []string) {
	var total specCounts
	var failures []string
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	sort.Strings(files)
	f := suiteFeatures(suite)
	for _, jf := range files {
		name := strings.TrimSuffix(filepath.Base(jf), ".json")
		raw, err := os.ReadFile(jf)
		if err != nil {
			t.Fatal(err)
		}
		var s specScript
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Errorf("%s: %v", jf, err)
			continue
		}
		unimpl := isUnimplementedScript(suite, name)
		var c specCounts
		var fl []string
		for _, cmd := range s.Commands {
			var wantValid bool
			switch cmd.Type {
			case "module", "module_definition", "assert_unlinkable", "assert_uninstantiable":
				wantValid = true
			case "assert_invalid", "assert_malformed":
				wantValid = false
			default:
				continue
			}
			if cmd.Filename == "" || (cmd.ModuleType != "" && cmd.ModuleType != "binary") ||
				!strings.HasSuffix(cmd.Filename, ".wasm") {
				continue
			}
			bin, err := os.ReadFile(filepath.Join(dir, cmd.Filename))
			if err != nil {
				t.Errorf("%s: %v", cmd.Filename, err)
				continue
			}
			err = validateBinary(bin, f)
			ok := (err == nil) == wantValid
			if err != nil && strings.HasPrefix(err.Error(), "PANIC") {
				ok = false
			}
			if ok {
				if !wantValid && os.Getenv("WAZERO_SPECTEST_LOGINVALID") != "" {
					t.Logf("REJECT %s/%s:%d want %q got: %v", suite, name, cmd.Line, cmd.Text, err)
				}
				c.pass++
				continue
			}
			key := fmt.Sprintf("%s:%d", name, cmd.Line)
			if _, known := specKnownDiffs[key]; known {
				c.pass++
				continue
			}
			c.fail++
			if wantValid {
				fl = append(fl, fmt.Sprintf("%s/%s:%d %s: unexpected error: %v", suite, name, cmd.Line, cmd.Type, err))
			} else {
				fl = append(fl, fmt.Sprintf("%s/%s:%d %s: accepted, want error %q", suite, name, cmd.Line, cmd.Type, cmd.Text))
			}
		}
		if unimpl {
			if c.fail > 0 {
				t.Logf("%s/%s (unimplemented feature, not counted): %d pass, %d fail", suite, name, c.pass, c.fail)
			}
			continue
		}
		total.pass += c.pass
		total.fail += c.fail
		failures = append(failures, fl...)
	}
	return total, failures
}

func TestSpecValidation(t *testing.T) {
	roots := []string{specRoot}
	if extra := os.Getenv("WAZERO_SPECTEST_EXTRA"); extra != "" {
		roots = append(roots, extra)
	}
	ran := false
	for _, root := range roots {
		dirs, err := os.ReadDir(root)
		if err != nil {
			t.Logf("skipping %s: %v", root, err)
			continue
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			suite := d.Name()
			dir := filepath.Join(root, suite)
			if files, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(files) == 0 {
				continue
			}
			ran = true
			t.Run(suite, func(t *testing.T) {
				c, failures := runSpecSuite(t, dir, suite)
				t.Logf("suite %s (%s): %d pass, %d fail", suite, root, c.pass, c.fail)
				for i, f := range failures {
					if i >= 200 {
						t.Errorf("... %d more", len(failures)-i)
						break
					}
					t.Error(f)
				}
			})
		}
	}
	if !ran {
		t.Skip("no spec test suites found")
	}
}
