//go:build darwin && !ios

package platform

import "browser/platform/darwin"

// nativeCapture returns the macOS capture backend (platform/darwin:
// CoreAudio + AudioQueue input, AVFoundation cameras, ScreenCaptureKit,
// TCC). Everything OS-specific lives there; this file only adapts it.
func nativeCapture() CaptureBackend { return darwin.Capture() }
