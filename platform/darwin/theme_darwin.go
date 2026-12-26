//go:build darwin && !ios

package darwin

import (
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// System light/dark appearance: NSApp.effectiveAppearance matched against
// Aqua/DarkAqua, re-read when the system posts
// AppleInterfaceThemeChangedNotification (distributed notification
// center) and when a view's effective appearance changes.

var theme struct {
	mu       sync.Mutex
	cur      ptypes.ColorScheme
	read     bool
	handlers map[*Window]func(ptypes.ColorScheme)
}

var (
	_ ptypes.ColorSchemer   = (*Window)(nil)
	_ ptypes.TitleBarThemer = (*Window)(nil)
)

// readAppearance returns the application's effective appearance (main
// thread).
func readAppearance() ptypes.ColorScheme {
	if app.nsApp == 0 {
		return ptypes.ColorSchemeNoPreference
	}
	ap := msg(app.nsApp, "effectiveAppearance")
	if ap == 0 {
		return ptypes.ColorSchemeNoPreference
	}
	names := msg(class("NSArray"), "arrayWithObject:", nsString("NSAppearanceNameAqua"))
	names = msg(names, "arrayByAddingObject:", nsString("NSAppearanceNameDarkAqua"))
	best := msg(ap, "bestMatchFromAppearancesWithNames:", names)
	switch goString(best) {
	case "NSAppearanceNameDarkAqua":
		return ptypes.ColorSchemeDark
	case "NSAppearanceNameAqua":
		return ptypes.ColorSchemeLight
	}
	return ptypes.ColorSchemeNoPreference
}

// refreshTheme re-reads the appearance (main thread) and notifies the
// handlers when it changed.
func refreshTheme() {
	var cs ptypes.ColorScheme
	withPool(func() { cs = readAppearance() })
	theme.mu.Lock()
	if theme.read && theme.cur == cs {
		theme.mu.Unlock()
		return
	}
	changed := theme.read
	theme.cur, theme.read = cs, true
	var fns []func(ptypes.ColorScheme)
	for _, fn := range theme.handlers {
		fns = append(fns, fn)
	}
	theme.mu.Unlock()
	if changed {
		for _, fn := range fns {
			fn(cs)
		}
	}
}

// appThemeChanged is the delegate's handler for
// AppleInterfaceThemeChangedNotification. NSApp.effectiveAppearance may
// lag the notification, so the appearance is read again a little later.
func appThemeChanged(self, cmd, note uintptr) {
	defer recoverCallback("themeChanged:")
	refreshTheme()
	time.AfterFunc(250*time.Millisecond, func() { mainAsync(refreshTheme) })
}

// viewAppearanceChanged handles -[NSView viewDidChangeEffectiveAppearance].
func viewAppearanceChanged(self, cmd uintptr) {
	defer recoverCallback("viewDidChangeEffectiveAppearance")
	refreshTheme()
}

// ColorScheme returns the system appearance (platform.ColorSchemer).
func (w *Window) ColorScheme() ptypes.ColorScheme {
	theme.mu.Lock()
	if theme.read {
		cs := theme.cur
		theme.mu.Unlock()
		return cs
	}
	theme.mu.Unlock()
	if mainSync(refreshTheme) != nil {
		return ptypes.ColorSchemeNoPreference
	}
	theme.mu.Lock()
	defer theme.mu.Unlock()
	return theme.cur
}

// SetColorSchemeHandler registers fn for appearance changes (called on
// the main thread).
func (w *Window) SetColorSchemeHandler(fn func(ptypes.ColorScheme)) {
	theme.mu.Lock()
	defer theme.mu.Unlock()
	if theme.handlers == nil {
		theme.handlers = map[*Window]func(ptypes.ColorScheme){}
	}
	if fn == nil {
		delete(theme.handlers, w)
	} else {
		theme.handlers[w] = fn
	}
}

// SetTitleBarDark sets the window's appearance (title bar, traffic
// lights) to DarkAqua or Aqua (platform.TitleBarThemer).
func (w *Window) SetTitleBarDark(dark bool) {
	mainAsync(func() {
		if w.nswin == 0 {
			return
		}
		p := objc_autoreleasePoolPush()
		defer objc_autoreleasePoolPop(p)
		name := "NSAppearanceNameAqua"
		if dark {
			name = "NSAppearanceNameDarkAqua"
		}
		ap := msg(class("NSAppearance"), "appearanceNamed:", nsString(name))
		msg(w.nswin, "setAppearance:", ap)
	})
}
