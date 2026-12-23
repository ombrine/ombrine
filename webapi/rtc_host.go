package webapi

import (
	"browser/media/mstream"
	"browser/rtc/pc"
)

// WebRTC and media capture host extensions (videoconferencing design,
// contract b.6 "webapi and engine hooks"; landed in M0 by LEAD-PC for the
// API-INTEROP, WEB-MEDIA and PERM-UI seats).
//
// Both are optional Host extensions checked with a type assertion. Absent
// means the feature is not exposed at all: no RTCPeerConnection global, no
// navigator.mediaDevices. That is the state of headless tools and tests
// that do not opt in, and of every page while the WebRTC pref
// (rtc.Prefs.Enabled, off by default) is off. Missing UI never means
// approval: a host without a permission prompt denies.

// RTCHost exposes RTCPeerConnection. RTCEnv returns the page's
// environment, or nil when the current document may not use WebRTC
// (pref off, opaque origin, insecure context unless
// rtc.Prefs.AllowInsecureContexts); nil hides the globals like an absent
// RTCHost.
type RTCHost interface {
	RTCEnv() *pc.Env
}

// CaptureHost exposes navigator.mediaDevices (secure contexts only).
type CaptureHost interface {
	// RequestCapture runs the whole permission flow for the calling
	// document (secure context, Permissions Policy, stored decision,
	// prompt) and opens the sources. done is posted to the page loop.
	RequestCapture(req CaptureRequest, done func(res CaptureResult))
	// RequestDisplayCapture needs transient activation (consumed by the
	// binding before the call); its decision is never remembered.
	RequestDisplayCapture(req DisplayRequest, done func(res CaptureResult))
	// Devices lists devices, already filtered and id-hashed for this
	// origin (one entry per kind with empty label and id before
	// permission). done is posted to the page loop.
	Devices(done func(devs []DeviceEntry))
	// WatchDevices calls fn (on the page loop) when the device list
	// changes and the document may learn it (focused, or holding a live
	// capture).
	WatchDevices(fn func()) (cancel func())
	// PermissionState answers navigator.permissions.query for "camera",
	// "microphone" and "display-capture": "granted", "denied" or
	// "prompt".
	PermissionState(name string) string
}

// CaptureRequest is a getUserMedia call.
type CaptureRequest struct {
	Audio, Video                       bool
	AudioConstraints, VideoConstraints mstream.Constraints
	// UserGesture reports transient activation (a document that was
	// denied or dismissed needs one to prompt again).
	UserGesture bool
}

// DisplayRequest is a getDisplayMedia call.
type DisplayRequest struct {
	Video, Audio                       bool
	VideoConstraints, AudioConstraints mstream.Constraints
	PreferCurrentTab                   bool
	SelfBrowserSurface                 string // "include", "exclude", ""
	SystemAudio                        string // "include", "exclude", ""
	SurfaceSwitching                   string // "include", "exclude", ""
}

// CaptureResult is the outcome of a capture request: tracks on success,
// otherwise the DOMException name (NotAllowedError, NotFoundError,
// NotReadableError, OverconstrainedError, AbortError, SecurityError,
// NotSupportedError, InvalidStateError) with a message, and for
// OverconstrainedError the constraint name.
type CaptureResult struct {
	Tracks     []*mstream.Track
	ErrName    string
	ErrMessage string
	Constraint string
}

// DeviceEntry is one MediaDeviceInfo as the page sees it.
type DeviceEntry struct {
	DeviceID string // hashed per origin; "" before permission
	Kind     string // "audioinput", "audiooutput", "videoinput"
	Label    string // "" before permission
	GroupID  string // hashed per origin
}
