// Package sandbox holds the GPU helper's sandbox policy: which GPU device
// the helper may use (Detect), what it may reach (Policy: device nodes,
// driver configuration, sysfs directories) and the driver environment
// (DriverEnv). The mechanism (namespaces and minimal root, Landlock,
// no_new_privs, capabilities, seccomp, the escape probes) is the shared
// platform/helper package, which the media helper role uses too.
//
// Pure Go, no purego, no cgo; builds on every OS (detection reads the
// filesystem only).
package sandbox

import phelper "browser/platform/helper"

// Mode is the sandbox mode (platform/helper.Mode).
type Mode = phelper.Mode

// Sandbox modes.
const (
	ModeFull         = phelper.ModeFull
	ModeLandlockOnly = phelper.ModeLandlockOnly
)
