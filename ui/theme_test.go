package ui

import (
	"context"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/gfx"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// TestThemeTokenCoverage: chrome colours come from theme tokens only.
func TestThemeTokenCoverage(t *testing.T) {
	lit := regexp.MustCompile(`\brgb\(\s*\d|\bSolidRGBA\(\s*\d|\bcolor\.N?RGBA\{\s*\d|\bcolor\.Gray\{|\bcolor\.(White|Black)\b`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "theme.go" {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			code, _, _ := strings.Cut(line, "//")
			if lit.MatchString(code) {
				t.Errorf("%s:%d: colour literal outside theme.go: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// over composites a translucent colour over an opaque one.
func over(top, bottom gfx.Solid) gfx.Solid {
	a := float64(top.A) / 255
	mix := func(t, b uint8) uint8 { return uint8(float64(t)*a + float64(b)*(1-a) + 0.5) }
	return gfx.Solid{R: mix(top.R, bottom.R), G: mix(top.G, bottom.G), B: mix(top.B, bottom.B), A: 255}
}

// TestThemeContrast checks the palettes against WCAG AA: 4.5:1 for text,
// 3:1 for icons, focus indicators and other non-text UI.
func TestThemeContrast(t *testing.T) {
	for _, th := range []*Theme{&themeLight, &themeDark, &themePrivate} {
		check := func(what string, fg, bg gfx.Solid, min float64) {
			t.Helper()
			if c := contrast(fg, bg); c < min {
				t.Errorf("%s: %s contrast %.2f < %.1f", th.Name, what, c, min)
			}
		}
		surfaces := map[string]gfx.Solid{"Chrome": th.Chrome, "Toolbar": th.Toolbar, "TabActive": th.TabActive,
			"TabIdle": th.TabIdle, "Field": th.Field, "Popup": th.Popup, "PopHover": th.PopHover,
			"Hover/Toolbar": over(th.Hover, th.Toolbar), "SelRow/Popup": over(th.SelRow, th.Popup)}
		for name, bg := range surfaces {
			check("Text on "+name, th.Text, bg, 4.5)
			check("Icon on "+name, th.Icon, bg, 3)
		}
		for _, name := range []string{"Toolbar", "Field", "Popup", "TabActive", "Chrome"} {
			check("TextDim on "+name, th.TextDim, surfaces[name], 4.5)
		}
		for _, name := range []string{"Field", "Popup", "Toolbar"} {
			check("Link on "+name, th.Link, surfaces[name], 4.5)
			check("Warn on "+name, th.Warn, surfaces[name], 4.5)
			check("Error on "+name, th.Error, surfaces[name], 4.5)
			check("Secure on "+name, th.Secure, surfaces[name], 3)
			check("UserCA on "+name, th.UserCA, surfaces[name], 3)
			check("UserCA on Hover/"+name, th.UserCA, over(th.Hover, surfaces[name]), 3)
			check("Focus on "+name, th.Focus, surfaces[name], 3)
		}
		check("OnAccent on Focus", th.OnAccent, th.Focus, 4.5)
		check("OnBadge on Badge", th.OnBadge, th.Badge, 4.5)
		check("Progress on Toolbar", th.Progress, th.Toolbar, 3)
		check("Text on selection", th.Text, over(th.Sel, th.Field), 4.5)
		for _, bg := range []gfx.Solid{rgb(255, 255, 255), rgb(0, 0, 0)} {
			check("ToastText on Toast", th.ToastText, over(th.Toast, bg), 4.5)
		}
		for i, g := range th.Groups {
			check("group title on "+groupColors[i].name, th.GroupText[i], g, 4.5)
		}
	}
	// the private window is told apart by its accent
	if themePrivate.Focus == themeDark.Focus || themePrivate.Chrome == themeDark.Chrome {
		t.Error("private theme not distinct from dark")
	}
}

func TestEffectiveDark(t *testing.T) {
	for _, c := range []struct {
		pref string
		sys  platform.ColorScheme
		want bool
	}{
		{profile.ThemeSystem, platform.ColorSchemeDark, true},
		{profile.ThemeSystem, platform.ColorSchemeLight, false},
		{profile.ThemeSystem, platform.ColorSchemeNoPreference, false},
		{"", platform.ColorSchemeDark, true}, // unset follows the system
		{profile.ThemeLight, platform.ColorSchemeDark, false},
		{profile.ThemeDark, platform.ColorSchemeLight, true},
		{"bogus", platform.ColorSchemeDark, true},
	} {
		if got := effectiveDark(c.pref, c.sys); got != c.want {
			t.Errorf("effectiveDark(%q, %v) = %v", c.pref, c.sys, got)
		}
	}
}

// TestThemeLiveSwitch follows the system setting and the Theme
// preference: chrome colours, the title bar and the pages'
// prefers-color-scheme change without a restart.
func TestThemeLiveSwitch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Scheme</title><p>hi</p>`))
	}))
	defer srv.Close()
	win := headless.New(800, 600)
	prof := profile.OpenInMemory()
	bch := make(chan *Browser, 1)
	done := make(chan error, 1)
	go func() {
		done <- run(Config{Window: win, Home: srv.URL + "/", Width: 800, Height: 530, Profile: prof},
			func(b *Browser) { bch <- b })
	}()
	b := <-bch
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !strings.HasPrefix(win.Title(), "Scheme") {
		time.Sleep(20 * time.Millisecond)
	}
	prefersDark := func() bool {
		ch := make(chan *engine.Page, 1)
		b.postUser(func() { ch <- b.cur().page })
		p := <-ch
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var dark bool
		if !p.Do(ctx, func(d *engine.Doc) { dark = d.PrefersDark() }) {
			t.Fatal("Do failed")
		}
		return dark
	}
	// toolbar pixel: right of the window, below the tab strip
	toolbarPx := func() color.RGBA {
		img := win.Image()
		if img == nil {
			return color.RGBA{}
		}
		return img.RGBAAt(1, int((tabH+4)*b.scale))
	}
	waitFor := func(what string, th *Theme, dark bool) {
		t.Helper()
		want := color.RGBA(th.Toolbar)
		var px color.RGBA
		var pd bool
		for i := 0; i < 200; i++ {
			px, pd = toolbarPx(), prefersDark()
			if px == want && pd == dark && win.TitleBarDark() == th.Dark {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s: toolbar %v want %v, page dark %v want %v, title bar dark %v", what, px, want, pd, dark, win.TitleBarDark())
	}
	waitFor("start", &themeLight, false)
	win.SetColorScheme(platform.ColorSchemeDark)
	waitFor("system dark", &themeDark, true)
	// a new tab starts dark
	win.Inject(platform.KeyEvent{Key: "t", Mods: accelMod(), Down: true})
	win.Inject(platform.KeyEvent{Key: "t", Mods: accelMod()})
	waitFor("new tab", &themeDark, true)
	// the preference overrides the system
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.Theme = profile.ThemeLight }); err != nil {
		t.Fatal(err)
	}
	waitFor("pref light", &themeLight, false)
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.Theme = profile.ThemeSystem }); err != nil {
		t.Fatal(err)
	}
	waitFor("pref system", &themeDark, true)
	win.SetColorScheme(platform.ColorSchemeLight)
	waitFor("system light", &themeLight, false)
	win.Inject(platform.KeyEvent{Key: "q", Mods: accelMod(), Down: true})
	win.Inject(platform.KeyEvent{Key: "q", Mods: accelMod()})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl+Q did not quit")
	}
}

// TestThemePrivateWindow: a private window uses the private theme while
// pages keep following the light/dark setting.
func TestThemePrivateWindow(t *testing.T) {
	b := &Browser{cfg: Config{Private: true}}
	b.theme.private = true
	b.theme.pref = profile.ThemeSystem
	b.win = headless.New(100, 100)
	b.theme.sys = platform.ColorSchemeLight
	b.applyTheme()
	if b.chromeTheme() != &themePrivate || b.pagesPreferDark() {
		t.Fatalf("private light: theme %s, pages dark %v", b.chromeTheme().Name, b.pagesPreferDark())
	}
	b.theme.sys = platform.ColorSchemeDark
	b.applyTheme()
	if b.chromeTheme() != &themePrivate || !b.pagesPreferDark() {
		t.Fatalf("private dark: theme %s, pages dark %v", b.chromeTheme().Name, b.pagesPreferDark())
	}
}

// TestForcedDarkShortcutSaves: Ctrl+Shift+D saves "Force dark on pages"
// like the Theme menu and the about:settings checkbox, so it survives a
// restart.
func TestForcedDarkShortcutSaves(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Plain</title><p>text`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	win := newFancy(800, 500, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Quiet: true})
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "Plain") })
	for _, want := range []bool{true, false} {
		pressKey(win, "D", accelMod()|platform.ModShift)
		waitUntil(t, "saved", func() bool { return prof.Prefs().Get().ForcedDark == want })
		var on bool
		onUI(t, b, func() { on = b.cfg.ForcedDark })
		if on != want {
			t.Errorf("window forced dark %v, want %v", on, want)
		}
	}
	quitUI(t, win, done)
}
