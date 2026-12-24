package ui

import (
	"runtime"
	"strings"

	"browser/platform"
)

// The system menu bar (macOS, platform/darwin menu.go): items with a
// shortcut arrive as their KeyEvent and go through shortcut(); the ones
// without arrive as platform.CommandEvent.

// handleCommand runs a menu-bar command.
func (b *Browser) handleCommand(e platform.CommandEvent) {
	switch e.Name {
	case platform.CommandAbout, platform.CommandHelp:
		b.openInternal("about:version") // version, updates and license
	case platform.CommandNewRegularWindow:
		b.openRegularWindow() // alwaysprivate.go
	case platform.CommandBack:
		if !b.phoneBack() { // phone_layout.go: the tab switcher
			b.handleBack() // mobile.go: the system Back button (Android)
		}
	}
}

// macShortcut handles the macOS shortcuts of the menu bar that have no
// equivalent elsewhere: ⌘, (Settings) and ⌘Y (History; ⌘H is Hide).
// addressKey reports whether e focuses the address bar on goos: Ctrl+L
// and Alt+D, as in Chromium; on macOS ⌘L only, as ⌥D types a character.
func addressKey(goos string, e platform.KeyEvent) bool {
	k, m := strings.ToLower(e.Key), e.Mods
	if goos == "darwin" {
		return k == "l" && m.Meta() && !m.Ctrl() && !m.Alt()
	}
	return k == "l" && m.Ctrl() || k == "d" && m.Alt() && !m.Ctrl() && !m.Meta() && !m.Shift()
}

// historyKey reports whether e opens the history on goos with the
// Ctrl+H binding. Not on macOS: ⌘H is the system's Hide, and History is
// ⌘Y there (macShortcut).
func historyKey(goos string, e platform.KeyEvent) bool {
	m := e.Mods
	return goos != "darwin" && strings.ToLower(e.Key) == "h" && m.Ctrl() && !m.Shift()
}

// historyShortcut is the History shortcut as menus show it: ⌘Y on macOS
// (⌘H hides the application there), Ctrl+H elsewhere.
func historyShortcut() string {
	if runtime.GOOS == "darwin" {
		return accelLabel(false, "Y")
	}
	return accelLabel(false, "H")
}

func (b *Browser) macShortcut(e platform.KeyEvent) bool {
	if runtime.GOOS != "darwin" || !e.Mods.Meta() || e.Mods.Ctrl() || e.Mods.Alt() || e.Mods.Shift() {
		return false
	}
	switch strings.ToLower(e.Key) {
	case ",":
		b.openSettings("about:settings")
	case "y":
		b.openInternal("about:history")
	default:
		return false
	}
	return true
}
