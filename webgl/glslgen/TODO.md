# webgl/glslgen TODO

Open items (owner in brackets).

- [sir] ir.go could state that the dynamic byte offset of FLoadB/ILoadB
  is a multiple of 4 (webgl/glsl only produces std140 strides). glslgen
  reads the word containing the offset (it ignores the low two bits);
  sir reads the four unaligned bytes. Only hand-built IR can tell them
  apart.
- [webgl GPU mirror] texelFetch/textureSize with a LOD at or beyond the
  texture's level count are driver-defined on the GPU (sir returns 0).
  Passing each sampler slot's level count in a uniform would make them
  exact; not needed for safety (texture units clamp).
- Done (2026-12-25): [webgl GPU mirror] webgl/gpu_glslgen.go passes
  &glslgen.Options{DrawBuffers: maxDrawBuffers} so gl_FragColor broadcast
  stays in sync with MAX_DRAW_BUFFERS.
- [gpu-lead] Run the emitted corpus (TestHandCorpus, TestGLSLTestCorpus,
  the CTS FuzzLink corpus) through the NVIDIA and Mesa compilers in the
  helper; Emit is pure, so a test in platform/gpu can call it directly.
- Possible size/perf work if drivers ever struggle: copy propagation of
  the IR's FMov/IMov chains before printing, and declaring registers as
  locals of main instead of globals (needs Ret handled without a
  function return).

## Mesa radeonsi loop miscompile (found by the GPU CTS run, 2026-12-24)
- conformance2/glsl3/loops-with-side-effects.html, counters 0 and 1, fails
  on Mesa 25.0.7 radeonsi only (NVIDIA and the software path are correct;
  the emitted GLSL was checked by hand). Pattern: a `while (true)` loop
  whose exit condition is computed inside an `if` before a `break`. Mesa
  gets the iteration count wrong (FS for counter 1, both stages for
  counter 0). Possible workaround, low priority: emit loops with the
  condition hoisted into the loop header (or a flag variable assigned on
  every path) like ANGLE's loop rewrites; re-check on Mesa 26.
