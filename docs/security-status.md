# Ombrine security status against the security guidelines

This is our own gap list against the security guidelines in
[security-guidelines.md](security-guidelines.md) (80 IDs such as
BASE-01). We use the guidelines pragmatically, as guidance rather than a
strict checklist. For a plain-language overview of what Ombrine defends
against, read [security-model.md](security-model.md) first; the engine's
detailed rules are in [engine/SECURITY.md](../engine/SECURITY.md); to
report a vulnerability, see [.github/SECURITY.md](../.github/SECURITY.md).

The first full review was on 2026-12-22; rows have been updated as fixes
landed, last on 2026-12-24. Line numbers are approximate because the tree
moves, so function and test names are given where possible. Older text
may still call the product browser-go, its name before Ombrine.

## At a glance

Counted from the per-ID table in section 2 on 2026-12-24, after the
re-audit fixes (at the first review: ok 27, partial 29, gap 14, n/a 10).

| Status | Count | Meaning |
|---|---|---|
| ok | 46 | Met, with evidence (tests, code pointers) |
| partial | 32 | Mostly met; the row says what is missing |
| gap | 0 | Not met |
| n/a | 2 | Does not apply by design (single address space, no code cache: section 3) |
| **Total** | **80** | |

By guideline area:

| Area (guideline section) | ok | partial | gap | n/a |
|---|---|---|---|---|
| BASE: threat model and feature contracts | 1 | 4 | 0 | 0 |
| ID: principals, origins, sites and URLs | 2 | 1 | 0 | 0 |
| NAV: navigation, frames and lifecycle | 3 | 1 | 0 | 0 |
| PROC: processes and OS sandboxing | 2 | 2 | 0 | 0 |
| IPC: IPC, capabilities and shared data | 5 | 0 | 0 | 0 |
| NET: transport and destinations | 1 | 2 | 0 | 0 |
| FETCH: fetch and response provenance | 1 | 2 | 0 | 1 |
| STATE: cookies, storage, credentials and privacy | 2 | 4 | 0 | 0 |
| EXEC: JavaScript, host bindings, Wasm and JIT | 2 | 1 | 0 | 1 |
| PARSE: DOM, markup, styles and injection | 2 | 1 | 0 | 0 |
| MEDIA: images, fonts, media and graphics | 3 | 0 | 0 | 0 |
| UI: permissions, activation and UI | 3 | 0 | 0 | 0 |
| FILE: files, downloads and desktop integration | 2 | 1 | 0 | 0 |
| BG: background execution and alternate transports | 3 | 0 | 0 | 0 |
| PRIV: extensions, internal pages and debugging | 4 | 0 | 0 | 0 |
| RES: availability, concurrency and failure | 2 | 2 | 0 | 0 |
| OPS: dependencies, delivery and operations | 0 | 5 | 0 | 0 |
| EMBED: embedded, headless and server-side | 2 | 1 | 0 | 0 |
| TEST: verification and evidence | 0 | 4 | 0 | 0 |
| GO: Go implementation rules | 6 | 1 | 0 | 0 |

When you change a row's status, update both tables.

### Open gaps and next steps

The open items that matter most, in priority order:

1. **OPS-05: advisory monitoring. FIXED (2026-12-24).** govulncheck
   v1.11.0 (vulnerability DB of 2026-12-16), built outside the module, ran
   in source mode on linux, windows and darwin: no vulnerabilities in
   go1.27.5 or our modules (purego, x/image, x/net, x/text). The step is
   in docs/releasing.md (a called vulnerability blocks a release) and
   CONTRIBUTING.md; continuous tracking waits for CI (item 7).
2. **PARSE-03, FETCH-03, BASE-03: SRI and Trusted Types. FIXED
   (2026-12-24).** Subresource Integrity as Chromium (scripts, module
   graphs and import map integrity, modulepreload, style sheets, preload,
   fetch(); engine/SECURITY.md "Subresource Integrity") and Trusted Types
   (API, default policy, `trusted-types` / `require-trusted-types-for`,
   the injection sinks; since 2026-12-24 also eval/Function: a
   TrustedScript argument compiles, plain strings go through the default
   policy). Remaining: CSP report delivery.
3. **STATE-05: timer precision. FIXED (2026-12-24).** High-resolution
   timestamps (`performance.now()`, event `timeStamp`, performance
   entries, the `requestAnimationFrame` argument, idle deadlines,
   `AudioContext.getOutputTimestamp()`) are clamped to 100 µs with a
   deterministic per-context jitter, as in Chromium without cross-origin
   isolation (webapi/timeclamp.go); `performance.timeOrigin` is rounded
   down to 100 µs, `Date.now()` has 1 ms resolution. Since 2026-12-24
   cross-origin isolated contexts get 5 µs and SharedArrayBuffer, as in
   Chromium (docs/security-model.md, "What cross-origin isolation means
   here"). Tests: `TestClampTimeMS`, `TestHighResTimeCoarsened`,
   `TestTimerResolutionIsolated`, oracle `coi/*`.
4. **FETCH-01: referrer policy. Mostly fixed (2026-12-24).** The
   document's `Referrer-Policy` header and `<meta name=referrer>`,
   `referrerpolicy`/`rel=noreferrer` on links, images, scripts, style
   sheets and frames, inheritance, per-hop redirects and
   `document.referrer` follow Chromium (see the row). Left: window.open
   "noreferrer", CSS-initiated requests' referrer, reload/traversal
   referrer, and the WPT security-features handlers.
5. **RES-01, RES-02, GO-04: browser-wide memory. FIXED (2026-12-24).**
   Aggregate DOM budget per page and browser-wide (dom/budget.go),
   browser-wide ceilings for network buffers (webapi/netbudget.go,
   netload/decode.go), and a memory governor that stops the heaviest
   background tab with a "This page used too much memory" page
   (ui/memgovernor.go); see engine/SECURITY.md "Aggregate memory budgets
   and the memory governor".
6. **RES-03 residual: HTML parsing. FIXED (2026-12-24).** innerHTML,
   outerHTML, insertAdjacentHTML, setHTMLUnsafe, createContextualFragment,
   DOMParser, parseHTMLUnsafe, XHR responseXML and document.write poll the
   interrupt state; an interrupted fragment parse inserts nothing.
7. **OPS-02, OPS-03, OPS-04, TEST-03, GO-05: release engineering.** Create
   the Android APK release keystore (desktop releases have no signing key:
   only an unsigned `SHA256SUMS`, owner decision 2026-12-24), set up CI
   (vet, tests, short fuzzing, `-race`), enable GitHub private
   vulnerability reporting and write down triage steps before the first
   public release.
8. **EMBED-02: strict egress for headless. FIXED (2026-12-24).**
   `-strict-egress` (headless, MCP, -dump, -text) holds every request,
   the operator's own URLs and their redirects included, to the
   public-page address rules.
9. **External re-audit (2026-12-24). Fixed, with two items open.**
   WebAssembly cross-instance memory, page-sized rasters, PDF inline
   images, WebCodecs/worker/Background Sync/MSE memory, the Linux media
   helper's device list, Android file shares, TURN through a proxy and
   pointer lifetimes in the native bindings are fixed, and so are stalls
   of relayed WebRTC connections. ImageData buffers and canvas filter
   and shadow layers are charged to the canvas budget (2026-12-24).
   Still open: some WebCodecs inputs not charged.
   The Android media service is not sandboxed (residual risk, PROC-02).
   See "External re-audit (2026-12-24)" below.
10. **NET-01: revocation beyond stapled OCSP, and Certificate
    Transparency. Design only (2026-12-24).** Stapled OCSP and
    Must-Staple are enforced, and the HSTS preload list is Chromium's.
    What remains, given that Ombrine has no updater (data can only ship
    in a release, or come from a download the user opts into):

    *Why stapled OCSP is not enough.* OCSP is optional for public CAs
    since CA/Browser Forum ballot SC-063 (2024; CRLs are mandatory), Let's
    Encrypt ended its OCSP service in 2025, and most servers staple
    nothing, so for most sites no revocation is checked. Fetching OCSP or
    CRLs live is ruled out (it tells the CA what the user visits, delays
    first loads, and soft-fails under attack).

    *Pushed revocation, options.*
    (a) A CRLSet-style list: revoked serials, keyed by issuer SPKI hash,
    built from the CRLs that CAs disclose in CCADB, keeping intermediates
    and leaves revoked for key compromise (Chrome's selection). Small
    (hundreds of KB), a sorted table checked allocation-free in
    `VerifyStapledOCSP`'s place in VerifyConnection, with a generator in
    the style of netload/internal/hstsgen. Cost: a build-time pipeline
    over a few thousand CRLs (no service to run), and coverage limited to
    what is listed. Freshness: a release's age.
    (b) CRLite: Mozilla's compressed set of all revoked WebPKI
    certificates (built from CT plus all CCADB CRLs), complete coverage in
    a few MB, with daily deltas. Cost: either our own pipeline (CT
    ingestion of the whole WebPKI: real infrastructure) or a pure-Go
    decoder for Mozilla's published filters (their format and terms to
    check); a filter only answers for certificates logged in CT, so it
    needs the embedded SCTs anyway; and without an updater the data is
    only as fresh as the release, which wastes most of its value.
    (c) An intermediate-only list (OneCRL-like, a few KB): covers CA
    incidents, not leaf compromise.
    An opt-in download of (a) or (b) between releases is possible but
    needs an owner decision: it is the first thing the browser would
    fetch from a project server (`TestNoReleaseServerContact` forbids that
    today), and it must be signed with a key embedded in the browser.

    *Certificate Transparency.* Enforcing Chrome's CT policy (2 or 3
    SCTs from distinct log operators, from the TLS extension, the OCSP
    staple or the certificate itself, verified against a log list) makes
    a mis-issued certificate unusable unless it is publicly logged. Cost:
    SCT parsing and signature checks, rebuilding the precertificate TBS
    for embedded SCTs (about 1,000 lines with tests), and an embedded
    log list refreshed per release. Without an updater the log list goes
    stale: Chrome stops enforcing after 70 days without a list update,
    and a release must do the same, or a log change would break sites
    for users of an old build. Roots the user added are exempt, as in
    Chrome.

    *Recommendation.* Next: (c) plus (a) restricted to key-compromise
    and intermediate revocations, embedded per release, generated from
    CCADB CRLs (cheap, no network at run time, no new service). Then CT
    enforcement with the 70-day staleness cut-off. CRLite only if an
    opt-in signed download is approved; otherwise its size buys little
    over (a) at release freshness.

## 1. Review summary (2026-12-22) and fix log

**Overall posture.** Origin and navigation policy is now solid after the
F1–F5 and N1–N9 audit rounds, and the 29 regression probes for the validator's
focused checks all pass. That covers typed opaque origins, javascript:
routing, sandbox inheritance, image and stylesheet provenance, module CORS
and SVG-as-image. Memory safety is good:
- no `unsafe` in hostile-input parsers;
- integer products are checked before allocation;
- recursion depth is capped;
- `-race` is clean on all 220 packages with tests (full sweep
  2026-12-24, the engine and ui split by test name, plus the engine
  stress tests and 21 concurrency fuzz targets for 2 minutes each). The sweep
  found and fixed four races. Two could be triggered by page content: a
  torn string read in the Intl default time zone, and console state
  written by media goroutines. Two were in tests only.

At review time the real weaknesses were these. Status on 2026-12-23: items
1 and 4 are fixed; item 2 is fixed per page (no browser-wide ceiling yet);
in item 3 the MIME checks and CSP landed, SRI is still missing. On
2026-12-24 item 2 got its browser-wide ceilings (DOM, network buffers,
the memory governor) and interruptible HTML parsing.

1. **Local files.** `file:` documents can read the whole filesystem.
2. **Availability.** This is one process with no OS sandbox. Script
   network traffic, buffered bodies, sockets and timer passes are now
   bounded per page (top 2, 5 fixed), but there is no browser-wide
   ceiling and decoded images have no budget. Native host calls (style,
   layout, dom, canvas) are interruptible since top 9 was fixed; HTML
   parsing for innerHTML is not yet.
3. **Response-type checks.** Missing MIME/nosniff checks, and no SRI (CSP
   is enforced since 2026-12-23, see PARSE-03).
4. **Browser-UI identity.** The address bar can be spoofed, and fullscreen
   has no indicator.

### Top 10 gaps of the first review (exploitability × impact; all fixed)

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
   Independent review (2026-12-23, H2/H4): messages queued on MessagePorts and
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
   Independent review (2026-12-23): OnHistory is deduplicated (no UI-queue flood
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
   (engine/TODO.md); no SRI/CORP (CSP: see PARSE-03).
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
   `TestBadPorts`), `engine/netsec_test.go`. Independent review
   (2026-12-23) fixes: documents keep the address space they were loaded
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
   Independent review (2026-12-23): the notice names the origin the engine passes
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
  the POST again; evidence `TestFormResubmissionInterstitial`.
  Independent review (2026-12-23): a POST that a 301/302/303 redirect turned into a
  GET leaves a GET entry, the resubmission keeps the original initiator
  (no `Sec-Fetch-Site: none`/SameSite upgrade), and the interstitial and
  error pages run no scripts (`TestNeonPOSTResubmitRedirectAndInitiator`,
  `TestNeonErrorPagesNoScripts`). Original:
  `history.back()` from any page re-submits an earlier
  cross-site POST entry as browser-initiated, without confirmation. Owner:
  engine.
- **No CSP or SRI. CSP FIXED (2026-12-23, external review WEB-2):** CSP
  Level 3 is enforced (see PARSE-03 and engine/SECURITY.md "Content
  Security Policy"). Still open: no SRI even though `integrity` is
  reflected (a stub). Owner: engine, webapi.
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
  `TestJSDialogAbortAndTimeLimit`, `ui` `TestUIJSDialogs`. Independent review
  (2026-12-23): dialogs are ignored during beforeunload/pagehide/unload,
  and another engine interrupt during a dialog (page closed) is never
  cleared with the time-limit one (`TestNeonNoDialogsWhileUnloading`,
  `TestNeonDialogKeepsOtherInterrupts`). Residual: the
  js time limit cannot be paused (a time-limit interrupt that fired during
  the dialog is cleared instead, see engine/TODO.md). Original:
  `confirm()`/`prompt()` approve themselves in the GUI and in headless
  mode. Owner: ui.
- **localStorage quota. FIXED (2026-12-24):** localStorage has the 5M
  code-unit per-origin quota, is cleared with site data (STATE-03), and
  the profile caps all of it together (256 MiB; 64 MiB for in-memory
  profiles): a write past the cap evicts the least recently used areas
  of other origins that no open document uses (never the writing
  origin), and fails with QuotaExceededError when that cannot make room
  (profile/storage.go `reserve`; `TestLocalStorageEvictionLRU`,
  `TestLocalStorageEvictionAfterRestart`, `TestLocalStorageCapPrivate`).
  Owner: profile.
- **Recover in network goroutines. FIXED (2026-12-22/23):** fetch, XHR,
  beacon, FontFace, WebSocket and module-script fetch goroutines recover
  (`netbudget.go` `runTicket`, network_ws.go, security.go); see RES-04.
  Owner: webapi.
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
| M1 | P1 | fixed | Web Audio could read the samples of cross-origin media fetched without CORS, also through a same-origin URL that redirected cross-origin. Media now loads through `secfetch.FetchStream`, which applies CORS and tainting on every redirect hop. Each load records whether it is origin-clean (`mediaProv` in webapi/media.go). A `MediaElementAudioSourceNode` on media that is not origin-clean outputs zeros with Chromium's console warning. No other path exposes media samples or pixels yet: there is no media-element `captureStream` or VideoFrame, video is not a canvas source, and MediaRecorder records only MediaStreams, whose sources are origin-clean (a tainted canvas is refused, Web Audio destinations get zeros). Any future one must check `mediaProv` (webapi/TODO.md). Since 2026-12-24 WebCodecs `new VideoFrame(video)` goes through the canvas source check and refuses media that is not origin-clean with SecurityError (engine/SECURITY.md "WebCodecs"). `engine/sec3_media_test.go` |
| M7 | P4 | fixed | Media resources carry origin-clean state (with M1). A Range resume must be a 206 from the same origin with the same tainting, otherwise the bytes are not spliced in. |
| M6 | P4 | fixed | For media that is not origin-clean, `MediaError.message` keeps only the status name and drops the parser detail. |
| M2 | P2 | fixed | MSE append cost is O(1) per frame for sequential appends, and every append is work-bounded (2^26 frame visits or moves). The quota counts each frame's payload plus 160 B, with a per-append cap. Since 2026-12-24 all SourceBuffers of a page also share one memory budget (a sixteenth of physical memory, 256 MiB to 1 GiB) under a process ceiling (an eighth, 384 MiB to 4 GiB), so many MediaSources cannot add up; an append that does not fit evicts, then fails with QuotaExceededError (engine/SECURITY.md "Media elements, Web Audio and MSE"). `media/mse/sec3_test.go`, `media/mse/budget_test.go` |
| M3 | P3 | fixed | Media that played only because it was muted is paused when script unmutes it without user activation, as in Chromium's `AutoplayPolicy::RequestAutoplayUnmute`. |
| M5 | P3 | fixed | An ancestor frame's activation counts for autoplay and AudioContext only through same-origin frames or `allow="autoplay"`, as in Chromium's `IsDocumentAllowedToPlay`. A sandbox without allow-scripts disables the autoplay attribute. |
| M4 | P3 | partial | AudioBuffer, `decodeAudioData` and OfflineAudioContext allocations are budgeted at 1 GiB per window and 3 GiB per process, with at most 4 decodes at a time. Open: DelayNode and ConvolverNode lines and progressive media buffers (512 MiB per element) (webapi/TODO.md). MSE memory has a page and process budget since 2026-12-24 (M2). |
| M8 | P4 | fixed | MediaSource object URLs are capped at 4096 per window and 2^18 per process. |
| PDF-1 | P2 | fixed | Object streams decode under a 16 MiB budget each and are kept in a 64 MiB per-document LRU. Xref streams are capped at 64 MiB, and all such decoding at 512 MiB per document. A 2 KB PDF no longer pins 1 GiB. `pdfread/sec3_budget_test.go` |
| PDF-2 | P2 | fixed | The parsed-font cache is an LRU bounded at 64 MiB per renderer, counting programs, CMaps, widths and glyphs. Fonts that use the same stream share one parse. Font and image caches are charged to the page/process image budget (`pdfrender.Options.Memory`). `pdfrender/sec3_budget_test.go` |
| PDF-3 | P3 | fixed | The deadline and interrupt are checked every 64 operators and before each paint, under a paint-area budget, with at most 2-4 page renders at once per process. Remainder: a single paint (at most about 1.2 s) cannot be interrupted, and print bitmaps render on the event loop with a 20 s deadline. In progress (2026-12-23, uncommitted): a budget for path geometry built from glyph outlines (pdfread `Budget.MaxGeometry`). |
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

Not fixed in this round: CSP `media-src` is enforced since 2026-12-23,
and CORP/COEP since 2026-12-24 (FETCH-03). Save as PDF does not go through download.Manager
(no mark of the web). A cross-origin iframe's `window.print()` previews the
top-level document.

### Fuzz-gap static review (2026-12-24): G1–G6

External static review of the fuzz-target inventory (the report itself
is not published).
Each fix has a regression test, checked to fail on the old logic where
that logic still compiles against the test.

| ID | Sev | Status | What changed |
|---|---|---|---|
| G1 | High (availability) | fixed | WOFF2 collections: each table is checksummed and copied once however many fonts reference it, a font naming a table index or tag twice is rejected before decompression (also single-font WOFF2 and WOFF 1.0), and the whole conversion has a work cap (`woff.MaxWork`, about eight passes over a 64 MiB font) and takes the document's context (`text.DecodeWebFontContext`, `woff.DecodeContext`, `brotli.DecodeContext`), so closing the document stops it and frees its decode slot and reservation. Old code: a 16 KB file (one font, 4096 references to an 8 MiB table) cost 11.7 s of CPU, multiplied by up to 512 fonts; now rejected in 0.25 ms. Legitimate sharing (512 fonts × 4 MiB): 820 ms → about 20 ms. `gfx/text/woff/work_test.go`, `gfx/text/internal/brotli/cancel_test.go`, `engine/webfontcancel_test.go`, FuzzDecode seeds `gapfix-g1-*`. |
| G2 | Medium | fixed | `Access-Control-Allow-Methods` is matched case-sensitively after Fetch's normalisation of the six standard methods, fresh and cached; header names stay case-insensitive. A PATCH grant no longer allows `patch`, and a cached PATCH grant needs a new preflight for `patch`. Same results as Chromium 156 on a local test server, including `put` not granting `PUT`. `internal/secfetch/methodcase_test.go` |
| G3 | Low | fixed | data: URL bodies are percent- and base64-decoded in one pass that stops at the caller's limit (memory is never reserved beyond the limit, and plain bodies longer than 3× the limit fail without being decoded) and that polls the request context every MiB. A 32 MiB base64 URL under a 1 MiB limit used about 120 MiB of temporary buffers, now about 34 MiB (the serialized URL plus 1 MiB). `netload/data_limits_test.go` (differential test against the old decoder, FuzzDataBody) |
| G4 | Low | fixed | ASCIIHexDecode counts the hex digits before `>` and fails with ErrBudget before allocating if the output passes the remaining allowance (MaxStreamBytes without a task budget). Every stage of `decodeChain` is checked against that allowance, pass-through stages included. ASCII85 no longer overshoots it by up to 4 bytes, and CCITT and JBIG2 no longer treat an exhausted budget (0 bytes left) as "use the default cap". The other filters (Flate, LZW, RunLength, predictors) were already bounded. `pdfread/filterbudget_test.go`, FuzzFilters seed `gapfix-g4-*` |
| G5 | Low | fixed | When hard links fail, download finalisation uses an atomic no-replace move: renameat2(RENAME_NOREPLACE) on Linux and Android, MoveFileW without REPLACE_EXISTING on Windows. Elsewhere (macOS: renamex_np needs libc), or when the file system refuses the flag, it falls back to an exclusive create plus copy. A name taken in the meantime gets a unique name and is never overwritten. `download/movenoreplace_test.go` (16 concurrent writers, and a writer creating the target between the link attempt and the fallback) |
| G6 | Low | fixed | The mDNS parser skips additional-section records with `SkipAdditional` (each section pairs its header and skip functions), so an address record after an unrelated additional record is no longer lost. `rtc/mdns/additional_test.go`, FuzzMDNSMessage seed |

Scope notes from the review, nothing to fix: the four `internal/update`
fuzz targets are in `//go:build ignore` files (the package is being
deleted), and `internal/ipp` FuzzDecodePWG exercises the test printer's
reader (`ipptest.DecodePWG`), not production code.

### MCP and assistant audit (2026-12-24): A1–A7

External defensive audit of the MCP server and the AI assistant (the
report itself is not published).
Each finding reproduced on the tree before the fix; its regression test
(`assistant/asstsec_test.go`, `-run TestSec`; `ui/assistant_sec_test.go`)
fails on the old logic. Details: engine/SECURITY.md "AI assistant" and
"Agent control (MCP)".

| ID | Sev | Status | What changed |
|---|---|---|---|
| A1 | High | fixed | Every permission turned off is stored as `"scopes":[]` and read back as none (absent or null still means the defaults; unknown names grant nothing, "all" included). page_find is offered only with `inspect`. Tested through the settings section and the next run (no browser tool offered). |
| A3 | High | fixed | An approval is bound to what it showed: after Allow the call is described again (element, address, submit/download class, values, tab and document generation, dialog identity) and any change asks again. Consent is also enforced where the page acts: while an assistant page tool runs, the engine asks a guard before page-initiated navigations, form submissions, page-opened tabs and downloads (engine/agentapi_guard.go); a submission or download not allowed as such, or a link going elsewhere than shown, asks with the real destination. Residual: effects scheduled after the call's 5 s settle wait. |
| A2 | High | fixed | Every tool result carries the browser's own provenance (`ToolResult.Prov`: the tab's origin as the host knows it, "several" for tab lists and browsing data, the MCP server); images (screenshots of any tab, MCP images) are opaque reads after which composed addresses carrying data, typed codes and MCP requests with content ask unless everything read came from the destination. |
| A4 | High (design) | changed behaviour | Every tool of an untrusted MCP server asks in Ask and Normal modes; readOnlyHint is only shown as the server's claim. Trusted servers run unasked (data-flow gate still applies). Per-tool grants bound to a tool definition hash were not added: trusting the server is the one opt-out. |
| A5 | Medium | fixed | Dialog answers show the dialog's kind, origin, message and exact prompt() answer (from the recorder); the answer goes through the typed-text flow checks; accepting confirm, prompt or "Leave site?" always asks. |
| A6 | Medium | fixed | Secret extra-header values join the key in one redaction set per endpoint, applied before cutting to API, streamed, model-list and transport errors (full and cut-off echoes). |
| A7 | Medium | fixed | `browser_query`/`browser_wait_for` refuse selectors testing a `value` attribute (parsed form: escapes, namespaces, `:has()`/`:not()`) while a password field has a value attribute. |

The data-flow gate is documented as a heuristic, not a security
boundary (docs/assistant.md, engine/SECURITY.md): the confirmations and
their enforcement at the side-effect boundary are what holds.

### External re-audit (2026-12-24): fixes before the first release

An external re-audit of the whole tree on 2026-12-24 (engine, Web APIs,
parsers and rendering, network and storage, media and WebRTC, native
bindings, the JavaScript and WebAssembly engines). The reports are not
published; the fixes and what remains open are described here and in
engine/SECURITY.md. Each fix has regression tests.

| Area | Status | What changed |
|---|---|---|
| WebAssembly | fixed | A tail call to a function of another instance, or an exception caught in another instance, could leave the callee running on part of the caller's memory state, so one module could read or write another module's linear memory. Every frame switch now installs the running instance's memory (engine/SECURITY.md "WebAssembly"; `wasm/tailcall_isolation_test.go`). |
| SVG and other page-sized rasters | fixed | SVG images, masks and gradient tiles rasterized at a page-chosen size are sized in float64 (no int product can wrap) and capped at 16384 px per side and 16 Mpx, and an SVG image raster is admitted through the page and process image budgets before it is allocated (rendered smaller, or skipped, when it does not fit). Filter primitives whose page-chosen factors multiply bound each factor first (engine/SECURITY.md "Decoded image and web font budgets"; `gfx/rastersize_test.go`, `engine/svgrastercap_test.go`). |
| PDF | fixed | The size of an unfiltered inline image is computed in 64 bits and checked against the stream, so a crafted size can no longer make the content parser index outside it (`pdfread/inlinesize_test.go`). |
| WebCodecs, workers, Background Sync, MSE | fixed | Script-built encoded chunks and ImageDecoder buffer data are charged to the page's memory budget; worker names are capped at 64 KiB and the worker queue counts bytes (16 MiB); Background Sync uses one dispatcher per registration with caps on waiting tags and running events instead of a goroutine per call; MSE has a per-page and process memory budget (BG-01, RES-01, M2). |
| Linux media helper | fixed | Only V4L2 nodes that report themselves as memory-to-memory codecs enter the helper's sandbox (no cameras or capture devices), and builds without the helper (`-tags nogpu`, other architectures) disable the platform codecs instead of running them in the browser process (PROC-01). |
| Android file sharing | fixed | Each file shared with another app gets its own randomly named directory and a new file, grants are revoked and the files deleted after an hour or beyond the newest 16, so an app's grant never reaches a later file of the same name (FILE-02). |
| WebRTC through a proxy | fixed | TURN over TCP and TLS now goes through the user's proxy (HTTP CONNECT) and fails closed; before, it connected directly despite the proxy and revealed the user's address to the TURN server (BG-02). |
| Web demo | fixed | The WebAssembly demo server hands the page its relay settings (including the relay token) as same-origin JSON only, refusing cross-origin requests and unknown Host names (DNS rebinding). Developer tool, not part of the browser. |
| Native bindings | fixed | Addresses of Go memory passed to native code (Windows notifications, audio and capture formats, UI Automation, Media Foundation enumeration, the helper sandbox's token and ACL setup, printing; macOS VideoToolbox; the Linux GPU helper's EGL buffers) are pinned or kept alive for the call, so a stack move or a collection cannot leave native code with a stale address (GO-01; engine/SECURITY.md "Native bindings"). Residual: spans whose size native code reports (VA-API image sizes, VideoToolbox strides) are still trusted, inside the sandboxed media helper. |
| Android media service | residual | MediaCodec cannot run in an Android isolated process, so the app's `:media` process has the app's own identity: a codec exploit there could read the profile (PROC-02). |
| Canvas memory | fixed | ImageData buffers (constructor, createImageData, getImageData, structured clone) and the temporary layers of canvas filters, shadows and self-drawImage are charged to the page's canvas budget before they are allocated; over it ImageData throws RangeError and the draw is skipped (MEDIA-01, 2026-12-24, `webapi/canvas_budget_test.go`, `canvas/budget_test.go`). |
| WebCodecs memory | open | Encoder outputs, codec descriptions and ImageDecoder data read from a stream are not yet charged (MEDIA-02). |
| Relayed WebRTC connections | fixed | A connection between two peers through a TURN relay could stall after setup, which hit proxy users (always relayed) hardest. ICE no longer answers checks on pairs it refuses to form, and gathered candidates stay in later local descriptions and are sent again after an offer rollback; relayed calls over UDP and TCP, proxy-only mode included, were tested working against Chromium (BG-02). |
| Blob URL isolation | fixed | A blob: URL was tied only to its creator's origin, so a same-origin page in another private window, another container or under another top-level site could read or revoke it once it knew the URL. Each blob URL now keeps its creator's storage key (origin, profile namespace, and storage partition with the cross-site-ancestor bit). fetch, XHR, scripts, workers, worklets, text tracks, the loader's blob: handler, frame navigations, downloads and revocation all require that key, as in Chromium; top-level navigation rules are unchanged (`engine/blob_partition_test.go`). |
| MediaSource URL revocation | fixed | `URL.revokeObjectURL` dropped any MediaSource URL without looking at the caller, so another origin could spoil a page's later attachment. A revocation from another origin, profile or partition is now ignored, as in Chromium; only window teardown removes entries unconditionally (`engine/blob_partition_test.go`). |

## 2. Per-ID status

Status values: ok, partial, gap, n/a (= n/a-by-design).

| ID | Status | Evidence / reason | Pointer |
|---|---|---|---|
| BASE-01 | ok | docs/security-model.md (2026-12-23) states the threat model: attackers covered (pages, frames, servers, networks, local documents, AI-read content), the native-code exceptions, and the limits for same-account local, kernel/administrator and physical attackers (any same-user process can read the profile; cookies and site data are not encrypted at rest; vault keys are in the OS keyring). No extensions; no updater (manual updates from GitHub Releases, checked against an unsigned SHA256SUMS file, OPS-02). Detailed policy stays in engine/SECURITY.md. | docs/security-model.md, engine/SECURITY.md |
| BASE-02 | partial | Package ownership is defined; there is no per-feature authority map (not needed at this size). | ARCHITECTURE.md |
| BASE-03 | partial | `integrity` is enforced since 2026-12-24 (Subresource Integrity, see FETCH-03). Stub remaining: `navigator.registerProtocolHandler` is a no-op. `allow-forms` is enforced since 2026-12-23 (`TestSandboxFormsBlocked`). | engine/sri.go, webapi/sri.go, webapi/globals.go, engine/sandbox_forms.go |
| BASE-04 | partial | External audits plus a fix log, with no formal gating. Fine for this project. | engine/SECURITY.md |
| BASE-05 | partial | Pure Go for every content parser; native code only in platform backends, OS services and OS codecs. The inventory is the native-code table in docs/security-model.md: macOS AppKit/Foundation/CoreGraphics through purego; Windows user32/gdi32/imm32/ole32 through syscall; on macOS and Windows Go's standard library also uses the OS certificate verifier (peer certificate bytes reach native code) and the system resolver when secure DNS is off; Linux talks X11/Wayland in Go. H.264/HEVC video decode and H.264 encode use OS codecs: Media Foundation + D3D11/DXVA (syscall/COM, media/codec/video/hw/mf), VideoToolbox/CoreMedia/CoreVideo (purego, platform/darwin/vt), VA-API/V4L2 on Linux; validated by a pure-Go pre-parser first (engine/SECURITY.md "Hardware and OS video codecs"). Next: keep the table current when native code is added. Media helper (2026-12-24): on Linux, VA-API/V4L2 load and run only in the sandboxed media helper (libva and drivers never load in the browser process; the browser keeps the pre-parsers and sends validated access units). macOS VideoToolbox runs only in the sandboxed media helper (2026-12-24): VT and CoreMedia load and parse in the helper; the browser keeps the pre-parsers. Windows Media Foundation runs only in the sandboxed media helper too (2026-12-24; DXVA hardware decode on by default, BROWSER_MEDIA_HELPER_DXVA=0 for software MFTs only; real-GPU DXVA unverified). Android (2026-12-24): MediaCodec runs only in the app's separate `:media` Java process, the codecs in Android's codec processes; nothing native loads in the Go process for video. | docs/security-model.md, media/codec/video/hw, platform/mediahelper |
| ID-01 | ok | Typed tuple and opaque origins with identity comparison; the zero value fails closed; set once per document. | internal/origin, engine/doc.go `newDocIn` |
| ID-02 | partial | One WHATWG parser, internal/whatwgurl, behind netload.Resolve (loads, policy, dialer host), the URL API, Location, a/area decomposition, reflected URL attributes, dom base/document URLs and ResolveURL, window document URLs, and blob: inner URLs for origins, secure contexts, cookie sites and address spaces (whatwgurl.BlobInner); `*url.URL.Host` is the record's host (netload FuzzResolveConsistency); requests are built from the parsed URL, not a String()/Parse round trip, and hosts an HTTP Host header cannot carry are never dialed. css.ResolveURL still uses net/url (netload/TODO.md). Long hosts are not elided host-first in the UI. | internal/whatwgurl, netload/url.go |
| ID-03 | ok | blank, srcdoc, data: and blob: inheritance is correct; every `file:` document has its own opaque origin (fixed 2026-12-22, top 1; `TestFileDocumentIsolation`). | internal/origin `FromURL` |
| NAV-01 | partial | Source identity is carried and javascript: is checked at run time; page-opened tabs keep their initiator (`NavigateFrom`) and page-initiated traversals are marked as such (2026-12-22). History traversal itself is browser-style (no initiator), and a sandbox without `allow-scripts` can still run javascript: in a same-origin target. | engine/navsec.go `jsURLAllowed`, policy.go `openTab` |
| NAV-02 | ok | Fixed 2026-12-22 (top 3): page-initiated navigations cannot cancel a pending browser-initiated one and the bar always shows the committed or pending browser-initiated URL (`TestAddressBarInvariant`, `TestUIAddressBarInvariant`). Error, view-source and resubmission pages are static and escaped. Userinfo is kept in the bar on error pages. | engine/navui.go |
| NAV-03 | ok | Stale tasks are dropped by document generation. `Window.Close` cancels the context, timers, workers and WebSocket. Back/forward cache (engine/bfcache.go): a cached document is frozen (no script, timers or animation; workers stop at their next task), tasks posted for it are queued and run only after restore, and it is evicted without unload events on script attempts, BroadcastChannel or IndexedDB versionchange, clearing cookies or site data, a changed JavaScript setting, memory pressure or timeout. | TestReauditStaleReferencesAfterNavigation, engine/bfcache_test.go |
| NAV-04 | ok | Sandbox inheritance, popups, frame-ancestors/XFO, postMessage and traversal checks are OK. `allow-forms` and CSP form-action are enforced since 2026-12-23, and a CSP `sandbox` directive feeds the same flags as the attribute. `window.open` returns only a cross-origin WindowProxy and COOP severs the relationship; `document.domain` cannot be set. POST entries are never replayed without the resubmission interstitial. | engine/sandbox_forms.go (`TestSandboxFormsBlocked`, `TestCSPFormAction`), engine/navui.go `confirmResubmit`, engine/popup.go |
| PROC-01 | partial | Web content still runs in one unsandboxed process (trade-off below). GPU WebGL (2026-12-24, Linux, per-site opt-in, off by default) runs only in a sandboxed helper (the browser re-execs itself in the "gpu" role): own user/mount/PID/net/IPC/UTS namespaces, tmpfs root with /usr read-only, the render node and minimal /sys, Landlock, nnp, no caps, seccomp-bpf with TSYNC (no sockets, exec, fork, unshare, ptrace). Isolation unit: the helper protects the browser process (profile, cookies, network, files) from the GPU driver, not GPU sites from each other (one helper holds every opted-in site's WebGL state); origin-clean checks keep cross-origin pixels out of it. 17/17 escape probes denied with the real NVIDIA and Mesa drivers loaded. Hardware/OS video codecs (2026-12-24, Linux, on by default): the "media" helper role, same sandbox (namespaces, tmpfs root, Landlock, nnp, no caps, seccomp with TSYNC after libva/driver load) with only DRM render nodes, V4L2 nodes that VIDIOC_QUERYCAP identifies as memory-to-memory codecs (since 2026-12-24: capture nodes excluded, USB nodes never opened), their sysfs dirs, /usr and /etc/libva.conf; 17/17 escape probes denied with the AMD VA driver loaded. One media helper serves all pages. `-tags novaapi` keeps the helper for V4L2 codecs without a render node; builds with no helper (`-tags nogpu`, Linux architectures other than amd64 and arm64) replace the Linux codec backends with disabled stand-ins, so no platform codec runs in the browser process (only the unsafe `BROWSER_MEDIA_HELPER=0` does that; `platform/mediahelper/role_linux_off.go`). macOS (2026-12-24): the "media" role under a deny-default Seatbelt profile (sandbox_init, applied after VideoToolbox loads and probes, before any page data): no file reads besides /dev/null, no writes, no network, no fork/exec, no signals, no IOKit, Mach lookups only to com.apple.coremedia.videodecoder/videoencoder (VT runs its sessions in Apple's XPC services), a short sysctl read list; 19/19 escape probes denied on Intel (macOS 26.7) and Apple M2 (macOS 26.3), zero sandbox violations during decode and encode. Windows (2026-12-24): the "media" role started suspended and assigned to a job (kill on close, one process, memory ceiling, all UI limits) before it runs; token with every privilege deleted but bypass traverse, deny-only groups, restricting SIDs (Users, Everyone, logon), low integrity, AppContainer with zero capabilities (no network, loopback included; no profile or HKCU); LockDown after MF starts: with BROWSER_MEDIA_HELPER_DXVA=0 no window station or desktop, and untrusted integrity, win32k off, no dynamic code, Microsoft-signed images only, strict handles, all mandatory; with DXVA (the default) desktop access, strict handles, and, when the probe found no hardware decoder, the other steps as best effort; 18/18 escape probes denied in every mode. Residuals: DXVA (default) gives desktop access and, with a hardware decoder, only strict handles at low integrity (the GPU driver needs win32k, dynamic code and vendor images; untested on real GPUs); the reduced mode without AppContainer (BROWSER_HELPER_NO_APPCONTAINER=1) keeps network access; no LPAC. | platform/helper, platform/gpu/sandbox, platform/gpu/client (escape-probe tests), platform/mediahelper (TestEscapeProbes) |
| PROC-02 | partial | GPU helper policy is verified on Linux amd64 with NVIDIA 595 and Mesa radeonsi (integration tests spawn the real helper; arm64 seccomp arch check present, untested on hardware). Android media service (2026-12-24): a separate `:media` process with the app's uid and SELinux domain (untrusted_app), not an isolated process: in isolated_app the media.player and hwservicemanager lookups are denied and Codec2's client aborts the process (logcat, API 37 emulator), so MediaCodec cannot run there. It is a crash boundary only: a bug exploited in that process (our Java service code, or a codec library loaded into it) runs as the app and can read the profile (cookies, password store). Most codec code runs in Android's sandboxed codec processes instead (media.swcodec, the vendor codec service); still better than codecs in the Go process. Without unprivileged user namespaces the GPU is not used (software WebGL) unless the user explicitly allows the Landlock+seccomp-only mode. Android, Windows and macOS: no GPU helper, software WebGL. No setuid launcher. Media helper: same launcher and modes; without user namespaces (and without the reduced-mode opt-in) or without a codec device no helper starts and hardware video is off (VP9/AV1 in Go). macOS media helper: Seatbelt is a deprecated (since 10.8) private-profile API, still used by Chromium and WebKit; if it cannot be bound, no helper starts and H.264/HEVC are off. | platform/gpu/client `Available`, platform/mediahelper |
| PROC-03 | ok | Browser: only DISPLAY, XDG and proxy environment variables are read. GPU helper: empty inherited environment (stage 1 sets only the driver pins: vendor JSON, external platforms off, shader disk caches off), exactly fds 0-2, the SEQPACKET socket and a sealed memfd; no display connection; sandbox applied in stage 1 before any page data, seccomp after driver warm-up and before the first command, on all threads (TSYNC). Init audit (ptrace) of the real binary in the helper role: no display, profile, home, socket or env access before the role runs. Media helper: empty environment except driver pins (libva quiet, shader caches off); probes run in the helper before seccomp, results cached by the browser; init audit rule kept: helper invocations never probe codecs from package init (media/codec/video/hw/all). macOS media helper: empty environment, working directory /, fds 0-2 (stdin/stdout /dev/null), a SOCK_STREAM socket and an unlinked POSIX shm object; the binary is checked to be the one the browser started from; kqueue NOTE_EXIT parent-death. | platform/helper, gpu/tracer (lab) |
| PROC-04 | ok | GPU helper fails closed: any sandbox, robust-context, renderer (software rasterisers refused) or required-feature failure means software WebGL, never an unsandboxed helper (unless the explicit reduced-sandbox setting). A crash, hang (4 s deadline) or GPU reset loses the affected contexts (WebGL context loss) and they restore in software in the browser process (our own memory-safe renderer, never the driver); the guilty site is blocked from GPU for the session and 4 losses in 60 s disable GPU. Media helper fails closed: 2 s per-call deadline (open 10 s); crash or hang kills and restarts it with backoff; VP9/AV1 continue in the Go decoders, H.264/HEVC report a decode error and reopen at the next key frame; 3 losses in 2 min disable hardware codecs for the session; `BROWSER_MEDIA_HELPER=0` is the only (unsafe) way back to in-process. Crash/hang injection tested through a real helper. Android: same deadlines and disable rule; the shell kills the `:media` pid and the service exits on socket EOF; hang injection tested on the emulator; `BROWSER_MEDIA_HELPER=0` turns hardware video off there (no in-process codecs). | platform/gpu/client, webgl/gpu.go, media/codec/video/hw/remote |
| IPC-01 | ok | The in-process "IPC" is the webapi Host. Each host is bound to its docState with `unloaded` checks; cross-window access goes through the origin-keyed membrane. Media helper protocol (media/codec/video/hw/remote, doc.go): versioned hello, per-op bounded messages, the browser owns session ids and tokens and revalidates every reply. | engine/host.go, media/codec/video/hw/remote |
| IPC-02 | ok | Narrow Host interface plus typed extensions; no generic eval bridge; internal pages run without script. | |
| IPC-03 | ok | Display-server input is bounded: X11 setup, reply and event caps; clipboard and INCR caps; Wayland hostile tests; Win32 queue cap. Clone limits apply. GPU helper (2026-12-24): bounded SEQPACKET messages (64 KiB), a never-panicking decoder (fuzzed) on both sides, reply tokens checked (unknown replies dropped), helper-written shared memory copied out before use and never trusted for sizes, the memfd sealed against shrinking. Media helper (2026-12-24): 64 KiB SEQPACKET messages, never-panicking reader on both sides (FuzzReplies, FuzzServer), unknown tokens dropped, malformed replies kill the helper; frame descriptors bounds/alignment/overlap-checked against the sealed memfd before any access; arena frames wrapped read-only-by-convention (helper writes can only change pixels), channel frames copied out. macOS: SOCK_STREAM with 4-byte length framing (same caps and readers); POSIX shm that macOS sizes only once, so the helper cannot shrink it. Android: SOCK_STREAM from the shell, fd types checked (stream AF_UNIX socket, memfd or ashmem) and the region's size checked before mapping (shell cap 64 MiB); the Java service bounds every field and hangs up on malformed input (JDK fuzz harness). | platform/x11/conn.go, webapi/clone.go |
| IPC-04 | ok | Transfer detaches buffers; clone copies. SharedArrayBuffer (and shared WebAssembly.Memory) serialization since 2026-12-24 as Chromium: only from a cross-origin isolated realm, never for storage (history state, IndexedDB), and deserialization only in the same agent cluster (a window and its dedicated workers; elsewhere `messageerror`). The block itself is shared, never copied; Atomics are sequentially consistent (`internal/sharedmem`). Tests: `TestSAB*`, `TestSharedWasmMemoryWorker`, `TestCOIWorker*`, oracle `coi/*`. | webapi/clone.go, webapi/isolation.go, internal/sharedmem |
| IPC-05 | ok | No broker capability tokens. The GPU helper protocol is documented in platform/gpu/proto (roles, ops, replies, token rules, shared-memory layout); the browser names all objects and validates every WebGL call before encoding (ANGLE-style), the helper revalidates names, sizes and shared-memory ranges. Media helper ops and shared-memory layout are documented in media/codec/video/hw/remote (doc.go, proto.go). | platform/gpu/proto |
| NET-01 | partial | stdlib TLS ≥1.2 with verification always on and no InsecureSkipVerify. Revocation (2026-12-24): stapled OCSP responses are checked with our own bounded parser (signature by the issuer or a delegated id-kp-OCSPSigning responder, CertID, times with 5 min skew); "revoked" fails the connection as a certificate error, anything else is ignored (fail open, as Chrome), except OCSP Must-Staple leaves, which fail closed without a valid "good" response (as Firefox); on every TLS path: pools, WebSocket, https proxies, DoH, Android DoT, TURN over TLS (netload/ocsp.go, `TestOCSPStapleLoopback`, `FuzzOCSPStaple`). No network OCSP or CRL fetches (privacy, latency). No pushed revocation list and no CT checks yet ("Open gaps" item 10). WebSocket goes through netload (proxy honoured, top 10 fixed). Extra trust anchors only by user action (`-extra-ca`, about:settings Trusted certificates), added to the system roots, never replacing them, flagged in site info (netload/trust.go). DNS: system resolver by default; opt-in DNS over HTTPS (package doh: strict wire parser, fuzzed; "with fallback" or "only" modes, local and search-domain names stay on the system resolver, fail-closed error page in "only" mode) with ECH from HTTPS records (rejection/retry-config handling in netload/resolver.go; fails closed once ECH was attempted: an oversized or unusable retry list never leads to a plaintext-SNI retry; ECH lists are checked against crypto/tls's own rules, an unusable one means no ECH, never a failed connection); answers share the partitioned DNS cache and the connected-IP checks. wss: uses the same TLS dial path as https (ECH, 15 s handshake bound). Connections, preconnects and TLS sessions are generation-stamped: nothing set up before a trust change (added roots), a resolver change or a clear is used after it (`ErrNetworkChanged`). TLS failures are typed (`netload.TLSError`, `IsTLSError`); error pages and the address bar classify by type, never by message text, and certificate error pages show "Not secure", never the padlock (2026-12-24 external TLS fuzzing findings, `netload/tlsregress_test.go`, `engine/neterror_test.go`, `ui/siteinfo_tls_test.go`). | netload/netload.go:~290, netload/ocsp.go, doh/, netload/resolver.go, netload/tlserror.go |
| NET-02 | partial | HSTS is sound: verified chains only, no IP hosts, max-age=0 deletes, checked per hop; a redirect back to http from a host HSTS now covers (header on that same response) is an HSTS upgrade, never an HTTPS-Only "Continue to HTTP site" interstitial (2026-12-24). Preload list: Chromium's full list (98,069 force-https entries of transport_security_state_static.json, revision 2026-12-14) plus 294 curated additions, compiled in, regenerated with `go generate ./netload` (2026-12-24). Mixed content is checked per hop, and for WebSocket (top 10 fixed). `isSecureContext` follows HTML: the top-level creation URL decides (a top-level about:blank by its creator's origin), and only about:blank/about:srcdoc among about: URLs are trustworthy; document URLs that do not parse never fall back to about:blank. | webapi/window.go secureContext |
| NET-03 | ok | Bad ports and local network access (decided on the connected IP) are enforced since 2026-12-22 (top 7, `netload/localnet_test.go`); the WebSocket handshake is bounded in `Loader.DialWebSocket`, which webapi uses. Per-page connection caps for script traffic and WebSockets (top 2 fixed, `webapi/netbudget.go`). Decompression caps are fine. | netload/localnet.go |
| FETCH-01 | partial | secfetch covers fetch, XHR, beacon, modules, fonts and crossorigin elements, and netload sends Fetch Metadata headers. Referrer policy is applied as in Chromium (engine/referrer.go, netload/referrer.go, default strict-origin-when-cross-origin). It covers the document's `Referrer-Policy` header and `<meta name=referrer>` (legacy keywords), inheritance by about:blank/srcdoc/data:/blob: documents and blob:/data: workers, a worker's own header, `referrerpolicy` on a/area/img/script/link/iframe, `rel=noreferrer` on a/area (ignored on forms, as in Chromium), fetch()/XHR/beacon/EventSource defaults, module imports inheriting the script element's policy, no referrer from opaque-origin documents, and the srcdoc referrer source. Every redirect hop applies the policy to the value the previous hop sent, a redirect's `Referrer-Policy` updates it, and `document.referrer` is the Referer the navigation actually sent. Hardening deviation: an https→http downgrade never carries a referrer. A muted (cross-origin no-cors) classic script is named by its request URL, so stack traces do not reveal where a redirect led; its import() base is about:blank (external review 2026-12-23, `engine/muted_script_url_test.go`). Tests: netload `TestReferrerRedirectHops`, `TestReferrerForPolicies`; secfetch `TestReferrerRedirectHops`; engine `TestReferrer*`, `FuzzReferrerPolicyValues`; oracle `websec/referrer-*` (7 pass, 1 XFAIL: a Chromium document.referrer quirk). Most of WPT referrer-policy cannot run yet: the runner lacks the /common/security-features/subresource/*.py handlers. Left: see engine/TODO.md (CSS-initiated requests use the document as referrer, not the style sheet; reload and history traversal do not resend the original referrer; window.open "noreferrer" still sends one; frames[i].location = url uses the target, not the calling document, as source; a static import's referrer is the document, not the importing module). | netload/referrer.go, engine/referrer.go, engine/resfetch.go, engine/preloadscan.go, webapi/referrer.go |
| FETCH-02 | ok | Opaque responses have a null body and empty headers; CORS expose filter; timing gated by TAO. The Cache API (2026-12-23, secure contexts only) stores opaque responses padded as in Chromium, partitioned like other storage. | webapi/network_fetch.go, webapi/cachestorage.go, profile/cachestore.go |
| FETCH-03 | partial | Strict stylesheet MIME and classic-script nosniff/image/media/csv blocking (fixed 2026-12-22, top 4, `TestStrictStyleSheetMIME`, `TestStrictClassicScriptMIME`). Subresource Integrity since 2026-12-24, as Chromium: classic and module scripts, the import map `integrity` section, modulepreload, `<link rel=stylesheet>`, `<link rel=preload>` and fetch(); sha256/384/512, strongest algorithm wins, opaque (no-cors cross-origin) responses fail, a failure blocks the resource, fires `error` and logs Chromium's message (engine/SECURITY.md "Subresource Integrity"; `engine/sri_test.go`, `FuzzParseIntegrity`, oracle `websec/sri-*`). Cross-Origin-Resource-Policy since 2026-12-24 on every no-cors response from another origin (also without COEP, as Chromium), with COEP `require-corp`/`credentialless` for documents, frames and dedicated workers and COOP `same-origin-plus-COEP` (engine/SECURITY.md "Cross-origin isolation"; `TestCOI*`, `FuzzParsePolicies`); CORP is read from the final response of a redirect chain only. Stylesheet provenance binding is OK (N2/N4). | engine/mimecheck.go, engine/sri.go, webapi/sri.go, internal/csp/integrity.go, internal/coi, engine/coi.go |
| FETCH-04 | n/a | Single address space; no ORB. Once bytes are fetched, a memory-safety bug can reach them. | |
| STATE-01 | ok | Public suffix list from x/net, `__Host-`/`__Secure-` prefixes, HttpOnly, Secure, Lax by default; opaque origins get SecurityError. | netload/cookies.go |
| STATE-02 | partial | HTTP cache is partitioned. localStorage, sessionStorage (per tab), IndexedDB, the Cache API (2026-12-23, secure contexts only) and service worker registrations (2026-12-24, profile/swstore; memory only in private profiles) are keyed by (top-level site, origin) like Chrome; first-party localStorage keeps its old files (migration is a no-op); opaque origins (sandboxed, data:) get no storage (SecurityError). HSTS, preflight cache and connection pool are global. | engine/storagekey.go, engine/host.go, profile/buckets.go, profile/storage.go; tests engine/storage_partition_test.go (TestStoragePartitioning, TestStorageOpaqueOriginsDenied), profile/buckets_test.go, webapi/idb_test.go (TestIDBOpaqueOriginDenied), engine/cachestorage_test.go (TestCacheStoragePartitioning, TestCacheStorageWorkerAndSandbox) |
| STATE-03 | partial | Clearing covers history, cookies, cache, HSTS and site data (localStorage + storage buckets: IndexedDB, Cache API caches and service worker registrations (2026-12-24: running workers stopped, `TestServiceWorkerOffline`), open connections force-closed; profile API per site, per origin or all). Storage quotas: per bucket min(10% of disk, 2 GiB) shared by IndexedDB and the Cache API (opaque responses padded as in Chromium; caches, entries, key, header, body and batch sizes bounded, profile/cachestore), profile cap min(10 GiB, 33% of free), LRU eviction of non-persistent buckets; QuotaExceededError past quota. No Clear-Site-Data header. Per-site clearing UI: about:settings?page=sitedata (2026-12-24: search, per-site Delete, Delete all; actions only through the settings channel with its token, never from a loaded URL). Private mode is memory-only; private windows of a regular run deliberately keep the regular profile's bookmarks and password vault (explicit saves; a fill updates last-used), and "Always open private windows" (off by default, 2026-12-23) makes new windows private: scope in engine/SECURITY.md "Private browsing". localStorage: 5M code units per area and a profile-wide cap (256 MiB, 64 MiB in memory) with LRU eviction of the areas of other origins no open document uses (2026-12-24). The storage event (2026-12-24) reaches only the documents sharing the changed area (same profile, partition and origin; never private windows, containers or back/forward cached pages), at most 1000 queued per window (`engine/storageevent_test.go`). Containers (2026-12-23, profile/containers.go) give a tab its own cookies, storage, HTTP cache, HSTS, DNS/TLS state and permission decisions; BroadcastChannel and Web Locks, which were shared between private and regular windows of one process, are now keyed by the profile's namespace (`TestStorageNamespace*`, `TestContainer*`). | engine/settings_sitedata.go, engine/settings_subpage.go, profile/buckets.go (ClearSiteData/ClearOriginData/ClearAllSiteData); tests profile/buckets_test.go (TestClearSiteData, TestEvictionLRU, TestBucketQuotaEnforced), profile/storage_test.go (TestLocalStorageEvictionLRU, TestLocalStorageEvictionAfterRestart, TestLocalStorageAccountingClear), profile/idb/backend_test.go (TestBackendQuota), profile/cachestore_test.go (TestCacheStorageSharesBucketQuota, TestCacheStoragePersistsAndClears, TestCacheStorageEviction), profile/cachestore (fuzz targets) |
| STATE-04 | ok | No client certificates. URL credentials are stripped; Authorization is dropped on cross-origin redirects. WebAuthn (2026-12-23): passkeys of a platform software authenticator in the vault; RP ID = effective domain or a PSL-checked registrable suffix, secure contexts with domain hosts only, cross-origin frames need the publickey-credentials Permissions Policy, every ceremony behind a browser-drawn prompt, "no passkey"/"excluded" outcomes only after a user-dismissed notice (engine/SECURITY.md "Passkeys"). HTTP authentication (2026-12-23): Basic/Digest credentials in memory per origin + realm, sent only first-party, prompts only for navigations and same-origin frames and subresources, rate-limited, browser-drawn dialog (engine/SECURITY.md "HTTP authentication prompts"). | engine/passkey.go, webauthn/; tests engine/passkey_test.go, webauthn/webauthn_test.go (W3C vectors) |
| STATE-05 | partial | `:visited` never matches (good). `performance.now()` and event timestamps are coarsened to 100 µs (5 µs when cross-origin isolated, with SharedArrayBuffer, as Chromium; webapi/timeclamp.go). No test that clearing invalidates in-flight work. Next: such a test. | webapi/window.go `nowMS`, webapi/isolation.go |
| STATE-06 | partial | Frozen UA string. HSTS and the global caches can act as supercookies; no bounce-tracking defence. | |
| EXEC-01 | ok | Receivers are checked by Go type assertion. A Proxy or forged prototype throws "Illegal invocation" (probe). External review 2026-12-23 (P2, fixed): a ClipboardItem thenable could keep clipboard.write's completion callback and call it again later; values now go through PromiseResolve with the realm's original Promise and `then` (one-shot resolving functions, plus a settled flag set before the write), and the system clipboard is only reached from a fully active document (webapi `clipboardWrite`, engine `webHost.clipboardAllowed`). No other webapi code calls a page-supplied `then`. | webapi/binding.go `HostAs`, webapi/clipboard.go `clipboardValueText` |
| EXEC-02 | ok | 27 reentrancy probes (valueOf detaching or resizing buffers, resizing a canvas, removing nodes, custom-element reactions) stayed consistent. Host panics are recovered. | webapi/binding.go:~94 |
| EXEC-03 | partial | VM bounds are good: call depth, 1 GiB per runtime, 4 GiB process ceiling, regex budget, time limit. Native style, layout, dom and canvas work polls the interrupt state (top 9 fixed), and so does script-driven HTML parsing (RES-03). WebAssembly (owner decision 2026-12-23) is an interpreter over a validated register IR: no executable memory, bounds-checked linear memory without reservations, per-memory / per-Store / process byte caps, bounded call depth, value stack and host re-entry (RangeError), and the JS interrupt is polled at loop back-edges and calls (engine/SECURITY.md "WebAssembly"). Fixed 2026-12-24 (re-audit): a cross-instance tail call or exception unwind could leave the callee on part of the caller's memory state; every frame switch now installs the running instance's memory (`wasm/tailcall_isolation_test.go`). Wasm memories are host-owned ArrayBuffers accounted by the Wasm Store's caps, not by the JS heap limit (js/TODO.md). Go-side network buffers have their own per-page budget, not the JS heap limit (top 2 fixed; external-memory charge requested in js/TODO.md). | js/memacct.go |
| EXEC-04 | n/a | No bytecode, code cache or snapshot. Wasm modules are validated and translated in memory per process and never cached to disk. | |
| PARSE-01 | ok | Limits in the HTML parser and XML entity budget (no external entities); CSS var() token budget, plus a per-engine budget for retained substituted custom-property tokens (single `var()` values share tokens). calc, :is, @media nesting, var() billion-laughs and `<use>` fan-out probed bounded. CSS nesting `&` DAGs are memoized in matching and capped at parse time, `@import` cycles/shared sheets are walked once (engine skips imports of an ancestor URL), and `@scope` matching is O(depth) and interruptible (independent review H1-H4, css/TODO.md). | html/parser.go, xml/parser.go, css/cascade.go, css/match.go, engine/styles.go |
| PARSE-02 | ok | Iterative serializer escapes `<` and `>` in attributes; 14 mXSS round-trip vectors behave as in Chrome. | html/serialize.go |
| PARSE-03 | partial | CSP Level 3 is enforced since 2026-12-23 for documents and workers (headers and meta, fetch, script, style, base-uri, form-action, sandbox, upgrade-insecure-requests, eval and `wasm-unsafe-eval`; report-only kept separate; inheritance for about:blank/srcdoc, blob:, data: and workers); frame-ancestors/XFO as before. Redirects are checked before they are followed (netload/secfetch `CheckRedirect`); window.open popups inherit the opener's policy; upgrade-insecure-requests covers top-level navigations to the page's host. Trusted Types since 2026-12-24 (`trusted-types`, `require-trusted-types-for 'script'`, the trustedTypes API and default policy, all DOM, timer, worker and javascript: URL sinks; engine/SECURITY.md); Subresource Integrity since 2026-12-24 (see FETCH-03). eval and the Function constructors follow Chromium since 2026-12-24: a TrustedScript argument is code (js `SetCodeLike`, HostGetCodeForEval), plain strings go through the default policy's createScript and are refused under enforcement otherwise, and violation samples carry the source (js `SetCompileStringsHook`; YouTube's BotGuard needs eval(TrustedScript), `engine/media_spa_test.go`). Missing: violation report delivery (known gap), 'trusted-types-eval'. Internal pages run no script at all. Next: report delivery. | engine/csp.go, internal/csp (`FuzzParse`, `FuzzTrustedTypes`, `FuzzParseIntegrity`), webapi/csp.go, webapi/trustedtypes.go, engine/sri.go; tests engine/csp_test.go, webapi/csp_test.go, */trustedtypes_test.go, engine/sri_test.go, oracle websec/tt-*, websec/sri-* |
| MEDIA-01 | ok | Per-image, canvas, ImageData, font (sfnt/ot budgets) and blur limits are good; per-page and process-wide decoded-image budgets with LRU discard and re-decode, a 256 MiB per-image cap with frames, and per-page/process web-font budgets (fixed 2026-12-22, top 6, `engine/imagebudget_test.go`). WebGL (2026-12-23): shader complexity budgets (source, preprocessor, nesting, scalars, uniform blocks, inlined size), per-draw lane-instruction and 2 s time budgets with context loss on abuse, overflow-safe draw/pixel-store size checks, and per-context/per-page storage budgets including interpreter scratch (engine/SECURITY.md "WebGL"). Since 2026-12-24 rasters whose size a page controls (SVG images, masks, gradient tiles) are capped at 16384 px per side and 16 Mpx with overflow-free sizing, SVG image rasters are admitted through the image budgets, and PDF inline image sizes are computed without overflow and checked against the stream (`gfx/rastersize.go`, `pdfread/inlinesize_test.go`). ImageData buffers and canvas filter and shadow layers are charged to the canvas budget (1 GiB per page) since 2026-12-24. | engine/imagebudget.go, gfx/rastersize.go, engine/paintcache.go; webgl, webgl/glsl, webgl/sir |
| MEDIA-02 | ok | Provenance per cache entry; taint carried through ImageBitmap, transferToImageBitmap and canvas-to-canvas; exports check it. Media elements carry per-load origin-clean state across redirects; Web Audio gets silence from cross-origin no-CORS media (review 3, M1, `engine/sec3_media_test.go`). WebGL texImage/texSubImage reject tainted images, videos, canvases and ImageBitmaps with SecurityError, so tainted pixels never reach the shader interpreter. WebCodecs VideoFrames can only be built from origin-clean sources, so they never carry tainted pixels (2026-12-24); codec input is fuzzed through the WebCodecs path (`FuzzVideoDecode`, `FuzzFrameBuffer`, `FuzzAudioData`) and codec queues and frame memory are budgeted (engine/SECURITY.md "WebCodecs"); since 2026-12-24 script-built chunks and ImageDecoder buffer data are charged to the page's memory budget. Open: encoder outputs, codec descriptions and stream-fed ImageDecoder data are not charged yet. | TestCanvasImageProvenance, TestWebCodecs* |
| MEDIA-03 | ok | SVG-as-image loads data: URLs only, including nested images, foreignObject and `@import`; no alternate path found. Built-in PDF viewer (2026-12-23): no process isolation, so pure-Go parsing with per-render budgets (operators, decoded bytes, pixels, fonts, deadline, interrupt), bounded recursion and decoder caps, fuzzed; the viewer document has no script realm and PDF actions other than links are never run (engine/SECURITY.md "PDF viewer"). WebGL shaders (2026-12-23): our own GLSL ES front end and interpreter, no driver or JIT in the process; fuzzed (FuzzCompile, FuzzLink, FuzzExec, upload/sample/draw fuzzers) and independently reviewed (17 findings fixed). GPU mode (opt-in, 2026-12-24): the driver's compiler runs only in the sandboxed GPU helper and only sees GLSL re-emitted from our validated IR (webgl/glslgen: generated names, loop caps, clamped indices, zero-initialised registers; differential-tested on 3339 CTS shaders, fuzzed). | engine/images.go `svgImageProvider`; pdfread, pdfrender, engine/pdfview.go; webgl/glsl, webgl/sir |
| UI-01 | ok | Fixed 2026-12-22: fullscreen notice with the host (top 8), address bar shows only committed/pending browser-initiated URLs (top 3), terminal output escaped (`TerminalSafe`), dialogs name the host. IDN is shown as punycode (safe). | ui/navui.go, ui/dialog.go, ui/features.go |
| UI-02 | ok | Fullscreen is top-level only; it consumes activation, needs a new gesture after a user exit and re-entry is rate-limited (fixed 2026-12-22). Clipboard writes (async clipboard, execCommand copy/cut) need transient activation, and since the external review of 2026-12-23 one write() call writes at most once, and never after its document stopped being active (`TestAuditClipboardRepeatedCompletion`, `TestClipboardReceiverNeedsActiveDocument`). Reads need the clipboard-read permission of the top-level origin (prompt needs activation). Notifications: permission per top-level origin, prompt only with transient activation, cross-origin frames, insecure contexts and private profiles denied (engine/notifications.go). No geolocation. Camera, microphone and display capture (2026-12-23, behind the WebRTC pref): permission is the top-level origin's, evaluated for the calling document (secure context chain, Permissions Policy with header and `allow`), stored per origin (memory only in private profiles); display capture needs and consumes activation and is never remembered; 7-day embargo after 3 dismissals, 5 prompts per document per minute, one prompt per page, hidden tabs wait, a gesture is needed after a denial; device ids are HMAC(salt, top-level origin, id) (engine/SECURITY.md "WebRTC, capture and permissions", `TestCapture*`). | engine/fullscreen.go, engine/navui.go, webapi/clipboard.go, engine/clipboard_glue.go, engine/permissions.go, engine/capture.go, engine/permpolicy.go |
| UI-03 | ok | Synthetic events never activate; popups and fullscreen consume activation; dialogs are real tab-modal prompts with Chrome's abuse protections, negative answers without a UI (fixed 2026-12-22). Capture prompts and the screen picker are browser-drawn, name the top-level origin in address-bar form, ignore input for 500 ms, take no keys until clicked, default to Block; no UI denies; capture indicators (tab badge, address-bar icon with Stop, sharing bar) follow the engine's capture registry until the device is closed (`TestPerm*`, `TestCaptureIndicators`). | engine/activation.go, engine/navui.go, ui/dialog.go, ui/permission.go, ui/capturebar.go, ui/screenpicker.go |
| FILE-01 | ok | `file:` reads use O_NONBLOCK and reject FIFOs and devices, with size and directory caps. Pages only embed files (opaque per-document origins, no fetch/XHR) and never reach protected paths after symlink resolution (fixed 2026-12-22, `netload/filepolicy_test.go`). | netload/file.go, filepolicy.go |
| FILE-02 | partial | Downloads (package download, engine/downloads.go): danger classification by extension, declared type and leading bytes, `<a download>` names only for same-origin chains, a per-site automatic-download permission, a mark of the web recorded, Open refused for dangerous files. File chooser: needs transient activation, one per page, browser-drawn (engine/filechooser.go). Drag and drop within a document and from other applications (engine/dnd.go, engine/extdrag.go). Printing binds a session to its document (PS-2). Clipboard writes need activation, reads need a permission. `registerProtocolHandler` is a no-op. Android (2026-12-24): a download opened in another app is shared as a new file in its own randomly named directory, read-only to the granted app; grants are revoked and the files deleted after an hour or beyond the newest 16, so a grant never reaches a later file of the same name (`android/shell` Shares.java, plain-JVM tests). Open: Save as PDF bypasses download.Manager (no mark of the web), IPP over plain HTTP to a remote `$CUPS_SERVER` (PS-7). | engine/downloads.go, engine/filechooser.go, engine/dnd.go, engine/print*.go |
| FILE-03 | ok | Pages can never load the profile directory, the default data directory, /proc, /sys or /dev (symlinks, `..`, /proc/self/root, swap detection); fixed 2026-12-22. Since 2026-12-23 (independent review) every symlink on the way is checked (links to /proc/self/exe, /proc/self/cwd), and the resolved path is opened one component at a time without following symlinks (os.Root), so a swap of the file or a parent directory is refused (`netload/neon_review_test.go`). | netload/filepolicy.go |
| BG-01 | ok | Workers take their origin from the creator, opaque for data:. 16 per page (64 when cross-origin isolated); since 2026-12-24 a worker name over 64 KiB throws and queued workers count bytes (names and script URLs, 16 MiB together). Service workers (2026-12-24) have bounded event queues, and Background Sync runs one dispatcher per registration (256 waiting tags, 16 events running) instead of a goroutine per call (engine/SECURITY.md "Profile pages and profile state"). terminate() and close interrupt them, nested workers included; since the independent review (H1, 2026-12-23) termination is final (the runtime is re-interrupted until the worker goroutine exits; queued microtasks, timers, rAF callbacks and further listeners no longer run). Workers inherit the creator's site for cookies (H3). | webapi/worker.go, webapi/sw_scope.go, webapi/neon_review_test.go |
| BG-02 | ok | WebSocket: Mixed Content, HSTS, proxy, bad ports and local network access through `netload.DialWebSocket` and the host hook (top 10 fixed); count caps, read backpressure, message and send-queue limits (top 2 fixed). The Origin header and SameSite handling (N6) are correct; worker WebSockets use the creator's site for cookies (independent review H3, 2026-12-23). Frame writes are serialized; Blob messages stay charged to the page budget (independent review M4, H4). WebRTC (2026-12-23; on by default since 2026-12-24, a switch turns it off): RTCPeerConnection in secure contexts only by default (deliberate deviation from Chromium, section 3), ICE address policy by permission (mDNS names without capture permission, relay-only through a proxy; since 2026-12-24 TURN over TCP/TLS really tunnels through the user's proxy with HTTP CONNECT and fails closed, never direct, rtc/pc/netreal.go), STUN/TURN destination checks (bad ports, metadata, private servers named by public pages) in `rtcBlocked`; protocol limits are in rtc.Limits (design b'). Relayed connections that could stall after setup (ICE answering checks on pairs it refuses; candidates lost after an offer rollback) are fixed since 2026-12-24 (`TestNoAnswerOutOfScope`, `TestRelayAnswerAfterRollback`). | webapi/network_ws.go, webapi/netbudget.go, engine/rtc.go |
| BG-03 | ok | Transfer detaches; duplicate or detached entries are rejected; a detach mid-serialization yields an empty buffer (probe). Port queues are bounded. | webapi/clone.go |
| PRIV-01 | ok | No extensions. Internal pages run without script in an opaque origin, with single-use action tokens. | engine/internalpages.go |
| PRIV-02 | ok | No debug endpoints in production code. The only automation endpoint is the MCP agent server: `-mcp` uses stdin/stdout (no socket); attached mode is off by default, enabled only from about:settings with a user gesture, binds 127.0.0.1, needs a 32-byte bearer token compared in constant time, refuses any request with an `Origin` header, checks `Host` (DNS rebinding), accepts only `POST` JSON, and asks the user to approve each session (engine/SECURITY.md "Agent control (MCP)"). | mcp/http.go (`ListenLoopback`), mcp/http_test.go |
| PRIV-03 | ok | No production test bypasses; `AllowMixedContent` is unused; environment variables are display/debug/proxy only. A pasted `javascript:` URL runs (Chrome strips it). | |
| PRIV-04 | ok | No shared workers and no prerendering. Service workers (2026-12-24) need a secure context and a same-origin script, are partitioned like storage, obey the site's JavaScript setting, run under time limits and bounded queues, and are listed on about:serviceworkers (engine/SECURITY.md "Profile pages and profile state"). Frozen back/forward-cache documents run no script. Agent control and the AI assistant never reach internal pages, file: URLs or private windows, and their tools see page content as untrusted data (engine/SECURITY.md "Agent control (MCP)", "AI assistant"). | engine/bfcache.go, engine/serviceworker.go, agent/, assistant/ |
| RES-01 | partial | Many per-resource caps exist: engine fetch queue, timers, console, frames, workers, JS heap, and a per-page budget for script network traffic, buffered bytes and sockets (top 2 fixed). Decoded images and web fonts have per-page and process-wide budgets (top 6 fixed). Since 2026-12-24 an aggregate DOM budget (nodes, attribute and text bytes, per page and browser-wide, charged at creation, recounted by reachability; over it the script is terminated and parsers stop) and browser-wide ceilings for network buffers (all page budgets together, and every body netload reads whole) close the rest; the memory governor stops the heaviest background tab under process pressure (`engine/membudget_test.go` `TestHostilePagesBudgets`, `ui/memgovernor_test.go`). localStorage has a profile-wide cap with LRU eviction (2026-12-24, profile/storage.go). Re-audit fixes (2026-12-24): MSE SourceBuffers share a page budget and a process ceiling; script-built WebCodecs chunks and ImageDecoder buffers are charged to the page's memory budget; worker names and queued workers are bounded in bytes; Background Sync has one bounded dispatcher per registration; page-sized rasters are capped and SVG image rasters admitted through the image budgets. Budgets that collect garbage before refusing (DOM, JS ceiling, network, canvas, Web Audio, WebCodecs, MSE) share one process-wide limit of one forced collection per 5 s and refuse when it is spent (`internal/gctune/rate.go`, 2026-12-24); ImageData and canvas filter layers are charged to the canvas budget (2026-12-24). Open: WebCodecs encoder outputs, codec descriptions and stream-fed ImageDecoder data. External review 2026-12-23 (P2, fixed): started lazy images, removed images and never-inserted `new Image()` elements were kept alive by per-document maps for the document's lifetime; the engine's per-element image state now lives on the element (`engine/imgnode.go`, `TestLazyImagesRemovedAreCollected`). Open: style's change log (`style/changes.go`) holds up to 2^17 mutated elements, removed ones included (engine/TODO.md). External review 2026-12-23 (js, fixed): compile memory (syntax tree, analysis, lazy free-name lists), JSON.parse member stacks, `match(/g/)` results and URI transcoding output are charged to the JS heap limit; a pending interrupt no longer makes every allocation walk the heap (`js/limits_escape_test.go`). | engine/fetch.go, webapi/netbudget.go, profile/storage.go, engine/imgnode.go, media/mse/budget.go |
| RES-02 | ok | Limits are declared per resource, with their accounting domain: script network traffic, decoded images, web fonts, the DOM and MSE SourceBuffers (since 2026-12-24) are accounted per page and browser-wide, response bodies being read browser-wide; the JS heap per runtime and process; WebCodecs frames and canvas bitmaps per page. engine/SECURITY.md "Aggregate memory budgets and the memory governor" lists the figures and failure modes; the MSE figures are in "Media elements, Web Audio and MSE". | engine/imagebudget.go, dom/budget.go, webapi/netbudget.go, media/mse/budget.go |
| RES-03 | ok | Timer passes are bounded and `Interrupt` ends them (top 5 fixed: Stop and Close within 100 ms during a timer storm, `TestTimerStormStopClose`). Native style, css matching, layout, dom tree and canvas work stops within ~100 ms of Stop, the time limit or close (top 9 fixed, `webapi/hostinterrupt_test.go`). Pure JS loops are fine: 30 s limit plus Stop. Script-driven HTML parsing polls too since 2026-12-24 (innerHTML, outerHTML, insertAdjacentHTML, setHTMLUnsafe, createContextualFragment, DOMParser, parseHTMLUnsafe, XHR responseXML, document.write): it stops within 300 ms and an interrupted fragment parse inserts nothing (`webapi/dombudget_test.go` `TestParseEntryPointsInterruptible`, `html/interrupt_test.go`). Residual: XML fragment parsing (`innerHTML` in XML documents, XML DOMParser) is bounded by input size only. | engine/hang.go, webapi/timers.go, webapi/hostinterrupt.go, html/parser.go |
| RES-04 | partial | `safely()` recovers per task but reuses possibly half-mutated state. webapi fetch/XHR/beacon/FontFace and WebSocket goroutines now recover (netbudget.go `runTicket`, network_ws.go); the dynamic-script fallback goroutine does not. Console output is escaped for terminals (`TerminalSafe`), not redacted. | engine/page.go `safely` |
| OPS-01 | partial | Go 1.27.5; x/net 0.65 (public suffix list), x/image 0.49, x/text 0.45, purego 0.11.3. Chromium's HSTS preload list, refreshed per release (`go generate ./netload`, pinned revision in netload/hsts.go); OS roots. No advisory tracking. | go.mod, netload/hsts.go, netload/hsts_preload.txt |
| OPS-02 | partial | No updater (owner decision, 2026-12-24): releases are GitHub Release archives with a `SHA256SUMS` checksum file and no signature or release signing key. It catches downloads corrupted or altered by mirrors and caches, not a compromised GitHub account or release page, which could replace both (stated in docs/updates.md and docs/security-model.md). cmd/release-sign and internal/release are kept but unused. The Android APK is signed with apksigner (v2+v3) by android/build.sh with a keystore the owner supplies; the same key must sign every release for updates to install. Freshness and rollback protection are the user's own: they check by hand and choose what to install. Builds are reproducible and BUILDINFO.txt records the flags. No APK release keystore, CI or provenance (SLSA) yet. | docs/releasing.md, docs/updates.md, android/build.sh |
| OPS-03 | partial | No in-browser update channel at all (owner decision, 2026-12-24): nothing in the browser contacts a release server, there is no remote configuration, and the HSTS preload list is compiled in (changes with each release). The honest cost: emergency patches reach only users who notice them. Users must watch releases themselves (docs/updates.md suggests GitHub's "Watch → Custom → Releases" or the releases feed); release notes must flag security fixes; about:version links to the releases page and notes, offline, a build more than 180 days old. `TestBrowserHasNoUpdater` (cmd/browser: the browser links neither internal/release nor the old updater, and names no project host outside internal/brand) and `TestNoReleaseServerContact` (ui: no release host dialed or resolved at start-up or idle) keep it so. No platform code signing or installer yet. | engine/aboutversion.go, cmd/browser/norelease_test.go, ui/norelease_test.go, docs/updates.md |
| OPS-04 | partial | A vulnerability-reporting policy exists (.github/SECURITY.md, 2026-12-23: GitHub private vulnerability reporting, response targets, 90-day disclosure); private reporting is enabled on the repository (2026-12-26) and ombrine.org publishes a security.txt pointing to it; an email contact is still to be decided. about:version shows the version, commit and toolchain. No triage process yet, and no user notification channel besides the GitHub Releases page (watching it is up to users). Next: document triage in docs/releasing.md. | .github/SECURITY.md, engine/aboutversion.go |
| OPS-05 | partial | 2026-12-24: govulncheck v1.11.0 (DB 2026-12-16), built outside the module, in source mode on linux, windows and darwin: no vulnerabilities in go1.27.5, purego, x/image, x/net, x/text. The step is in docs/releasing.md (a called vulnerability blocks a release) and CONTRIBUTING.md. Open: continuous advisory tracking once CI exists (OPS-03). | docs/releasing.md |
| EMBED-01 | ok | No host bridges or embedding API. | |
| EMBED-02 | ok | Page-initiated requests never reach cloud metadata (headless included), nor do the redirects of the operator's URL (2026-12-23), public pages never reach private/loopback addresses, web pages never load `file:` (2026-12-22). Since 2026-12-24 the opt-in `-strict-egress` (headless, MCP) holds every request, the operator's own URLs and redirects included, to the public-page address rules, checked on the resolved address at connect time; it also refuses `file:` and turns WebRTC off (`netload/strictegress_test.go`, `cmd/browser/strictegress_test.go`). Residual: without the flag the operator's URL may target the intranet; through a proxy only IP literals and localhost names can be refused. | netload/localnet.go, cmd/browser/strictegress.go |
| EMBED-03 | partial | Headless and text modes never open the profile; `-o` is set by the operator only. Dialogs answer negatively; console text is escaped, and text/DOM output is escaped when stdout is a terminal (raw into pipes and files). | cmd/browser/main.go |
| TEST-01 | partial | Audit probes assert allowed and denied cases plus a control line. Clear-data versus in-flight work is untested. | engine/security_reaudit_test.go |
| TEST-02 | partial | The sandboxed helpers are tested from inside: escape probes run in the restricted helper with the real drivers loaded (GPU helper 17/17 on Linux; media helper 17/17 on Linux, 19/19 on macOS, 18/18 on Windows in every mode), and both sides of each helper protocol are fuzzed as a hostile peer (`FuzzReplies`, `FuzzServer`). Gaps: no CI runs them; DXVA on real GPUs and the Android `:media` service (not sandboxed) are not covered by probes; the web content process has no restricted context to test. | platform/mediahelper (TestEscapeProbes), platform/gpu/client, media/codec/video/hw/remote |
| TEST-03 | partial | About 450 fuzz targets plus the fuzzcheck watchdog and the oracle; about 300 corpus files tracked. No CI. A full `-race` sweep (every package, the engine and ui split by test name with per-process memory caps, the engine stress tests, 2 minutes of `-race` fuzzing on the concurrency targets) was clean after four fixes on 2026-12-24. It is run by hand or nightly on a spare machine (docs/testing.md "Race detector"). Next: CI running vet, tests, short fuzzing and `-race`. | internal/fuzzcheck, docs/testing.md |
| TEST-04 | partial | Fixes are recorded with commit and test names; no per-claim configuration or evidence artifacts. Fine at this scale. | engine/SECURITY.md |
| GO-01 | ok | `unsafe` in platform backends (bounded; since 2026-12-24 Go memory whose address native code receives is pinned with `runtime.Pinner` or passed through `//go:uintptrescapes` call wrappers, so stack moves and collections cannot leave native code with a stale address; engine/SECURITY.md "Native bindings"), js memory accounting, js string storage (`js/jsstring.go`: immutable shared bytes), the js property-cache index and SharedArrayBuffer atomics (`js/atomics.go` over bounds- and alignment-checked `internal/sharedmem`); none in parsers. No assembly, cgo or x/sys. The fast binary API uses safe slices with detach checks. | js/binary.go |
| GO-02 | ok | Shared stores are mutex-guarded (HSTS, cookies, caches, preflight cache, blob store, BroadcastChannel, FontDB). The full `-race` sweep of 2026-12-24 found two races that page content could trigger, both now fixed with regression tests. In js, the system time zone name was a lazily filled package string that runtimes on different goroutines read and wrote: a torn string, so memory corruption (now `sync.OnceValue`). In engine, `OpenAudio` on media goroutines wrote loop-owned console state (now posted to the loop). Per-site JavaScript callbacks are documented as goroutine-safe, because service workers call them. No races remain in the sweep. | js/intl.go, engine/media.go |
| GO-03 | ok | int64 product checks before allocation in imagecodec, ImageData, WOFF, WebSocket length (64 MiB) and ArrayBuffer. | imagecodec/internal/common |
| GO-04 | ok | Script network goroutines are bounded by the per-page scheduler and WebSocket caps (top 2 fixed). Service worker events waiting for a worker to start wait on their caller's goroutine (at most 1000 per worker), and Background Sync uses one dispatcher per registration, not a goroutine per call (2026-12-24). internal/gctune sets a soft `debug.SetMemoryLimit` at a fraction of physical memory, which only makes the GC work harder; the hard limits are the JS ones (per runtime and process) and the per-feature budgets, the DOM included (2026-12-24). Near the soft limit the ui's memory governor stops the heaviest background tab (never the active one or the UI) with a "This page used too much memory" page, and the JS process ceiling terminates background runtimes first (`ui/memgovernor.go`, `engine/membudget.go`). Deep recursion is safe (depth caps, RangeError). | webapi/network_fetch.go, internal/gctune |
| GO-05 | partial | Maintained Go; vet clean; many fuzz targets. govulncheck runs before each release (OPS-05); no staticcheck, no CI. The `-race` sweep is manual or nightly (clean 2026-12-24). | |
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
test. Bullet 9 (hostile IPC and OS restrictions) applies only to the
sandboxed helpers (TEST-02). Under
`-race`, the control line of TestReauditOpaqueIdentityLeaks times out. That
is a fixture timing issue, not a failure.

## 3. Deliberate trade-offs

- **Web content in one process, with no OS sandbox and no process-level
  site isolation.** This is the pure-Go, no-cgo design. Go memory safety,
  depth and allocation caps, fuzzing, per-window JS runtimes and
  per-document origin checks stand in for it (user-facing explanation:
  docs/security-model.md). The exceptions are native drivers and codecs:
  GPU WebGL (Linux, per-site opt-in) and hardware/OS video codecs (Linux,
  macOS, Windows) run only in sandboxed helper processes (PROC-01); on
  Android, MediaCodec runs in a separate app process that is not
  sandboxed (PROC-02).
  Consequences:
  - a memory-safety bug or runtime fatal error exposes or kills everything;
  - ORB and opaque wrappers are not post-compromise guarantees
    (PROC-*, FETCH-04);
  - availability rests on cooperative limits, which is why RES gaps rank
    high.
- **No JIT, WebTransport or extensions.**
  These are out of feature scope (user decision), so there is no executable
  memory and no extension surface. The GPU and driver surface is the OS
  video codecs (engine/SECURITY.md "Hardware and OS video codecs",
  BASE-05) and, for sites the user allows, GPU WebGL, both in sandboxed
  helpers. WebAssembly is in scope since
  2026-12-23 as an interpreter only (no executable memory either; package
  wasm, engine/SECURITY.md "WebAssembly"). WebGL 1/2 is in scope since
  2026-12-23 with a pure-Go software renderer by default: shaders are
  validated and interpreted (no JIT, no GPU, no driver), with per-draw
  time budgets, context loss on abuse and per-page memory budgets (package
  webgl, engine/SECURITY.md "WebGL"). Since 2026-12-24 a site the user
  allows can use the GPU on Linux, through the sandboxed GPU helper only,
  with shaders regenerated from the validated IR (MEDIA-03, PROC-01).
- **WebRTC and media capture are on by default** (owner decision,
  2026-12-24, after the M2 gates), behind a switch the user can turn off.
  Without camera or microphone permission, host candidates carry mDNS
  names and only default-route interfaces are used, as in Chromium.
  RTCPeerConnection is exposed only in
  secure contexts unless the user allows insecure ones; Chromium exposes it
  everywhere (deliberate deviation: an insecure page or an on-path
  injector could otherwise learn the public address through STUN). With a
  proxy configured, calls use relays through the proxy only (stricter than
  Chromium's default): since 2026-12-24 TURN over TCP and TLS really goes
  through the proxy and fails closed, and relayed connections no longer
  stall after setup (BG-02). engine/SECURITY.md
  "WebRTC, capture and permissions".
- **No SharedWorker or prerendering.** Fewer lifecycle and authority
  transitions to secure. Service workers exist since 2026-12-24 (offline
  pages, fetch interception; engine/SECURITY.md "Profile pages and
  profile state"). The
  back/forward cache exists since 2026-12-23 with frozen documents and
  deferred tasks (NAV-03).
- **`window.open` returns only a cross-origin WindowProxy (even for
  same-origin popups), and `document.domain` cannot be set.** The opener
  and popup are separate pages that exchange postMessage tasks and
  goroutine-safe snapshots, never script access; COOP is enforced by
  severing the relationship (engine/SECURITY.md "window.open, opener and
  COOP"). COEP and CORP are enforced since 2026-12-24; cross-origin
  isolation is a capability gate, not a process boundary (engine/SECURITY.md
  "Cross-origin isolation").
- **No protocol handlers, and `os/exec` is banned.** Downloads, the file
  chooser, drag and drop, printing, the password vault, HTTP
  authentication and passkeys now exist (2026-12-23; FILE-02, STATE-04 and
  the engine/SECURITY.md sections of the same names).
- **Revocation from stapled OCSP only, no CT checks.** Revoked stapled
  responses and Must-Staple are enforced (NET-01); the browser never
  fetches OCSP or CRLs (a privacy leak to the CA, a delay before every
  first load, and a check an attacker can block). Servers that staple
  nothing get no revocation check until a pushed list exists ("Open gaps"
  item 10). Certificate errors are never overridable.
- **The HSTS preload list is compiled in** (Chromium's list plus our
  additions, OPS-01) and changes only with a release: there is no
  run-time refresh (no updater since 2026-12-24).
- **IDN is always shown as punycode.** Safe, but less readable.
- **Third-party cookies are partitioned by top-level site by default**
  (Firefox's Total Cookie Protection) and blocked in the Strict posture
  that new GUI profiles start with; the "Allow" setting sends SameSite=None
  cookies as Chrome does (engine/SECURITY.md "Privacy defaults").
- **No updater, by design** (OPS-02, OPS-03; owner decision 2026-12-24).
  Users update by hand from GitHub Releases and check the unsigned
  `SHA256SUMS` themselves (docs/updates.md; it doesn't cover a compromised
  GitHub account). Nothing tells them about a security release: they must
  watch the releases (GitHub's "Watch → Custom → Releases"). No CI or
  APK release keystore yet; revisit before any distribution.
- **Workers have no time limit.** `terminate()` and page close interrupt
  them instead.

Probes from this review are untracked and kept outside the repository.
Top-10 requests are in the owners' TODO.md files.
