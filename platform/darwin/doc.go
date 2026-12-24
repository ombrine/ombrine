// Package darwin is the macOS backend of package platform, written in Go
// without cgo: Cocoa, AppKit and the other system frameworks are called
// through the Objective-C runtime with github.com/ebitengine/purego
// (objc_darwin.go). It is one of only two packages allowed that
// dependency (see CLAUDE.md).
//
// It owns the NSApplication main-thread loop (RunMain, which main must
// call; every AppKit call is marshalled to the main thread), Window (an
// NSWindow implementing platform.Window with input, IME, clipboard,
// fullscreen, drag and drop, menus and NSAccessibility), AudioQueue output
// (OpenAudio), camera, microphone and screen capture through AVFoundation
// and ScreenCaptureKit (Capture), the Keychain, notifications, Finder
// integration and quarantine attributes, file dialogs, theme and locale. Files without the _darwin suffix hold the
// portable helpers (key maps, pixel conversion) so they are tested on
// every OS. Subpackage vt binds VideoToolbox.
package darwin
