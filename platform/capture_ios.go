//go:build ios

package platform

import "browser/platform/internal/hostsvc"

func nativeCapture() CaptureBackend {
	if h := hostsvc.Get(); h != nil && h.Capture != nil {
		return h.Capture
	}
	return noCapture{}
}
