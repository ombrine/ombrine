package darwin

// Pure-Go keyboard tables and translation (no build tag: unit-tested on
// every OS). macOS virtual key codes are the kVK_* constants of
// <HIToolbox/Events.h>; they name physical key positions (ANSI layout),
// so they map 1:1 onto DOM KeyboardEvent.code values.

import (
	"strconv"
	"unicode/utf8"

	"browser/platform/internal/ptypes"
)

// NSEventModifierFlags (device-independent bits).
const (
	flagCapsLock   = 1 << 16
	flagShift      = 1 << 17
	flagControl    = 1 << 18
	flagOption     = 1 << 19
	flagCommand    = 1 << 20
	flagNumericPad = 1 << 21
	flagHelp       = 1 << 22
	flagFunction   = 1 << 23
)

// Device-dependent modifier bits (NX_DEVICE*KEYMASK from IOLLEvent.h),
// present in the low 16 bits of NSEvent.modifierFlags; they tell left
// and right modifier keys apart.
const (
	devLCtl   = 0x0001
	devLShift = 0x0002
	devRShift = 0x0004
	devLCmd   = 0x0008
	devRCmd   = 0x0010
	devLAlt   = 0x0020
	devRAlt   = 0x0040
	devRCtl   = 0x2000
	devAll    = devLCtl | devLShift | devRShift | devLCmd | devRCmd | devLAlt | devRAlt | devRCtl
)

// Virtual key codes used by the backend logic.
const (
	kvkReturn       = 0x24
	kvkTab          = 0x30
	kvkSpace        = 0x31
	kvkDelete       = 0x33
	kvkEscape       = 0x35
	kvkRightCommand = 0x36
	kvkCommand      = 0x37
	kvkShift        = 0x38
	kvkCapsLock     = 0x39
	kvkOption       = 0x3A
	kvkControl      = 0x3B
	kvkRightShift   = 0x3C
	kvkRightOption  = 0x3D
	kvkRightControl = 0x3E
	kvkFunction     = 0x3F
	kvkANSI_A       = 0x00
	kvkANSI_C       = 0x08
	kvkANSI_V       = 0x09
	kvkANSI_X       = 0x07
	kvkANSI_Z       = 0x06
)

// domCodes maps kVK_* virtual key codes to DOM KeyboardEvent.code.
var domCodes = map[uint16]string{
	0x00: "KeyA", 0x01: "KeyS", 0x02: "KeyD", 0x03: "KeyF", 0x04: "KeyH", 0x05: "KeyG",
	0x06: "KeyZ", 0x07: "KeyX", 0x08: "KeyC", 0x09: "KeyV", 0x0A: "IntlBackslash", 0x0B: "KeyB",
	0x0C: "KeyQ", 0x0D: "KeyW", 0x0E: "KeyE", 0x0F: "KeyR", 0x10: "KeyY", 0x11: "KeyT",
	0x12: "Digit1", 0x13: "Digit2", 0x14: "Digit3", 0x15: "Digit4", 0x16: "Digit6", 0x17: "Digit5",
	0x18: "Equal", 0x19: "Digit9", 0x1A: "Digit7", 0x1B: "Minus", 0x1C: "Digit8", 0x1D: "Digit0",
	0x1E: "BracketRight", 0x1F: "KeyO", 0x20: "KeyU", 0x21: "BracketLeft", 0x22: "KeyI", 0x23: "KeyP",
	0x24: "Enter", 0x25: "KeyL", 0x26: "KeyJ", 0x27: "Quote", 0x28: "KeyK", 0x29: "Semicolon",
	0x2A: "Backslash", 0x2B: "Comma", 0x2C: "Slash", 0x2D: "KeyN", 0x2E: "KeyM", 0x2F: "Period",
	0x30: "Tab", 0x31: "Space", 0x32: "Backquote", 0x33: "Backspace", 0x35: "Escape",
	0x36: "MetaRight", 0x37: "MetaLeft", 0x38: "ShiftLeft", 0x39: "CapsLock", 0x3A: "AltLeft",
	0x3B: "ControlLeft", 0x3C: "ShiftRight", 0x3D: "AltRight", 0x3E: "ControlRight", 0x3F: "Fn",
	0x40: "F17", 0x41: "NumpadDecimal", 0x43: "NumpadMultiply", 0x45: "NumpadAdd",
	0x47: "NumLock", 0x48: "AudioVolumeUp", 0x49: "AudioVolumeDown", 0x4A: "AudioVolumeMute",
	0x4B: "NumpadDivide", 0x4C: "NumpadEnter", 0x4E: "NumpadSubtract", 0x4F: "F18", 0x50: "F19",
	0x51: "NumpadEqual", 0x52: "Numpad0", 0x53: "Numpad1", 0x54: "Numpad2", 0x55: "Numpad3",
	0x56: "Numpad4", 0x57: "Numpad5", 0x58: "Numpad6", 0x59: "Numpad7", 0x5A: "F20",
	0x5B: "Numpad8", 0x5C: "Numpad9", 0x5D: "IntlYen", 0x5E: "IntlRo", 0x5F: "NumpadComma",
	0x60: "F5", 0x61: "F6", 0x62: "F7", 0x63: "F3", 0x64: "F8", 0x65: "F9", 0x66: "Lang2",
	0x67: "F11", 0x68: "Lang1", 0x69: "F13", 0x6A: "F16", 0x6B: "F14", 0x6D: "F10",
	0x6E: "ContextMenu", 0x6F: "F12", 0x71: "F15", 0x72: "Insert", 0x73: "Home", 0x74: "PageUp",
	0x75: "Delete", 0x76: "F4", 0x77: "End", 0x78: "F2", 0x79: "PageDown", 0x7A: "F1",
	0x7B: "ArrowLeft", 0x7C: "ArrowRight", 0x7D: "ArrowDown", 0x7E: "ArrowUp",
}

// namedKeys maps virtual key codes of non-printing keys to their DOM
// KeyboardEvent.key value (independent of the keyboard layout).
var namedKeys = map[uint16]string{
	0x24: "Enter", 0x30: "Tab", 0x33: "Backspace", 0x35: "Escape",
	0x36: "Meta", 0x37: "Meta", 0x38: "Shift", 0x39: "CapsLock", 0x3A: "Alt", 0x3B: "Control",
	0x3C: "Shift", 0x3D: "Alt", 0x3E: "Control", 0x3F: "Fn",
	0x40: "F17", 0x47: "Clear", 0x48: "AudioVolumeUp", 0x49: "AudioVolumeDown", 0x4A: "AudioVolumeMute",
	0x4C: "Enter", 0x4F: "F18", 0x50: "F19", 0x5A: "F20",
	0x60: "F5", 0x61: "F6", 0x62: "F7", 0x63: "F3", 0x64: "F8", 0x65: "F9", 0x66: "Eisu",
	0x67: "F11", 0x68: "KanaMode", 0x69: "F13", 0x6A: "F16", 0x6B: "F14", 0x6D: "F10",
	0x6E: "ContextMenu", 0x6F: "F12", 0x71: "F15", 0x72: "Insert", 0x73: "Home", 0x74: "PageUp",
	0x75: "Delete", 0x76: "F4", 0x77: "End", 0x78: "F2", 0x79: "PageDown", 0x7A: "F1",
	0x7B: "ArrowLeft", 0x7C: "ArrowRight", 0x7D: "ArrowDown", 0x7E: "ArrowUp",
}

// DOMCode returns the DOM KeyboardEvent.code for a macOS virtual key
// code, or "" if unknown.
func DOMCode(keyCode uint16) string { return domCodes[keyCode] }

// ModsFromFlags translates NSEvent.modifierFlags to ptypes.Mods.
// Command is reported as Meta and Option as Alt (as browsers do on
// macOS); there is no AltGraph or NumLock on macOS keyboards.
func ModsFromFlags(flags uint64) ptypes.Mods {
	var m ptypes.Mods
	if flags&flagShift != 0 {
		m |= ptypes.ModShift
	}
	if flags&flagControl != 0 {
		m |= ptypes.ModCtrl
	}
	if flags&flagOption != 0 {
		m |= ptypes.ModAlt
	}
	if flags&flagCommand != 0 {
		m |= ptypes.ModMeta
	}
	if flags&flagCapsLock != 0 {
		m |= ptypes.ModCapsLock
	}
	return m
}

// KeyValue computes DOM KeyboardEvent.key for a key event.
//
// chars and charsIgnoringMods are NSEvent.characters and
// NSEvent.charactersIgnoringModifiers. Non-printing keys get their
// layout-independent name. For printing keys the produced character is
// used, except that with Control or Command held (which yield control
// characters or are shortcuts) the character without modifiers (Shift
// still applied) is used, as Chrome and Safari do. An empty character
// string on a key press means a dead key (e.g. Option+E on a US layout).
func KeyValue(keyCode uint16, chars, charsIgnoringMods string, mods ptypes.Mods) string {
	if k, ok := namedKeys[keyCode]; ok {
		return k
	}
	// F21-F35 have no HIToolbox kVK_* code; AppKit reports them via
	// NSF1FunctionKey..NSF35FunctionKey (U+F704..U+F726).
	if k := appKitFunctionKey(charsIgnoringMods); k != "" {
		return k
	}
	if k := appKitFunctionKey(chars); k != "" {
		return k
	}
	if mods&(ptypes.ModCtrl|ptypes.ModMeta) != 0 {
		switch {
		case printable(charsIgnoringMods):
			return charsIgnoringMods
		case printable(chars):
			return chars
		case chars == "" && charsIgnoringMods == "":
			return "Dead"
		}
		return "Unidentified"
	}
	switch {
	case chars == "":
		return "Dead"
	case printable(chars):
		return chars
	case printable(charsIgnoringMods):
		return charsIgnoringMods
	}
	return "Unidentified"
}

// appKitFunctionKey maps AppKit's NSF1FunctionKey..NSF35FunctionKey
// private-use code points (U+F704..U+F726) to "F1".."F35".
func appKitFunctionKey(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 || n != len(s) || r < 0xF704 || r > 0xF726 {
		return ""
	}
	return "F" + strconv.Itoa(int(r-0xF704+1))
}

// printable reports whether s is non-empty text without control
// characters or AppKit function-key code points (U+F700..U+F8FF).
func printable(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7F || (r >= 0xF700 && r <= 0xF8FF) || (r >= 0x80 && r < 0xA0) {
			return false
		}
	}
	return true
}

// FilterText removes control characters and function-key code points
// from text produced by the input system; inserted text never contains
// them (Enter, Tab and Backspace are key events, not text).
func FilterText(s string) string {
	if printable(s) {
		return s
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r == utf8.RuneError || r < 0x20 || r == 0x7F || (r >= 0xF700 && r <= 0xF8FF) || (r >= 0x80 && r < 0xA0) {
			continue
		}
		out = append(out, r)
	}
	return string(out)
}

// IsModifierKey reports whether keyCode is a modifier key (delivered by
// AppKit as flagsChanged: rather than keyDown:/keyUp:).
func IsModifierKey(keyCode uint16) bool {
	switch keyCode {
	case kvkCommand, kvkRightCommand, kvkShift, kvkRightShift, kvkOption, kvkRightOption,
		kvkControl, kvkRightControl, kvkCapsLock, kvkFunction:
		return true
	}
	return false
}

// ModifierKeyDown decides, for a flagsChanged: event of modifier key
// keyCode with the new modifierFlags, whether the key is now pressed.
// Left and right keys are told apart through the device-dependent bits
// when present. CapsLock reports its lock state (pressed = lock on), as
// AppKit only reports changes of the lock.
func ModifierKeyDown(keyCode uint16, flags uint64) bool {
	var dev, generic uint64
	switch keyCode {
	case kvkShift:
		dev, generic = devLShift, flagShift
	case kvkRightShift:
		dev, generic = devRShift, flagShift
	case kvkControl:
		dev, generic = devLCtl, flagControl
	case kvkRightControl:
		dev, generic = devRCtl, flagControl
	case kvkOption:
		dev, generic = devLAlt, flagOption
	case kvkRightOption:
		dev, generic = devRAlt, flagOption
	case kvkCommand:
		dev, generic = devLCmd, flagCommand
	case kvkRightCommand:
		dev, generic = devRCmd, flagCommand
	case kvkCapsLock:
		return flags&flagCapsLock != 0
	case kvkFunction:
		return flags&flagFunction != 0
	default:
		return false
	}
	if flags&devAll != 0 {
		return flags&dev != 0
	}
	return flags&generic != 0
}

// KeyEventFor builds the KeyEvent (without Text) for a keyDown:/keyUp:
// NSEvent.
func KeyEventFor(keyCode uint16, chars, charsIgnoringMods string, flags uint64, down, repeat bool) ptypes.KeyEvent {
	mods := ModsFromFlags(flags)
	return ptypes.KeyEvent{
		Key:     KeyValue(keyCode, chars, charsIgnoringMods, mods),
		Code:    DOMCode(keyCode),
		Mods:    mods,
		Down:    down,
		Repeat:  repeat && down,
		Keycode: uint32(keyCode),
	}
}

// ModifierKeyEvent builds the KeyEvent for a flagsChanged: NSEvent; ok
// is false when keyCode is not a modifier key.
func ModifierKeyEvent(keyCode uint16, flags uint64) (ptypes.KeyEvent, bool) {
	if !IsModifierKey(keyCode) {
		return ptypes.KeyEvent{}, false
	}
	return ptypes.KeyEvent{
		Key:     namedKeys[keyCode],
		Code:    domCodes[keyCode],
		Mods:    ModsFromFlags(flags),
		Down:    ModifierKeyDown(keyCode, flags),
		Keycode: uint32(keyCode),
	}, true
}

// editAction describes a key equivalent of the standard Edit menu. When
// the user picks the menu item with the mouse, the backend synthesizes
// the corresponding Command+key KeyEvent pair so that the application
// handles menu and keyboard the same way.
type editAction struct {
	Selector string
	Key      string
	Code     string
	KeyCode  uint16
	Shift    bool
}

var editActions = []editAction{
	{"cut:", "x", "KeyX", kvkANSI_X, false},
	{"copy:", "c", "KeyC", kvkANSI_C, false},
	{"paste:", "v", "KeyV", kvkANSI_V, false},
	{"selectAll:", "a", "KeyA", kvkANSI_A, false},
	{"undo:", "z", "KeyZ", kvkANSI_Z, false},
	{"redo:", "z", "KeyZ", kvkANSI_Z, true},
}

// SyntheticShortcut returns the Down and Up KeyEvents equivalent to the
// Edit-menu action with the given selector, for actions not triggered by
// a key press.
func SyntheticShortcut(selector string) (down, up ptypes.KeyEvent, ok bool) {
	for _, a := range editActions {
		if a.Selector != selector {
			continue
		}
		m := ptypes.ModMeta
		if a.Shift {
			m |= ptypes.ModShift
		}
		down = ptypes.KeyEvent{Key: a.Key, Code: a.Code, Mods: m, Down: true, Keycode: uint32(a.KeyCode)}
		up = down
		up.Down = false
		return down, up, true
	}
	return down, up, false
}
