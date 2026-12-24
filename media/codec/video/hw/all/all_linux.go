//go:build !android

// Not on Android (GOOS=android also matches _linux files): purego, which
// the VA-API package needs, does not build there without cgo, and the
// V4L2 M2M backend is left out with it.

package all

import (
	"browser/platform/mediahelper" // runs them in the sandboxed media helper process
	_ "browser/platform/v4l2m2m"   // V4L2 stateful memory-to-memory codecs
	_ "browser/platform/vaapi"     // VA-API through the system libva (stub with -tags novaapi)
)

// The media helper role is dispatched here, once every backend package
// has registered: a media helper process serves its browser and never
// returns from this init.
func init() { mediahelper.Dispatch() }
