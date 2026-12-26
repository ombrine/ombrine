# wazero fork (decoder, validator, spec-test data)

This directory holds code and data copied from wazero
(https://github.com/tetratelabs/wazero), **version v1.12.0** (2026-05-28),
licensed under the Apache License 2.0. `LICENSE` and `NOTICE` are wazero's,
kept unchanged. Owner decision 2026-12-23: vendored code, not a go.mod
dependency; it is browser-go code from here on and only `wasm/...` may
import it.

What was copied (upstream path -> here):

- `api/features.go`, the type part of `api/wasm.go` -> `api/`
  (the experimental feature flags were moved into `api/features.go`)
- `internal/leb128`, `internal/ieee754` -> `leb128/`, `ieee754/`
- `internal/wasm`: module representation, module and function validation,
  constant expressions, opcode tables -> `wasm/`
- `internal/wasm/binary` (binary decoder) -> `wasm/binary/`
- `internal/integration_test/spectest/v2/testdata` (the WebAssembly 2.0 spec
  testsuite converted by wast2json, SIMD files included), `.wast`/`.wat`
  sources left out -> `testdata/spectest/v2/`
- `internal/integration_test/spectest/threads/testdata` (the threads
  proposal's atomic.wast, converted by wast2json) ->
  `testdata/spectest/threads/`

Spec test data not from wazero (Apache-2.0, see `LICENSE`): the other
directories of `testdata/spectest/` were generated on 2026-12-24 from the
WebAssembly testsuite repository (https://github.com/WebAssembly/testsuite,
commit 8e2554a5363cfc97c12b99604cde12bd04c4e11c, 2026-12-17; its top level
is the WebAssembly 3.0 test suite) with `wasm-tools json-from-wast`
(wasm-tools 1.264.0). Only the JSON command scripts (compacted, with
`source_filename` made relative) and the binary modules are kept; text
modules that wasm-tools encodes have a `binary_filename`, the others
(mostly `assert_malformed` text) are skipped by the runner. wazero's own
copies of the exception-handling, tail-call, extended-const and
typed-function-references suites were not used: they predate the 3.0
versions of those tests. One directory per suite (the runner,
`wasm/spectest_test.go`, gives each its feature set):

- `exception-handling/`: tag, throw, throw_ref, try_table
- `legacy-exceptions/`: `legacy/*.wast` (try/catch/delegate/rethrow);
  wasm-tools no longer parses the legacy text, so rethrow, throw,
  try_catch and try_delegate were converted by wabt's wast2json 1.0.36
  (`--enable-exceptions --enable-tail-call`), no_standard_eh by wasm-tools
- `tail-call/`: return_call, return_call_indirect
- `function-references/`: br_on_non_null, br_on_null, call_ref,
  ref_as_non_null, return_call_ref, local_init, ref, type-equivalence,
  unreached-valid, unreached-invalid
- `gc/`: array*, binary-gc, br_on_cast, br_on_cast_fail, cast, extern,
  i31, ref_cast, ref_eq, ref_test, struct, type-canon, type-rec,
  type-subtyping, table-sub
- `extended-const/`: data, elem, global (the 3.0 versions, which hold the
  extended constant expression tests)
- `multi-memory/`: the numbered files (address0, load1, imports3, ...),
  memory-multi, memory_size_import, simd_memory-multi
- `memory64/`: the `*64` files, memory64-imports, memory_copy_mixed,
  table_copy_mixed
- `relaxed-simd/`: relaxed_*, i16x8_relaxed_q15mulr_s,
  i32x4_relaxed_trunc, i8x16_relaxed_swizzle
- `core3/`: the 3.0 versions of core tests that differ from the v2 copy
  (address, align, binary-leb128, binary, br_if, br_table, br,
  call_indirect, call, exports, func, if, imports, linking, local_get,
  local_tee, loop, memory, memory_grow, memory_init, names, ref_func,
  ref_is_null, ref_null, select, table_fill, table_get, table_grow,
  table_init, table, token, utf8-invalid-encoding) plus annotations, id
  and instance

Changes made for browser-go (all files are modified copies; as Apache-2.0
section 4(b) asks, each copied Go file starts with the line "Modified by the
Ombrine project: see wasm/internal/wazero/README.md". The package doc.go
files, `wasm/binary/limits_browser.go` and `names_limit_test.go` are our
own):

- Removed everything runtime-side: the store, module and memory instances,
  host modules, function and memory definitions, engines, DWARF support,
  module IDs, wasmdebug/wasmruntime/internalapi/experimental imports.
- No `unsafe`: `decodeUTF8` copies the bytes.
- `wasm/binary/limits_browser.go`: the WebAssembly JS API implementation
  limits (module size, counts of types, functions, imports, exports,
  globals, data and element segments, tables, function body size, params,
  results, locals, name lengths), and every vector count is checked against
  the remaining input before allocating.
- Malformed `name` sections are ignored instead of failing the module (they
  are custom sections).
- Rec groups (0x4e) are only accepted with typed function references.
- `func_validation.go`: block nesting is bounded (`MaxControlDepth`).
- `module.go`: `global.get` of a mutable global in a constant expression is
  rejected ("constant expression required"; spec tests data.wast,
  elem.wast, global.wast).
- `func_validation.go`: memory alignment exponents >= 16 are rejected up
  front (`1<<align` is an int shift and overflowed on 32-bit platforms,
  accepting align=31; spec test align.wast:873 on GOARCH=386).
- `module.go`, `func_validation.go`: index bounds checks compare as uint64
  instead of `int(index) >= len(...)`, which let 0xffffffff through as -1
  on 32-bit platforms and panicked (found by the decoder fuzzer on
  GOARCH=386).
- `module.go`: function-section type indices are range checked before code
  validation (a `call` to a function with an out-of-range type index
  panicked; found by the decoder fuzzer).
- Custom sections never invalidate a module: empty payloads at the end of
  the module no longer fail (`bytes.Reader.Read` returned io.EOF), repeated
  `name` sections are accepted (the first well-formed one provides names),
  and every custom section, `name` included, is kept in order for the JS
  API's `WebAssembly.Module.customSections`.
- Empty import module names are allowed (the spec and the JS API allow ""
  for module and field names).
- `module.go`: more than one memory (imported plus defined, or several
  imported) is rejected ("multiple memories"); upstream relied on the empty
  module name check for spec test imports.wast:488.
- Value types are gated on the enabled features (`ValueTypeAllowed`,
  `Module.validateValueTypes`, block types, `ref.null exn`, typed `select`):
  upstream accepted exnref and typed references in tables, globals, locals,
  signatures and blocks with only the M1 features (found by the fuzzer: an
  exnref table compiled, then failed at instantiation).
- `func_validation.go`: atomic instructions require exactly their natural
  alignment (upstream accepted smaller alignment hints).
- `binary/table.go`, `binary/import.go`: table element types must be
  reference types, table initializer expressions need typed function
  references, and imported tables cannot have one.
- `func_validation.go`: typed `select` checks both operands against its
  type immediate and pushes that type (upstream ignored the immediate, also
  after `unreachable`); its type is gated on the enabled features.
- `binary/names.go`: a name subsection larger than the remaining section
  is an error (upstream's limit could wrap around).
- `wasm/module.go`: `FunctionType.key` builds the signature string with a
  `strings.Builder` (upstream's `+=` was quadratic in the signature length).
- Wasm 3.0 validation (2026-12-24). New files `wasm/gc.go` and
  `wasm/gc_validation.go` (not from wazero). `api/features.go` gains
  `CoreFeaturesRelaxedSIMD` and `CoreFeaturesGC` (plus reserved
  `CoreFeaturesMultiMemory` and `CoreFeaturesMemory64`).
- GC proposal: `binary/section.go` decodes rec groups, `sub`/`sub final`
  with supertypes, and struct/array types with packed i8/i16 fields and
  mutability; `FunctionType` gains `Kind`, `Fields`, `Elem`, `Final` and
  `Supers`. `binary/value.go` decodes every abstract heap type (one byte or
  0x63/0x64 plus an s33 heap type); `binary/code.go`, `binary/table.go`,
  `binary/element.go` and `binary/const_expr.go` accept the new types and
  the GC constant instructions. `module.go`: type definitions are checked
  first (forward references, supertypes earlier and not final, structural
  subtype matching, depth at most 63) and the iso-recursive canonical index
  is computed (`Module.TypeCanon`, `RecGroupKey`). Reference subtyping
  (`Module.IsSubtype`) covers the abstract hierarchy, declared supertypes
  and type equivalence; upstream's `isRefSubtypeOf` is gone. Constant
  expressions are validated by a typed checker: extended-const, GC
  allocations, `ref.i31`, `any.convert_extern`/`extern.convert_any`, and
  `global.get` of earlier immutable globals; data and element offsets read
  every global in 3.0 mode, table initializers only imported ones. Code
  that needs a function type at an index checks `Kind`.
- `func_validation.go`: validates the 0xfb GC instructions and `ref.eq`.
  `br_table` follows the spec algorithm (operands popped and pushed back
  per label). Initialization of non-defaultable locals is tracked with a
  stack instead of cloning a map at every block. `ref.as_non_null` and
  `br_on_null` on an unknown operand give a bottom reference. Typed
  `select`, `ref.null` and block types take every value and heap type.
  `call_indirect` accepts tables whose type is a subtype of funcref.
  `ref.func` range-checks its index (a declared but out-of-range index
  could panic).
- `func_validation.go`: the 0xfd sub-opcode is a LEB128 u32. Upstream read
  one byte, which worked only for opcodes below 0x80 and those followed by
  a 0x01 byte (decoded as nop). Relaxed SIMD (0x100..0x113) is validated.
- Legacy exception handling (`try`, `catch`, `catch_all`, `rethrow`,
  `delegate`) is validated instead of rejected. A module that mixes it with
  `try_table`, `throw_ref` or exn types is invalid (testsuite
  `legacy/no_standard_eh.wast`).
- `leb128`: `LoadInt33AsInt64` and `DecodeUint64`; a fifth s33 byte with
  the continuation bit set is an overflow.
- Multi-memory and memory64/table64 (`CoreFeaturesMultiMemory`,
  `CoreFeaturesMemory64`). `binary/limits.go` decodes limits flags
  0x04-0x07 (64-bit, u64 bounds). `binary/memory.go`: a memory64 memory
  may declare up to 2^48 pages and sets `Memory.Is64`, `Min64`, `Max64`
  (Min/Cap/Max stay the clamped uint32 view). `binary/table.go`:
  `Table.Is64`, `Min64`, `Max64`. `binary/section.go`/`decoder.go`: the
  memory section may hold several memories (`Module.MemoryList`;
  `MemorySection` is the first), at most `MaximumMemories` (100, as V8)
  imported plus defined. `binary/data.go`: `DataSegment.MemoryIndex`.
  `module.go`: `AllDeclarations` returns every memory; data segments,
  exports and instructions check the memory index, and offsets use the
  memory's or table's address type. `func_validation.go`: the memarg
  memory index (flags bit 6) and the u64 offset (below 2^32 for 32-bit
  memories) are read for every load/store, SIMD and atomic access;
  memory.size/grow/fill/copy/init take memory indices; address, length
  and table index operands are i64 for 64-bit memories and tables (the
  smaller type for copies between mixed ones).
- `wasm/binary/specvalidate_test.go` (validation-only spec runner) and
  `wasm/binary/fuzz_validate_test.go` (fuzz target with all features).
- `binary/code.go`: a local's reference heap type that runs past the
  function body is an error (it made the body length negative, and
  `make` panicked; found by fuzzing).
- Package doc comments: added `ieee754/doc.go`, `leb128/doc.go`,
  `wasm/doc.go` and `wasm/binary/doc.go`, and rewrote the package comment
  of `api/wasm.go`.
