package platform

import (
	"image/color"
	"os"
	"strings"
	"sync"
	"time"
)

// AccessibilityPrefs are the user's display accessibility settings, which
// pages see through the prefers-reduced-motion, prefers-reduced-
// transparency, prefers-contrast and forced-colors media queries.
type AccessibilityPrefs struct {
	ReducedMotion       bool
	ReducedTransparency bool
	HighContrast        bool   // a high-contrast theme or "increase contrast" is on
	ForcedColors        bool   // the OS forces its own colors (Windows high contrast)
	Contrast            string // "", "more", "less", "custom"
	// Palette is the forced colors palette when the OS has one (nil: the
	// browser's default high-contrast palette).
	Palette *ForcedPalette
}

// ForcedPalette is the OS high-contrast palette (CSS system colors).
type ForcedPalette struct {
	Canvas, CanvasText                   color.RGBA
	LinkText, VisitedText, ActiveText    color.RGBA
	ButtonFace, ButtonText, ButtonBorder color.RGBA
	Field, FieldText                     color.RGBA
	Highlight, HighlightText             color.RGBA
	GrayText                             color.RGBA
}

// Equal reports whether p and q are the same settings.
func (p AccessibilityPrefs) Equal(q AccessibilityPrefs) bool {
	if p.ReducedMotion != q.ReducedMotion || p.ReducedTransparency != q.ReducedTransparency ||
		p.HighContrast != q.HighContrast || p.ForcedColors != q.ForcedColors || p.Contrast != q.Contrast {
		return false
	}
	if (p.Palette == nil) != (q.Palette == nil) {
		return false
	}
	return p.Palette == nil || *p.Palette == *q.Palette
}

// AccessibilityPreferences returns the OS accessibility display settings
// (ok false when the platform could not tell; the zero value is then "no
// preference"). Environment overrides for tests:
// BROWSER_REDUCED_MOTION=1|0, BROWSER_REDUCED_TRANSPARENCY=1|0,
// BROWSER_CONTRAST=more|less|custom|no-preference, BROWSER_FORCED_COLORS=1|0.
// On Linux and the BSDs the first call connects to the session bus (XDG
// Desktop Portal, bounded wait).
func AccessibilityPreferences() (AccessibilityPrefs, bool) {
	p, ok := osAccessibilityPrefs()
	return applyAccessibilityEnv(p, ok)
}

// WatchAccessibilityPreferences calls fn (on a background goroutine) with
// the new settings whenever they change, until stop is called.
func WatchAccessibilityPreferences(fn func(AccessibilityPrefs)) (stop func()) {
	var mu sync.Mutex
	last, _ := AccessibilityPreferences()
	check := func() {
		p, _ := AccessibilityPreferences()
		mu.Lock()
		if p.Equal(last) {
			mu.Unlock()
			return
		}
		last = p
		mu.Unlock()
		fn(p)
	}
	return osWatchAccessibility(check)
}

func envBool(name string) (v, set bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on", "reduce", "active":
		return true, true
	case "0", "false", "no", "off", "no-preference", "none":
		return false, true
	}
	return false, false
}

func applyAccessibilityEnv(p AccessibilityPrefs, ok bool) (AccessibilityPrefs, bool) {
	if v, set := envBool("BROWSER_REDUCED_MOTION"); set {
		p.ReducedMotion, ok = v, true
	}
	if v, set := envBool("BROWSER_REDUCED_TRANSPARENCY"); set {
		p.ReducedTransparency, ok = v, true
	}
	switch c := strings.ToLower(strings.TrimSpace(os.Getenv("BROWSER_CONTRAST"))); c {
	case "more", "less", "custom":
		p.Contrast, ok = c, true
		p.HighContrast = c == "more"
	case "no-preference", "none":
		p.Contrast, p.HighContrast, ok = "", false, true
	}
	if v, set := envBool("BROWSER_FORCED_COLORS"); set {
		p.ForcedColors, ok = v, true
		if !v {
			p.Palette = nil
		}
	}
	return p, ok
}

// pollAccessibility runs check every interval until stop (platforms
// without change notifications).
func pollAccessibility(check func(), interval time.Duration) func() {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				check()
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}
