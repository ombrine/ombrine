package ui

import (
	"math"

	"browser/gfx"
	"browser/internal/geom"
	"browser/platform"
	"browser/profile"
)

// The light/dark button right of the JavaScript buttons: its icon shows
// the theme preference (half-filled circle: follow the system, sun:
// light, moon: dark); a click opens a small menu with the three choices
// and "Force dark on pages" (the forced dark reading mode, Ctrl+Shift+D).
//
// The choice is Prefs.Theme, the same setting as about:settings'
// "Theme": it sets the browser chrome theme and what every tab's pages
// see through prefers-color-scheme, live, without a reload (theme.go
// applyTheme); "system" follows OS changes live. Every window of the run
// follows the regular profile's setting, private windows included
// (theme.go themePrefs).

// themePrefs is the store whose Theme the windows follow: the run's
// regular profile (a private window's own in-memory copy would drift).
func (b *Browser) themePrefs() *profile.PrefStore { return b.mainPrefs() } // jsbutton.go

// setThemePref stores a theme choice and applies it at once.
func (b *Browser) setThemePref(v string) {
	switch v {
	case profile.ThemeSystem, profile.ThemeLight, profile.ThemeDark:
	default:
		return
	}
	b.theme.pref = v
	b.applyTheme()
	if ps := b.themePrefs(); ps != nil {
		ps.Update(func(p *profile.Prefs) { p.Theme = v }) // other windows follow (theme.go subscription)
	}
	b.pop.dirty, b.dirtyCh = true, true
}

// setForcedDark switches the forced dark reading mode and saves it.
func (b *Browser) setForcedDark(on bool) {
	if b.cfg.ForcedDark != on {
		b.toggleDark() // browser.go: this window's tabs
	}
	if b.prof != nil {
		b.prof.Prefs().Update(func(p *profile.Prefs) { p.ForcedDark = on }) // settings.go applies it to other windows
	}
	b.pop.dirty, b.dirtyCh = true, true
}

// themeItems are the rows of the theme menu.
func (b *Browser) themeItems() []popItem {
	pref := b.theme.pref
	sys := "light"
	if b.theme.sys == platform.ColorSchemeDark {
		sys = "dark"
	}
	return []popItem{
		{kind: itemHeader, label: "Appearance"},
		{kind: itemRadio, id: "theme-system", label: "Use system setting (" + sys + ")", on: pref == profile.ThemeSystem,
			act: func() { b.setThemePref(profile.ThemeSystem) }},
		{kind: itemRadio, id: "theme-light", label: "Light", on: pref == profile.ThemeLight,
			act: func() { b.setThemePref(profile.ThemeLight) }},
		{kind: itemRadio, id: "theme-dark", label: "Dark", on: pref == profile.ThemeDark,
			act: func() { b.setThemePref(profile.ThemeDark) }},
		{kind: itemSep},
		{kind: itemToggle, id: "forced-dark", label: "Force dark on pages", on: b.cfg.ForcedDark, hint: accelLabel(true, "D"),
			act: func() { b.setForcedDark(!b.cfg.ForcedDark) }},
	}
}

// themeName is the theme button's accessible name.
func (b *Browser) themeName() string {
	switch b.theme.pref {
	case profile.ThemeLight:
		return "Theme: light"
	case profile.ThemeDark:
		return "Theme: dark"
	}
	return "Theme: system"
}

// themeTooltip is the theme button's tooltip.
func (b *Browser) themeTooltip() string {
	s := b.themeName() + ". Click to choose light, dark or system"
	if b.cfg.ForcedDark {
		s += " (pages forced dark)"
	}
	return s
}

// paintThemeButton draws the theme button.
func (b *Browser) paintThemeButton(p *painter) {
	r := b.jsButtonRect("theme")
	if b.hoverBtn == "theme" || b.pop.kind == popupTheme {
		p.round(r.Inset(1, 1, 1, 1), 14, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	switch b.theme.pref {
	case profile.ThemeLight:
		paintSunGlyph(p, cx, cy, colIcon)
	case profile.ThemeDark:
		paintMoonGlyph(p, cx, cy, colIcon)
	default:
		// half-filled circle: the system decides
		var c gfx.Path
		c.Arc(cx, cy, 6.5, 0, 2*math.Pi, false)
		p.c.Stroke(&c, gfx.StrokeStyle{Width: 1.5}, colIcon)
		var half gfx.Path
		half.MoveTo(cx, cy-6.5)
		half.Arc(cx, cy, 6.5, -math.Pi/2, math.Pi/2, false)
		half.Close()
		p.c.Fill(&half, gfx.NonZero, colIcon)
	}
	if b.cfg.ForcedDark {
		// a small dot: pages are forced dark
		p.round(geom.RectXYWH(r.Max.X-9.5, r.Min.Y+4.5, 5, 5), 2.5, colFocus)
	}
}

func paintSunGlyph(p *painter, cx, cy float64, col gfx.Paint) {
	var c gfx.Path
	c.Arc(cx, cy, 3.6, 0, 2*math.Pi, false)
	p.c.Fill(&c, gfx.NonZero, col)
	for i := 0; i < 8; i++ {
		a := float64(i) * math.Pi / 4
		s, k := math.Sincos(a)
		p.line(cx+k*5.8, cy+s*5.8, cx+k*7.6, cy+s*7.6, 1.5, col)
	}
}

// paintMoonGlyph draws a crescent: the part of a disc outside a second,
// offset disc.
func paintMoonGlyph(p *painter, cx, cy float64, col gfx.Paint) {
	const r1, r2 = 7.0, 5.6
	dx, dy := 4.2, -3.2 // second disc's centre, relative to the first
	d := math.Hypot(dx, dy)
	phi := math.Atan2(dy, dx)
	alpha := math.Acos((r1*r1 - r2*r2 + d*d) / (2 * d * r1))
	beta := math.Acos((d*d + r2*r2 - r1*r1) / (2 * d * r2))
	var m gfx.Path
	// the outer arc, away from the second disc
	m.Arc(cx, cy, r1, phi+alpha, phi+2*math.Pi-alpha, false)
	// back along the second disc, inside the first
	psi := phi + math.Pi
	m.Arc(cx+dx, cy+dy, r2, psi+beta, psi-beta, true)
	m.Close()
	p.c.Fill(&m, gfx.NonZero, col)
}
