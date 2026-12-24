# webgl/glsl TODO

GLSL ES 1.00 / 3.00 front end for the software WebGL: preprocessor, parser
and type checker, WebGL validator, linker and lowering to webgl/sir.

## State (M1)

- Public API in api.go: Compile, Link, Options/Limits, Shader, Linked and
  the reflection types. Stable since the first publish.
- Khronos WebGL CTS (conformance/glsl and conformance2/glsl3 compile/link
  expectations, 2436 cases, run with GLSL_CTS_DIR=<clone>/sdk/tests): 0
  failures. Two pages are skipped: glsl-function-lessThan.html (commented
  out of the CTS list) and shader-with-double-underscore.html (its fragment
  shader declares an attribute, which ES 1.00 compilers reject).
- Tests: rules_test.go (accept/reject table, logs), exec_test.go (golden
  results by running the lowered programs on sir), glsl_test.go,
  fuzz_test.go (FuzzPreprocess, FuzzCompile, FuzzLink and TestFuzzSeeds).

## Contracts others rely on

- Uniform storage: one layout shared by both stages (ActiveUniform.Offset in
  32-bit words, VS uniforms first, then FS-only ones). One word per scalar,
  matrices column-major, bools 0/1, a sampler word holds the texture unit.
  sir.Program.UniformWords is the same for VS and FS.
- gl_DepthRange is a built-in uniform: when used it appears in
  Linked.Uniforms (and sir.Program.Uniforms) as gl_DepthRange.near,
  gl_DepthRange.far and gl_DepthRange.diff, like ANGLE reports it. **api
  must write those words from the DepthRange state before each draw.**
- Active gl_VertexID / gl_InstanceID are listed in Linked.Attribs with
  Location -1 (conformance2/programs/active-built-in-attribs).
- Identifiers containing "__" are compile errors (ANGLE's WebGL rule; the
  CTS reserved-words page requires it); macro names with "__" only warn.
- Uniform blocks are always std140 (packed/shared are compile errors in
  WebGL 2, as the CTS requires). Program.Blocks lists one entry per block
  array element.
- gl_PointSize is clamped to [1, 1024] on every write and starts at 1;
  gl_FragDepth starts at gl_FragCoord.z and is clamped to [0, 1].
- Dynamic indices are clamped (ICLAMP) to the array bounds: out-of-range
  reads and writes touch a valid element and never trap.
- Unconsumed vertex outputs get Location -1.

## Resource bounds

- Source 1 MiB, 1M tokens, macro expansion budgets, identifier 256/1024.
- Every variable, struct, block, constructed array and return type: at most
  MaxVariableScalars (16384) scalars; arrays of at most that many elements.
- Uniform blocks: instance arrays, std140 size and counts are checked before
  the linker expands members; at most 128k active uniform entries.
- Lowering: 4M scalar value slots per stage (and per shader for constant
  folding), 64k instructions, 16384 private array scalars, nesting 256.
- Interface arrays always live in registers (dynamic indices use select
  chains), so sir Var.Regs is always complete.

## Leftovers

- Precision is checked and reflected, but all arithmetic is highp (fp32):
  allowed by the spec.
- Integer division by zero gives what sir defines (no trap).
- Expression complexity counts tree depth (default 256), not node count;
  very wide expressions are bounded by MaxTokens and the 64k instruction
  cap instead.
- Error recovery: the first error ends compilation (logs carry one error);
  ANGLE reports several.
- Transform feedback: varyings are matched by flattened output name
  (struct members as "s.p", array elements as "v[2]"); ActiveVarying
  carries the output index and the first/count scalar range.
- No GLSL ES 3.10+ features.
