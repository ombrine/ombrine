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

## Requests for netload

- A `DestWorker`/`DestSharedWorker` destination for worker script
  fetches (Sec-Fetch-Dest: worker, CSP worker-src). webapi uses
  DestScript for now.

## Requests for the engine

- Provide the canvas bitmap to the layout resource provider through
  `Window.CanvasBitmap` (webapitest does so via `SetCanvasSource`).

## Known gaps in webapi

- No `storage` event. No SharedWorker or service workers (deliberately
  absent: `typeof SharedWorker === "undefined"`, no
  `navigator.serviceWorker`).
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
  as in the spec without a browsing context. `window.event` is always
  undefined.
- ShadowRoot has no `onslotchange` handler property (use addEventListener)
  and no `fullscreenElement`/`pointerLockElement`.
- Selection: a single range (dom.Selection). The engine renders it and
  copies it. `Selection.modify` is a no-op, `execCommand` and `designMode`
  are stubs, and selections inside text controls are not reflected in
  `getSelection()`.
- Frames: WindowProxy objects for other windows are per-runtime proxies.
  Same-origin access goes through a membrane (frames.go): functions and
  objects are forwarded, DOM nodes are wrapped by the accessing window, and
  identity holds per accessing window only (`frames[0].Object !==
  Object`, as in browsers). Cross-origin access allows only the
  cross-origin properties. Exceptions are copied as values. `window.open`
  and `opener` are not supported. `storage` events still don't cross
  windows.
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
- Networking: fetch bodies are buffered (`Response.body` is a byte
  ReadableStream over the received bytes, not a live network stream), and
  a stream request body is read fully before the request is sent. No
  EventSource, no preflight cache, no SRI, and `keepalive` is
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
- Forms: file inputs never have files (`files` is an empty FileList),
  image-button coordinates are (0,0), validation has no UI, and changing
  an input's `type` does not carry the value across value modes. Media
  elements cannot play: `play()` rejects with NotSupportedError.
- Canvas: no `transferControlToOffscreen`/`captureStream`, video frames draw
  nothing, and `premultiplyAlpha`/`colorSpaceConversion` are ignored.
- `<dialog>` has no top layer or inertness.
- Web Crypto (subtle*.go): no ML-KEM/ML-DSA (`encapsulate*`/`decapsulate*`
  are absent; Chromium 156 has them), ChaCha20-Poly1305, X448/Ed448 or
  SHA-3. RSA keys under 1024 bits fail with OperationError (crypto/rsa;
  a `//go:debug rsa1024min=0` in the main package would lift it). RSA
  key generation cannot be interrupted once started (dropped results
  only). `crypto.randomUUID` is not [SecureContext]-gated and
  `Crypto.prototype.subtle` comes after `randomUUID` (globals.go).
  CryptoKey `algorithm`/`usages` return cached objects (spec) where
  Chromium returns fresh ones. RSA-PSS with saltLength 0 uses a blinded
  math/big private operation (not constant time).
- Performance timeline (perf*.go):
  - No frame navigation timing: iframes get the fallback entry, with
    fetch times at timeOrigin. The engine passes NavigationTimingHost data
    only for top-level documents.
  - domInteractive is stamped at DOMContentLoaded, not when parsing ends.
  - `serverTiming` is always empty (Server-Timing is not parsed). There
    are no paint, largest-contentful-paint, event, longtask or
    element timing entries, so `supportedEntryTypes` lists only mark,
    measure, navigation and resource (Chromium lists more).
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
* There is no SVGAnimatedNumber/Enumeration/Transform(List)/Rect
  (viewBox)/PreserveAspectRatio binding: those `animVal`s do not exist or
  are string stubs (`transform` returns an SVGAnimatedString-like object).
  The xlink:href form of `href` has a static animVal.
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
- www.imdb.com: the AWS WAF challenge no longer blocks; the Next.js app
  then crashes with `TypeError: e.has is not a function` (React error
  #423, "Application error: a client-side exception"). Unknown which
  object lacks `has` (candidates: a setlike/maplike platform object or
  URLSearchParams/Headers/FormData `has(name, value)`); needs a debug
  load with stack traces.
- stackoverflow.com: still stuck on Cloudflare Turnstile ("Performing
  security verification"), with `[Cloudflare Turnstile] Unhandled error:
  Uncaught TypeError` repeating; the message carries no detail, so the
  missing API is unknown.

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
## Security review requests (2026-12-22, from SECURITY_STATUS.md top 10)
- (done, netbudget.go; see README "Network and timer limits") [Top 2] Script fetch/XHR/WebSocket fan-out is unbounded (5000 connections, 25k goroutines; 80 unread fetch bodies = 5.1 GB not counted by the JS heap). Queue requests through a per-page scheduler, cap WebSockets (about 255 per profile, 30 pending per host), stop reading a socket above N MiB of undelivered data (no backpressure today), charge buffered bodies to the runtime, and add recover() to the network goroutines (network_fetch.go, network_xhr.go, network_ws.go, fontface.go).
- (done: bounded passes, missed ticks dropped, Interrupt ends the pass) [Top 5] `RunDueTimers` re-arms repeating timers at when+=interval against a fixed now, so a slow setInterval builds a backlog of up to 100k callbacks in one task; Stop and Close cannot end it (Close waited >60 s). Re-arm from the current time (drop missed ticks), give the pass a time budget, and check closed/interrupt between callbacks.
- (done: hook called in the constructor, worker policy, `wsConnect` dials
  through `netload.(*Loader).DialWebSocket` (proxy, bad ports, local
  network access, bounded handshake), pong queue bounded) [Top 10] WebSocket: call host `WebSocketURL` (engine/profilewire.go; mixed content + HSTS) in `wsConnect` and in the worker host; use a proxy-aware dialer (honour HTTP(S)_PROXY like netload); cap handshake headers at 256 KiB; bound the pong queue.

## Request from netload: WebSocket transport (SECURITY_STATUS.md top 10)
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
- Precise accounting needs a streaming body from netload (a reader, or a
  per-request byte callback that can fail the read): today a request
  reserves its whole body limit up front because the bytes are invisible
  until netload returns, so under heavy concurrency later requests get
  smaller limits (the GET retry hides most of it). Requested in
  netload/TODO.md.
- Buffered bytes are a separate per-page budget, not part of the JS
  heap limit: js has no external-memory charge (requested in
  js/TODO.md). Blob/ArrayBuffer copies made from a consumed body are
  then outside both.
- Not scheduled yet: webapi's own dynamic-script fetches (only when the
  engine sets no `OnScriptInserted`), worker script/importScripts/module
  fetches (synchronous on the worker goroutine, one at a time), and
  EventSource does not exist.
- Charges include allocator slack (`cap` of the body buffer, up to about
  2x the length while a buffer grows); decompression holds the raw and
  decoded bodies at once, so a request's transient peak can exceed its
  reservation.
