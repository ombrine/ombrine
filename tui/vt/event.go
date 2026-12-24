// Package vt is the OS-independent terminal layer of the text mode: it
// decodes terminal input bytes into key, mouse, paste and focus events
// (Decoder), keeps a double-buffered cell grid and writes the minimal VT
// escape sequences needed to bring the terminal up to date (Screen), and
// sanitizes every rune that reaches the terminal (SafeRune, SafeString).
//
// The package does no I/O of its own beyond the io.Writer given to
// NewScreen; reading the terminal and switching it to raw mode is the job
// of platform/term.
package vt

// Key identifies a key. KeyRune means a printable character (Event.Rune);
// the other values are named keys.
type Key int

// Keys.
const (
	KeyNone Key = iota
	KeyRune
	KeyEnter
	KeyTab
	KeyBacktab
	KeyBackspace
	KeyEscape
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyHome
	KeyEnd
	KeyPgUp
	KeyPgDn
	KeyInsert
	KeyDelete
	KeyF1
	KeyF2
	KeyF3
	KeyF4
	KeyF5
	KeyF6
	KeyF7
	KeyF8
	KeyF9
	KeyF10
	KeyF11
	KeyF12
)

var keyNames = [...]string{
	KeyNone: "None", KeyRune: "Rune", KeyEnter: "Enter", KeyTab: "Tab",
	KeyBacktab: "Backtab", KeyBackspace: "Backspace", KeyEscape: "Escape",
	KeyUp: "Up", KeyDown: "Down", KeyLeft: "Left", KeyRight: "Right",
	KeyHome: "Home", KeyEnd: "End", KeyPgUp: "PgUp", KeyPgDn: "PgDn",
	KeyInsert: "Insert", KeyDelete: "Delete",
	KeyF1: "F1", KeyF2: "F2", KeyF3: "F3", KeyF4: "F4", KeyF5: "F5", KeyF6: "F6",
	KeyF7: "F7", KeyF8: "F8", KeyF9: "F9", KeyF10: "F10", KeyF11: "F11", KeyF12: "F12",
}

// String returns the key name.
func (k Key) String() string {
	if k >= 0 && int(k) < len(keyNames) {
		return keyNames[k]
	}
	return "Key?"
}

// Mod is a set of keyboard modifiers.
type Mod uint8

// Modifiers. Meta is reported as ModAlt.
const (
	ModShift Mod = 1 << iota
	ModAlt
	ModCtrl
)

// EventKind tells which fields of an Event are meaningful.
type EventKind int

// Event kinds.
const (
	EvKey   EventKind = iota // Key, Rune, Mod
	EvMouse                  // X, Y, Button, Action, Mod
	EvPaste                  // Text
	EvFocus                  // Focused
	// EvReply is a terminal's answer to a query (device attributes,
	// XTGETTCAP, XTVERSION, kitty graphics, window size): Rune is the
	// introducer of a string reply ('P' DCS, '_' APC, ']' OSC, '^' PM) or
	// the final byte of a CSI reply ('c', 't'); Text is the payload (the
	// string's content, or the CSI parameters with any private marker,
	// e.g. "?62;4" for ESC [ ? 62 ; 4 c), at most MaxReply bytes, not
	// sanitized.
	EvReply
)

// MouseButton identifies a mouse button or wheel direction.
type MouseButton int

// Mouse buttons. MouseNone is used for motion without a pressed button and
// for legacy (X10) releases, which do not say which button was released.
const (
	MouseNone MouseButton = iota
	MouseLeft
	MouseMiddle
	MouseRight
	MouseWheelUp
	MouseWheelDown
	MouseWheelLeft
	MouseWheelRight
)

// MouseAction is what happened to the button.
type MouseAction int

// Mouse actions. Wheel events are reported as MousePress.
const (
	MousePress MouseAction = iota
	MouseRelease
	MouseMotion
)

// Event is one decoded input event.
//
// Keys: printable characters arrive as Key=KeyRune with Rune set. Ctrl+letter
// arrives as Key=KeyRune, Rune='a'..'z', Mod=ModCtrl, except the control
// codes that double as named keys: Ctrl-I is KeyTab, Ctrl-M and Ctrl-J are
// KeyEnter, Ctrl-H and DEL are KeyBackspace and ESC is KeyEscape. Ctrl-Space
// (NUL) is Rune=' ' with ModCtrl.
type Event struct {
	Kind EventKind

	Key  Key
	Rune rune
	Mod  Mod

	X, Y   int // 0-based cell coordinates
	Button MouseButton
	Action MouseAction

	// Text is the content of a bracketed paste: valid UTF-8 (invalid bytes
	// become U+FFFD), CR LF and CR turned into LF, cut to MaxPaste bytes,
	// otherwise unfiltered (it may contain ESC and other controls; the
	// consumer sanitizes).
	Text string

	Focused bool // EvFocus: true for focus in, false for focus out
}
