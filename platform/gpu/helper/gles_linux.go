//go:build linux && !android && !nogpu

package helper

// SetBackend installs the production GPU server (platform/gpu/gles, via
// platform/gpu/helper/glesbackend). It lives outside this package so that
// the browser-side client, which imports this package for the role
// arguments, never links purego or the GLES bindings; only binaries that
// run the helper role (cmd/browser, GPU test binaries) import glesbackend.
func SetBackend(b Backend) { realBackend = b }
