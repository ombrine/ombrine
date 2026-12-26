//go:build darwin && !ios

package darwin

// TCC (Transparency, Consent and Control): the OS permission for the
// camera, the microphone and screen recording.
//
// Camera and microphone: +[AVCaptureDevice authorizationStatusForMediaType:]
// and, while undetermined, requestAccessForMediaType:completionHandler:
// (which shows the system prompt). The answer is attributed to the
// "responsible" app: the signed browser bundle, which needs
// NSCameraUsageDescription / NSMicrophoneUsageDescription in its
// Info.plist (the OS kills an app that asks without them), or Terminal
// for a binary started from Terminal.app.
//
// Screen recording: CGPreflightScreenCaptureAccess /
// CGRequestScreenCaptureAccess (the request shows the prompt once per
// app; a grant takes effect after the app restarts).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"browser/platform/internal/ptypes"
)

// tccRequestTimeout bounds the wait for the user's answer to the system
// prompt (no answer counts as a refusal; the OS keeps asking later).
const tccRequestTimeout = 2 * time.Minute

// authStatus returns the AVAuthorizationStatus for a media type (-1 when
// AVFoundation is not available).
func authStatus(mediaType uintptr) int64 {
	cls := class("AVCaptureDevice")
	if cls == 0 || mediaType == 0 {
		return -1
	}
	var st int64
	withPool(func() { st = int64(msg(cls, "authorizationStatusForMediaType:", mediaType)) })
	return st
}

func tccStatusName(st int64) string {
	switch st {
	case avAuthNotDetermined:
		return "not-determined"
	case avAuthRestricted:
		return "restricted"
	case avAuthDenied:
		return "denied"
	case avAuthAuthorized:
		return "authorized"
	}
	return fmt.Sprintf("unknown(%d)", st)
}

// usageDescription reports whether the main bundle's Info.plist has the
// usage-description key for kind (an unbundled binary has none).
func usageDescription(kind ptypes.DeviceKind) bool {
	key := "NSCameraUsageDescription"
	if kind == ptypes.AudioInput {
		key = "NSMicrophoneUsageDescription"
	}
	found := false
	capPool(func() {
		if b := msg(class("NSBundle"), "mainBundle"); b != 0 {
			found = msg(b, "objectForInfoDictionaryKey:", nsString(key)) != 0
		}
	})
	return found
}

// inAppBundle reports whether the process runs from an .app bundle (then
// the bundle, not Terminal, is TCC's responsible app).
func inAppBundle() bool {
	app := false
	capPool(func() {
		if b := msg(class("NSBundle"), "mainBundle"); b != 0 {
			app = strings.HasSuffix(labelString(msg(b, "bundlePath"), 4096), ".app")
		}
	})
	return app
}

// errNoUsageDescription: macOS kills an app bundle that triggers a TCC
// prompt without the usage-description key, so the backend refuses first.
var errNoUsageDescription = errors.New("darwin capture: the app bundle's Info.plist lacks NSCameraUsageDescription/NSMicrophoneUsageDescription")

// tccPreflight decides whether camera (VideoInput) or microphone
// (AudioInput) capture may proceed: ErrCaptureDenied when TCC refused,
// and when the decision is still open in an app bundle that could not
// show the prompt without being killed. Opening a device while
// undetermined shows the prompt (or, unbundled, Terminal's).
func tccPreflight(kind ptypes.DeviceKind) error {
	mt := avMediaTypeVideo
	if kind == ptypes.AudioInput {
		mt = avMediaTypeAudio
	}
	err, ask := tccDecision(authStatus(mt))
	if err != nil {
		return err
	}
	if ask && inAppBundle() && !usageDescription(kind) {
		return errors.Join(ptypes.ErrCaptureDenied, errNoUsageDescription)
	}
	return nil
}

// RequestOSCapturePermission asks TCC for camera (VideoInput) or
// microphone (AudioInput) access, showing the system prompt while the
// decision is open, and waits for the answer (at most two minutes).
// Denied, restricted, unanswered: ErrCaptureDenied. Other kinds need no
// permission (nil).
func (b *CaptureBackend) RequestOSCapturePermission(kind ptypes.DeviceKind) error {
	if kind != ptypes.AudioInput && kind != ptypes.VideoInput {
		return nil
	}
	if err := loadCapture(); err != nil {
		return nil // no capture at all: the open calls report ErrNoCapture
	}
	mt := avMediaTypeVideo
	if kind == ptypes.AudioInput {
		mt = avMediaTypeAudio
	}
	err, ask := tccDecision(authStatus(mt))
	if !ask {
		return err
	}
	if inAppBundle() && !usageDescription(kind) {
		return errors.Join(ptypes.ErrCaptureDenied, errNoUsageDescription)
	}
	granted, err := awaitCompletion(sigBlockBool, tccRequestTimeout,
		func(blk uintptr) error {
			msg(class("AVCaptureDevice"), "requestAccessForMediaType:completionHandler:", mt, blk)
			return nil
		},
		func(a1, _, _ uintptr) bool { return a1&0xff != 0 },
		nil)
	if err != nil {
		return errors.Join(ptypes.ErrCaptureDenied, err)
	}
	if !granted {
		return ptypes.ErrCaptureDenied
	}
	return nil
}

// screenCaptureAllowed reports the screen-recording permission without
// prompting (true on systems without the API, before macOS 10.15).
func screenCaptureAllowed() bool {
	if cgPreflightScreenCaptureAccess == nil {
		return true
	}
	return cgPreflightScreenCaptureAccess()
}

// requestScreenCapture asks for the screen-recording permission (the
// system prompt appears once per app; it returns without waiting for the
// user): ErrCaptureDenied unless already granted.
func requestScreenCapture() error {
	if screenCaptureAllowed() {
		return nil
	}
	if cgRequestScreenCaptureAccess != nil && cgRequestScreenCaptureAccess() {
		return nil
	}
	return errors.Join(ptypes.ErrCaptureDenied,
		errors.New("darwin capture: screen recording not allowed (System Settings > Privacy & Security > Screen Recording; restart the browser after granting)"))
}
