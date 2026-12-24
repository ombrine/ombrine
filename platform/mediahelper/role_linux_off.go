//go:build linux && !android && (!(amd64 || arm64) || novaapi || nogpu)

package mediahelper

// Without the helper sandbox (-tags nogpu), without VA-API (-tags novaapi)
// or on other architectures, Linux codecs (V4L2 M2M; VA-API where built)
// run in the browser process.
func init() { inProcess("this build has no media helper") }

// Dispatch does nothing here: there is no media helper role.
func Dispatch() {}
