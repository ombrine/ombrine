package darwin

// Pure-Go mouse, wheel and cursor translation (no build tag).

import (
	"math"

	"browser/platform/internal/ptypes"
)

// DOMButton maps NSEvent.buttonNumber (0 left, 1 right, 2 middle, 3/4
// extra buttons) to the DOM MouseEvent.button value.
func DOMButton(buttonNumber int) int {
	switch buttonNumber {
	case 0:
		return ptypes.ButtonLeft
	case 1:
		return ptypes.ButtonRight
	case 2:
		return ptypes.ButtonMiddle
	case 3:
		return ptypes.ButtonBack
	case 4:
		return ptypes.ButtonForward
	}
	return -1
}

// DOMButtonsBit maps a DOM MouseEvent.button value to its
// MouseEvent.buttons bit (0 for unknown buttons).
func DOMButtonsBit(button int) int {
	switch button {
	case ptypes.ButtonLeft:
		return ptypes.ButtonsLeft
	case ptypes.ButtonRight:
		return ptypes.ButtonsRight
	case ptypes.ButtonMiddle:
		return ptypes.ButtonsMiddle
	case ptypes.ButtonBack:
		return ptypes.ButtonsBack
	case ptypes.ButtonForward:
		return ptypes.ButtonsForward
	}
	return 0
}

// pixelsPerLine is the scroll distance of one non-precise wheel "line"
// in points (Chrome uses 40 on macOS).
const pixelsPerLine = 40

// maxWheelDelta bounds a single wheel delta in device pixels.
const maxWheelDelta = 1e5

// WheelDeltas converts NSEvent scrollingDeltaX/Y to DOM wheel deltas in
// device pixels. AppKit's deltas are positive when the content should
// move right/down (i.e. scrolling left/up) and already honour the
// "natural scrolling" preference; DOM deltas are positive for scrolling
// right/down, hence the sign flip. Precise (trackpad, Magic Mouse)
// deltas are in points; non-precise (wheel mouse) deltas are in lines.
func WheelDeltas(dx, dy float64, precise bool, scale float64) (float64, float64) {
	if scale <= 0 || !finite(scale) {
		scale = 1
	}
	f := scale
	if !precise {
		f *= pixelsPerLine
	}
	conv := func(v float64) float64 {
		if !finite(v) {
			return 0
		}
		d := -v * f
		if d == 0 {
			d = 0 // no negative zero
		}
		if d > maxWheelDelta {
			d = maxWheelDelta
		} else if d < -maxWheelDelta {
			d = -maxWheelDelta
		}
		return d
	}
	return conv(dx), conv(dy)
}

// MagnifyDelta converts a trackpad pinch (NSEvent magnification of a
// magnifyWithEvent:, the scale change minus one) to the vertical delta,
// in device pixels, of the Ctrl+wheel event it is delivered as, the way
// Chrome does: 100*ln(scale) points, negative (as if scrolling up) when
// zooming in. Pages cancel it to zoom their own content; otherwise the
// browser zooms.
func MagnifyDelta(magnification, scale float64) float64 {
	if scale <= 0 || !finite(scale) {
		scale = 1
	}
	if !finite(magnification) || magnification <= -1 {
		return 0
	}
	d := -100 * math.Log1p(magnification) * scale
	if d == 0 {
		d = 0 // no negative zero
	}
	return math.Max(-maxWheelDelta, math.Min(maxWheelDelta, d))
}

// NSEventPhase values (scrollWheel: phase / momentumPhase).
const (
	phaseNone       = 0
	phaseBegan      = 1 << 0
	phaseStationary = 1 << 1
	phaseChanged    = 1 << 2
	phaseEnded      = 1 << 3
	phaseCancelled  = 1 << 4
	phaseMayBegin   = 1 << 5
)

// WheelPhase summarises the gesture phase of a scroll event.
type WheelPhase uint8

const (
	WheelPhaseNone     WheelPhase = iota // classic wheel mouse: no gesture
	WheelPhaseBegan                      // fingers touched / scrolling started
	WheelPhaseChanged                    // finger scrolling
	WheelPhaseEnded                      // fingers lifted (momentum may follow)
	WheelPhaseMomentum                   // inertial scrolling after lift
	WheelPhaseMomentumEnded
)

// ClassifyWheelPhase combines NSEvent.phase and NSEvent.momentumPhase.
func ClassifyWheelPhase(phase, momentum uint64) WheelPhase {
	switch {
	case momentum&(phaseEnded|phaseCancelled) != 0:
		return WheelPhaseMomentumEnded
	case momentum != 0:
		return WheelPhaseMomentum
	case phase&(phaseBegan|phaseMayBegin) != 0:
		return WheelPhaseBegan
	case phase&(phaseEnded|phaseCancelled) != 0:
		return WheelPhaseEnded
	case phase != 0:
		return WheelPhaseChanged
	}
	return WheelPhaseNone
}

// cursorSelectors lists, per Cursor, the NSCursor class methods to try
// in order (the first one NSCursor responds to wins; arrowCursor is the
// final fallback). Names starting with "_" are private but long-stable
// AppKit methods also used by Chromium/GLFW; window_darwin.go checks
// respondsToSelector: before sending any of them, so a missing one is
// skipped. That check is not enough: on macOS 26 NSCursor responds to
// _moveCursor but the method raises "unrecognized selector", which
// aborts the process, so every selector here must be one tried on a real
// Mac (TestCursorSelectorsVerified). macOS 15 added public column/row resize and zoom cursors
// (used first) and frame-resize cursors, which need an argument and are
// not used here.
var cursorSelectors = [ptypes.NumCursors][]string{
	ptypes.CursorDefault:      {"arrowCursor"},
	ptypes.CursorPointer:      {"pointingHandCursor"},
	ptypes.CursorText:         {"IBeamCursor"},
	ptypes.CursorWait:         {"_waitCursor", "arrowCursor"},
	ptypes.CursorCrosshair:    {"crosshairCursor"},
	ptypes.CursorMove:         {"openHandCursor"},
	ptypes.CursorProgress:     {"_waitCursor", "arrowCursor"},
	ptypes.CursorHelp:         {"_helpCursor", "arrowCursor"},
	ptypes.CursorNotAllowed:   {"operationNotAllowedCursor"},
	ptypes.CursorEWResize:     {"resizeLeftRightCursor"},
	ptypes.CursorNSResize:     {"resizeUpDownCursor"},
	ptypes.CursorNESWResize:   {"_windowResizeNorthEastSouthWestCursor", "crosshairCursor"},
	ptypes.CursorNWSEResize:   {"_windowResizeNorthWestSouthEastCursor", "crosshairCursor"},
	ptypes.CursorGrab:         {"openHandCursor"},
	ptypes.CursorNone:         {"arrowCursor"}, // hidden with [NSCursor hide]
	ptypes.CursorContextMenu:  {"contextualMenuCursor"},
	ptypes.CursorCell:         {"crosshairCursor"},
	ptypes.CursorVerticalText: {"IBeamCursorForVerticalLayout", "IBeamCursor"},
	ptypes.CursorAlias:        {"dragLinkCursor"},
	ptypes.CursorCopy:         {"dragCopyCursor"},
	ptypes.CursorNoDrop:       {"operationNotAllowedCursor"},
	ptypes.CursorGrabbing:     {"closedHandCursor"},
	ptypes.CursorEResize:      {"_windowResizeEastCursor", "resizeRightCursor"},
	ptypes.CursorNResize:      {"_windowResizeNorthCursor", "resizeUpCursor"},
	ptypes.CursorNEResize:     {"_windowResizeNorthEastCursor", "_windowResizeNorthEastSouthWestCursor", "crosshairCursor"},
	ptypes.CursorNWResize:     {"_windowResizeNorthWestCursor", "_windowResizeNorthWestSouthEastCursor", "crosshairCursor"},
	ptypes.CursorSResize:      {"_windowResizeSouthCursor", "resizeDownCursor"},
	ptypes.CursorSEResize:     {"_windowResizeSouthEastCursor", "_windowResizeNorthWestSouthEastCursor", "crosshairCursor"},
	ptypes.CursorSWResize:     {"_windowResizeSouthWestCursor", "_windowResizeNorthEastSouthWestCursor", "crosshairCursor"},
	ptypes.CursorWResize:      {"_windowResizeWestCursor", "resizeLeftCursor"},
	ptypes.CursorColResize:    {"columnResizeCursor", "resizeLeftRightCursor"}, // public since macOS 15
	ptypes.CursorRowResize:    {"rowResizeCursor", "resizeUpDownCursor"},
	ptypes.CursorAllScroll:    {"openHandCursor"},
	ptypes.CursorZoomIn:       {"zoomInCursor", "arrowCursor"},
	ptypes.CursorZoomOut:      {"zoomOutCursor", "arrowCursor"},
}

// CursorSelectors returns the NSCursor class-method names to try for c.
func CursorSelectors(c ptypes.Cursor) []string {
	if c < 0 || int(c) >= len(cursorSelectors) || len(cursorSelectors[c]) == 0 {
		return []string{"arrowCursor"}
	}
	return cursorSelectors[c]
}
