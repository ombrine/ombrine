//go:build !linux

package v4l2

// sysEnv: V4L2 exists only on Linux; Devices and Open return
// ErrNoCapture elsewhere and Watch never fires.
func sysEnv() *env { return nil }
