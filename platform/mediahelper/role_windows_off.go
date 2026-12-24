//go:build windows && nogpu

package mediahelper

// Without the helper sandbox (-tags nogpu), Media Foundation must not run
// unsandboxed in the browser process unless BROWSER_MEDIA_HELPER=0 is set.
func init() {
	disableBackends([]string{"mediafoundation"}, false)
}

// Dispatch does nothing here: there is no media helper role.
func Dispatch() {}
