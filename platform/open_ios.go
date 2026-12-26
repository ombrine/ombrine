//go:build ios

package platform

import "errors"

// Open attaches to the iOS shell backend (wired once platform/android
// and internal/iosenv are added).
func Open(title string, w, h int) (Window, error) {
	return OpenWith(title, w, h, OpenOptions{})
}

// OpenWith attaches to the iOS shell backend.
func OpenWith(title string, w, h int, o OpenOptions) (Window, error) {
	return nil, errors.New("platform: iOS shell backend not wired yet")
}
