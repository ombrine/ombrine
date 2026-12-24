# test262 conformance

`cmd/test262` runs the official ECMAScript conformance suite against this
engine. It runs in-process (no os/exec): each test gets a fresh `js.Runtime`
with a time limit and a memory limit, and the tests run on parallel goroutines.

```
git clone https://github.com/tc39/test262 <checkout>
go run ./cmd/test262 -root <checkout> [-j N] [-depth 2] [-failures fail.txt] language built-ins
```

Flags:

- `-timeout` (default 10s per test) and `-mem` (default 512 MiB per test)
  set the limits.
- `-failures` writes one line per failing test (`path<TAB>message`).
- `-depth` sets how deep the per-directory summary goes.
- `-slow` lists the slowest tests.

Treat the checkout as untrusted data. The module loader is confined to the
`test/` directory.

## How the runner works

- **Harness.** `assert.js` and `sta.js` are loaded (plus `doneprintHandle.js`
  for async tests), then the files listed in `includes`.
- **Strict mode.** Tests run in non-strict and strict mode unless their flags
  say otherwise. Strict mode prefixes `"use strict";`.
- **Modules.** `module` tests run as ES modules.
- **Async tests.** `async` tests must print `Test262:AsyncTestComplete`.
- **Negative tests.** These must throw the expected error constructor. The
  `parse` phase requires a `*js.SyntaxError` from compilation.
- **`$262`.** It provides `global`, `gc`, `detachArrayBuffer`,
  `evalScript` and `IsHTMLDDA` (an `[[IsHTMLDDA]]` object, like
  `document.all`), and `agent` (cmd/test262/agent.go): `start` runs the
  source in a fresh Runtime on its own goroutine; `broadcast` hands a
  SharedArrayBuffer (wrapped with `NewSharedArrayBuffer`) and a number to
  every agent's `receiveBroadcast` callback and returns once all took it;
  `report`/`getReport`, `sleep`, `leaving`, `monotonicNow`. Agents are
  interrupted when the test ends. There is no `createRealm`.
- **Event loop.** Each Runtime has a task queue (Atomics.waitAsync
  settlements through `SetTaskPoster`; `setTimeout` for tests including
  `atomicsHelper.js`); async tests run tasks until they report completion
  or the time limit.
- **CanBlock.** The main agent can block unless the test is flagged
  `CanBlockIsFalse` (`SetCanBlock(false)`); agents always can.
- **Skipped tests.** Tests whose `features` include an entry below are
  skipped.

| feature | reason |
|---|---|
| Temporal, ShadowRealm, decorators, explicit-resource-management | not implemented |
| json-modules, import-defer, source-phase-imports(-module-source) | not implemented |
| iterator-chunking, iterator-includes, Iterator.prototype.join, iterator-sequencing, joint-iteration, await-dictionary, upsert | proposals, not implemented |
| Math.sumPrecise, uint8array-base64, immutable-arraybuffer, nonextensible-applies-to-private | not implemented |
| Intl.Era-monthcode, Intl.Locale-info, canonical-tz | Intl gaps (see TODO.md) |
| cross-realm | runner has no `$262.createRealm` |
| tail-call-optimization | no proper tail calls (like V8) |
| caller | non-standard `Function.prototype.caller` (implementation-defined) |

## Results

The checkout is test262 commit `3bdf15a6e251c469fea90cc613486b84272785a7`
(2026-12-20). A test counts as passed only if it passes in every mode it runs
in. The rate is pass / (pass + fail).

| suite | baseline | after fixes |
|---|---|---|
| test/language | 21071 pass / 2127 fail (90.83%) | 23083 / 113 (**99.51%**) |
| test/built-ins | 17460 / 413 (97.69%)* | 17571 / 137 (**99.23%**) |
| total | 38531 / 2540 (93.82%) | 40654 / 250 (**99.39%**), 7091 skipped |
| test/intl402 (informational) | not measured | 953 / 242 (79.75%), 2241 skipped (mostly Temporal) |

\* The baseline was measured before iterator-chunking, iterator-includes,
Iterator.prototype.join and caller joined the skip list. With today's skip
list, the baseline would be about 17445 / 263 for built-ins (98.5%) and
38516 / 2388 for the total (94.2%).

### Shared memory and Atomics (2026-12-24)

SharedArrayBuffer on `internal/sharedmem`, `Atomics`, `$262.agent` and
the CanBlock flags (same checkout; before = the Atomics / SharedArrayBuffer
skips in place):

| directory | before | after |
|---|---|---|
| built-ins/Atomics | 0 / 0, 389 skipped | 380 / 0, 9 skipped (immutable-arraybuffer) |
| built-ins/SharedArrayBuffer | 0 / 0, 104 skipped | 103 / 0, 1 skipped (cross-realm) |
| built-ins/ArrayBuffer | 182 / 0, 39 skipped | 191 / 0, 30 skipped |
| built-ins/TypedArray | 1437 / 1, 15 skipped | 1444 / 1, 8 skipped |
| built-ins/TypedArrayConstructors | 657 / 3, 84 skipped | 711 / 3, 30 skipped |
| built-ins/DataView | 503 / 6, 51 skipped | 541 / 6, 13 skipped |
| test/built-ins (all) | 17495 / 124, 6290 skipped | 18087 / 124, 5698 skipped |
| test/language (all) | 23081 / 112, 786 skipped | 23083 / 112, 784 skipped |

The failing tests are the same set before and after. The Atomics and
SharedArrayBuffer tests also pass under the race detector.

### Fixed while working through the suite

Language:

- **Static private methods.** `static #m() {}` threw on every access.
- **Parameters.**
  - Parameter TDZ: `function f(a = b, b) {}` now throws.
  - A direct eval in parameter expressions may not declare a var named after
    a parameter.
- **Function-level `let`/`const`/`class` TDZ.** Before this fix, accessing a
  function-body binding before its declaration silently read `undefined`.
  Another TDZ fix: `for (let x of x)` now throws.
- **Early errors.**
  - var/lexical redeclaration across blocks.
  - Duplicate block functions.
  - A catch parameter redeclared by a function declaration.
  - Duplicate module-level functions.
  - Labelled function declarations as loop/if/with bodies.
  - Async-arrow parameter errors: `await`/`yield` in arrow parameters, a line
    break after `async`, and a trailing comma after a rest parameter.
  - Mixed static/instance private accessors.
  - `#x` in object binding patterns.
- **Identifiers.** Escaped `await`/`yield` labels are accepted, and so are
  `arguments` labels inside class fields.
- **References with `with` and `eval`.** These are now resolved before the
  right-hand side is evaluated (new opcodes `opResolveName`, `opGetRef` and
  `opPutRef`). This covers `=`, compound assignment, logical assignment and
  `++`/`--`.
- **Evaluation order.**
  - `null[key] op= v` throws before converting `key`.
  - Array destructuring assignment evaluates property-reference targets
    before stepping the iterator.
- **Source text.** `Function.prototype.toString` of accessors and of
  async/generator/private methods now includes the modifiers. Private-name
  token positions are also fixed.

Built-ins:

- **Iterator helpers.**
  - The `Symbol.toStringTag` and `constructor` accessors.
  - Range checks in `take`/`drop`, and `drop` no longer reads skipped values.
  - `flatMap` uses GetIteratorFlattenable.
  - Re-entrancy and close behaviour of `return()`.
- **Arrays.**
  - `push`/`unshift` fast paths no longer skip setters on the prototype.
  - The `slice`/`splice` fast paths no longer skip a poisoned `constructor`
    or `@@species`.
  - `Array.of` and CreateDataProperty now fail on non-configurable
    properties.
  - `sort` of length 0 or 1 does not touch elements.
- **Strings.**
  - `String.prototype.{match,matchAll,replace,replaceAll,search,split}` only
    look up the symbol methods on objects.
  - Final-sigma casing with characters that are both cased and
    case-ignorable.
- **Typed arrays and buffers.**
  - `TypedArray.prototype.with` on a buffer that shrinks during argument
    coercion used to crash the process with a Go panic. It now converts
    correctly.
  - ArrayBuffer rejects an absurd `maxByteLength`.
- **JSON.** `JSON.rawJSON`, `JSON.isRawJSON`, and the reviver
  `context.source` argument (JSON.parse source text access).
- **Functions.** `%ThrowTypeError%` is frozen.

### Remaining failures (250)

- **RegExp property escapes and RGI_Emoji (83).** Go's `unicode` tables are
  Unicode 15, and test262 expects Unicode 17.
- **RegExp `\A`/`\z`/`\Z` buffer boundaries (8).** This is a proposal and is
  not implemented.
- **`Error.prototype.stack` accessor (17).** This is the
  `error-stack-accessor` proposal. The engine keeps an own `stack` property
  on error instances, as V8 does.
- **Destructuring targets that contain `yield` (~24).** When a generator is
  closed mid-destructuring, the iterator is not closed
  (`for-of/dstr`, `assignment/dstr` `*-iter-*-close*`).
- **Separate var environment for parameters and body (~20).** This covers
  `scope-*-paramsbody-var-open`, `arguments-with-arguments-*` and
  `eval-spread`.
- **Import attributes `type: "text"` and attribute validation (~14).**
- **Async ordering details (~15).** This covers the number of `Promise`
  species constructions in `finally`, `Promise.try` avoiding a wrap,
  `Array.fromAsync` property access order, and the async-from-sync iterator.
- **Super property evaluation order (6).** GetSuperBase runs before
  ToPropertyKey.
- **`generator-created-after-decl-inst` (4).**
- **Identifiers from Unicode 16/17 (4).** The vertical-tilde tests.
- **DataView getters on detached or out-of-bounds resizable buffers (6),**
  plus a few typed-array and resizable-buffer edge cases.
- **Tests that need `$262.createRealm` (2).**
