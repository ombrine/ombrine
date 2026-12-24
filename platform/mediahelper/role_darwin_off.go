//go:build darwin && nogpu

package mediahelper

// Without the helper sandbox (-tags nogpu), VideoToolbox runs in the browser
// process.
func init() { inProcess("this build has no media helper") }

// Dispatch does nothing here: there is no media helper role.
func Dispatch() {}
