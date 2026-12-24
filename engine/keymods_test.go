package engine

import "browser/platform"

// primaryMod is the shortcut modifier of the build's default editing
// bindings: ⌘ with the macOS bindings (darwin), Ctrl elsewhere. Tests
// that press Copy, Paste, Select All... use it so the darwin bindings
// are tested on a Mac.
func primaryMod() platform.Mods {
	if keymapMacDefault {
		return platform.ModMeta
	}
	return platform.ModCtrl
}

// docEndKey is the key that moves the caret to the end of an editable
// element with the default bindings: ⌘↓ on macOS, Ctrl+End elsewhere.
func docEndKey() (string, platform.Mods) {
	if keymapMacDefault {
		return "ArrowDown", platform.ModMeta
	}
	return "End", platform.ModCtrl
}
