// Package platform is the window-system abstraction of the browser: a
// Window that displays an *image.RGBA back buffer and delivers input
// events, plus audio output, capture devices, accessibility bridges and
// desktop preferences. Open picks the backend for the OS: platform/wayland
// (pure-Go Wayland client) or platform/x11 (pure-Go X11 wire protocol
// client) on Linux and BSD, platform/windows on Windows, platform/darwin on
// macOS (call RunMain from main) and platform/web in a js/wasm build.
// platform/headless is the in-memory Window for tests and screenshots.
//
// All types are defined in an internal package (so that backends can use
// them without an import cycle) and re-exported here as aliases.
package platform

import (
	"errors"

	"browser/platform/internal/ptypes"
)

type (
	Window       = ptypes.Window
	Clipboard    = ptypes.Clipboard
	Event        = ptypes.Event
	KeyEvent     = ptypes.KeyEvent
	MouseEvent   = ptypes.MouseEvent
	MouseKind    = ptypes.MouseKind
	WheelEvent   = ptypes.WheelEvent
	ResizeEvent  = ptypes.ResizeEvent
	CloseEvent   = ptypes.CloseEvent
	ExposeEvent  = ptypes.ExposeEvent
	FocusEvent   = ptypes.FocusEvent
	Mods         = ptypes.Mods
	Cursor       = ptypes.Cursor
	ScaleEvent   = ptypes.ScaleEvent
	ScreenEvent  = ptypes.ScreenEvent
	ScreenInfo   = ptypes.ScreenInfo
	DragEvent    = ptypes.DragEvent
	CommandEvent = ptypes.CommandEvent
	DragKind     = ptypes.DragKind

	// File dialogs (filedialog.go).
	FileFilter      = ptypes.FileFilter
	OpenFileOptions = ptypes.OpenFileOptions
	SaveFileOptions = ptypes.SaveFileOptions

	// Optional interfaces (check with a type assertion on Window).
	Scaler           = ptypes.Scaler
	ScreenInfoer     = ptypes.ScreenInfoer
	Fullscreener     = ptypes.Fullscreener
	PrimarySelection = ptypes.PrimarySelection
	Iconer           = ptypes.Iconer
	Raiser           = ptypes.Raiser
	ColorSchemer     = ptypes.ColorSchemer
	TitleBarThemer   = ptypes.TitleBarThemer
	FileDialoger     = ptypes.FileDialoger
	// MenuCommandShower: optional menu bar items (macOS File › New
	// Regular Window).
	MenuCommandShower = ptypes.MenuCommandShower
	PortalParenter   = ptypes.PortalParenter

	// ColorScheme is the system light/dark preference (SystemColorScheme).
	ColorScheme = ptypes.ColorScheme
)

const (
	ModShift    = ptypes.ModShift
	ModCtrl     = ptypes.ModCtrl
	ModAlt      = ptypes.ModAlt
	ModMeta     = ptypes.ModMeta
	ModAltGraph = ptypes.ModAltGraph
	ModCapsLock = ptypes.ModCapsLock
	ModNumLock  = ptypes.ModNumLock

	MouseMove  = ptypes.MouseMove
	MouseDown  = ptypes.MouseDown
	MouseUp    = ptypes.MouseUp
	MouseEnter = ptypes.MouseEnter
	MouseLeave = ptypes.MouseLeave

	ButtonLeft    = ptypes.ButtonLeft
	ButtonMiddle  = ptypes.ButtonMiddle
	ButtonRight   = ptypes.ButtonRight
	ButtonBack    = ptypes.ButtonBack
	ButtonForward = ptypes.ButtonForward

	ButtonsLeft    = ptypes.ButtonsLeft
	ButtonsRight   = ptypes.ButtonsRight
	ButtonsMiddle  = ptypes.ButtonsMiddle
	ButtonsBack    = ptypes.ButtonsBack
	ButtonsForward = ptypes.ButtonsForward

	DeltaPixel = ptypes.DeltaPixel
	DeltaLine  = ptypes.DeltaLine
	DeltaPage  = ptypes.DeltaPage

	ColorSchemeNoPreference = ptypes.ColorSchemeNoPreference
	ColorSchemeLight        = ptypes.ColorSchemeLight
	ColorSchemeDark         = ptypes.ColorSchemeDark

	DragEnter = ptypes.DragEnter
	DragOver  = ptypes.DragOver
	DragLeave = ptypes.DragLeave
	DragDrop  = ptypes.DragDrop

	MaxDragFiles = ptypes.MaxDragFiles

	CommandAbout            = ptypes.CommandAbout
	CommandHelp             = ptypes.CommandHelp
	CommandNewRegularWindow = ptypes.CommandNewRegularWindow

	CursorDefault    = ptypes.CursorDefault
	CursorPointer    = ptypes.CursorPointer
	CursorText       = ptypes.CursorText
	CursorWait       = ptypes.CursorWait
	CursorCrosshair  = ptypes.CursorCrosshair
	CursorMove       = ptypes.CursorMove
	CursorProgress   = ptypes.CursorProgress
	CursorHelp       = ptypes.CursorHelp
	CursorNotAllowed = ptypes.CursorNotAllowed
	CursorEWResize   = ptypes.CursorEWResize
	CursorNSResize   = ptypes.CursorNSResize
	CursorNESWResize = ptypes.CursorNESWResize
	CursorNWSEResize = ptypes.CursorNWSEResize
	CursorGrab       = ptypes.CursorGrab
	CursorNone       = ptypes.CursorNone

	CursorContextMenu  = ptypes.CursorContextMenu
	CursorCell         = ptypes.CursorCell
	CursorVerticalText = ptypes.CursorVerticalText
	CursorAlias        = ptypes.CursorAlias
	CursorCopy         = ptypes.CursorCopy
	CursorNoDrop       = ptypes.CursorNoDrop
	CursorGrabbing     = ptypes.CursorGrabbing
	CursorEResize      = ptypes.CursorEResize
	CursorNResize      = ptypes.CursorNResize
	CursorNEResize     = ptypes.CursorNEResize
	CursorNWResize     = ptypes.CursorNWResize
	CursorSResize      = ptypes.CursorSResize
	CursorSEResize     = ptypes.CursorSEResize
	CursorSWResize     = ptypes.CursorSWResize
	CursorWResize      = ptypes.CursorWResize
	CursorColResize    = ptypes.CursorColResize
	CursorRowResize    = ptypes.CursorRowResize
	CursorAllScroll    = ptypes.CursorAllScroll
	CursorZoomIn       = ptypes.CursorZoomIn
	CursorZoomOut      = ptypes.CursorZoomOut
)

// NumCursors is the number of defined Cursor values.
const NumCursors = ptypes.NumCursors

// CursorFromCSS maps a CSS cursor keyword to a Cursor.
func CursorFromCSS(s string) Cursor { return ptypes.CursorFromCSS(s) }

// ErrNoDisplay is returned by Open when no window system is available.
// Open itself lives in a per-OS file (open_unix.go for X11/Wayland).
var ErrNoDisplay = errors.New("platform: no display available ($WAYLAND_DISPLAY and $DISPLAY not set)")
