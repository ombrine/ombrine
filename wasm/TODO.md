# wasm — open items

## Engine
- Threads (done 2026-12-24, coi-wasm): shared memories (sharedmem.Buffer
  reserved at the effective maximum), atomics, wait/notify across Stores,
  agent interrupts, growth seen by other agents, threads spec suite and a
  wazero differential with threads. Open: the webapi bindings (coi):
  WebAssembly.Memory({shared:true}) (TypeError without maximum, Chromium:
  "If shared is true, maximum property should be defined."), memory.buffer
  as a frozen, non-growable SharedArrayBuffer at the current length (a new
  object after each grow with delta > 0 in this agent: the grow hook;
  also re-check SharedBuffer().Len() on each .buffer read for growth by
  other agents; grow(0) keeps the object), Config.Agent = rt.Agent(),
  structured clone of shared memories (NewSharedMemory in the receiver).
- Milestone 2 (2026-12-24, wasm2): SIMD and relaxed SIMD, exception
  handling (exnref and legacy), tail calls, typed function references, GC,
  extended-const, multi-memory and memory64/table64 are implemented and on
  by default (`FeaturesDefault = FeaturesChromium156`). Spec suites pass
  except two cases: a table whose minimum is above the implementation
  limit is rejected at compile time, as V8 does (core3/table.wast:9,
  memory64/table64.wast:9).
  Open:
  - Limits of 64-bit memories and tables are clamped to 2^32-1 in the
    public `Limits` (uint32). Only the JS type reflection of huge declared
    maxima would show it.
  - JS string builtins (`{builtins: ['js-string']}`,
    `importedStringConstants`) and JSPI are not implemented. dart2wasm and
    Kotlin/Wasm output uses them (see the real-world notes from wasm2).
  - SIMD runs as scalar Go: about 30-120 ns per op in a loop, 3-8 times
    faster than wazero's interpreter, but far from native.
  - GC objects are plain Go values. Allocation is charged to the Store's
    budget (objects of 1 KiB and more each carry their own charge; smaller
    ones are charged in shared groups of 32 objects or 4 KiB), and the
    charge is released when Go's collector frees them. Wasm has no
    finalizers, so nothing runs code at collection.
  - RuntimeError messages that differ from V8 for the same trap (found by
    the V8 differential): rem by zero ("remainder by zero"), float to int
    ("float unrepresentable in integer range"), div_s INT_MIN/-1 ("divide
    result unrepresentable"), call_indirect null / signature / index
    ("null function", "function signature mismatch", "table index is out
    of bounds"), table.init and memory.init ("element segment out of
    bounds", "data segment out of bounds"), throw_ref null ("rethrowing
    null value"). Several share one TrapCode today, so they need new codes.
    The trap order also differs from V8 in two cases where both engines
    trap: array.copy with a null source and an out-of-bounds destination,
    and array.init_elem with both ranges out of bounds. Our order follows
    the spec.
- Performance (wasmperf, 2026-12-24): done are superinstructions (fuse.go),
  the hot SIMD ops plus same-instance calls and returns inside fast,
  classified i8x16.shuffle, deterministic NaNs, and the OpenSSL AES/GHASH
  intrinsics (intrinsics*.go). Measurements are in the wasmperf report.
  Next ideas, largest first:
  - Calls, returns and the GC ref ops (struct.get_ref, array.get/set,
    ref.cast, call_ref) in fast for functions with reference slots.
    Kotlin/Wasm returns to Store.run once per ~150 instructions for these.
  - Bounds-check hoisting for repeated loads from one base in a block.
  - More fusions from the dynamic histograms: Load8U(add3), load->store
    byte copy, ShlImm->Load32Idx, MulImmAdd->Add, a load with
    pre-increment of its base local (`*++p`).
  - PGO (a default.pgo for cmd/browser) is worth a try for fast's block
    layout; that is a cmd/browser decision.
  - BenchmarkKernels under go test runs 1.1-2x slower than the same
    kernels in a browser page (matmul 519 vs 263 ms at baseline). The
    cause is not understood yet (Store config, GC, code layout?).

## Cross-package needs
- Done (webapi/cachestorage.go, profile/cachestore): CacheStorage
  (`window.caches`). Discord's libdiscore loader now initialises.
- engine/ui: long-running script (Ombrine.wasm, below). Chromium never
  kills a busy page; it shows "Page unresponsive" with Wait / Exit page.
  Today engine Config.ScriptTimeLimit (30 s) interrupts the call. The
  wasm side is done: an interrupted instance is left trapped
  (TrapInterrupted, `Instance.Interrupted`; JS imports interrupted inside
  report it via `Store.MarkInterrupted`), so later calls fail with a
  RuntimeError instead of resuming half-updated state. Wanted from the
  engine/UI: offer Wait (lift the limit for that page) before terminating.

## External workload: Ombrine itself compiled to Wasm (cmd/wasmdemo)
A real, very large Go module: `cmd/wasmdemo/build.sh` (GOOS=js GOARCH=wasm
build of ./cmd/browser, -s -w: 112.7 MB; Go's own wasm_exec.js glue), served
by `wasmdemo` and loaded by our browser (`-headless` or the GUI with
JavaScript allowed). Measured 2026-12-23 on a lab host (Xeon, 40 threads):
- Works: compile + validate + instantiate of the 112 MB module in ~1.5 s
  (instantiated at ~1.95-2.1 s after page start, lazy translation), the Go
  runtime starts, the module's whole GUI paints into the canvas (first frame
  ~4.3 s after page start), clicks and keys reach it through our canvas
  events, navigation between its built-in pages works. Peak RSS of our
  process 0.8-1.3 GB. No missing import or JS API was hit (wasm_exec.js:
  Reflect.*, DataView, TextEncoder/Decoder, crypto.getRandomValues,
  instantiateStreaming; platform/web: canvas putImageData with a dirty
  rectangle, ResizeObserver, binary WebSocket, fetch arrayBuffer).
  Also runs one level deeper in Chromium: our engine compiled to Wasm
  interprets the module (instantiated 12 s, first frame 25 s).
- Breaks 1, the script time limit (engine Config.ScriptTimeLimit, 30 s):
  heavy work in the module (laying out Wikipedia) is one long export call;
  the limit terminates it in the middle, and Go's runtime crashes at the
  next callback ("unexpected return pc for runtime.handleEvent", then "Go
  program has already exited" on every event). Ideas: for a running Wasm
  export, show the page-unresponsive notice rather than kill (Chromium never
  kills), or once terminated mark the instance as trapped so every later
  call fails cleanly.
- Breaks 2, interpreter speed: with the limit lifted (lab-only build), the
  module fetched en.wikipedia.org over its own TLS through the relay and
  painted the article's HTML after ~7 min, still unstyled (Chromium/V8 does
  it in ~2 s). Focusing the inner address bar saturates the scheduler (the
  caret blink repaints take longer than the blink period), so the Go module
  never goes idle, our event loop never dispatches the queued key events and
  the page stays "not responding" (> 2 min). Go programs return to JS only
  when every goroutine is blocked: per-call speed of big functions (Go's
  wasm functions are large br_table resume dispatchers) matters most.
- Follow-up 2026-12-23 (wasm-lead): after the time limit, calls into the
  interrupted instance now throw WebAssembly.RuntimeError ("instance is
  unusable: an earlier call into it was interrupted") instead of Go's
  runtime crashing on resumed state. The input starvation is not a
  scheduling gap: the engine runs user-interaction tasks first and timers
  fairly, and webapi clamps nested timers to 4 ms after 5 levels as
  Chromium does. Go returns from a Wasm callback only once every goroutine
  is blocked, and with the interpreter the caret-blink repaint inside one
  callback outlasts the blink period, so that single call never returns
  and no task (input included) can run. Only interpreter speed fixes it.
- Reproduce: see cmd/wasmdemo/README.md; then
  `browser -headless -wait 30s -o out.png http://127.0.0.1:8080/` (the
  console prints `wasmdemo: instantiated/firstPaint at N ms`).

## Docs (from the documentation pass, 2026-12-23)
- Package doc comments were added as new files in the vendored tree:
  wasm/internal/wazero/{ieee754,leb128,wasm,wasm/binary}/doc.go, and the
  package comment of wasm/internal/wazero/api/wasm.go was rewritten. List
  them under "Changes made for browser-go" in wasm/internal/wazero/README.md.

## Request from callsx (Discord DAVE, 2026-12-24): faster table-driven crypto
Status (wasmperf, 2026-12-24): items 1 and 3 are done (opLoad32Tab and friends in fuse.go; the
AES_encrypt / gcm_ghash_4bit intrinsics in intrinsics*.go). Item 2 is open (see Performance above).
Discord's DAVE end-to-end encryption runs libdave (Emscripten, OpenSSL without asm) in a worker on
every RTP frame. It works in our interpreter, but frame crypto is ~25-30x slower than Chromium: about
3.3 MB/s per core, ~3.5 ms per 10 KB video frame, so one 720p30 stream costs ~10% of a core per
direction; MLS group setup takes ~2 s (0.2 s in Chromium). Profile (wasm-function sampler on a named
libdave build; Go pprof): gcm_ghash_4bit 52 %, AES_encrypt 24 %, CRYPTO_gcm128_* 10 %; 93 % flat in
wasm.fast, of which dispatch ~17 %, loads with bounds checks ~15 %, i32 xor/and/shifts ~25 %, i64
xor/shifts ~8 %, i32.add ~8 %. Suggested, largest gain first:
1. Table-lookup superinstruction `r = load32(base + ((x >> k) & 0xff) * 4 + off)` (AES T-tables, CRC,
   Huffman), load+xor (i32 and i64), shift+and bit extraction; plus the fused add-imm/load already
   listed above. Estimated 1.5-2x on AES-GCM.
2. Bounds-check hoisting for repeated loads from one base register in a block.
3. Owner decision: recognize OpenSSL's AES_encrypt / gcm_ghash_4bit / gcm_gmult_4bit by a structural
   body hash (the production module has no name section) and run Go code on linear memory (same ABI,
   bounds checked, fall back to interpreting on mismatch): ~4-6x on video frames.
Harness and profiles (outside the repo): the coordinator's callsx scratch directory, davex/.

## Request from callsx (Zoom web client, 2026-12-24): SIMD audio paths
Status (wasmperf, 2026-12-24): all four items below are done (SIMD ops in fast, classified
shuffles with no opSIMDExt dispatch, inline dot, address fusions). Still short of real time.
Zoom's Wasm mode (taken when its WebRTC mode cannot be used: no H.264 in RTCRtpSender capabilities)
runs its audio processing and codecs in audio.simd.wasm (4.7 MB, SIMD, not shared memory). With
Zoom's real glue in a worker, capture processing per 10 ms frame: 9.1 ms mean / 16.9 ms p95 (V8
0.28 ms, 33x), 20-35 ms with its noise suppression (67-87x); JPEG decode in video.simd.wasm 45-49x.
Zoom counts every frame over 10 ms as an underrun. Profile (pprof + op counters):
- fast <-> run <-> simdRun round trip every 8-25 instructions (Store.run 5-12 % flat): run SIMD ops
  inside fast's loop.
- i8x16.shuffle 11-21 % of CPU; 97 % of the shuffles move whole 32-bit lanes (top 3: i32 lanes
  0,2,0,2; alignr by 4 bytes; lanes 0,5,2,7): classify the indices at translate time (i32x4 form,
  64-bit form, byte rotate), and stop dispatching the opSIMDExt no-op (3-6 % of dispatches).
- i32x4.dot_i16x8_s ~10 % with noise suppression (simd_interp.go): SWAR on the two uint64 halves.
- Scalar address arithmetic: i32.add is 12-27 % of dispatches; fuse load/store at
  base + (index << k) + off and i32.shl imm + i32.add (with the fusions listed above).
Estimated 1.5-2.5x together: not enough for real time (needs ~3.5x without noise suppression, 10x+
with it); a faster execution tier would be needed. Harness and profiles: callsx scratch, zoomx/.
