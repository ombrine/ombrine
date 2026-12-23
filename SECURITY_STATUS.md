# Security status against SECURITY.md

This is our own gap list against the external validator's guidelines in
`SECURITY.md` (80 IDs). It is pragmatic: the guidelines are guidance, not a
strict checklist. Review date 2026-12-22, revision HEAD d3b1672 plus the
working tree at that time. Line numbers are approximate because the tree is
moving, so function names are given where possible.

Status counts: **ok 39, partial 28, gap 3, n/a-by-design 10** (counted
from the table on 2026-12-22 after the top 2/3/4/5/6/8/9/10-webapi fixes and
the other fixes of that day; at review ok 27, partial 29, gap 14).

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
2. **Availability.** This is one process with no OS sandbox. Script
   network traffic, buffered bodies, sockets and timer passes are now
   bounded per page (top 2, 5 fixed), but there is no browser-wide
   ceiling and decoded images have no budget. Native host calls (style,
   layout, dom, canvas) are interruptible since top 9 was fixed; HTML
   parsing for innerHTML is not yet.
3. **Response-type checks.** Missing MIME/nosniff checks, and no CSP or SRI.
4. **Browser-UI identity.** The address bar can be spoofed, and fullscreen
   has no indicator.

### Top 10 gaps (exploitability × impact)

1. **FIXED (2026-12-22).** Status: every `file:` document now has its own
   opaque origin; fetch/XHR of `file:` URLs fail; embedded files are
   cross-origin (tainted, no cssRules, muted, null contentDocument); the
   profile directory, the default data directory, /proc, /sys and /dev
   are never reachable from pages, after symlink resolution and with an
   opened-file identity check. Evidence: `engine/filesec_test.go`
   (`TestFileDocumentIsolation`, `TestWebPageCannotLoadFiles`),
   `netload/filepolicy_test.go`, `internal/origin` `TestOpaqueOrigins`;
   policy in engine/SECURITY.md "Local files and network access".
   Original finding: **A local HTML file can read any local file and send it out.** CONFIRMED by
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
2. **FIXED (2026-12-22).** Status: a per-page network budget
   (`webapi/netbudget.go`), shared by the page's frames and workers:
   fetch/XHR/sendBeacon/FontFace run through a scheduler (256 in flight,
   16 per origin, 4096 queued without goroutines, then network error);
   buffered bytes (response and request bodies, undelivered WebSocket
   messages, queued sends) are capped at 512 MiB per page: each request
   reserves its body limit (netload `MaxBodySize`, 256 KiB–50 MiB), the
   response bytes stay charged until they are garbage
   (`runtime.AddCleanup`), past the cap requests fail with a network
   error; WebSockets are capped at 200 per page, 30 per host, 1024 per
   process; incoming messages stop being read at 16 MiB / 256 messages
   undelivered (TCP backpressure), messages are read in charged 64 KiB
   chunks up to 64 MiB, and a send queue over 128 MiB fails the socket;
   pongs are coalesced. Evidence: `webapi/netbudget_test.go`
   (`TestNetConnectionFlood`: 5050 requests → 16 connections, ~80
   goroutines, nothing left after close; `TestNetUnreadBodyFlood`: with
   `BROWSERGO_FLOOD=1` on a lab machine, 200 × 8 MiB unread responses
   keep 464 MiB instead of 1.6 GB, then the budget frees once they are
   dropped; `TestNetReservationRetry`, `TestNetWebSocketFlood`,
   `TestNetWebSocketBackpressure`: 22 MiB read while script takes
   nothing, `TestNetWebSocketHostilePeer`, `TestNetWebSocketSendLimit`),
   `engine/netlimits_test.go` `TestWebGoroutineLeakAfterClose`. Residual:
   the budget is separate from the JS heap limit (no external-memory
   charge in js, js/TODO.md); without streaming bodies from netload,
   concurrent requests get smaller body limits (a GET that outgrows its
   limit is retried once); 512 MiB per page is still a lot with many
   tabs (no browser-wide ceiling); worker script fetches and webapi's
   own dynamic-script fallback are not scheduled (webapi/TODO.md).
   Neon review (2026-12-23, H2/H4): messages queued on MessagePorts and
   workers, streamed request bodies and WebSocket Blob messages are now
   charged too; structured clones of ImageBitmaps count towards the clone
   bounds and the canvas budget; a synchronous XHR or module fetch is
   abandoned on Stop, page close or the script time limit.
   Original finding: **One page can exhaust the whole browser through network fan-out.**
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
3. **FIXED (2026-12-22).** Status: Chrome's rules. A page-initiated
   navigation (timer, `beforeunload`, `history.back()`,
   `location.reload()`, meta refresh) never cancels a pending
   browser-initiated one; the address bar shows the committed URL, or the
   URL of a pending browser-initiated navigation only while it is pending;
   the engine re-sends the URL to show after every commit (also to the same
   URL), every cancel/Stop and every Navigate call, and the UI repairs a
   dropped update from its ticker. Evidence: `engine/security_browserui_test.go`
   (`TestAddressBarSpoofPendingNavigation`,
   `TestAddressBarRevertsWhenPendingDropped`, `TestAddressBarInvariant`:
   random browser/page navigation sequences), `ui/security_test.go`
   (`TestUIAddressBarSpoof`, `TestUIAddressBarInvariant`); design in
   engine/SECURITY.md "Browser UI integrity". Residual: while the user
   edits the address bar it shows the typed text (as in Chrome).
   Neon review (2026-12-23): OnHistory is deduplicated (no UI-queue flood
   from `replaceState` loops), the ambiguous-input DNS result is never
   dropped (`postUser`), typed text shown on Enter is repaired by the
   ticker once the engine reports a URL, a page-initiated navigation to an
   invalid URL no longer commits an error page, and the user's Back to a
   same-document entry cancels the pending navigation
   (`ui/neon_review_test.go`, `engine/neon_review_test.go`).
   Original finding: **A page can spoof the address bar.** CONFIRMED (g1 probe).
   - The UI shows a typed URL immediately (ui/browser.go, ~419).
   - A page-initiated navigation (for example from `beforeunload` or a
     timer) then calls `Page.cancelNav` (engine/nav.go:282) on the typed
     navigation. The address bar is never reverted, so the typed bank URL
     stays shown over the attacker's document.
   - Fix: a page-initiated navigation without user activation must not
     cancel a pending browser-initiated one. When a pending navigation is
     dropped, the UI shows the committed URL again.
   - Owner: engine, ui.
4. **FIXED (2026-12-22).** Status: `engine/mimecheck.go`, from the
   `Content-Type` header only (never the sniffed type). Stylesheets need
   `text/css` (an empty type or `application/x-unknown-content-type` is
   tolerated without nosniff, as in Chrome); any type is accepted only for
   a same-origin sheet (every redirect hop) in a quirks-mode document
   without nosniff. Classic scripts: `image/*`, `audio/*`, `video/*` and
   `text/csv` are always refused; with nosniff a JavaScript MIME type is
   required. Refusals fire `error` and log Chrome's console message;
   `@import` gets an empty sheet. Evidence: `engine/security_mime_test.go`
   (`TestStrictStyleSheetMIME`, `TestStrictStyleSheetMIMEImport`,
   `TestStrictClassicScriptMIME`, `TestStrictClassicScriptMIMEDynamic`).
   Residual: webapi's own classic-script fallback (`Window.fetchScript`)
   and worker scripts on non-HTTP schemes lack the same check
   (engine/TODO.md); no SRI/CSP/CORP.
   Original finding: **Cross-origin non-CSS responses are applied as stylesheets; nosniff is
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
5. **FIXED (2026-12-22).** Status: `RunDueTimers` runs bounded passes
   (at most 64 callbacks, stopping after the callback that ends 8 ms into
   the pass), so the engine runs input, rendering, Stop and Close between
   passes; repeating timers are re-armed an interval after their previous
   deadline but never in the past (missed ticks dropped); `Interrupt`
   (Stop, Close, the unresponsive-page action) also ends the timer or rAF
   pass after the interrupted callback; nesting clamp ≥ 4 ms from level 5
   unchanged. Evidence: `engine/netlimits_test.go`
   `TestTimerStormStopClose` (200 zero-delay intervals of 20 ms each:
   tasks run within ~20 ms, Stop and Close within 100 ms; with the old
   timers.go the test's first task waits >10 s), `TestWebGoroutineLeakAfterClose`
   (timers, fetches, XHRs, WebSockets and a worker: no goroutine left
   after Close); `webapi/netbudget_test.go` `TestTimerStormBoundedPasses`.
   Residual: a single long native call delayed Stop/Close until top 9 was
   fixed; script-driven HTML parsing still can.
   Original finding: **A runaway `setInterval` wedges the event loop, and Stop and Close do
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
6. **FIXED (2026-12-22).** Status: `engine/imagebudget.go`. Decoded
   pixels are charged before allocation (size from the header, plus twice
   that while decoding for the decoder's working memory) to a per-page
   budget (512 MiB on 64-bit, 128 MiB on 32-bit; frames included) and a
   process-wide one (2 GiB; 384 MiB on 32-bit). The least recently painted
   bitmaps are discarded and re-decoded from the kept encoded bytes before
   they are painted again (region plus half a viewport); images painted in
   the last two passes are pinned, and images that do not fit stay blank
   instead of thrashing. Canvas `drawImage`/`createImageBitmap` re-decode
   on demand. Hard per-image cap 256 MiB including animation frames (an
   animation that does not fit falls back to its first frame). Web fonts:
   128 MiB per page and 512 MiB per process after WOFF/WOFF2
   decompression, besides the 64 MiB per-document cap. g3 repro (40 × 23 MP
   PNGs): live heap 3530 MiB → 454 MiB, Sys 12.3 GB → 1.67 GB. Evidence:
   `engine/imagebudget_test.go` (`TestImageBudgetEvictsAndRedecodes`,
   `TestImageBudgetWorkingSetTooLarge`, `TestImageBudgetPerImageCap`,
   `TestImageBudgetProcessWide`, `TestFontBudgetPage`). Residual:
   re-decode runs on the event loop (up to ~300 ms for 24 MP); not
   counted: parsed SVG image documents, SMIL canvas rasters, canvas
   patterns/ImageBitmaps holding discarded bitmaps, glyph caches and font
   tables; a WOFF2 file is decompressed (≤ 64 MiB) before the budget check.
   Original finding: **Decoded images have no per-document budget.** CONFIRMED (g3 probe).
   - 40 PNGs, 3.9 MB on the wire, became 3.5 GB of heap. Each image may be
     24–64 Mpx, there are up to 3000 resources per document, and every frame
     has its own allowance. Web fonts (64 MiB each) follow the same pattern.
   - Fix: a per-page decoded-bytes budget with LRU eviction and re-decode,
     plus a browser-wide ceiling.
   - Owner: engine (`images.go`), gfx/text (font cache).
7. **FIXED (2026-12-22).** Status: the Fetch bad-port list is enforced on
   every hop and on WebSocket; public→private/loopback and
   private→loopback page requests are refused on the
   IP connected to, in netload's dialer (DNS rebinding cannot bypass it;
   separate connection pools per class); top-level user navigations and
   page-initiated top-level GET navigations are exempt; cloud metadata is
   refused to every page-initiated request, headless included;
   `Loader.AllowPrivateNetwork` for harnesses. Evidence:
   `netload/localnet_test.go` (incl. `TestLocalNetworkDNSRebinding`,
   `TestLocalNetworkNoPooledBypass`, `TestCloudMetadataBlocked`,
   `TestBadPorts`), `engine/netsec_test.go`. Independent review (Neon,
   2026-12-23) fixes: documents keep the address space they were loaded
   from or inherited from their creator (about:srcdoc/blank no longer take
   the top-level page's), redirects of typed navigations cannot reach
   metadata, numeric IPv4 spellings are checked on the proxy path, the
   HTTP cache is partitioned by network class, no private→loopback
   same-origin exemption (`netload/neon_review_test.go`,
   `engine/addrspace_test.go`). Residual: through an HTTP
   proxy only IP-literal targets are checked; no strict egress mode for
   typed URLs in headless.
   Original finding: **Public pages can reach private networks and bad ports.** CONFIRMED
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
8. **FIXED (2026-12-22).** Status: every fullscreen entry shows
   "<host> is now full screen. Press Esc to exit full screen" (F11: "Press
   Esc to exit full screen") for 3.5 s; Escape always leaves fullscreen
   (no keyboard lock; also with the address bar focused).
   `requestFullscreen` consumes the document's transient activation (also
   blocking a popup from the same gesture); when the user leaves
   fullscreen the activation of the whole frame tree is cleared and
   re-entry is refused for 1 s, doubling per user exit within a minute
   (up to 16 s); a JavaScript dialog leaves fullscreen first. Evidence:
   `engine/security_browserui_test.go` (`TestFullscreenActivationAndReentry`,
   `TestJSDialogLeavesFullscreen`), `engine/platform_test.go`
   `TestFullscreenAPI`, `ui/security_test.go` `TestUIFullscreenNotice`.
   Neon review (2026-12-23): the notice names the origin the engine passes
   with `OnFullscreen` (the fullscreen document), not the address bar URL
   (which may be a pending navigation's); one click (pointerdown +
   mousedown) is one activation and bare modifier keys / key auto-repeat
   do not activate (`TestNeonUIFullscreenNoticeNamesDocument`,
   `TestNeonActivationOncePerInput`).
   Original finding: **Fullscreen can spoof the browser.** CONFIRMED by code (g1).
   - Entering fullscreen hides the browser bar with no "press Esc to exit"
     notice (ui/browser.go, ~225).
   - Activation for `requestFullscreen` is a page-wide timestamp that is
     never consumed (engine/fullscreen.go:99), so a page can re-enter right
     after the user presses Esc.
   - Fix: show an indicator on entry; consume per-document activation;
     refuse re-entry for a short time after the user exits.
   - Owner: ui, engine.
9. **FIXED (2026-12-22).** Status: long native work started by a host
   call is cooperatively interruptible, and the superlinear paths found by
   probes are linear. `dom.Document.InterruptHook` (dom/interrupt.go) is
   polled through `dom.Poller` by style resolution and css matching
   (`MatchContext.Interrupt`, `Engine.Interrupt`), layout
   (layout/interrupt.go: box building, block/inline/flex/grid/table
   layout, display list; an interrupted `Layout` returns nil so nothing
   half-built is cached), dom tree algorithms (deep clone, querySelector
   walks, normalize, Range) and canvas/gfx (`Canvas.SetInterrupt`:
   flattening, stroking, rasterization, compositing, shadows, filters
   between primitives, get/putImageData). webapi sets the hook
   (webapi/hostinterrupt.go): inside a binding or exotic hook it asks the
   runtime, at most once per ms, whether Stop, the time limit, close or
   the memory limit fired, and the binding then returns the uncatchable
   termination instead of the partial result. Algorithmic fixes:
   incremental ancestor bloom filters and O(1) tree-scope lookups down a
   chain (getComputedStyle at 20k depth 12 s → 0.3 s, 200k depth 2.6 s);
   Range toString/clone/extract/delete in O(depth + size) without
   recursion (deep clone/extract over 60 s → 0.17 s; toString/clone of
   300k children over 120 s → 0.08 s / 0.4 s; differential test against
   the old algorithm incl. mutation records); normalize with a builder
   (300k text nodes 25 s → 0.15 s); layout line breaking/shaping in
   pieces, glyph slicing and long-word cutting made linear, float lists
   pruned (400k-word paragraph over 180 s → 5 s, 100k floats 22 s →
   4.4 s). Interrupt latency measured end to end on a lab host (interrupt 300 ms
   into the call): style/css 1–45 ms, querySelectorAll with `:has` /
   nth-of 1–27 ms (was over 120 s uninterrupted), Range 0 ms, canvas fill
   / clip / Path2D 80–100 ms, stroke / dash / isPointIn* /
   get/putImageData 0–8 ms (were 1–71 s), forced layout mostly 1–7 ms.
   Evidence: `webapi/hostinterrupt_test.go` (`TestHostCallsFast`,
   `TestHostCallsInterruptible`: stop within 300 ms of `Interrupt`),
   `dom/interrupt_test.go`, `canvas/interrupt_test.go`,
   `layout/interrupt_test.go`; oracle unchanged (581 cases, 0 fail).
   Residual: HTML/XML parsing for innerHTML, DOMParser and
   document.write does not poll (about 4.5 s for a 1.6M-node string;
   requested in html/TODO.md); one gfx/filter blur primitive (up to
   ~0.5 s) and single linear passes over a 1M-point path (tens of ms) do
   not poll; a 20 MB paragraph without break opportunities has ~1 s
   steps; painting from engine frames does not poll; building a deep
   tree one node per call is still quadratic overall (each call is linear:
   `IsConnected` walks to the root). Polling uses a no-op `rt.Call` until
   js offers an accessor (js/TODO.md).
   Original finding: **Some native host work ignores the script time
   limit.** CONFIRMED (g3, g5 probes).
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
10. **FIXED (2026-12-22).** `netload.Loader.DialWebSocket`
    applies Mixed Content, HSTS, bad ports, local network access on the
    connected IP, metadata blocking, the loader's proxy (CONNECT) and a
    256 KiB / 8 KiB-per-line handshake cap (`netload/websocket_test.go`).
    webapi side: `wsConnect` dials through it; the constructor first calls
    the host's `WebSocketURLHost` hook (engine `WebSocketURL`: Mixed
    Content with a console warning, HSTS ws→wss) and throws SecurityError
    as Chrome does; worker hosts apply the same rules from the worker URL
    and the creator's top-level URL. Evidence:
    `engine/netlimits_test.go` `TestWebSocketMixedContentBlocked` (https
    page and its srcdoc frame), `webapi/netbudget_test.go`
    `TestNetWebSocketMixedContent` (window, worker, HSTS upgrade),
    `TestNetWebSocketHostilePeer` (endless handshake headers fail fast).
    Original finding: **WebSocket bypasses mixed content, HSTS and the proxy.** CONFIRMED by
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
- **Popups. FIXED (2026-12-22):** `Config.OnNewTab` gives the UI the
  opener URL and the tab starts with `Page.NavigateFrom`, a page-initiated
  navigation (Strict cookies not sent cross-site, `Sec-Fetch-Site` and
  Referer from the opener, page navigation policy re-checked); evidence
  `TestNewTabKeepsInitiator`. Residual: an opaque opener is passed as its
  URL. Original: `openTab` hands the UI a bare URL, so the new tab loads with
  no initiator: SameSite=Strict cookies are sent, `Sec-Fetch-Site` is
  `none` and there is no Referer. Owner: engine, ui.
- **POST replay. FIXED (2026-12-22):** a traversal to, or reload of, a
  POST entry commits a "Confirm Form Resubmission" interstitial (opaque,
  static) at the entry; only its Continue link, clicked by the user
  (activation + single-use token + the interstitial as source), sends
  the POST again; evidence `TestFormResubmissionInterstitial`. Neon
  review (2026-12-23): a POST that a 301/302/303 redirect turned into a
  GET leaves a GET entry, the resubmission keeps the original initiator
  (no `Sec-Fetch-Site: none`/SameSite upgrade), and the interstitial and
  error pages run no scripts (`TestNeonPOSTResubmitRedirectAndInitiator`,
  `TestNeonErrorPagesNoScripts`). Original:
  `history.back()` from any page re-submits an earlier
  cross-site POST entry as browser-initiated, without confirmation. Owner:
  engine.
- **No CSP or SRI.** There is no CSP except `frame-ancestors`, and no SRI
  even though `integrity` is reflected (a stub). Owner: engine, webapi.
- **Terminal escapes. FIXED (2026-12-22):** `engine.TerminalSafe`
  escapes C0 (except newline/tab), DEL, C1 and bidi controls and invalid
  UTF-8 in console output (ui, cmd/browser, engine `Verbose`); text-mode
  and `-dump-dom` output is escaped when stdout is a terminal; dialogs are
  no longer printed; evidence `TestTerminalSafe`. Original: Console, alert, confirm and prompt text reaches
  stderr unescaped, which allows OSC 52 clipboard writes and title spoofing
  in the terminal. Owner: engine, ui, cmd/browser.
- **Self-approving dialogs. FIXED (2026-12-22):** the GUI shows a
  tab-modal dialog ("<host> says") that blocks the page's event loop until
  answered, the tab closes or the user navigates/stops (the script is then
  terminated); without a UI confirm() is false and prompt() null. Abuse
  protections: no dialogs from cross-origin frames or sandboxed documents
  without `allow-modals`; "Prevent this page from creating additional
  dialogs" from the second dialog on (until the next document); the
  dialog's wait does not count as a hang. Evidence:
  `TestJSDialogsHeadlessAnswerNegative`, `TestJSDialogsUIAndAbuseProtections`,
  `TestJSDialogAbortAndTimeLimit`, `ui` `TestUIJSDialogs`. Neon review
  (2026-12-23): dialogs are ignored during beforeunload/pagehide/unload,
  and another engine interrupt during a dialog (page closed) is never
  cleared with the time-limit one (`TestNeonNoDialogsWhileUnloading`,
  `TestNeonDialogKeepsOtherInterrupts`). Residual: the
  js time limit cannot be paused (a time-limit interrupt that fired during
  the dialog is cleared instead, see engine/TODO.md). Original:
  `confirm()`/`prompt()` approve themselves in the GUI and in headless
  mode. Owner: ui.
- **localStorage quota.** There is no global quota or eviction across
  origins, and localStorage is not clearable. Owner: profile.
- **No recover in network goroutines.** webapi network goroutines have no
  `recover()`; a panic there would kill every tab (suspected). Owner: webapi.
- **The process memory ceiling can pick the wrong victim.** It goes by
  JS-measured usage and runs only while script runs (js/memacct.go).
  Owner: js.

### Security review 3 (2026-12-23): downloads, PDF viewer, media, print/spell, internal pages, text mode

External review of seven feature areas (1 P1, 6 P2, 19 P3, 23 P4). Each fixed
finding has a `sec3_*_test.go` regression test that failed before the fix.
The content-blocking findings (CB-1..10) are handled separately by the
contentblock owner and are not listed here. Policy details are in
engine/SECURITY.md ("Media elements, Web Audio and MSE", "PDF viewer",
"Printing and spell checking", "Downloads", text mode, internal pages).

| ID | Sev | Status | What changed |
|---|---|---|---|
| M1 | P1 | fixed | Web Audio could read the samples of cross-origin media fetched without CORS, also through a same-origin URL that redirected cross-origin. Media now loads through `secfetch.FetchStream`, which applies CORS and tainting on every redirect hop. Each load records whether it is origin-clean (`mediaProv` in webapi/media.go). A `MediaElementAudioSourceNode` on media that is not origin-clean outputs zeros with Chromium's console warning. No other path exposes media samples or pixels yet: there is no media-element `captureStream`, MediaRecorder or VideoFrame, and video is not a canvas source. Any future one must check `mediaProv` (webapi/TODO.md). `engine/sec3_media_test.go` |
| M7 | P4 | fixed | Media resources carry origin-clean state (with M1). A Range resume must be a 206 from the same origin with the same tainting, otherwise the bytes are not spliced in. |
| M6 | P4 | fixed | For media that is not origin-clean, `MediaError.message` keeps only the status name and drops the parser detail. |
| M2 | P2 | fixed | MSE append cost is O(1) per frame for sequential appends, and every append is work-bounded (2^26 frame visits or moves). The quota counts each frame's payload plus 160 B, with a per-append cap. `media/mse/sec3_test.go` |
| M3 | P3 | fixed | Media that played only because it was muted is paused when script unmutes it without user activation, as in Chromium's `AutoplayPolicy::RequestAutoplayUnmute`. |
| M5 | P3 | fixed | An ancestor frame's activation counts for autoplay and AudioContext only through same-origin frames or `allow="autoplay"`, as in Chromium's `IsDocumentAllowedToPlay`. A sandbox without allow-scripts disables the autoplay attribute. |
| M4 | P3 | partial | AudioBuffer, `decodeAudioData` and OfflineAudioContext allocations are budgeted at 1 GiB per window and 3 GiB per process, with at most 4 decodes at a time. Open: DelayNode and ConvolverNode lines, progressive media buffers (512 MiB per element) and per-document MSE memory (webapi/TODO.md). |
| M8 | P4 | fixed | MediaSource object URLs are capped at 4096 per window and 2^18 per process. |
| PDF-1 | P2 | fixed | Object streams decode under a 16 MiB budget each and are kept in a 64 MiB per-document LRU. Xref streams are capped at 64 MiB, and all such decoding at 512 MiB per document. A 2 KB PDF no longer pins 1 GiB. `pdfread/sec3_budget_test.go` |
| PDF-2 | P2 | fixed | The parsed-font cache is an LRU bounded at 64 MiB per renderer, counting programs, CMaps, widths and glyphs. Fonts that use the same stream share one parse. Font and image caches are charged to the page/process image budget (`pdfrender.Options.Memory`). `pdfrender/sec3_budget_test.go` |
| PDF-3 | P3 | fixed | The deadline and interrupt are checked every 64 operators and before each paint, under a paint-area budget, with at most 2-4 page renders at once per process. Remainder: a single paint (at most about 1.2 s) cannot be interrupted, and print bitmaps render on the event loop with a 20 s deadline. |
| PDF-4 | P3 | fixed | Viewer bitmaps are charged to the image budget, evicting the viewer's own bitmaps first. Each is capped at 8 viewports of pixels (1 M px minimum), whatever `#zoom` asks for. Remainder: print bitmaps are not charged yet. `engine/sec3_pdf_test.go` |
| PDF-5 | P3 | fixed | The outline is computed once, through indexes of named destinations and pages, and name trees are capped at 1 M entries. The stall drops from 21 s to 85 ms. `Open` still runs synchronously, but bounded (pdfread/TODO.md). |
| PDF-6/7/8 | P4 | fixed | Link targets with credentials or without a host are dropped, and outline links get noreferrer. The Download button in a frame obeys sandbox allow-downloads and the download limiter. engine/SECURITY.md "PDF viewer" now matches the code. |
| PS-1 | P2 | fixed | Spell checking clamps the page's `lang` in the engine (35 bytes, tag characters only) and normalizes it to primary subtag plus region (`spell.NormalizeLang`). The result cache is keyed by dictionary set, never by page strings, and capped at 50000 entries and 4 MiB. `spell/sec3_lang_test.go`, `engine/sec3_spell_test.go` |
| PS-2 | P3 | fixed | A print session is bound to its document. Print and Save print the previewed job (`PrintSettings.PreviewJob`): a stale preview or a navigated document is refused, and a navigation closes the preview, as in Chromium. `ui/sec3_print_test.go`, `engine/sec3_print_test.go` |
| PS-3 | P3 | fixed | Save/Print ignore activation for 500 ms after the preview opens. Each ignored attempt restarts the interval (Chromium's InputEventActivationProtector). The existing `window.print()` rules (sandbox, unload, rate limit) already match Chromium. |
| PS-4 | P3 | fixed | Preview bitmaps are capped at 2400 px wide and 4 M px per page, and 192 MiB per preview (`PrintInfo.Truncated`). Remainder: no budget across tabs. |
| PS-5/6 | P4 | fixed | Generated PDFs keep only web, mailto and in-document links (file: only when the document is file:). The profile dictionary folder is always hash-checked (`ManagerConfig.ProfileDirs`). |
| PS-7 | P4 | partial | IPP job names are sanitized and "."/".." printer names are refused. Open: a remote `$CUPS_SERVER` over plain HTTP, and the job name in private windows. |
| DL-1 | P3 | fixed | A `<a download>` name applies only when every hop of the redirect chain is same-origin with the initiator (data: keeps it), as in Chromium. The engine sends the initiator's real origin (`download.Request.InitiatorOrigin`). `download/sec3_test.go`, `engine/sec3_downloads_test.go` |
| DL-2 | P3 | fixed | The automatic-download permission is keyed like Chromium's DownloadRequestLimiter: the initiator's origin, else the tab's top-level origin. With no web origin, the answer is kept for that tab only. The prompt names the site, or says "This page". |
| DL-3 | P3 | fixed | Danger classification also uses the declared type and the file's leading bytes (PE, ELF, Mach-O, deb, rpm; scripts and .desktop only without a document extension). Open re-reads the file before opening. |
| DL-4/5/6/7 | P4 | fixed | Private-session partial files are removed on close. The recorded referrer is the one actually sent under the referrer policy. Extension lists are completed and the `.deskthemepack` typo is fixed. Without a download manager, download responses are refused rather than rendered (Chromium headless default). |
| IC-1/IC-2 | P3 | fixed | Every internal-page channel action and change ignores input that arrives within 500 ms of the page being shown, or of a live about:downloads refresh moving rows (`channelInputOK`). `engine/sec3_downloads_test.go` |
| IC-3 | P4 | open | The "Open anyway" path is dead code, internal-page detection is a denylist, and the `?site=` prefill is unchanged. |
| T-1 | P3 | fixed | The text-mode title row always starts with the real origin (ASCII, cut on the left), in colours the page cannot produce, ahead of the page title. Link targets are marked `-> `. `tui/sec3_test.go` |
| T-2 | P3 | fixed | Page dialogs: Esc cancels, Ctrl-C cancels and blocks further dialogs until the user navigates, and Ctrl-Q quits. Reloads the page starts itself do not lift the block. |
| T-3/4/5 | P4 | fixed | TUI download links go through the engine's `<a download>` rules. Panic and stderr text is sanitized, and buffered while the TUI owns the screen. In a non-UTF-8 locale the output is ASCII-only. |
| T-6 | P4 | partial | Keys are ignored for 500 ms after a dialog opens, and only Enter or `y` confirm. Open: keys typed just after a dialog closes, and an autofocused field taking command letters (tui/TODO.md). |

Not fixed in this round: CORP and CSP `media-src` are still not enforced
anywhere (see FETCH-01). Save as PDF does not go through download.Manager
(no mark of the web). A cross-origin iframe's `window.print()` previews the
top-level document.

## 2. Per-ID status

Status values: ok, partial, gap, n/a (= n/a-by-design).

| ID | Status | Evidence / reason | Pointer |
|---|---|---|---|
| BASE-01 | partial | Threat model is spread across ARCHITECTURE.md and engine/SECURITY.md. Local, same-account and physical attacker limits are not stated: any same-user process can read the profile. | ARCHITECTURE.md |
| BASE-02 | partial | Package ownership is defined; there is no per-feature authority map (not needed at this size). | ARCHITECTURE.md |
| BASE-03 | partial | Stubs remain: `allow-forms` is parsed but not enforced; `integrity` is reflected but not checked. | engine/frames.go:66, webapi/wrap.go |
| BASE-04 | partial | External audits plus a fix log, with no formal gating. Fine for this project. | engine/SECURITY.md |
| BASE-05 | partial | Pure Go; native code only in platform backends; inventory kept. New (2026-12-23): H.264/HEVC video decode and H.264 encode use OS codecs: Media Foundation + D3D11/DXVA (syscall/COM, media/codec/video/hw/mf), VideoToolbox/CoreMedia/CoreVideo (purego, platform/darwin/vt), VA-API/V4L2 on Linux; validated by a pure-Go pre-parser first (engine/SECURITY.md "Hardware and OS video codecs"). NATIVE_DEPENDENCIES.md does not list these yet: the validator needs to update it. | NATIVE_DEPENDENCIES.md, media/codec/video/hw |
| ID-01 | ok | Typed tuple and opaque origins with identity comparison; the zero value fails closed; set once per document. | internal/origin, engine/doc.go `newDocIn` |
| ID-02 | partial | One WHATWG parser, internal/whatwgurl, behind netload.Resolve (loads, policy, dialer host), the URL API, Location, a/area decomposition, reflected URL attributes, dom base/document URLs and ResolveURL, window document URLs, and blob: inner URLs for origins, secure contexts, cookie sites and address spaces (whatwgurl.BlobInner); `*url.URL.Host` is the record's host (netload FuzzResolveConsistency); requests are built from the parsed URL, not a String()/Parse round trip, and hosts an HTTP Host header cannot carry are never dialed. css.ResolveURL still uses net/url (netload/TODO.md). Long hosts are not elided host-first in the UI. | internal/whatwgurl, netload/url.go |
| ID-03 | ok | blank, srcdoc, data: and blob: inheritance is correct; every `file:` document has its own opaque origin (fixed 2026-12-22, top 1; `TestFileDocumentIsolation`). | internal/origin `FromURL` |
| NAV-01 | partial | Source identity is carried and javascript: is checked at run time; page-opened tabs keep their initiator (`NavigateFrom`) and page-initiated traversals are marked as such (2026-12-22). History traversal itself is browser-style (no initiator), and a sandbox without `allow-scripts` can still run javascript: in a same-origin target. | engine/navsec.go `jsURLAllowed`, policy.go `openTab` |
| NAV-02 | ok | Fixed 2026-12-22 (top 3): page-initiated navigations cannot cancel a pending browser-initiated one and the bar always shows the committed or pending browser-initiated URL (`TestAddressBarInvariant`, `TestUIAddressBarInvariant`). Error, view-source and resubmission pages are static and escaped. Userinfo is kept in the bar on error pages. | engine/navui.go |
| NAV-03 | ok | Stale tasks are dropped by document generation. `Window.Close` cancels the context, timers, workers and WebSocket. There is no BFCache. | TestReauditStaleReferencesAfterNavigation |
| NAV-04 | partial | Sandbox inheritance, popups, frame-ancestors/XFO, postMessage and traversal checks are OK. Missing: `allow-forms`. POST entries are never replayed without the resubmission interstitial (fixed 2026-12-22). | engine/navui.go `confirmResubmit` |
| PROC-01 | n/a | Single process, no OS sandbox (trade-off below). | |
| PROC-02 | n/a | No sandbox levels to verify. | |
| PROC-03 | n/a | No helper processes; only DISPLAY, XDG and proxy environment variables are read. | |
| PROC-04 | n/a | No containment that could fail; bounds plus fuzzing are used instead. | |
| IPC-01 | ok | The in-process "IPC" is the webapi Host. Each host is bound to its docState with `unloaded` checks; cross-window access goes through the origin-keyed membrane. | engine/host.go |
| IPC-02 | ok | Narrow Host interface plus typed extensions; no generic eval bridge; internal pages run without script. | |
| IPC-03 | ok | Display-server input is bounded: X11 setup, reply and event caps; clipboard and INCR caps; Wayland hostile tests; Win32 queue cap. Clone limits apply. | platform/x11/conn.go, webapi/clone.go |
| IPC-04 | ok | Transfer detaches buffers; clone copies; SharedArrayBuffer is not exposed. | webapi/clone.go |
| IPC-05 | n/a | No broker capability tokens. | |
| NET-01 | partial | stdlib TLS ≥1.2 with verification always on and no InsecureSkipVerify. No revocation or CT checks (stdlib). WebSocket goes through netload (proxy honoured, top 10 fixed). | netload/netload.go:~290 |
| NET-02 | partial | HSTS is sound: verified chains only, no IP hosts, max-age=0 deletes, checked per hop. Preload list is curated (~470 entries). Mixed content is checked per hop, and for WebSocket (top 10 fixed). `isSecureContext` follows HTML: the top-level creation URL decides (a top-level about:blank by its creator's origin), and only about:blank/about:srcdoc among about: URLs are trustworthy; document URLs that do not parse never fall back to about:blank. | webapi/window.go secureContext |
| NET-03 | ok | Bad ports and local network access (decided on the connected IP) are enforced since 2026-12-22 (top 7, `netload/localnet_test.go`); the WebSocket handshake is bounded in `Loader.DialWebSocket`, which webapi uses. Per-page connection caps for script traffic and WebSockets (top 2 fixed, `webapi/netbudget.go`). Decompression caps are fine. | netload/localnet.go |
| FETCH-01 | partial | secfetch covers fetch, XHR, beacon, modules, fonts and crossorigin elements. The engine never applies `Referrer-Policy`, `<meta name=referrer>`, `referrerpolicy` or `rel=noreferrer` on subresources and navigations; the default is strict-origin-when-cross-origin. A muted (cross-origin no-cors) classic script is named by its request URL, so stack traces do not reveal where a redirect led; its import() base is about:blank (external review 2026-12-23, `engine/muted_script_url_test.go`). | grep ReferrerPolicy engine/ |
| FETCH-02 | ok | Opaque responses have a null body and empty headers; CORS expose filter; timing gated by TAO; no Cache API. | webapi/network_fetch.go |
| FETCH-03 | partial | Strict stylesheet MIME and classic-script nosniff/image/media/csv blocking (fixed 2026-12-22, top 4, `TestStrictStyleSheetMIME`, `TestStrictClassicScriptMIME`). No SRI, no CORP. Stylesheet provenance binding is OK (N2/N4). | engine/mimecheck.go |
| FETCH-04 | n/a | Single address space; no ORB. Once bytes are fetched, a memory-safety bug can reach them. | |
| STATE-01 | ok | Public suffix list from x/net, `__Host-`/`__Secure-` prefixes, HttpOnly, Secure, Lax by default; opaque origins get SecurityError. | netload/cookies.go |
| STATE-02 | partial | HTTP cache is partitioned. localStorage, sessionStorage (per tab) and IndexedDB are keyed by (top-level site, origin) like Chrome; first-party localStorage keeps its old files (migration is a no-op); opaque origins (sandboxed, data:) get no storage (SecurityError). HSTS, preflight cache and connection pool are global. | engine/storagekey.go, engine/host.go, profile/buckets.go, profile/storage.go; tests engine/storage_partition_test.go (TestStoragePartitioning, TestStorageOpaqueOriginsDenied), profile/buckets_test.go, webapi/idb_test.go (TestIDBOpaqueOriginDenied) |
| STATE-03 | partial | Clearing covers history, cookies, cache, HSTS and site data (localStorage + IndexedDB buckets, open connections force-closed; profile API per site, per origin or all). Storage quotas: per bucket min(10% of disk, 2 GiB), profile cap min(10 GiB, 33% of free), LRU eviction of non-persistent buckets; QuotaExceededError past quota. No Clear-Site-Data header; no per-site clearing UI yet. Private mode is memory-only. | engine/internalpages.go (sitedata), profile/buckets.go (ClearSiteData/ClearOriginData/ClearAllSiteData); tests profile/buckets_test.go (TestClearSiteData, TestEvictionLRU, TestBucketQuotaEnforced), profile/idb/backend_test.go (TestBackendQuota) |
| STATE-04 | ok | No password manager, HTTP auth, client certificates or WebAuthn. URL credentials are stripped; Authorization is dropped on cross-origin redirects. | |
| STATE-05 | partial | `:visited` never matches (good). `performance.now()` is not coarsened. No test that clearing invalidates in-flight work. | webapi/window.go:~628 |
| STATE-06 | partial | Frozen UA string. HSTS and the global caches can act as supercookies; no bounce-tracking defence. | |
| EXEC-01 | ok | Receivers are checked by Go type assertion. A Proxy or forged prototype throws "Illegal invocation" (probe). External review 2026-12-23 (P2, fixed): a ClipboardItem thenable could keep clipboard.write's completion callback and call it again later; values now go through PromiseResolve with the realm's original Promise and `then` (one-shot resolving functions, plus a settled flag set before the write), and the system clipboard is only reached from a fully active document (webapi `clipboardWrite`, engine `webHost.clipboardAllowed`). No other webapi code calls a page-supplied `then`. | webapi/binding.go `HostAs`, webapi/clipboard.go `clipboardValueText` |
| EXEC-02 | ok | 27 reentrancy probes (valueOf detaching or resizing buffers, resizing a canvas, removing nodes, custom-element reactions) stayed consistent. Host panics are recovered. | webapi/binding.go:~94 |
| EXEC-03 | partial | VM bounds are good: call depth, 1 GiB per runtime, 4 GiB process ceiling, regex budget, time limit. Native style, layout, dom and canvas work polls the interrupt state (top 9 fixed); HTML parsing for innerHTML does not yet. Go-side network buffers have their own per-page budget, not the JS heap limit (top 2 fixed; external-memory charge requested in js/TODO.md). | js/memacct.go |
| EXEC-04 | n/a | No bytecode, code cache or snapshot. | |
| PARSE-01 | ok | Limits in the HTML parser and XML entity budget (no external entities); CSS var() token budget, plus a per-engine budget for retained substituted custom-property tokens (single `var()` values share tokens). calc, :is, @media nesting, var() billion-laughs and `<use>` fan-out probed bounded. CSS nesting `&` DAGs are memoized in matching and capped at parse time, `@import` cycles/shared sheets are walked once (engine skips imports of an ancestor URL), and `@scope` matching is O(depth) and interruptible (independent review H1-H4, css/TODO.md). | html/parser.go, xml/parser.go, css/cascade.go, css/match.go, engine/styles.go |
| PARSE-02 | ok | Iterative serializer escapes `<` and `>` in attributes; 14 mXSS round-trip vectors behave as in Chrome. | html/serialize.go |
| PARSE-03 | gap | No CSP (except frame-ancestors), no Trusted Types, no SRI. | engine/framepolicy.go |
| MEDIA-01 | ok | Per-image, canvas, ImageData, font (sfnt/ot budgets) and blur limits are good; per-page and process-wide decoded-image budgets with LRU discard and re-decode, a 256 MiB per-image cap with frames, and per-page/process web-font budgets (fixed 2026-12-22, top 6, `engine/imagebudget_test.go`). | engine/imagebudget.go |
| MEDIA-02 | ok | Provenance per cache entry; taint carried through ImageBitmap, transferToImageBitmap and canvas-to-canvas; exports check it. Media elements carry per-load origin-clean state across redirects; Web Audio gets silence from cross-origin no-CORS media (review 3, M1, `engine/sec3_media_test.go`). | TestCanvasImageProvenance |
| MEDIA-03 | ok | SVG-as-image loads data: URLs only, including nested images, foreignObject and `@import`; no alternate path found. Built-in PDF viewer (2026-12-23): no process isolation, so pure-Go parsing with per-render budgets (operators, decoded bytes, pixels, fonts, deadline, interrupt), bounded recursion and decoder caps, fuzzed; the viewer document has no script realm and PDF actions other than links are never run (engine/SECURITY.md "PDF viewer"). | engine/images.go `svgImageProvider`; pdfread, pdfrender, engine/pdfview.go |
| UI-01 | ok | Fixed 2026-12-22: fullscreen notice with the host (top 8), address bar shows only committed/pending browser-initiated URLs (top 3), terminal output escaped (`TerminalSafe`), dialogs name the host. IDN is shown as punycode (safe). | ui/navui.go, ui/dialog.go, ui/features.go |
| UI-02 | ok | Fullscreen is top-level only; it consumes activation, needs a new gesture after a user exit and re-entry is rate-limited (fixed 2026-12-22). Clipboard writes (async clipboard, execCommand copy/cut) need transient activation, and since the external review of 2026-12-23 one write() call writes at most once, and never after its document stopped being active (`TestAuditClipboardRepeatedCompletion`, `TestClipboardReceiverNeedsActiveDocument`). Reads are denied without a host permission. No notifications or geolocation. Camera, microphone and display capture (2026-12-23, behind the WebRTC pref): permission is the top-level origin's, evaluated for the calling document (secure context chain, Permissions Policy with header and `allow`), stored per origin (memory only in private profiles); display capture needs and consumes activation and is never remembered; 7-day embargo after 3 dismissals, 5 prompts per document per minute, one prompt per page, hidden tabs wait, a gesture is needed after a denial; device ids are HMAC(salt, top-level origin, id) (engine/SECURITY.md "WebRTC, capture and permissions", `TestCapture*`). | engine/fullscreen.go, engine/navui.go, webapi/clipboard.go, engine/clipboard_glue.go, engine/permissions.go, engine/capture.go, engine/permpolicy.go |
| UI-03 | ok | Synthetic events never activate; popups and fullscreen consume activation; dialogs are real tab-modal prompts with Chrome's abuse protections, negative answers without a UI (fixed 2026-12-22). Capture prompts and the screen picker are browser-drawn, name the top-level origin in address-bar form, ignore input for 500 ms, take no keys until clicked, default to Block; no UI denies; capture indicators (tab badge, address-bar icon with Stop, sharing bar) follow the engine's capture registry until the device is closed (`TestPerm*`, `TestCaptureIndicators`). | engine/activation.go, engine/navui.go, ui/dialog.go, ui/permission.go, ui/capturebar.go, ui/screenpicker.go |
| FILE-01 | ok | `file:` reads use O_NONBLOCK and reject FIFOs and devices, with size and directory caps. Pages only embed files (opaque per-document origins, no fetch/XHR) and never reach protected paths after symlink resolution (fixed 2026-12-22, `netload/filepolicy_test.go`). | netload/file.go, filepolicy.go |
| FILE-02 | partial | No downloads, chooser, drag/drop, protocol handlers or printing. Clipboard access needs a real Ctrl+C/V; `execCommand` is a no-op. Dialogs ask the user (headless: negative answers). | engine/edit.go |
| FILE-03 | ok | Pages can never load the profile directory, the default data directory, /proc, /sys or /dev (symlinks, `..`, /proc/self/root, swap detection); fixed 2026-12-22. Since 2026-12-23 (Neon review) every symlink on the way is checked (links to /proc/self/exe, /proc/self/cwd), and the resolved path is opened one component at a time without following symlinks (os.Root), so a swap of the file or a parent directory is refused (`netload/neon_review_test.go`). | netload/filepolicy.go |
| BG-01 | ok | Workers take their origin from the creator, opaque for data:. 16 per page; terminate() and close interrupt them, nested workers included; since the Neon review (H1, 2026-12-23) termination is final (the runtime is re-interrupted until the worker goroutine exits; queued microtasks, timers, rAF callbacks and further listeners no longer run). Workers inherit the creator's site for cookies (H3). | webapi/worker.go, webapi/neon_review_test.go |
| BG-02 | ok | WebSocket: Mixed Content, HSTS, proxy, bad ports and local network access through `netload.DialWebSocket` and the host hook (top 10 fixed); count caps, read backpressure, message and send-queue limits (top 2 fixed). The Origin header and SameSite handling (N6) are correct; worker WebSockets use the creator's site for cookies (Neon H3, 2026-12-23). Frame writes are serialized; Blob messages stay charged to the page budget (Neon M4, H4). WebRTC (2026-12-23, pref off by default): RTCPeerConnection in secure contexts only by default (deliberate deviation from Chromium, section 3), ICE address policy by permission (mDNS names without capture permission, relay-only through a proxy), STUN/TURN destination checks (bad ports, metadata, private servers named by public pages) in `rtcBlocked`; protocol limits are in rtc.Limits (design b'). | webapi/network_ws.go, webapi/netbudget.go, engine/rtc.go |
| BG-03 | ok | Transfer detaches; duplicate or detached entries are rejected; a detach mid-serialization yields an empty buffer (probe). Port queues are bounded. | webapi/clone.go |
| PRIV-01 | ok | No extensions. Internal pages run without script in an opaque origin, with single-use action tokens. | engine/internalpages.go |
| PRIV-02 | ok | No listening sockets or debug/automation endpoints in production code. | |
| PRIV-03 | ok | No production test bypasses; `AllowMixedContent` is unused; environment variables are display/debug/proxy only. A pasted `javascript:` URL runs (Chrome strips it). | |
| PRIV-04 | ok | No service or shared workers and no prerendering. | |
| RES-01 | partial | Many per-resource caps exist: engine fetch queue, timers, console, frames, workers, JS heap, and a per-page budget for script network traffic, buffered bytes and sockets (top 2 fixed). Decoded images and web fonts have per-page and process-wide budgets (top 6 fixed). No aggregate DOM budget, no browser-wide network ceiling, no global localStorage quota. External review 2026-12-23 (P2, fixed): started lazy images, removed images and never-inserted `new Image()` elements were kept alive by per-document maps for the document's lifetime; the engine's per-element image state now lives on the element (`engine/imgnode.go`, `TestLazyImagesRemovedAreCollected`). Open: style's change log (`style/changes.go`) holds up to 2^17 mutated elements, removed ones included (engine/TODO.md). External review 2026-12-23 (js, fixed): compile memory (syntax tree, analysis, lazy free-name lists), JSON.parse member stacks, `match(/g/)` results and URI transcoding output are charged to the JS heap limit; a pending interrupt no longer makes every allocation walk the heap (`js/limits_escape_test.go`). | engine/fetch.go, webapi/netbudget.go, profile/storage.go, engine/imgnode.go |
| RES-02 | partial | Limits are declared per resource; script network traffic, decoded images and web fonts are accounted per page and browser-wide, the DOM is not. | engine/imagebudget.go |
| RES-03 | ok | Timer passes are bounded and `Interrupt` ends them (top 5 fixed: Stop and Close within 100 ms during a timer storm, `TestTimerStormStopClose`). Native style, css matching, layout, dom tree and canvas work stops within ~100 ms of Stop, the time limit or close (top 9 fixed, `webapi/hostinterrupt_test.go`). Pure JS loops are fine: 30 s limit plus Stop. Residual: script-driven HTML parsing (innerHTML of a huge string, seconds) does not poll yet. | engine/hang.go, webapi/timers.go, webapi/hostinterrupt.go |
| RES-04 | partial | `safely()` recovers per task but reuses possibly half-mutated state. webapi fetch/XHR/beacon/FontFace and WebSocket goroutines now recover (netbudget.go `runTicket`, network_ws.go); the dynamic-script fallback goroutine does not. Console output is escaped for terminals (`TerminalSafe`), not redacted. | engine/page.go `safely` |
| OPS-01 | partial | Go 1.27.5; x/net 0.65 (public suffix list), x/image 0.49, x/text 0.45, purego 0.11.3. Curated HSTS preload list; OS roots. No advisory tracking. | go.mod, netload/hsts_preload.txt |
| OPS-02 | n/a | No CI, release pipeline or update signing yet. | |
| OPS-03 | n/a | No updater or remote configuration. | |
| OPS-04 | gap | No reporting channel, build IDs or triage. Low priority before any release. | |
| OPS-05 | gap | `govulncheck` is not installed; Go and x/ advisories are not monitored. | |
| EMBED-01 | ok | No host bridges or embedding API. | |
| EMBED-02 | partial | Page-initiated requests never reach cloud metadata (headless included), nor do the redirects of the operator's URL (2026-12-23), public pages never reach private/loopback addresses, web pages never load `file:` (2026-12-22). No strict egress mode: the operator's typed URL may still target the intranet, and loopback pages reach loopback. | netload/localnet.go |
| EMBED-03 | partial | Headless and text modes never open the profile; `-o` is set by the operator only. Dialogs answer negatively; console text is escaped, and text/DOM output is escaped when stdout is a terminal (raw into pipes and files). | cmd/browser/main.go |
| TEST-01 | partial | Audit probes assert allowed and denied cases plus a control line. Clear-data versus in-flight work is untested. | engine/security_reaudit_test.go |
| TEST-02 | n/a | No IPC broker or restricted OS context to test. | |
| TEST-03 | partial | 95 fuzz targets plus the fuzzcheck watchdog and the oracle. Only 32 corpus files are tracked; no CI; `-race` is run by hand. | internal/fuzzcheck |
| TEST-04 | partial | Fixes are recorded with commit and test names; no per-claim configuration or evidence artifacts. Fine at this scale. | engine/SECURITY.md |
| GO-01 | ok | `unsafe` only in platform backends (bounded) and js memory accounting. No assembly, cgo or x/sys. The fast binary API uses safe slices with detach checks. | js/binary.go |
| GO-02 | ok | Shared stores are mutex-guarded (HSTS, cookies, caches, preflight cache, blob store, BroadcastChannel, FontDB). `-race` was clean on the key packages. | |
| GO-03 | ok | int64 product checks before allocation in imagecodec, ImageData, WOFF, WebSocket length (64 MiB) and ArrayBuffer. | imagecodec/internal/common |
| GO-04 | partial | Script network goroutines are bounded by the per-page scheduler and WebSocket caps (top 2 fixed). No `debug.SetMemoryLimit`; only a JS-level ceiling. Deep recursion is safe (depth caps, RangeError). | webapi/network_fetch.go |
| GO-05 | partial | Maintained Go; vet clean; many fuzz targets. No govulncheck or staticcheck, no CI, `-race` manual. | |
| GO-06 | ok | netload's Transport is solid: manual redirects, header caps, timeouts, own decompression limits. Script fetches are capped per page and per origin (webapi/netbudget.go); WebSocket dials through netload. | netload/netload.go:~290 |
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
- **No JIT, Wasm, WebGL, WebTransport, EventSource or extensions.**
  These are out of feature scope (user decision), so there is no executable
  memory and no GPU or driver surface.
- **WebRTC and media capture are behind a pref, off by default** (until the
  M2 gate and a security review). RTCPeerConnection is exposed only in
  secure contexts unless the user allows insecure ones; Chromium exposes it
  everywhere (deliberate deviation: an insecure page or an on-path
  injector could otherwise learn the public address through STUN). With a
  proxy configured, calls use relays through the proxy only (stricter than
  Chromium's default). engine/SECURITY.md "WebRTC, capture and
  permissions".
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
