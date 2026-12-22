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
  de, es, it, pt, nl, ja, zh, ko, ru and ar (plus en-GB/AU/CA/IN, fr-CA,
  de-CH/AT, pt-PT, es-MX/US/419, zh-TW, ar-AE/MA/DZ/TN). Other languages
  fall back to en (and are not reported by `supportedLocalesOf`). Gaps:
  - only the Gregorian calendar; `calendar`, `collation` and `caseFirst`
    are validated and reported but not applied (x/text/collate has no
    case-first);
  - unit names and currency names are English in every locale; compact
    long forms exist for European languages only;
  - DateTimeFormat builds patterns from a small skeleton table, so rare
    field combinations get a generic space-joined pattern; time zone names
    other than offsets are English (`short`/`long`/`*Generic` for common
    zones);
  - `formatRange` does not collapse shared date fields;
  - DisplayNames has a small English-only name table (falls back to the
    code);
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
  `"Name: message\n    at fn (file:line:col)"` frames. It is captured when
  the error is constructed.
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
- The interpreter runs at about 10–15 ns per simple opcode, with no JIT.
  fib(27) takes about 75 ms. On this machine, @babel/parser parses acorn
  (230 KB) in about 1 s.
- Inline caches cover:
  - own data properties;
  - data properties and getters found up to 4 levels down the prototype
    chain, validated by the identity and shape of each object on the path;
  - global bindings;
  - add-property shape transitions.
- Possible next steps:
  - keep `sp`/`stack` in locals inside `vm.run`;
  - give `Map`/`Set` string keys a cheaper hash than flattening ropes;
  - add a fast path for `"str" + number`;
  - call setters through the inline cache.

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

## For webapi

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

- **`(*Object).IsProxy() bool`** — structuredClone must throw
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

## Race/flake findings (lab)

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
