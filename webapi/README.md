# webapi

Package `webapi` exposes the Web platform to scripts: it binds the `js`
engine to the `dom`, `css`/`style`, `layout`, `netload` and `canvas`
packages. One `*webapi.Window` is one browsing context's global object
(`window`) plus its `js.Runtime`. The engine creates it through
`NewWindow(host, opts)` and drives it from its event-loop goroutine.

All Window methods (and every JS callback) must run on the engine's loop
goroutine. The only goroutine-safe entry points are `Interrupt` and the
`Host.PostTask` callbacks that bindings post themselves (fetch, XHR,
FileReader, external scripts) via `Window.Post`.

## Engine-facing API

Driving the event loop:

| Method | Purpose |
|---|---|
| `NewWindow(h Host, opts Options) *Window` | Creates the window for `h.Document()`. Sets `doc.Window` and, if the engine has not installed one, `doc.ActivationHook`. |
| `SetParser(p *html.Parser)` | Parser building the document, so `document.write` inserts at the insertion point. Pass `nil` once parsing is done. After that, `document.write` without an insertion point implicitly calls `document.open()` and replaces the document, except from an external classic script or a module (the ignore-destructive-writes counter: async, deferred and script-inserted scripts such as ad tags), where it is ignored with Chrome's console warning. |
| `ExecuteScript(el, src, url)` / `ExecuteModule(el, src, url)` | Runs a classic or module script (`el` becomes `document.currentScript`). Exceptions are reported through the `error` event and the console. A microtask checkpoint follows. |
| `DispatchEvent(target *dom.Node, ev *dom.Event) bool` | Dispatches a trusted event (`isTrusted` true). Set `ev.Interface` (for example `"MouseEvent"`) and `ev.Detail = &webapi.EventData{...}`. A `nil` target means the window. UI events (Mouse/Pointer/Wheel/Keyboard/Focus/Input/Composition/Touch, click, input) are marked `composed` so they cross shadow boundaries. |
| `DispatchTo(t dom.EventTarget, ev)` | Same as `DispatchEvent`, but for any target. |
| `NextTimerDeadline() (time.Time, bool)` / `RunDueTimers(now)` | Timers. Each timer runs as its own task, followed by a checkpoint; one call runs a bounded pass (see "Network and timer limits"), so call it again while timers are due. |
| `HasAnimationFrameCallbacks()` / `RunAnimationFrameCallbacks(ts)` | rAF. `ts` uses the `performance.now()` timebase (`NowMS()`). |
| `UpdateAnimations(nowMS)` / `CommitAnimations()` | Web Animations: "update animations and send events" (timelines, finished states, replaced animations, a checkpoint, then the queued `finish`/`cancel`/`remove` events) once per rendering step before the rAF callbacks; then, after them, the pending play/pause tasks (start times, `ready` promises). See "Web Animations". |
| `UpdateRenderingObservers()` / `HasRenderingObservers()` | Re-evaluates `matchMedia` lists, then runs ResizeObserver and IntersectionObserver steps. Call it once per frame after layout (the engine does). |
| `PerformMicrotaskCheckpoint()` | Drains promise jobs, delivers MutationObserver records and reports unhandled rejections. |
| `FireLifecycle(name)` | `"DOMContentLoaded"`, `"load"` (plus `pageshow`), `"pagehide"`, `"beforeunload"`, `"unload"`, `"visibilitychange"`; any other name fires a plain event at the window. |
| `FireBeforeUnload() bool`, `SetHidden(bool)` | Prompt-to-unload check and visibility state. |
| `PopState(state any, url string)` | Same-document history traversal: sets the URL and `history.state`, fires `popstate`, and fires `hashchange` if only the fragment changed. `state` is the value webapi passed to `Host.PushState`. |
| `FireScroll(n *dom.Node)` | Queues a `scroll` event after user scrolling (`nil` means the viewport). |
| `Click(n, trusted)`, `Focus(n)`, `Blur(n)` | Script-like activation and focus helpers. |
| `FormActivation(target, ev)` | webapi's submit/reset button activation (`requestSubmit` semantics, `submit`/`formdata` events, GET via `Host.Navigate`, POST via `FormSubmitter`). For an engine whose own ActivationHook wants it. |
| `ImplicitSubmission(field)` | Enter in a text field (default button activation, or submission). |
| `LookupBlobURL(u)` (package func) | Bytes and type behind a live `blob:` URL (also registered as a netload scheme). |
| `CanvasBitmap(n) *image.RGBA` | Current bitmap of a `<canvas>` with a 2D context. |
| `Interrupt(reason)` | Aborts running JS (goroutine-safe). The script is reported as terminated and the page stays usable. |
| `Close()` | Stops timers and callbacks and releases the window. |
| `Eval(src) (js.Value, error)` | Evaluates code and returns the error instead of reporting it (for tests and devtools). |

Console output is capped: one message is at most `ConsoleMaxMessageBytes`
(64 KiB, cut with "…"), and a window sends at most `ConsoleMaxMessages`
(10000) messages, then one `ConsoleTruncatedNotice` warning and nothing
more.

Options: `TimeLimit` caps every entry into JS (default 10s, negative
disables it). When it fires, the script gets the console warning
`Script terminated: ...` and the page stays usable. `MemoryLimit`,
`UserAgent`, `DevicePixelRatio`, `ScreenWidth`/`ScreenHeight`,
`Language` and `Debug` (prints Go stacks of internal errors) are also
available. `MaxWorkers`, `WorkerMemoryLimit` and `WorkerTimeLimit`
configure dedicated workers (see Messaging and workers).

### Host

The interface is defined in `host.go`. Optional extensions are discovered
by type assertion:

* `HistoryLengther` provides `history.length`.
* `FormSubmitter` handles POST form submission. Otherwise the form
  bindings use `Host.Navigate` for GET.
* `DevicePixelRatioer` provides a live `devicePixelRatio`.
* `FocusHandler` is notified when script moves focus.
* `ElementScroller` stores element scroll offsets set by script
  (`el.scrollTop = ...`, `scrollTo`) so they survive relayouts. Without
  it, webapi writes to the layout tree directly.
* `ImageStater` reports an `<img>`'s request state (loading, available,
  broken). `img.complete`, `decode()` and canvas `drawImage` (which throws
  InvalidStateError for broken images) use it.
* `FrameHost` gives access to nested browsing contexts: the frame
  element's `*Window`, document and origin key. Without it,
  `contentWindow`/`contentDocument` are `null` and `window.length` is 0.
  The engine also calls `SetFrameParent(parent, el)` and, for documents
  that inherit or sandbox their origin, `SetOrigin(serialized, key)` on
  each child window.
* `WebSocketURLHost` applies the WebSocket network policy before webapi
  connects: Mixed Content (a ws: URL from an https context, or from an
  about:blank/srcdoc frame of one) and the HSTS upgrade ws: → wss:. On
  error the constructor throws SecurityError, as in Chrome (the host
  logs the warning). Without it, webapi applies the same rules with
  `Host.Loader()`'s HSTS store; worker hosts always do, from the worker's
  URL and its creator's top-level URL.

#### SVG animation (`SVGTimelineHost`)

```go
type SVGTimelineHost interface {
    SVGTimeline() (tl *svg.Timeline, now float64) // tl nil: no timeline
}
```

The engine implements it to expose the document's SMIL timeline
(svg/README.md). `now` is the current value (seconds) of the same clock
the engine passes to `tl.Update`, read at call time. It is called on the
event-loop goroutine, only for nodes of `Host.Document()` (other documents
use the fallback). Bindings (`svg_anim.go`):

* `SVGAnimationElement` (`SVGAnimateElement`, `SVGSetElement`,
  `SVGAnimateTransformElement`, `SVGAnimateMotionElement`):
  `beginElement[At]` / `endElement[At]` → `tl.BeginElementAt` /
  `tl.EndElementAt` (errors ignored, returns undefined);
  `getStartTime()` → `tl.StartTime` (InvalidStateError when `!ok`);
  `getCurrentTime()` → `tl.CurrentTime(now)`; `getSimpleDuration()` →
  `tl.SimpleDuration` (NotSupportedError when `!ok`); `targetElement`;
  `onbegin`/`onend`/`onrepeat` (IDL and content attributes) for
  `beginEvent`/`endEvent`/`repeatEvent`. `SVGMPathElement.href`.
* `SVGSVGElement`: `pauseAnimations()` → `tl.Pause`,
  `unpauseAnimations()` → `tl.Unpause`, `animationsPaused()` →
  `tl.Paused`, `getCurrentTime()` → `tl.CurrentTime`, `setCurrentTime(t)`
  → `tl.SetCurrentTime` (negative → 0). Every `<svg>` of the document
  shares the timeline.
* `SVGAnimatedLength`/`SVGAnimatedString` (and the `transform` stub)
  `.animVal` → `tl.AnimatedValue(el, attr, baseVal)`, i.e. the snapshot of
  the latest `Update`.
* Times are IDL `float`: results are rounded to single precision and
  non-finite arguments throw TypeError.

After a call that changes the timeline (`beginElement*`, `endElement*`,
`pauseAnimations`, `unpauseAnimations`, `setCurrentTime`) webapi calls
`Host.RequestRender()`; the engine must run `tl.Update` on the next frame
(start times and `animVal` reflect the change after that Update).

Events: after each `Update` the engine dispatches every `tl.TakeEvents()`
entry with `Window.DispatchEvent(ev.Target, e)`, where `e` is
`dom.NewEvent(ev.Type, false, false)` (non-bubbling, not cancelable),
`e.Interface = "TimeEvent"` and `e.Detail = &webapi.EventData{Detail:
ev.Detail}`. Script sees a TimeEvent (`detail`, `view` = window,
`initTimeEvent(type, view, detail)`). The `TimeEvent` interface object is
not exposed on the global (as in Chromium, which has none), so it has no
constructor.

Without the extension (or with `tl == nil`) webapi keeps a per-document
fallback: `pauseAnimations`/`unpauseAnimations`/`animationsPaused`/
`setCurrentTime`/`getCurrentTime` round-trip on a clock of
`performance.now()/1000`; `beginElement*`/`endElement*` do nothing,
`getStartTime()` throws InvalidStateError, `getSimpleDuration()` parses
the `dur` attribute (NotSupportedError otherwise) and `animVal` equals
`baseVal`.

#### Web Animations (`AnimationTimelineHost`)

```go
type AnimationTimelineHost interface {
    AnimationTimeline() (tl *anim.Timeline, now time.Duration)
    InvalidateAnimationStyles(nodes []*dom.Node) // nil: every style
}
```

The engine implements it (engine/waapi.go). `AnimationTimeline` returns
the document's `anim.Timeline`, created on demand and installed as
`style.Resolver.Override` exactly as for CSS animations, and `now`, the
current value of the clock passed to `tl.Update`. webapi installs its
script effect source with `tl.SetScriptSource` (anim/README.md) and
reports with `tl.SetScriptRunning` whether script animations need
frames, which `tl.Running()` includes. `InvalidateAnimationStyles` drops
the cached styles of the nodes whose script-animated values changed (and
their descendants) and schedules relayout and repaint. The engine must
also call `Window.UpdateAnimations(NowMS())` before and
`Window.CommitAnimations()` after the rAF callbacks of each rendering
step. Without the extension script animations still run (a 16 ms timer
stands in for frames) but are not rendered and `getAnimations` returns
no CSS animations. webapitest implements it on the virtual clock
(`Env.Frame` plays the engine's part, `Env.AnimUpdate` runs `tl.Update`).

`Host.Layout()` must return an up-to-date `*layout.Tree` (or `nil`).
Geometry APIs call it synchronously. That is a forced layout, as in
browsers. Layout coordinates are document coordinates; webapi subtracts
`Host.Scroll()` for viewport-relative APIs.

### Hooks (Window fields set by the engine)

* `OnScriptInserted func(el *dom.Node)`: a script element that the parser
  did not insert became connected (or got `src`/text while connected) and
  has not "already started". The engine should run "prepare the script
  element" (fetch, then `ExecuteScript`/`ExecuteModule`, then
  `load`/`error`). If the hook is `nil`, webapi runs such scripts itself:
  inline scripts synchronously, external ones fetched with
  `Host.Loader()` on a goroutine and executed from a posted task.
  Detection uses webapi's `dom.Document` observer (childList records for
  insertions; attribute records for `src`).
* `OnImageRequest func(el *dom.Node)`: an `<img>`'s
  `src`/`srcset`/`sizes`/`crossorigin` changed, connected or not
  (`new Image()`). The engine loads the image, makes `Host.ImageFor`
  return it, and dispatches `load`/`error`.
* `OnStylesheetChange func(el *dom.Node)`: a `<link rel=stylesheet>` was
  inserted or its `href`/`rel`/`media` changed.
* `doc.ActivationHook`: if `nil` at `NewWindow`, webapi installs its own:
  links navigate through `Host.Navigate` (fragment-only links do a
  same-document fragment navigation with `hashchange`), labels activate
  their control, and submit/reset buttons are handled by the form
  bindings. The engine installs its own hook, and that one wins.

dom delivers attribute mutation records after the value has changed
(with the old value in the record), so webapi handles attribute-dependent
work (event handler content attributes, script `src`, image requests)
synchronously in its observer.

### Structured clone and history

`history.pushState` serializes the state on the Go side, so the value
handed to `Host.PushState` does not depend on the runtime. Give the same
value back to `PopState`. Platform objects take part in cloning through
`RegisterCloneable`.

`clone.go` is the one structured clone used by `structuredClone`,
`postMessage` (window, frames, ports, workers), BroadcastChannel and
history. Serialization produces a runtime-independent tree that is
deserialized in the receiving realm, possibly on another goroutine. It
handles primitives and wrappers, Date, RegExp, Map/Set, Array/Object,
ArrayBuffer (resizable too) and views, Error types and DOMException, and
registered platform objects (Blob/File, ImageData, ImageBitmap). The
transfer list covers ArrayBuffers (detached), MessagePorts (moved to the
receiver) and ImageBitmaps (closed). Functions, symbols, DOM nodes,
windows and other platform objects throw DataCloneError. Cycles and
shared references are preserved. Depth is capped at 2000 (RangeError);
graphs over 4M values or 512 MiB throw DataCloneError. A value the
receiving realm cannot deserialize fires `messageerror` instead.

### Messaging and workers

`messaging.go`: MessageChannel/MessagePort and BroadcastChannel.
`worker.go`/`worker_scope.go`: dedicated workers. `typeof SharedWorker`
is `"undefined"` and `navigator.serviceWorker` does not exist.

- A port's state is guarded by one package mutex, so entangled ports may
  live in different windows and workers. Each message is delivered by one
  task (source "posted-message") queued with `Window.Post` on the event
  loop that owns the receiving port. A port moved in transit keeps its
  queue, and the queue drains in the new owner once the port is enabled
  (`start()` or setting `onmessage`). A closed window drops its ports'
  messages. A port queue holds at most 65536 messages; later ones are
  dropped.
- BroadcastChannel delivers to same-name channels in other windows and
  workers that share the storage key: origin plus top-level site
  (scheme + eTLD+1; opaque origins only match themselves). Frames under a
  different top-level site do not hear each other.
- `new Worker(url, {type, name, credentials})` gives each worker its own
  `Window` (a `WorkerGlobalScope` with the shared bindings: no document,
  no UI or DOM interfaces), its own js.Runtime, a goroutine and an event
  loop (tasks, timers, microtasks, rAF at 60 Hz). Workers can use fetch,
  XHR (no `responseXML`), WebSocket, importScripts (classic), static and
  dynamic module imports through the module loader, nested workers,
  ports, BroadcastChannel, OffscreenCanvas, crypto and streams.
- The script URL must be same-origin with the creator, a `blob:` URL
  created by the same origin (the worker inherits the creator's origin),
  or a `data:` URL (the worker gets an opaque origin). A cross-origin URL
  throws SecurityError. The script goes through secfetch in same-origin
  mode with redirects checked, and a module worker or any http(s) script
  needs a JavaScript MIME type. Load failures fire a plain `error` event
  at the Worker. An exception the worker does not handle fires an
  ErrorEvent (`error` null) at the Worker. If that event is not canceled,
  the error reaches the creator's global `onerror`, then propagates
  further up through nested workers.
- Limits: `Options.MaxWorkers` (default 16; negative removes `Worker`)
  counts every live worker of a top-level page, frames and nested workers
  included. Workers created beyond it wait, in creation order, for a live
  worker to exit (messages posted to them are kept); at most 16 times
  MaxWorkers can wait, and creating more logs a warning and fires `error`
  at the new Worker. Each worker runtime gets `Options.WorkerMemoryLimit` (default
  256 MiB) and `Options.WorkerTimeLimit` (default none: workers may run
  long loops, and `terminate()` stops them). An event loop holds at most
  100000 queued tasks.
- `terminate()`, `close()` in the worker, and `Window.Close` of the
  creator interrupt the worker runtime (rt.Interrupt, effective within
  milliseconds even in a busy loop), cancel its network context and end
  its goroutine. The engine closes the window on navigation and
  Page.Close, so workers die with their document. `Window.LiveWorkers()`
  reports the count for tests.
- A worker's console messages go to the creator's Host console.

## Network and timer limits

One budget per top-level page (`netbudget.go`), shared by its frames and
the dedicated workers they create:

| Limit | Value |
|---|---|
| requests in flight (fetch, XHR, sendBeacon, FontFace) | 256 per page, 16 per origin; the rest wait in a FIFO queue (no goroutine) |
| queued requests | 4096 per page; beyond, network error |
| buffered bytes (response bodies, request bodies, undelivered WebSocket messages, queued sends) | 512 MiB per page; beyond, network error (fetch/XHR) or backpressure (WebSocket) |
| body limit of one request | an eighth of the free budget, 256 KiB to 50 MiB (netload `MaxBodySize`); a GET/HEAD that outgrows it is retried once with a full-size reservation |
| WebSockets | 200 per page, 30 per host, 1024 per process; beyond, error + close (1006) |
| WebSocket message | 64 MiB (close 1009); read in 64 KiB chunks charged to the budget |
| WebSocket backpressure | reading stops while 16 MiB or 256 messages are undelivered |
| WebSocket send queue | 128 MiB of `bufferedAmount` not yet written; beyond, the socket fails |
| WebSocket handshake head | 256 KiB |

netload buffers whole bodies, so a request reserves its body limit when
it starts and the reservation becomes a charge for the bytes actually
received. Charges for response bodies follow the Go byte slice
(`runtime.AddCleanup`): they are released when no Response, clone,
stream or XHR refers to the bytes any more. When only such charges block
the queue, a garbage collection is forced (at most once a second) before
requests fail. `Window.Close` withdraws the window's queued requests;
the ones in flight are cancelled through its context.

Timers: `RunDueTimers` runs at most 64 callbacks and stops after the one
that ends 8 ms after the pass started; the engine runs other tasks,
rendering, Stop and Close between passes. A repeating timer is re-armed
an interval after its previous deadline but never in the past (missed
ticks are dropped). `Interrupt` (Stop, Close, the unresponsive-page
dialog) also ends the current timer or animation frame pass after the
interrupted callback. Timeouts below 4 ms are clamped to 4 ms from the
fifth nesting level.

## Web Crypto

`subtle*.go`: `crypto.subtle` (SubtleCrypto) and `CryptoKey` on the Go
standard library, installed only in secure contexts (the
`isSecureContext` predicate: https, file:, about:, localhost/loopback);
elsewhere `crypto.subtle` and both interfaces are absent, as in Chrome.

- Algorithms: SHA-1/256/384/512, HMAC, AES-CBC/CTR/GCM (all GCM tag
  lengths, any IV length), AES-KW (RFC 3394), PBKDF2, HKDF, ECDSA and
  ECDH on P-256/384/521 (raw r||s signatures, compressed points accepted),
  Ed25519, X25519, RSASSA-PKCS1-v1_5, RSA-PSS (saltLength 0 included),
  RSA-OAEP (label). Formats raw/spki/pkcs8/jwk per algorithm, plus
  Chromium's `raw-secret`/`raw-public` and `getPublicKey()`. wrapKey and
  unwrapKey with any encrypt/decrypt algorithm or AES-KW, including
  "jwk" (JSON with sorted keys, byte-identical to Chromium).
- Normalization follows WebIDL dictionary order; every error rejects the
  promise (DOMException names and messages modelled on Chromium 156).
  CryptoKey `algorithm`/`usages` are cached per wrapper (spec; Chromium
  returns new objects). CryptoKeys are structured-cloneable.
- Execution, as in Chromium 156: cheap operations settle before the
  method returns; PBKDF2 and inputs over 16 MiB go to a per-window FIFO
  goroutine; RSA key generation and RSA work on keys of 4096 bits or more
  go to a heavy queue (2 goroutines per window, NumCPU/2 process-wide).
  Results come back through `Window.Post`; closing the window drops them
  and stops PBKDF2.
- Bounds: RSA generation 256..8192 bits (multiple of 8, rounded down to a
  multiple of 128 like BoringSSL), exponent 3 or 65537; imported RSA keys
  at most 16384 bits; crypto/rsa refuses keys under 1024 bits
  (OperationError; Chromium accepts them). AES-192 is refused as in
  Chromium. PBKDF2: at most 1e8 iterations, 1 MiB output, 1e9 HMAC
  blocks in total; generated HMAC keys at most 2^20 bits.

## Performance timeline

`perf.go` (User Timing L3, Performance), `perf_timeline.go` (navigation,
resource, observer, legacy timing), `perf_net.go` (network timing):

- `performance.mark/measure` follow User Timing L3 and Chromium 156:
  detail cloning, legacy timing names, error names. Each list holds at
  most 50000 entries. `getEntries*` return one wrapper per entry, sorted
  by startTime. `toJSON()` returns `{timeOrigin, timing, navigation}`.
- PerformanceNavigationTiming: one entry with Chromium's attribute set and
  toJSON key order. `performance.timing` and `performance.navigation` use
  the same data. Optional host extension `NavigationTimingHost`
  (`NavigationTiming() (NavigationTiming, bool)`) provides the document
  fetch times, which use the Host clock. An earlier `Start` becomes
  timeOrigin. `FireLifecycle` records the DOM milestones; domInteractive is
  set at DOMContentLoaded. Without the host, fetch times fall back to
  timeOrigin.
- PerformanceResourceTiming:
  - fetch() and XHR record their own entries (`timedFetch`, `NetTimer`).
  - The engine reports its resources with `Window.AddResourceTiming(ResourceTiming)`
    (times relative to timeOrigin, Host clock). It is safe on the window
    goroutine only; use `Post` from other goroutines.
  - The Timing-Allow-Origin check (`*` or the serialized origin, applied
    over every URL in URLList unless `CORSSameOrigin` is set) zeroes the
    detail attributes of cross-origin entries.
  - The buffer holds 250 entries by default, with a secondary buffer of
    1000, `resourcetimingbufferfull`, `setResourceTimingBufferSize` and
    `clearResourceTimings`.
- `NetTimer` (exported for the engine) records DNS, connect, TLS and first
  byte per redirect hop through `httptrace` on the request context.
  `Finish(resp)` fills the body sizes and status. `OnFinish(fn)` is called
  once.
- PerformanceObserver: `observe({entryTypes}|{type, buffered})`,
  `takeRecords`, `disconnect`, and a frozen `supportedEntryTypes` (mark,
  measure, navigation, resource). Callbacks run as one queued task,
  "performance-timeline", per batch. `droppedEntriesCount` is passed on the
  first call after a buffered observe. Workers get the observer, User
  Timing and resource timing; navigation and legacy timing are
  window-only.

## Streams

WHATWG Streams as Go host classes (no JS polyfill); one `streamsRT` per
window (`w.streams()`) holds the classes and the original
`%Promise.prototype.then%`, captured at install time.

- `streams.go`: promise helpers (upon/then/markHandled, microtask),
  queue-with-sizes, queuing strategies, binary helpers (views, transfer via
  `DetachArrayBuffer`, no per-byte copies). `streams_readable.go`:
  ReadableStream, default controller and reader, tee, async iteration,
  `ReadableStream.from`. `streams_byte.go`: byte streams, BYOB reader
  (`read(view, {min})`), BYOB request, byte tee. `streams_pipe.go`:
  pipeTo/pipeThrough (Chromium PipeToEngine ordering). `streams_writable.go`,
  `streams_transform.go` (also `goTransformer` for Go-backed transforms and
  `pump` for bounded output), `streams_text.go` (TextEncoderStream,
  TextDecoderStream), `compression.go` (Compression/DecompressionStream:
  gzip, deflate, deflate-raw; inflation runs on an `iter.Pull` coroutine,
  64 KiB output chunks, truncation and trailing data are TypeErrors).
- `streams_fetch.go`: `Response.body`/`Request.body` (a byte stream over the
  buffered body, same object on every get), `bodyUsed` = disturbed, locked
  or disturbed bodies reject, `new Response(stream)`,
  `new Request(url, {body: stream, duplex: "half"})`, clone tees,
  `Blob.prototype.stream`. Hooks into network_fetch.go are small calls
  (`bodyUnusable`, `bodyStreamValue`, `streamBodyArg`, `consumeStreamBody`,
  `cloneBody`, `fetchStreamBody`).
- Untrusted input: queues are capped at 2^18 chunks (RangeError, the
  stream errors) and pending read/write requests at 2^18 (the extra
  request rejects); long chains run through microtasks, not recursion.
- Tests: streams_test.go, zz_streams_probe_test.go; oracle cases
  js/streams-ordering, js/streams-pipe-ordering, js/compression-streams,
  js/streams-fetch-body, js/text-encoding-streams.

## Web Locks

`locks.go`: `navigator.locks` (LockManager, Lock), present only in secure
contexts and only on windows.

- One manager per origin, shared by every window in the process and
  protected by a mutex. Grants reach each window through `Post`. A client
  is a window; `query().clientId` is a per-window UUID.
- exclusive/shared modes, ifAvailable, steal (the stolen request rejects
  with AbortError), signal (rejects with the abort reason), query(). The
  option errors and their order match Chromium. Names starting with "-"
  give NotSupportedError.
- `Window.Close` (`w.ctx` canceled) releases the window's held locks and
  drops its pending requests, so other windows' requests are granted.
- At most 1000 pending requests per client (QuotaExceededError).

## IndexedDB and StorageManager

`idb.go` (factory, requests, connections, transactions, StorageManager),
`idb_store.go` (IDBObjectStore, IDBIndex, IDBCursor, IDBKeyRange,
IDBRecord), `idb_value.go` (value format, key conversion, key paths). The
backend (storage, scheduling, versionchange protocol) is
`profile/idb`; see its package doc.

- IndexedDB 3.0 plus `getAllRecords()` and the IDBGetAllOptions form of
  `getAll`/`getAllKeys` (as in Chrome). Present in windows and dedicated
  workers.
- Storage buckets: `StorageBucket` (IndexedDB backend, estimate, persist)
  comes from the host through the optional `StorageBucketHost`
  (`StorageBucket() StorageBucket`, nil = no storage). Hosts without it
  get in-memory buckets per top-level window and storage key (origin +
  top-level site). Dedicated workers get their creator's bucket
  (`workerConfig.bucket`); opaque origins get none, and `open`,
  `deleteDatabase` throw (`databases()` rejects) SecurityError.
- Values: the structured clone (clone.go) serialized to a stable byte
  format ("BGV1", `encodeSval`/`decodeSval`, bounded depth and size).
  Blob/File bytes are copied into the record. Host objects other than
  Blob/File (CryptoKey, ImageData, ImageBitmap, ports) are not storable:
  DataCloneError. Key paths are evaluated on the clone, own data
  properties only (plus Array/String length, Blob size/type, File
  name/lastModified).
- Execution model: one request per task (execute, then dispatch success or
  error with the transaction active), tasks posted through `Post` so the
  microtask checkpoint runs after each listener. "Cleanup Indexed Database
  transactions" runs at the end of `PerformMicrotaskCheckpoint`: a
  transaction is inactive after the task that created it and auto-commits
  once inactive with no pending requests (state committing: `abort()`
  then throws). A listener exception aborts the transaction (except after
  `commit()`); uncanceled error events bubble request → transaction →
  database and abort. Metadata changes in an upgrade are visible
  immediately and applied to the backend in request order (a unique index
  that cannot be built aborts the transaction when its turn comes, with
  earlier requests succeeding, as in Chrome).
- Names (databases, stores, indexes) keep lone surrogates (WTF-8 in Go).
- `Window.Close` closes connections, aborts unfinished transactions and
  completes pending open requests in the backend (`idbAgent`), so other
  windows are never blocked by a closed one.
- `navigator.storage` (StorageManager): `estimate()` ({quota, usage,
  usageDetails}), `persisted()`, `persist()` (windows only); secure
  contexts only. No `getDirectory()` (no OPFS).
- Tests: idb_test.go; profile/idb tests; WPT `IndexedDB/` via cmd/wpt;
  oracle cases js/indexeddb-upgrade-order, js/indexeddb-txn-order,
  js/indexeddb-keys-cursors, js/indexeddb-errors,
  js/indexeddb-storage-shape.

## CSS Custom Highlight API

`highlight.go`: Highlight (setlike over AbstractRange, priority, type),
HighlightRegistry (maplike, plus `highlightsFromPoint(x, y)`) and the
`CSS.highlights` accessor. The registry is per document.

- For painting: `Window.Highlights() []CustomHighlight` returns the
  registered highlights in registration order (name, priority, type, and
  the ranges as `HighlightRange` dom boundary points; ranges in other
  documents and collapsed ranges are included, so the caller filters).
  Call it on the event-loop goroutine. `Window.HighlightsGeneration()` changes
  whenever a registry, a Highlight or its priority/type changes, and the
  change requests a render. Range mutation is not tracked; layout must
  re-resolve ranges each paint.
- Bounds: 2^18 ranges per Highlight and 10000 registry names
  (QuotaExceededError).

## ARIA reflection

`aria.go`: ARIAMixin on Element and ElementInternals: `role` and every
`aria*` nullable string property, as in Chromium 156 (see
testdata/oracle/js/aria-reflection), plus the element references:
`ariaActiveDescendantElement` and the `aria{Actions,Controls,DescribedBy,
Details,ErrorMessage,FlowTo,LabelledBy}Elements` lists. An explicitly set
element is kept until the content attribute changes (the setter writes "").
Getters apply the shadow-including ancestor rule. Lists are cached frozen
arrays and skip duplicates. `ariaNotify()` does nothing (no
accessibility tree).

## Web Animations

`waapi*.go`: `Animation` (EventTarget: `id`, `effect`, `timeline`,
`startTime`, `currentTime`, `playbackRate`, `playState`, `replaceState`,
`pending`, `ready`/`finished` promises, `onfinish`/`oncancel`/`onremove`,
`play`/`pause`/`reverse`/`cancel`/`finish`/`updatePlaybackRate`/
`persist`/`commitStyles`), `AnimationEffect`/`KeyframeEffect`
(constructor and copy constructor, `getKeyframes`/`setKeyframes` in the
array and property-indexed forms, `getTiming`/`getComputedTiming`/
`updateTiming`, `target`, `pseudoElement`, `composite`),
`AnimationTimeline`/`DocumentTimeline` (`originTime`),
`AnimationPlaybackEvent`, `CSSAnimation`/`CSSTransition`,
`Element.animate`/`getAnimations({subtree})`, `document.timeline`,
`document.getAnimations()` and `ShadowRoot.getAnimations()`.

The timing model follows Web Animations Level 1 (waapi_timing.go,
waapi_anim.go): hold and start times, pending play/pause tasks run by
`CommitAnimations` at the frame's timeline time, the finished
notification steps (microtask, or synchronous for `finish()`), promise
replacement, AbortError rejections marked handled, the pending animation
event queue sorted by scheduled time, and the removal of replaced
fill animations. Timeline times use the `performance.now()` timebase and
stay constant within a frame while animations run. Script effects are
handed to the document's `anim.Timeline` (composited after CSS
transitions and animations, in creation order), so layout, paint and
`getComputedStyle` see them. CSS animations and transitions are exposed
as `CSSAnimation`/`CSSTransition` objects (stable identity, timing,
keyframes, composite order transitions, animations, script animations)
read from `anim.Timeline.CSSAnimations`. Bounds: 1000 keyframes per
effect, 512 properties per keyframe, 20000 tracked animations, 10000
queued events.

## Navigator identity and cross-origin isolation

- `navigator.userAgent` defaults to `netload.DefaultUserAgent`, Firefox's
  UA for the host OS followed by an `Ombrine/<major.minor>` product token
  (netload/clienthints.go, netload/uaidentity.go): no `Sec-CH-UA*` client
  hints, no `navigator.userAgentData`, no `window.chrome`, empty
  `navigator.vendor`, `productSub` `"20100101"`, and Gecko's
  `navigator.oscpu`. With a Chromium-format UA (the explicit Chrome and
  Edge identities, or a custom `"Chrome/"` string), `navigator.vendor` is
  `"Google Inc."`, `navigator.oscpu` is absent, and `Sec-CH-UA*` /
  `navigator.userAgentData` are enabled.
- `navigator.userAgentData` (uadata.go, `NavigatorUAData`): secure
  contexts and Chromium-format UAs only; `brands` (frozen, same object on
  every get) and `platform` follow `UAProfile` (`netload.UABrands`/
  `UAPlatform` for custom Chrome strings, `Google Chrome` / `Microsoft Edge`
  for the explicit identities);
  `getHighEntropyValues` answers architecture, bitness, formFactors,
  fullVersionList, model, platformVersion (empty), uaFullVersion and
  wow64; `toJSON`.
- `crypto.randomUUID` is `[SecureContext]` like `crypto.subtle`.
- isolation.go: documents are never cross-origin isolated (no COOP/COEP),
  so the `SharedArrayBuffer` global is removed, as in a non-isolated
  Chromium page (`crossOriginIsolated` is false). js has no `Atomics`
  (requested in js/TODO.md).

## Shadow DOM and custom elements

- `shadow.go`: ShadowRoot (mode, host, delegatesFocus, slotAssignment,
  clonable, serializable, innerHTML, getHTML/setHTMLUnsafe, activeElement,
  styleSheets, adoptedStyleSheets → `style.Resolver.SetAdoptedSheets`),
  `Element.attachShadow/shadowRoot/assignedSlot/getHTML/setHTMLUnsafe`,
  `Node.getRootNode({composed})`, `HTMLSlotElement.assignedNodes/
  assignedElements({flatten})/assign()`, `Document.parseHTMLUnsafe`, and
  `slotchange` (dom signals the slot through `Document.OnSlotChange`, the
  event fires in a microtask).
- `customelements.go`: `customElements` (define/get/getName/whenDefined/
  upgrade), upgrades in shadow-including tree order, lifecycle callbacks
  queued on per-element reaction queues. Every binding call (`wrapFn`) is a
  `[CEReactions]` scope once a definition exists: it pushes an element
  queue and runs its reactions when the call returns; reactions queued
  outside a binding call go to the backup queue (a microtask). The HTML
  parser runs constructors synchronously for defined elements through
  `dom.ParserCustomElementHooks`. HTMLElement and every HTML*Element class
  have an [HTMLConstructor] (`htmlElementCtor`) so `class X extends
  HTMLElement` and customized built-ins (`extends HTMLButtonElement`,
  `{extends:'button'}`, `is=`) work. ElementInternals: form-associated
  custom elements (setFormValue → form entry list, formAssociatedCallback,
  formResetCallback, setValidity/checkValidity, labels, form), `states`
  (CustomStateSet → `:state()`), `shadowRoot`.
- Per-window CE state lives in the registry host object
  (`w.customElements.Host().(*ceRegistry)`); per-element state in
  `dom.Node.CEExtra()`.

## Internal binding layer

`binding.go` is a small declarative layer over `js.DefineClass`:

```go
cl := w.DefineClass("Foo", "EventTarget", ctor, 0) // global constructor, brand checks
cl.Method("bar", 1, func(c *Call) js.Value { h := HostAs[*foo](c); return Str(h.name) })
cl.Prop("name", getter, setter).Const("X", 1).Handlers("load", "error")
cl.Reflect("title", "hidden:bool", "tabIndex:long", "href:url", "dir:enum:ltr|rtl|auto::")
```

Methods check `this` (TypeError "Illegal invocation"). Go panics are
recovered and turned into JS errors. `c.Check(err)` turns a
`dom.DOMException` into a DOMException object (or `TypeErr`/`RangeErr`
into native errors). Node wrappers are cached in `dom.Node.Wrapper`, so
identity holds. Collections, `style`, `dataset` and Storage are exotic
objects (`js.NewExoticObject`).

## Tests

`webapitest` is a fake host with a real DOM, style and layout, a virtual
clock (`Env.Advance`), a task queue (`Env.RunTasks`, `Env.Wait` for
network tests), console capture and in-memory storage. Tests are
JavaScript snippets (`env.Expect(expr, want)`).
