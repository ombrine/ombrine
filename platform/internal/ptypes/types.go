// Package ptypes holds the window-system-neutral types shared by package
// platform and its backends (x11, wayland, windows, darwin, web,
// headless). Package platform re-exports every identifier here via type
// aliases; import browser/platform instead of this package.
package ptypes

import (
	"fmt"
	"image"
)

// Window is a top-level native window that displays a caller-owned RGBA
// back buffer.
type Window interface {
	// Size returns the current client-area size in device pixels.
	Size() (w, h int)
	// Present copies the dirty rectangle of img to the screen. img is the
	// caller's back buffer (double buffering is the caller's business);
	// its origin corresponds to the window's top-left corner. Alpha is
	// ignored (the image is treated as opaque).
	Present(img *image.RGBA, dirty image.Rectangle) error
	SetTitle(title string)
	SetCursor(c Cursor)
	// Events returns the event stream. It is closed after Close or when
	// the connection to the window system is lost.
	Events() <-chan Event
	Close() error
}

// Clipboard is optionally implemented by windows that can access the
// system clipboard (CLIPBOARD selection on X11).
type Clipboard interface {
	ReadClipboard() (string, error)
	WriteClipboard(text string) error
}

// Mods is a bit set of modifier keys held during an input event.
type Mods uint8

const (
	ModShift Mods = 1 << iota
	ModCtrl
	ModAlt
	ModMeta // Super / Windows / Command key
	ModAltGraph
	ModCapsLock
	ModNumLock
)

func (m Mods) Shift() bool { return m&ModShift != 0 }
func (m Mods) Ctrl() bool  { return m&ModCtrl != 0 }
func (m Mods) Alt() bool   { return m&ModAlt != 0 }
func (m Mods) Meta() bool  { return m&ModMeta != 0 }

func (m Mods) String() string {
	names := []string{"Shift", "Ctrl", "Alt", "Meta", "AltGraph", "CapsLock", "NumLock"}
	s := ""
	for i, n := range names {
		if m&(1<<i) != 0 {
			if s != "" {
				s += "+"
			}
			s += n
		}
	}
	if s == "" {
		return "none"
	}
	return s
}

// Event is one of the *Event types below (always passed by value).
type Event interface{ isEvent() }

// KeyEvent reports a key press or release.
//
// Key is the DOM KeyboardEvent.key value: the produced character for
// printable keys ("a", "A", "é", " ") or a named key value ("Enter",
// "ArrowLeft", "Backspace", "F5", "Shift", "Unidentified").
// Code is the DOM KeyboardEvent.code value naming the physical key
// ("KeyA", "Digit1", "Enter", "ShiftLeft"), or "" if unknown.
// Text is the text the key inserts, if any: it is empty for releases,
// for non-printable keys (Enter, Tab, arrows, ...) and when Ctrl, Alt or
// Meta is held (shortcuts).
type KeyEvent struct {
	Key    string
	Code   string
	Text   string
	Mods   Mods
	Down   bool
	Repeat bool
	// Keycode/Keysym are the raw backend values (X11 keycode and keysym);
	// zero for synthetic events. Useful for debugging.
	Keycode uint32
	Keysym  uint32
	// Login, when not zero, is the LoginHint.Seq of the sign-in field the
	// text was meant for. A field of the same document that took the focus
	// meanwhile gets it; on another page or tab the event is dropped.
	Login uint32
}

// MouseKind distinguishes mouse events.
type MouseKind uint8

const (
	MouseMove MouseKind = iota
	MouseDown
	MouseUp
	MouseEnter
	MouseLeave
)

func (k MouseKind) String() string {
	switch k {
	case MouseMove:
		return "move"
	case MouseDown:
		return "down"
	case MouseUp:
		return "up"
	case MouseEnter:
		return "enter"
	case MouseLeave:
		return "leave"
	}
	return fmt.Sprintf("MouseKind(%d)", uint8(k))
}

// DOM MouseEvent.button values.
const (
	ButtonLeft    = 0
	ButtonMiddle  = 1
	ButtonRight   = 2
	ButtonBack    = 3
	ButtonForward = 4
)

// DOM MouseEvent.buttons bits.
const (
	ButtonsLeft    = 1
	ButtonsRight   = 2
	ButtonsMiddle  = 4
	ButtonsBack    = 8
	ButtonsForward = 16
)

// MouseEvent reports pointer motion, button presses and crossing.
// X, Y are window-relative device pixels. Button is the DOM button
// number of the button that changed (for MouseDown/MouseUp; 0 otherwise);
// Buttons is the DOM bitmask of buttons held *after* the event.
type MouseEvent struct {
	X, Y    int
	Button  int
	Buttons int
	Mods    Mods
	Kind    MouseKind
	// Serial is the window-system event serial for pointer button events
	// (Wayland wl_pointer.button; zero elsewhere and for synthetic events).
	Serial uint32
}

// Wheel delta modes (DOM WheelEvent.deltaMode).
const (
	DeltaPixel = 0
	DeltaLine  = 1
	DeltaPage  = 2
)

// WheelEvent reports scrolling. Positive DY scrolls down (content moves
// up), positive DX scrolls right, as in the DOM.
type WheelEvent struct {
	X, Y      int
	DX, DY    float64
	DeltaMode int
	Mods      Mods
}

// ResizeEvent reports a new client-area size.
type ResizeEvent struct{ W, H int }

// CloseEvent reports that the user asked to close the window.
type CloseEvent struct{}

// ExposeEvent reports that a region needs to be repainted (the backend
// keeps no copy of the contents). Present the given rect (or everything).
type ExposeEvent struct{ Rect image.Rectangle }

// FocusEvent reports keyboard focus changes.
type FocusEvent struct{ Focused bool }

func (KeyEvent) isEvent()    {}
func (MouseEvent) isEvent()  {}
func (WheelEvent) isEvent()  {}
func (ResizeEvent) isEvent() {}
func (CloseEvent) isEvent()  {}
func (ExposeEvent) isEvent() {}
func (FocusEvent) isEvent()  {}

// Cursor selects the mouse pointer shape (subset of CSS cursor values).
type Cursor int

const (
	CursorDefault Cursor = iota
	CursorPointer
	CursorText
	CursorWait
	CursorCrosshair
	CursorMove
	CursorProgress
	CursorHelp
	CursorNotAllowed
	CursorEWResize
	CursorNSResize
	CursorNESWResize
	CursorNWSEResize
	CursorGrab
	CursorNone
	// The rest of the CSS keywords (appended: the values above stay).
	CursorContextMenu
	CursorCell
	CursorVerticalText
	CursorAlias
	CursorCopy
	CursorNoDrop
	CursorGrabbing
	CursorEResize
	CursorNResize
	CursorNEResize
	CursorNWResize
	CursorSResize
	CursorSEResize
	CursorSWResize
	CursorWResize
	CursorColResize
	CursorRowResize
	CursorAllScroll
	CursorZoomIn
	CursorZoomOut
	numCursors
)

// NumCursors is the number of defined Cursor values.
const NumCursors = int(numCursors)

// cursorNames are the CSS keywords of the cursors, in Cursor order.
var cursorNames = [numCursors]string{"default", "pointer", "text", "wait", "crosshair", "move",
	"progress", "help", "not-allowed", "ew-resize", "ns-resize", "nesw-resize",
	"nwse-resize", "grab", "none",
	"context-menu", "cell", "vertical-text", "alias", "copy", "no-drop", "grabbing",
	"e-resize", "n-resize", "ne-resize", "nw-resize", "s-resize", "se-resize", "sw-resize", "w-resize",
	"col-resize", "row-resize", "all-scroll", "zoom-in", "zoom-out"}

func (c Cursor) String() string {
	if c >= 0 && int(c) < len(cursorNames) {
		return cursorNames[c]
	}
	return fmt.Sprintf("Cursor(%d)", int(c))
}

// CursorFromCSS maps a CSS cursor keyword to a Cursor (CursorDefault for
// unknown values; "auto" is also CursorDefault). Every CSS Basic UI
// cursor keyword has its own Cursor; the legacy -webkit-grab/-webkit-
// grabbing/-webkit-zoom-in/-webkit-zoom-out and "hand" are accepted too.
func CursorFromCSS(s string) Cursor {
	switch s {
	case "-webkit-grab":
		return CursorGrab
	case "-webkit-grabbing":
		return CursorGrabbing
	case "-webkit-zoom-in":
		return CursorZoomIn
	case "-webkit-zoom-out":
		return CursorZoomOut
	case "hand":
		return CursorPointer
	}
	for i, n := range cursorNames {
		if n == s {
			return Cursor(i)
		}
	}
	return CursorDefault
}

// ScaleEvent reports that the window's device scale factor changed (the
// ratio of device pixels to logical/CSS pixels: 1 on a standard display,
// 2 on a HiDPI one, possibly fractional, e.g. 1.25). It is followed by a
// ResizeEvent when the device-pixel size changed as a result.
type ScaleEvent struct{ Scale float64 }

func (ScaleEvent) isEvent() {}

// Scaler is optionally implemented by windows that know the display's
// scale factor (X11: Xft.dpi/96 from RESOURCE_MANAGER, overridable with
// $BROWSER_SCALE; Wayland: wl_output / preferred buffer scale /
// fractional-scale-v1). Size, mouse coordinates, wheel pixel deltas and
// Present all stay in device pixels; the browser should set its device
// pixel ratio to ScaleFactor and lay out at Size()/ScaleFactor CSS px.
type Scaler interface {
	ScaleFactor() float64
}

// ScreenInfo describes the monitor a window is on, in device pixels in
// the desktop's coordinate space (origin at the top left of the primary
// monitor where the window system has global coordinates; Wayland has
// none, so Monitor and Work start at 0,0 there and Frame is empty).
type ScreenInfo struct {
	// Monitor is the whole monitor; Work its work area: the monitor
	// minus taskbars, docks and panels (Work = Monitor when unknown).
	Monitor, Work image.Rectangle
	// Frame is the window's outer rectangle, title bar and borders
	// included (empty when unknown).
	Frame image.Rectangle
}

// ScreenInfoer is optionally implemented by windows that know the
// geometry of their monitor (screen.width/availWidth, outerWidth,
// screenX in pages). ok is false when nothing is known. A ScreenEvent
// is emitted when the result may have changed.
type ScreenInfoer interface {
	ScreenInfo() (si ScreenInfo, ok bool)
}

// ScreenEvent reports that the window moved, moved to another monitor,
// or that the monitor's size or work area changed: re-read ScreenInfo.
type ScreenEvent struct{}

func (ScreenEvent) isEvent() {}

// Fullscreener is optionally implemented by windows that can switch to
// fullscreen (X11: _NET_WM_STATE_FULLSCREEN; Wayland:
// xdg_toplevel.set_fullscreen). The change is asynchronous: a
// ResizeEvent follows when the window manager applies it.
type Fullscreener interface {
	SetFullscreen(on bool) error
	IsFullscreen() bool
}

// PrimarySelection is optionally implemented by windows that support the
// PRIMARY selection (X11 PRIMARY, Wayland primary-selection-unstable-v1):
// text selected with the mouse, pasted with a middle click. Write it when
// the user selects text; read it on middle-button MouseDown.
type PrimarySelection interface {
	ReadPrimary() (string, error)
	WritePrimary(text string) error
}

// Iconer is optionally implemented by windows that can change their
// window icon (X11 _NET_WM_ICON). Backends set a built-in default icon.
type Iconer interface {
	SetIcon(img image.Image) error
}

// Raiser is optionally implemented by windows that can bring themselves
// to the front and take focus (Windows: restore and SetForegroundWindow),
// e.g. when the user clicks a notification of one of its tabs. The
// window system may refuse (focus-stealing prevention).
type Raiser interface {
	Raise()
}

// CommandEvent is an application command chosen from the system menu
// bar that has no keyboard shortcut of its own (macOS "About" and
// "Help"); commands with a shortcut arrive as the shortcut's KeyEvent.
type CommandEvent struct{ Name string }

// CommandEvent names.
const (
	CommandAbout = "about" // About <product>
	CommandHelp  = "help"  // <product> Help
	// CommandNewRegularWindow is File › New Regular Window, an optional
	// item (MenuCommandShower) the UI shows while new windows are private.
	CommandNewRegularWindow = "new-regular-window"
)

func (CommandEvent) isEvent() {}

// MenuCommandShower is optionally implemented by windows of platforms
// with a menu bar that has optional items (macOS): ShowMenuCommand shows
// or hides the item sending CommandEvent{name}. Optional items start
// hidden. The menu bar belongs to the application, so any window may
// call it; unknown names are ignored.
type MenuCommandShower interface {
	ShowMenuCommand(name string, show bool)
}
