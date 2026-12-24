package darwin

import "strings"

// isBundledExecutable reports whether exe (os.Executable) is the program
// of an application bundle (<name>.app/Contents/MacOS/<program>), whose
// Dock icon comes from the bundle's AppIcon.icns (cmd/mkapp).
func isBundledExecutable(exe string) bool {
	i := strings.Index(exe, ".app/Contents/MacOS/")
	return i > 0 && !strings.Contains(exe[i+len(".app/Contents/MacOS/"):], "/")
}
