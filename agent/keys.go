package agent

import (
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/engine"
	"browser/platform"
)

// keySpec is one key press: DOM key and code, the text it inserts, and
// the modifiers held.
type keySpec struct {
	key, code, text string
	mods            platform.Mods
}

// named keys: DOM key value -> code (text "" unless printable)
var namedKeys = map[string]string{
	"Enter": "Enter", "Tab": "Tab", "Escape": "Escape", "Backspace": "Backspace", "Delete": "Delete",
	"ArrowUp": "ArrowUp", "ArrowDown": "ArrowDown", "ArrowLeft": "ArrowLeft", "ArrowRight": "ArrowRight",
	"Home": "Home", "End": "End", "PageUp": "PageUp", "PageDown": "PageDown", "Insert": "Insert",
	"F1": "F1", "F2": "F2", "F3": "F3", "F4": "F4", "F5": "F5", "F6": "F6", "F7": "F7", "F8": "F8",
	"F9": "F9", "F10": "F10", "F11": "F11", "F12": "F12", "ContextMenu": "ContextMenu",
}

var keyAliases = map[string]string{
	"return": "Enter", "esc": "Escape", "del": "Delete", "up": "ArrowUp", "down": "ArrowDown",
	"left": "ArrowLeft", "right": "ArrowRight", "pgup": "PageUp", "pgdn": "PageDown", "space": " ",
	"spacebar": " ", "plus": "+",
}

// macKeys: the engine uses the macOS editing bindings (⌘ shortcuts) on
// darwin, so ControlOrMeta and the caret moves sent by the tools follow
// them (a variable for tests).
var macKeys = runtime.GOOS == "darwin"

// accelMod is the shortcut modifier of the engine's bindings: ⌘ on
// macOS, Ctrl elsewhere.
func accelMod() platform.Mods {
	if macKeys {
		return platform.ModMeta
	}
	return platform.ModCtrl
}

// docEndKey moves the caret to the end of an editable element: Ctrl+End,
// or ⌘↓ with the macOS bindings (where Ctrl+End does nothing).
func docEndKey() keySpec {
	if macKeys {
		return keySpec{key: "ArrowDown", code: "ArrowDown", mods: platform.ModMeta}
	}
	return keySpec{key: "End", code: "End", mods: platform.ModCtrl}
}

// parseKeyCombo parses "Control+Shift+a", "Enter", "ArrowDown", "a".
func parseKeyCombo(s string) (keySpec, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return keySpec{}, userErr("key is required (e.g. \"Enter\" or \"Control+a\")")
	}
	var ks keySpec
	parts := strings.Split(s, "+")
	if strings.HasSuffix(s, "++") || s == "+" { // "Control++"
		parts = append(strings.Split(strings.TrimSuffix(s, "++"), "+"), "+")
		if s == "+" {
			parts = []string{"+"}
		}
	}
	for i, p := range parts {
		last := i == len(parts)-1
		if !last {
			switch strings.ToLower(p) {
			case "control", "ctrl":
				ks.mods |= platform.ModCtrl
			case "shift":
				ks.mods |= platform.ModShift
			case "alt", "option":
				ks.mods |= platform.ModAlt
			case "meta", "command", "cmd", "super":
				ks.mods |= platform.ModMeta
			case "controlormeta":
				ks.mods |= accelMod()
			default:
				return keySpec{}, userErr("unknown modifier %q (Alt, Control, Meta, Shift)", oneLine(p, 20))
			}
			continue
		}
		key := p
		if a, ok := keyAliases[strings.ToLower(key)]; ok {
			key = a
		}
		for name := range namedKeys {
			if strings.EqualFold(name, key) {
				key = name
			}
		}
		if code, ok := namedKeys[key]; ok {
			ks.key, ks.code = key, code
			if key == "Enter" {
				ks.text = "\r"
			}
			if key == "Tab" {
				ks.text = "\t"
			}
			return ks, nil
		}
		if utf8.RuneCountInString(key) != 1 {
			return keySpec{}, userErr("unknown key %q", oneLine(key, 20))
		}
		r, _ := utf8.DecodeRuneInString(key)
		if ks.mods&platform.ModShift != 0 && unicode.IsLower(r) && ks.mods&(platform.ModCtrl|platform.ModMeta|platform.ModAlt) == 0 {
			r = unicode.ToUpper(r)
		}
		ks.key, ks.code, ks.text = string(r), codeFor(r), string(r)
	}
	return ks, nil
}

// codeFor returns the US-layout physical key code of a character.
func codeFor(r rune) string {
	switch {
	case r >= 'a' && r <= 'z':
		return "Key" + string(unicode.ToUpper(r))
	case r >= 'A' && r <= 'Z':
		return "Key" + string(r)
	case r >= '0' && r <= '9':
		return "Digit" + string(r)
	}
	switch r {
	case ' ':
		return "Space"
	case '-', '_':
		return "Minus"
	case '=', '+':
		return "Equal"
	case '[', '{':
		return "BracketLeft"
	case ']', '}':
		return "BracketRight"
	case ';', ':':
		return "Semicolon"
	case '\'', '"':
		return "Quote"
	case ',', '<':
		return "Comma"
	case '.', '>':
		return "Period"
	case '/', '?':
		return "Slash"
	case '\\', '|':
		return "Backslash"
	case '`', '~':
		return "Backquote"
	}
	return ""
}

func modKeys(m platform.Mods) []keySpec {
	var out []keySpec
	if m&platform.ModCtrl != 0 {
		out = append(out, keySpec{key: "Control", code: "ControlLeft"})
	}
	if m&platform.ModShift != 0 {
		out = append(out, keySpec{key: "Shift", code: "ShiftLeft"})
	}
	if m&platform.ModAlt != 0 {
		out = append(out, keySpec{key: "Alt", code: "AltLeft"})
	}
	if m&platform.ModMeta != 0 {
		out = append(out, keySpec{key: "Meta", code: "MetaLeft"})
	}
	return out
}

// pressCombo sends modifier downs, the key down/up, modifier ups.
func pressCombo(p *engine.Page, ks keySpec) {
	held := platform.Mods(0)
	mk := modKeys(ks.mods)
	for _, m := range mk {
		held |= modBit(m.key)
		p.SendInput(platform.KeyEvent{Key: m.key, Code: m.code, Mods: held, Down: true})
	}
	text := ks.text
	if ks.mods&(platform.ModCtrl|platform.ModAlt|platform.ModMeta) != 0 {
		text = "" // shortcuts insert nothing
	}
	p.SendInput(platform.KeyEvent{Key: ks.key, Code: ks.code, Text: text, Mods: held, Down: true})
	p.SendInput(platform.KeyEvent{Key: ks.key, Code: ks.code, Mods: held, Down: false})
	for i := len(mk) - 1; i >= 0; i-- {
		held &^= modBit(mk[i].key)
		p.SendInput(platform.KeyEvent{Key: mk[i].key, Code: mk[i].code, Mods: held, Down: false})
	}
}

func modBit(k string) platform.Mods {
	switch k {
	case "Control":
		return platform.ModCtrl
	case "Shift":
		return platform.ModShift
	case "Alt":
		return platform.ModAlt
	case "Meta":
		return platform.ModMeta
	}
	return 0
}

// typeText types s one character at a time ("\n" presses Enter).
func typeText(p *engine.Page, s string) {
	for _, r := range s {
		switch r {
		case '\n':
			pressCombo(p, keySpec{key: "Enter", code: "Enter", text: "\r"})
			continue
		case '\r':
			continue
		case '\t':
			pressCombo(p, keySpec{key: "Tab", code: "Tab", text: "\t"})
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		var m platform.Mods
		if unicode.IsUpper(r) {
			m = platform.ModShift
		}
		ch := string(r)
		p.SendInput(platform.KeyEvent{Key: ch, Code: codeFor(r), Text: ch, Mods: m, Down: true})
		p.SendInput(platform.KeyEvent{Key: ch, Code: codeFor(r), Mods: m, Down: false})
	}
}
