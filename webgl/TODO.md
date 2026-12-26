# webgl (root package) — leftovers after M1

Owner: the webgl API helper. Subpackages (glsl, sir, tex, raster) keep their
own notes.

## Rendering features
- No MSAA. `antialias` is accepted and reported as false. Multisample
  renderbuffers store their sample count, but rendering is single-sampled
  and a multisample blit is a plain copy.
- No compressed texture formats: compressedTex*Image* give INVALID_ENUM and
  no compressed-texture extension is exposed.
- Extensions are limited to the allowlist in ext.go.
  - Done (2026-12-25): KHR_parallel_shader_compile (WebGL 1/2),
    OES_fbo_render_mipmap (WebGL 1).
  - Still missing: WEBGL_multi_draw, OES_draw_buffers_indexed,
    EXT_disjoint_timer_query(_webgl2), WEBGL_provoking_vertex,
    EXT_texture_norm16.
- UNPACK_COLORSPACE_CONVERSION_WEBGL and drawingBufferColorSpace are
  stored but never applied (only sRGB drawing buffers exist;
  unpackColorSpace is done in webapi/webgl_unpackcs.go).
- The pipeline does not cache shaded vertices across chunks: a long indexed
  draw re-shades a vertex that appears in more than one 48K-index chunk.
  Transform feedback with instancing shades one instance per group, which is
  correct but slow.

## Deferred draw queue (after M1, with raster)
The real fix for core utilisation; design in webgl/raster/TODO.md
("Deferred draw queue"). What it needs from this package:
- Draws go through raster Submit (returns once queued; blocks when the
  queue byte budget is full) instead of a synchronous run; Sync waits for
  all submitted draws and reports the first error (abort or deadline,
  which feeds noteAbort as today).
- Per-draw immutable inputs: vertex and index data, a copy of the
  raster State, the framebuffer attachments, per-draw (or per draw and
  worker) shader objects instead of the per-program machines, and
  snapshots of uniforms, texture bindings and tex.Bound. Charge the
  per-draw copies to the context budget.
- Sync points before: readPixels (and PBO packs), copyTex*Image,
  blitFramebuffer, texImage/texSubImage/texStorage/generateMipmap,
  bufferData/bufferSubData/copyBufferSubData/getBufferSubData on a
  resource a queued draw uses (simplest first version: any), clears
  (or queue them as jobs), deleting or reallocating an attachment,
  resize, Present/Snapshot/Transfer, transform feedback reads, queries
  (occlusion results), fenceSync/clientWaitSync, and loss/Release
  (Sync, then free).
- The draw deadline stays per draw; a per-draw abort flag replaces the
  shared one.

## Context lifecycle
- A loss caused by the implementation (abuse, panic, eviction, memory) is
  final. Only WEBGL_lose_context losses are restored, and only when the
  webglcontextlost event was canceled.
- Budgets: 1 GiB per context, 1.5 GiB per page (window or worker scope),
  2 s per draw.
- Window.Close (and a worker scope's close) releases every context of the
  window's Page (Page.ReleaseAll) and disables the page. Contexts whose
  canvas is collected while the window stays open are still not released:
  they stay on the Page's live list until evicted (16 per page) and keep
  their memory until then (at most the page budget).
- Done: HTMLCanvasElement.transferControlToOffscreen works on the main
  thread and OffscreenCanvas can be transferred to/from dedicated workers
  by postMessage with implicit task/rAF commits to the placeholder
  (webapi/offscreen_xfer.go; commit() was removed from the HTML spec).
  transferToImageBitmap works and always clears the buffer.
- drawImage/texImage/toDataURL of a canvas read the drawing buffer, which
  reads as cleared after a presentation without preserveDrawingBuffer.
  A same-size resize keeps the drawing buffer.

## CTS leftovers (M1)
- conformance2/context/context-attributes-depth-stencil-antialias-obeyed:
  needs MSAA (antialias is reported false).
- conformance/offscreencanvas and conformance2/offscreencanvas
  offscreencanvas-transfer-image-bitmap: the test keeps 16 idle workers
  alive and then starts nested ones; webapi's page limit is 16 live
  workers (DefaultMaxWorkers), so the nested workers wait forever. Not a
  WebGL issue: worker policy (webapi/worker.go).
- Video (imgorient, 2026-12-24): textures/video (webgl1 8/8, webgl2
  68/68) and oes-texture-(half-)float-with-video pass. The 117,251,76 /
  234,51,35 values were sRGB green/red in Display P3: the cases with
  gl.unpackColorSpace = "display-p3", which was stored but ignored. DOM
  sources are now converted to unpackColorSpace (webapi/webgl_unpackcs.go;
  ImageData in display-p3 converts back to sRGB). drawImage(video) was not
  black on the current tree (engine TestVideoFrameToCanvas covers 2D,
  createImageBitmap, VideoFrame and texImage2D). Still failing, media side
  (media/TODO.md): texture-video-transparent (VP8 alpha in WebM is
  dropped) and video-rotation (container rotation metadata not applied).
- textures/misc: tex-image-svg-image-no-natural-width-and-height (engine
  ImageForWebGL SVG sizing), texture-upload-size (one video case).
  exif-orientation passes (images are decoded upright, engine TODO).
- required-extensions (WebGL 2): needs a compressed texture family (ETC
  or S3TC+RGTC).
- Slow files time out under 60 s on a loaded 4-core host: read-pixels-test
  (47 s), multisample-corruption (79 s), out-of-bounds-uniform-array-access
  (87 s), uninitialized-test-2, webgl-draw-buffers, oes-draw-buffers-indexed.

## Accounting
- The drawing buffer is charged to the WebGL budgets (context, then page).
  The canvas pixel budget (reservePixels) is checked once per create or
  resize. Only the presented frame is tracked as a canvas bitmap.

## Cross-package notes
- engine: no change needed. Window.CanvasBitmap returns the presented WebGL
  frame through the canvas hook.

## Identity strings (rebrand agent, 2026-12-23)
- The product is now named Ombrine (internal/brand), and its name must not
  reach pages. params.go's VERSION, SHADING_LANGUAGE_VERSION and
  WEBGL_debug_renderer_info strings were changed from "... browser-go" to
  what Chromium reports with SwiftShader ("WebGL 1.0 (OpenGL ES 2.0
  Chromium)", "WebGL GLSL ES 3.00 (OpenGL ES GLSL ES 3.0 Chromium)",
  "Google Inc. (Google)", "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device
  (Subzero) (0x0000C0DE)), SwiftShader driver)"). Caveat for the WebGL
  lead: bot checks treat a SwiftShader renderer as a headless-Chrome sign.
  If that hurts sites, pick another Chromium-reported renderer string, but
  never one that names the product.

## GPU mode (gpu*.go, phase 2 command stream)

The context mirrors its validated work to the GPU helper through
Options.GPU (a proto.Conn); the Context stays the source of truth for
validation, errors, state, limits and budgets.

- Translator: gpu_glslgen.go sets gpuEmit from glslgen.Emit with the
  default loop caps; pass the context's caps if it gets any.
- Metadata-only textures, buffers and renderbuffers in GPU mode: today
  the CPU copy is kept (double storage, both charged). Drop the CPU
  store once readback paths (copyTex conversions, readPixels into
  textures, generateMipmap fallbacks, getBufferSubData) all read from
  the GPU.
- LossExtension in GPU mode restores in software (the Conn is closed at
  loss). Reopen on restore: an Options.GPUReopen callback from webapi.
- MSAA: antialias stays false (fingerprint parity); multisampled
  renderbuffers are real on the GPU but tex keeps a single sample.
- Line width is never sent (WebGL range is [1,1]); anisotropy is not
  sent (the extension is not exposed).
- WebGL 1 RGB16F/RGB32F color attachments are driver-dependent in GLES.
  The client refuses (software fallback) any driver lacking
  EXT_color_buffer_float, EXT_color_buffer_half_float,
  OES_texture_float_linear or EXT_float_blend (a feature check, no
  driver blocklist); RGB float renderability beyond those is untested.
- Helper contract the mirror relies on: GL state preserved across
  OpPresent, OpResize and OpReadPixels; Ref Len 0 means zero-filled
  storage; FB 0 is the helper's drawing-buffer FBO and BACK maps to its
  color attachment; the drawing buffer starts cleared (depth 1).
- Timer queries are never mirrored (EXT_disjoint_timer_query is not
  exposed in either mode).
