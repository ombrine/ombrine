# Security status against SECURITY.md

This is our own gap list against the external validator's guidelines in
`SECURITY.md` (80 IDs). It is pragmatic: the guidelines are guidance, not a
strict checklist. Review date 2026-12-22, revision HEAD d3b1672 plus the
working tree at that time. Line numbers are approximate because the tree is
moving, so function names are given where possible.

Status counts: **ok 27, partial 29, gap 14, n/a-by-design 10**.

## 1. Summary

**Overall posture.** Origin and navigation policy is now solid after the
F1–F5 and N1–N9 audit rounds, and the 29 regression probes for the validator's
focused checks all pass. That covers typed opaque origins, javascript:
routing, sandbox inheritance, image and stylesheet provenance, module CORS
and SVG-as-image. Memory safety is good:
- no `unsafe` in hostile-input parsers;
- integer products are checked before allocation;
- recursion depth is capped;
- `-race` is clean on netload, profile, webapi, gfx/text and the engine
  security tests.

The real weaknesses are elsewhere:

1. **Local files.** `file:` documents can read the whole filesystem.
2. **Availability.** This is one process with no OS sandbox, yet there is no
   aggregate budget for network buffers, sockets, goroutines or decoded
   images. Some work cannot be interrupted: native host calls and the timer
   catch-up loop.
3. **Response-type checks.** Missing MIME/nosniff checks, and no CSP or SRI.
4. **Browser-UI identity.** The address bar can be spoofed, and fullscreen
   has no indicator.

### Top 10 gaps (exploitability × impact)

1. **A local HTML file can read any local file and send it out.** CONFIRMED by
   probes (g1, g4).
   - Cause: all `file:` URLs share one tuple origin, and
     `netload.(*Loader).fileAllowed` (netload/netload.go:358) allows any
     request whose initiator is `file:`.
   - Effect: a saved page or mail attachment can `fetch()` or XHR the
     profile's cookie file, `~/.ssh/*`, `/proc/self/environ` and directory
     listings. It can then send them out with `new Image().src`. Symlinks are
     followed.
   - Fix: give each `file:` document an opaque origin, as Chrome does. A
     `file:` document may then only load `file:` subresources by no-cors
     embedding (img, script, style), never read them through fetch/XHR.
     Always deny the profile directory and `/proc`.
   - Owner: netload (policy), engine (origin), webapi.
2. **One page can exhaust the whole browser through network fan-out.**
   CONFIRMED (g2, g3, g4, g5).
   - Script `fetch`, XHR and WebSocket have no per-page or per-host
     concurrency cap: 5000 concurrent connections and 25k goroutines, or
     3000 WebSockets.
   - Response bodies are buffered in Go memory outside the JS heap
     accounting: 80 unread fetches held 5.1 GB while the runtime counted
     1 MiB.
   - WebSocket has no backpressure: 200 × 8 MiB unread messages took memory
     to 1.6 GB.
   - Effect: out-of-memory or file-descriptor exhaustion takes down every
     tab.
   - Fix: a per-page request scheduler (about 6 per host, 256 in total,
     like `engine/fetch.go`); cap WebSockets (about 255 per profile, 30
     pending per host); stop reading a socket above N MiB of undelivered
     data; charge buffered bytes to the page; set `MaxConnsPerHost`.
   - Owner: webapi (`network_fetch.go`, `network_xhr.go`, `network_ws.go`),
     netload (transport).
3. **A page can spoof the address bar.** CONFIRMED (g1 probe).
   - The UI shows a typed URL immediately (ui/browser.go, ~419).
   - A page-initiated navigation (for example from `beforeunload` or a
     timer) then calls `Page.cancelNav` (engine/nav.go:282) on the typed
     navigation. The address bar is never reverted, so the typed bank URL
     stays shown over the attacker's document.
   - Fix: a page-initiated navigation without user activation must not
     cancel a pending browser-initiated one. When a pending navigation is
     dropped, the UI shows the committed URL again.
   - Owner: engine, ui.
4. **Cross-origin non-CSS responses are applied as stylesheets; nosniff is
   ignored.** CONFIRMED (g2 probes).
   - `applySheet` (engine/styles.go:147) has no `text/css` check. A
     cross-origin `text/html` response styled the page, which enables
     classic CSS cross-origin data theft read back through
     `getComputedStyle`.
   - Classic scripts served as `text/plain` with nosniff, or as `image/png`,
     execute.
   - Fix: require `text/css` for stylesheets, except same-origin sheets in
     quirks mode. Block scripts on nosniff with a non-JS type, and block
     `image/`, `audio/`, `video/` and `text/csv` always.
   - Owner: engine.
5. **A runaway `setInterval` wedges the event loop, and Stop and Close do
   not help.** CONFIRMED (g4 probe; code at webapi/timers.go:123).
   - `RunDueTimers` re-arms a repeating timer at `when += interval` against
     a fixed `now`, so a slow callback (forced layout) builds a backlog of up
     to 100,000 callbacks in one task.
   - Nothing between callbacks checks for interrupt or close, so the page
     burned several cores and about 4 GB.
   - `Close` did not return within 60 s; the goroutine outlives the tab.
   - Fix: re-arm from the current time (drop missed ticks); give the timer
     pass a time budget; make interrupt/close sticky across callbacks.
   - Owner: webapi (engine for `StopScript`).
6. **Decoded images have no per-document budget.** CONFIRMED (g3 probe).
   - 40 PNGs, 3.9 MB on the wire, became 3.5 GB of heap. Each image may be
     24–64 Mpx, there are up to 3000 resources per document, and every frame
     has its own allowance. Web fonts (64 MiB each) follow the same pattern.
   - Fix: a per-page decoded-bytes budget with LRU eviction and re-decode,
     plus a browser-wide ceiling.
   - Owner: engine (`images.go`), gfx/text (font cache).
7. **Public pages can reach private networks and bad ports.** CONFIRMED
   (g2 probe).
   - A public `http:` page sent a no-cors POST to port 25 and to
     127.0.0.1.
   - There is no Fetch bad-port list and no local-network policy.
     Loopback is also exempt from mixed content, so https pages can reach
     it too.
   - Effect: CSRF against routers and local dev servers, cross-protocol
     attacks, DNS rebinding. Headless use as a rendering service can also
     reach 169.254.169.254 (EMBED-02).
   - Fix: check bad ports on every hop and on WebSocket. Block
     public→private/loopback subresources, deciding on the resolved IP at
     dial time. Offer an optional strict egress dialer for headless.
   - Owner: netload (webapi for WebSocket).
8. **Fullscreen can spoof the browser.** CONFIRMED by code (g1).
   - Entering fullscreen hides the browser bar with no "press Esc to exit"
     notice (ui/browser.go, ~225).
   - Activation for `requestFullscreen` is a page-wide timestamp that is
     never consumed (engine/fullscreen.go:99), so a page can re-enter right
     after the user presses Esc.
   - Fix: show an indicator on entry; consume per-document activation;
     refuse re-entry for a short time after the user exits.
   - Owner: ui, engine.
9. **Some native host work ignores the script time limit.** CONFIRMED
   (g3, g5 probes).
   - `getComputedStyle` costs O(depth²–³): 22–36 s for one call at 20k–51k
     depth, spent in `css.(*Engine).ancestorFilter` and `parentOf`→`Root`.
   - `Range.cloneContents` took 16 s with 9.5 GB of churn, and filling a
     2M-segment canvas path took 22 s.
   - The tab freezes, Stop has no effect, and the work keeps running after
     close.
   - Fix: cache the ancestor filter and root along the parent chain, or cap
     style depth like layout's `maxBoxDepth`. Poll the interrupt flag in
     style resolution, range cloning and rasterization, and cap path
     segments.
   - Owner: css/style, dom, canvas.
10. **WebSocket bypasses mixed content, HSTS and the proxy.** CONFIRMED by
    code (g2, g3).
    - `engine/profilewire.go` `WebSocketURL` has no caller, so `ws://` from
      https pages works and HSTS hosts are not upgraded. Worker WebSockets
      have no hook at all.
    - `wsConnect` (webapi/network_ws.go:258) dials with its own
      `net.Dialer` and ignores `HTTP(S)_PROXY`, which leaks the real IP for
      proxy users.
    - Handshake response headers are unbounded for 30 s.
    - Fix: call the host hook in `wsConnect` and the worker host; use a
      proxy-aware dialer; wrap the handshake reader in a 256 KiB limit.
    - Owner: webapi.

**Next tier:**
- **Popups.** `openTab` hands the UI a bare URL, so the new tab loads with
  no initiator: SameSite=Strict cookies are sent, `Sec-Fetch-Site` is
  `none` and there is no Referer. Owner: engine, ui.
- **POST replay.** `history.back()` from any page re-submits an earlier
  cross-site POST entry as browser-initiated, without confirmation. Owner:
  engine.
- **No CSP or SRI.** There is no CSP except `frame-ancestors`, and no SRI
  even though `integrity` is reflected (a stub). Owner: engine, webapi.
- **Terminal escapes.** Console, alert, confirm and prompt text reaches
  stderr unescaped, which allows OSC 52 clipboard writes and title spoofing
  in the terminal. Owner: engine, ui, cmd/browser.
- **Self-approving dialogs.** `confirm()`/`prompt()` approve themselves in
  the GUI and in headless mode. Owner: ui.
- **localStorage quota.** There is no global quota or eviction across
  origins, and localStorage is not clearable. Owner: profile.
- **No recover in network goroutines.** webapi network goroutines have no
  `recover()`; a panic there would kill every tab (suspected). Owner: webapi.
- **The process memory ceiling can pick the wrong victim.** It goes by
  JS-measured usage and runs only while script runs (js/memacct.go).
  Owner: js.

## 2. Per-ID status

Status values: ok, partial, gap, n/a (= n/a-by-design).

| ID | Status | Evidence / reason | Pointer |
|---|---|---|---|
| BASE-01 | partial | Threat model is spread across ARCHITECTURE.md and engine/SECURITY.md. Local, same-account and physical attacker limits are not stated: any same-user process can read the profile. | ARCHITECTURE.md |
| BASE-02 | partial | Package ownership is defined; there is no per-feature authority map (not needed at this size). | ARCHITECTURE.md |
| BASE-03 | partial | Stubs remain: `allow-forms` is parsed but not enforced; `integrity` is reflected but not checked. | engine/frames.go:66, webapi/wrap.go |
| BASE-04 | partial | External audits plus a fix log, with no formal gating. Fine for this project. | engine/SECURITY.md |
| BASE-05 | ok | Pure Go; native code only in platform backends; inventory kept. | NATIVE_DEPENDENCIES.md |
| ID-01 | ok | Typed tuple and opaque origins with identity comparison; the zero value fails closed; set once per document. | internal/origin, engine/doc.go `newDocIn` |
| ID-02 | partial | `netload.Resolve` is the one canonicalizer. webapi's URL parser differs on numeric IPv4 forms (fails closed). Long hosts are not elided host-first in the UI. | netload/url.go |
| ID-03 | gap | blank, srcdoc, data: and blob: inheritance is correct, but `file:` documents share one origin and read everything (top 1). | netload/netload.go:358 |
| NAV-01 | partial | Source identity is carried and javascript: is checked at run time. But popups and history traversal lose the initiator, and a sandbox without `allow-scripts` can still run javascript: in a same-origin target. | engine/navsec.go `jsURLAllowed`, policy.go `openTab` |
| NAV-02 | gap | Address-bar spoof through cancellation of the pending navigation (top 3). Error and view-source pages are static and escaped. Userinfo is kept in the bar on error pages. | engine/nav.go:282 |
| NAV-03 | ok | Stale tasks are dropped by document generation. `Window.Close` cancels the context, timers, workers and WebSocket. There is no BFCache. | TestReauditStaleReferencesAfterNavigation |
| NAV-04 | partial | Sandbox inheritance, popups, frame-ancestors/XFO, postMessage and traversal checks are OK. Missing: `allow-forms`; replay of cross-site POST on back. | engine/host.go `HistoryGo` |
| PROC-01 | n/a | Single process, no OS sandbox (trade-off below). | |
| PROC-02 | n/a | No sandbox levels to verify. | |
| PROC-03 | n/a | No helper processes; only DISPLAY, XDG and proxy environment variables are read. | |
| PROC-04 | n/a | No containment that could fail; bounds plus fuzzing are used instead. | |
| IPC-01 | ok | The in-process "IPC" is the webapi Host. Each host is bound to its docState with `unloaded` checks; cross-window access goes through the origin-keyed membrane. | engine/host.go |
| IPC-02 | ok | Narrow Host interface plus typed extensions; no generic eval bridge; internal pages run without script. | |
| IPC-03 | ok | Display-server input is bounded: X11 setup, reply and event caps; clipboard and INCR caps; Wayland hostile tests; Win32 queue cap. Clone limits apply. | platform/x11/conn.go, webapi/clone.go |
| IPC-04 | ok | Transfer detaches buffers; clone copies; SharedArrayBuffer is not exposed. | webapi/clone.go |
| IPC-05 | n/a | No broker capability tokens. | |
| NET-01 | partial | stdlib TLS ≥1.2 with verification always on and no InsecureSkipVerify. No revocation or CT checks (stdlib). WebSocket ignores the proxy (top 10). | netload/netload.go:~290 |
| NET-02 | partial | HSTS is sound: verified chains only, no IP hosts, max-age=0 deletes, checked per hop. Preload list is curated (~470 entries). Mixed content is checked per hop. Missing for WebSocket (top 10). `isSecureContext` uses only the leaf URL: about:blank or https frames inside an http page report true. | webapi/globals.go:71 |
| NET-03 | gap | No bad-port list, no local-network policy (top 7), no connection caps (top 2), unbounded WebSocket handshake headers. Decompression caps are fine. | netload/decode.go |
| FETCH-01 | partial | secfetch covers fetch, XHR, beacon, modules, fonts and crossorigin elements. The engine never applies `Referrer-Policy`, `<meta name=referrer>`, `referrerpolicy` or `rel=noreferrer` on subresources and navigations; the default is strict-origin-when-cross-origin. | grep ReferrerPolicy engine/ |
| FETCH-02 | ok | Opaque responses have a null body and empty headers; CORS expose filter; timing gated by TAO; no Cache API. | webapi/network_fetch.go |
| FETCH-03 | gap | No `text/css` check, no nosniff check for scripts (top 4), no SRI, no CORP. Stylesheet provenance binding is OK (N2/N4). | engine/styles.go:147 |
| FETCH-04 | n/a | Single address space; no ORB. Once bytes are fetched, a memory-safety bug can reach them. | |
| STATE-01 | ok | Public suffix list from x/net, `__Host-`/`__Secure-` prefixes, HttpOnly, Secure, Lax by default; opaque origins get SecurityError. | netload/cookies.go |
| STATE-02 | partial | HTTP cache is partitioned. localStorage is keyed by origin only, not by top-level site. HSTS, preflight cache and connection pool are global. | engine/host.go:~183 |
| STATE-03 | partial | Clearing covers history, cookies, cache and HSTS, but not localStorage. No Clear-Site-Data. Private mode is memory-only. | engine/internalpages.go |
| STATE-04 | ok | No password manager, HTTP auth, client certificates or WebAuthn. URL credentials are stripped; Authorization is dropped on cross-origin redirects. | |
| STATE-05 | partial | `:visited` never matches (good). `performance.now()` is not coarsened. No test that clearing invalidates in-flight work. | webapi/window.go:~628 |
| STATE-06 | partial | Frozen UA string. HSTS and the global caches can act as supercookies; no bounce-tracking defence. | |
| EXEC-01 | ok | Receivers are checked by Go type assertion. A Proxy or forged prototype throws "Illegal invocation" (probe). | webapi/binding.go `HostAs` |
| EXEC-02 | ok | 27 reentrancy probes (valueOf detaching or resizing buffers, resizing a canvas, removing nodes, custom-element reactions) stayed consistent. Host panics are recovered. | webapi/binding.go:~94 |
| EXEC-03 | partial | VM bounds are good: call depth, 1 GiB per runtime, 4 GiB process ceiling, regex budget, time limit. Native host calls ignore the time limit (top 9), and Go-side buffers are not accounted (top 2). | js/memacct.go |
| EXEC-04 | n/a | No bytecode, code cache or snapshot. | |
| PARSE-01 | ok | Limits in the HTML parser and XML entity budget (no external entities); CSS var() token budget. calc, :is, @media nesting, var() billion-laughs and `<use>` fan-out probed bounded. | html/parser.go, xml/parser.go, css/cascade.go |
| PARSE-02 | ok | Iterative serializer escapes `<` and `>` in attributes; 14 mXSS round-trip vectors behave as in Chrome. | html/serialize.go |
| PARSE-03 | gap | No CSP (except frame-ancestors), no Trusted Types, no SRI. | engine/framepolicy.go |
| MEDIA-01 | partial | Per-image, canvas, ImageData, font (sfnt/ot budgets) and blur limits are good. No per-document decoded-image or font budget (top 6). | engine/images.go |
| MEDIA-02 | ok | Provenance per cache entry; taint carried through ImageBitmap, transferToImageBitmap and canvas-to-canvas; exports check it. | TestCanvasImageProvenance |
| MEDIA-03 | ok | SVG-as-image loads data: URLs only, including nested images, foreignObject and `@import`; no alternate path found. | engine/images.go `svgImageProvider` |
| UI-01 | gap | No fullscreen indicator (top 8); address-bar spoof (top 3); page text reaches the terminal unescaped. IDN is shown as punycode (safe). | ui/browser.go |
| UI-02 | partial | The only powerful feature is fullscreen (top-level only), and its activation is never consumed. No notifications, geolocation or async clipboard. | engine/fullscreen.go:99 |
| UI-03 | partial | Synthetic events never activate; popups consume activation. Fullscreen does not consume it. `confirm()`/`prompt()` auto-approve with no UI. | engine/activation.go, ui/browser.go:~347 |
| FILE-01 | partial | `file:` reads use O_NONBLOCK and reject FIFOs and devices (/dev/zero fails cleanly), with size and directory caps. Symlinks are followed, and there is no confinement (top 1). | netload/file.go |
| FILE-02 | partial | No downloads, chooser, drag/drop, protocol handlers or printing. Clipboard access needs a real Ctrl+C/V; `execCommand` is a no-op. Dialogs auto-approve. | engine/edit.go |
| FILE-03 | gap | `file:` documents can read the profile directory (top 1). | netload/netload.go:358 |
| BG-01 | ok | Workers take their origin from the creator, opaque for data:. 16 per page; terminate() and close interrupt them, nested workers included. | webapi/worker.go |
| BG-02 | gap | WebSocket: no mixed content, HSTS or proxy handling (top 10), no count cap or backpressure (top 2). The Origin header and SameSite handling (N6) are correct. | webapi/network_ws.go |
| BG-03 | ok | Transfer detaches; duplicate or detached entries are rejected; a detach mid-serialization yields an empty buffer (probe). Port queues are bounded. | webapi/clone.go |
| PRIV-01 | ok | No extensions. Internal pages run without script in an opaque origin, with single-use action tokens. | engine/internalpages.go |
| PRIV-02 | ok | No listening sockets or debug/automation endpoints in production code. | |
| PRIV-03 | ok | No production test bypasses; `AllowMixedContent` is unused; environment variables are display/debug/proxy only. A pasted `javascript:` URL runs (Chrome strips it). | |
| PRIV-04 | ok | No service or shared workers and no prerendering. | |
| RES-01 | gap | Many per-resource caps exist: engine fetch queue, timers, console, frames, workers, JS heap. There is no aggregate budget for script network traffic, sockets, decoded images or DOM (top 2, 6), and no global localStorage quota. | engine/fetch.go, profile/storage.go |
| RES-02 | partial | Limits are declared per resource; nothing is accounted per page or browser-wide outside JS. | |
| RES-03 | gap | `StopScript` and `Close` only interrupt the JS currently running. The timer catch-up loop and native style, range and canvas work cannot be stopped (top 5, 9). Pure JS loops are fine: 30 s limit plus Stop. | engine/hang.go, webapi/timers.go:123 |
| RES-04 | partial | `safely()` recovers per task but reuses possibly half-mutated state. webapi network and font goroutines have no `recover()`. Console output is not redacted or escaped. | engine/page.go `safely` |
| OPS-01 | partial | Go 1.27.5; x/net 0.65 (public suffix list), x/image 0.49, x/text 0.45, purego 0.11.3. Curated HSTS preload list; OS roots. No advisory tracking. | go.mod, netload/hsts_preload.txt |
| OPS-02 | n/a | No CI, release pipeline or update signing yet. | |
| OPS-03 | n/a | No updater or remote configuration. | |
| OPS-04 | gap | No reporting channel, build IDs or triage. Low priority before any release. | |
| OPS-05 | gap | `govulncheck` is not installed; Go and x/ advisories are not monitored. | |
| EMBED-01 | ok | No host bridges or embedding API. | |
| EMBED-02 | gap | Headless has no egress policy: loopback, intranet, cloud metadata and `file:` targets are all reachable (top 7). | netload |
| EMBED-03 | partial | Headless and text modes never open the profile; `-o` is set by the operator only. Dialogs auto-accept; page bytes reach stdout/stderr unfiltered. | cmd/browser/main.go |
| TEST-01 | partial | Audit probes assert allowed and denied cases plus a control line. Clear-data versus in-flight work is untested. | engine/security_reaudit_test.go |
| TEST-02 | n/a | No IPC broker or restricted OS context to test. | |
| TEST-03 | partial | 95 fuzz targets plus the fuzzcheck watchdog and the oracle. Only 32 corpus files are tracked; no CI; `-race` is run by hand. | internal/fuzzcheck |
| TEST-04 | partial | Fixes are recorded with commit and test names; no per-claim configuration or evidence artifacts. Fine at this scale. | engine/SECURITY.md |
| GO-01 | ok | `unsafe` only in platform backends (bounded) and js memory accounting. No assembly, cgo or x/sys. The fast binary API uses safe slices with detach checks. | js/binary.go |
| GO-02 | ok | Shared stores are mutex-guarded (HSTS, cookies, caches, preflight cache, blob store, BroadcastChannel, FontDB). `-race` was clean on the key packages. | |
| GO-03 | ok | int64 product checks before allocation in imagecodec, ImageData, WOFF, WebSocket length (64 MiB) and ArrayBuffer. | imagecodec/internal/common |
| GO-04 | gap | Network goroutines are unbounded (top 2). No `debug.SetMemoryLimit`; only a JS-level ceiling. Deep recursion is safe (depth caps, RangeError). | webapi/network_fetch.go |
| GO-05 | partial | Maintained Go; vet clean; many fuzz targets. No govulncheck or staticcheck, no CI, `-race` manual. | |
| GO-06 | partial | netload's Transport is solid: manual redirects, header caps, timeouts, own decompression limits. No connection caps for script fetches; WebSocket bypasses it. | netload/netload.go:~290 |
| GO-07 | ok | No `encoding/gob`. Profile files and import maps use `encoding/json` (nesting capped). | |

Focused regression checks: bullets 1–7 each have passing allow/deny tests:
- TestReauditOpaqueIdentityLeaks
- TestAuditCrossOriginJavascriptNavigation
- TestAuditSandboxStorageAndCookies
- TestCanvasImageProvenance
- TestReauditStyleSheetCrossOriginRules
- TestModuleScriptCORS
- TestReauditSandboxTopNavigationRoutes

Bullet 8 (stale work) is partial: there is no clear-data versus in-flight
test. Bullet 9 (hostile IPC and OS restrictions) does not apply. Under
`-race`, the control line of TestReauditOpaqueIdentityLeaks times out. That
is a fixture timing issue, not a failure.

## 3. Deliberate trade-offs

- **Single process, no OS sandbox, no site isolation.** This is the pure-Go,
  no-cgo design. Go memory safety, depth and allocation caps, fuzzing and
  per-document origin checks stand in for it. Consequences:
  - a memory-safety bug or runtime fatal error exposes or kills everything;
  - ORB and opaque wrappers are not post-compromise guarantees
    (PROC-*, FETCH-04);
  - availability rests on cooperative limits, which is why RES gaps rank
    high.
- **No JIT, Wasm, WebGL, WebRTC, WebTransport, EventSource or extensions.**
  These are out of feature scope (user decision), so there is no executable
  memory and no GPU or driver surface.
- **No service workers, SharedWorker, BFCache or prerendering.** Fewer
  lifecycle and authority transitions to secure.
- **`window.open` always returns null (noopener), and `document.domain`
  cannot be set.** This removes opener spoofing and same-origin-domain
  relaxation. COOP and COEP are not needed.
- **No downloads, file chooser, drag/drop, protocol handlers, printing,
  password manager, HTTP auth or WebAuthn.** These features are absent, and
  `os/exec` is banned.
- **No revocation or CT checks.** The Go standard library verifier does not
  do them, and certificate errors are never overridable.
- **Curated HSTS preload list (~470 entries) instead of Chromium's full
  list.** This is a maintenance trade-off; it needs a refresh owner
  (OPS-01).
- **IDN is always shown as punycode.** Safe, but less readable.
- **SameSite=None third-party cookies are still sent**, as in Chrome.
- **No CI, updater or release signing yet** (OPS-02, OPS-03). Revisit before
  any distribution.
- **Workers have no time limit.** `terminate()` and page close interrupt
  them instead.

Probes from this review are untracked, in `/home/cde/.cache/secreview/` and
the session scratchpad. Top-10 requests are in the owners' TODO.md files.
