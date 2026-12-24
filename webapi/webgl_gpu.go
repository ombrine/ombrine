package webapi

import (
	"browser/platform/gpu/proto"
	"browser/webgl"
)

// GPU WebGL plumbing: a window's new WebGL contexts run on the GPU helper
// when the host's WebGLGPUPolicy allows it and the helper is available.
// The helper client (platform/gpu/client) is reached through the function
// variables below, installed by webgl_gpuclient.go; any failure falls back
// to software rendering.

// webglGPUAvailable reports whether GPU WebGL can be used at all
// (client.Available); nil: never.
var webglGPUAvailable func() (ok bool, why string)

// webglGPUOpen opens a GL context on the helper for a site (client.Open).
var webglGPUOpen func(version int, flags proto.ContextFlag, width, height int, site string) (proto.Conn, error)

// glOpenGPU returns a GPU channel for a new context, nil for software.
func (w *Window) glOpenGPU(ver webgl.Version, a webgl.ContextAttributes, width, height int) webgl.GPUConn {
	p, ok := w.host.(WebGLGPUPolicy)
	if !ok || webglGPUAvailable == nil || webglGPUOpen == nil || !webgl.GPUSupported() || !p.WebGLUseGPU() {
		return nil
	}
	if ok, _ := webglGPUAvailable(); !ok {
		return nil
	}
	// antialias stays off (reported false, as in software mode)
	var f proto.ContextFlag
	if a.Alpha {
		f |= proto.FlagAlpha
	}
	if a.Depth {
		f |= proto.FlagDepth
	}
	if a.Stencil {
		f |= proto.FlagStencil
	}
	if a.PremultipliedAlpha {
		f |= proto.FlagPremultipliedAlpha
	}
	if a.PreserveDrawingBuffer {
		f |= proto.FlagPreserveDrawingBuffer
	}
	conn, err := webglGPUOpen(int(ver), f, width, height, w.origin())
	if err != nil || conn == nil {
		return nil
	}
	return conn
}

// WebGLGPUStatus reports the window's live WebGL contexts and how many
// of them render on the GPU (the others are software).
func (w *Window) WebGLGPUStatus() (live, gpu int) {
	if p := w.cv.glPage; p != nil {
		return p.GPUStats()
	}
	return 0, 0
}

// webglGPUAllowed asks the host's policy whether WebGL contexts may use
// the GPU helper (false when GPU WebGL cannot run at all). Captured at
// Worker construction for the worker's contexts.
func (w *Window) webglGPUAllowed() bool {
	p, ok := w.host.(WebGLGPUPolicy)
	if !ok || webglGPUAvailable == nil || webglGPUOpen == nil || !webgl.GPUSupported() {
		return false
	}
	if ok, _ := webglGPUAvailable(); !ok {
		return false
	}
	return p.WebGLUseGPU()
}

// WebGLUseGPU implements WebGLGPUPolicy for dedicated workers: the
// creating document's decision, captured at construction (service
// workers and worklets: software).
func (h *workerHost) WebGLUseGPU() bool {
	return h.wk != nil && h.wk.h != nil && h.wk.h.cfg.useGPU
}
