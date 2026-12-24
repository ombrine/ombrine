package gles

import "errors"

// InitOptions configure Init.
type InitOptions struct {
	DeviceHint    string // DRM render node path (e.g. /dev/dri/renderD128) or ""
	AllowSoftware bool   // accept llvmpipe/softpipe/SwiftShader (tests only)
}

// ServeOptions configure Serve.
type ServeOptions struct {
	TestMode bool            // honour OpTestHang/OpTestProbe; check glGetError after every command
	Probe    func() []uint32 // OpTestProbe handler (sandbox escape probes), from the helper
}

// ErrUnsupported is returned by Init where the GPU renderer is not built
// (non-Linux systems, or the nogpu build tag).
var ErrUnsupported = errors.New("gles: GPU renderer not available on this platform")
