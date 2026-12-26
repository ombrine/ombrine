package platform

import (
	"errors"

	"browser/platform/internal/hostsvc"
	"browser/platform/internal/ptypes"
)

// Touch-screen and mobile types (ptypes/mobile.go; emitted by
// platform/android).
type (
	TouchEvent          = ptypes.TouchEvent
	TouchPoint          = ptypes.TouchPoint
	TouchPhase          = ptypes.TouchPhase
	TouchTool           = ptypes.TouchTool
	TouchEventer        = ptypes.TouchEventer
	Haptics             = ptypes.Haptics
	HapticKind          = ptypes.HapticKind
	Backgrounder        = ptypes.Backgrounder
	LifecycleEvent      = ptypes.LifecycleEvent
	LifecycleState      = ptypes.LifecycleState
	MemoryPressureEvent = ptypes.MemoryPressureEvent
	MemoryPressure      = ptypes.MemoryPressure
	OpenURLEvent        = ptypes.OpenURLEvent
	OpenURLKind         = ptypes.OpenURLKind
	TextInputKind       = ptypes.TextInputKind
	TextInputAction     = ptypes.TextInputAction
	TextInputState      = ptypes.TextInputState
	TextInputStater     = ptypes.TextInputStater
	LoginField          = ptypes.LoginField
	LoginHint           = ptypes.LoginHint
	LoginFillEvent      = ptypes.LoginFillEvent
	VideoLayer          = ptypes.VideoLayer
	VideoLayerer        = ptypes.VideoLayerer
	WindowSecurer       = ptypes.WindowSecurer
)

const (
	MaxTouchPoints = ptypes.MaxTouchPoints
	MaxVideoLayers = ptypes.MaxVideoLayers

	HapticLongPress = ptypes.HapticLongPress

	TouchStart  = ptypes.TouchStart
	TouchMove   = ptypes.TouchMove
	TouchEnd    = ptypes.TouchEnd
	TouchCancel = ptypes.TouchCancel

	ToolFinger = ptypes.ToolFinger
	ToolStylus = ptypes.ToolStylus
	ToolMouse  = ptypes.ToolMouse
	ToolEraser = ptypes.ToolEraser

	CommandBack = ptypes.CommandBack

	LifecycleResumed = ptypes.LifecycleResumed
	LifecyclePaused  = ptypes.LifecyclePaused
	LifecycleStopped = ptypes.LifecycleStopped
	LifecycleStarted = ptypes.LifecycleStarted

	MemoryModerate = ptypes.MemoryModerate
	MemoryCritical = ptypes.MemoryCritical

	OpenURL    = ptypes.OpenURL
	OpenSearch = ptypes.OpenSearch

	TextInputNone     = ptypes.TextInputNone
	TextInputText     = ptypes.TextInputText
	TextInputURL      = ptypes.TextInputURL
	TextInputEmail    = ptypes.TextInputEmail
	TextInputNumber   = ptypes.TextInputNumber
	TextInputDecimal  = ptypes.TextInputDecimal
	TextInputTel      = ptypes.TextInputTel
	TextInputPassword = ptypes.TextInputPassword
	TextInputSearch   = ptypes.TextInputSearch

	ActionEnter    = ptypes.ActionEnter
	ActionGo       = ptypes.ActionGo
	ActionSearch   = ptypes.ActionSearch
	ActionSend     = ptypes.ActionSend
	ActionNext     = ptypes.ActionNext
	ActionPrevious = ptypes.ActionPrevious
	ActionDone     = ptypes.ActionDone

	MaxTextInputText = ptypes.MaxTextInputText

	LoginNone     = ptypes.LoginNone
	LoginUsername = ptypes.LoginUsername
	LoginPassword = ptypes.LoginPassword
)

// ErrNoHostService: the platform offers no such service (desktop systems).
var ErrNoHostService = errors.New("platform: service not available here")

// HasSharedDownloads reports whether finished downloads should also be
// published to a system Downloads collection (PublishDownload): Android,
// where the browser's own files are private to the app.
func HasSharedDownloads() bool {
	h := hostsvc.Get()
	return h != nil && h.Publisher != nil
}

// PublishDownload copies the finished download at path into the system's
// shared Downloads collection under name (Android: MediaStore Downloads;
// the copy is visible only once complete). It blocks until done:
// call it off the UI goroutine. ErrNoHostService elsewhere.
func PublishDownload(path, name, mime string) error {
	h := hostsvc.Get()
	if h == nil || h.Publisher == nil {
		return ErrNoHostService
	}
	return h.Publisher.PublishDownload(path, name, mime)
}

// CanShare reports whether ShareText opens a system share sheet.
func CanShare() bool {
	h := hostsvc.Get()
	return h != nil && h.Opener != nil
}

// ShareText opens the system share sheet (Android) with text, usually a
// page's URL, and title. ErrNoHostService elsewhere.
func ShareText(title, text string) error {
	h := hostsvc.Get()
	if h == nil || h.Opener == nil {
		return ErrNoHostService
	}
	return h.Opener.Share(title, text)
}
