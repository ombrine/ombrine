package ui

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
)

// fakeAddedRoots makes Browser.verifiedByAddedRoot answer from hosts.
func fakeAddedRoots(t *testing.T, hosts ...string) {
	t.Helper()
	set := map[string]bool{}
	for _, h := range hosts {
		set[h] = true
	}
	addedRootsForTest = func(host string) bool { return set[host] }
	t.Cleanup(func() { addedRootsForTest = nil })
}

// A secure page verified by a certificate authority the user added gets
// its own address bar state; an ordinary root, an error page, a pending
// navigation, http and a site with a warning do not.
func TestTabSecurityKindUserCA(t *testing.T) {
	const lab, lookalike = "https://lab.example/", "https://xn--80ak6aa92e.com/"
	fakeAddedRoots(t, "lab.example", "xn--80ak6aa92e.com")
	b := &Browser{}
	for _, c := range []struct {
		url  string
		sec  tabSec
		want siteKind
	}{
		{lab, tabSec{}, siteSecureUserCA},
		{lab, tabSec{url: lab}, siteSecureUserCA},
		{"https://public.example/", tabSec{}, siteSecure}, // an ordinary (system) root
		{lab, tabSec{url: lab, state: engine.PageSecurity{ErrorPage: true}}, siteError},
		{lab, tabSec{url: lab, state: engine.PageSecurity{ErrorPage: true, CertError: true}}, siteInsecure},
		{lab, tabSec{url: lab, state: engine.PageSecurity{Pending: true}}, sitePending},
		{"http://lab.example/", tabSec{}, siteInsecure},
		// a site warning wins: paintSiteIcon draws the warning triangle
		{lookalike, tabSec{}, siteSecure},
	} {
		tb := &tab{url: c.url, sec: c.sec}
		if got := b.tabSecurityKind(tb); got != c.want {
			t.Errorf("%s %+v: kind %v, want %v", c.url, c.sec, got, c.want)
		}
	}
	if got := b.tabSecurityKind(nil); got != siteNone {
		t.Errorf("no tab: kind %v", got)
	}

	// the tooltip names the state; other secure pages keep the usual one
	tip := func(u string) string {
		b.tabs, b.active = []*tab{{url: u}}, 0
		return b.toolbarTooltip("siteinfo")
	}
	if got := tip(lab); got != "Secure connection, verified by a certificate you added" {
		t.Errorf("tooltip %q", got)
	}
	if got := tip("https://public.example/"); got != "View site information" {
		t.Errorf("ordinary root: tooltip %q", got)
	}

	// the popup's "Verified by a certificate you added" row has the
	// same icon; none for an ordinary root or a site with a warning
	userRow := func(u string) (popItem, bool) {
		b.pop.tab, b.pop.url = &tab{url: u}, u
		for _, it := range b.siteInfoItems() {
			if it.id == "userca" {
				return it, true
			}
		}
		return popItem{}, false
	}
	if it, ok := userRow(lab); !ok || it.icon != siteSecureUserCA || it.label != "Verified by a certificate you added" {
		t.Errorf("user CA row %+v, %v", it, ok)
	}
	for _, u := range []string{"https://public.example/", lookalike} {
		if it, ok := userRow(u); ok {
			t.Errorf("%s: user CA row %+v", u, it)
		}
	}
}

// renderSiteGlyph draws the site icon of kind as the address bar does,
// on the theme's field, 24 chrome px square at scale.
func renderSiteGlyph(th *Theme, kind siteKind, scale float64) *image.RGBA {
	n := int(24 * scale)
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	p := &painter{c: gfx.NewCanvas(img), size: 13, scale: scale}
	p.c.SetTransform(geom.Scale(scale, scale))
	p.rect(geom.RectXYWH(0, 0, 24, 24), th.Field)
	col := th.Secure
	if kind == siteSecureUserCA {
		col = th.UserCA
	}
	(&Browser{}).paintSiteGlyph(p, kind, 12, 12, col)
	return img
}

// TestSiteGlyphUserCA: the user CA padlock differs from the ordinary one
// by colour and by its dot (not by colour alone), in every theme at 1x
// and 2x. With UI_SHOT_DIR, saves a sheet (ordinary above, user CA
// below; light, dark, private; 1x then 2x, enlarged).
func TestSiteGlyphUserCA(t *testing.T) {
	themes := []*Theme{&themeLight, &themeDark, &themePrivate}
	var cells [2][]*image.RGBA
	for _, th := range themes {
		if th.UserCA == th.Secure || th.UserCA == th.Warn || th.UserCA == th.Error {
			t.Errorf("%s: UserCA colour is not distinct", th.Name)
		}
		for _, scale := range []float64{1, 2} {
			std := renderSiteGlyph(th, siteSecure, scale)
			ca := renderSiteGlyph(th, siteSecureUserCA, scale)
			cells[0], cells[1] = append(cells[0], std), append(cells[1], ca)
			at := func(img *image.RGBA, x, y float64) color.Color {
				return img.At(int(x*scale), int(y*scale))
			}
			// the padlock body (centre 12,15.5) takes the glyph colour
			if d := near(at(std, 12, 15.5), th.Secure); d > 30 {
				t.Errorf("%s %vx: ordinary padlock body off by %d", th.Name, scale, d)
			}
			if d := near(at(ca, 12, 15.5), th.UserCA); d > 30 {
				t.Errorf("%s %vx: user CA padlock body off by %d", th.Name, scale, d)
			}
			// the dot (centre 19.5,6.5): drawn only on the user CA padlock
			if d := near(at(ca, 19.5, 6.5), th.UserCA); d > 30 {
				t.Errorf("%s %vx: user CA dot off by %d", th.Name, scale, d)
			}
			if d := near(at(std, 19.5, 6.5), th.Field); d > 10 {
				t.Errorf("%s %vx: ordinary padlock has something at the dot (%d)", th.Name, scale, d)
			}
			// shape, not only colour: the user CA glyph covers pixels
			// the ordinary one leaves as background
			extra := 0
			for y := 0; y < std.Rect.Dy(); y++ {
				for x := 0; x < std.Rect.Dx(); x++ {
					if near(std.At(x, y), th.Field) < 10 && near(ca.At(x, y), th.Field) > 60 {
						extra++
					}
				}
			}
			if extra < int(8*scale*scale) {
				t.Errorf("%s %vx: only %d pixels tell the shapes apart", th.Name, scale, extra)
			}
		}
	}
	dir := os.Getenv("UI_SHOT_DIR")
	if dir == "" {
		return
	}
	const zoom, cell = 4, 24 * 2 * 4
	sheet := image.NewRGBA(image.Rect(0, 0, cell*len(cells[0]), cell*2))
	for row := range cells {
		for i, img := range cells[row] {
			z := zoom * 2 / (img.Rect.Dx() / 24) // 1x cells enlarged twice as much
			for y := 0; y < img.Rect.Dy()*z; y++ {
				for x := 0; x < img.Rect.Dx()*z; x++ {
					sheet.Set(i*cell+x, row*cell+y, img.At(x/z, y/z))
				}
			}
		}
	}
	f, err := os.Create(filepath.Join(dir, "site-icon-user-ca.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, sheet); err != nil {
		t.Fatal(err)
	}
}
