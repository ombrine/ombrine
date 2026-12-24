//go:build linux && !android && !nogpu

package gles

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"browser/platform/gpu/proto"
)

const (
	maxExtensions = 512
	maxExtLen     = 128
	maxEGLDevices = 16
	maxInfoString = 2048
	eglNoDisplay  = 0
)

// Server is the GPU renderer of one helper process.
type Server struct {
	g     *realGL
	ready *proto.Ready
	lim   limits
	probe uintptr // the probe context: kept so driver state outlives the seccomp switch
}

// eglBufs are the EGL in/out parameters (heap allocated).
type eglBufs struct {
	devs  [maxEGLDevices]uintptr
	n     [4]int32
	attrs [32]int32
	cfg   [1]uintptr
}

// exitHook replaces os.Exit after a GPU reset (tests).
var exitHook func(int)

// Init loads EGL/GLES, picks a hardware EGL device, creates a robust GLES
// 3.0 probe context and reports the driver and its limits.
func Init(o InitOptions) (*Server, *proto.Ready, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	t0 := time.Now()
	rd := &proto.Ready{Limits: map[string]int64{}, Timing: map[string]int64{}, Info: map[string]string{}}
	g, err := loadGL()
	if err != nil {
		return nil, nil, err
	}
	rd.Timing["gles_dlopen"] = int64(time.Since(t0))
	t1 := time.Now()
	// initDisplay hands b's arrays to EGL as integer addresses through
	// realGL.call, which (unlike SyscallN) does not keep them on the heap:
	// pin b so that it is heap-allocated and cannot move during the calls.
	b := new(eglBufs)
	var pin runtime.Pinner
	pin.Pin(b)
	err = g.initDisplay(o, b, rd)
	pin.Unpin()
	if err != nil {
		return nil, nil, err
	}
	rd.Timing["gles_display"] = int64(time.Since(t1))
	t2 := time.Now()
	ctx, err := g.newContext()
	if err != nil {
		return nil, nil, fmt.Errorf("robust GLES 3.0 context: %w", err)
	}
	if !g.makeCurrent(ctx) {
		g.destroyContext(ctx)
		return nil, nil, fmt.Errorf("eglMakeCurrent: %#x", g.lastEGLErr)
	}
	s := &Server{g: g, ready: rd, probe: ctx}
	fail := func(err error) (*Server, *proto.Ready, error) {
		g.makeCurrent(0)
		g.destroyContext(ctx)
		return nil, nil, err
	}
	rd.Timing["gles_context"] = int64(time.Since(t2))
	rd.GLVendor = g.getString(glVendor)
	rd.GLRenderer = g.getString(glRenderer)
	rd.GLVersion = g.getString(glVersion)
	rd.Info["glsl_version"] = g.getString(glShadingLangVer)
	if isSoftware(rd.GLRenderer) && !o.AllowSoftware {
		return fail(fmt.Errorf("refusing software renderer %q", rd.GLRenderer))
	}
	if g.fGetGraphicsResetStatus == 0 {
		return fail(errors.New("glGetGraphicsResetStatus unavailable"))
	}
	if strat := g.getInt64(glResetNotificationStra); strat != glLoseContextOnReset {
		return fail(fmt.Errorf("context reset strategy %#x, want LOSE_CONTEXT_ON_RESET", strat))
	}
	rd.Robust = true
	n := g.getInt64(glNumExtensions)
	for i := int64(0); i < n && i < maxExtensions; i++ {
		ext := cstring(g.call(g.fGetStringi, glExtensions, uintptr(i)), maxExtLen)
		if ext != "" {
			rd.Extensions = append(rd.Extensions, ext)
		}
	}
	s.queryLimits()
	for i := 0; i < 16 && g.GetError() != glNoError; i++ { // drop errors of unsupported queries
	}
	g.makeCurrent(0)
	rd.Timing["gles_init"] = int64(time.Since(t0))
	return s, rd, nil
}

// isSoftware matches CPU renderers by their renderer string.
func isSoftware(renderer string) bool {
	r := strings.ToLower(renderer)
	for _, s := range []string{"llvmpipe", "softpipe", "swiftshader", "software", "swrast", "lavapipe"} {
		if strings.Contains(r, s) {
			return true
		}
	}
	return false
}

func hasExt(list, ext string) bool {
	for _, e := range strings.Fields(list) {
		if e == ext {
			return true
		}
	}
	return false
}

func clip(s string) string {
	if len(s) > maxInfoString {
		return s[:maxInfoString]
	}
	return s
}

// initDisplay selects the EGL device, initialises its display, checks the
// mandatory extensions and prepares the config, surface and context
// attributes.
func (g *realGL) initDisplay(o InitOptions, b *eglBufs, rd *proto.Ready) error {
	client := cstring(g.call(g.eglQueryString, eglNoDisplay, eglExtensions), 8192)
	if !hasExt(client, "EGL_EXT_platform_device") {
		return errors.New("EGL_EXT_platform_device unavailable")
	}
	if g.call(g.eglQueryDevicesEXT, maxEGLDevices, uintptr(unsafe.Pointer(&b.devs[0])), uintptr(unsafe.Pointer(&b.n[0])))&0xFFFFFFFF == 0 || b.n[0] <= 0 {
		return fmt.Errorf("eglQueryDevicesEXT: no devices (%#x)", g.eglGetErrorNow())
	}
	nDev := min(int(b.n[0]), maxEGLDevices)
	rd.Info["egl_devices"] = strconv.Itoa(nDev)
	pick, pickSW := -1, -1
	var pickNode string
	for i := 0; i < nDev; i++ {
		d := b.devs[i]
		exts := cstring(g.call(g.eglQueryDeviceStringEXT, d, eglExtensions), 4096)
		var drm, render string
		if hasExt(exts, "EGL_EXT_device_drm") {
			drm = cstring(g.call(g.eglQueryDeviceStringEXT, d, eglDRMDeviceFileEXT), 256)
		}
		if hasExt(exts, "EGL_EXT_device_drm_render_node") {
			render = cstring(g.call(g.eglQueryDeviceStringEXT, d, eglDRMRenderNodeEXT), 256)
		}
		g.eglGetErrorNow()
		// Inside the sandbox /dev/dri holds only render nodes, so Mesa
		// omits EGL_EXT_device_drm: a render node alone is hardware too.
		// (Software renderers are refused again by the GL_RENDERER check.)
		sw := hasExt(exts, "EGL_MESA_device_software") || (drm == "" && render == "")
		rd.Info["egl_device"+strconv.Itoa(i)] = clip(fmt.Sprintf("drm=%s render=%s software=%v", drm, render, sw))
		if o.DeviceHint != "" && (o.DeviceHint == render || o.DeviceHint == drm) && (!sw || o.AllowSoftware) {
			pick, pickNode = i, render+" "+drm
			break
		}
		if !sw && pick < 0 {
			pick, pickNode = i, render+" "+drm
		}
		if sw && pickSW < 0 {
			pickSW = i
		}
	}
	if pick < 0 && o.AllowSoftware {
		pick, pickNode = pickSW, "software"
	}
	if pick < 0 {
		return errors.New("no hardware EGL device")
	}
	rd.Info["egl_device"] = strings.TrimSpace(pickNode)
	g.dpy = g.call(g.eglGetPlatformDisplayEXT, eglPlatformDeviceEXT, b.devs[pick], 0)
	if g.dpy == 0 {
		return fmt.Errorf("eglGetPlatformDisplayEXT: %#x", g.eglGetErrorNow())
	}
	if g.call(g.eglInitialize, g.dpy, uintptr(unsafe.Pointer(&b.n[1])), uintptr(unsafe.Pointer(&b.n[2])))&0xFFFFFFFF == 0 {
		return fmt.Errorf("eglInitialize: %#x", g.eglGetErrorNow())
	}
	rd.EGLVendor = cstring(g.call(g.eglQueryString, g.dpy, eglVendor), 256)
	rd.Info["egl_version"] = cstring(g.call(g.eglQueryString, g.dpy, eglVersion), 256)
	dexts := cstring(g.call(g.eglQueryString, g.dpy, eglExtensions), 16384)
	rd.Info["egl_extensions"] = clip(dexts)
	if !hasExt(dexts, "EGL_EXT_create_context_robustness") {
		return errors.New("EGL_EXT_create_context_robustness unavailable: robust contexts are mandatory")
	}
	surfaceless := hasExt(dexts, "EGL_KHR_surfaceless_context")
	rd.Info["egl_surfaceless"] = strconv.FormatBool(surfaceless)
	if g.call(g.eglBindAPI, eglOpenGLESAPI)&0xFFFFFFFF == 0 {
		return fmt.Errorf("eglBindAPI: %#x", g.eglGetErrorNow())
	}
	surfType := int32(0)
	if !surfaceless {
		surfType = eglPbufferBit
	}
	at := b.attrs[:0]
	at = append(at, eglRenderableType, eglOpenGLES3Bit, eglSurfaceType, surfType,
		eglRedSize, 8, eglGreenSize, 8, eglBlueSize, 8, eglAlphaSize, 8, eglNone)
	_ = at
	b.n[3] = 0
	ok := g.call(g.eglChooseConfig, g.dpy, uintptr(unsafe.Pointer(&b.attrs[0])), uintptr(unsafe.Pointer(&b.cfg[0])), 1,
		uintptr(unsafe.Pointer(&b.n[3])))
	switch {
	case ok&0xFFFFFFFF != 0 && b.n[3] > 0:
		g.cfg = b.cfg[0]
	case surfaceless && hasExt(dexts, "EGL_KHR_no_config_context"):
		g.cfg = 0 // EGL_NO_CONFIG_KHR
	default:
		return fmt.Errorf("eglChooseConfig: no GLES 3 config (%#x)", g.eglGetErrorNow())
	}
	if !surfaceless {
		at = b.attrs[:0]
		at = append(at, eglWidth, 1, eglHeight, 1, eglNone)
		_ = at
		g.surf = g.call(g.eglCreatePbufferSurface, g.dpy, g.cfg, uintptr(unsafe.Pointer(&b.attrs[0])))
		if g.surf == 0 {
			return fmt.Errorf("eglCreatePbufferSurface: %#x", g.eglGetErrorNow())
		}
	}
	ca := g.ctxAttrs[:0]
	ca = append(ca, eglContextMajorVersion, 3, eglContextMinorVersion, 0,
		eglRobustAccessEXT, eglTrue, eglResetStrategyEXT, eglLoseOnResetEXT, eglNone)
	_ = ca
	return nil
}

// queryLimits fills Ready.Limits (and the executor's limits) from the
// current probe context.
func (s *Server) queryLimits() {
	g := s.g
	L := s.ready.Limits
	for _, q := range []struct {
		name  string
		pname uint32
	}{
		{"max_texture_size", glMaxTextureSize}, {"max_3d_texture_size", glMax3DTextureSize},
		{"max_array_texture_layers", glMaxArrayTextureLayers}, {"max_cube_map_texture_size", glMaxCubeMapTextureSize},
		{"max_renderbuffer_size", glMaxRenderbufferSize}, {"max_samples", glMaxSamples},
		{"max_draw_buffers", glMaxDrawBuffers}, {"max_color_attachments", glMaxColorAttachments},
		{"max_vertex_attribs", glMaxVertexAttribs}, {"max_vertex_uniform_vectors", glMaxVertexUniformVectors},
		{"max_fragment_uniform_vectors", glMaxFragUniformVectors}, {"max_varying_vectors", glMaxVaryingVectors},
		{"max_vertex_uniform_components", 0x8B4A}, {"max_fragment_uniform_components", 0x8B49},
		{"max_vertex_uniform_blocks", 0x8A2B}, {"max_fragment_uniform_blocks", 0x8A2D},
		{"max_combined_uniform_blocks", 0x8A2E}, {"max_uniform_buffer_bindings", glMaxUniformBufferBinds},
		{"max_uniform_block_size", 0x8A30}, {"uniform_buffer_offset_alignment", 0x8A34},
		{"max_combined_vertex_uniform_components", 0x8A31}, {"max_combined_fragment_uniform_components", 0x8A33},
		{"max_texture_image_units", 0x8872}, {"max_vertex_texture_image_units", 0x8B4C},
		{"max_combined_texture_image_units", glMaxCombinedTexUnits}, {"max_varying_components", 0x8B4B},
		{"max_vertex_output_components", 0x9122}, {"max_fragment_input_components", 0x9125},
		{"max_transform_feedback_interleaved_components", 0x8C8A},
		{"max_transform_feedback_separate_attribs", glMaxTFSeparateAttrib},
		{"max_transform_feedback_separate_components", 0x8C80},
		{"max_element_index", 0x8D6B}, {"max_elements_vertices", 0x80E8}, {"max_elements_indices", 0x80E9},
		{"max_server_wait_timeout", 0x9111}, {"max_program_texel_offset", 0x8905},
		{"min_program_texel_offset", 0x8904}, {"subpixel_bits", 0x0D50},
		{"max_texture_lod_bias", 0x84FD},
	} {
		L[q.name] = g.getInt64(q.pname)
	}
	vw, vh := g.getInt2(glMaxViewportDims)
	L["max_viewport_width"], L["max_viewport_height"] = int64(vw), int64(vh)
	lo, hi := g.getFloat2(0x846E) // ALIASED_LINE_WIDTH_RANGE
	L["aliased_line_width_min"], L["aliased_line_width_max"] = int64(lo), int64(hi)
	lo, hi = g.getFloat2(0x846D) // ALIASED_POINT_SIZE_RANGE
	L["aliased_point_size_min"], L["aliased_point_size_max"] = int64(lo), int64(hi)
	s.lim = limits{
		maxTex: int(L["max_texture_size"]), max3D: int(L["max_3d_texture_size"]),
		maxLayers: int(L["max_array_texture_layers"]), maxCube: int(L["max_cube_map_texture_size"]),
		maxRB: int(L["max_renderbuffer_size"]), maxSamples: int(L["max_samples"]),
		maxAttribs: int(L["max_vertex_attribs"]), maxUnits: int(L["max_combined_texture_image_units"]),
		maxUBOBindings: int(L["max_uniform_buffer_bindings"]),
		maxTFSeparate:  int(L["max_transform_feedback_separate_attribs"]),
		maxDrawBuffers: int(L["max_draw_buffers"]),
	}
	s.lim.clamp()
}

// Warm compiles a program and draws once on the probe context so the
// driver's compiler threads, memory pools and memfds exist before the
// helper installs its seccomp filter.
func (s *Server) Warm() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	t0 := time.Now()
	g := s.g
	if !g.makeCurrent(s.probe) {
		return fmt.Errorf("eglMakeCurrent: %#x", g.lastEGLErr)
	}
	defer g.makeCurrent(0)
	shm := make([]byte, 1<<16)
	e := newExecutor(g, shm, 1<<15, 1<<15, s.lim)
	e.logw = nil
	e.send = func([]byte) error { return nil }
	// Run the warm-up through the executor on a scratch context: it
	// exercises context setup, compile/link, texture upload, a draw,
	// readback and the reply path.
	var enc proto.Encoder
	vs := "#version 300 es\nlayout(location=0) in vec2 p;uniform highp uvec4 _u[1];out vec2 t;void main(){t=p;gl_Position=vec4(p,uintBitsToFloat(_u[0].x),1.0);}\n"
	fs := "#version 300 es\nprecision highp float;uniform highp sampler2D _s0;in vec2 t;layout(location=0) out vec4 o;void main(){o=texture(_s0,t);}\n"
	copy(shm, vs)
	copy(shm[len(vs):], fs)
	verts := []float32{-1, -1, 3, -1, -1, 3}
	vo := uint32(4096)
	for i, f := range verts {
		w := proto.F(f)
		shm[vo+uint32(4*i)], shm[vo+uint32(4*i)+1], shm[vo+uint32(4*i)+2], shm[vo+uint32(4*i)+3] = byte(w), byte(w>>8), byte(w>>16), byte(w>>24)
	}
	enc.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha|proto.FlagDepth), 16, 16)
	enc.Op(proto.OpGen, uint32(proto.KindProgram), 1)
	enc.Op(proto.OpProgram, 1, 0, uint32(len(vs)), uint32(len(vs)), uint32(len(fs)), 0, 0, 0, 1, 0)
	enc.Op(proto.OpUseProgram, 1)
	enc.Op(proto.OpUniformWords, 0, 1, 0, 0, 0, 0)
	enc.Op(proto.OpGen, uint32(proto.KindTexture), 1)
	enc.Op(proto.OpBindTexture, glTexture2D, 1)
	enc.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 4, 4, fmtRGBA, tUByte, 0, 0)
	enc.Op(proto.OpTexParameteri, glTexture2D, glTextureMinFilter, glNearest)
	enc.Op(proto.OpGen, uint32(proto.KindBuffer), 1)
	enc.Op(proto.OpBindBuffer, glArrayBuffer, 1)
	enc.Op(proto.OpBufferData, glArrayBuffer, 24, glStaticDraw, vo, 24)
	enc.Op(proto.OpVertexAttribPointer, 0, 2, glFloat, 0, 8, 0)
	enc.Op(proto.OpEnableVertexAttribArray, 0)
	enc.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
	enc.Op(proto.OpPresent, 1<<15, 16*16*4, 0)
	enc.Op(proto.OpFinish)
	enc.Op(proto.OpReply, 1)
	err := e.handle(enc.AppendBytes(nil))
	st := e.gst.st
	if c := e.ctxs[1]; c != nil && st == proto.StatusOK {
		st = c.st.st
	}
	e.destroyAll()
	g.makeCurrent(s.probe)
	s.ready.Timing["gles_warm"] = int64(time.Since(t0))
	if err != nil {
		return err
	}
	if st != proto.StatusOK {
		return fmt.Errorf("warm-up failed: %v", st)
	}
	return nil
}

// Serve executes command messages read from sock (SOCK_SEQPACKET) with
// bulk data in shm ([0, uploadSize) upload ring, then the download area)
// until the browser closes the socket. It returns nil on EOF.
func (s *Server) Serve(sock int, shm []byte, uploadSize, downloadSize uint32, o ServeOptions) error {
	if uint64(uploadSize)+uint64(downloadSize) > uint64(len(shm)) ||
		uint64(uploadSize)+uint64(downloadSize) > proto.MaxSharedMemory {
		return errors.New("gles: shared memory smaller than its areas")
	}
	if err := syscall.SetNonblock(sock, false); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	e := newExecutor(s.g, shm, uploadSize, downloadSize, s.lim)
	e.testMode, e.probe = o.TestMode, o.Probe
	e.send = func(b []byte) error { return sendMsg(sock, b) }
	if exitHook != nil {
		e.exit = exitHook
	}
	defer e.destroyAll()
	buf := make([]byte, proto.MaxMessage+4)
	for {
		n, err := syscall.Read(sock, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if err := e.handle(buf[:n]); err != nil {
			return err
		}
	}
}

func sendMsg(sock int, b []byte) error {
	for {
		err := syscall.Sendto(sock, b, syscall.MSG_NOSIGNAL, nil)
		if err != syscall.EINTR {
			return err
		}
	}
}
