//go:build windows || darwin

package platform

// systemColorScheme is the fallback for windows that do not implement
// ColorSchemer (the Windows and macOS backends do).
func systemColorScheme() ColorSchemer { return staticScheme(ColorSchemeNoPreference) }
