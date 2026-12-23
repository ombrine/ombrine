package platform

import (
	"os"
	"strings"
)

// SystemColorScheme returns the source of the system light/dark
// preference for win: the window itself when it implements ColorSchemer
// (Windows, macOS, headless), else the XDG Desktop Portal over D-Bus on
// Linux/BSD (colorscheme_unix.go), else a fixed "no preference".
// $BROWSER_COLOR_SCHEME=light|dark overrides the system (tests, Xvfb).
// The result may also implement io.Closer (close it when done).
func SystemColorScheme(win Window) ColorSchemer {
	switch strings.ToLower(os.Getenv("BROWSER_COLOR_SCHEME")) {
	case "light":
		return staticScheme(ColorSchemeLight)
	case "dark":
		return staticScheme(ColorSchemeDark)
	}
	if cs, ok := win.(ColorSchemer); ok {
		return cs
	}
	return systemColorScheme()
}

// staticScheme is a ColorSchemer that never changes.
type staticScheme ColorScheme

func (s staticScheme) ColorScheme() ColorScheme             { return ColorScheme(s) }
func (staticScheme) SetColorSchemeHandler(func(ColorScheme)) {}
