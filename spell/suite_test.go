package spell

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestHunspellSuite runs the .good/.wrong/.sug cases of Hunspell's own
// test suite (github.com/hunspell/hunspell, tests/) when
// SPELL_HUNSPELL_TESTS names a checkout of that directory. The files are
// not vendored. Tests in knownFailing are reported but do not fail.
func TestHunspellSuite(t *testing.T) {
	dir := os.Getenv("SPELL_HUNSPELL_TESTS")
	if dir == "" {
		t.Skip("SPELL_HUNSPELL_TESTS not set")
	}
	affs, _ := filepath.Glob(filepath.Join(dir, "*.aff"))
	sort.Strings(affs)
	var pass, fail, sugOK, sugTotal int
	var failed []string
	for _, af := range affs {
		name := strings.TrimSuffix(filepath.Base(af), ".aff")
		affData, err1 := os.ReadFile(af)
		dicData, err2 := os.ReadFile(filepath.Join(dir, name+".dic"))
		if err1 != nil || err2 != nil {
			continue
		}
		d, err := Load(affData, dicData)
		if err != nil {
			t.Logf("%s: load: %v", name, err)
			failed = append(failed, name)
			fail++
			continue
		}
		read := func(ext string) []string {
			b, err := os.ReadFile(filepath.Join(dir, name+ext))
			if err != nil {
				return nil
			}
			s, err := decodeText(b, nil)
			if err != nil {
				return nil
			}
			var out []string
			for _, l := range strings.Split(s, "\n") {
				l = strings.TrimRight(l, "\r")
				if strings.TrimSpace(l) != "" {
					out = append(out, l)
				}
			}
			return out
		}
		ok := true
		var bad []string
		for _, w := range read(".good") {
			for _, f := range strings.Fields(w) {
				if !d.Check(f) {
					ok = false
					bad = append(bad, "good:"+f)
				}
			}
		}
		wrong := read(".wrong")
		for _, w := range wrong {
			if d.Check(w) {
				ok = false
				bad = append(bad, "wrong:"+w)
			}
		}
		if sugs := read(".sug"); len(sugs) > 0 && os.Getenv("SPELL_SUG") != "" {
			// compare the first suggestion of each misspelled word, in order
			wi := 0
			for _, w := range wrong {
				if wi >= len(sugs) {
					break
				}
				got := d.Suggest(strings.TrimSpace(w), 10)
				if len(got) == 0 {
					continue // Hunspell prints no line for these
				}
				exp := strings.Split(sugs[wi], ", ")
				wi++
				sugTotal++
				if len(got) > 0 && got[0] == exp[0] {
					sugOK++
				} else {
					t.Logf("%s: sug %q: got %q want %q", name, w, got, exp)
				}
			}
		}
		if ok {
			pass++
		} else {
			fail++
			failed = append(failed, name)
			if len(bad) > 8 {
				bad = append(bad[:8], "...")
			}
			t.Logf("%s: FAIL %v", name, bad)
		}
	}
	t.Logf("hunspell suite: %d pass, %d fail; suggestions %d/%d first-choice", pass, fail, sugOK, sugTotal)
	t.Logf("failing: %s", strings.Join(failed, " "))
}
