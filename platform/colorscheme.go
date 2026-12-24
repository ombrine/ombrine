package platform

import (
	"os"
	"strings"
)

// EnvColorScheme returns the colour scheme forced by
// $BROWSER_COLOR_SCHEME ("light" or "dark"), and ok=false when the
// variable is unset or has another value.
func EnvColorScheme() (ColorScheme, bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BROWSER_COLOR_SCHEME"))) {
	case "light":
		return ColorSchemeLight, true
	case "dark":
		return ColorSchemeDark, true
	}
	return ColorSchemeNoPreference, false
}

// SystemColorScheme returns the source of the system light/dark
// preference for win: the window itself when it implements ColorSchemer
// (Windows, macOS, headless), else the XDG Desktop Portal over D-Bus on
// Linux/BSD (colorscheme_unix.go), else a fixed "no preference".
// $BROWSER_COLOR_SCHEME=light|dark overrides the system (tests, Xvfb).
// The result may also implement io.Closer (close it when done).
func SystemColorScheme(win Window) ColorSchemer {
	if cs, ok := EnvColorScheme(); ok {
		return staticScheme(cs)
	}
	if cs, ok := win.(ColorSchemer); ok {
		return cs
	}
	return systemColorScheme()
}

// staticScheme is a ColorSchemer that never changes.
type staticScheme ColorScheme

func (s staticScheme) ColorScheme() ColorScheme              { return ColorScheme(s) }
func (staticScheme) SetColorSchemeHandler(func(ColorScheme)) {}
