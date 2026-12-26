# js — known gaps and follow-ups

The engine: lexer → parser (AST with positions) → scope analysis →
bytecode compiler → stack VM. Conformance is checked by `js/testdata/*.js`;
the expected `.out` files were generated with Node 20, plus small polyfills
for ES2024/2025 methods that Node 20 lacks. The test suite also includes the
hardening tests in `hardening_test.go`. The test262 runner (`cmd/test262`),
its skip list, the current numbers (99.5% of test/language and 99.2% of
test/built-ins pass) and the remaining failure groups are documented in
[TEST262.md](TEST262.md).

## Missing features
- **Intl** (intl*.go) covers NumberFormat, PluralRules, DateTimeFormat,
  RelativeTimeFormat, Collator, ListFormat, Segmenter, DisplayNames, Locale,
  getCanonicalLocales and supportedValuesOf, with locale data for en, fr,
  de, es, it, pt, nl, ja, zh, ko, ru and ar (plus en-GB/AU/CA/IN, fr-CA/CH,
  de-CH/AT, pt-PT, es-MX/US/419/AR, zh-TW, ar-AE/MA/DZ/TN/LY and the
  arab-digit ar regions). Other languages fall back to en (and are not
  reported by `supportedLocalesOf`). Number patterns (percent, currency,
  grouping, ar's latn default since CLDR 42, formatRange collapsing and
  separators), unit and currency names were aligned with Chromium 156.
  Generated data (from what Chromium 156 reports through Intl, i.e. CLDR
  as shipped in its ICU):
  - `intl_displaynames.bin`: DisplayNames languages (Chromium's trimmed
    list), dialects, regions, scripts, currencies, calendars and date
    fields, long/short/narrow, for en fr de es it pt nl ja zh ko ru ar he
    pl tr sv da fi nb cs el hu ro uk id vi th hi plus zh-Hant, zh-HK,
    pt-PT, en-GB/AU/CA/IN, es-419/MX, fr-CA, de-CH (~150 KB);
  - `intl_units.bin`: unit patterns (simple, per-unit and the compounds
    with own data) and currency-name patterns per plural category for the
    NumberFormat locales (~24 KB);
  - `intlCurrencySymbolsLoc` in intl_data.go (symbols/narrow symbols).
  To regenerate: dump the values with Intl in Chromium (a page that calls
  DisplayNames.of / formatToParts over the code lists, with fallback
  "none", plus `-posix` probes to detect dialect names) and pack them with
  the format described in intl_displaynames.go / intl_units.go. Gaps:
  - only the Gregorian calendar; `calendar`, `collation` and `caseFirst`
    are validated and reported but not applied (x/text/collate has no
    case-first);
  - compact notation: long forms ignore plural categories (fr "millier",
    pt "milhão", ru/ar long words), and es-419/MX/US, fr-CA, pt-PT, en-IN
    (lakh/crore) short forms differ from ICU; zh-HK uses the zh-TW data
    (Chromium's zh-HK numbers and units differ); ar-SA unit names are ar's;
    currencies outside the ~50 common ones use the language's or en symbols;
  - DisplayNames for languages without data (e.g. sw) falls back to the
    default locale; es-AR and en-NZ use es-419 / en-GB names (a few
    differ); `of('root')` returns "und";
  - DateTimeFormat builds patterns from a small skeleton table, so rare
    field combinations get a generic space-joined pattern; time zone names
    other than offsets are English (`short`/`long`/`*Generic` for common
    zones);
  - `formatRange` does not collapse shared date fields;
  - plural ranges use the end value's category.
  `rt.SetDefaultLocale(tag)` sets the default locale (default `en-US`).
  Dates use `\u0020` rather than ICU 72's `\u202f` before AM/PM, like
  browsers do for compatibility.
- **Atomics / SharedArrayBuffer** (done 2026-12-24, atomics.go): backed by
  `internal/sharedmem`, shared between Runtimes (`NewSharedArrayBuffer`,
  `SharedBuffer`, `Agent`, `SetCanBlock`, `SetTaskPoster`; see
  ARCHITECTURE.md). Left: the ECMAScript memory model's tearing rules are
  only as good as Go's (plain typed-array accesses to shared memory are
  unsynchronised byte/word accesses); `Atomics.pause` does not spin.
- **Explicit resource management** is not supported: no `using`,
  `await using`, `DisposableStack` or `Symbol.dispose`.
- **Other recent proposals** that are not done: `Math.sumPrecise`,
  `Uint8Array.fromBase64`/`toBase64`, and `Iterator.concat`.
- **Weak references** (weak.go) are real: `WeakRef`, `WeakMap`/`WeakSet`
  (ephemerons: the value is stored on the key object, so a value that
  references its own key does not keep the pair alive) and
  `FinalizationRegistry` (cleanup callbacks are queued from Go cleanups
  and run as jobs by `RunJobs`). Collection depends on the Go GC, so it is
  not deterministic. Symbol-keyed WeakMap entries (registered symbols are
  rejected) hold their values strongly while the symbol is alive.
- **`caller` and `arguments` on functions.** Sloppy functions have no own
  `caller`/`arguments` properties, and `Function.prototype` has no poison-pill
  accessors (matching SpiderMonkey's observable shape for own keys).
- **Tail calls**: none (no engine ships them besides JSC).

## ES modules (`RunModule`, `ImportModule`, `SetModuleHost`)
- **Loading.**
  - Loading is synchronous through `ModuleHost`.
  - Import attributes (`with { type: "json" }`) are parsed but ignored, so
    there are no JSON or CSS modules.
- **Evaluation** is a simplified version of the spec's algorithm.
  - Modules run depth-first in post-order.
  - A module whose dependencies are all synchronous runs synchronously.
  - Pending top-level await in a dependency defers its dependents through
    promises.
  - Ordering between sibling async modules can differ from the spec in
    complex graphs that mix cycles and top-level await.
- **Direct eval and imports.** Direct `eval` inside a module cannot see
  *imported* bindings. Local module bindings are visible.
- **Failed loads and links.** A module whose load or link failed is not
  retried within the same Runtime: the cached error is returned.

## Semantics differences worth knowing
- **Math.** The Math functions and `**` are in `js/internal/jsmath` and give
  Chromium 156's results on Linux x86-64 (where V8 uses glibc's libm,
  built with FMA variants): exp, log, log2 and pow are ports of the Arm
  optimized-routines code glibc uses, expm1, log1p, sinh, cosh, tanh,
  asinh, acosh, atanh and log10 are glibc's fdlibm versions with GCC's FMA
  contractions reproduced, pow has V8's special cases (x*x for 2, sqrt for
  0.5), and hypot is V8's Kahan sum. These match bit for bit on the
  ~500k recorded arguments (see jsmath/oracle_test.go). sin, cos, tan,
  asin, acos, atan, atan2 and cbrt are correctly rounded; glibc's (IBM's
  accurate math library, LGPL, so not ported) misround about 1 argument in
  1000, where we differ from Chromium by one ulp. V8 appears to call the
  platform libm, so Chromium on macOS or Windows may differ from these
  (Linux) results in the last ulp.
- **Date.parse** is strict about out-of-range fields: `2020-02-30` is NaN,
  where V8 rolls it over. The legacy formats accepted are V8-like.
- **Error.prototype.stack** is an accessor returning
  `"Name: message\n    at fn (file:line:col)"` frames (at most 50; columns
  in UTF-16 code units, like V8). The frames are recorded as (code, pc)
  when the error is constructed and formatted on the first read, so
  errors that are thrown and caught without reading `stack` cost no
  source-position lookups. `Exception.Stack` is formatted when the
  exception is returned by a Runtime API method. `Error.stackTraceLimit`
  is not honored. `Error.captureStackTrace` is lazy too and has V8's
  shape (an own `stack` accessor, header read on first access).
  Differences from Chromium 156 left: Error instances get no own `stack`
  accessor (ours is on Error.prototype; Chromium has an own accessor per
  instance and none on the prototype), and an instance's header uses the
  message at first read (Chromium: `e.message = 'b'` after `new
  Error('a')` still gives "Error: a", while a later `e.name` change shows).
- **for-in over a Proxy** does not re-check `has` for each key while
  iterating (like V8).
- **Memory limit.** `SetMemoryLimit` is per Runtime (memacct.go).
  - Allocations made by script are charged to the Runtime (objects,
    closures, environments, strings, array and buffer storage, ...). When
    the charge since the last measurement passes a trigger, the Runtime
    measures what it really retains by walking its reachable graph, and is
    terminated only if that exceeds its limit. Garbage therefore never
    counts against a Runtime.
  - The walk is incremental (slices of 3 ms, at most a third of the
    thread, driven by charges and the watcher): tumblr/twitch Back used to
    stall 0.8-1.3 s in one walk of 350-450 MB of JS heap. It still runs on
    the Runtime's goroutine (it reads VM structures the script mutates);
    moving it off-thread would need a snapshot or a stop-the-VM handshake.
    Small Runtimes (usage bound under 64 MB) still walk in one go, so a
    burst past the limit is stopped within its entry. Past limit/4 over,
    or when the process heap grows by limit/4 during a walk, slices get
    faster (and a short walk finishes at once); past twice the limit, or
    for a large reservation that does not fit, the walk finishes at once.
    Measured: live tumblr/twitch, the longest walk step went from 0.3-0.9 s
    to 4-24 ms, except one step of up to 100 ms for a page's first big
    walk; TestReviewMemoryBounds peaks are as before.
  - A watcher also requests a walk when the process heap grows a lot,
    but the Runtime only starts one if it charged at least 256 KB since
    its last measurement (growth by layout, images or other tabs no
    longer makes every Runtime walk).
  - `SetProcessMemoryLimit` (default 4 GiB) is a last-resort ceiling on the
    process heap: the Runtime with the largest measured usage is
    terminated.
  - `rt.MemoryUsage()` / `rt.MeasureMemory()` report usage.
  - The default limit is 1 GiB.

## Performance
- Benchmarks: `go test -run '^$' -bench 'Corpus|ParseCorpus' ./js` runs the
  self-checking scripts in `testdata/bench` (richards, deltablue, navier,
  splay, raytrace, sha256, scrypt/hashcash proof-of-work, regexp, json,
  strings, vdom, typical site code). `JSBENCH_BUNDLES=dir` adds
  `BenchmarkParseBundles` (parse+compile of real site bundles, not checked
  in), and `TestParsePhases` prints parse / analyze / codegen times.
- No JIT (no safe machine-code generation in pure Go). fib(27) takes about
  42 ms; a 1.1 MB bundle parses and compiles in about 140 ms (parse ~45%,
  analysis ~20%, codegen ~35%).
- What the interpreter does:
  - inline caches for own data properties, prototype data properties and
    getters up to 4 levels down (validated per object on the path), global
    bindings (inlined in the dispatch loop), add-property transitions and
    `defineField`; String/Number prototype methods on primitives;
  - superinstructions: a peephole pass (`fuse`) rewrites common pairs
    (`this`/`getarg`/`getlocal` + `getprop`, local/arg/int pushes,
    `putlocal getlocal`, `putprop pop`, compare + conditional jump) in
    place; fused handlers run only the fast path and otherwise re-dispatch
    the first instruction, so jumps into a pair need no analysis;
  - inline `new` for plain constructors, with slack tracking
    (`funcData.instSlots`) to presize instance slots; object literals
    presize from their property count;
  - single-allocation objects with 2 or 4 inline slots
    (`newObjectSlots`), closures (object + slots + funcData), small
    environments and array iterators; `Object` is 120 bytes (rare fields
    in `objExtra`);
  - for-in over plain objects uses a per-shape key/value cache;
  - no TDZ initialisation for let/const register bindings that cannot be
    read early; void-context assignments skip dup/pop;
  - numeric element keys stay numbers (`a[0] += x` hits the typed-array
    and dense fast paths); int32 bitwise/shift ops are inlined;
  - the compiler reuses code buffers, avoids per-function maps for small
    constant/name pools and allocates inline caches on first run.
  - js perf round 2 (2026-12-23):
    - `run1` is a fast layer: pc, sp and the stack live in locals and are
      written back only before calls, slow paths and throws (`vm.sp = sp;
      f.pc = pc`); common opcodes and IC hits complete inline, misses
      call out-of-line `slow*` helpers, and everything else goes to
      `runSlow(op, err)`, the full instruction set plus throw handling
      (`continue outer` / `goto called` reload the state). Keep values
      that are live across a call out of the loop (reload after calls):
      the Go register allocator otherwise spills them at the loop header
      on every instruction. Interrupt checks (backward jumps, calls) and
      memory charging are unchanged;
    - `new` caches the constructor's "prototype" slot per shape
      (`rt.ctorPrototype`, 2 entries); frames clear locals with `clear`;
    - polymorphic put ICs: `propIC.poly` entries also serve stores (own
      writable slot, or an add-property transition with an exact
      prototype chain: `polyEntry.nshape`);
    - memCheck skips the reflection walk while the whole process heap
      (live + garbage, runtime/metrics) is under this runtime's limit
      (usage clamped to the heap size): the walk cannot find more;
    - JSON.parse builds each object at `}` in one go (presized slots,
      `addSlot` for new non-index keys), arrays with an exact-size copy,
      tracks ASCII while scanning strings, has an integer fast path;
      JSON.stringify quotes keys without allocating, skips toJSON lookups
      while no prototype defines one (`protosWithoutToJSON`), reads
      plain-object slots and dense elements directly and formats integers
      with strconv.AppendInt (1.8 MB YouTube-like payload, a lab host: parse
      13.5 -> 11.9 ms, 170k -> 104k allocs; stringify 26.2 -> 11.6 ms,
      205k -> 25k allocs).
  - js-exec perf round (2026-12-23):
    - polymorphic get ICs: `propIC.poly` holds 4 more receivers (shape +
      validated prototype chain, own or inherited data, getters, cached
      absence), filled round-robin when the monomorphic entry misses on
      another shape or on the same shape with another prototype (host
      wrappers of different interfaces); typed-array `length` and plain
      keys on typed arrays / mapped arguments objects use the ICs too;
    - for-of and array destructuring over plain arrays (unmodified
      %ArrayIteratorPrototype%.next) use a virtual iterator
      (`opGetIteratorV`, `virtIterTag`): no iterator object;
    - shapes share their property list along transition chains (the first
      child extends the parent's backing array; `shapeLineage` holds one
      lazily built index for the whole chain); single transitions need no
      map. On the amazon.fr home page this cut shape memory from 32 MB to
      8 MB;
    - Object.keys/values/entries, object spread and Object.assign-like
      copies take a shape-order fast path; `arguments` is one allocation;
    - generators stepped by for-of/spread/destructuring/Array.from skip
      the `{value, done}` result object (`generatorStep`); iterator
      results are preshaped;
    - promises: the object, its state and a native capability are one
      allocation; reaction jobs are queue entries, not closures; `then`
      skips SpeciesConstructor while %Promise.prototype%.constructor and
      %Promise%[@@species] are intact (`promiseSpeciesIntact`);
    - array builtins (map/filter/slice/concat/...) store results densely
      (`createDataIdx`); callbacks skip HasProperty for dense elements;
      re-entrant calls copy few arguments inline and pooled frames are
      cleared field by field.
  - stack-VM fast paths (2026-12-23; a study of register bytecode
    advised against the migration and for these first):
    - `f`, `insns` and `stack` only change in `run1`'s outer loop (calls
      and returns `continue outer`), which takes the loop-head spills
      from 9 stores per dispatch to 2; in-capacity stores replace
      `append` in the fast cases;
    - fast cases for `PutGlobal`, `Mod` (non-negative integers),
      `??`/`?.` jumps, `ToString` of a string, `NewObject`/`NewArray`/
      `Closure` (they still poll the interrupt) and `Return` from an
      entry frame (callbacks called by builtins and the host);
    - fast natives (`funcData.fast`, vm_fastcall.go): opCall runs
      `Function.prototype.call`/`apply` of a plain closure as an inline
      call (no nested `run1`; apply spreads a dense array or an
      arguments object, mapped ones too, of up to 256 elements), and
      `charCodeAt`, `Math.imul`, `Math.floor`, `Map.prototype.get`/`has`
      and one-argument `Array.prototype.push` without the native glue;
      each case falls back to the generic call for anything it cannot
      complete without user code, allocation or a throw;
    - array literals without holes or spreads of up to 16 elements are
      one `opArrayLit` (elements first, then one allocation; up to 4
      elements share the object's allocation);
    - typed-array element reads and writes of fixed-length arrays are
      inline in `run1` (little-endian loads without the `ByteOrder`
      interface);
    - a mapped arguments object with no parameter mapped is created as
      an unmapped one (no exotic).
    Interleaved rounds against the previous build (a quiet lab host,
    min of 6): corpus geomean -11% (navier -32%, pow -24%, sha256 -18%,
    json -12%, richards -12%, deltablue -10%; typical, vdom, strings,
    regexp, raytrace -1 to -3%), fib -5%, global-variable loops -22%, a
    call/apply/callback/Map kernel -31%, an obfuscated-code kernel
    (Turnstile shapes) -10%. On a real page (zalando load) the call and
    apply glue is gone from the profile, but page JS time moved by less
    than the run-to-run noise.
- Remaining big-ticket items:
  - GC is 25–30% of run time on allocation-heavy code: a 24-byte `Value`
    (or NaN-boxing) would cut scan work but touches every `.kind` use;
  - script load (js-parse): see "Script load cost" below for what is
    done (lazy compilation, code cache, off-thread compile) and what is
    left;
  - register-based bytecode to cut the remaining stack traffic: a
    study (translation prototype, test262-clean) measured -19% on loop
    kernels but only -2% on the corpus and +8 to +17% on allocation-heavy
    scripts, so it is parked behind inline-cache coverage (keyed IC,
    megamorphic cache, polymorphic store transitions) and allocation
    work; out-of-line opcodes cost ~3 ns each, so moving more opcodes
    into `runSlow` is not free;
  - faster `Map`/`Set` string hashing and `"str" + number`; setter calls
    through the inline cache.
  - getters and setters written in JS re-enter the VM (`callClosure` +
    nested `run1`, about 150 ns each): calling them inline like
    `opCall` does for plain closures would help accessor-heavy code;
  - `super.x` (opGetSuper) and setters have no inline cache;
  - re-entrant calls from builtins (forEach/map/sort callbacks, promise
    reactions) pay enterCall + setupFrame + a nested dispatch loop each;
    a per-builtin "call plain closure N times" fast path would cut that;
  - closure-compilation / threaded code has not been prototyped: the
    remaining gap to V8 jitless is 1.3x-4.8x (typical site code and vdom
    are the worst), mostly dispatch and 32-byte `Value` traffic;
  - GOGC: alloc-heavy benchmarks gain 5–10% with GOGC=400 (memory-gc's
    call, it trades peak memory);
  - amazon.fr: the JS VM itself (package js, flat) is about 3–7% of
    the CPU of the amazon-search scenario; layout, paint, style and GC
    dominate (see the perfbench scoreboard).

## Hardening: limits, and what is left (see `review_test.go`)
A hostile script must not crash or hang the process. The limits that
enforce this:
- **Go recursion.** A Go stack overflow is fatal, so every recursion that
  script controls is counted.
  - The parser counts nesting (`syntax.MaxDepth`, 1000), including nested
    function and class declarations, `new new …` and `a ** b ** …`.
  - The analyzer and compiler refuse trees deeper than `maxCompileDepth`
    (1200; the analyzer allows 4x). Binary/logical operator chains
    (`a + b + …`, `a || b || …`, also in conditions) and `else if` chains
    are compiled iteratively, so 10^6 terms work. Member, call, optional,
    tagged-template and comma-in-call chains still count as nesting:
    `a.b.c…` with more than about 1200 links is "code too deeply nested".
  - Natives that walk nested values (JSON, `flat`, nested `join`, proxy
    chains) charge each level to the call depth (`enterNative`), so nesting
    walks inside callbacks cannot multiply their limits.
    `SetMaxCallDepth` is clamped to `MaxCallDepthLimit`.
  - `TestReviewRecursion` runs all of this with a 64 MB Go stack.
- **Memory.** Accounting is per Runtime (see above). A single native call
  can overshoot by the size of its own result before the next check.
- **Regular expressions** are limited to 2^18 code units of source, 65535
  capturing groups and 1024 groups sharing one name.
- **BigInt** values are limited to 2^20 bits.
- Still slow but interruptible: thousands of labels on one statement.

Cross-package (webapi): `console.*` goes through `js.Inspect`, which is now
bounded per value, but the console keeps no limit on the number or size of
messages: `for (;;) console.log("x".repeat(1e5))` is only stopped by the
time limit, and a top-level string argument is passed through whole.

## Site-compat findings

1. Fixed: `await` in async arrow functions inside class field initializers.
2. Fixed: `Intl` exists (see Missing features for its gaps).
3. Fixed (dogfood, 2026-12-23):
   - `[[IsHTMLDDA]]` (`(*Object).MarkHTMLDDA`, used by webapi for
     `document.all`): `typeOf`, `toBoolean` and `looseEquals` honour the
     `ofHTMLDDA` flag; every VM path (typeof, conditional jumps, `!`,
     `==`) goes through them, so there is no separate fast path to keep
     in sync. `??` and `?.` treat it as an object, as specified.
     `$262.IsHTMLDDA` in cmd/test262.
   - Legacy RegExp statics (`RegExp.$1`-`$9`, `input`/`$_`, `lastMatch`,
     `lastParen`, `leftContext`, `rightContext`; builtins_regexp_legacy.go)
     per the legacy RegExp features proposal: every successful built-in
     match keeps a reference to the input and the match record (no copy);
     a match by a subclass instance invalidates them (getters throw, as
     specified; V8 does not throw), and `compile` rejects subclass
     instances. Unlike V8 the aliases have no no-op setters (spec).
   - Annex B.3.3 block functions: the var-scope store counted
     environments from the var scope instead of the block (internal
     error "index out of range" in opPutEnv with a direct eval or a
     `with` in the function); it now never goes through a `with` object;
     a parameter, an enclosing block's function or a destructured catch
     parameter of the same name skips the hoisting; eval code skips it
     (instead of throwing) when a lexical binding is in the way
     (B.3.3.3, `opDeclareEvalFuncB`/`opPutEvalAnnexB`), and `eval("var
     g")` over a block function `g` throws. test262 annexB: 87.4% ->
     99.2% (local copy). Remaining: `{ function arguments(){} }` is
     hoisted over the arguments object (V8 does the same; the spec skips
     it).
   - `import()` in eval / `new Function` code resolves against the
     creating script or module (`codeUnit.referrer`).
   - `HostArrayHooks` lets an exotic host object count as an array for
     IsArray (webapi's cross-window membrane), and `SetHostHooks` gives a
     function host hooks (the membrane forwards `otherWindow.Array.of`).

## For webapi

- **Request (docs/security-status.md top 9): an interrupt accessor for host work.**
  Long native work (style, layout, Range, canvas) polls whether the
  script that called it was interrupted, so Stop / the time limit / close
  take effect inside it. Please add a cheap, side-effect-free
  `func (rt *Runtime) Interrupted() bool` (true while a pending
  Interrupt/time-limit/memory termination will be raised; ideally also
  `rt.InterruptError() error` returning that `*InterruptedError`). Until
  then `webapi/hostinterrupt.go` polls by calling a no-op native through
  `rt.Call` (enterCall checks the flag), throttled to once per ms and only
  inside a binding, i.e. never as an outermost entry.

- **Host classes across windows.** `rt.NewConstructor(name, length, fn)`
  makes a native constructor: `fn(rt, this, args, newTarget)` gets
  `newTarget == nil` for a plain call and the `new.target` object for
  `new`, `Reflect.construct` and `super(...)` from a subclass, whatever
  realm the caller is in. Use `rt.PrototypeFromNewTarget(newTarget,
  defaultProto)` to pick the prototype (it follows `newTarget.prototype`,
  so subclasses and other windows' constructors work), set the
  `prototype` property yourself, and return the new object.
  `rt.ConstructWithNewTarget(fn, newTarget, args...)` constructs from Go;
  `(*Object).IsConstructor()` tests constructability. For cross-window
  access (`new otherWindow.Foo()`), expose the *other* runtime's
  constructor object through the membrane as a constructor: wrap it with
  `NewConstructor` and forward to `ConstructWithNewTarget` in the owning
  runtime.
- **Binary data without copies** (binary.go):
  - `rt.NewArrayBuffer(data []byte) *Object` takes ownership of `data`
    (no copy; charged to the Runtime's memory limit);
    `rt.NewTypedArray(kind, buf)`, `rt.NewUint8Array(buf)`,
    `rt.NewUint8ClampedArray(buf)` view it.
  - `(o *Object) ArrayBufferBytes() ([]byte, bool)` and
    `TypedArrayBytes() ([]byte, TypedArrayKind, bool)` return the live
    backing bytes (aliasing: writes from either side are visible to the
    other; do not keep the slice across script execution if the buffer can
    be detached or resized). `BufferSourceBytes(v)` accepts any
    BufferSource (ArrayBuffer, typed array, DataView).
    `rt.DetachArrayBuffer(o)` detaches (transfer semantics).
  - A 4 MB round trip (Go -> ArrayBuffer -> Uint8ClampedArray -> Go) costs
    about 0.4 ms.
  - Switch over: canvas `ImageData` should build its `data` with
    `NewUint8ClampedArray(NewArrayBuffer(pixels))` and read pixels back
    with `TypedArrayBytes` (no per-element Set/Get); `TextEncoder.encode`
    should return `NewUint8Array(NewArrayBuffer(utf8))`;
    `TextDecoder.decode`, `Blob` parts, `fetch` bodies and `WebSocket.send`
    should read input with `BufferSourceBytes`; `Response.arrayBuffer()`
    and `Blob.arrayBuffer()` should hand their byte slice to
    `NewArrayBuffer` (copy first if the slice is shared).
- **Weak references.** FinalizationRegistry callbacks are queued from a Go
  cleanup goroutine. `rt.SetWeakNotify(f)` registers a callback (called
  from any goroutine) when a callback becomes pending, so the event loop
  can schedule `RunJobs` on the runtime's goroutine; `PendingJobs`
  includes them.
- **Memory.** `SetMemoryLimit` is now per Runtime; a window's runtime can
  be given its own budget. `js.SetProcessMemoryLimit` sets the process
  ceiling.
- **Muted rejections (re-audit N8).** `rt.RunScriptTagged(name, src, tag)`
  (or `Compile` + `Script.SetTag(tag)`) attaches an opaque tag to a classic
  script's code; code it creates with `eval`/`Function` inherits the tag of
  the code that called them. `rt.SetUnhandledRejectionTagHandler(func(p
  *Object, reason Value, tag any))` replaces the untagged handler and gets
  the tag of the script whose code was running when the promise was
  rejected: the function that called `reject()`/`Promise.reject`, the
  async function whose body threw, or the reaction handler that threw. A
  rejection passed through `.then()` without a rejection handler keeps the
  source rejection's tag, so a muted script's reason cannot be laundered
  through a chain. Host rejections with no script on the stack get nil.
  Nothing is tracked unless a tag handler is registered. webapi can tag
  muted cross-origin scripts (e.g. `tag = mutedScript{url}`) and drop the
  stack-based guess in `Window.mutedRejection`.
- **Locale / time zone.** `rt.SetDefaultLocale(navigator.language)` and
  `rt.SetTimeZone(loc)` set the defaults Intl and `toLocale*String` use.

## Oracle findings

Found by the differential harness against headless Chromium
(`go run ./cmd/oracle -filter <case>`, cases in `testdata/oracle/`, marked
`known_failure`; remove the marker when fixed — the run reports XPASS).

- (fixed) **js/scope-hoisting** — function-level `let` TDZ
  (`(function(){ var x = m; let m = 1 })()` must throw ReferenceError)
  was missing in the first oracle run and now matches Chromium; the case
  guards it.

## Requests from webapi (oracle findings)

- (done 2026-12-24, atomics.go) **Atomics** and SharedArrayBuffer sharing
  between Runtimes: `rt.NewSharedArrayBuffer(*sharedmem.Buffer)`,
  `(*Object).SharedBuffer()`, `rt.Agent()`, `rt.SetCanBlock(false)` on
  windows, `rt.SetTaskPoster(...)` for Atomics.waitAsync,
  `rt.CancelAsyncWaits()` on worker termination. webapi wiring (structured
  clone of SABs, posters, Wasm `Config.Agent`) is coi's integration.

- (done 2026-12-23, `js/brand.go`: `(*Object).Brand()` returns BrandProxy;
  also `EnumerableOwnKeys`, `OwnDataValue`, `DefineDataPropertyKey`,
  `NewObjectSized`, `Value.StringBytes` for fast structured clone)
  **`(*Object).IsProxy() bool`** — structuredClone must throw
  DataCloneError for Proxy objects without running their traps
  (`js/structured-clone-proxy`, known_failure: expected `DataCloneError`
  and no trap calls; actual: the proxy is cloned through its
  `get`/`ownKeys` traps). webapi/clone.go would check it before the
  JS-side `info` helper.
- **[[DefineOwnProperty]] hook for host exotic objects** —
  `Object.defineProperty(el.dataset, "x", {get(){}})` must throw a
  TypeError (WebIDL legacy platform objects with a named setter reject
  accessor descriptors); `hostExotic.defineOwn` (js/api.go) falls through
  to `ordinaryDefineOwn` for accessors (`dom/dataset-define-accessor`,
  known_failure). An optional interface such as
  `HostDefineHooks{DefineOwn(rt, key, desc) (handled, ok bool, err error)}`
  checked by `defineOwn` would let webapi's ListHooks return false.

- **`rt.PromiseThen(p *Object, onFul, onRej func(Value) (Value, error)) *Object`**
  (or a result-less `rt.PromiseReact`). The Streams API (webapi/streams*.go)
  must run PerformPromiseThen on native promises without observable
  lookups. Today it captures the original `%Promise.prototype.then%` at
  install time and calls it with `rt.Call`, which still does a
  SpeciesConstructor lookup (`p.constructor`, `@@species`) and allocates
  two function objects plus a derived promise for every reaction. An
  export of the internal performThen (with Go callbacks, optional result
  capability) would remove both, and match the spec exactly.

## Race/flake findings (lab)

Status: both items below are fixed. The walker stops at `*memWatch` and
`*time.Timer` (memacct.go `typMemWatch`/`typTimer`, next to the
`typRuntime` check) and skips the Runtime fields written by other
goroutines (`runtimeSkipField`: `interruptReason`, set by Interrupt and
the time-limit timer, raced the same way once memWatch was fixed). TestStepLimit runs a 1/20 slice of the default budget
and extrapolates (bound scaled by `raceSlowdown`,
js/regexp/racebuild_{on,off}_test.go); the step check itself is already a
counter compare polled every 4096 steps, so the ~3 s per exec at the
default limit is the budget (200M steps), not check overhead. Open: a
lower default `DefaultStepLimit` (or relying on the Runtime interrupt
hook) would shorten worst-case event-loop stalls.
Also fixed (test-only, found in the same campaign):
TestReviewParallelRuntimesAndInterrupt's interrupter goroutine could call
Interrupt after `close(stop)` and after ClearInterrupt ("runtime unusable
after interrupt: stop N"); it is now joined first, and the after-check
accepts a loop.js interrupted before it assigned `n` (seen once under
-race: "ReferenceError: n is not defined"). TestReviewRecursion's
hang guard and the time limits of TestReviewHostCallDepth and
TestMemChurnNotTerminated scale with `reviewRace` (compile-heavy cases timed out under -race on loaded hosts).

Found with `CGO_ENABLED=1 go test -race ./...` and the engine stress tests
(`BROWSER_STRESS=1 go test -race -run Stress ./engine`) on lab machines.

* **DATA RACE: memory walker vs. the memory watcher's timer** (36 reports in
  one `go test -race ./js`, also hit by every engine page under
  `-race`; it fails TestMemoryBlowup, TestMemHostileDoesNotKillNeighbour,
  TestMemChurnNotTerminated, TestMemLongRunningBenign,
  TestMemUnchargedGrowthCaught, TestReviewMemoryBounds as "race detected").
  ```
  Read by the script goroutine:
    reflect.Value.IsNil()
    js.(*memWalker).rv()        js/memacct.go:504   (also :508 v.Pointer())
    js.(*memWalker).rv()        js/memacct.go:572   (struct field loop)
    js.(*memWalker).run()       js/memacct.go:772
    js.(*Runtime).measure()     js/memacct.go:226
    js.(*Runtime).memCheck()    js/memacct.go:182
    js.(*Runtime).memCheckRequested() js/memacct.go:241
    js.(*Runtime).checkInterrupt()    js/runtime.go:207
  Previous write by the timer goroutine:
    js.(*Runtime).startMemWatch.func1()  js/runtime.go:339  (w.t = time.AfterFunc(memWatchInterval, tick))
  ```
  Root cause: the reflective walk starts at the Runtime, follows
  `rt.memWatch` (*memWatch) and reads its `t *time.Timer` field without
  `memWatch.mu`, while the watcher tick (timer goroutine) reassigns
  `w.t` under `w.mu`. It also descends into the `*time.Timer` itself,
  whose state the runtime mutates. Not JS-reachable memory at all.
  Suggested fix: in `memWalker.rv`'s `reflect.Ptr` switch, stop at
  `*memWatch` (and `*time.Timer`), like the existing `typRuntime` check
  (e.g. `typMemWatch = reflect.TypeOf((*memWatch)(nil))` → `return`), or
  keep the watcher outside the Runtime struct. Reproducer:
  `js/memwatch_race_test.go` (`//go:build race`;
  `CGO_ENABLED=1 go test -race -run TestRaceMemWalkerVsMemWatchTimer ./js`).
* **js/regexp TestStepLimit fails under -race**: the default step limit on
  `^(\w+\s?)*$` takes ~2.9 s in a normal build and 26 s under `-race`
  (bound: 20 s). Scale the bound under the race build tag (see
  `js/review_race_test.go` for the pattern). Separately worth a look: ~3 s
  of loop time per `exec` before the default limit fires is long for the
  event loop.

## Request from webapi: external memory charge (2026-12-22)
Network response bodies, undelivered WebSocket messages and Blob data
live in Go memory referenced from host objects, which the per-Runtime
accounting does not see (80 unread fetches held 5.1 GB while the
runtime counted 1 MiB). webapi now caps them with its own per-page
budget (webapi/netbudget.go). A way to charge them to the Runtime would
let one limit cover both, for example
`rt.AdjustExternalMemory(delta int64) error` (goroutine-safe, counted in
`MemoryUsage` and the limit; an error when the limit would be exceeded)
or a host hook the measurement walk calls for host objects
(`HostSizer interface{ HostSize() int64 }`).

## Independent review (Neon) findings (2026-12-23)
Review of the VM performance work. All findings reproduced; regression
tests in `js/neon_review_test.go` (`TestNeon<ID>...`) fail before and pass
after the fixes.
* **H1 fixed** (`TestNeonH1TransICArrayLength`): an add-property transition
  cache warmed on `{}` replayed `o.length = v` on an Array with the same
  (empty) shape and prototype, adding a shadow "length" slot. Arrays now
  start from their own root shape (`rt.arrayShape`), so no shape-keyed
  inline cache filled on an ordinary object can match an Array.
* **H2 fixed** (`TestNeonH2GetICArrayLength`): prototype/deep read caches
  served an inherited "length" for an Array. Same fix as H1 (no hot-path
  check added).
* **H3 fixed** (`TestNeonH3ClassStackEffect`): `stackEffect(opClass)` had the
  heritage flag inverted, so `f(class{}, ...)` with ~4k arguments indexed
  past `vm.stack` (internal error).
* **M1 fixed** (`TestNeonM1CreateListFromArrayLike`): the dense-array path
  of CreateListFromArrayLike re-reads `o.elems` after a hole getter ran,
  enforces the 2^24 argument cap, charges the copy (32 B/value, also on the
  generic path) and polls interrupts around getter calls.
* **M2 fixed** (`TestNeonM2IteratorCloseArrayIter`): `iteratorClose` skipped
  user `return` methods on array iterators. The shortcut now requires no
  own properties and no "return" on the three prototypes (cached by
  shape/version, `arrayIterNoReturn`).
* **M3 fixed** (`TestNeonM3PristineRegexpExec`): `pristineRegexp` also checks
  the `RegExp.prototype.exec` slot value (assignment keeps the shape).
* **M4 fixed** (`TestNeonM4TypedArrayPutConvertFirst`): numeric-key typed
  array writes convert the value before the bounds check.
* **L1 fixed** (`TestNeonL1SpreadGrowthCharged`): array spread charges 32
  B/element and charges growth caused by a hole getter.
* **L2 fixed** (`TestNeonL2ForInEnumerability`): for-in after a mid-loop
  mutation visits a key only if the first object having it has it
  enumerable (spec / SpiderMonkey for deletion; V8 uses HasProperty and
  would still visit both keys in the probe). Proxies keep HasProperty.

* **Host hook added (dogfix-challenges, 2026-12-23):**
  `rt.SetCompileStringsCheck(func() error)` (hostcompile.go) is
  HostEnsureCanCompileStrings: called before eval (direct and indirect,
  `compileEval`) and the Function-family constructors
  (`createDynamicFunction`) compile source text; a non-nil error is thrown.
  webapi uses it to refuse code generation in a realm whose document has
  scripting disabled (sandboxed frame without allow-scripts); a CSP
  `unsafe-eval` check would hook in the same place. Keep the two call
  sites if eval/Function compilation moves.

## Perf round: who edits what (js-exec, js-parse, js-regexp-strings)
- js-regexp-strings owns js/regexp/, js/internal/wtf8, jsstring.go,
  builtins_string.go, builtins_regexp.go, builtins_regexp_legacy.go,
  numconv.go and builtins_json.go. Other agents: please note needs here
  instead of editing those files; I will do the same for vm*.go,
  compiler*.go, object.go, value.go, runtime.go and syntax/.
- Shared touch points (ask here first): string concatenation in vm_ops.go
  (`+`/`+=` call `concatStrings`), property-key interning (object.go /
  value.go), and the String.prototype method fast paths in the VM.
- js-parse owns js/syntax/, compiler.go, compiler_expr.go, compiler_func.go,
  scope.go, module.go, hostcompile.go, eval.go (compile side) and new
  files for lazy compilation / code cache (codecache*.go, lazy*.go).
  Lazy compilation needs a small hook in the call path (vm.go / function.go:
  compile a function's body on first call, before frame setup) and in
  closure creation; js-parse will keep that edit to a single call site
  (`ensureCompiled`) and note it here before touching vm.go/function.go.
- js-exec owns vm.go, vm_ops.go, bytecode.go (opcode set), object.go
  (shapes, slots), function.go (closures, calls), value.go, generator.go,
  promise.go, builtins_array.go/builtins_object.go/builtins_core.go fast
  paths, memacct.go. Already done in js-parse's files (two one-line
  edits, please keep): `forOfStmt` (non-await) and `arrayPattern` emit
  `opGetIteratorV` instead of `opGetIterator`, and `stackEffect` lists it
  (virtual array iterators, see `virtIterTag` in vm_ops.go). The lazy
  compilation hook in `setupFrame`/`callClosure` (vm.go) is fine with me.

## Script load cost (js-parse, perf round, 2026-12-23)
- Lazy compilation (lazy.go). The whole script is parsed and analyzed at
  load (early errors stay exact), but nested functions get a stub
  FuncCode (`code.lazy`) holding the function's LazySpec (source span,
  kind, parse context), the analyzer scopes around it (retained, pruned
  of AST pointers and frozen: never written again) and a skip map.
  On the first call `rt.compileLazy` re-parses just that function
  (`syntax.ReparseFunction`), re-analyzes it inside the retained scopes
  and compiles it into the stub in place. Hooks: `setupFrame` (vm.go),
  `callClosure` and `newGenFrame` (generator.go) call
  `ensureCompiled`; FuncCode has the `lazy` field (bytecode.go);
  Runtime has `codeCachePart` (runtime.go).
  - Skip data (like V8's preparse data): each function records its free
    names, whether it uses this/new.target/super/eval/with and its
    children, so a re-parse skips the text of nested functions that stay
    lazy (`Parser.skip`, `skippedFunction` replays their effects): every
    byte is re-parsed at most once.
  - IIFEs (`(function(){...})()`, `!function(){}()`, `.call/.apply`),
    module/class-field code and functions under 24 bytes compile eagerly.
  - Regexp literals are validated by the analyzer (early errors), the
    compiled program is reused by codegen (`analysis.regexps`).
  - Verification: `lazyVerify` (on in `go test ./js` unless
    JS_LAZY_VERIFY=0; `cmd/test262 -lazy verify`) also compiles every lazy
    function eagerly and requires identical bytecode/constants/flags and
    unchanged retained scopes. JS_LAZY=0 runs the tests eagerly;
    `-ldflags=-X=browser/js.lazyLinkMode=off` builds an eager browser for
    whole-browser comparisons. test262 99.40% in on and verify modes
    (247 failures, none new).
- Lexer: ASCII identifier fast path and keyword lookup by length/first
  letter (no map lookup for most identifiers); parser hands out
  Identifier/MemberExpr nodes from slabs; analyzer recursion without
  defers, scope name maps allocated on first declaration.
- Code cache (codecache.go), in memory, process-wide, LRU (128 MiB
  default, `SetCodeCacheLimit`, `ClearCodeCache`). Off unless the
  embedder calls `rt.SetCodeCachePartition(key)` (top-level site +
  private marker: requested in webapi/engine TODO). A hit gives the
  runtime its own FuncCode headers over the cached bodies (fresh inline
  caches, template objects, regexp sites, strings; bytecode, tables and
  the lazy stubs' frozen scopes are shared, see "Memory of compiled
  code" below): 0.3-0.7 ms instead of 30-60 ms for a 600-900 KB amazon
  bundle. Keyed by partition + text hash, verified by comparing the whole
  text. Lazy stubs of cached code are shared: the first runtime that
  compiles one publishes its body (`lazyFunc.compiled`), later runtimes
  run that body with their own header.
- Off-thread compilation (precompile.go): `PrecompileScript` on any
  goroutine, `rt.RunPrecompiled(p)` runs the compiled body with headers
  of its own (memory charged, interrupts wired to the runtime).
  Integration requested in engine/TODO.md.
- Numbers (lab host, GOMAXPROCS=4 pinned, medians of 5; 113 real bundles,
  25 MB; amazon = 14 scripts, 3.1 MB, from the amazon.fr recordings):
  - all bundles: compile 2004-2256 -> 1327-1338 ms (-33..-41%), compile
    then run top level 2402-2686 -> 1777-1832 ms (-24..-34%), compile
    allocations 1042 -> 789 MB;
  - amazon: compile 272-295 -> 170-172 ms, compile+run 315-347 ->
    225-232 ms; Chromium/V8 on the same host 87.5 ms (2.6x, was 3.7x);
    with a code-cache hit (second page of the site) compile is ~2 ms.
    Caveat: most amazon scripts stop early in this harness (no AUI
    framework), so few of their functions run; in amz_53563595 (runs
    fully) 86% of the bytes are compiled again at first call and lazy is
    only break-even (eval 78 -> 74 ms).
  - whole browser, perfbench amazon-search on a lab host (instrumented
    run, CPU profile phases): script_compile is ~250-300 ms of ~105 s
    main-thread CPU (paint 73 s, gc 22 s, layout 11 s), eager 254 ms vs
    lazy 296 ms (home 86/98, results 166/190; within sampling noise, but
    lazy does not save CPU there: real pages call most of their
    functions). Script compile is not where amazon's time goes.
- Left (biggest first):
  - done (js perf round 2, 2026-12-23): webapi `Options.CodeCachePartition`
    (helper scripts use a fixed internal partition), engine passes the
    top-level site (`docState.codeCachePartition`; "" in private
    browsing and under opaque top-level origins) and compiles external
    classic scripts on the fetch goroutine (`precompileAfter`, at most
    GOMAXPROCS (2..16) at once), run in document order by
    `Window.ExecutePrecompiled`. Module scripts (RunModule) and workers
    do not use the cache yet;
  - persistent code cache in the profile's disk cache: serialize
    FuncCode trees (bytecode, constants, descriptors; lazy stubs need
    their retained scopes serialized or re-derived by re-analyzing the
    script) with a bounds-checked, fuzzed decoder, keyed by (URL, content
    hash, engine version), partitioned and memory-only in private mode;
  - lazy compilation costs a second parse + analysis of every function
    that runs: on pages that call most of their code it is break-even
    in CPU (it still helps time to first execution and memory). Options:
    a preparser for lazy functions (scope tracking only, no AST, ~2x
    cheaper than the full parse + analysis at load); keeping the analysis
    of lazy functions (codegen only at first call, costs memory); or
    eager-compile heuristics for code that runs at startup (e.g. module
    factories passed to a loader);
  - analyzer: fewer maps (small linear scope tables), `funcScope` and
    `scope` allocation; regexp validation without building the program
    (needs a validate-only entry in js/regexp).

## Memory (memory-gc, Dec 2026)

- Live heap on real pages (lab, after load): youtube.com JS 292 MB of
  437 MB: Shape.withProp 42 MB + Shape.buildIndex 40 MB (shapes and their
  lineage index maps), newCompiler 36 MB + compiler.finish 30 MB (bytecode
  and compiler-owned tables still reachable after compilation),
  compiler.name 14 MB + recordCallName 8.5 MB (call-site names), allocICs
  10 MB, makeClosure 27 MB. Lazy compilation (js-parse) should remove most
  of the compiler share for never-called functions; worth checking what
  newCompiler allocates that stays live after finish().
- Per window ~5.7 MB of shapes for the bindings (see webapi/TODO.md): a
  prototype built by N successive defines creates N shapes plus an index
  map; objects defined with many properties at once (host prototypes)
  could start in dictionary mode or be built from a pre-sized shape.

## Request from webapi (dom-bindings, perf round, 2026-12-23): polymorphic property ICs

DOM-heavy code reads the same property at one site on wrappers of many
interfaces (`node.firstChild`, `el.nodeType`, `el.parentNode` while
walking a tree of div/span/a/Text nodes; framework reconcilers do this
everywhere). Wrappers are host objects with the empty shape, so they only
differ by prototype (HTMLDivElement.prototype vs HTMLSpanElement.prototype
...), and the accessor lives 3-4 levels up (Node.prototype). The propIC is
monomorphic, so such a site misses every time: `getPropSlow` ->
`fillDeepIC` (refill) -> `o.get` -> `Shape.lookup` map probes per level.
Profile of webapi `BenchmarkDOM/traverseSiblings` (firstChild/nextSibling/
parentNode/nodeType walk over a mixed tree): getPropSlow 84% of CPU,
fillDeepIC 29%, Shape.lookup 49% (runtime.mapaccess2 37%); the binding
calls themselves are ~18%. a lab host: 1.0 us per visited node vs 55 ns in
Chromium. Asks, either would do:
- a small polymorphic IC (2-4 entries of shape+proto chain) for get (and
  for the call target of `obj.method()`), or
- a per-(prototype, key) holder cache validated by a global "prototype
  chain changed" epoch (V8 validity cells): a miss on the receiver's own
  shape then costs one map probe, not one per level.
Also: exotic host objects (document, window, NodeList, HTMLCollection,
CSSStyleDeclaration, DOMStringMap) never use the IC (`o.ex != nil`): every
`document.getElementById` runs the hook (defer/recover, enterCall) and then
an uncached proto walk. webapi could declare per object whether its named
properties override built-ins (only Document, HTMLFormElement,
DOMStringMap and CSSStyleDeclaration-like objects do); for the others, a
key found on the prototype chain could use the normal deep IC, with only
index keys going to the hook.

js-exec answer (2026-12-23): the first ask is done. `propIC.poly` caches 4
more receivers, keyed by shape plus the validated prototype chain, so
wrappers that share the empty shape and differ only by prototype each get
their own entry (getters included). A micro walk over
same-shape objects with 4 prototypes and an inherited getter runs 1.8x
faster; the remaining cost there is the getter call itself. Exotic host
objects (`o.ex != nil`) still skip the ICs: that needs the per-object
"named properties do not shadow" declaration from webapi first.

## Regexp and string performance (js-regexp-strings, 2026-12-23)
What is in place:
- Strings: a flat string made by `+` can sit at the start of an append
  buffer (`jsString.buf`, jsstring.go); `s += t` appends in place while `s`
  still ends the buffer's claimed bytes (claimed by CAS), so a `+=` loop
  costs one 80-byte header per step plus amortized copying instead of a
  rope node and a merged tail. Unbuffered left operands up to 4 KiB are
  copied into a new buffer; larger ones still make rope nodes (whose short
  tail is then buffered). Only used when one side is ASCII (no surrogate
  halves join at the seam). The UTF-16 view `u` is now a pointer (length
  `n`), and ASCII substrings share their parent's view, so a lexer that
  slices off a token and runs a regexp on the rest no longer converts the
  remaining text per token (JetStream OfflineAssembler: 12x faster).
  Sharing is limited (security review P2, 2026-12-23: short slices of
  huge strings pinned unaccounted arrays): a substring shares its
  parent's arrays only if it is at least 64 bytes/units and at least 1/8
  of the arrays (`subShareRatio`), else it is copied; a shared one records
  the whole arrays (`jsString.bk`), and memacct.go `walkString` charges
  them whole, once per Runtime (large regions are merged across sharers),
  as it does append buffers. Unit arrays with more than 1/8 spare
  capacity are recorded the same way. Tests: TestAuditSubstringAccounting
  and TestSharedStringBackingAccounting (memcal_test.go).
- RegExp builtins: compiled regexps are cached per Runtime by (source,
  flags) for `RegExp(...)` (patterns up to 256 units, dropped after 32K
  units of source); literal sites keep their source string; instances and
  match arrays are built with precomputed shapes (one allocation each,
  groups objects use a shape cached on the compiled regexp); `regexpMatch`
  reuses one Match record (the legacy statics copy it); `flags` reads are
  skipped when the instance and RegExp.prototype's flag getters are
  pristine (`pristineFlags`); `split` with a pristine regexp searches with
  the regexp itself instead of building a sticky splitter and trying every
  position; `replace` with a string replacement streams the result, and
  with a function keeps only match indices until the calls.
Next (by profile):
- the interpreter dominates most string benchmarks now (SunSpider base64,
  tagcloud, json): js-exec territory;
- `"str" + number` (still in vm_ops.go); number→string in `numconv.go`
  (`toFixed`, `toPrecision`/`toExponential`, `toString(radix)`,
  `numberToString`) done (2026-12-25): stack-buffered `strconv.AppendFloat`
  with exact halfway-tie adjustment replaces `big.Float` paths
  (`TestFormatFixedMatchesExact`, `TestExactDigitsMatchesBig`, `TestNumConvAllocs`);
- regexp VM: compact instructions, lazy slot reset, byte-subject matching
  (see js/regexp/TODO.md);
- done (2026-12-25): `JSON.parse` caches plain non-index shapes per parse
  (`jsonParser.lastShape`/`shapes`, `TestJSONParseShapeCacheCorrectness`).

## js/regexp class-string budget (wpt-url, 2026-12-23, URL review H2)

js-regexp-strings had finished; wpt-url made a minimal edit to
js/regexp/parser.go for the URL security review: `parser.strWork` and
`chargeStrs` count the strings that properties of strings (`\p{RGI_Emoji}`),
`\q{...}` and v-mode set operations materialize, copy or turn into class
nodes, and a pattern fails with "Regular expression too large" past
`maxClassStrings` (2^17 units, about 16 `\p{RGI_Emoji}`). Repeating
`\p{RGI_Emoji}` used to cost about 4 MiB per occurrence (mostly the
compiled program: each string becomes instructions of ~180 bytes) before
the 2M-instruction program check stopped it; URLPattern compiles every
component with the v flag. Test: js/regexp TestClassStringBudget.
Open for js/regexp: the generic program limit still allows ~360 MB of
instructions per compiled regexp outside JS heap accounting; a compact
instruction encoding or a lower limit would shrink that.

## Code cache review fixes (2026-12-23)

- Shared lazy stubs (code cache masters and PrecompiledScripts, whose
  clones share the lazyFunc and its retained scopes) are compiled under a
  per-script mutex (`lazyShare.mu`): re-analysis wrote retained bindings
  concurrently from several runtimes (data race). Tests:
  TestCodeCacheSharedScopeRace, TestPrecompiledSharedScopeRace (-race).
- Cache cost is now the walked size of the master (FuncCode tree, lazy
  stubs, retained scopes) plus functions published later (codeCacheGrow);
  it was 3 bytes per source byte, up to 35x under. TestCodeCacheAccounting.
- PrecompileScript recovers panics (TestPrecompilePanic).
- Fixed (2026-12-23, external review P3-7): a function that references an
  Annex B block function declared after it in the enclosing function
  (`function F(){ function G(){ return typeof y } { function y(){} } return G() }`)
  resolved `y` globally in the analysis but to F's register at code
  generation (reading/writing G's own frame). The Annex B var binding is
  now always captured (and earlyRef), and `compiler.resolve` refuses a
  register binding of another function (internal error, never a wrong
  frame). TestAnnexBLateBlockFunctionCaptured.

## Error stacks (news dogfix, 2026-12-23)
- Round-1 bug 2b (Error creation O(line length)) was already fixed by the
  lazy `stackTrace` + `posIndex` column checkpoints: the dogfood repro now
  takes 26 ms for 2000 caught errors from the end of a 2 MB line (was
  7459 ms). The round-2 oracle "FAIL" was Chromium being the slow side
  (DevTools attached), ours passed.
- `Error.captureStackTrace` was the last eager path (formatted every frame
  at the call). It now records the frames only and installs, like V8 /
  Chromium 156, an own `stack` accessor (shared getter/setter, header
  `name: message` computed on first read, then cached); the trace lives in
  a private slot (`capturedStackKey`), errorStackString/inspect see it.
  Also honours the constructorOpt argument and throws TypeError on
  non-extensible objects and proxies (Chromium). Edits: errors.go and the
  captureStackTrace closure in builtins_core.go (one call).

## External security review fixes (2026-12-23)
Tests in `js/limits_escape_test.go` (plus TestStringAppendBufferRopeSeam).
- memCheck does not walk while the entry is already being terminated and
  re-arms the trigger after an aborted walk (it used to walk on every
  allocation); opNewObject/opNewArray/opClosure poll the interrupt, so long
  literals and declaration prologues stop at the limit.
- Compile memory: the sources' interrupt hook (`compilePoll`) charges 32
  bytes per poll as memory in flight between beginCompile and its end
  (real bundles allocate 55-90 bytes per poll); the syntax tree is
  reachable from no root, so it was only bounded by the time limit.
- Lazy-compilation free-name lists have a per-analysis budget (64K + 1 per
  source byte; real bundles use < 0.03 per byte); past it the analysis
  compiles eagerly.
- JSON.parse charges its member/element stack growth and fills objects of
  more than 4096 members in batches; `match(/g/)` charges its results.
- URI encode/decode/unescape poll and charge by iteration count.
- concatStrings flattens a small rope before the append-buffer paths (a
  rope's byte length is an upper bound when a surrogate pair joins inside).

## Cloudflare challenge CPU (turnstile perf, 2026-12-23)
Measured on stackoverflow.com's managed challenge and the Turnstile widget
of dash.cloudflare.com/login, with an instrumented build that counts
instructions per function and opcode, slow-layer fallbacks, native calls
and throws. The time goes to interpreting obfuscated code. There was no
exception storm (about 2.5k throws per attempt) and no probe failing and
retrying, but the patterns hit slow paths:
- `switch` over string cases with `case x||(x=decode("...")):` labels
  (the proof-of-work hash dispatches through about 110 cases): the
  discriminant was reloaded for each case, `===` on two equal-length flat
  strings fell back to the slow layer, and `x||(...)` took two
  instructions. Now `opCaseJump` (one instruction per case test), flat
  string compare in `fastStrictEquals`, and `f:getenv+jumpiftruekeep`.
- Bitwise ops on uint32 values (>= 2^31, everywhere in hash code) fell
  back to the slow layer: the fast layer now takes |x| <= 2^53.
- Constants written as `2840^~-63736^41253`, `void(…)` and `K ^ key`:
  number-only operator trees are folded at compile time (`foldNumber`,
  evaluated with the interpreter's own `numBinop`), `void <constant>` is
  one `undef`, and `[getenv(chk)][bitxor]` are fused.
- `o["k"]` / ``o[`k`]`` are compiled as `o.k` (analyzer rewrite,
  `staticMemberKey`); `o[k]` with a string-valued k goes through a small
  VM-wide keyed inline cache (`keyedGet`) instead of a map lookup per read.
- Every outermost entry (each event, timer, microtask checkpoint and
  call into another frame's realm) started and stopped two timers and read
  runtime/metrics: about 1.5 µs, 11% of the challenge's CPU. The limit
  timers now stay armed across entries and check the entry epoch when they
  fire (they hold the Runtime weakly); the heap baseline is read at most
  once per millisecond.
Left (interpreter-wide, for the register-VM work): plain dispatch is still
most of the time (an attempt of the Turnstile widget is ~20 s here, ~2 s in
Chromium), then GC (~20%: array literals per call in the obfuscator's call
proxies, `[a,b,c]` then `t[0]`), then `newarray` always running in the
slow layer (both addressed since: `opArrayLit` builds such a literal in
one allocation, and `newarray` has a fast case). The widget fails and
retries here, and so does headless Chromium on the same page (not a perf
problem).

## Allocation (gcgap, 2026-12-23)

- Done: keyed stores (`o[k] = v`, vm.putElem) that would create a new,
  uncached shape on an object with >= keyedDictProps (16) named
  properties turn it into a dictionary first (Object.noteKeyedAdd; V8
  does the same past ~12 out-of-object keyed adds). discord.com built
  ~6M one-off shapes per run (withProp + lookup index rebuilds +
  props copies, ~4 GB). TestKeyedDict.
- Done: Object.keys/values/entries on dictionaries walk the props
  directly (enumerableDict) instead of ownKeys + a descriptor per key;
  keys of a dictionary listed twice at the same Shape.version are cached
  (Shape.enum/enumVer, dictListed marker).
- Left (discord, after the above): dictionary growth in addSlot (props,
  index map, slots: ~1.9 GB, maps built key by key, often copies of big
  maps via for-in loops); objects with < 16 keyed props still make
  one-off shapes (2.4M per run); Object.keys still allocates a jsString
  per key and call for unchanged-then-changed dictionaries
  (PropertyKey.toValue/wstr); propIC.addPoly allocates a 488-byte polyIC
  per site going polymorphic (0.5 GB); newFlatString/newFlatStringKnown
  ~1.8 GB over the 9 heavy perfbench scenarios; newObjectSlots 1.1 GB;
  makeClosure 0.6 GB. (Done 2026-12-25: `js/syntax` slabs grow 8→64 and
  `parens`/`trailingSpread` maps allocate lazily, cutting small reparse
  from 8256 to 1760 B/op, `TestSmallReparseAllocs`.)
- Done (gcgap round 2): non-ASCII strings made from UTF-16 units
  (Substring of a non-ASCII string, newStringFromUnits: fromCharCode,
  case mapping, ...) keep only the units; `left == unitsLeaf` marks them
  (so every `left == nil` flat-string fast path skips them) and flat()
  builds the WTF-8 on first use; nb is exact (wtf8LenOfUnits). Compare,
  IndexOf, At, units and stringBuilder.appendStr work on the units
  directly; concatStrings converts its operands first. TestUnitsOnlyStrings;
  test262 failure list unchanged. Like ropes, a units-only string is
  converted lazily without synchronization: strings handed to another
  goroutine should be flat (codecache copies its constants with flat()).
- Done (see "Memory of compiled code (memjs-code, 2026-12-24)" below;
  marked done 2026-12-25): code metadata diet (Fable's item 6) — `FuncCode`
  now shares `funcBody`/`funcShape` via `instantiate`, and uncalled stubs
  dropped from 700 to 450 bytes (233 cached).

## Memory-accounting walk stalls on big pages (dogfix3-freeze, 2026-12-23)

- Done (marked 2026-12-25): incremental sliced walks, CPU cap, backoff and
  `watchMinCharge` landed in `memacct.go` (see "Memory limit" above).
- memacct.go's fast path skips the reachability walk only while the whole
  process heap (heapObjectBytes, garbage included) fits in the runtime's
  1 GiB limit. On tumblr/twitch the driver's process heap is ~1.2 GB
  (images, layout, garbage), so walks run on the main thread: one walk
  measured live=371 MB in 1.26 s (tumblr post open, inside the 4 s freeze);
  twitch Back: 2.2 s of memWalker.run in a 7.9 s popstate handler. Ideas:
  a cheaper walker (the seen map and reflect walking of host objects
  dominate), deferring the walk to the end of the task when charges alone
  (live + alloc) are still under the limit, or a bound that does not
  count other tabs' and the engine's memory.

## Interaction freezes and Cloudflare challenges (dogfix3-freeze, 2026-12-23)

Done: `==`/`!=` fast path in run1 (fastLooseEquals; they always went to
the slow layer before); switch dispatch tables (opSwitchScan /
opSwitchResume, vm_switch.go) for switches with >= 4 scannable cases
(constants, variables, `X || (X = ...)`, `K ^ v`, `A[k]` on dense arrays),
with constant maps from 12 constant cases and resume after a generic case.

Leftovers:
- npmjs.com Versions tab, click in the search box: 12-14 s of plain JS.
  ~1026 popover components each listen for document mousedown/focus and
  call setState outside React's batching, so one event runs ~1026 sync
  re-renders of ~1500 fibers (1.5M performUnitOfWork, 21.5M calls, ~700M
  bytecode dispatches at ~18 ns each). The eq/switch work cuts 5-8%; the
  rest is interpreter speed (dispatch cost, call setup, property ICs).
- Cloudflare Turnstile (stackoverflow after the precursor, codepen, canva)
  runs single JS tasks of 5-17 s with a flat profile (string decoder,
  1.8B dispatches over 68 s on codepen): volume, not one pathological
  builtin. Turnstile's brunhild.challenges.cloudflare.com is IPv6-only in
  the lab (fetch fails, the widget retries). Engine-side mitigation: run
  cross-origin iframes (the challenge widget) on their own event loop so
  they do not freeze the top page (engine TODO, not js).
- The membrane's GetOwn for cross-frame access (webapi membraneHooks via
  hostExotic.get) was ~3.5% of codepen's Turnstile CPU.
- Compiler ideas from the counters: fuse dup+pop and `x == null`
  compares; a `getenv; int; getenv+bitxor; getelem` superinstruction for
  obfuscated `T[K ^ v]` string-table reads (52M getelem in one SO run).
- Memory-accounting walk (section above): ~1.8% of CPU on the SO challenge
  load, absent from the npm and codepen profiles.

## Differential fuzzing against V8 (Neon jsdiff, 2026-12-23)
Generated programs (`fuzz_gen_test.go`: 26-mode structure-aware generator)
were compared with Chromium 156. Fixes, with regression tests in
`jsdiff_regress_test.go` (`TestJSDiff...`):
* `JSON.stringify` with a huge sparse replacer array and `JSON.parse` with a
  reviver that makes an array huge spun without polling interrupts (the
  reviver path first built a key slice of the full length, uncharged). Both
  loops now poll (`rt.tick`), the replacer list is charged per key.
* Lazy compilation: `this`/`new.target`/`arguments` pseudo-bindings get
  their slots last in a fixed order (`allocScope`), so replaying a skipped
  function's summary in a re-parse gives the same layout as eager code.
* `for await` early exit (break, continue to an outer loop, return) runs
  AsyncIteratorClose: awaits `return()`'s result, throws its rejection or a
  TypeError for a non-object; throw completions await it quietly
  (`opAsyncIterClose[Quiet]`, `opAsyncIterCheck`, `opResumeAwaitQuiet`).
* Map/Set iterators reach entries appended after the current entry was
  deleted as the tail (`liveAfter`).
* `toPrecision`/`toExponential` of subnormals (exponent estimate);
  `Set.prototype.difference` iterates the result copy; `Array.from`,
  `%TypedArray%.from` and `new TypedArray(iterable)` read `@@iterator` once
  (`iterateMethod`); BigInt shifts by huge counts give 0n/-1n where the
  result does not grow; a Number/String wrapper's valueOf in
  `JSON.stringify` drops the no-toJSON fast path.
Fuzz targets `FuzzGeneratedProgram` (lazy == eager, RunScript ==
RunPrecompiled), `FuzzFastPathInvariants`, `FuzzResourceBounds`,
`FuzzLazyAndScopes` (`fuzz_deep_test.go`); the V8 batch harness
(`TestDiffEmitBatch`/`TestDiffCompareOracle`/`TestDiffRepro`) is env-gated
and writes an HTML page to run in Chromium by hand.
Done (marked 2026-12-25): Proxy `ownKeys` (`proxyHandler.keys`,
`chargeKeys`), `Map.groupBy` and `AggregateError` (`chargeMem` every 4096
items) all charge their slices now.

## WebAssembly support hooks (js/wasm_support.go, 2026-12-23)
Small exported additions for the WebAssembly JS API (webapi/wasm*.go):
`Runtime.CheckInterrupt` (the wasm Store's Poll hook, so time limits and
Stop interrupt Wasm loops), `BigInt`/`Value.BigInt`/`Runtime.ToBigInt`
(i64 <-> BigInt), and host-owned ArrayBuffers for WebAssembly.Memory:
`NewHostArrayBuffer`, `NewHostResizableArrayBuffer` (resize calls the
host), `SetHostArrayBufferData`, `ForceDetachArrayBuffer`,
`IsHostArrayBuffer`. A host-owned buffer (`arrayBuffer.hostOwned`) is not
charged to the heap budget nor counted by the memory walker (the Wasm Store
accounts for it), and script cannot detach it: transfer() and
transferToFixedLength() throw a TypeError, DetachArrayBuffer reports false.
JS->Wasm calls go through native functions, so they count against the
call depth like any native; no other VM change. Follow-up (low): an
exported Wasm function call allocates its argument/result slices; a
dedicated fast path could avoid that if Wasm-heavy pages show it.

## Object model memory (memjs-obj, 2026-12-24)
Landed (measured with cmd/membench; guards in `shape_test.go`,
`lazyprop_test.go`, `webapi/realm_mem_test.go`):
- Lazy host members (`lazyprop.go`): `DefineLazyMethod` /
  `DefineLazyAccessor` store a placeholder in the slot and create the
  native function objects on first use. webapi's `Class.Method`, `Getter`,
  `Prop`, `PromiseMethod`, `MethodOptArgs` use them: a fresh window makes
  about 1300 native functions instead of about 14000; with the two
  changes below it costs 2.4 MB of heap instead of 6.4 MB.
- Shapes: `Shape` is 80 bytes (was 128); the per-lineage lookup index is
  an open-addressing `[]uint32` table (was a Go map), built only for
  shapes with more than 8 properties and filled lazily.
- A function's `prototype` object is created on first need (`lazyProto`
  in `function.go`): a function closure costs 320 bytes instead of 512.
Not done:
- Object header 120 -> 88 bytes (`internal` and `ex` moved to `objExtra`
  behind accessors, `ofExotic` flag for the hot `ex == nil` tests).
  Prototyped by script and measured: JS heap -14 MB of 228 (bsky), -36 MB
  of 683 (10 tabs); tests and test262 unchanged. Not landed: property
  access +3%, global loop +3%, a typed array loop +14% in CPU time, while
  the same code with the header padded back to 120 bytes loses nothing,
  so the cost comes with the block sizes (96/160/224 bytes are not
  cache-line multiples as 128/256 are), not with the accessors. Needs a
  wider benchmark set, or a layout that keeps blocks aligned, before it
  is tried again.
- Slot arrays grown by `append` (objects built by assignment): exact-fit
  growth along the shape chain was tried and gave nothing (objects leave
  the first chain; the slack is about 1% of the JS heap).
- Still eager per window: `Class.Static`, `PromiseGetter`, `LenientProp`,
  `Unforgeable*`, `Const` (WebGL constants, about 0.36 MB per window),
  constructor and prototype objects of every interface (about 0.5 MB), the
  JS built-ins (about 0.6 MB), the VM's first stack (128 KB). Dictionary
  objects built during realm setup keep `append` slack in slots and props
  (about 0.2 MB per window): a trim after setup would return it.
- `enumCache.keys` duplicates what `vals` holds (about 40% of
  `buildEnumCache`'s memory); `jsString` could drop to 64 bytes (lengths
  as int32); `funcData` holds closure-only and native-only fields in one
  72-byte record.

## Memory of compiled code (memjs-code, 2026-12-24)

Done (numbers: a 10-tab session keeps 195 MB of compiled code instead
of 286, an amazon search page 31 instead of 61, bsky 48 instead of 57;
same tree without and with the change, heap after a GC):
- `FuncCode` is one runtime's header (224 bytes, was over 300 and the
  whole function) over three parts (`bytecode.go`): `funcShape` (name,
  kind, length: immutable), `funcBody` (bytecode, names, scope layouts,
  line tables: immutable once compiled, shared by every runtime that
  runs the script) and `funcState` (this runtime's nested functions,
  regexp and template sites). Their fields are promoted, so code reads
  `code.x` as before. A code cache hit, `RunPrecompiled` and a lazy stub
  of cached code (`lazyFunc.compiled`) give the runtime its own headers,
  inline caches, constants and sites over the shared bodies (`instantiate`
  in `codecache.go`): nothing immutable is copied per runtime any more
  (`cloneCode` held 56 MB with 10 tabs). A hit also keeps the cache's
  copy of the source text instead of the caller's.
- A function that is not called costs its header, its `lazyFunc` (128
  bytes) and its share of the tables: 450 bytes, was 700; one of a cached
  script that another runtime holds already costs 233 bytes
  (`TestUncalledFunctionMemory`, `TestCachedCodeMemory`; sizes in
  `TestLazyStubSize`).
- Rule for the header: what the interpreter reads per call, per constant
  load and per property access is in the header (`ics`, `gics`, `consts`,
  and copies of `code`, `nlocals`, `maxStack`, `nparams` and the shape
  flags). With all of it behind the three pointers (a 144-byte header)
  calls were 3-5% slower, closure and object creation 7-9%; with the
  copies the same tree measures within 1% on calls, Fib27 and the
  geomean of the 18 benchmarks. The copies shadow the promoted fields of
  the same name: the compiler writes the header, `seal` stores it in the
  body and shape (`finish`, `defaultCtor`), `bind` loads it. Code that
  sets one of these fields after `finish` must write both (as
  `setFuncShape` and `lazyStub` do); `headerStale` checks it
  (`TestHeaderCopies`, and the lazy cross-check).
- The shared empty parts (`noBody`, `noState`, `noRare`, `noSites`,
  `noTopDecls`) must never be written (`TestSharedEmptyCode` runs after
  the whole package). The memory walk marks by address: a struct that is
  the first field of another shares its address, which is why
  `lazyFunc.static` is not first.
- What a lazy stub keeps of the analyzer's scopes is packed
  (`scope.go`): a `binding` is 48 bytes, a `funcScope` 160 (the
  declaration lists of scripts and evals are in `topDecls`), a `scope`
  128, with a name map only from 16 bindings up (a linear search
  below that). A compiled function with a closure that is not called keeps
  1601 bytes, was 2722 (`TestRetainedScopeMemory`).
- Tables built with `append` are clipped when a function is finished
  (`TestCodeTablesClipped`), and so is a compiled regexp program.

Not done:
- `names`, the nested function table, the scope layouts and `argMap` are
  behind the body or state pointer: `arguments.length` and property
  accesses that miss the inline cache pay one more load
  (BenchmarkArgumentsObject +2 to +6%, the other benchmarks within the
  noise of the hosts). A 256-byte header that also holds `names` and the
  inline cache counts was measured: it brings that benchmark back and
  costs BenchmarkFib27 2%, and an order with the call path in the first
  cache line was slower still (run1's code moves with every offset), so
  the 224-byte one stayed.
- Inline caches are the largest remaining item (`allocICs`: 32 MB of the
  195 with 10 tabs): a `propIC` is 64 bytes for every property site of
  every compiled function. `holder`/`hshape`/`hver`, `trans`, `deep` and
  `poly` are each used by few sites: one pointer to a side record would
  make it 24 bytes. It is the VM's structure (vm.go, vm_ops.go).
- Bytecode is `[]int32` (`finish`: 39 MB with 10 tabs, with the line
  tables): most operands fit 16 bits.
- Lazy stubs still hold 36 MB with 10 tabs (was 62): the `lazyFunc`
  with its skip data and scope chain. Functions of a module or of a
  script that is not cached never share them.
- Module code is not in the code cache: every document that imports the
  same module compiles it again and keeps its own bodies. The compiled
  bodies could be cached by partition and text as for classic scripts
  and given to each runtime with `instantiate` + `setModule`, if the
  module record's static part (requests, import and export entries,
  `import.meta` use) is kept beside the body. engine's
  TestModuleScriptFanoutBounded measures both halves.
- The source text of a script is one string per document even when the
  compiled code is shared (the embedder decodes the response body to a
  new string before `RunScript` or `PrecompileScript`; on a code cache
  hit js drops it and keeps the cache's). Handing js the bytes, or
  looking the cache up by hash before decoding, would avoid the
  transient copy: an engine/netload change.

## Ideas from other engines (2026-12-26)

Merged from studies of independent pure-Go/Rust/C/C++ engines (skipping
JITs, assembly interpreters, custom GCs, and ideas that conflict with
pure Go). Gain figures below are study estimates to confirm with
benchmarks before landing.

- **Compact `Value` (16 or 24 bytes)**: Pure 8-byte NaN-boxing of pointers
  does not fit Go because Go's precise GC cannot trace pointers hidden in
  a `uint64` without replacing Go pointers with arena indices and a custom
  GC. Instead, shrink `Value` (`js/value.go`, `vm*.go`, `object.go`,
  `memacct.go`) to a GC-safe 16-byte `{bits uint64; ptr unsafe.Pointer}`
  (confined to `value.go` with canonicalized NaNs — directly related to
  the NaN-boxing experiment) or a zero-`unsafe` 24-byte `{ref any; num
  float64}`. Estimated gain: 15–30% lower JS heap/GC time and 8–30% faster
  corpus/DOM JS for 16 B, or 5–15% for 24 B (estimate). Effort: large.
  Risk: medium for 16 B (NaN canonicalization and tag/pointer invariants),
  low for 24 B. Idea from: QuickJS-ng, Hermes, Boa, goja.

- **Prototype in `Shape` + prototype-chain watchpoints / epoch**: Move
  `proto` onto `Shape` (or give each `js.Class` its own root shape) so
  `o.shape == ic.shape` proves prototype identity too (stopping DOM
  wrappers from colliding on `rt.emptyShape`), and replace the 4-level
  prototype arrays in `protoIC`/`transIC`/`polyIC` with a single
  watchpoint or `protoEpoch` check covering arbitrary chain depth
  (`js/object.go`, `api.go`, `bytecode.go`, `vm.go`, `vm_ops.go`,
  `runtime.go`). Estimated gain: 15–45% faster prototype/DOM reads and
  constructor adds, 3–8% overall JS corpus, ~10–20 MB less IC/polyIC heap
  across 10 tabs (estimate). Effort: medium–large. Risk: medium (every
  prototype mutation path must fire the watchpoint or bump the epoch).
  Idea from: Ladybird (LibJS), Hermes, QuickJS-ng, Boa.

- **Weak forward shape transitions**: Store `Shape.trans1` and
  `Shape.trans` values as `weak.Pointer[Shape]` and prune dead entries on
  growth (`js/object.go`, `memacct.go`), letting GC reclaim abandoned
  one-off shape branches instead of pinning them from root shapes (keep
  `Shape.tail` sticky since children share `props` arrays without a parent
  pointer). Estimated gain: 20–60% less retained shape heap on long-lived
  SPA tabs, ~0% read/write cost (estimate). Effort: small. Risk: low.
  Idea from: Ladybird (LibJS), Hermes, goja, Boa.

- **Split and slim `propIC` (64 B -> 24 B)**: Keep monomorphic own-slot
  fields (`shape`, `version`, `slot`) inline and move cold fields
  (`holder`/`hshape`/`hver`, `trans`, `deep`, `poly`) behind one lazy side
  pointer, optionally splitting read and write ICs (`js/bytecode.go`,
  `compiler_expr.go`, `vm.go`, `vm_ops.go`). Estimated gain: ~15–22 MB
  less IC memory on 10 tabs (~60% of `allocICs`) and 2–5% lower GC scan
  CPU with better L1d locality (estimate). Effort: small–medium. Risk:
  low. Idea from: Ladybird (LibJS), Hermes, NetSurf (LibCSS).

- **Template object literals and constant primitive arrays**: Compile plain
  object literals (non-computed, non-duplicate, non-index, non-`__proto__`,
  up to ~16 fields) to one `opObjectLit` backed by a lazily cached final
  `*Shape` that bulk-copies evaluated values into `slots` (dropping N
  dispatches, transitions, and `propIC`s), and clone constant primitive
  arrays in one `opArrayConstLit` (`js/compiler_expr.go`, `bytecode.go`,
  `vm.go`, `codecache.go`). Estimated gain: 8–30% faster object-literal
  code (`vdom`, `typical`, React) and 5–20% fewer `propIC`s (estimate).
  Effort: small. Risk: very low. Idea from: Ladybird (LibJS), Hermes, Boa.

- **Pointer-free numeric arrays and sparse `map[uint32]Value`**: Back dense
  numeric arrays with Go `noscan` slices (`[]int32` / `[]float64`, hung off
  unused `Object.internal` under an `ofNumElems` flag so `Object` stays
  120 B), widening on `-0`/overflow/holes/non-numbers, and keep sparse
  indices in `map[uint32]Value` instead of stringifying keys into `Shape`
  (`js/object.go`, `vm.go`, `builtins_array.go`, `builtins_json.go`,
  `memacct.go`). Estimated gain: 4x–8x smaller numeric arrays with zero Go
  GC scan work and 10–30% faster numeric-array loops/JSON arrays
  (estimate). Effort: medium–large. Risk: medium (audit all `o.elems`
  readers/writers and materialize on generic paths). Idea from: Boa,
  Hermes.

- **Dedicated `opGetLength` and `str[i]` fast paths**: Emit `opGetLength`
  (plus fused local/arg forms) for static `.length` accesses, handling
  `KindString`, `classArray`, and pristine `classTypedArray` inline in
  `run1` without a `propIC` or `slowGetProp` call, and add a flat-ASCII
  `KindString` branch in `opGetElem`/`opFLocalGetElem` (`js/bytecode.go`,
  `compiler_expr.go`, `vm.go`). Estimated gain: 10–25% faster string loops
  and 3–8% faster array/TypedArray loops (estimate). Effort: small. Risk:
  very low (guard `TypedArray.prototype.length` pristine). Idea from:
  Ladybird (LibJS), QuickJS-ng, Boa.

- **Lazy / frame-backed `arguments` and zero-alloc `f(...rest)`**: When
  scope analysis proves `arguments` never escapes and is only read via
  `.length`, `[i]`, or `fn.apply(thisArg, arguments)` (no direct `eval`;
  strict or unmutated formals), skip `opArguments`, wire unused `opArgc`
  plus a direct `opGetArgElem`, and forward unmodified `...rest` from the
  frame slice (`js/scope.go`, `compiler.go`, `compiler_expr.go`, `vm.go`).
  Estimated gain: 2x–6x faster variadic wrappers with zero `arguments`
  allocations and 1–4% on ES5/transpiled bundles (estimate). Effort:
  small–medium. Risk: low–medium (restrict to proven non-escaping reads;
  check `rt.noIndexedProto` out of bounds). Idea from: Ladybird (LibJS),
  Hermes.

- **Zero-cost PC-range exception handler tables**: Replace runtime
  `opTryEnter`/`opTryExit` (cold `runSlow` ops that spill `run1` twice per
  `try` block) with a static PC-range table on `funcBody` scanned only on
  throw, also removing `vm.handlers` cleanup from `opReturn`
  (`js/bytecode.go`, `compiler.go`, `vm.go`). Estimated gain: 3–8% faster
  on `try`/`finally`-heavy frameworks and slightly faster returns
  (estimate). Effort: medium. Risk: low (verify nested `try`/`finally`,
  `with`, `for-of`, and generator suspend/resume). Idea from: Boa.

- **`JSON.parse` shape prediction, key/shape cache, and string dedup**:
  Inside non-reviver `JSON.parse`, track per-depth `PredictedObjectShape`
  (matching raw byte prefixes like `,"id":` verbatim against the prior
  object at that depth to skip key scanning and transitions), backed by a
  parse-local key/shape cache and a ~512-entry short string value dedup
  table (`js/builtins_json.go`). Estimated gain: 25–45% faster `JSON.parse`
  and 30–50% fewer allocations on homogeneous JSON payloads (estimate).
  Effort: small. Risk: low (scope caches to one parse; fall back on
  escapes, duplicate keys, or index keys). Idea from: Ladybird (LibJS).

- **Cached `CopyPlan` for `Object.assign` and `{...obj}` spread**: Cache a
  small `(fromShape, targetShape) -> (resultShape, moves)` plan on `Shape`
  (slot 0 reserved for empty `{}` targets) so `{...src}` and
  `Object.assign({}, src)` jump straight to the final shape and bulk-copy
  `slots` (`js/object.go`, `builtins_object.go`, `vm_ops.go`). Estimated
  gain: 3x–8x faster `Object.assign`/spread and 3–10% on VDOM/React
  workloads (estimate). Effort: small–medium. Risk: low (decline exotic,
  dictionary, index-key, accessor, or prototype-setter targets).
  Idea from: Ladybird (LibJS).

- **Unified keyed property cache for `o[k]` and `o[k] = v`**: Expand
  `vm.pcache` into a 2-way associative `(shape, key.hashCode(), flat)`
  table serving both `keyedGet` (matching by cached hash/value rather than
  `*jsString` pointer identity) and `putElem` (existing writable slots and
  epoch-guarded adds) (`js/vm_ops.go`, `vm.go`). Estimated gain: 25–50%
  (up to 2x–4x on microbenchmarks) faster string-keyed reads/writes and
  3–8% on framework/obfuscated code (estimate). Effort: small–medium.
  Risk: low (keep `noteKeyedAdd`; clear/weaken so dead shapes aren't
  pinned). Idea from: Ladybird (LibJS), Hermes.

- **String and `numconv` allocation diet**: Shrink `jsString` to 64 B
  (`int32` lengths), add a 96 B single-alloc `jsStringInline` (header +
  32 B ASCII), a pre-hashed static common-string pool, and a lazy
  `utf8Leaf` for trusted UTF-8 Go strings; fast-path `"s" + int` and
  stack-buffer `numberToString`/`toFixed`/`toPrecision` (falling back to
  `big.Float` only on exact midpoint ties) (`js/jsstring.go`, `numconv.go`,
  `vm_ops.go`, `value.go`). Estimated gain: 25–50% faster string+number
  loops, 5x–20x faster `toFixed`/`toPrecision`, and 10–25% fewer string
  allocations (estimate). Effort: small–medium. Risk: low. Idea from:
  Ladybird (LibJS), goja, Boa.

- **Per-window realm and object struct diets**: Combine `&Object` +
  `&objExtra` into a single-alloc `hostObject` in `NewHostObject`, use
  `closure2` in `newNativeFunc`, build builtin/host prototypes in pre-sized
  dictionary/`UniqueShape` mode (trimmed after setup), extend `lazyprop.go`
  to JS built-ins and remaining `Class.Static`/`Const`, and drop redundant
  `enumCache.keys` (`js/api.go`, `function.go`, `object.go`, `realm.go`,
  `lazyprop.go`). Estimated gain: 30–50% smaller per-window realm heap
  (~2–4 MB saved per window/iframe), 15–25% faster wrapper creation, and
  ~40% smaller `enumCache` (estimate). Effort: small–medium. Risk: low.
  Idea from: goja, Boa, Hermes, QuickJS-ng.

- **Setter ICs, `super.x` ICs, and `#private` field ICs**: Cache accessor
  setters in property ICs and invoke plain JS setters inline
  (`pushSetterFrame`), add an IC for non-computed `super.x`, and cache
  `#private` field slots (or store them in `Shape` slots under a skipped
  `pPrivate` flag) instead of scanning `o.x.priv` in `runSlow` (`js/vm.go`,
  `vm_ops.go`, `bytecode.go`, `object.go`). Estimated gain: 5–15% on
  setter/class-heavy code and 3x–6x on `#private` accesses (estimate).
  Effort: small–medium. Risk: low–medium (skip `pPrivate` in all
  enumeration/spread/JSON paths if stored in `Shape`). Idea from: Boa,
  Ladybird (LibJS).

- **Zero-reentry `Array.prototype` callbacks and lightweight `fastGet` host
  getters**: Run plain JS callbacks of dense `Array.prototype.{forEach,map,
  filter,find,some,every,reduce}` without nested `enterCall`/`run1`
  re-entry, and add an optional panic-free `fastGet func(*Runtime, any)
  (Value, bool)` on `funcData` for hot read-only DOM getters bypassing
  `Call`/defer setup (`js/builtins_array.go`, `vm_fastcall.go`,
  `function.go`, `vm_ops.go`, `api.go`, plus `webapi/binding.go`).
  Estimated gain: 30–60% faster array-callback pipelines and 2x–4x faster
  hot DOM getter reads (estimate). Effort: medium. Risk: low–medium (hide
  internal helper frames from `Error.stack`; fall back on brand mismatch).
  Idea from: Ladybird (LibJS).

- **Small flat `Map`/`Set` and 32-bit `Shape` Bloom filter**: Defer
  allocating `orderedMap.buckets` until `len(entries) > 8` (linear scan for
  tiny maps/sets) and keep a 32-bit `bloom` key mask on `Shape` checked
  before scanning or probing `shapeLineage` (`js/builtins_collections.go`,
  `object.go`). Estimated gain: 20–40% faster and ~35% smaller small
  `Map`/`Set`s, and 2x–4x faster negative `Shape.lookup` (estimate).
  Effort: very small. Risk: very low. Idea from: Ladybird (LibJS).

- **Expanded `ctorProtoCache`, inline `opNew`, and shallow `opGetEnv0`/`1`**:
  Grow `ctorProtoCache` from 2 to 32–64 weak/clearable entries, inline
  monomorphic plain-constructor `opNew` in `run1`, and add `opGetEnv0`/
  `opGetEnv1` (or flat `upvals` past depth 2) to skip env-chain loops
  (`js/function.go`, `vm.go`, `compiler.go`, `bytecode.go`). Estimated
  gain: 5–15% on constructor-heavy code and 2–5% on closure-heavy code
  (estimate). Effort: small. Risk: very low. Idea from: Ladybird (LibJS),
  QuickJS-ng.

- **Cold bytecode flushing, `[]uint16` bytecode, delta `pc2line`, and
  module/disk code caching**: Flush idle non-active `FuncCode` bodies/ICs
  back to `lazyFunc` on idle/memory pressure (preserving `funcs` and
  `templates`, with exponential backoff), pack `FuncCode.code` into
  `[]uint16` (wide escape) with delta-encoded `pc2line`, and extend
  `codecache.go` to ES modules plus an optional verified, fuzzed disk cache
  (`js/bytecode.go`, `lazy.go`, `codecache.go`, `module.go`, `compiler*.go`,
  `vm.go`, `stacktrace.go`). Estimated gain: 30–60% less idle code heap
  (-60–110 MB on 10 tabs), 40–65% smaller bytecode/line tables (-18–25 MB),
  and 10x–40x faster repeat cold-start compiles with disk caching
  (estimate). Effort: medium (flushing/modules) to large (`[]uint16`/disk
  codec). Risk: medium (never flush active/generator frames; strict
  bounds verification and fuzzing on disk decode). Idea from: Ladybird
  (LibJS), QuickJS-ng, Hermes.

- **Per-compile string interner, broader constant folding, and
  `SpecialPropertyCache`**: Intern identifiers/literals per compile unit
  as `uint32` IDs, extend `foldNumber` to strings/booleans/logical/comma
  expressions (bounded string length; preserve `(0, eval)`), and add a
  watchpoint-invalidated per-`Shape` cache for `toJSON`/`then`/
  `@@toPrimitive`/`@@toStringTag` (`js/syntax/`, `scope.go`,
  `compiler_expr.go`, `object.go`, `builtins_json.go`, `promise.go`,
  `conv.go`). Estimated gain: 10–20% faster bundle compile with 15–25%
  fewer compile allocs, 2–5% CPU on bundled/obfuscated JS, and 15–40%
  faster meta-protocol ops (estimate). Effort: small (folding/special
  cache) to medium–large (interner). Risk: low. Idea from: Boa, Ladybird
  (LibJS), goja.

- **Interned `PropertyKey` atoms and zero-overhead sampling JS profiler**:
  Interning property keys to 32-bit atoms (with bit-31 tagged array
  indices) or `unique.Handle[string]` shrinks `shapeProp` 32 B -> 8 B
  (`js/object.go`, `bytecode.go`, `runtime.go`); separately, piggybacking
  a `flagProfile` bit onto `rt.interruptFlag` gives a 0%-off-overhead
  sampling JS profiler outputting pprof (`js/runtime.go`, `vm.go`, new
  `profiler.go`). Estimated gain: ~25–35 MB less shape heap on shape-heavy
  pages and 5–12% faster miss/dictionary ops for atoms, plus real JS
  flamegraphs for freezes (estimate). Effort: large (atoms) / small
  (profiler). Risk: medium (atoms with cross-runtime `codecache.go`) /
  very low (profiler). Idea from: QuickJS-ng, Hermes, goja.
