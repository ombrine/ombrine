//go:build ios

package platform

func osAccessibilityPrefs() (AccessibilityPrefs, bool) { return AccessibilityPrefs{}, false }
func osWatchAccessibility(check func()) func()         { return func() {} }
