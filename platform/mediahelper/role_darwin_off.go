//go:build darwin && !ios && nogpu

package mediahelper

// Without the helper sandbox (-tags nogpu), VideoToolbox must not run
// unsandboxed in the browser process unless BROWSER_MEDIA_HELPER=0 is set.
func init() {
	disableBackends([]string{"videotoolbox"}, false)
}

// Dispatch does nothing here: there is no media helper role.
func Dispatch() {}
