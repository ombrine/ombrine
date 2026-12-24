package android

import (
	"unicode"

	"browser/platform/internal/ptypes"
)

// Android KeyEvent meta state bits.
const (
	metaShift    = 0x1
	metaAlt      = 0x2
	metaSym      = 0x4
	metaCtrl     = 0x1000
	metaMeta     = 0x10000
	metaCapsLock = 0x100000
	metaNumLock  = 0x200000
)

func modsFromMeta(meta int) ptypes.Mods {
	var m ptypes.Mods
	if meta&metaShift != 0 {
		m |= ptypes.ModShift
	}
	if meta&metaAlt != 0 {
		m |= ptypes.ModAlt
	}
	if meta&metaCtrl != 0 {
		m |= ptypes.ModCtrl
	}
	if meta&metaMeta != 0 {
		m |= ptypes.ModMeta
	}
	if meta&metaCapsLock != 0 {
		m |= ptypes.ModCapsLock
	}
	if meta&metaNumLock != 0 {
		m |= ptypes.ModNumLock
	}
	return m
}

// namedKeys maps Android keycodes of non-printing keys to DOM key and
// code values.
var namedKeys = map[int][2]string{
	3:   {"GoHome", ""},
	19:  {"ArrowUp", "ArrowUp"},
	20:  {"ArrowDown", "ArrowDown"},
	21:  {"ArrowLeft", "ArrowLeft"},
	22:  {"ArrowRight", "ArrowRight"},
	23:  {"Enter", "Enter"}, // DPAD_CENTER
	57:  {"Alt", "AltLeft"},
	58:  {"Alt", "AltRight"},
	59:  {"Shift", "ShiftLeft"},
	60:  {"Shift", "ShiftRight"},
	61:  {"Tab", "Tab"},
	66:  {"Enter", "Enter"},
	67:  {"Backspace", "Backspace"},
	84:  {"BrowserSearch", ""},
	92:  {"PageUp", "PageUp"},
	93:  {"PageDown", "PageDown"},
	111: {"Escape", "Escape"},
	112: {"Delete", "Delete"},
	113: {"Control", "ControlLeft"},
	114: {"Control", "ControlRight"},
	115: {"CapsLock", "CapsLock"},
	116: {"ScrollLock", "ScrollLock"},
	117: {"Meta", "MetaLeft"},
	118: {"Meta", "MetaRight"},
	120: {"PrintScreen", "PrintScreen"},
	121: {"Pause", "Pause"},
	122: {"Home", "Home"},
	123: {"End", "End"},
	124: {"Insert", "Insert"},
	125: {"BrowserForward", "BrowserForward"},
	143: {"NumLock", "NumLock"},
	160: {"Enter", "NumpadEnter"},
	164: {"AudioVolumeMute", "AudioVolumeMute"},
	168: {"ZoomIn", ""},
	169: {"ZoomOut", ""},
	174: {"ContextMenu", "ContextMenu"},
	82:  {"ContextMenu", "ContextMenu"}, // MENU
}

// codeOf returns the DOM code of a printing key's Android keycode.
func codeOf(kc int) string {
	switch {
	case kc >= 29 && kc <= 54: // A..Z
		return "Key" + string(rune('A'+kc-29))
	case kc >= 7 && kc <= 16: // 0..9
		return "Digit" + string(rune('0'+kc-7))
	case kc >= 144 && kc <= 153: // NUMPAD_0..9
		return "Numpad" + string(rune('0'+kc-144))
	case kc >= 131 && kc <= 142: // F1..F12
		return fName(kc - 130)
	}
	switch kc {
	case 62:
		return "Space"
	case 55:
		return "Comma"
	case 56:
		return "Period"
	case 68:
		return "Backquote"
	case 69:
		return "Minus"
	case 70:
		return "Equal"
	case 71:
		return "BracketLeft"
	case 72:
		return "BracketRight"
	case 73:
		return "Backslash"
	case 74:
		return "Semicolon"
	case 75:
		return "Quote"
	case 76:
		return "Slash"
	case 154:
		return "NumpadDivide"
	case 155:
		return "NumpadMultiply"
	case 156:
		return "NumpadSubtract"
	case 157:
		return "NumpadAdd"
	case 158:
		return "NumpadDecimal"
	}
	return ""
}

func fName(n int) string {
	if n < 10 {
		return "F" + string(rune('0'+n))
	}
	return "F1" + string(rune('0'+n-10))
}

// keyEvent converts an Android KeyEvent to a platform KeyEvent; ok is
// false for keys the browser does not see (volume, power, unknown keys
// that produce no character).
func keyEvent(k key) (ptypes.KeyEvent, bool) {
	mods := modsFromMeta(k.meta)
	ev := ptypes.KeyEvent{Mods: mods, Down: k.down, Repeat: k.repeat > 0, Keycode: uint32(k.code)}
	if k.code >= 131 && k.code <= 142 {
		n := fName(k.code - 130)
		ev.Key, ev.Code = n, n
		return ev, true
	}
	if nk, ok := namedKeys[k.code]; ok {
		ev.Key, ev.Code = nk[0], nk[1]
		return ev, true
	}
	if k.unicode <= 0 || !unicode.IsPrint(k.unicode) && k.unicode != ' ' {
		return ptypes.KeyEvent{}, false
	}
	s := string(k.unicode)
	ev.Key, ev.Code = s, codeOf(k.code)
	if k.down && mods&(ptypes.ModCtrl|ptypes.ModAlt|ptypes.ModMeta) == 0 {
		ev.Text = s
	}
	if mods&(ptypes.ModCtrl|ptypes.ModMeta) != 0 && k.unicode < 128 {
		// shortcuts: the unshifted letter, as desktop backends report it
		ev.Key = string(unicode.ToLower(k.unicode))
		if mods&ptypes.ModShift != 0 {
			ev.Key = string(unicode.ToUpper(k.unicode))
		}
	}
	return ev, true
}
