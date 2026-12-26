# webgl/sir TODO

Package state (M1): IR verifier, optimiser, register allocator, 64-lane SoA
interpreter, Budget, public execution API (exec.go, machine.go, budget.go,
builder.go). The contract files ir.go / texture.go are unchanged.

## Performance

- SIMD back end: kernels8.go holds one 8-wide block per loop iteration for
  every hot op, including one row kernel per transcendental (kFPow, kFExp,
  kFExp2, kFLog, kFLog2, kFSin, kFCos, kFInvSqrt, kFSqrt) built on one scalar
  function per op in scalar.go. A tagged back end
  (`goexperiment.simd && amd64`) replaces those kernel bodies and keeps the
  scalar ones as the fallback and the bit-exactness oracle. The layout
  already fits: SoA rows of 64 lanes, contiguous and padded to 8; masked
  writes go through a scratch row plus a blend.
  The determinism rules still hold: no FMA, float32 rounding after each
  multiply, transcendentals via float64. pow/exp2/log2 are plain float64
  polynomial code a SIMD back end can reproduce operation for operation
  (pow4 shows the lane-parallel form); sin/cos and the rest still use the
  math package.
  The coordinator's GOEXPERIMENT=simd trial gave 3-5x on these kernels, but
  archsimd is not adopted yet (unstable API; legacy-SSE in AVX code costs
  3-5x on Zen 3 / Intel without VZEROUPPER care, so a CI disassembly check
  is needed). Revisit with Go 1.28+.
- Small triangles: raster fills a 16-quad batch across triangles of a tile
  (flushes on full, on pixel overlap or at tile end), so tiny triangles
  still run mostly full 64-lane batches. Per-instruction overhead only
  dominates partial batches (see below).
- Fixed cost per instruction dominates small batches (4-lane quads run at
  about 1/8 of the 64-lane throughput). Options: more superinstructions
  (FMul+FAdd already fuse into FMad, exact; add dot2/dot3/dot4 and
  normalize); run vec4 groups as one instruction.
- Loop-invariant code motion for varying values (only uniform values are
  hoisted, to the per-batch prologue).
- Done: the uniform prologue and its splat rows are cached per Machine,
  keyed on the uniform words they read (compared each batch, at most 1024
  words; prologues that read uniform blocks are never cached, since block
  bytes may change in place). Outputs with one hoistable top-level
  definition are uniform and read a splat row (solid fills run no per-lane
  code). Output rows are therefore read-only for callers.
- Still per batch: constant or uniform initialisers of varying multi-def
  webs (xFBcast / FConst into a register).
- Dispatch: plain vector ops skip run's control switch (run kind byte).
  What remains per instruction is the vecOp jump plus about 13 machine
  instructions per operand slice (bounds checks and pointer masking). Next
  steps: vec4-grouped instructions (one dispatch for the 4 component ops of
  a vector op), or kernels taking row offsets into one backing array.
- More VS/SV variants: FPow with a scalar exponent (xFPowVS, already done),
  FStep with a scalar edge or value (xFStepSV/xFStepVS, done 2026-12-25)
  and unsigned compares (xULtVS..xUGeVS, done 2026-12-25); IDiv/IMod by a
  constant remain.
- pow, exp, exp2, log, log2 use own float64 polynomial kernels (pow.go,
  powkern.go): within 1 ulp of the math package after rounding (differing
  results are rare, see TestPowAccuracy; SIR_DENSE=1 for the exhaustive
  sweep), identical on every architecture (no FMA fusion, no assembly).
  pow with a lane-invariant exponent runs 4 interleaved lanes (pow4), the
  template for a SIMD version. Possible next steps: a table-driven log2
  (no division, lower degree), the 4-lane form for exp/exp2/log/log2 rows
  and for pow with a varying exponent.
- Done (2026-12-25): Tex builds per-quad derivatives only for t.shape.grad
  components (skipping the unused layer coordinate of 2D array textures);
  one Sample call per batch per op already.

## Semantics / robustness

- Derivatives are "fine" (per-row/column in each quad) for dFdx, dFdy and
  fwidth; coarse variants, if GLSL ES 3.x ever needs them, need new ops.
- Block loads at an unaligned in-range byte offset read the little-endian
  word at that offset (by design; the api helper validates std140 offsets).
- Webs analysis: blocks x varying webs > 2^25 bits fails Prepare with "program
  too complex for the back end". Sparse liveness would lift this; real
  shaders are orders of magnitude below it.
- Limits are enforced in Prepare (MaxNesting 256, MaxArrayScalars 16384
  summed over arrays, MaxTexOps 4096, MaxMachineBytes 8 MiB). Tune them with
  the glsl and api owners if real content hits them.

## Tests

- FuzzExec / FuzzVerify ran on a lab host (several minutes each, clean). Add
  a longer nightly run once a fuzz farm script exists.
- Add a differential test against the glsl lowering of real shaders once
  glsl publishes a corpus (today the tests use Builder programs and random
  valid programs).
