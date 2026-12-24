package webapi

// Keyboard Map and Keyboard Lock (navigator.keyboard, Keyboard,
// KeyboardLayoutMap), as Chromium 156: [SecureContext], windows only.
//
// getLayoutMap() resolves to a new KeyboardLayoutMap of the writing-system
// keys: the host's layout when it implements KeyboardLayoutHost, else the
// US layout, the map Chromium reports for it on Linux (same entries and
// iteration order). It needs the "keyboard-map" Permissions Policy
// feature in frames. lock() validates its key codes and resolves, as
// Chromium does outside fullscreen (a lock only applies in fullscreen,
// which this browser does not take over: it never captures system keys);
// it rejects in frames, which are not primary top-level browsing
// contexts.

import "browser/js"

// KeyboardLayoutHost is an optional Host extension giving the user's
// keyboard layout: the character each writing-system key (a UI Events
// code such as "KeyA") produces without modifiers, in the order
// getLayoutMap() lists them.
type KeyboardLayoutHost interface {
	KeyboardLayout() [][2]string
}

// usKeyboardLayout is Chromium 156's KeyboardLayoutMap for the US layout
// on Linux, in its iteration order.
var usKeyboardLayout = [][2]string{
	{"KeyK", "k"}, {"KeyG", "g"}, {"Digit2", "2"}, {"Digit0", "0"}, {"KeyV", "v"}, {"KeyA", "a"},
	{"Backquote", "`"}, {"KeyL", "l"}, {"IntlBackslash", "<"}, {"Quote", "'"}, {"KeyW", "w"},
	{"Digit8", "8"}, {"KeyM", "m"}, {"KeyH", "h"}, {"Period", "."}, {"Digit7", "7"}, {"Digit1", "1"},
	{"KeyP", "p"}, {"KeyD", "d"}, {"KeyF", "f"}, {"KeyO", "o"}, {"KeyQ", "q"}, {"KeyC", "c"},
	{"KeyN", "n"}, {"BracketLeft", "["}, {"KeyZ", "z"}, {"KeyY", "y"}, {"Digit3", "3"}, {"Digit6", "6"},
	{"Digit5", "5"}, {"KeyX", "x"}, {"Slash", "/"}, {"Backslash", "\\"}, {"Comma", ","}, {"Minus", "-"},
	{"Digit4", "4"}, {"KeyB", "b"}, {"KeyT", "t"}, {"Digit9", "9"}, {"KeyS", "s"}, {"KeyI", "i"},
	{"KeyU", "u"}, {"Equal", "="}, {"KeyJ", "j"}, {"Semicolon", ";"}, {"KeyR", "r"},
	{"BracketRight", "]"}, {"KeyE", "e"},
}

// maxLockKeys bounds the key codes lock() reads.
const maxLockKeys = 1024

type keyboardHost struct{}

type keyboardLayoutMap struct{ entries [][2]string }

// Stub: getLayoutMap() reports the US layout unless the host gives the OS
// layout (KeyboardLayoutHost); lock() resolves but never captures keys (as
// Chromium outside fullscreen). A real implementation needs the OS layout
// from the platform layer and system-key capture in fullscreen; see
// webapi/TODO.md.
func (w *Window) installKeyboardMap() {
	nav := w.classes["Navigator"]
	if w.wk != nil || nav == nil || !w.secureContext() || w.classes["Keyboard"] != nil {
		return
	}
	kb := w.DefineClass("Keyboard", "", nil, 0)
	km := w.DefineClass("KeyboardLayoutMap", "", nil, 0)

	kb.PromiseMethod("getLayoutMap", 0, func(c *Call) js.Value {
		HostAs[*keyboardHost](c)
		if !w.featureEnabled("keyboard-map") {
			// rejected directly: Chromium's message carries no call context
			return w.RejectedPromise(DOMErr("SecurityError", "getLayoutMap() must be called from a top-level browsing context or allowed by the permission policy."))
		}
		layout := usKeyboardLayout
		if h, ok := w.host.(KeyboardLayoutHost); ok {
			if l := h.KeyboardLayout(); len(l) > 0 && len(l) <= 512 {
				layout = l
			}
		}
		return w.ResolvedPromise(w.rt.NewHostObject(km.JS, &keyboardLayoutMap{entries: layout}).Value())
	})
	kb.PromiseMethod("lock", 0, func(c *Call) js.Value {
		HostAs[*keyboardHost](c)
		const pfx = "Failed to execute 'lock' on 'Keyboard': "
		var codes []string
		if a := c.Arg(0); !a.IsUndefined() {
			if a.Object() == nil {
				c.TypeError("%s", pfx+"The provided value cannot be converted to a sequence.")
			}
			c.iterate(a, maxLockKeys, func(x js.Value) { codes = append(codes, w.toStr(x)) })
		}
		if !w.topLevel() {
			c.DOMError("InvalidStateError", pfx+"lock() must be called from a primary top-level browsing context.")
		}
		if len(codes) > 0 {
			valid := false
			for _, k := range codes {
				if isDOMCode(k) {
					valid = true
					break
				}
			}
			if !valid {
				return w.RejectedPromise(DOMErr("InvalidAccessError", "No valid key codes passed into lock()."))
			}
		}
		return w.ResolvedPromise(js.Undefined)
	})
	kb.Method("unlock", 0, func(c *Call) js.Value {
		HostAs[*keyboardHost](c)
		return js.Undefined
	})

	kmOf := func(c *Call) *keyboardLayoutMap { return HostAs[*keyboardLayoutMap](c) }
	km.Getter("size", func(c *Call) js.Value { return Int(len(kmOf(c).entries)) })
	ll := w.newListLike(km, func(c *Call) [][2]js.Value {
		m := kmOf(c)
		es := make([][2]js.Value, len(m.entries))
		for i, e := range m.entries {
			es[i] = [2]js.Value{Str(e[0]), Str(e[1])}
		}
		return es
	})
	ll.define("entries", "forEach")
	km.Method("get", 1, func(c *Call) js.Value {
		m, k := kmOf(c), c.Str(0)
		for _, e := range m.entries {
			if e[0] == k {
				return Str(e[1])
			}
		}
		return js.Undefined
	})
	km.Method("has", 1, func(c *Call) js.Value {
		m, k := kmOf(c), c.Str(0)
		for _, e := range m.entries {
			if e[0] == k {
				return Bool(true)
			}
		}
		return Bool(false)
	})
	ll.define("keys", "values")
	ll.iterable("entries")

	obj := w.rt.NewHostObject(kb.JS, &keyboardHost{}).Value()
	nav.Getter("keyboard", func(c *Call) js.Value { return obj })
}

// isDOMCode reports whether s is a UI Events KeyboardEvent code value
// (the "code" table of UI Events KeyboardEvent code Values).
func isDOMCode(s string) bool {
	if len(s) == 4 && s[:3] == "Key" && s[3] >= 'A' && s[3] <= 'Z' {
		return true
	}
	if len(s) == 6 && s[:5] == "Digit" && s[5] >= '0' && s[5] <= '9' {
		return true
	}
	if len(s) == 7 && s[:6] == "Numpad" && s[6] >= '0' && s[6] <= '9' {
		return true
	}
	if len(s) >= 2 && len(s) <= 3 && s[0] == 'F' {
		n := 0
		for _, r := range s[1:] {
			if r < '0' || r > '9' {
				return false
			}
			n = n*10 + int(r-'0')
		}
		return n >= 1 && n <= 24
	}
	return domCodes[s]
}

var domCodes = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range []string{
		"Backquote", "Backslash", "BracketLeft", "BracketRight", "Comma", "Equal", "IntlBackslash", "IntlRo",
		"IntlYen", "Minus", "Period", "Quote", "Semicolon", "Slash",
		"AltLeft", "AltRight", "Backspace", "CapsLock", "ContextMenu", "ControlLeft", "ControlRight", "Enter",
		"MetaLeft", "MetaRight", "ShiftLeft", "ShiftRight", "Space", "Tab",
		"Convert", "KanaMode", "Lang1", "Lang2", "Lang3", "Lang4", "Lang5", "NonConvert",
		"Delete", "End", "Help", "Home", "Insert", "PageDown", "PageUp",
		"ArrowDown", "ArrowLeft", "ArrowRight", "ArrowUp",
		"NumLock", "NumpadAdd", "NumpadBackspace", "NumpadClear", "NumpadClearEntry", "NumpadComma",
		"NumpadDecimal", "NumpadDivide", "NumpadEnter", "NumpadEqual", "NumpadHash", "NumpadMemoryAdd",
		"NumpadMemoryClear", "NumpadMemoryRecall", "NumpadMemoryStore", "NumpadMemorySubtract",
		"NumpadMultiply", "NumpadParenLeft", "NumpadParenRight", "NumpadStar", "NumpadSubtract",
		"Escape", "Fn", "FnLock", "PrintScreen", "ScrollLock", "Pause",
		"BrowserBack", "BrowserFavorites", "BrowserForward", "BrowserHome", "BrowserRefresh", "BrowserSearch",
		"BrowserStop", "Eject", "LaunchApp1", "LaunchApp2", "LaunchMail", "MediaPlayPause", "MediaSelect",
		"MediaStop", "MediaTrackNext", "MediaTrackPrevious", "Power", "Sleep", "AudioVolumeDown",
		"AudioVolumeMute", "AudioVolumeUp", "WakeUp",
		"Again", "Copy", "Cut", "Find", "Open", "Paste", "Props", "Select", "Undo",
	} {
		m[k] = true
	}
	return m
}()
