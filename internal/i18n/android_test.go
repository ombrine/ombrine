package i18n

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The Android shell's own strings (android/shell/res/values*/strings.xml,
// looked up by Str.java): every language directory has exactly the
// default's names, with the same %1$s-style arguments, and every UI
// language has a directory (Portuguese as values-pt, Chinese as
// values-zh-rCN so Traditional Chinese devices get English).
func TestAndroidStrings(t *testing.T) {
	root := filepath.Join(repoRoot(t), "android", "shell", "res")
	read := func(dir string) map[string]string {
		data, err := os.ReadFile(filepath.Join(root, dir, "strings.xml"))
		if err != nil {
			t.Errorf("%s: %v", dir, err)
			return nil
		}
		var doc struct {
			Strings []struct {
				Name string `xml:"name,attr"`
				Text string `xml:",chardata"`
			} `xml:"string"`
		}
		if err := xml.Unmarshal(data, &doc); err != nil {
			t.Errorf("%s: %v", dir, err)
			return nil
		}
		m := map[string]string{}
		for _, s := range doc.Strings {
			m[s.Name] = s.Text
		}
		return m
	}
	if _, err := os.Stat(root); err != nil {
		t.Skip("no Android shell resources")
	}
	base := read("values")
	args := regexp.MustCompile(`%\d+\$[sd]`)
	argSet := func(s string) string {
		a := args.FindAllString(s, -1)
		sort.Strings(a)
		return strings.Join(a, ",")
	}
	dirs := map[Lang]string{French: "values-fr", Spanish: "values-es", German: "values-de", Italian: "values-it",
		PortugueseBR: "values-pt", Russian: "values-ru", Japanese: "values-ja", Korean: "values-ko", ChineseCN: "values-zh-rCN"}
	for _, l := range Languages {
		if l == English {
			continue
		}
		dir, ok := dirs[l]
		if !ok {
			t.Errorf("%s: no Android resource directory", l)
			continue
		}
		m := read(dir)
		for name, src := range base {
			tr, ok := m[name]
			if !ok || strings.TrimSpace(tr) == "" {
				t.Errorf("%s: string %q missing", dir, name)
				continue
			}
			if argSet(tr) != argSet(src) {
				t.Errorf("%s: %s: arguments %q, source has %q", dir, name, argSet(tr), argSet(src))
			}
		}
		for name := range m {
			if _, ok := base[name]; !ok {
				t.Errorf("%s: string %q is not in values/", dir, name)
			}
		}
	}
}
