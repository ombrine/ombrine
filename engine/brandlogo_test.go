package engine

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/dom"
	"browser/internal/brand"
	"browser/profile"
)

func TestInlineLockup(t *testing.T) {
	s := string(logoLockup)
	for _, want := range []string{`<svg class="logo" aria-hidden="true" width="233" height="48" `,
		`class="wm"`, `<path class="dot" fill="#248D91"`, `viewBox="0 0 728 150"`} {
		if !strings.Contains(s, want) {
			t.Errorf("lockup lacks %q", want)
		}
	}
	if strings.Contains(s, "http") {
		t.Error("lockup carries a URL (namespace declaration)")
	}
	if inlineLockup([]byte("<html>")) != "" || inlineLockup(nil) != "" {
		t.Error("non-SVG input not rejected")
	}
}

// countNear counts the pixels of img within tol of c in every channel.
func countNear(img *image.RGBA, c color.RGBA, tol int) int {
	n := 0
	for i := 0; i+3 < len(img.Pix); i += 4 {
		if absInt(int(img.Pix[i])-int(c.R)) <= tol && absInt(int(img.Pix[i+1])-int(c.G)) <= tol && absInt(int(img.Pix[i+2])-int(c.B)) <= tol {
			n++
		}
	}
	return n
}

func saveTestPNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

var (
	colInk      = color.RGBA{0x10, 0x2b, 0x40, 0xff}
	colVellum   = color.RGBA{0xff, 0xf7, 0xe6, 0xff}
	colSeaGlass = color.RGBA{0x85, 0xe6, 0xd0, 0xff}
)

// The welcome and about pages show the lockup: the fish and its Ink disc
// in both schemes, the lettering in Ink on light and Vellum on dark.
// LOGO_SHOT_DIR saves the screenshots.
func TestBrandLogoOnPages(t *testing.T) {
	for _, page := range []string{"about:welcome", "about:version"} {
		counts := map[bool][3]int{}
		for _, dark := range []bool{false, true} {
			tp := newTestPage(t, false, withProfile(profile.OpenInMemory()), func(c *Config) { c.PrefersDark = dark })
			tp.load(page)
			found := false
			tp.do(func(d *Doc) {
				d.Document().Walk(func(n *dom.Node) bool {
					if n.IsSVG() && n.LocalName == "svg" && n.GetAttr("class") == "logo" && n.GetAttr("aria-hidden") == "true" {
						found = true
					}
					return !found
				})
			})
			if !found {
				t.Fatalf("%s: no logo svg", page)
			}
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			img, err := tp.Screenshot(ctx)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
			counts[dark] = [3]int{countNear(img, colInk, 4), countNear(img, colVellum, 4), countNear(img, colSeaGlass, 4)}
			if dir := os.Getenv("LOGO_SHOT_DIR"); dir != "" {
				name := strings.TrimPrefix(page, "about:") + map[bool]string{false: "-light.png", true: "-dark.png"}[dark]
				saveTestPNG(t, filepath.Join(dir, name), img)
			}
		}
		light, dark := counts[false], counts[true]
		t.Logf("%s: light ink/vellum/seaglass %v, dark %v", page, light, dark)
		if light[2] < 200 || dark[2] < 200 {
			t.Errorf("%s: fish not drawn (sea glass pixels %d light, %d dark)", page, light[2], dark[2])
		}
		if dark[0] < 300 {
			t.Errorf("%s: no Ink disc in dark mode (%d px)", page, dark[0])
		}
		if light[0] < dark[0]+150 {
			t.Errorf("%s: no Ink lettering on light (%d Ink px, %d on dark)", page, light[0], dark[0])
		}
		if dark[1] < 150 || light[1] > 20 {
			t.Errorf("%s: lettering should be Vellum only on dark (%d px dark, %d light)", page, dark[1], light[1])
		}
	}
}

// Internal pages get the logo as their favicon (16 px drawing at 1x, 32
// px on HiDPI) without a fetch; about:blank gets none.
func TestInternalPageFavicon(t *testing.T) {
	for _, tc := range []struct {
		dpr  float64
		size int
	}{{1, 16}, {2, 32}} {
		rec := &platRecorder{}
		tp := newTestPage(t, false, rec.config, withProfile(profile.OpenInMemory()), func(c *Config) { c.DPR = tc.dpr })
		tp.load("about:version")
		waitUntil(t, "logo favicon", func() bool { return len(rec.iconList()) == 1 })
		ic := rec.iconList()[0]
		want := brand.Icon(tc.size)
		if ic == nil || ic.Bounds() != want.Bounds() {
			t.Fatalf("dpr %v: favicon %v, want %d px", tc.dpr, ic, tc.size)
		}
		if r, g, b, a := ic.At(tc.size/2, tc.size/8).RGBA(); r>>8 != 0x10 || g>>8 != 0x2b || b>>8 != 0x40 || a>>8 != 0xff {
			t.Errorf("dpr %v: not the logo (disc pixel %x %x %x %x)", tc.dpr, r>>8, g>>8, b>>8, a>>8)
		}
		tp.load("about:blank")
		waitUntil(t, "reset", func() bool { return len(rec.iconList()) == 2 })
		tp.idle()
		if icons := rec.iconList(); len(icons) != 2 || icons[1] != nil {
			t.Errorf("about:blank: icons %v, want a reset and no logo", icons)
		}
	}
}
