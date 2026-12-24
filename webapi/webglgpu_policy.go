package webapi

// WebGLGPUPolicy is an optional Host interface: WebGLUseGPU() true lets
// a new WebGL context of the window use the sandboxed GPU helper
// (platform/gpu/client) when it is available; false, or a host without
// it: software WebGL. The engine implements it from the user's GPU
// setting and the site's "Use GPU for 3D graphics" permission
// (engine/gpupolicy.go). Asked once per context creation, on the
// window's goroutine.
type WebGLGPUPolicy interface {
	WebGLUseGPU() bool
}

// WebGLSoftwareLive reports whether the window has a live WebGL context
// rendered in software (for the engine's slow-3D hint,
// engine/gpuhint.go; never exposed to pages). Window goroutine.
func (w *Window) WebGLSoftwareLive() bool {
	live, gpu := w.WebGLGPUStatus()
	return live > gpu
}
