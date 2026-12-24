// Package gpu is the root of the GPU helper: GPU-accelerated WebGL through
// a separate, sandboxed process (owner decision 2026-12-24; Linux first).
//
// The browser never loads a GPU driver. When a site the user has opted in
// creates a WebGL context, the browser starts its own executable again
// (os.StartProcess, never os/exec, never another program) in the "gpu"
// helper role. The helper sandboxes itself (user, mount, PID, network,
// IPC and UTS namespaces with a tmpfs root holding only the libraries and
// device nodes it needs, Landlock, no_new_privs, no capabilities, then
// seccomp-bpf synchronised over all threads), loads libEGL.so.1 and
// libGLESv2.so.2 with purego and executes GLES commands that the browser
// sends over a socketpair, with bulk data in a shared memfd.
//
// Subpackages:
//
//   - proto: the wire protocol (pure Go, every OS): commands, replies,
//     limits, and the Conn interface webgl uses. Both sides validate.
//   - sandbox: Linux namespaces, Landlock, capabilities and seccomp-bpf
//     (pure Go syscalls, no purego).
//   - client: browser side: spawning the helper, the transport, shared
//     memory rings, the supervisor (deadlines, crash detection, restart
//     with backoff, context loss, site blocking). No purego.
//   - gles: helper side only: the EGL/GLES bindings (purego, Linux, only
//     libEGL.so.1 and libGLESv2.so.2) and the command executor.
//   - helper: the helper role entry point (stage 1 sandbox setup, stage 2
//     GPU server), called from cmd/browser before anything else runs.
//
// The browser side (webgl's GPU mirror, webgl/gpu*.go) does every piece
// of WebGL validation before a command is sent, re-emits shaders from its
// own validated IR (webgl/glslgen) and keeps all resource accounting; the
// helper is treated as compromised-capable: shared memory written by it is
// copied out before use and nothing it reports is trusted for a size.
//
// Policy (owner decision 2026-12-24): GPU WebGL is off by default and
// turned on per site; BROWSER_GPU=0 forces it off. Software WebGL stays the
// fallback at every failure point.
package gpu
