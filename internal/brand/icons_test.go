package brand

import (
	"bytes"
	"encoding/xml"
	"image"
	"io"
	"io/fs"
	"strings"
	"testing"
)

func TestIconPNGsDecode(t *testing.T) {
	if got := IconSizes(); len(got) != 9 || got[0] != 16 || got[len(got)-1] != 1024 {
		t.Fatalf("IconSizes = %v", got)
	}
	for _, n := range IconSizes() {
		img := Icon(n)
		if img == nil {
			t.Fatalf("Icon(%d) = nil", n)
		}
		if b := img.Bounds(); b != image.Rect(0, 0, n, n) {
			t.Errorf("Icon(%d) bounds %v", n, b)
		}
		// round disc on a transparent square: corners clear, centre opaque
		if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
			t.Errorf("Icon(%d): corner alpha %d, want 0", n, a)
		}
		if _, _, _, a := img.At(n/2, n/8).RGBA(); a < 0xf000 {
			t.Errorf("Icon(%d): disc not opaque near the top (alpha %d)", n, a)
		}
	}
	for _, n := range MacIconSizes() {
		img := MacIcon(n)
		if img == nil || img.Bounds() != image.Rect(0, 0, n, n) {
			t.Fatalf("MacIcon(%d) = %v", n, img)
		}
	}
	for _, n := range []int{0, 15, 17, 2048, -1} {
		if IconPNG(n) != nil || Icon(n) != nil {
			t.Errorf("IconPNG(%d) is not nil", n)
		}
	}
	if MacIconPNG(24) != nil {
		t.Error("MacIconPNG(24) is not nil")
	}
	// 16 px is the dedicated favicon drawing, not a scaled icon
	fav, _ := iconFS.ReadFile("assets/favicon-16.png")
	if !bytes.Equal(IconPNG(16), fav) {
		t.Error("IconPNG(16) is not favicon-16.png")
	}
	for size, want := range map[int]int{1: 16, 16: 16, 20: 24, 33: 48, 200: 256, 5000: 1024} {
		if img := IconAtLeast(size); img == nil || img.Bounds().Dx() != want {
			t.Errorf("IconAtLeast(%d) = %v, want %d px", size, img, want)
		}
	}
}

// Every embedded file is reachable through an accessor (no stray file
// is shipped, none is missing).
func TestIconFilesListed(t *testing.T) {
	want := map[string]bool{}
	for _, n := range IconSizes() {
		if n == 16 {
			want["favicon-16.png"] = true
		} else {
			want["icon-"+itoaTest(n)+".png"] = true
		}
	}
	got := map[string]bool{}
	fs.WalkDir(iconFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			got[strings.TrimPrefix(p, "assets/")] = true
		}
		return nil
	})
	for f := range want {
		if !got[f] {
			t.Errorf("missing %s", f)
		}
	}
	for f := range got {
		if !want[f] {
			t.Errorf("unlisted %s", f)
		}
	}
}

func TestSVGSources(t *testing.T) {
	for _, name := range []string{"icon", "favicon-16", "icon-mono", "icon-macos", "icon-android-fg",
		"icon-android-bg", "wordmark", "wordmark-dark", "lockup", "lockup-dark"} {
		b := SVG(name)
		if b == nil {
			t.Errorf("SVG(%q) = nil", name)
			continue
		}
		d := xml.NewDecoder(bytes.NewReader(b))
		root := ""
		for {
			tok, err := d.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("%s.svg: %v", name, err)
				break
			}
			if se, ok := tok.(xml.StartElement); ok && root == "" {
				root = se.Name.Local
				var vb string
				for _, a := range se.Attr {
					if a.Name.Local == "viewBox" {
						vb = a.Value
					}
				}
				if vb == "" {
					t.Errorf("%s.svg has no viewBox", name)
				}
			}
		}
		if root != "svg" {
			t.Errorf("%s.svg root %q", name, root)
		}
	}
	if SVG("../brand") != nil || SVG("nope") != nil {
		t.Error("SVG returned data for an unknown name")
	}
	// the dark lettering only recolours the wordmark
	if s := string(SVG("wordmark-dark")); strings.Contains(s, "#102B40") || !strings.Contains(s, "#FFF7E6") {
		t.Error("wordmark-dark is not lettered in Vellum")
	}
	if s := string(SVG("lockup-dark")); !strings.Contains(s, "#102B40") || !strings.Contains(s, "#85E6D0\" d=\"M370") {
		t.Error("lockup-dark: disc must stay Ink and the i dot become Sea glass")
	}
}

func itoaTest(n int) string {
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}
