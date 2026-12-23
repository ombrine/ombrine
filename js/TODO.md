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
- **Atomics** are missing. A `SharedArrayBuffer` constructor exists, but there
  is no cross-thread sharing, since a Runtime is single-threaded.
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
- **Math.** Math functions use Go's `math` package, which can differ from V8
  (fdlibm) in the last ulp.
  - The `**` operator and `Math.pow` with an integer exponent are computed
    correctly rounded.
- **Date.parse** is strict about out-of-range fields: `2020-02-30` is NaN,
  where V8 rolls it over. The legacy formats accepted are V8-like.
- **Error.prototype.stack** is an accessor returning
  `"Name: message\n    at fn (file:line:col)"` frames (at most 50; columns
  in UTF-16 code units, like V8). The frames are recorded as (code, pc)
  when the error is constructed and formatted on the first read, so
  errors that are thrown and caught without reading `stack` cost no
  source-position lookups. `Exception.Stack` is formatted when the
  exception is returned by a Runtime API method. `Error.stackTraceLimit`
  is not honored, and `Error.captureStackTrace` ignores its second
  argument and formats eagerly (its result is an own data property).
- **for-in over a Proxy** does not re-check `has` for each key while
  iterating (like V8).
- **Memory limit.** `SetMemoryLimit` is per Runtime (memacct.go).
  - Allocations made by script are charged to the Runtime (objects,
    closures, environments, strings, array and buffer storage, ...). When
    the charge since the last measurement passes a trigger, the Runtime
    measures what it really retains by walking its reachable graph, and is
    terminated only if that exceeds its limit. Garbage therefore never
    counts against a Runtime.
  - A watcher also requests a walk when the process heap grows a lot with
    little charged (an allocation path that is not charged).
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
- Remaining big-ticket items:
  - GC is 25–30% of run time on allocation-heavy code: a 24-byte `Value`
    (or NaN-boxing) would cut scan work but touches every `.kind` use;
  - lazy function compilation (codegen only on first call) would roughly
    halve startup compile time of large bundles; it needs regexp literal
    validation moved into the analyzer and the parent compiler's scope
    layout kept for the child;
  - polymorphic (2–4 entry) property ICs: polymorphic sites refill the
    monomorphic IC on every miss;
  - register-based bytecode (or caching `sp`/stack in locals) to cut the
    remaining stack traffic; the Go compiler limits inlining inside the
    very large `run1`;
  - faster `Map`/`Set` string hashing and `"str" + number`; setter calls
    through the inline cache.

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

- **Request (SECURITY_STATUS top 9): an interrupt accessor for host work.**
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

- **Atomics** (low priority). webapi removes the `SharedArrayBuffer` global
  because documents are never cross-origin isolated (no COOP/COEP;
  `crossOriginIsolated` is false, as in a non-isolated Chromium page), so
  sites do not take Atomics code paths today. Once isolation (and workers
  sharing memory) exist, webapi needs `Atomics` (load/store/add/.../wait/
  notify/waitAsync) on SharedArrayBuffer- and ArrayBuffer-backed integer
  typed arrays, plus a way to share one SAB backing store between two
  Runtimes (e.g. `rt.NewSharedArrayBuffer(store)` / `SharedBufferStore(o)`).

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
