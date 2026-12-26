# webapi TODO

## Bugs and API gaps found in other packages (worked around in webapi)

3. **css: rule declarations cannot be changed in place.** The compiled
   declarations are private (`StyleRule.parsed`, `css/stylesheet.go:108`).
   CSSOM writes (`rule.style.x = ...`, `selectorText = ...`) re-parse the
   rule with `css.ParseRule` and swap it into the parent list. An exported
   `(*StyleRule).SetDecls([]Declaration)` would be cheaper.
4. **style: no mapping from a sheet to its owner node.** `Resolver.Sheets()`
   drops the `<style>`/`<link>` association, and links without a loaded
   sheet are skipped. `document.styleSheets` rebuilds the mapping with a
   heuristic (`documentSheets` in `cssom.go`). An exported
   `Resolver.SheetFor(n *dom.Node) *css.Stylesheet` would fix it.
5. **xml: no serializer is exported.** webapi has its own XML serializer in
   `parser.go` (`XMLSerializer`, `innerHTML` for XML documents).
6. (done) Bytes cross the JS boundary through the js binary API
   (`js/binary.go`): canvas ImageData, TextEncoder/TextDecoder, Blob/File/
   FileReader, fetch/XHR bodies, WebSocket messages, crypto.getRandomValues
   and structuredClone (with ArrayBuffer `transfer` for structuredClone and
   postMessage) no longer go through chunked JS helpers. getImageData on a
   1000x1000 canvas went from ~1.1 s to a few ms
   (`BenchmarkGetImageData1000`).
7. (done) Shadow DOM and custom elements are implemented (shadow.go,
   customelements.go).
8. **dom: date/time sanitization and `email multiple` are missing**
   (`dom/forms.go`). Range min/max/step is done in dom now.
9. **canvas: `Encode` accepts `image/jpg` as JPEG** (browsers fall back to
   PNG).
10. (done) The cross-window membrane (`frames.go`) proxies constructors
    with `rt.NewConstructor` and constructs in the owning runtime
    (`ConstructWithNewTarget`), so `new otherWindow.CustomEvent(...)` works;
    the proxy's `prototype` is read lazily through the membrane. Remaining
    difference: the membrane rewraps DOM objects (nodes, events) in the
    caller's realm, so `new otherWindow.CustomEvent('x') instanceof Event`
    is true here and `instanceof otherWindow.Event` false (Chromium: the
    reverse).

11. **css/style: inline styles set through CSSOM are re-parsed from their
    serialization, which is lossy for colors.** The specified-value
    serialization that CSSOM requires turns `hsl(180 0% 50%)` and
    `hsl(0 0% 50%)` into the same `rgb(128, 128, 128)`, but inside
    `color-mix()` or relative colors the hue still matters (CSS Color 4
    powerless/missing rules). `cssom.go` writes `b.CssText()` to the style
    attribute, and `style.Resolver.inlineDecls` caches the parsed
    declarations by attribute text, so a second value with the same
    serialization reuses the first one's declarations (about 20 subtests in
    css/css-color/parsing/color-computed-powerless.html). css keeps a small
    text -> declarations map of the latest `CssText()` results
    (`lookupSerializedDecls`, used by `css.ParseDeclarations`), but the
    resolver's own text cache sits in front of it. Fix: let the resolver
    use the CSSOM block's declarations for the element (for example a
    `Resolver.SetInlineDecls(n, decls)` hook called from the OnChange
    handler), or drop the resolver cache entry when the CSSOM writes.

12. (done: getComputedStyle now lays out first when styles use container
    queries, cssom.go computedStyle) **style/layout: container query units
    in getComputedStyle used the previous layout's container size.** css/css-color/parsing/
    color-computed-*.html set `#container { width: 1000px }`, test
    `calc(... sign(2cqw - 10px) ...)`, then set `width: 100px` and test
    again; the second batch still sees the 1000px container (12 subtests).
    getComputedStyle needs a layout pass for the container before the
    style of cq-unit dependents is computed.

## Requests for netload

- A `DestWorker`/`DestSharedWorker` destination for worker script
  fetches (Sec-Fetch-Dest: worker, CSP worker-src). webapi uses
  DestScript for now.

## Requests for the engine

- Provide the canvas bitmap to the layout resource provider through
  `Window.CanvasBitmap` (webapitest does so via `SetCanvasSource`).

## Known gaps in webapi

- WebAssembly JS API (wasm.go, wasm_classes.go, wasm_stream.go; 2026-12-23):
  open items. (1) CSP: enforced through CSPHost (csp.go; windows and
  workers); audio worklet realms have no CSP list yet. (2) compile/instantiate/streaming compile on
  a goroutine (compileLater: at most min(4, GOMAXPROCS/2) at a time,
  512 MiB of pending bytes per realm); the Module constructor and
  validate() are synchronous, as specified. (3) History state, IndexedDB and
  Notification data serialize "for storage" (serializeForStorage,
  cloneDirectForStorage): a WebAssembly.Module there throws
  DataCloneError. (4) Not
  implemented: WebAssembly.Function and the type() reflection methods
  (Chromium has neither without flags), JS string builtins and
  importedStringConstants (compile options; Chromium has them), JSPI,
  ESM integration. Exception handling, GC values, v128/exnref TypeErrors,
  table64/memory64 descriptors follow V8 15.6 (wasm_refs.go, 2026-12-24).
  (5) An exported function of another same-origin
  window imported into this realm is called through JS (one store per
  realm), not directly.

- Window operations called with another window as `this`
  (binding.go forwardWindow): a same-origin Window runs the operation on
  that Window; a cross-origin one still throws TypeError (Illegal
  invocation) where WebIDL's security check would throw SecurityError.
  Unbranded globals made with w.Func (createImageBitmap) ignore `this`.

- Script run from a mutation record in the middle of a DOM operation (from dom, security review P1-6):
  `onMutation` runs a not-yet-run inline `<script>` from the childList record of the *removal* of one
  of its children (`maybeRunScript` on any childList record of the script), i.e. inside the removal
  half of a node move. dom now re-validates the insertion afterwards (Chromium's
  RecheckNodeInsertionStructuralPrereq; the move is abandoned or throws), so the tree can no longer
  become cyclic, but the script still observes a half-done operation. Chromium only prepares a script
  from children-changed on child *insertion*, and runs it after the outermost DOM operation; consider
  restricting `maybeRunScript` to records with added nodes and deferring it until the dom call returns.

- WindowProxy identity: proxies are cached per target Window
  (frames.go windowValue), not per browsing context, so
  `iframe.contentWindow` (and `frames[i]`) is a different object after
  the frame navigates; the HTML spec (and Chromium) keep one WindowProxy
  per browsing context. Oracle: dom/iframe-windowproxy-identity (XFAIL).
- document.open()ed parsers (document.go documentOpen): parser-blocking
  scripts are fetched synchronously (domhooks.go runParserScriptElement,
  the engine parser's model), so document.write() returns only after
  they ran (browsers return early and run them later; order is the
  same). `defer` scripts run like `async` ones instead of at the end,
  and a document.write() from a script run by that parser appends at
  the end of the input instead of at the insertion point.
- No `storage` event. No SharedWorker or service workers (deliberately
  absent: `typeof SharedWorker === "undefined"`, no
  `navigator.serviceWorker`).
- Back/forward cache and workers: script cannot be suspended mid-task
  (Chromium pauses frozen workers with a V8 interrupt). A frozen page's
  worker parks at its next task boundary or inside its next network call
  (freezeGate); one still running script 100 ms after the freeze gets the
  page evicted (bfcache.go). A js Runtime pause hook would let a long
  task be frozen in place instead.
- Workers: the script is fetched with destination "script", because
  netload has no "worker" destination (see Requests for netload).
  WebSocket in a worker applies webapi's own Mixed Content / HSTS check
  (`wsPolicy`), not the engine's hook. rAF in workers runs at a fixed
  60 Hz. Worker console output goes to the creator's console without a
  worker prefix. No `MessagePort` close event (a recent addition).
  `Worker` options: `credentials` only affects module workers, as
  specified. Error events for nested workers do not carry the inner
  worker's script URL as the source.
- Structured clone: a Proxy is cloned through its traps (no `IsProxy`
  in js, see js/TODO.md); Chromium throws DataCloneError for proxies.
- Custom elements: no scoped registries (`new CustomElementRegistry()`),
  no `connectedMoveCallback`/`moveBefore`, no `formStateRestoreCallback`
  (no session history restore) and no `formDisabledCallback` (disabled
  state changes are not observed). ElementInternals ARIA properties are
  stored but not exposed to accessibility. Elements created in other
  documents (DOMParser, `document.implementation`) are never upgraded,
  as in the spec without a browsing context.
- Microtask checkpoints between listeners: events dispatched from a
  Window.Post task (MessagePort, XHR, WebSocket, IndexedDB, ...) run the
  checkpoint once after the whole dispatch, because the task wrapper keeps
  w.depth > 0. Per HTML "clean up after running a callback" it runs after
  each listener (JS stack empty), so a promise job queued by a `message`
  listener still sees `window.event` in Chromium and runs before the next
  listener. Engine-dispatched events (DispatchEvent at depth 0) are right.
- ShadowRoot has no `onslotchange` handler property (use addEventListener)
  and no `fullscreenElement`/`pointerLockElement`.
- Selection: a single range (dom.Selection). The engine renders it and
  copies it. `Selection.modify` is a no-op, `execCommand` implements
  copy/cut (clipboard.go) and, through EditCommandHost (editcmd.go, the
  engine), insertText/insertHTML/delete/forwardDelete/undo/redo
  (queryCommandEnabled('undo'/'redo') asks EditCommandQuerier); the other editing
  commands and `designMode` are stubs,
  and selections inside text controls are not reflected in
  `getSelection()`.
- Frames: WindowProxy objects for other windows are per-runtime proxies.
  Same-origin access goes through a membrane (frames.go): functions and
  objects are forwarded, DOM nodes are wrapped by the accessing window, and
  identity holds per accessing window only (`frames[0].Object !==
  Object`, as in browsers). Cross-origin access allows only the
  cross-origin properties. Exceptions are copied as values. `storage`
  events still don't cross windows.
- window.open / window.opener (winproxy.go, engine/popup.go): windows of
  other pages (the popup tab, the opener) are always seen through a
  cross-origin WindowProxy, even when same-origin. Leftovers: no
  `popup.document` or other same-origin access (only Location reads from
  the host's snapshot); `length` is 0 and `frames[i]` undefined for them;
  `window.name` is not set to the window.open target name; `noreferrer`
  severs the opener but the first request still carries the Referer;
  `window.opener = null` only shadows the property (the relationship
  stays); `opener.location = ...` is ignored when the opener is a frame;
  `window.closed` of the closing window itself stays false until its
  page closes.
- `innerText` (innertext.go) follows the rendered-text collection steps
  over computed styles, not layout boxes: white space is collapsed per
  formatting context (no line-wrapping knowledge, no bidi, no
  `::first-letter`/`::before` content, no CSS-generated text), and
  `text-transform: capitalize` uses a simple word-boundary rule.
- The CSSOM has no `CSSStyleValue`/Typed OM, no `CSSCounterStyleRule` and
  no `CSSFontFeatureValuesRule`. Constructed sheets passed to
  `adoptedStyleSheets` go through `Resolver.SetExtraSheets`.
- `getComputedStyle` resolved values (cssom_used.go): width/height,
  margins, paddings, insets and grid-template-columns/rows use layout.
  Without a layout box accessor the margins/paddings are rederived from
  `BorderBox`/`ContentBox` and `layout.Box` (`W`, `H`, `Parent`, `Style`)
  plus percentage resolution: auto margins are exact in block flow,
  single-line flex containers and for abspos boxes only; grid track sizes
  need `GridTracks` from layout (layout/TODO.md "Requests from webapi"),
  the fallback only handles empty grids with px/%/fr explicit tracks
  (oracle case css/grid-template-resolved-content). Positions of
  transformed boxes are approximate.
- IntersectionObserver ignores clipping by scroll containers between the
  target and the root, and rootMargin applies to the root only.
- Web Animations gaps: `composite: add/accumulate` composite like
  `replace`; custom properties in keyframes are reported but not
  animated; effects with a `pseudoElement` are not rendered;
  `iterationComposite`, scroll/view timelines and `rangeStart/End` are
  missing; the playback methods and setters of `CSSAnimation`/
  `CSSTransition` objects do nothing (the CSS animation keeps running);
  script-animated inherited values can start transitions on descendants;
  Blink computes times in seconds (tiny float differences such as
  300.00000000000006, and its sampling accuracy for cubic-bezier easing
  depends on the duration) while we compute in milliseconds.
- `document.fonts`/`FontFace` are inert (fonts come from `@font-face` via
  the engine).
- Networking: fetch() bodies stream from the network (fetch_live.go,
  netload `Request.Live`); XMLHttpRequest, sendBeacon and FontFace still
  buffer whole bodies (XHR progress events fire from the buffered body),
  and a stream request body is read fully before the request is sent.
  EventSource (eventsource.go): no resource timing entry, blob: URLs are not supported,
  no reconnection backoff beyond the retry time (minimum 200 ms). A
  fetch() body nobody reads keeps its connection and scheduler slot until
  the Response is garbage-collected (as in Chromium), which can hold up
  later requests to that host (netMaxPerHost). No preflight cache (SRI is checked: sri.go), and `keepalive` is
  ignored. CORS after a cross-origin redirect uses the document origin
  instead of `null`. XHR upload progress is simulated. Sync XHR and module
  loading (`import`, `<script type=module src>` via the module loader)
  block the event loop while fetching. WebSocket has no extensions.
- Streams (streams*.go, compression.go): streams cannot be transferred or
  structured-cloned (postMessage with a ReadableStream/WritableStream/
  TransformStream in the transfer list gives DataCloneError). pipeTo
  microtask timing follows Chromium's PipeToEngine, not the reference
  implementation (both are allowed; js/streams-pipe-ordering pins the
  Chromium order). Chromium 156 has no `ReadableStream.from`, so it has no
  oracle case. CompressionStream output bytes come from compress/flate and
  differ from zlib's (round trips and lengths match, the bytes do not).
  DecompressionStream inflates lazily: once 16 output chunks (64 KiB each)
  are unread it waits for the reader, so the writer's promise stays
  pending. Caps: 2^18 queued chunks per queue (RangeError, the stream
  errors), 2^18 pending read/write requests (the extra request rejects
  with RangeError), MaxBlobSize for body consumers reading a stream. Uses `%Promise.prototype.then%` via rt.Call
  (one SpeciesConstructor lookup per reaction; see js/TODO.md request).
- Forms: file inputs get files only from Go (`SetInputFiles`: the agent
  API, the engine's file chooser and drops; `FileChooserHost` for
  showPicker); DataTransfer has file items (`DragData.SetFiles`/
  `SetHasFiles`, `items.add(file)`, files/getAsFile only outside protected
  mode); type changes keep the selection,
  image-button coordinates are (0,0), validation has no UI, and changing
  an input's `type` does not carry the value across value modes. Media
  elements cannot play: `play()` rejects with NotSupportedError.
- Canvas: no `transferControlToOffscreen`/`captureStream`, video frames draw
  nothing, and `premultiplyAlpha`/`colorSpaceConversion` are ignored.
- `<dialog>` has no top layer or inertness.
- Web Crypto (subtle*.go). Implemented beyond Level 2: the Modern
  Algorithms draft's SHA3-256/384/512, cSHAKE128/256, KMAC128/256,
  ML-KEM-768/1024, ML-DSA-44/65/87, the hybrid KEMs MLKEM768-P256,
  MLKEM768-X25519 and MLKEM1024-P384, encapsulate*/decapsulate*,
  getPublicKey, `SubtleCrypto.supports()` and the raw-* formats; AES
  accepts 192-bit keys (Chromium refuses them, the spec and WPT do not).
  **Decided (2026-12-23): Go standard library only for now.** These stay
  NotSupportedError like unknown names (the standard library lacks the
  primitive; no hand-written crypto, no x/crypto):
  ML-KEM-512, SLH-DSA (all parameter sets), ChaCha20-Poly1305 (crypto/hpke
  has it but keeps it private), AES-OCB, Argon2d/Argon2i/Argon2id,
  TurboSHAKE128/256 and KangarooTwelve (KT128/KT256; 12-round Keccak is
  not exposed), Ed448 and X448. They account for most of the remaining
  WebCryptoAPI WPT failures. Other gaps: ML-KEM/ML-DSA PKCS#8 keys in the
  expanded or "both" encodings are refused with NotSupportedError (the
  standard library exposes no expanded keys to compare); KMAC and cSHAKE
  lengths must be whole bytes (NotSupportedError otherwise) and outputs
  are capped at 16 MiB. RSA keys under 1024 bits fail with
  OperationError (crypto/rsa; a `//go:debug rsa1024min=0` in the main
  package would lift it). RSA key generation cannot be interrupted once
  started (dropped results only). RSA-PSS with saltLength 0 uses a blinded
  math/big private operation (not constant time). CryptoKey
  `algorithm`/`usages` return cached objects (spec) where Chromium returns
  fresh ones. Outside subtle*.go (globals.go): `crypto.randomUUID` is not
  [SecureContext]-gated, `Crypto.prototype.subtle` comes after
  `randomUUID`, `getRandomValues` throws a plain QuotaExceededError
  DOMException where WPT now expects the QuotaExceededError interface,
  Crypto's operations are not enumerable, and `crypto` is not an own
  property of the global (idlharness). WebIDL operations defined with
  `js.Class.Method` are non-enumerable everywhere (subtle.go redefines
  its own). WPT algorithm-discards-context fails because a new iframe's
  `contentDocument.body` is null (frames).
- Performance timeline (perf*.go):
  - No frame navigation timing: iframes get the fallback entry, with
    fetch times at timeOrigin. The engine passes NavigationTimingHost data
    only for top-level documents.
  - domInteractive is stamped at DOMContentLoaded, not when parsing ends.
  - `serverTiming` is always empty (Server-Timing is not parsed).
  - Rendering entries (perf_render.go) are approximations, see the file
    comment: paint/LCP/layout-shift come from bounded "render walks" in
    UpdateRenderingObservers (at most 300 per document, 50 ms apart after
    FCP; time-throttled walks stop 30 s after the time origin, so late
    image-load shifts can be missed); first-paint is reported with FCP
    (background-only paints are not detected); LCP ignores background
    images, video posters and image intrinsic-size scaling, and uses the
    nearest non-inline element as the text element; event durations end
    at the end of dispatch, not at the next paint; long tasks time each
    outermost JS entry (with its microtask checkpoint), not the whole
    engine task (style/layout excluded). No element timing,
    long-animation-frame, visibility-state or soft-navigation entries,
    and no `performance.eventCounts`. Workers list mark, measure and
    resource only.
  - Engine resource entries: `@import` sheets report initiatorType "link"
    (Chromium: "css"), the favicon is not reported (Chromium reports it as
    "other"), `renderBlockingStatus` is always "non-blocking", and memory
    cache hits are not marked `deliveryType: "cache"`.
  - A sync XHR's entry is added when its task completes, not before
    `send()` returns. `navigationId` is always 1 (Chromium: a per-process
    counter).
- Web Locks (locks.go): `navigator.locks` is absent in workers (the
  manager supports any client with a Post; the WorkerNavigator getter
  needs wiring). Locks are keyed by origin only (no storage
  partitioning by top-level site).
- CSS highlights: `highlightsFromPoint` ignores shadow roots
  (`options.shadowRoots`) and uses Range.getClientRects, so it has the
  precision of the range geometry code. `::highlight()` painting needs
  layout and css (see layout/TODO.md and css/TODO.md).
- ARIA: ElementInternals ARIA values and element references are stored
  but not used as default semantics (no accessibility tree).
  `ariaNotify` does nothing.

## Requests from svg

SMIL animation DOM APIs (contract: svg/README.md): **done** in
`svg_anim.go` on top of the optional host extension `SVGTimelineHost`
(host.go, documented in README.md "SVG animation"; the engine implements
it in engine/smil.go). Done: `SVGAnimationElement` + `SVGAnimateElement`,
`SVGSetElement`, `SVGAnimateTransformElement`, `SVGAnimateMotionElement`,
`SVGMPathElement` (wrap.go tables); begin/end/getStartTime/getCurrentTime/
getSimpleDuration, `targetElement`, `onbegin`/`onend`/`onrepeat` (IDL and
content attributes → beginEvent/endEvent/repeatEvent); `SVGSVGElement`
pause/unpause/animationsPaused/getCurrentTime/setCurrentTime (with a
per-document fallback without a host timeline); hidden `TimeEvent` class
(view, detail, initTimeEvent; not on the global, like Chromium);
`animVal` of SVGAnimatedLength/String via `tl.AnimatedValue`. Tests:
svg_anim_test.go; oracle case svg/smil-dom-api.

Remaining:
* SVGTests (`requiredExtensions`, `systemLanguage` SVGStringList) on
  SVGAnimationElement/SVGGraphicsElement are not implemented.
* There is no SVGAnimatedNumber/Enumeration/Rect (viewBox)/
  PreserveAspectRatio binding: those `animVal`s do not exist or are string
  stubs. The xlink:href form of `href` has a static animVal.
* SVGTransform/SVGTransformList/SVGAnimatedTransformList (`transform`,
  `gradientTransform`, `patternTransform`) and SVGSVGElement.createSVG*
  are done in svg_transform.go: the list is a lazily re-parsed cache of
  the content attribute and every API mutation writes the serialized list
  back (Blink's 6-significant-digit number format), so the renderer only
  ever reads the attribute. animVal follows the SMIL animated value and
  is read-only. SVGMatrix is still an alias of DOMMatrix (no
  InvalidStateError from inverse()). Left: SVGAngle/createSVGAngle, the
  SVGLength from createSVGLength is detached only (em/ex/% resolve against
  16px/8px/0, not a context element), and SVGAnimatedLength still returns
  ad-hoc objects rather than SVGLength instances.
* `getBBox()`, `getCTM()` etc. ignore animation (svg.BBox has no
  resources); fine for now.
* `animateColor` has no interface (SVGElement, as in Chromium), but the
  timeline still animates it.

## Oracle findings

Found by the differential harness against headless Chromium
(`go run ./cmd/oracle -filter <case>`, cases in `testdata/oracle/`, marked
`known_failure`; remove the marker when fixed — the run reports XPASS).

(css/getcomputedstyle-null-pseudo, css/used-values, css/flex-grid-computed
and dom/inner-text are fixed.)

- **css/grid-template-resolved-content** — grid-template-rows/columns of
  grids with items, `auto`/`minmax()` tracks or implicit rows: expected
  the used track list (`30px 20px 20px`, `150px 150px`,
  `18.94px 281.06px`), actual the computed value. Needs
  `layout.Tree.GridTracks` (requested in layout/TODO.md); cssom_used.go
  picks it up automatically through the `gridTrackSizer` interface.
- (fixed in cssom_used.go) css/cs-transform-percent and
  css/cs-transform-origin-resolved: transform, transform-origin and
  perspective-origin now resolve against the transform reference box.
- Fixed (not a case): `cssPropertyName`'s global `propNameCache` map was
  read and written from every page goroutine; parallel oracle runs crashed
  with "concurrent map read and map write" in `styleHooks.SetOwn`. It is
  now guarded by a mutex.

- **dom/selection-tostring** — `Selection.toString()` returns
  `Range.toString()`; Chromium serializes the selected part like
  innerText: `<p>alpha <b>beta</b> gamma</p><p>delta</p>` selected from
  "alpha"[2] to "delta"[3] gives `"pha beta gamma\n\ndel"` (actual
  `"pha beta gammadel"`), `display:none` content is skipped (`"abcd"`,
  actual `"abHIDcd"`), white space collapses and `<br>` becomes `\n`
  (`"x y\nz"`, actual `"x   yz"`). Needs a range-restricted variant of
  the innerText collector (innertext.go).
- Oracle corpus notes: Chromium deviates from the URL Standard in ways the
  URL cases deliberately avoid (our parser follows the spec): spaces in
  hosts (`http://a b/` → `http://a%20b/`), `file:///C|/x` and
  `file://localhost/` kept as-is, `|` percent-encoded in paths, `'`
  encoded in non-special queries, the protocol setter allowing
  non-special → special, `search = "?"` dropping the `?`, invalid
  punycode (`xn--a`) accepted, no trailing-space stripping of opaque
  paths, and a `file://` origin. Also not covered for the same reason:
  `splitText` queueing its characterData record before the childList
  record, `setBaseAndExtent(null, …)` accepted, `classList.add()` with
  no tokens creating an empty `class` attribute, and listener objects with
  a non-callable `handleEvent` not reporting a TypeError.

## Bot-challenge sites after the Chromium-format UA (retest 2026-12-22)

One headless load each (30 s budget) after the UA/client-hints change
(netload/clienthints.go) and the Streams/crypto.subtle/WAAPI/perf work:
- medium.com: passes Cloudflare now (was "Browser not supported"); the
  consent dialog and page render.
- apnews.com: passes Cloudflare now and the real page loads, but the
  event loop stays busy (WaitIdle and the snapshot time out after 30 s);
  an engine/layout performance issue, not a challenge.
  Retest 2026-12-23 (live, 4 loads): idle after 14-19 s and the loop
  answers Page.Do/AgentEval at once afterwards. The "eval never answers"
  symptom in the dogfood report came from the page replacing console.log
  with a no-op (drivers that report through console.log see nothing). A
  site observer that rewrites a button's style on every style mutation
  queued ~8000 records during load: setting an inline style property to
  its current value no longer queues a mutation record (cssom.go, as in
  Blink).
- www.imdb.com: the AWS WAF challenge no longer blocks; the Next.js app
  then crashes with `TypeError: e.has is not a function` (React error
  #423, "Application error: a client-side exception"). Unknown which
  object lacks `has` (candidates: a setlike/maplike platform object or
  URLSearchParams/Headers/FormData `has(name, value)`); needs a debug
  load with stack traces.
- stackoverflow.com: (fixed 2026-12-23, see below) was stuck on Cloudflare
  Turnstile with `[Cloudflare Turnstile] Unhandled error: Uncaught
  TypeError`: the challenge reads `contentWindow.eval` of a
  `sandbox="allow-same-origin"` iframe, which had no window at all.

## Bot-challenge sites: root causes (dogfix-challenges, 2026-12-23)

Found by tracing every exception, host-object miss and native call of the
challenge scripts (debug build only) and diffing against Chromium.
Fixed:
- Sandboxed frames without allow-scripts had no script window, so
  `iframe.contentWindow.eval` / `.Function` / builtins were undefined
  (Cloudflare managed challenge: stackoverflow passes now, ~15-30 s here
  vs ~3 s in Chromium). The engine now creates the window; scripting stays
  disabled for that document: `compileSlot` (events.go) does not compile
  handler attributes of a document with scripting disabled,
  `ExecuteScript`/`ExecuteModule` refuse, and eval/Function in that realm
  throw EvalError (`checkCompileStrings`, window.go; Chromium runs them,
  engine/SECURITY.md). Oracle: js/sandboxed-iframe-realm.
- `window.name` of a frame was "" instead of its iframe's name attribute,
  and a cross-origin WindowProxy hid child frames by name
  (`parent.frames.foo` threw SecurityError; all engines expose them).
  reCAPTCHA (v2 invisible test key, Enterprise on linkedin) timed out with
  "reCAPTCHA Timeout"; it issues tokens now (`targetName`,
  `childByTargetName`, frames.go). Oracle: js/cross-origin-frame-names.
  Turnstile and hCaptcha test keys already worked.
- Workers from blob: URLs were not secure contexts, so `crypto.subtle` was
  undefined there (DataDome's device check digests in a blob worker):
  netload.IsPotentiallyTrustworthy now judges blob: URLs by their inner
  URL.
Not fixed (left for their owners):
- (done, wpt-webidl) `otherWindow.Function.prototype.toString.call(userFn)`
  gave "function f() { [native code] }"; another realm's toString, call
  and apply now run as this realm's own (frames.go realmIndependentCall).
  Still left: this realm's toString applied to a proxy of another realm's
  function gives "[native code]" (it never reaches webapi).
- Window named access in the parent does not follow a name set from inside
  the frame (`frames.renamed` after the child's `window.name = 'renamed'`);
  the cross-origin path (`childByTargetName`) does.
- APIs these scripts probe that Chromium, Firefox and Safari all have:
  `navigator.mediaDevices`
  (enumerateDevices), `speechSynthesis`, `navigator.credentials`,
  `HTMLVideoElement.getVideoPlaybackQuality`, `AudioContext` /
  `OfflineAudioContext`, `MediaSource`. Chrome-only probes (window.chrome,
  performance.memory, navigator.getBattery) are a UA consistency
  question: the UA claims Chrome. navigator.userActivation exists since
  2026-12-24 (useractivation.go; it is in HTML, Firefox and Safari too).
- Sites still walled are flagged on the first request, before any script
  runs (HTTP 401/403 + interstitial for us, no challenge at all for a
  headful Chromium on the same IP; curl gets the same 401/403): DataDome
  on fnac.com, sncf-connect.com and reuters.com (the device check then
  escalates to a CAPTCHA), Akamai Bot Manager on ebay.fr (403 error page).
  That is the network fingerprint (Go TLS/HTTP2 under a Chrome UA) or IP
  reputation; not addressed (no fingerprint spoofing).

## Requests from engine (WebSocket mixed content / HSTS) — done

The constructor calls `WebSocketURLHost.WebSocketURL` (host.go) and
connects to the returned URL. On error it throws SecurityError
synchronously, as Chrome does ("An insecure WebSocket connection may not
be initiated from a page loaded over HTTPS."), instead of the requested
async error + close. Hosts without the hook (webapitest, workers) get the
same Mixed Content / HSTS rules from webapi (`wsPolicy`, network_ws.go).

## Requests from engine: Fullscreen API

The engine implements element fullscreen (engine/fullscreen.go) and, until
webapi uses the host methods below, overrides webapi's stubs on every
window right after `NewWindow` (`Element.prototype.requestFullscreen`,
`Document.prototype.exitFullscreen` and the getters `fullscreenElement`,
`fullscreen`, `fullscreenEnabled`). Please detect this optional host
extension (implemented by the engine's `webHost`) and drop the stubs at
webapi/document.go:317-322 and webapi/element.go:245:

```go
type FullscreenHost interface {
    RequestFullscreen(el *dom.Node) error // TypeError-style error: reject the promise with it
    ExitFullscreen() error                // error: not in fullscreen (reject)
    FullscreenElement() *dom.Node         // nil: none (document.fullscreenElement, document.fullscreen)
    FullscreenEnabled() bool              // document.fullscreenEnabled
}
```

* The engine fires `fullscreenchange` (bubbles, composed) at the element
  itself (the document when it was removed); please add
  `onfullscreenchange`/`onfullscreenerror` handler IDL attributes on
  Document and Element, `ShadowRoot.fullscreenElement` (retargeted), and
  the `webkit`-prefixed aliases (`webkitRequestFullscreen`,
  `webkitExitFullscreen`, `webkitFullscreenElement`) if cheap.
* Composition events: the engine dispatches trusted `compositionstart`/
  `compositionupdate`/`compositionend` with `EventData{Data, HasData:
  true}` and keydowns of IME-consumed keys with `Key: "Process"`,
  `KeyCode: 229`, `IsComposing: true`.

## Race/flake findings (lab)

Found with the engine stress tests (`BROWSER_STRESS=1 CGO_ENABLED=1 go test
-race -run Stress ./engine`, file engine/stress_test.go) on lab machines.
`go test -race ./webapi` itself is clean (also 30x with -cpu 1,2,8).

* (fixed: wsConnect ties the connection to w.ctx with context.AfterFunc,
  and the close timeout is a time.AfterFunc stopped by abort; the
  reproducer passes) **Leak: an open WebSocket survives Window.Close** (every page/tab closed
  or navigated away with an open socket leaks 2 goroutines + 1 TCP
  connection, for as long as the server keeps the connection). Leak report
  after all pages were closed (15 s grace):
  ```
  14 x webapi/network_ws.go:437  wsWriter  (blocked on <-wc.wake)
       webapi/network_ws.go:400  (go w.wsWriter)
  14 x net.(*conn).Read ... io.ReadFull
       webapi/network_ws.go:497  wsReader
       webapi/network_ws.go:401
       webapi/network_ws.go:300  (wsConnect goroutine)
  ```
  Root cause: `wsConnect` (network_ws.go:251) derives its context with
  `context.WithTimeout(w.ctx, wsConnectTimeout)`, but that context only
  bounds DialContext/handshake; after the handshake
  `conn.SetDeadline(time.Time{})` clears the deadline and nothing ties the
  connection to the window any more. `Window.Close` (window.go:271) cancels
  `w.ctx`, which no longer affects the socket; frames keep being read and
  posted to the dead window. Also, if the window is closed between the
  handshake and the "open" task, `w.Post` is dropped, so the
  `wc.abort()` inside that task never runs, while writer/reader are
  started anyway.
  Suggested fix: after the handshake, `stop := context.AfterFunc(w.ctx,
  wc.abort)` and call `stop()` when wsReader returns (or keep a set of
  live `*wsConn` in the Window and abort them all in Close). Reproducer:
  `webapi/wsclose_race_test.go` (`BROWSER_RACE_REPRO=1 go test -run
  TestRaceWebSocketSurvivesWindowClose ./webapi`; fails today).
* Minor: `ws.close()` starts `go func(){ time.Sleep(wsCloseTimeout);
  conn.abort() }()` (network_ws.go:230): a 5 s goroutine per close that
  Window.Close cannot cancel; use `time.AfterFunc` and stop it when the
  reader finishes.

## Fuzz findings (lab campaign)

* (fixed: the target only uses a base that parsed, and parseURL now
  returns nil on failure) FuzzNetURLParse (network_urlparse_test.go) stops within seconds on a
  harness false positive, so the URL parser got no real fuzzing.
  Crashers: testdata/fuzz/FuzzNetURLParse/0b10f6c2c0b8e2dc
  (in="?00", base="http:") and fb956e0160a0ca97 (in="?0000 0",
  base="http:"). Failure:
  `network_urlparse_test.go:135: reparse of "http:?00" failed (from "?00")`.
  Cause: the target does `b, _ = parseURL(base, nil)` and ignores ok, but
  basicParse returns a non-nil, half-filled *urlRec on failure
  (`return url, false`, e.g. host state with an empty special host). So
  "http:" fails to parse, yet its partial record is still used as the base,
  and the result serializes to a URL that doesn't re-parse. Fix: in the
  target, `b, ok := parseURL(base, nil); if !ok { return }` (as
  parseURLWithBase does). It would also be safer for parseURL (no state
  override) to return nil on failure so no caller can use the partial
  record. Real callers (parseURLWithBase) check ok, so this is not a
  product bug.

- Muted promise rejections (re-audit N8): HTML's HostPromiseRejectionTracker
  skips rejections made while the running script is a muted classic
  script. js reports unhandled rejections later and without the running
  script, so `Window.mutedRejection` attributes a rejection by the stack of
  its reason (only error objects). Needs from js: the active script (or its
  URL) at rejection time in the unhandled-rejection callback.


---
## Security review requests (2026-12-22, from docs/security-status.md top 10)
- (done, netbudget.go; see README "Network and timer limits") [Top 2] Script fetch/XHR/WebSocket fan-out is unbounded (5000 connections, 25k goroutines; 80 unread fetch bodies = 5.1 GB not counted by the JS heap). Queue requests through a per-page scheduler, cap WebSockets (about 255 per profile, 30 pending per host), stop reading a socket above N MiB of undelivered data (no backpressure today), charge buffered bodies to the runtime, and add recover() to the network goroutines (network_fetch.go, network_xhr.go, network_ws.go, fontface.go).
- (done: bounded passes, missed ticks dropped, Interrupt ends the pass) [Top 5] `RunDueTimers` re-arms repeating timers at when+=interval against a fixed now, so a slow setInterval builds a backlog of up to 100k callbacks in one task; Stop and Close cannot end it (Close waited >60 s). Re-arm from the current time (drop missed ticks), give the pass a time budget, and check closed/interrupt between callbacks.
- (done: hook called in the constructor, worker policy, `wsConnect` dials
  through `netload.(*Loader).DialWebSocket` (proxy, bad ports, local
  network access, bounded handshake), pong queue bounded) [Top 10] WebSocket: call host `WebSocketURL` (engine/profilewire.go; mixed content + HSTS) in `wsConnect` and in the worker host; use a proxy-aware dialer (honour HTTP(S)_PROXY like netload); cap handshake headers at 256 KiB; bound the pong queue.

## Request from netload: WebSocket transport (docs/security-status.md top 10)
- (done 2026-12-22: `wsConnect` uses it, for windows and workers alike;
  worker WebSockets pass the worker URL as Initiator via `w.docURL()`)
  `wsConnect` dialed with its own `net.Dialer`. netload now has
  `(*Loader).DialWebSocket(ctx, netload.WebSocketRequest{URL, Initiator,
  TopLevel, Origin, Protocols, SiteForCookies, UserAgent})` returning
  `*WebSocketConn{Conn, Reader, URL, Protocol, Header}` after a validated
  101 handshake. It applies Mixed Content, HSTS, the Fetch bad-port list,
  local network access on the connected IP, cloud metadata blocking, the
  loader's proxy (`HTTP(S)_PROXY` via CONNECT) and the 256 KiB / 8 KiB-per-
  line handshake caps, and sets/sends cookies with `SiteForCookies`
  (pass `w.siteForCookies(docURL)`). Replace the dial + handshake part of
  the `wsConnect` goroutine with it (keep `Reader` for the frame reader:
  it may hold the first frames), and do the same for worker WebSockets
  (Initiator = worker script URL). A nil Initiator counts as a public
  document.
- `webapitest` now sets `Loader.AllowPrivateNetwork` on its default loader
  (documents are `http://example.test/`, servers on loopback); tests that
  pass their own `netload.Loader` and load from loopback servers with a
  public-looking document URL need the same.
- file: documents now have opaque per-document origins
  (`origin.NewOpaqueFile`, `Origin.IsFile`): `effOrigin`'s fallback and
  storage checks (misc.go) were adjusted to keep file: localStorage.

## Network budget: left (2026-12-22)
- (done for fetch() bodies, 2026-12-23: fetch_live.go returns the
  reservation at the headers and charges read-ahead chunks; XHR still
  reserves its whole body limit up front, so under heavy concurrency later
  XHRs get smaller limits; the GET retry hides most of it.)
- Buffered bytes are a separate per-page budget, not part of the JS
  heap limit: js has no external-memory charge (requested in
  js/TODO.md). Blob/ArrayBuffer copies made from a consumed body are
  then outside both.
- (2026-12-23, security review P2-8/P3-9) Now charged to the page budget:
  script-built Blob/File bytes (`netBudget.allocCharged`, charged before
  allocation; a slice shares its parent only while it covers at least half
  of it, else copies), blob URL entries (8192 per page; the store counts the
  bytes an entry pins), queued BroadcastChannel deliveries (data + 256 bytes
  per destination task, at most maxPortQueue per destination channel),
  IndexedDB values staged by a transaction (released when it ends; a
  transaction staging more than the bucket quota fails put/add/update with
  QuotaExceededError), Web Crypto jobs queued off the loop (input copy and
  output; a job that does not fit runs at once on the loop). Left: Blobs deserialized
  from IndexedDB (`idb_value.go` stBlob, `bytes.Clone`) and Blobs built
  by FormData parsing are not charged; a full budget whose charges were
  dropped by script less than 100 ms earlier fails a synchronous Blob
  allocation instead of collecting again (rate limit of the synchronous
  collection, `syncGCInterval`).
- Not scheduled yet: webapi's own dynamic-script fetches (only when the
  engine sets no `OnScriptInserted`), worker script/importScripts/module
  fetches (synchronous on the worker goroutine, one at a time), and
  EventSource connections (own caps instead: esMaxPerPage/esMaxPerHost/
  esMaxProcess, queued events charged to the budget; eventsource.go).
- Charges include allocator slack (`cap` of the body buffer, up to about
  2x the length while a buffer grows); decompression holds the raw and
  decoded bodies at once, so a request's transient peak can exceed its
  reservation.

## Independent review (Neon) findings (2026-12-23)
Regression tests: `webapi/neon_review_test.go` (each fails before the fix).
- C1 (msgMu left locked / nil panic on a port transferred away during its
  own transfer's serialization): fixed. `setOwner`/`detach` are nil-safe;
  `serializeMessage` re-checks ports, ArrayBuffers and ImageBitmaps after
  serialization (getters may have transferred them) and fails with a
  DataCloneError before detaching anything. `TestNeonC1ReentrantPortTransfer`.
- H1 (terminated workers kept running microtasks, rAF callbacks, timers,
  further listeners): fixed. `terminate` keeps re-interrupting the
  worker's runtime until its goroutine exits (`keepInterrupting`), and the
  entry points stop on `Window.halted()` (closed, or a terminated worker).
  `TestNeonWorkerTerminateIsFinal`.
- H2 (sync XHR / dynamic import ignored Stop, StopScript, page close and
  the time limit): fixed. The blocked event loop polls the runtime
  (`pollInterrupt`, `awaitInterruptible`) and abandons the request; the
  XHR binding then returns the termination. `TestNeonBlockingFetchInterruptible`.
  Residual: engine `Page.Close` interrupts only the top document's window
  (a frame's sync XHR then waits for its time limit; engine/TODO.md).
- H3 (worker WebSockets used the worker URL as site for cookies): fixed.
  Workers inherit their creator's site for cookies (`workerConfig.siteCookies`;
  null in cross-site frames; also fixes same-site blob: workers).
  `TestNeonWorkerWebSocketSiteForCookies`.
- H4: fixed. (1) WebSocket Blob messages keep their budget charge until
  the bytes are garbage (`TestNeonWebSocketBlobStaysCharged`); (2) messages
  queued on ports are charged to the sender page's network budget until
  delivered or dropped, and dropped (console warning) when it is full
  (`TestNeonPortQueueBudget`); (3) ImageData/ImageBitmap clones count
  towards the clone bounds (`cloneSized`) and deserialized bitmaps reserve
  canvas pixels; duplicate bitmaps in a transfer list are a DataCloneError
  (`TestNeonImageBitmapCloneBudget`, `TestNeonTransferDuplicateBitmap`);
  (4) stream request bodies are charged while read (`readAllBytes`,
  `TestNeonFetchStreamBodyBudget`). Note: the canvas budget is 268M pixels
  (canvas.MaxPixels), not the 64M the report assumed.
- M1 (rAF pass ignored time-limit terminations): fixed; a terminated
  callback ends the timer/rAF pass (`CallFunction` sets `stopPass`), the
  rest wait for the next frame. `TestNeonRAFTimeLimitEndsPass`. Not done:
  a time/count cap per rAF pass (HTML runs every callback of the frame;
  each is bounded by the time limit and Interrupt).
- M2 (lazy clone helpers panicked after page tampering; prototype-keyed
  tables; spoofable view/brand checks): fixed. Helpers are created in
  `newWindowCore`, use captured intrinsics, null-prototype tables and
  brand checks (Error.isError, intrinsic getters). `TestNeonCloneHelpersTamperProof`.
- M3 (Map/Set entries, primitives and repeated references were not
  counted): fixed; every serialized value counts. `TestNeonCloneBoundsCountEntries`.
- M4 (unserialized WebSocket frame writes; send queue emptied before the
  write): fixed. Frame writes go through `wsConn.writeFrame` (mutex,
  nothing after a close frame), `queued` drops only after a frame is
  written (`TestNeonWebSocketSendQueueCountsUnwritten`), and frames are
  masked in 32 KiB chunks instead of a full copy. The write interleaving
  itself has no test (it needs a racing raw TCP peer).
- L1 (loadstart listener re-sending the same XHR got both responses):
  fixed. `TestNeonXHRLoadstartReentrancy`.
- L2 (closed windows stayed referenced by ports entangled with them):
  fixed; agents track the ports they own and close them on Close.
  `TestNeonCloseClosesOwnedPorts`.
- Suspected 1 (worker script fetches outside the scheduler): deferred,
  already listed under "Network budget: left"; terminate cancels them.
- Suspected 2 (BroadcastChannel amplification): rejected after H4: the
  serialized data is shared by all receivers, not copied; each receiver
  pays for its deserialized copy (JS heap, canvas budget).
- Suspected 3 (a request with a body over budget does not trigger a
  collection): fixed (`schedule` starts one for the next request).
- Suspected 4 (a full worker task queue drops a WebSocket delivery and
  stalls that socket): deferred; bounded (100k queued tasks of the same
  worker) and released on close.
- Dogfood (theverge.com, washingtonpost.com froze 30-55 s): the clone
  helper threw ~3 caught TypeErrors per cloned object (brand probes; each
  throw captures a stack, O(line length) on minified bundles). Fixed: the
  object kind now comes from `js.Object.Brand()` (internal slots, no
  script, no throws); `structuredClone` without a transfer list clones
  directly into the same realm (`clone_direct.go`: no svals, strings and
  numbers shared, keys as property keys), and ser uses the same key
  walk. 100k small objects take ~80 ms on an idle
  lab Zen3 (JSON round trip ~115 ms); 5000 objects at the end of a 1 MB
  line ~15 ms. `BenchmarkStructuredClone100kObjects`,
  `TestNeonStructuredCloneFast`. Proxies now throw DataCloneError without
  running traps (oracle `js/structured-clone-proxy` passes; known_failure
  removed). New js API for this: `js/brand.go`.
- Found by `-race` while verifying: the dynamic-script fallback goroutine
  (domhooks.go) read the window (document URL, origin) off the event loop
  while document.write could change them. Fixed: `scriptFetcher` reads
  the window state on its goroutine and returns the fetch (also used by
  module loads).

## Web-API compatibility (dogfood fixes)
- CSSStyleDeclaration exposes Chromium's property names only: the css
  property table no longer has -moz-/-o-/-ms- aliases or Safari-only
  -webkit- properties (css/vendor_alias_test.go), so `'OTransition' in
  style` / `'MozTransform' in style` are false (Leaflet's Opera-12 sniff
  turned off 3D transforms on every Leaflet map). Gap: `for (k in style)`
  enumerates only indices; Chromium enumerates every camelCase attribute
  (CSSStyleProperties.prototype). Libraries we saw use `in`, which works.
- navigator.userAgent/platform/userAgentData and the Sec-CH-UA headers
  follow one UA string (netload.ChromeUA per OS, no product token; custom
  UAs get matching hints); navigator.language(s) and Intl's default locale
  come from the loader's preferred languages (OS locale, uadata.go).
- [CEReactions] for exotic named setters: `el.style.foo = v` and
  `el.dataset.x = v` / `delete el.dataset.x` run in their own element
  queue (`Window.ceReactions`); any new exotic SetOwn/Delete hook that
  mutates attributes must do the same.
- navigator.clipboard (clipboard.go): writeText/write need transient user
  activation (UserActivationHost; the engine's activation model), reads
  need the clipboard-read permission; in state "prompt" readText/read ask
  the host (ClipboardReadRequester; engine/clipboard_perm.go) and wait for
  the answer, NotAllowedError when refused. Only text/plain is supported for write/read;
  ClipboardItem accepts other types but write() rejects them. execCommand
  copy/cut fire a ClipboardEvent with a DataTransfer (string items only, no
  files); execCommand('paste') is never enabled. The engine's user
  copy/cut/paste events share the DataTransfer (EventData.Drag).
- navigator.permissions.query: clipboard-write "granted", clipboard-read
  per host (default "denied"), every other PermissionName "denied" (the
  features are not implemented; Chromium answers "prompt"). Change events
  never fire. navigator.connection is a fixed desktop NetworkInformation
  (4g, rtt 50, downlink 10, no `type`), never changes.
- MediaError exists, but media elements never load, so `error` stays null.
- document.all (allcollection.go) is an HTMLAllCollection marked
  [[IsHTMLDDA]] (js.Object.MarkHTMLDDA from dogfix-js-compat): live, tree
  order, named access by id and by name for the all-named elements,
  legacy caller. Named lookups are linear in the element count.
- Window named access (wrap.go windowPropertiesHooks): a frame yields its
  WindowProxy only through its name attribute (the target name; a name
  set from inside the frame with window.name is not consulted), an iframe
  matched by id is the element.
- Scroll methods: Element.scrollIntoView() returns a promise as in
  Chromium 156 (rejected for bad enum values); window.scroll/scrollTo/
  scrollBy and Element.scroll/scrollTo/scrollBy still return undefined
  (Chromium 156 returns promises from all of them). focus() scrolls the
  element into view (center-if-needed) unless preventScroll.
- CSP in the script window (csp.go, 2026-12-23; lists from the host's
  CSPHost, workers from their script response or, for blob:/data:, the
  creator). Enforced and reported (Window.ReportCSP, Chromium 150
  behaviour): connect-src for fetch (incl. cache.add), XHR, WebSocket,
  EventSource, sendBeacon; upgrade-insecure-requests for those (ws:
  becomes wss:); eval/Function (EvalError) and string timers (return 0);
  Wasm compilation; event handler content attributes (script-src-attr,
  at first compile); javascript: URLs webapi runs (initiator's list);
  worker-src at new Worker; importScripts, import(), static imports and
  audio worklet addModule (script-src-elem, nonce and parser metadata
  inherited from the importing script, 'strict-dynamic'); scripts webapi
  runs itself (runScriptElement, document.open() parsers); font-src
  (basic FontFace host), media-src (media and track fetches, MediaSource
  blob: URLs). Open:
  - The module graph prefetch (PrefetchModuleGraph) does not know the
    root script element's nonce: a module that only a nonce allows is
    skipped by the prefetch and fetched by LoadModule at link time.
    PreloadModule (modulepreload) reports nothing for a blocked module
    (the engine should check the link element first).
  - Audio worklet realms have no CSP list of their own (their static
    imports are unchecked); SharedWorker and service workers do not
    exist yet.
  - report-uri / report-to delivery is not implemented (events and
    console only).
- Trusted Types (trustedtypes.go, 2026-12-24): API, default policy,
  trusted-types / require-trusted-types-for, DOM, timer and worker sinks,
  script [[ScriptText]]. Open items:
  - eval/Function take TrustedScript and use the default policy since
    2026-12-24 (js SetCodeLike / SetCompileStringsHook, ttCheckEval).
    'trusted-types-eval' (script-src) is not supported.
  - The checks use the current global: the spec uses the element's node
    document's global for attributes (WPT ...-after-adoption-...) and the
    document's for document.write.
  - Parser-created scripts are trusted without comparing [[ScriptText]]:
    a fragment-parsed script modified through the DOM before insertion
    runs (Chromium checks it).
  - script.innerText with newlines stores <br> children, so its
    [[ScriptText]] no longer matches (the default policy is asked).
  - SharedWorker / ServiceWorkerContainer.register sinks wait for those
    APIs; getTypeMapping is not exposed.
- SecurityPolicyViolationEvent (cspviolation.go): constructor and
  attributes per CSP3 (the EventInit members apply, as in the spec and
  Firefox; Chromium always makes a bubbling composed event and has long
  lineNumber/columnNumber). `Window.ReportCSPViolation` fires the trusted
  event as a task (element target for inline violations while connected,
  else the document; worker: the global), capped at 100 per window.
  report-uri/report-to: no reporting code
  exists; never send violation reports to the network (no Reporting API,
  no budgets for it) until one is designed with the network budget.

## WebIDL bindings and realms (wpt-webidl, 2026-12-23)

Done: [Global] Window members are own properties of window, operations
enumerable, [LegacyUnforgeable] (Location, Document.location,
Event.isTrusted), [Replaceable], [PutForwards], [LegacyLenientThis/
Setter], [Unscopable], argument-count checks, promise operations reject,
sequence<T> through @@iterator (indexed collections get
%Array.prototype.values%), QuotaExceededError, NodeFilter as a callback
interface object, FullscreenHost. Cross-window: a node (and an event)
belongs to one realm and another same-origin window sees it through the
membrane with that realm's prototypes (frames.go nodeProxy/eventProxy);
calls of this realm's members on another realm's platform objects run in
the object's realm (binding.go forwardForeign); a removed frame's realm
stays usable (its listeners no longer run).

Left:
- Membrane property descriptors: proxies of exotic wrappers (documents,
  forms, select) and of plain objects report every property, own or
  inherited, as an own writable data property (js.HostHooks has no
  descriptor hook; see requests below). Ordinary node wrappers and
  prototypes are exact.
- A node's realm is fixed when it is first wrapped (the oldest live
  wrapper, else its node document's window). A node never wrapped before
  an adoption takes the new document's realm, while browsers keep the
  realm of the document it was created for
  (dom/nodes/node-realm-mixed-across-adoption, 2 subtests;
  attr-realm-preserved-across-adoption-cases, 1). Needs a creation
  document per node or an adoption hook for all nodes from dom.
- Other realms' platform objects as arguments are accepted only for
  nodes and events (and as `this` for any interface member). Typed arrays
  and ArrayBuffers of another realm are proxies, not views
  (encoding/streams/realms.window.html, 2 subtests).
- Only event listeners and event handlers of a closed realm are skipped;
  timers, observers and promise jobs whose function is a proxy of a
  closed realm's function still call it. A closed realm's own promise
  jobs run after each call into it (window.go drainClosedJobs), so
  streams of a removed frame settle (encoding/streams/invalid-realm).
- dom/nodes/moveBefore/fullscreen-preserve-nested-iframe-ancestor now
  TIMEOUTs instead of failing early: the nested frames get their
  contentWindow, then testdriver's click from a nested frame never
  resolves (internal/wpt testdriver supports the top-level context only).
- Cross-realm callback errors are reported in the caller's realm
  (dom/events/EventListener-handleEvent-cross-realm,
  dom/traversal/TreeWalker-acceptNode-filter-cross-realm).
- A removed frame's WindowProxy acts as a cross-origin one
  (sameOriginWith is false for a closed window), so
  detachedWin.setTimeout is undefined: browsers keep the Window's
  members, setTimeout returns an id and the callback never runs
  (html/webappapis/timers/settimeout-detached-iframe; the callback part
  holds). Cross-realm timer exceptions are likewise reported in the
  timer's window, not the callback's
  (settimeout/setinterval-cross-realm-callback-report-exception).
- idlharness: the rest are missing interfaces, not binding bugs:
  SVG typed DOM (SVGLength,
  SVGAngle, SVGTransform, the list and animated types, SVG constants),
  Navigation API, FileReaderSync, CSSMarginRule/CSSPageDescriptors,
  TextTrack and track lists, Sanitizer/setHTML/streamHTML, CloseWatcher,
  DataTransferItemList, plugins/mimeTypes arrays, NotRestoredReasons.
  Also legacy platform objects report readonly indexed properties as
  writable (js), and the window named properties object accepts
  defineProperty of accessor or value-less descriptors
  (window-named-properties-object [[DefineOwnProperty]]; it passed
  before only because the membrane gave the cross-realm wp no
  prototype chain): needs a define hook in js.HostHooks.
- KeyframeEffect's constructor length is 3 (waapi_bind.go); WebIDL
  gives 1, the shortest overload (`constructor(KeyframeEffect source)`).
  Left to the waapi owner (wpt-anim).

Requests for other packages:
- js: a HostHooks variant whose GetOwn returns a full property
  descriptor (accessor, writable, enumerable, configurable), for exact
  membrane proxies and legacy platform objects; a public setter for the
  immutable-prototype flag (webapi wraps Object.setPrototypeOf,
  Reflect.setPrototypeOf and __proto__ instead, frames.go
  installProtoGuards); an optional DefineOwn hook on host exotic objects
  (the named properties object must refuse every definition); Error.prototype.stack as an accessor that also
  works on DOMException instances
  (webidl/ecmascript-binding/es-exceptions/DOMException-stack-accessor).
- dom: the document a node was created for (or an adoption hook for
  every adopted node), for node realms (see above).
- engine: webapi implements the requested FullscreenHost
  (webapi/element.go). The engine's webHost still lacks
  FullscreenEnabled(), and installFullscreenAPI still replaces the
  bindings with a plain Getter/Method (no [LegacyLenientSetter] setters,
  exitFullscreen/requestFullscreen throw instead of rejecting on a bad
  `this`: dom/idlharness). Please add FullscreenEnabled and drop the
  override.

## Housekeeping

- `webapi/zz_gid_probe_test.go` is an empty placeholder (only `package webapi_test`) left from a
  dogfix-webapi-perf probe; it can be deleted (file deletion was not allowed).

## Memory: per-window binding cost (memory-gc, Dec 2026)

- Every window (each iframe included) installs every interface eagerly:
  about 8.7 MB of live heap and ~5 ms per window (lab, 20 `srcdoc`
  iframes: 186 MB live; profile: js.Shape.withProp 3.3 MB, Shape.buildIndex
  2.2 MB, newNativeFunc 1.2 MB, newFlatString 0.6 MB per window, almost all
  under Class.defineAttr / Class.Method / Class.Prop). Ad-heavy pages have
  10-30 frames. Proposal (with js-exec): install interface objects lazily
  (a global-object hook that defines `HTMLTableElement` & co. on first
  lookup; prototypes of wrapper classes created on first wrapper), and/or
  share immutable prototype shapes between windows. Start-up of
  about:blank is ~15 ms, of which window install is ~5 ms.

## Request from js (js-parse, perf round): turn on the JS code cache
`js` now has an in-memory compiled-code cache (js/codecache.go): a Runtime
with a partition key reuses the bytecode of classic scripts another Runtime
of the same partition compiled (clone ~0.3-0.7 ms instead of 40-70 ms for a
600-900 KB amazon bundle). It is off until the embedder sets the key:
- add `Options.CodeCachePartition string` and, in `newWindowCore`, call
  `w.rt.SetCodeCachePartition(opts.CodeCachePartition)` (after the
  helper scripts, or set a fixed key such as "webapi-internal" while they
  run, then the page key: the helpers are identical for every window);
- engine sets it to the top-level site (`profile.SiteOf(top origin)`, as
  storageKey does) plus a private-browsing marker, e.g.
  `"p:" + topSite` in private windows, "" for an opaque top-level origin
  (no cache). Partitioning by top-level site keeps cross-site compile
  timing from revealing which scripts another site loaded (Chrome does
  the same). Workers can use the same key.
- Off-thread compilation (js/precompile.go): `js.PrecompileScript(url,
  src, js.PrecompileOptions{CodeCachePartition, Interrupt})` compiles a
  classic script on any goroutine; `rt.RunPrecompiled(p)` /
  `RunPrecompiledTagged(p, tag)` run it exactly like `RunScript(url, src)`
  (early errors are reported at run time, same message). Please add
  `Window.ExecutePrecompiled(el, p, url)` next to ExecuteScript (same
  currentScript / ignoreDestructiveWrites / error reporting).
- Done (js perf round 2, 2026-12-23): `Options.CodeCachePartition`
  (window.go; the helper and clone scripts run under the fixed internal
  partition `helperCodeCachePartition`, then the page key is set) and
  `Window.ExecutePrecompiled(el, p, url, muted)`. Workers do not pass a
  partition yet.

## DOM binding performance (dom-bindings, 2026-12-23)
- `wrapFn` recycles `Call` records (window.go `callFree`, at most 32).
  Rule for every binding: never keep a `*Call` (or a closure capturing
  one) past the binding's return: no goroutines, stored callbacks,
  struct fields or channel sends. `TestCallNotRetained`
  (call_retain_test.go) checks the package sources with go/parser; a
  deliberate synchronous use it cannot prove (a new sync helper taking a
  closure) goes in its allow lists.
- `getElementsByTagName`/`getElementsByClassName` return the same live
  collection for the same (node, argument) while it is cached
  (collections.go `cachedLiveCollection`, 8 per node), as browsers do.
- `document.styleSheets` (length, item, `[i]`, `link.sheet`) memoizes
  `documentSheets` under (Document.Version, Resolver.SheetsGeneration,
  document URL); before, each access walked the document twice and
  synced the resolver: ~4% of all CPU in the amazon-search scenario
  (scripts looping over styleSheets). `TestStyleSheetListCache`.
- Micro-benchmarks: testdata/dombench/dombench.js (23 Dromaeo-style
  cases), run by `BenchmarkDOM/<case>` and `DOMBENCH_REPORT=1 go test
  -run TestDOMBenchReport ./webapi`; dombench.html runs the same cases in
  Chromium (`--headless --dump-dom`).
- For wpt-webidl: per-call cost is now dominated by js property lookups
  on megamorphic DOM sites (js/TODO.md "polymorphic property ICs") and by
  exotic (HostHooks) objects never using the IC; keeping a node's
  prototype chain shapes stable (no per-instance own properties on
  wrappers) keeps those lookups cacheable.
- Remaining big costs seen: `style.x = v` (css tokenizer intern table
  allocated per Tokenize, css/TODO.md; full cssText re-serialization per
  set), innerHTML (html parser), event dispatch (Event wrapper + path
  build, ~26 allocs per dispatch), createElement (Node is 272 bytes plus
  2 host-object allocations).

## External review 2026-12-23 (docs/security-audits/2026-12-23.md)

- P2 "clipboard thenable can invoke authorized completion repeatedly":
  fixed. `clipboardValueText` no longer calls a page object's `then` with
  callbacks that reach the write. Object values go through
  PromiseResolve(%Promise%, v) (a native promise of the realm as is,
  anything else resolves a fresh promise whose resolving functions are
  one-shot) and are observed with the Promise.prototype.then captured at
  install time; a settled flag set before `done` guards the completion as
  well. `clipboardWrite`/`clipboardRead` require a fully active document
  (`fullyActive`), and the engine receiver checks again. Choice: the
  activation checked when write() is called authorizes that one write, so
  a value that arrives after the activation expired is still written once
  (as in Chromium; promise-valued ClipboardItems exist for late data);
  the retained callbacks never write again (user decision 2026-12-23: keep the late single write, as Chromium does). Tests:
  `TestAuditClipboardRepeatedCompletion` (the reviewer's reproduction),
  `TestClipboardThenableSettlesOnce`,
  `TestClipboardFulfillAfterActivationExpires`,
  `TestClipboardFulfillAfterTeardown`.
  Audit of the other paths: writeText, read and readText are synchronous
  and take no page callbacks; execCommand copy/cut write once, right after
  the synchronous copy/cut dispatch (a retained DataTransfer cannot write
  later); getType uses the same one-shot resolution. No other webapi code
  calls a page-supplied `then`: streams, Web Locks and WAAPI use the
  original Promise.resolve/then captured before page script runs.

## Request from engine (load-pipeline, 2026-12-23): streamed navigation timing
The engine now parses top-level documents while they arrive
(engine/streamparse.go); the navigation's responseEnd is known only when
the body ends, after the window exists. installPerfTimeline copies
NavigationTimingHost.NavigationTiming() once, so responseEnd stays at the
headers' time. Either read the host's timing lazily when the navigation
entry is first observed, or add a `Window.UpdateNavigationResponseEnd(t)`
the engine calls at the end of the body.


Worker globals vs Chromium (dogfood round 2): workers now get the WebIDL
@@iterator of item()+length interfaces, DOMRect/DOMPoint/DOMMatrix,
navigator.userAgentData and no SharedArrayBuffer without isolation. Still
missing in workers: FileList, FileReaderSync, FontFace/FontFaceSet and
self.fonts, navigator.locks (locks.go skips workers), ReportingObserver.
(Atomics exists since 2026-12-24, as in Chromium.)

## Cross-realm brand checks (news dogfix, 2026-12-23)

Same-origin iframe objects reach the parent as membrane proxies (host
*membraneHost), so `o.Host().(*T)` brand checks rejected them (wapo:
"Failed to convert value to 'AbortSignal'"). Fixed: AbortSignal
(Request, addEventListener, AbortSignal.any, pipeTo, locks.request) via
Window.abortSignalOf, which makes a signal of the caller's realm that
follows the foreign one (reasons imported, no value crosses runtimes);
Blob/File (blobOf: new Blob parts, fetch/XHR/WebSocket bodies, FormData,
FileReader, URL.createObjectURL) and Headers init via dataHost (plain Go
data). Test: engine TestCrossRealmBrandChecks; oracle
interact/abortsignal-cross-realm. Still realm-bound (`Host().(*T)` on
hosts with js values or window state): ReadableStream/WritableStream
(Response/Request bodies, pipeTo/pipeThrough destinations), MessagePort
transfer lists, Path2D/DOMMatrix/ImageData/ImageBitmap arguments,
dom.Range/StaticRange, FontFace, Event (dispatchEvent of another realm's
event works through eventProxy). Fix per type when a site needs it: data
hosts can use dataHost, stateful ones need a mirror like abortSignalOf.

## Module graph fetching (load-pipeline, 2026-12-23)
modulegraph.go fetches a module script's static import graph ahead of
linking (concurrently, event loop free; PrefetchModuleGraph, also used by
<link rel=modulepreload> through PreloadModule); loadModuleSource takes
the sources from that map. Dynamic import() now goes through the same
map (dogfix3-freeze, 2026-12-23: js.AsyncModuleHost, prefetchDynamic): the
import() job waits for the graph in a later task instead of blocking the
loop on LoadModule for each module in turn (archive.org was blank for
~5 s, a lazily imported page module chain fetched serially inside one
microtask checkpoint). TestDynamicImportDoesNotBlockLoop. Remaining:
import maps registered after a prefetch started (the prefetch resolves
with the import map at that moment; LoadModule refetches if the URL
differs), and a module whose map entry was consumed without being
compiled (a parse error) is refetched synchronously by a later import().


## Image decode admission (image security fixes, 2026-12-23)
engine now admits every page image decode through a process-wide
scheduler (engine/decodesched.go: slots + working bytes, per-page share)
and charges the decoder's real working set (imagecodec.DecodeInfo
WorkingBytes, e.g. ~10-20 B/px for AVIF) before decoding; decodes can be
stopped (imagecodec.Options.Stop). createImageBitmap(blob)
(canvas_image.go decodeImageBytes) still uses its own decodeSem (2 per
process), charges nothing for the working set and cannot be stopped when
the document goes away. Needs: an engine hook (e.g. on the host
interface) to acquire the shared decode admission with DecodeInfo's
WorkingBytes and the document's stop, instead of decodeSem.

## Request from engine (compositor-thread scrolling, threadscroll agent, 2026-12-23)
- A per-document count of registered wheel/mousewheel listeners (and of non-passive ones), exposed to
  the engine: engine/compositor.go recomputes wheel regions by walking the box tree; with a zero count
  it could skip the walk (most pages).

---
## navigator.globalPrivacyControl (settings agent, 2026-12-23)
Navigator and WorkerNavigator expose `globalPrivacyControl`, read from the
same `netload.Loader.GPC` knob as the Sec-GPC header (no Host method).

## Event loop shared by a frame tree (agent.go, Speedometer 3 check 2026-12-23)

- The windows of a frame tree share one event loop: a microtask checkpoint
  waits until no script of any of them is on the stack (a parent script
  clicking a frame's buttons no longer runs the frame's promise jobs inside
  click()), and a window's timer pass yields to an earlier due timer of
  another window. Remaining approximations: each window keeps its own job
  queue, drained window by window at the checkpoint (not one FIFO across
  realms); posted-message and other task sources are not ordered across
  windows (the engine runs each document's tasks as they come).
- Entries into another window's realm (the membrane, forwarded window
  members) go through inRealm, which restores the entry depth when a
  panic unwinds past it: a depth stuck above zero marked the window as
  running script for good, and every checkpoint of the frame tree then
  waited (no promise settled again; 2026-12-24, a proxy trap that read
  through the other realm inside defineProperty).
- A microtask that follows a timer task still inherits that task's
  timer nesting level (checkpointOwn runs inside runTimer), so a
  setTimeout from a promise callback after five nested timers is
  clamped to 4 ms (html/webappapis/timers/
  timer-nesting-not-inherited-in-microtask). Resetting the level in
  checkpointOwn fixes the test; it was left out of the 2026-12-24 fix
  because promise-scheduled zero-delay timers then run unclamped, and
  the amazon-search "load home" step (bimodal: about 2.2 s or 3.6 s of
  main-thread CPU) landed in its slow mode in every paired run with it.
  Check the timer pass limits and that step first.

## Web Audio (webaudio.go, audio agent, 2026-12-23)
Engine in media/webaudio. Implemented: AudioContext (autoplay policy:
suspended without sticky/transient activation, console warning, resume()
pending until called with activation), OfflineAudioContext (+ complete
event / OfflineAudioCompletionEvent), AudioNode connect/disconnect (all
overloads), AudioParam (all automation methods, a-/k-rate, modulation
inputs), Oscillator (band-limited tables, PeriodicWave), AudioBufferSource
(rate/detune/loop/offset/duration), ConstantSource, Gain, Analyser,
MediaElementAudioSource, AudioBuffer (getChannelData aliasing via lazily
created Float32Arrays; contents acquired at start()), decodeAudioData (any
registered container/codec, off-thread).
Also: BiquadFilter (+getFrequencyResponse), Delay (cycles through a
DelayNode allowed, clamped to one quantum), StereoPanner, ChannelSplitter/
Merger, WaveShaper (no oversampling), DynamicsCompressor (spec gain curve
with Chromium makeup gain; simpler detector than Chromium's, so the
FingerprintJS audio hash differs from Chrome's).
Missing: Panner/AudioListener, Convolver, IIRFilter. AudioWorklet,
MediaStream nodes and setSinkId: see "AudioWorklet" below.
Wiring (done by the pipeline agent): media.go consults
`w.mediaAudioRoute(n)` when opening a player's audio; the engine's
MediaHost.OpenAudio uses platform.OpenAudioOrSilent (AudioContexts reach
the speakers through it).

## Content blocking (contentblock agent, 2026-12-23)
- Script-initiated requests (fetch, XHR, beacon, workers, media) use
  `w.ctx` (context.Background-based), so they do not carry the document's
  `contentblock.Page`; the blocker then falls back to the latest page of
  the request's TopLevel URL (correct counts in the common case). A host
  hook for a base context (e.g. `Host.BaseContext() context.Context`, the
  engine passing `ds.ctx` without its cancel) would make the attribution
  exact, including two tabs on the same URL.

## PDF viewer (feat-pdfview, 2026-12-23)
- The engine now shows PDFs in a built-in viewer (engine/pdfview.go):
  `navigator.pdfViewerEnabled` (globals.go) should return true, and
  `navigator.plugins` / `navigator.mimeTypes` should list the five
  standard "PDF Viewer" plugins with application/pdf and text/pdf, as the
  HTML spec requires when the viewer is supported (Chrome does this).

## Media elements, MSE, text tracks (media pipeline agent, 2026-12-23)
media.go / media_mse.go / media_tracks.go / media_misc.go; Chromium
behaviour pinned by testdata/oracle/media (5 pass, 3 known failures that
belong to containers, see media/TODO.md) and webapi/media_test.go.
- Done for the audio agent's request: the element's audio goes to
  `w.mediaAudioRoute(n)` when routed (MediaElementAudioSourceNode), and
  createMediaElementSource on a playing element reopens the output there
  (one call added in webaudio.go: `w.mediaRouteChanged(el)`).
- YouTube readiness (API surface checked by TestMediaYouTubeSurface):
  MSE with VP9/AV1 + Opus WebM and AV1 + AAC fMP4 is supported
  (isTypeSupported ignores width/height/framerate/eotf/channels params as
  Chromium does). Not provided: H.264 (`avc1` → false: YouTube's
  progressive fallback itag 18 and some live streams need it; no decoder),
  EME key systems (requestMediaKeySystemAccess rejects; DRM videos and
  some music content fail), captureStream (MediaStream), `remote`
  (RemotePlayback: no cast button), WebAssembly (out of scope; YouTube
  does not need it for playback). MSE in dedicated workers
  (`MediaSource.canConstructInDedicatedWorker`, MediaSourceHandle) is not
  implemented; YouTube feature-detects it and stays on the main thread.
- Not done: playing a live YouTube page end to end in the engine (needs
  the full site: Polymer, service worker, big scripts); the pieces were
  checked separately (oracle cases, real-file pipeline tests).
- Security review CK-1/CK-2/CK-3 fixed: media and track requests use the
  document (docURL, topDocURL, addrSpace) instead of the `<base>` URL;
  `crossorigin` media loads are CORS checked (secfetch.Check on the final
  response; Origin is not reset to "null" after a cross-origin redirect);
  tracks are fetched through secfetch in same-origin mode, or CORS when
  the media element has crossorigin (TestMediaRequestContext). CSP
  media-src is checked (csp.go).
- Security review 3 (2026-12-23): media fetches go through
  secfetch.FetchStream (per-hop CORS/tainting; the CK-2 note above about
  the final response only is superseded); per-load origin-clean state
  (`mediaProv`) silences MediaElementAudioSourceNode for cross-origin
  no-CORS media (M1), sanitizes MediaError.message (M6) and pins Range
  resumes to the first response's origin (M7); muted-play-then-unmute
  pauses (M3); Web Audio buffer budget (webaudio_budget.go, M4);
  MediaSource URL cap per window (M8). Tests: engine/sec3_media_test.go.
  Leftovers (M4): no budget yet for DelayNode/ConvolverNode lines,
  progressive ByteSource buffers (up to 512 MiB per element, also with
  preload=metadata). MSE frames are budgeted per page and process since
  the 2026-12-24 re-audit (MR-2: media/mse budget.go, mseBudget in
  media_mse.go, limits scaled in engine/membudget.go); detach and
  removeSourceBuffer drop the frames. Not yet charged: bytes a segment
  parser holds for an incomplete segment. When
  drawImage(video), HTMLMediaElement.captureStream or VideoFrame land
  they must check the element's `mediaProv` (Chromium: captureStream of
  cross-origin media throws NotSupportedError). MediaRecorder
  (mediarecorder.go) records MediaStreams only, whose sources are
  origin-clean already (tainted canvases refused or stopped, Web Audio
  destinations get zeros for media that is not origin-clean).
  - WebCodecs (2026-12-24): `new VideoFrame(video)` goes through
    `imageSource` -> `videoImageSource`, which checks `mediaProv`
    (SecurityError for media that is not origin-clean).
- Leftovers: VTT regions (`VTTRegion`, `region` is always null), cue
  rendering uses simple positioning (no line/position snapping avoidance
  between overlapping cues), `audioTracks`/`videoTracks` lists are
  read-only single entries (no switching between multiple tracks).

## postMessage per-task cost (dogfix3-freeze, 2026-12-23)

- BenchmarkYieldTask* (messaging_bench_test.go, a lab host): MessageChannel
  ~10 µs and 29 allocations per message, window.postMessage ~10 µs (was
  24 µs and 27 KB: the structured clone allocated a 128-sval block for
  every message; blocks now grow from 2), setTimeout(0) ~2 µs. Not a
  bottleneck for React's 5 ms slices; remaining per-message allocations:
  a frozen empty `ports` array (Object.freeze turns it into a dictionary)
  and the EventData Values map per MessageEvent.

## scroll behavior: smooth (engine request, 2026-12-23)
- scrollTo/scrollBy/scrollIntoView({behavior:'smooth'}) and CSS scroll-behavior:smooth scroll
  instantly (scrollintoview.go). The engine now animates wheel scrolls on the compositor
  (compositor.go scrollAnim, Chromium's curve); once the engine has a loop-side smooth scroll
  entry point (engine/TODO.md), route behavior:'smooth' (and reduced motion: instant) to it.

## Capture and WebRTC host contract (PERM-UI requests, 2026-12-23)
The engine implements `CaptureHost`, `CaptureIDHost` (`PageDeviceID`) and `RTCHost` on every
document's host (engine/capture.go, rtc.go):
- WEB-MEDIA (mediadevices.go `installMediaDevices`): also require the optional
  `interface{ CaptureAvailable() bool }` to return true before installing navigator.mediaDevices.
  It is false while the WebRTC pref is off (D5) and for opaque/insecure documents; without the
  check the interface is visible with the pref off (requests still fail with NotAllowedError).
- WEB-MEDIA: getDisplayMedia: the engine consumes the transient activation in
  RequestDisplayCapture (webHost does not implement ActivationConsumer); keep the binding's
  hasTransientActivation pre-check, do not add another consumer.
- WEB-MEDIA: the engine's built-in capture sources (engine/tabcapture.go) are placeholders; register
  your platform adapters (media/mstream/capturesrc) with `engine.SetCaptureSources` (interface
  `engine.CaptureSources`: Camera, Microphone, Display). Tracks are created by the engine with
  `mstream.NewTrack`; mstream's refcount stops the source after the last track (clones included),
  the engine observes `Source.OnEnded` for the indicators.
- webapi owner (clipboard.go `permissionState`): answer "camera", "microphone" and
  "display-capture" from `CaptureHost.PermissionState(name)` when the host implements it (it
  returns "granted", "denied" or "prompt"; today these names are always "denied"); fire `change`
  on PermissionStatus objects when the state changes (the engine can add a notification hook if
  needed).
- API-INTEROP: close every RTCPeerConnection of a window in `Window.Close` (the engine calls it
  when a document is destroyed: navigation, frame removal, tab close) and report "webrtc" from
  `BFCacheBlockers` while a peer connection is open.

## WEB-MEDIA (seat 12) requests, 2026-12-23
APPLIED 2026-12-23 (by seat 13 for the coordinator): installMediaCapture in installExtAPIs and all
media.go hooks below; the play() promise now resolves after canplaythrough when both come from one
readyState change (notifyPlayingDeferred). mediastream_export_test.go is emptied (the installer
runs from installExtAPIs) and can be deleted. Still open: the canvas items at the end.
Exact patch (applies cleanly today; tested in a scratch copy with the srcObject tests in
media_stream_src_test.go, which skip until it lands):
- ext_install.go, after `w.installWebAudio()`: `w.installMediaCapture()` (MediaStream,
  MediaStreamTrack, navigator.mediaDevices, Web Audio stream nodes, canvas.captureStream; must run
  before `installRTC` so the RTC bindings find the MediaStream classes).
- media.go `selectResourceStable`, "object" case, after `m.currentSrc = ""`:
  `if m.attachMediaStream() { return }`.
- media.go `teardown()`, first line: `m.detachMediaStream()`.
- media.go `VideoFrame`, after the `m, ok := ...` line:
  `if ok && m.w == w { if img, gen, live := w.liveVideoFrame(m); live { return img, gen } }`.
- media.go `autoplayAllowed()`, first line: `if m.srcIsMediaStream() { return true }`
  (Chromium exempts MediaStream playback from the autoplay policy).
- media.go `seek()`, first line: `if m.srcIsMediaStream() { return }` (not seekable).
- media.go: `m.liveSync()` at the top of `startPlayback()`, after `m.player.Pause()` in
  `pause()`, and after each of the three `player.SetVolume(...)` calls (MediaCommand "volume",
  setMuted, the volume setter) — it passes play state and volume to the live player.
- media.go `mediaClose()`, first line: `w.closeLiveMedia()`.
- Note (media.go owner): Chromium resolves the play() promise after `canplaythrough`; ours
  resolves between `playing` and `canplaythrough` (notifyPlaying queues the resolution before
  setReadyState fires canplaythrough). Seen with srcObject; probably the same for files.
- canvas owner (canvas_image.go, `case h.IsHTMLElement("video")` returns an empty source):
  drawImage/createImageBitmap/texImage of a `<video>` should use `w.VideoFrame(h)` (works for
  files and MediaStreams; origin-clean unless the media is cross-origin without CORS). Design
  b.2 needs live video drawn to canvas (background effects).
- canvas owner: a cheap "bitmap changed" generation on `surface` would let canvas.captureStream
  skip its per-tick byte comparison of the bitmap.

## API-INTEROP (seat 13, WebRTC bindings) requests, 2026-12-23
APPLIED 2026-12-23: installRTC in installExtAPIs, rtcClose in Window.Close, "webrtc" in
BFCacheBlockers. Still open: the domExceptionOf item (last bullet).
The bindings are in webapi/rtc_*.go (owned by seat 13) and are tested through test hooks
(rtc_export_test.go). Three lines in webapi-owner files expose them to pages:
- ext_install.go, after WEB-MEDIA's `w.installMediaCapture()` (which must come first so the RTC
  bindings use the real MediaStream classes): `w.installRTC() // rtc_install.go: RTCPeerConnection, ...`.
  It defines nothing unless the host implements `RTCHost` and `RTCEnv()` returns non-nil (the
  engine returns nil while the WebRTC pref is off), so feature detection fails cleanly.
- window.go `Close()`, next to `w.mediaClose()` (before `w.rt.Interrupt`): `w.rtcClose()` (closes
  every RTCPeerConnection of the window without events: navigation, frame removal, tab close).
- bfcache.go `BFCacheBlockers()`: `if w.rtcBlocksBFCache() { r = append(r, "webrtc") }` (Chromium
  blocks the back/forward cache while a peer connection is open; closed ones do not block, see the
  WPT back-forward-cache-with-*-webrtc-connection tests).
- events.go `domExceptionOf`: RTCError subclasses DOMException but its host is `*rtcErrorHost`
  (it embeds dom.DOMException). rtc_events.go shadows name/message/code getters on
  RTCError.prototype for now; accepting `interface{ DOMException() *dom.DOMException }` hosts there
  would let the inherited getters (and structured clone of RTCError) work as they are.

## M2 boot surveys: page-facing gaps (LEAD-PC, 2026-12-23)
Our binary (-webrtc, fake devices) on meet.jit.si, a public Jitsi instance and whereby.com. No
accounts; a few joins, left at once. Owners: WebAudio (webaudio*.go) and API-INTEROP (rtc_*.go).
- DONE 2026-12-23 (webaudio_worklet.go, see "AudioWorklet" below). Was: AudioWorkletNode /
  audioContext.audioWorklet are missing. Whereby's app bundle dies at boot:
  "Uncaught ReferenceError: AudioWorkletNode is not defined" at module scope (a class that extends
  it), so nothing past the room-not-found page can run. Meet and Teams load AudioWorklet processors
  too (noise suppression, level meters). Defining an AudioWorkletNode whose addModule rejects would
  not help Whereby: its bundle needs the class at load time. That needs a real AudioWorklet, which
  is a WebAudio milestone item (render-thread JS realm; see the M2/M3 rows of the videoconf design).
- PARTLY DONE 2026-12-23 (webaudio_sink.go): AudioContext.sinkId/setSinkId/onsinkchange exist,
  both setSinkId accept the default output's enumerated id, {type: "none"} mutes; other outputs
  fail with AbortError until the platform can open them ("Audio output devices" below);
  selectAudioOutput is still missing. Was: HTMLMediaElement.setSinkId accepts only ""/"default"; the audiooutput ids that enumerateDevices
  lists get NotFoundError. AudioContext.setSinkId and selectAudioOutput are missing. Jitsi's
  "Audio output manager" uses the default and works; picking a speaker in any app's settings
  would fail.
- WebAssembly is absent. Jitsi says "Failed to initialize Olm, E2EE will be disabled" and goes on;
  that is out of scope (no Wasm, user decision).
- Jitsi's chrome-banner probes chrome-extension:// images. They fail with "not allowed to load
  this URL from a web page", as they do in Chrome without the extension: expected.
- What works on Jitsi: the prejoin preview (fake camera, devices with labels after the grant,
  constraint selection to 1280x720), XMPP over WebSocket, the conference request, Jingle
  session-initiate -> setRemoteDescription/createAnswer/setLocalDescription -> session-accept,
  ICE connected (TURN/TCP relay from the lab, where UDP is blocked), and the SCTP bridge channel
  open with colibri messages flowing.

## Web Audio budget: DelayNode storage (media fuzzing triage, 2026-12-23)

webaudio.(*Context).NewDelay allocates ceil(maxDelayTime x sampleRate) + 257 float32 per channel at
construction (up to 2^26 samples = 256 MB for maxDelayTime 179 s at 384 kHz; the ring grows per input
channel up to MaxBufferSamples per node). webapi/webaudio.go's "DelayNode" constructor does not charge
it to the window/process sample budget (webaudio_budget.go), so a page can create many large delays
without hitting waWindowBudget. Suggested: waFits/waCharge 4 x (ceil(maxDelayTime*rate)+257) bytes
(x2 for the stereo ring a typical graph reaches) with a weak pointer to the node, as for AudioBuffers.

## Done for engine (fs-jstiers, JavaScript tiers, 2026-12-23)
- `Options.ScriptURLAllowed` (window.go, security.go): the engine's
  "first-party only" gate, checked before the fetch and on every URL of
  the redirect chain in `scriptFetchCtx.fetch` (module graph, import(),
  scripts document.write inserts), `importScript` (importScripts) and
  `fetchWorkletModule`; workers and worklets inherit it through
  `workerOptions`. The engine also passes its content-blocking page in
  `Options.NetContext` (contentblock.WithPage), so the blocker no longer
  finds the window's requests by top-level URL (history.replaceState,
  long URLs, two tabs on one URL broke that lookup).
- `documentOpen` keeps the document's scripting flag (it passed
  ScriptingEnabled: true, which html.NewParser writes to the document:
  a frame sandboxed without allow-scripts gained scripts), and
  `runScriptElement`/`runParserScriptElement` refuse to run while
  scripting is disabled. Owner: please review.

- **Credential Management**: only PublicKeyCredential (credentials.go).
  PasswordCredential/FederatedCredential are not exposed; get() without
  publicKey resolves null, store() rejects. Federated identity (FedCM) is
  not planned.

## Request from contentblock (blocker review, 2026-12-23)

- `navigator.sendBeacon` (globals.go, DestEmpty) and `<a ping>` should send
  their requests with a ping destination once netload has one (netload/
  TODO.md: DestPing), so `$ping` / `$beacon` filter rules apply to them.
- Worker fetch/XHR contexts do not carry Options.NetContext (the HTTP
  authentication prompter), so a worker's same-origin 401 fails without
  a prompt (stored credentials still apply). netRequest.loadReq passes
  TopLevel: docURL instead of topURL (netload's auth prompt policy and
  SameSite then see a cross-site frame's request as first-party; doFetch
  through secfetch is right).

## dialog (mcpfix-dialog, 2026-12-23)

showModal/close now use dom's modal dialog list (`Node.SetModal`,
`IsModal`: `:modal`, top layer, inertness). Gaps vs. Chromium: no
"previously focused element" restore on close; when the dialog has no
focusable descendant focus is only dropped (the spec focuses the dialog
itself); no Escape → `cancel`/close for modal dialogs (needs an engine key
hook calling requestClose: engine/TODO.md); no `closedby` light dismiss;
popover/fullscreen interplay with the top layer not modelled.

## AudioWorklet (webaudio_worklet.go, 2026-12-23)
Done: Worklet/AudioWorklet (addModule: CORS fetch + strict JS MIME, blob: URLs of the same origin,
credentials option), AudioWorkletGlobalScope as a separate realm per context (registerProcessor,
currentFrame, currentTime, sampleRate, port, console, MessageChannel, URL, TextEncoder/Decoder,
WebAssembly without the streaming functions, as in Chromium),
AudioWorkletProcessor (port, construction data consumed once), AudioWorkletNode (options in WebIDL
order, processorOptions cloned synchronously, parameterData, port, parameters as AudioParamMap,
onprocessorerror as ErrorEvent), process() on the render goroutine with reused frozen arrays,
a-rate/k-rate params (1 value when flat), the active-source keep-alive rule, one microtask
checkpoint per quantum. Hostile scripts: per-call watchdog (50 ms real-time / 2 s offline),
slower-than-real-time streak (3 s), per-quantum worklet budget (100 ms), 3 ms wait for a busy realm,
5 s task limit, 128 MB heap, 16 realms per page, MessagePort/task queue bounds. Also
OfflineAudioContext.suspend(t)/resume() and MediaStreamAudioDestinationNode audio
(engine tap -> 10 ms chunks -> track sinks, off the engine lock).
WPT webaudio/the-audio-api/the-audioworklet-interface: 191/196 subtests (40/42 files OK) with the
autoplay policy off; see the cmd/wpt item below. Left: WebAssembly.Module clone (3 subtests, no
Wasm), SharedArrayBuffer (needs cross-origin isolation), renderSizeHint, Chromium's
param-getter-overridden quirk.
- DONE 2026-12-23: the WPT runner sets engine.Config.AutoplayWithoutGesture (new per-page
  field), as Chromium's wptrunner runs with --autoplay-policy=no-user-gesture-required; before,
  every test rendering through a real-time AudioContext waited on a suspended context.

Review fixes (2026-12-23, independent review C2/C6/C7/C13/C15/S2-S4): runaway microtasks stop
the realm; slowness is wall-clock debt; finished OfflineAudioContext realms are evicted when a page
needs a slot (they stay idle until then, so messages after rendering still work); close() and
window teardown stop worklets before taking the engine lock; MessagePort deliveries refused by a
full worker loop are retried.
- engine owner: Host.PostTask can drop a task when the page queue is flooded (engine: "dropped N
  document task(s)") without telling webapi; a MessagePort delivery dropped that way leaves its
  message queued until the next message to that port. Implementing webapi.TaskTryPoster
  (TryPostTask reports refusal) on the engine host lets messaging.go retry it, as for workers.

## Audio output devices (setSinkId), 2026-12-23
platform.AudioConfig has no device field and only the Windows backend and the headless fakes
enumerate outputs (Pulse and CoreAudio list none). setSinkId therefore accepts "", "default" and
the first enumerated audiooutput (taken as the default) and plays on the default device; other
listed outputs reject with AbortError. Needed (platform owners): AudioConfig.DeviceID (WASAPI
IMMDeviceEnumerator::GetDevice, Pulse sink name via the stream's device argument, CoreAudio
kAudioOutputUnitProperty_CurrentDevice) and Pulse/CoreAudio output enumeration; then
waCheckSink/webaudio.Options can pass the id through and AudioContext.setSinkId can reopen the
output. selectAudioOutput() also needs a host prompt.

## WebAuthn globals in insecure frames (credentials.go / window.go owner)

`Window.secureContext()` checks only the top-level window, so an `http:`
iframe inside an `https:` page still gets `navigator.credentials` and
`PublicKeyCredential` (HTML says a frame is a secure context only if it and
all its ancestors are). Ceremonies there are refused by the engine
(`secureContextChain`), so this is an API-shape difference, not a hole; the
fix belongs in `secureContext()` (it gates other [SecureContext] APIs too).

## Cross-origin isolation (coi-policy, 2026-12-24; webapi/coi.go)

- Service workers (sw_*.go, added the same day) run with the registry's
  base Options: never cross-origin isolated, default embedder policy. Per
  spec a service worker's embedder policy is its own script response's
  COEP (and its agent cluster is isolated when that is compatible with
  isolation); responses a service worker supplies to an isolated client
  must still pass the client's CORP check (Fetch runs it on service
  worker responses too). Neither is wired yet: the SW fetch path
  (`netRequest.sw`) returns before `coiFetch.check`.
- No SharedWorker. The spec would base its isolation on its own response
  COEP, not on the creator.
- DONE 2026-12-24 (coi): SharedArrayBuffer exposure, structured clone of
  SABs and shared Wasm memories are gated on `(*Window).CrossOriginIsolated()`
  (isolation.go). Left: SharedArrayBuffer over BroadcastChannel between
  same-cluster windows (same-origin frames) is refused at
  deserialization only if the cluster differs; not tested against
  Chromium. Service workers are never isolated, so SAB is absent there
  (Chromium: a service worker's isolation follows its own COEP).

## Web Storage (webstorage, 2026-12-24)

- Lone surrogates in Storage keys and values become U+FFFD: Go strings
  from `js.Value.StringValue`/`ToString` are valid UTF-8 (needs a js API
  to get and make strings as WTF-8; the profile's JSON files would also
  need to keep them). WPT storage_setitem: 6 subtests.
- internal/wpt: the runner has no popups (no `OnNewTab`), so the
  window.open webstorage tests time out (sessionStorage copy into an
  opened window is untested there); webstorage is in no suite yet (run
  it as a path: `cmd/wpt webstorage`).
- A storage event queued just before its window is frozen for the
  back/forward cache runs after the restore (the engine defers the
  task); Chromium drops it. Events are never queued for a frozen window.

## Service Workers (sw, 2026-12-24)

- netload has no `DestServiceWorker`: worker scripts are fetched as
  `DestScript` with a `Service-Worker: script` header (Sec-Fetch-Dest is
  "script", Chromium sends "serviceworker").
- Dedicated workers of a controlled page are not clients: their fetches
  go to the network (Chromium routes them through the page's worker).
  No SharedWorker clients.
- A redirect inside netload (navigation or frame fetch falling back to
  the network) is not dispatched again to the service worker of the
  redirect target; only the first URL and worker-made redirects are.
- EventSource, sendBeacon and webapi's own script fetches (module
  imports, importScripts of dedicated workers) are not intercepted.
- Navigation preload: on fallback the preload response is used; the
  request is made with engine's loader without the navigation's
  per-hop CSP/HTTPS-Only hooks (it is a GET of the same URL).
- `WindowClient.focused` is false unless the host reports focus (no
  host hook yet); `ancestorOrigins` is empty.
- Background Sync fires once at registration; no retry on reconnect.
- profile/idb/kv: a value-length read without the body would let
  swstore skip reading every body at first load.

## Image orientation and WebGL unpackColorSpace (imgorient, 2026-12-24)

- canvas_orient.go: 2D drawImage/createPattern of an <img> or SVG <image>
  follow the canvas element's computed image-orientation through the
  optional ImageDrawHost (engine); createImageBitmap, WebGL and VideoFrame
  always use the upright image.
- createImageBitmap imageOrientation "none" is treated as "from-image"
  (HTML renamed it; the WebGL CTS exif-orientation expects that). WPT
  html/canvas/element/manual/imagebitmap/createImageBitmap-exif-
  orientation_none.html still asserts the old meaning (EXIF ignored) and
  fails 7/8 by design.
- An ImageBitmap does not keep the source's EXIF orientation separately,
  so drawImage(bitmap) on an image-orientation:none canvas draws it
  upright (Chromium draws it unrotated; WPT tentative
  drawImage-from-bitmap-swap-width-height-orientation-none).
- ImageBitmapRenderingContext ("bitmaprenderer") is missing: WPT
  imagebitmap-renderingcontext 1/52, image-orientation-none-cross-origin-
  canvas-bitmaprenderer times out.
- webgl_unpackcs.go: TexImageSource uploads convert to
  gl.unpackColorSpace (sRGB <-> Display P3, 8-bit fast path for RGBA/NRGBA,
  16-bit otherwise). A canvas whose 2D context was created with colorSpace
  "display-p3" is still treated as sRGB (the context stores the colour
  space only).

## OffscreenCanvas in workers (offscreen, 2026-12-24)

Done (offscreen_xfer.go, canvas_bitmaprenderer.go): OffscreenCanvas is
transferable (structured clone with transfer: windows, dedicated
workers, worker to worker; same agent cluster only, service workers
refused), placeholder commits after each worker task/timer pass/rAF,
async placeholder resize, origin-clean flag carried in frames, page-wide
canvas budget shared with workers (canvasShared), cleanup on worker
close/terminate and page close, ImageBitmapRenderingContext.
Open:
- GPU WebGL in workers: done (2026-12-24). workerConfig.useGPU captures
  the creator's webglGPUAllowed() at Worker construction; workerHost
  implements WebGLGPUPolicy from it; gpue2e test webgl_gpu_e2e_test.go
  (worker-owned and transferred OffscreenCanvas). Note: engine's
  WebGLUseGPU records a decision per worker even without WebGL.
- Compositor path without the page loop: engine/TODO.md "compositor hook
  for worker canvases" (PlaceholderFeed is ready).
- Setting the width/height attributes of a placeholder from script
  resizes its box: layout reads the attributes (layout/replaced.go
  replCanvas); the spec (WPT offscreencanvas.placeholder.size) wants the
  OffscreenCanvas size. Needs layout to ask the provider for a
  placeholder's natural size.
- getContext option conversion order (WPT
  getContext-options-reentrancy): options are converted after the
  placeholder/detached checks and not when the context exists already;
  glAttributes (webgl.go) still throws a TypeError for a non-object
  options argument (2d and bitmaprenderer ignore it, per spec).
- ImageBitmapRenderingContext alpha:false is not applied when the
  canvas is displayed (pixels read back unchanged, as in Chromium).
- Origin-keyed agent clusters and SharedWorker do not exist, so those
  WPT agent-cluster subtests fail.

## WebRTC Encoded Transform (callsx, 2026-12-24; webapi/rtc_transform.go)
RTCRtpScriptTransform, RTCRtpScriptTransformer, RTCTransformEvent and RTCEncoded{Video,Audio}Frame
(windows with WebRTC, and dedicated workers). Edits outside the WebRTC files, for their owners:
- clone.go `message.deliver` and messaging.go `deliverMessage`: a message with `deliver` set runs it
  in the receiving realm with the deserialized data instead of firing a message event (the
  transform's options reach the worker through its implicit port, so transferred ports work and
  the rtctransform event comes after the worker's script ran, as in Chromium).
- worker_scope.go `installWorkerAPIs`: `w.safeInstall("webrtc encoded transforms", w.installRTCWorker)`.
- Open: no transferable ReadableStream/WritableStream in clone.go (only needed for the removed
  createEncodedStreams pattern `worker.postMessage({readable, writable}, [readable, writable])`);
  no structured clone of RTCEncoded*Frame (Chromium clones them within an agent cluster).
- Fetch Metadata of worker scripts (2026-12-24, from netload echo-server
  comparison): new Worker('/w.js') sends Sec-Fetch-Dest: script and
  Sec-Fetch-Mode: no-cors; Chromium sends Sec-Fetch-Dest: worker (or
  sharedworker / serviceworker) and Sec-Fetch-Mode: same-origin.
  worker_scope.go passes Mode secfetch.SameOrigin but internal/secfetch
  does not forward the mode as Sec-Fetch-Mode, and netload derives
  Sec-Fetch-Dest from DestScript. Fix: set both headers on the worker
  script request (netload keeps caller-set Sec-Fetch-* values), or add
  worker destinations to netload.Destination.
- (timer throttling, 2026-12-24; timerthrottle.go) Not done from
  Chromium's policy: (1) a same-origin frame that changes the page title
  or favicon while intensively throttled gets 1 s wake-ups for 3 s
  (kTimeToInhibitIntensiveThrottlingOnTitleOrFaviconUpdate); (2) the
  CPU budget and the last intensive wake-up live on the top window, so
  a navigation of the top document starts them afresh (Chromium keeps
  them per page); (3) the intensive grace (1 min loaded, 5 min loading)
  is chosen when the page is hidden and not revised when it finishes
  loading while hidden; (4) WebTransport and WebUSB, once implemented,
  must count in Window.ThrottleOptOut (Chromium's
  DisableAggressiveThrottling features). Web Locks, IndexedDB and
  WebSockets do not opt out (Chromium removed the WebSocket opt-out;
  locks and IndexedDB only affect freezing).

## From css (memcss, 2026-12-24): read rule declarations through the accessor
- (Done 2026-12-24 by memcss on memlead's decision, and css now keeps the
  text: never read `.Decls` of a `*css.StyleRule` or
  `*css.NestedDeclarationsRule`; css TestNoDirectDeclsReaders checks it.)
  cssom.go reads `(*css.StyleRule).Decls` in two places (`ruleDecls` and the
  CSSStyleRule selectorText setter). css is about to keep the declarations
  of author and user sheet rules as source text (`Decls` nil, 40 MB less on
  an amazon page; css/TODO.md "Parsed sheet memory"): both must become
  `r.Declarations()` (exists now, same result today) before css switches
  that on.

## From css (memcss, 2026-12-24): cssText of a style rule is parsed on every read

- css keeps the declarations of author style rules as source text. The
  `style` object of a rule parses it once (`ruleHost.style` keeps the
  block), but the `cssText` getter of a rule (cssom.go, `rule.CSSText()`)
  parses the rule text on every read: 6.4 us per rule against 1.9 before
  (20 000 rules: 129 ms against 38). A script that walks
  `document.styleSheets` once does not notice; one that reads cssText of
  the same rules again and again would. If such a page shows up, keep the
  serialized text on the rule wrapper (`ruleHost`) and drop it where the
  wrapper's rule is replaced (`replaceWith`, `setDecls`, `replaceKeyframe`,
  insertRule/deleteRule inside the rule).

## Removed media elements and unrevoked MediaSource URLs (2026-12-24)

- media_gc.go lets a removed, idle, unreferenced <video>/<audio> be
  collected and closes its player. An element whose MediaSource object URL
  was never revoked stays alive: msURLs -> mediaSource -> el is strong (a
  20-player rotation without revokeObjectURL still keeps about 11 MB of
  frames per 720p player). Fix idea: hold mediaSource.el weakly and detach
  the MediaSource (releasing its SourceBuffers) from a task posted by the
  element's cleanup.

## Chromium-shaped stubs (report unavailable)

APIs that are present, with Chromium 156's shape, but return a constant
or "unavailable" answer instead of real behaviour. Each has a `// Stub:`
comment at its definition. Listed so that a real implementation can
follow.

- `battery.go` (navigator.getBattery, BatteryManager): always charging,
  level 1, chargingTime 0, dischargingTime Infinity; no change events.
  Needs a battery backend per platform (UPower, IOKit, the Windows power
  API, Android BatteryManager) that pushes changes to windows.
- `chromeobject.go` (window.chrome): chrome.app always says no app is
  installed (isInstalled false, getDetails null, installState
  "not_installed", runningState "cannot_run"); would need Chrome app
  support, which is out of scope. loadTimes() and csi() report real
  timings, except firstPaintAfterLoadTime (always 0) and
  wasAlternateProtocolAvailable (always false), which need the engine to
  record a paint after load and Alt-Svc availability. chrome.runtime and
  the other extension APIs are absent, as on ordinary pages.
- `plugins.go` (navigator.plugins, navigator.mimeTypes): the standard's
  fixed PDF viewer lists (five plugins, two MIME types), shown when the
  host has an inline PDF viewer. No plugin can be loaded; nothing more is
  planned (the platform has no plugins).
- `permissions.go` (navigator.permissions.query): "denied" for features
  that are not implemented (geolocation, MIDI, sensors, wake locks, local
  fonts, idle detection, window management, keyboard and pointer lock,
  payment handlers, background fetch, push, captured-surface-control,
  local network access). Each needs the feature, then a prompt and a
  stored decision.
- `screenorientation.go` (screen.orientation): angle always 0, lock()
  always rejects with NotSupportedError. Needs the display rotation from
  the platform, and an orientation lock on Android.
- `uadata.go` (navigator.userAgentData.getHighEntropyValues): model and
  platformVersion are "", wow64 false, on every machine. Chromium reports
  the OS version (and the model on Android); would need the platform
  version from each OS backend, subject to the client-hints privacy
  policy.
- `globals.go` (navigator.maxTouchPoints): always 0. Needs the touch
  digitizer count from the platform.
- `netload/clienthints.go` ChromeFullVersion (Sec-CH-UA-Full-Version and
  userAgentData full versions): a fixed Chrome 156 build number, part of
  the Chrome identity rather than a measurement; it moves with the
  Chrome major version the identity claims.
- `webgl/params.go` (WebGL VENDOR, RENDERER and the
  WEBGL_debug_renderer_info strings): fixed SwiftShader strings, the same
  for every user (privacy), not the real GPU. A real report would come
  from the GPU helper's driver, which would make users identifiable; any
  change is an owner decision. (webgl package: noted here, no comment
  added there.)

APIs that Chromium 156 exposes on desktop, added with Chromium's
interfaces, members and gating but answering as Chromium does on a machine
without the hardware, model, engine or permission. `grep -n "Stub:"
webapi/*.go` finds them. Common code: chromeapis.go (installChromiumAPIs,
installChromiumWorkerAPIs, featureEnabled, ifaceShell); interface shells
in chromeshells.go.

- navigator.gpu (WebGPU). Today: requestAdapter() resolves null (after
  Chromium's option validation); getPreferredCanvasFormat() "rgba8unorm"
  ("bgra8unorm" for Windows/macOS identities); wgslLanguageFeatures is
  Chromium's 13-entry set; GPUAdapter, GPUDevice, ... exist without
  instances; GPUBufferUsage etc. constants. Where: gpu.go installGPU,
  chromeshells.go gpuShells. Real implementation: a WebGPU stack (WGSL
  compiler, validation, a GPU backend in the sandboxed GPU helper with
  Vulkan/Metal/D3D12), adapter info privacy review (Chromium buckets
  vendor/architecture). Missing even as a stub: canvas.getContext('webgpu')
  (Chromium returns a GPUCanvasContext even without an adapter; canvas
  owner), and the constructible GPUValidationError, GPUOutOfMemoryError,
  GPUInternalError, GPUPipelineError, GPUUncapturedErrorEvent. Sites:
  WebGPU demos and engines (three.js, Babylon.js, ML runtimes like
  transformers.js/ONNX Runtime Web), which fall back to WebGL on null.
- navigator.keyboard (Keyboard Map / Keyboard Lock). Today: getLayoutMap()
  resolves Chromium's US-layout map (48 entries, its order) unless the
  host implements KeyboardLayoutHost; lock() validates and resolves but
  never captures keys; frames: Chromium's SecurityError /
  InvalidStateError. Where: keyboard.go installKeyboardMap. Real
  implementation: the platform layers report the OS layout
  (KeyboardLayoutHost: XKB keymap on Linux, TIS on macOS,
  GetKeyboardLayout on Windows; platform owner) and the engine captures
  system keys (Escape, Alt+Tab) while a locked document is fullscreen,
  with the usual hold-Escape exit. Sites: games and remote desktops
  (keyboard hints, key capture in fullscreen), Cloudflare-style probes.
- Summarizer, Translator, LanguageDetector, LanguageModel (built-in AI;
  Writer, Rewriter and Proofreader are not in Chromium 156 desktop by
  default, not added). Today: availability() validates options and
  resolves "unavailable"; create() rejects NotSupportedError with
  Chromium's messages (NotAllowedError in frames without allow=).
  Chromium on a capable desktop says "downloadable" instead (measured);
  we say what Chromium says on a device that cannot run the model. Where:
  builtinai.go installBuiltinAI. Real implementation: an on-device model
  (download, storage, quota, execution off the main thread), a language
  pack service for Translator/LanguageDetector, user activation for
  downloads, per-site Permissions Policy features in the engine, a
  privacy review (inputs stay local). Sites: summarization/translation
  widgets, chat features that fall back to a server.
- speechSynthesis (Web Speech synthesis). Today: getVoices() empty,
  voiceschanged once; speak() errors "not-allowed" without sticky
  activation, else each queued utterance fails "synthesis-failed".
  Where: speech.go installSpeech. Real implementation: a TTS backend
  (speech-dispatcher over D-Bus on Linux, AVSpeechSynthesizer on macOS,
  SAPI/WinRT on Windows, Android TextToSpeech), voice list (fingerprinting
  surface: Chromium exposes it), audio output through the media stack.
  Sites: accessibility readers, language learning, games. Not added:
  SpeechRecognition (Chromium exposes it; needs a recognizer).
- navigator.hid / .usb / .serial (WebHID, WebUSB, Web Serial). Today:
  getDevices()/getPorts() resolve []; request* reject SecurityError
  without a user gesture, else end as a closed chooser (USB/Serial
  NotFoundError, HID []); "hid"/"usb"/"serial" Permissions Policy
  (default 'self'); device interfaces exist without instances. Where:
  devices.go installDevices, chromeshells.go deviceShells. Real
  implementation: a device chooser UI, per-origin grants in the profile,
  OS access (hidraw/usbfs/tty with udev permissions on Linux, IOKit on
  macOS, SetupAPI/WinUSB on Windows) in a separate process, a security
  review (device firmware attack surface). Sites: microcontroller IDEs,
  firmware flashers, security keys tools, 3D printers. navigator.bluetooth
  is not exposed by Chromium 156 on Linux desktop by default: not added.
- Element.computedStyleMap() (CSS Typed OM, partial). Today: a live
  StylePropertyMapReadOnly over our computed styles (our longhands in
  Chromium's order, then custom properties); CSSKeywordValue /
  CSSUnitValue for the properties Chromium reifies so (typedOMReified,
  measured), CSSUnparsedValue for custom properties, plain CSSStyleValue
  otherwise; CSSNumericValue math for one unit only. Where: typedom.go
  installTypedOM, computedStyleMap. Missing: CSSTransformValue (and its
  components), CSSPositionValue, CSSImageValue, CSSMathValue family
  (mixed-unit math then works), CSSVariableReferenceValue, CSSUnparsedValue
  indexed access, attributeStyleMap / CSSStyleRule.styleMap
  (StylePropertyMap writes), parseAll splitting list values. Sites: Houdini
  demos, animation libraries that read typed values.
  Known value differences from Chromium (measured): transform reads as our
  computed matrix() (Chromium keeps the function list, as a
  CSSTransformValue); border-*-width of a style-none border is 0px (spec
  computed value; Chromium reports 3px); the default font-family is the
  engine's ("serif" vs Chromium's "Times New Roman").
- Permissions Policy: featureEnabled asks a host implementing
  PolicyFeatures/PolicyAllows when it lists the feature, else applies the
  default allowlist 'self' (disabled in cross-origin frames, allow= not
  evaluated). engine/permpolicy.go knows only the capture, autoplay and
  passkey features: it needs "keyboard-map", "hid", "usb", "serial",
  "summarizer", "translator", "language-detector", "language-model"
  (default 'self') so that allow= enables them in frames (engine owner).
- Not added (Chromium 156 desktop has them): navigator.xr (isSessionSupported('immersive-vr') false,
  'inline' true), navigator.wakeLock (request() resolves a sentinel),
  navigator.virtualKeyboard, navigator.presentation, navigator.ink,
  navigator.devicePosture, navigator.login, navigator.managed,
  navigator.windowControlsOverlay, navigator.scheduling,
  navigator.storageBuckets.
- Permissions Policy features the host does not enforce (featurepolicy.go):
  the document's policy lists Chromium 156's feature names
  (chromiumPolicyFeatures) with the default allowlist 'self' (allowed in
  the top-level document and same-origin frames; allow= not evaluated);
  iframe element policies report only the host's features. Real
  implementation: the engine's policy (engine/permpolicy.go) knowing every
  feature with its default allowlist ('*' for sync-xhr, ch-ua, ch-ua-mobile,
  ch-ua-platform, ...) and parsing allow= for them (engine owner).
- performance.memory (memoryinfo.go): the owning window/runtime's
  approximate memory use, bucketized and cached per window for 20 minutes
  (cleared on Window.Close) as Chromium does without
  --enable-precise-memory-info; totalJSHeapSize is used + 25% (no separate
  committed-heap figure); jsHeapSizeLimit is Chromium's 64-bit desktop
  constant.
- Content-blocker scriptlets (scriptlets*.go, scriptlets_safety.go):
  "list content is never code" is enforced unconditionally for trusted
  and untrusted lists alike. `trusted-replace-node-text` never edits
  executable `<script>` elements (classic, module, SVG, importmap,
  speculationrules; the former 64-byte edit threshold is removed) while
  remaining allowed on non-executable data blocks; `set-attr` /
  `trusted-set-attr` rejects `on*`, `srcdoc`, executable URL schemes
  (case/whitespace/entity-insensitive via `whatwgurl`), dangerous `style`
  values, and script-loading element attributes; response-rewriting and
  argument-replacing trusted scriptlets reject executable resources and
  code/HTML/attribute sinks. Skipped rules are counted in
  `Window.ScriptletStats().SkippedExecutable` and reported via
  `Options.OnSkippedScriptlet`.

## Ideas from other engines (2026-12-26)

Merged from independent-engine studies (pure Go, no `unsafe` struct-offset
reads). Gain figures are study estimates to confirm with benchmarks before
landing.

- **Opt hot read-only DOM getters into `js` lightweight `fastGet`**: Once
  `js` adds an optional panic-free `fastGet func(*Runtime, any) (Value,
  bool)` hook on `funcData` (see `js/TODO.md`), opt the top ~20–30 trivial
  read-only DOM getters (`nodeType`, `nodeName`, `parentNode`,
  `firstChild`, `lastChild`, `nextSibling`, `previousSibling`,
  `ownerDocument`, `tagName`, `id`, `className`, simple `textContent`) into
  it, bypassing `wrapFn` (`defer recover()`, `Call` struct, native stack
  frame) and returning `(_, false)` on brand mismatch to throw the normal
  WebIDL `TypeError` (`webapi/binding.go`, `dom_node.go`,
  `dom_element.go`). Estimated gain: 2x–4x faster per DOM property read in
  traversal-heavy frameworks when paired with prototype watchpoints
  (estimate). Effort: medium. Risk: low (keep anything that can throw,
  allocate unboundedly, or panic on the normal `wrapFn` path). Idea from:
  Ladybird (LibJS / LibWeb).
