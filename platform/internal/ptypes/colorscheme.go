package ptypes

// ColorScheme is the system's light/dark appearance preference.
type ColorScheme uint8

const (
	// ColorSchemeNoPreference: the system has no preference (or it is
	// unknown); browsers treat it as light.
	ColorSchemeNoPreference ColorScheme = iota
	ColorSchemeLight
	ColorSchemeDark
)

func (c ColorScheme) String() string {
	switch c {
	case ColorSchemeLight:
		return "light"
	case ColorSchemeDark:
		return "dark"
	}
	return "no-preference"
}

// Dark reports whether c is ColorSchemeDark.
func (c ColorScheme) Dark() bool { return c == ColorSchemeDark }

// ColorSchemer reports the system color scheme and its changes. Windows
// (Windows, macOS backends; headless for tests) may implement it; on
// Linux the XDG Desktop Portal provides it (platform.SystemColorScheme).
type ColorSchemer interface {
	// ColorScheme returns the current system scheme.
	ColorScheme() ColorScheme
	// SetColorSchemeHandler registers fn, called from any goroutine after
	// the system scheme changed (repeated values are not reported). nil
	// removes the handler.
	SetColorSchemeHandler(fn func(ColorScheme))
}

// TitleBarThemer is implemented by windows whose system-drawn title bar
// can follow the browser's dark theme (DWMWA_USE_IMMERSIVE_DARK_MODE on
// Windows, NSWindow.appearance on macOS, _GTK_THEME_VARIANT on X11).
type TitleBarThemer interface {
	SetTitleBarDark(dark bool)
}
