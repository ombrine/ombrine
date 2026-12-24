//go:build windows && nogpu

package mediahelper

// Without the helper sandbox (-tags nogpu), Media Foundation runs in the browser
// process.
func init() { inProcess("this build has no media helper") }

// Dispatch does nothing here: there is no media helper role.
func Dispatch() {}
