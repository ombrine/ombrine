// Package webgl is the Go side of WebGL 1 and WebGL 2: a pure software
// implementation with OpenGL ES 3.0 semantics (WebGL 1 is a subset). The JS
// bindings live in webapi (webapi/webgl*.go).
//
// Package tree:
//
//	webgl          GL state machine: objects, validation, errors, limits,
//	               extensions, the draw pipeline (vertex fetch with robust
//	               access, vertex shading, primitive assembly hand-off),
//	               transform feedback, queries, context loss, budgets.
//	webgl/glsl     GLSL ES 1.00 / 3.00 front end: preprocessor, parser,
//	               type checker, WebGL validator (ANGLE-like limits), linker,
//	               lowering to webgl/sir. The security core: fuzzed.
//	webgl/sir      Shader IR (the contract between glsl and the back end),
//	               optimiser, register allocation and the interpreter (SoA
//	               lanes in 2x2 quads, execution masks, per-draw budget).
//	webgl/tex      Texture and renderbuffer storage, internal formats, pixel
//	               upload/readback conversion, mipmaps, sampling (implements
//	               sir.Texture).
//	webgl/raster   Tile-binned multithreaded rasteriser: clipping, culling,
//	               perspective-correct interpolation, depth/stencil,
//	               blending, scissor, polygon offset, points and lines.
//
// Security model: everything is memory-safe Go with no JIT and no native
// code. Shaders are validated, every buffer/texture/uniform access is
// clamped or returns zero, draws run under an instruction and wall-clock
// budget and abort (and eventually lose the context) instead of hanging,
// and all storage is charged to per-page budgets. See engine/SECURITY.md.
package webgl
