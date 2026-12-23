//go:build windows || darwin

package platform

import (
	"errors"

	"browser/a11y"
)

// nativeAccessible is implemented by the Windows and macOS window
// backends, which cannot import platform (and so cannot use
// AccessibilityOptions): they take the application name directly.
type nativeAccessible interface {
	SetAccessibility(hub *a11y.Hub, appName string) (stop func(), err error)
}

func startAccessibility(win Window, hub *a11y.Hub, opts AccessibilityOptions) (func(), error) {
	if a, ok := win.(nativeAccessible); ok {
		return a.SetAccessibility(hub, opts.AppName)
	}
	if a, ok := win.(Accessible); ok {
		return a.SetAccessibility(hub, opts)
	}
	return func() {}, errors.New("platform: accessibility not supported by this window")
}
