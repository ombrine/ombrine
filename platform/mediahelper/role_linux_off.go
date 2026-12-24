//go:build linux && !android && (!(amd64 || arm64) || nogpu)

package mediahelper

import "browser/internal/androidenv"

// This build has no media helper: -tags nogpu (no helper sandbox) or an
// architecture other than amd64 and arm64. Hardware video codecs must not
// run in the browser process, so the Linux backends are replaced by
// disabled stand-ins unless BROWSER_MEDIA_HELPER=0 is explicitly set.
//
// Under the Android shell (the x86_64 APK is such a build) the stand-ins
// always apply, and the status belongs to the shell's media service
// (androidshell.go, whose init runs first).
func init() {
	disableBackends([]string{"vaapi", "v4l2m2m"}, androidenv.Active())
}

// Dispatch does nothing here: there is no media helper role.
func Dispatch() {}
