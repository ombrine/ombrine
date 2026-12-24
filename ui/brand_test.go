package ui

import (
	"bytes"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/internal/brand"
	"browser/profile"
)

// countRGB counts the pixels of img within r that are within tol of rgb.
func countRGB(img *image.RGBA, r image.Rectangle, rgb [3]uint8, tol int) int {
	r = r.Intersect(img.Rect)
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			p := img.RGBAAt(x, y)
			if absDiff8(p.R, rgb[0]) <= tol && absDiff8(p.G, rgb[1]) <= tol && absDiff8(p.B, rgb[2]) <= tol {
				n++
			}
		}
	}
	return n
}

func absDiff8(a, b uint8) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}

// logoRect returns the area of the lockup (233×48 px, disc at its left)
// from the topmost Ink pixel in page, the top of the disc.
func logoRect(img *image.RGBA, page image.Rectangle) (image.Rectangle, bool) {
	page = page.Intersect(img.Rect)
	for y := page.Min.Y; y < page.Max.Y; y++ {
		for x := page.Min.X; x < page.Max.X; x++ {
			if countRGB(img, image.Rect(x, y, x+1, y+1), rgbInk, 4) == 1 {
				left := x - 24 // the disc's centre is 24 px from the lockup's left
				return image.Rect(left-6, y-6, left+233+6, y+48+6), true
			}
		}
	}
	return image.Rectangle{}, false
}

var (
	rgbInk      = [3]uint8{0x10, 0x2b, 0x40}
	rgbVellum   = [3]uint8{0xff, 0xf7, 0xe6}
	rgbSeaGlass = [3]uint8{0x85, 0xe6, 0xd0}
)

// The welcome page and about:version show the logo (lettering Ink on
// light, Vellum on dark) and their tabs the logo favicon. Screenshots
// (UI_SHOT_DIR): logo-welcome-light.png, logo-version-dark.png, ...
func TestBrandLogoPages(t *testing.T) {
	for _, pg := range []struct{ name, home, title string }{
		{"welcome", "", "Welcome"},
		{"version", "about:version", "About " + brand.Name},
	} {
		for _, theme := range []string{profile.ThemeLight, profile.ThemeDark} {
			t.Run(pg.name+"-"+theme, func(t *testing.T) {
				prof, err := profile.Open(profile.Options{Dir: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				defer prof.Close()
				prof.Prefs().Update(func(p *profile.Prefs) { p.Theme = theme })
				win := newFancy(1100, 820, 1)
				b, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, FirstRun: pg.home == "", Home: pg.home})
				waitUntil(t, pg.title, func() bool { return strings.HasPrefix(win.Title(), pg.title) })
				var chromeH int
				onUI(t, b, func() { chromeH = b.ch })
				page := image.Rect(0, chromeH, 1100, 820)
				// the fish (sea glass) appears once the page is painted
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) && countRGB(win.Image(), page, rgbSeaGlass, 4) < 200 {
					time.Sleep(20 * time.Millisecond)
				}
				time.Sleep(200 * time.Millisecond)
				img := win.Image()
				saveShot(t, win, "logo-"+pg.name+"-"+theme+".png")
				// Count inside the lockup only: the welcome page also uses
				// the palette for its buttons and tags (Vellum text on Ink).
				lr, ok := logoRect(img, page)
				if !ok {
					t.Fatalf("no logo disc on the page")
				}
				fish, ink, vellum := countRGB(img, lr, rgbSeaGlass, 4), countRGB(img, lr, rgbInk, 4), countRGB(img, lr, rgbVellum, 4)
				t.Logf("lockup %v: sea glass %d, ink %d, vellum %d", lr, fish, ink, vellum)
				if fish < 200 {
					t.Errorf("no fish in the lockup (%d sea glass px)", fish)
				}
				switch theme {
				case profile.ThemeLight: // Ink disc and Ink lettering
					if ink < 1800 || vellum > 2 {
						t.Errorf("light: lettering should be Ink (%d Ink, %d Vellum px)", ink, vellum)
					}
				case profile.ThemeDark: // Ink disc only, Vellum lettering
					if ink < 600 || ink > 1500 || vellum < 1000 {
						t.Errorf("dark: want the Ink disc and Vellum lettering (%d Ink, %d Vellum px)", ink, vellum)
					}
				}
				// the tab shows the logo favicon (16 px drawing at 1x)
				var icon image.Image
				waitUntil(t, "tab favicon", func() bool {
					onUI(t, b, func() {
						if c := b.cur(); c != nil {
							icon = c.icon
						}
					})
					return icon != nil
				})
				if icon.Bounds().Dx() != 16 {
					t.Errorf("tab favicon %v, want the 16 px logo", icon.Bounds())
				}
				if n := countRGB(win.Image(), image.Rect(0, 0, 1100, chromeH), rgbSeaGlass, 24); n < 8 {
					t.Errorf("no logo favicon in the tab strip (%d sea glass px)", n)
				}
				quitUI(t, win, done)
			})
		}
	}
}

// The window icon stays the product logo (set by the backend) when the
// tab gets a favicon: the browser never calls SetIcon with site icons,
// as in Chrome and Firefox.
func TestWindowIconIgnoresFavicons(t *testing.T) {
	red := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for i := range red.Pix {
		red.Pix[i] = []byte{0xff, 0, 0, 0xff}[i%4]
	}
	var ico bytes.Buffer
	png.Encode(&ico, red)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/i.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(ico.Bytes())
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<!DOCTYPE html><head><title>Site</title><link rel="icon" href="/i.png"></head><body>site`)
		}
	}))
	defer srv.Close()
	prof, err := profile.Open(profile.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	win := newFancy(900, 600, 1)
	b, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, Home: srv.URL + "/"})
	var icon image.Image
	waitUntil(t, "tab favicon", func() bool {
		onUI(t, b, func() {
			if c := b.cur(); c != nil {
				icon = c.icon
			}
		})
		return icon != nil
	})
	if icon.Bounds().Dx() != 32 {
		t.Errorf("tab favicon %v, want the site's 32 px icon", icon.Bounds())
	}
	// switching tabs and opening an internal page does not set it either
	onUI(t, b, func() { b.openNewTab() })
	waitUntil(t, "new tab", func() bool { return strings.HasPrefix(win.Title(), "New Tab") })
	win.mu.Lock()
	set := win.icon
	win.mu.Unlock()
	if set != nil {
		t.Errorf("the window icon was replaced by %v", set.Bounds())
	}
	quitUI(t, win, done)
}
