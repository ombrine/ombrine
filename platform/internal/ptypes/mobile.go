package ptypes

import (
	"fmt"
	"image"
)

// Types for touch-screen and mobile platforms (platform/android). Desktop
// backends never emit these events; the ui handles them where present.

// MaxTouchPoints bounds TouchEvent.Points.
const MaxTouchPoints = 10

// TouchPhase is the phase of a touch event.
type TouchPhase uint8

const (
	TouchStart  TouchPhase = iota // a finger touched the screen (the first or another one)
	TouchMove                     // one or more fingers moved
	TouchEnd                      // a finger was lifted (Points still holds it)
	TouchCancel                   // the system took the gesture over: forget all fingers
)

func (p TouchPhase) String() string {
	switch p {
	case TouchStart:
		return "start"
	case TouchMove:
		return "move"
	case TouchEnd:
		return "end"
	case TouchCancel:
		return "cancel"
	}
	return fmt.Sprintf("TouchPhase(%d)", uint8(p))
}

// TouchTool is what touches the screen (DOM PointerEvent.pointerType).
type TouchTool uint8

const (
	ToolFinger TouchTool = iota
	ToolStylus
	ToolMouse
	ToolEraser
)

// TouchPoint is one finger (or stylus) on the screen.
type TouchPoint struct {
	// ID identifies the finger for the duration of its contact (small
	// non-negative integers, reused after TouchEnd).
	ID int
	// X, Y are window-relative device pixels (fractional).
	X, Y float64
	// Pressure is 0..1 (1 when the hardware does not report it); Radius
	// the contact radius in device pixels (0 when unknown).
	Pressure float64
	Radius   float64
	Tool     TouchTool
}

// TouchEvent reports touch-screen contacts. Points lists every finger
// currently on the screen (at most MaxTouchPoints); Changed is the index
// in Points of the finger that started or ended (TouchStart, TouchEnd),
// -1 for TouchMove and TouchCancel. Time is a millisecond timestamp
// (monotonic, arbitrary origin) for velocity estimation.
type TouchEvent struct {
	Phase   TouchPhase
	Points  []TouchPoint
	Changed int
	Mods    Mods
	Time    int64
}

func (TouchEvent) isEvent() {}

// TouchEventer is optionally implemented by windows on touch screens.
// By default such a backend recognises taps, long presses, drags,
// flings and pinches itself and delivers them as MouseEvent (tap: a left
// click; long press: a right click) and WheelEvent (drag and fling:
// pixel deltas; pinch: Ctrl+wheel), so a ui without touch support works.
// SetTouchEvents(true) switches the backend to raw TouchEvents: the ui
// then does the gesture recognition (and the page sees Touch Events).
type TouchEventer interface {
	SetTouchEvents(on bool)
}

// HapticKind is a haptic feedback pattern.
type HapticKind uint8

// HapticLongPress is the tick of a long press (Android
// HapticFeedbackConstants.LONG_PRESS).
const HapticLongPress HapticKind = 1

// Haptics is optionally implemented by windows of devices that can give
// haptic feedback (Android). The ui calls it once it recognises touch
// gestures itself (TouchEventer); before that the backend ticks on its
// own long presses.
type Haptics interface {
	Haptic(kind HapticKind)
}

// CommandBack is the CommandEvent of the system Back button or gesture
// (Android). The ui closes the topmost transient thing (menu, dialog,
// fullscreen), else goes back in the tab's history, else calls
// Backgrounder.MoveToBack when the window implements it.
const CommandBack = "back"

// Backgrounder is optionally implemented by windows of platforms where
// an application is sent to the background rather than closed when the
// user backs out of it (Android: Activity.moveTaskToBack).
type Backgrounder interface {
	MoveToBack()
}

// LifecycleState is the application's visibility on mobile platforms.
type LifecycleState uint8

const (
	// LifecycleResumed: in the foreground, receiving input.
	LifecycleResumed LifecycleState = iota
	// LifecyclePaused: visible but not focused (a dialog or the recent
	// apps screen covers it).
	LifecyclePaused
	// LifecycleStopped: no longer visible. The system may kill the
	// process at any time from now on without further notice: save the
	// session and anything unsaved now, stop timers and animations.
	LifecycleStopped
	// LifecycleStarted: visible again after LifecycleStopped (a
	// LifecycleResumed usually follows).
	LifecycleStarted
)

func (s LifecycleState) String() string {
	switch s {
	case LifecycleResumed:
		return "resumed"
	case LifecyclePaused:
		return "paused"
	case LifecycleStopped:
		return "stopped"
	case LifecycleStarted:
		return "started"
	}
	return fmt.Sprintf("LifecycleState(%d)", uint8(s))
}

// LifecycleEvent reports an application lifecycle change (Android
// onResume/onPause/onStop/onStart).
type LifecycleEvent struct{ State LifecycleState }

func (LifecycleEvent) isEvent() {}

// MemoryPressure is how badly the system needs memory back.
type MemoryPressure uint8

const (
	// MemoryModerate: drop caches that are cheap to rebuild (tiles,
	// decoded images of background tabs).
	MemoryModerate MemoryPressure = iota + 1
	// MemoryCritical: also discard background tabs; the process is
	// about to be killed otherwise.
	MemoryCritical
)

// MemoryPressureEvent reports that the system is short of memory
// (Android onTrimMemory).
type MemoryPressureEvent struct{ Level MemoryPressure }

func (MemoryPressureEvent) isEvent() {}

// OpenURLKind says how OpenURLEvent.Text is to be used.
type OpenURLKind uint8

const (
	// OpenURL: Text is an absolute http or https URL (validated by the
	// backend) to open in a new tab.
	OpenURL OpenURLKind = iota
	// OpenSearch: Text is plain text shared by another application
	// (at most 4 KiB): open it in a new tab as address-bar input would
	// be, as a search unless it is an http or https URL. Never treat it
	// as a javascript:, data: or file: URL.
	OpenSearch
)

// OpenURLEvent asks the browser to open a link or text that another
// application handed over (Android VIEW and SEND intents). The text is
// untrusted input.
type OpenURLEvent struct {
	Kind OpenURLKind
	Text string
}

func (OpenURLEvent) isEvent() {}

// TextInputKind is the kind of the focused editable (it picks the soft
// keyboard layout). TextInputNone hides the soft keyboard.
type TextInputKind uint8

const (
	TextInputNone TextInputKind = iota
	TextInputText
	TextInputURL
	TextInputEmail
	TextInputNumber
	TextInputDecimal
	TextInputTel
	TextInputPassword
	TextInputSearch
)

// TextInputAction is the soft keyboard's action key (HTML enterkeyhint).
type TextInputAction uint8

const (
	ActionEnter TextInputAction = iota // a plain Enter (new line in a textarea)
	ActionGo
	ActionSearch
	ActionSend
	ActionNext
	ActionPrevious
	ActionDone
)

// TextInputState describes the focused editable to the input method.
// Offsets count UTF-16 code units (as DOM selectionStart does) from the
// start of the editable's value; Text is the part of the value starting
// at TextStart (a window around the caret, at most MaxTextInputText
// bytes), so the input method can read the text around the caret.
type TextInputState struct {
	Kind   TextInputKind
	Action TextInputAction
	// Multiline: Enter inserts a new line (textarea, contenteditable).
	Multiline bool
	// NoLearning: the keyboard must not learn or suggest from the input
	// (passwords, private windows).
	NoLearning bool
	// Signed: the field takes a sign and an exponent (input type=number),
	// which a digits-only keypad cannot type.
	Signed bool
	// Rect is the caret rectangle, window device pixels.
	Rect      image.Rectangle
	Text      string
	TextStart int
	// SelStart..SelEnd is the selection (equal: the caret);
	// CompStart..CompEnd the composing region (-1, -1 when none).
	SelStart, SelEnd   int
	CompStart, CompEnd int
	// Login is the field's part in a sign-in form (zero: none).
	Login LoginHint
	// Doc identifies the page document (the top one of a frame tree) the
	// editable is in, unique in the process; zero: a field of the browser.
	Doc uint64
}

// LoginField is a field of a sign-in form.
type LoginField uint8

const (
	LoginNone LoginField = iota
	LoginUsername
	LoginPassword
)

// LoginHint describes a focused sign-in field to the system's password
// managers (iOS AutoFill).
type LoginHint struct {
	Field LoginField
	// Pair: the form's other field (the password of a user name, the
	// user name of a password) can be filled too, with a LoginFillEvent.
	Pair bool
	// Origin is the page's origin ("https://example.org"), so that the
	// password manager can list the site's logins first.
	Origin string
	// Seq identifies this focus; it is unique in the process.
	Seq uint32
}

// LoginFillEvent: the user picked a login in the system's password
// manager. The keyboard types the focused field's part; this event
// carries the part of the form's other field. Seq is the LoginHint's.
type LoginFillEvent struct {
	Seq   uint32
	Field LoginField
	Value string
}

func (LoginFillEvent) isEvent() {}

// MaxLoginValue bounds LoginFillEvent.Value.
const MaxLoginValue = 4 << 10

// MaxTextInputText bounds TextInputState.Text.
const MaxTextInputText = 8 << 10

// TextInputStater is optionally implemented by windows whose input
// method needs the editable's state (soft keyboards: Android). Call it
// when an editable gains or loses focus (Kind TextInputNone hides the
// keyboard) and when its value, selection or caret changes.
type TextInputStater interface {
	SetTextInputState(s TextInputState)
}

// MaxVideoLayers bounds how many hardware video layers may be active at
// once in one tab/window.
const MaxVideoLayers = 4

// VideoLayer describes one hardware-composited <video> overlay layer in
// window device pixels (Android: a SurfaceView behind GoView whose
// MediaCodec decodes directly to its Surface).
type VideoLayer struct {
	ID      uint32          // non-zero unique identifier
	Dst     image.Rectangle // destination rectangle (may extend outside viewport for scroll/cover)
	Clip    image.Rectangle // visible clip rectangle inside window device pixels
	Visible bool
	Z       int
}

// VideoLayerer is optionally implemented by windows that host hardware
// video layers behind a transparent punch-through page surface (Android).
type VideoLayerer interface {
	SetVideoLayers(layers []VideoLayer)
}

// WindowSecurer is optionally implemented by windows that can hide their
// contents from system screenshots and the recent-apps switcher
// (Android WindowManager.LayoutParams.FLAG_SECURE) while private content
// is shown.
type WindowSecurer interface {
	SetSecure(on bool)
}
