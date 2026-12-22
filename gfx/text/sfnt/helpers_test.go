package sfnt

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

type testFont struct {
	name string
	data []byte
	idx  int
}

// systemFontFiles lists the TTF/OTF/TTC files under the usual Linux font
// directories (empty on machines without fonts).
func systemFontFiles() []string {
	var files []string
	for _, root := range []string{"/usr/share/fonts", "/usr/local/share/fonts"} {
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".ttf", ".otf", ".ttc", ".otc":
				files = append(files, p)
			}
			return nil
		})
	}
	sort.Strings(files)
	return files
}

// allTestFonts returns every face of every system font plus the embedded
// Go fonts.
func allTestFonts(t testing.TB) []testFont {
	out := []testFont{
		{"goregular", goregular.TTF, 0},
		{"gobold", gobold.TTF, 0},
		{"gomono", gomono.TTF, 0},
	}
	for _, p := range systemFontFiles() {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		n, err := NumFonts(b)
		if err != nil {
			t.Errorf("%s: NumFonts: %v", p, err)
			continue
		}
		for i := 0; i < n; i++ {
			out = append(out, testFont{p, b, i})
		}
	}
	return out
}
