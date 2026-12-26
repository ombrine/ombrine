//go:build darwin && !ios

package platform

import (
	"time"

	"browser/platform/darwin"
)

// macOS: NSWorkspace accessibilityDisplayShouldReduceMotion,
// ...IncreaseContrast (prefers-contrast: more) and ...ReduceTransparency
// (platform/darwin), re-read by a slow poll. macOS has no forced colors
// mode.

func osAccessibilityPrefs() (AccessibilityPrefs, bool) {
	o, ok := darwin.AccessibilityDisplayOptions()
	if !ok {
		return AccessibilityPrefs{}, false
	}
	p := AccessibilityPrefs{ReducedMotion: o.ReduceMotion, ReducedTransparency: o.ReduceTransparency, HighContrast: o.IncreaseContrast}
	if o.IncreaseContrast {
		p.Contrast = "more"
	}
	return p, true
}

func osWatchAccessibility(check func()) func() { return pollAccessibility(check, 3*time.Second) }
