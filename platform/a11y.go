package platform

import (
	"browser/a11y"

	"browser/internal/brand"
)

// AccessibilityOptions describe the application to the platform's
// accessibility API.
type AccessibilityOptions struct {
	AppName string // application name shown by screen readers (default brand.Name)
	Version string
}

// Accessible is implemented by windows whose backend serves the window's
// accessibility tree itself (UI Automation on Windows, NSAccessibility on
// macOS). The window reads hub from its own threads; stop detaches it.
type Accessible interface {
	SetAccessibility(hub *a11y.Hub, opts AccessibilityOptions) (stop func(), err error)
}

// ScreenPositioner is implemented by windows that know where their
// client area is on screen (device px), for screen-coordinate queries of
// assistive technologies.
type ScreenPositioner interface {
	ScreenPosition() (x, y int, ok bool)
}

// StartAccessibility exposes hub to the platform's assistive technologies
// for win: AT-SPI2 over D-Bus on Linux and the BSDs (whatever the window
// backend), the window backend's own provider on Windows and macOS. It
// marks the hub Active while an assistive technology is listening. The
// returned stop function unregisters (safe to call once).
func StartAccessibility(win Window, hub *a11y.Hub, opts AccessibilityOptions) (stop func(), err error) {
	if opts.AppName == "" {
		opts.AppName = brand.Name
	}
	return startAccessibility(win, hub, opts)
}
