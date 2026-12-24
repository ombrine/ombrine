// Package gles is the GPU helper's renderer: the EGL/GLES bindings and the
// executor of the platform/gpu/proto command stream.
//
// It runs only inside the sandboxed GPU helper process (stage 2), never in
// the browser process. On Linux it loads libEGL.so.1 and libGLESv2.so.2
// with purego (the only GPU use of purego in the tree; owner decision
// 2026-12-24) and calls GL through purego.SyscallN on resolved symbol
// addresses (RegisterFunc's reflection costs several hundred ns a call;
// it is used only for the two GL entry points that mix integer and float
// arguments). On other systems, and with the nogpu build tag, Init
// returns ErrUnsupported.
//
// Init picks an EGL device (EGL_EXT_platform_device; the DRM render node
// in InitOptions.DeviceHint, else the first hardware device), creates a
// robust GLES 3.0 probe context (EGL_EXT_create_context_robustness with
// robust access and lose-context-on-reset is mandatory) and refuses
// software renderers. Serve then executes commands: one EGL context per
// OpCreateContext (no sharing), per-context name tables, a default
// framebuffer FBO per context, zero-filled storage, programs set up
// following the webgl/glslgen conventions (_u, _sI, _BI), readback into the
// download area, and replies with the first failure, the GL error and the
// robustness reset status. On a GPU reset the helper replies and exits.
//
// The command stream comes from the trusted browser, but every Ref, size,
// name and count is validated before GL sees it, and the decoder and
// dispatch are fuzzed against a fake GL table (no GPU needed).
//
// Threading: GL contexts are bound to OS threads. Init, Warm and Serve
// lock the calling goroutine to its thread while they run and make their
// context current themselves, so they may be called from any goroutine,
// one at a time.
package gles
