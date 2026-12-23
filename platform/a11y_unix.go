//go:build !windows && !darwin

package platform

import (
	"browser/a11y"
	"browser/platform/atspi"
)

func startAccessibility(win Window, hub *a11y.Hub, opts AccessibilityOptions) (func(), error) {
	var pos func() (int, int, bool)
	if sp, ok := win.(ScreenPositioner); ok {
		pos = sp.ScreenPosition
	}
	b, err := atspi.Start(hub, atspi.Options{AppName: opts.AppName, Version: opts.Version, ScreenPosition: pos})
	if err != nil {
		return func() {}, err
	}
	return b.Stop, nil
}
