package platform

import "browser/platform/windows"

// nativeCapture returns the Windows capture backend: WASAPI microphones and
// loopback, Media Foundation cameras, DXGI desktop duplication (GDI
// fallback) for screens and windows (platform/windows capture_*.go,
// devices_windows.go).
func nativeCapture() CaptureBackend { return windows.Capture() }
