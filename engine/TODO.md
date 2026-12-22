# engine — known issues in other packages (with repro) and gaps

## Bugs in other packages (worked around)

- layout/overflow.go:192 `Tree.ScrollInfo` returns scrollH == clientH for a
  `position:fixed` scroll container (`overflow:auto`) whose content is taller;
  the same element with `position:absolute` reports the right size. Repro:
  `<div style="position:fixed;top:0;overflow:auto;height:100px"><div style="height:1000px"></div></div>`
  → ScrollInfo = (w, 100, w, 100). Effect: wheel/scrollbar scrolling of
  fixed scroll containers does nothing.
- layout paints `<iframe>` as a white box and does not call
  `resource.FrameProvider` yet (layout/TODO.md "Requests from
  integration" 1). The engine paints frame documents as an overlay after
  `Tree.Paint`, so they are drawn above content that should cover them.

## Engine gaps

- Frames: no `<frameset>` layout, `sandbox` handles scripts, origin
  (`allow-same-origin`) and nothing else (forms, popups, top navigation
  are not restricted). Frame navigations add no session history entries.
  `loading=lazy` is ignored. Cross-window `new otherWindow.Ctor()` does not
  work (see webapi/TODO.md).
- Animated images are fully decoded up front within a pixel budget
  (40M px per image, 100M px per document); larger animations show their
  first frame only. CSS background animations repaint the whole viewport
  (and drop the tile cache).
- Tile cache (tiles.go) falls back to painting whole frames when the
  display list cannot be split into scrolling and viewport layers: a
  `position:fixed`/viewport-sticky element painted below later scrolling
  content (e.g. a fixed header with `z-index:auto` followed by positioned
  content), `background-attachment: fixed`, blur/drop-shadow filters in
  the scrolling layer, or a scroll offset that is not a whole number of
  device pixels (JS `scrollTo(0, 10.3)`, fractional DPR steps). Horizontal
  scrolling drops the cache. Bands span the viewport width only. The
  frame is recomposited from bands on every frame (a memcpy) and compared
  with the previous frame to compute the dirty rectangle (~0.5 ms at
  1280x800).
- Selection: no keyboard selection in page content (Shift+arrows), no
  drag-and-drop of selected text, and triple-click selects the nearest
  block-level ancestor by tag name, not by computed display.
- No bfcache, no downloads.
- contenteditable editing is not implemented.
- Text fields do not scroll horizontally when the value is wider than the
  field (layout paints the value from the left edge, clipped).
- `<select multiple>` list boxes cannot be changed with the mouse.
- beforeunload cannot cancel a navigation (no prompt).
- Platform integration (platform.go, ime.go, fullscreen.go, primary.go,
  favicon.go): contenteditable gets composition events but no inline
  preedit (no editing support) and its "caret" reported to the IME is the
  element's top-left corner; the textarea preedit is drawn on one line at
  the caret without rewrapping, over the following text. The Fullscreen
  API is installed by the engine over webapi's stubs (webapi/TODO.md
  "Requests from engine: Fullscreen"); frames cannot go fullscreen, there
  is no `:fullscreen` pseudo-class (dom/TODO.md) nor `::backdrop` (a
  transparent fullscreen element gets a black background instead), and
  `onfullscreenchange` handler properties depend on webapi. Middle-click
  paste ignores `preventDefault()` on the middle mousedown. Favicons are
  re-chosen after load on DOM changes only; animated icons show their
  first frame.

## Forced dark mode (requests to other packages)

- svg/style.go computes the styles of SVG descendants with
  `Resolver.Engine.Compute` directly, so neither `Resolver.Override`
  (CSS animations) nor the forced dark remap (`Resolver.ForcedDark`)
  reaches inline SVG content; only colours inherited from the HTML parent
  are remapped. Fix: call `st.r.PostCompute(n, cs)` after
  `Engine.Compute` in `styler.compute` (style/dark.go).

## Requests from netload (profile, HSTS, mixed content, br/zstd)

Done: `Config.Profile` (loader via `Profile.NewLoader`/`ConfigureLoader`),
profile localStorage per serialized effective origin (opaque → no storage;
`file:` → per-page memory), history recording in `commit` (not
traversal/reload/view-source/internal pages) + `SetTitle` from the title
updates, `TopLevel` on every subresource/frame request, console warnings
for `ErrMixedContent`, secfetch uses the upgraded URL, internal pages
`about:history`/`about:bookmarks`/`about:settings` (internalpages.go,
SECURITY.md "Profile pages"), cmd/ui flags and shortcuts.

Left:
- WebSocket: the engine implements the host extension `WebSocketURL`
  (profilewire.go), webapi has to call it (webapi/TODO.md "Requests from
  engine (WebSocket ...)").
- Cross-window `storage` events are not fired (needs a page registry).
- "Clear browsing data" cannot clear localStorage: profile has no API for
  it (request: `Profile.ClearLocalStorage()`; netload owns profile).

## Requests from svg (done, engine/smil.go)

SMIL animation and foreignObject (contract: svg/README.md) are wired:

- Per-document `svg.Timeline` (`docState.smil`), attached to the
  document's resolver with `svg.AttachTimeline` on first use and detached
  in `destroy`. Created only once an SVG animation element is inserted
  (`nodeInserted` → `smilNoteInserted`), started at DOMContentLoaded,
  updated in every rendering step after CSS animations (`updateSMIL`).
  Changes repaint the boxes of the outermost `<svg>` elements containing
  animations (8 px margin; whole viewport if none has a box), or relayout
  when `AffectsLayout()`. `wantsFrame` / `nextWake` follow `NextUpdate`
  (display rate while active, timed wake for scheduled begins, idle
  otherwise); hidden pages do not animate.
- `TakeEvents` → trusted non-bubbling, non-cancelable `TimeEvent`s
  (`EventData.Detail`) queued as dom-manipulation tasks.
- `docState.dispatch` calls `Trigger(target, type, now)` after every
  trusted engine event (and `TriggerAccessKey` for keydown). Events
  dispatched by scripts (`el.dispatchEvent`) do not trigger SMIL begins:
  webapi has no dispatch hook (would need e.g. a `Window.OnDispatch`).
- SVG images: the resource provider implements `svg.DocumentClock`
  (time since the image document was first painted by the document);
  while an animated image document keeps being painted the engine repaints
  the viewport each frame (relayout when it is used as a CSS image, since
  layout caches CSS SVG rasters per tree). Canvas `drawImage` of an
  animated SVG `<img>` uses `svg.RenderDocumentAt` (cached per ~4 ms).
- `webHost.SVGTimeline()` implements `webapi.SVGTimelineHost`.
  webapi side done: interface `webapi.SVGTimelineHost` in webapi/host.go
  (`SVGTimeline() (tl *svg.Timeline, now float64)`, tl nil = no
  timeline; `now` = the Update clock in seconds read at call time; called
  on the event-loop goroutine for nodes of `Host.Document()`; webapi calls
  `Host.RequestRender()` after beginElement*/endElement*/pause/unpause/
  setCurrentTime so the next frame runs Update; TimeEvents dispatched with
  `Interface = "TimeEvent"`, `Detail = &webapi.EventData{Detail: ev.Detail}`);
  see webapi/README.md "SVG animation".
- foreignObject: `layout.InstallSVGHooks()` is called from
  `engine/svgwire.go` init.

Left: repaint regions for SVG images are the whole viewport; animated
SVG images in background tabs keep their start time (time jumps when the
tab becomes visible); the image clock restarts if more than 256 distinct
SVG image documents are painted.

## Requests from webapi (oracle findings: focus order)

Script `focus()` (webapi `Window.Focus`) now follows Chromium: the old
element loses focus *before* `blur`/`focusout` fire (so
`document.activeElement` is the body in those handlers), and a blur or
focusout handler that moves focus elsewhere cancels the pending focus
change (focusout then gets `relatedTarget` null). `docState.focus`
(engine/input.go) still fires blur/focusout while the old element is
focused, so for user input (click, Tab) `activeElement` is the old
element in blur handlers and a handler calling `other.focus()` is
overridden afterwards. Same fix wanted there (`dom/focus-events-order`
covers the script path only; trusted input cannot be driven by the
oracle).

## Requests from webapi (stale layout after a stylesheet load)

`TestWebDynamicInsertion` intermittently sees `css:784px` instead of
`css:123px`: in the `<link>` load handler `Host.Layout()` returns a tree
whose box has the new `width:123px` style but old geometry (root cause
in the flake entry below: the layout cache is dropped only after `load`
fires). webapi reads used widths from `Host.Layout()`, so the engine must
invalidate the cached tree before dispatching the sheet's `load`.
Fixed: see the status of "Race/flake findings (lab)" below.

## Race/flake findings (lab)

Status: all engine items below are fixed.
* srcset/crossorigin double fetch: layout asks `provider.ElementImage`
  (imgcurrent.go, implements `layout.ElementImageProvider`) for an
  `<img>`'s current request and never calls `SVGImage` with its own guess
  for an `<img>` any more (so `SVGImage` only starts loads for CSS/SVG
  image URLs).
* stale layout after a sheet load: `applySheet` calls `sheetsChanged()`
  before firing load/error, and `sheetGen` (bumped by `sheetsChanged`) is
  part of `layoutTree`'s cache key.
* timer starvation: `Page.iterate` gives timers (and animated image
  frames) a turn every `fairTimerTasks` (32) tasks or `fairTimerInterval`
  (4 ms) while the queue is busy (`timerPass`).
* tests: TestWebCSSTransitionsAndAnimations waits for `mid:` and only
  checks the strict range when the timer was not late; testPage waits
  scale with `raceSlowdown` (racebuild_{on,off}_test.go).
* ui closeTab: fixed in ui (Run waits for closed pages, bounded).
* new race found by the follow-up campaign (ui TestBrowserHeadlessWindow,
  1 in 30 race runs): `NewPage` called `Profile.ConfigureLoader` on the
  loader the ui shares between tabs at every new tab, rewriting
  Jar/Cache/HSTS while other tabs' fetch goroutines read them. NewPage now
  configures a given loader only if it is not already set up for the
  profile (page.go NewPage).

Found on lab machines with `CGO_ENABLED=1 go test -race ./...`, repeated
runs (`-count=30 -cpu 1,2,8`, 10-14 parallel test binaries, GOMAXPROCS=2
next to a `go build -a` loop) and the new stress tests in
`engine/stress_test.go` (`BROWSER_STRESS=1 [CGO_ENABLED=1 go test -race]
-run 'TestStress' -v ./engine`; BROWSER_STRESS=3 for more load). No data
race inside engine itself was reported; no deadlock (every Close returned,
also with concurrent Close/Navigate/Stop/SendInput/Do/Screenshot, busy
scripts and pages closed mid-load) and no panic outside the contained test
panic. Reproducers below are skipped unless `BROWSER_RACE_REPRO=1`.

* **TestImageLoadEvents flake ("1x candidate fetched at DPR 2"; ~1 in 50
  runs of the whole package under load).** Root cause (stack captured with
  a debug print in startImageMode):
  `layout.(*builder).loadImage` (layout/replaced.go:227) →
  `provider.SVGImage` (engine/images.go:~518) → `startImage("/img.png?1x")`.
  If a layout runs while the DPR-selected candidate (?2x) is still loading,
  `provider.Image(n, url)` returns !ok, and layout falls back to
  `SVGImage(url)` where `url` is layout's own guess: `firstSrcset(srcset)`
  (replaced.go:140), i.e. the 1x candidate. `provider.SVGImage` starts a
  fetch for any unknown URL, so the wrong candidate is downloaded (wasted
  request per srcset image laid out before its load completes; on slow
  networks every one). Same path for `<img crossorigin>`: the CORS entry
  is keyed `imageKey(raw, mode)`, the fallback asks for the plain URL and
  starts a second, no-cors request for the same image.
  Suggested fix: for `<img>` nodes, don't let SVGImage start loads: either
  `provider.SVGImage` only looks up URLs (start fetches only from
  updateImage / CSS image paths), or layout skips the SVGImage fallback for
  HTML img (provider.Image already returns SVG-backed entries via
  `ds.imgNodes`), or layout passes the node so the engine can map it to
  the selected source. Deterministic reproducers:
  `engine/srcset_race_test.go` (TestRaceSrcsetWrongCandidateFetched,
  TestRaceCrossOriginImageDuplicateNoCORSFetch: slow image response).
* **TestWebDynamicInsertion flake (`css:784px`; 1-2 in 18 runs with
  GOMAXPROCS=2 under build load)** = the "stale layout after a stylesheet
  load" entry above. Root cause: `applySheet` (styles.go) calls
  `res.SetLinkedSheet` then fires `load` immediately; the layout cache is
  dropped only afterwards in `ds.sheetsChanged()` (`ds.tree = nil`), and
  `layoutTree`'s cache key (doc.Version, resGen, viewport; render.go:29)
  does not change with SetLinkedSheet. If any layout ran after the last DOM
  mutation while the sheet was in flight (a render step), the onload
  handler gets the stale tree. Fix: call `ds.sheetsChanged()` (or
  `ds.tree = nil; ds.resGen++`) before `fireSimple(..., "load"/"error")`,
  also for @import completion (it only invalidates the resolver).
  Deterministic reproducer: `engine/sheetload_race_test.go` (sheet delayed
  300 ms).
* **Timers starve while the task queue is never empty.** `Page.iterate`
  (page.go) runs `runTimers` only when `pop()` finds no task, so a
  self-reposting task source (postMessage ping-pong, as React's
  MessageChannel scheduler does; streams of network/animation-event
  tasks under load) delays every setTimeout/setInterval until the queue
  drains: with a 200000-message postMessage loop a 10 ms timer fires only
  after the last message; an unbounded loop starves timers forever.
  Reproducer: `TestStressTimerStarvation` in engine/stress_test.go
  (`BROWSER_STRESS=1 go test -run TestStressTimerStarvation ./engine`;
  fails today). Fix: treat due timers as a task source in the round-robin
  (e.g. run due timers before popping when the earliest deadline has
  passed, or at least every N tasks / every X ms).
* **TestWebCSSTransitionsAndAnimations flake** (34/48 runs under -race with
  parallel binaries; also seen once in a plain full-suite race run). Two
  modes: `no mid-transition sample` (the test only waits for transitionend
  and animationend; the 150 ms setTimeout that logs `mid:` can run later,
  see the timer starvation above, so it isn't logged yet) and `width
  mid-transition = 300` (the timer ran after the 300 ms transition
  ended). Fix the test: `waitFor` the `mid:` log too, and either drive the
  timeline with a virtual clock or accept late samples when the timer was
  late (log `performance.now()` deltas); and fix the starvation.
* **TestTileCachePixelEquality "Do failed" under -race** (47 failures in
  8 parallel race binaries): `tp.do`'s 10 s context is too short for the
  9 scroll positions x (tiled paint + full reference paint + pixel diff)
  done inside one Do under the race detector. Scale testPage timeouts in
  race builds (a `//go:build race` const) or split the Do per step.
* GUI shell note (ui is not engine, recorded here for the ui owner too):
  `ui.closeTab` closes pages with `go t.page.Close()`; when the last tab is
  closed `Run` returns while that goroutine (and the page loop) may still
  run, so callers that exit/leak-check right after Run see live page
  goroutines for a moment. Close synchronously on quit (or wait for them in
  Run).

- SVG-as-image restriction (re-audit N1) relies on two hooks the engine
  sets: `layout.RenderSVGDocument` and `svg.ImageProvider` (added to
  svg/image.go `renderSVGImage`). Any new render path for SVG image
  documents in layout/svg must route through them (`restrictSVGImage`).

## Page-load performance (render scheduling, animations, idle, hangs)

Done: rendering steps while parsing follow render.go "Rendering-step
scheduling" (first paint after parsing or 300 ms, then at least 100 ms
and 4x the last step's cost apart; light steps keep rAF and CSS
animations at 60 Hz); the style resolver gets the mutation records
(`Resolver.NoteMutation`, style/invalidate.go) and drops only the
affected styles; the CSS animation timeline visits only animated elements
and invalidates only their subtrees (anim/README.md); requestIdleCallback
idle periods (idle.go); autofocus (autofocus.go); 30 s script limit with
`Page.Busy`/`Page.StopScript` and a ui notice (hang.go, ui/hang.go).

Left (requests to other packages):
- layout: no incremental layout. Every rendering step after any change
  (DOM mutation, animation frame) lays out the whole document; on a
  5000-element page with a running `transform` animation a frame costs
  ~100 ms (layout.Layout and GC). Requests: reuse the box tree and
  geometry of clean subtrees, and a paint-only update path for changes of
  properties that do not affect layout (transform, opacity, colors,
  visibility), e.g. `Tree.Restyle(nodes)`.
- style: a new `<style>`/`<link rel=stylesheet>` (Wikipedia TemplateStyles
  in the body) still drops every cached style; `:has()` in any sheet, and
  element state changes without mutation records (`:hover`, `:focus`,
  form values, CSSOM edits: dom bumps Version without a record) fall back
  to the full flush. A record (or a hook) for dom state changes would let
  the resolver scope those too.
- js/webapi: `Page.StopScript` interrupts the runtime of the document
  whose task runs; if that task ends at the same instant, the interrupt
  can hit the next script of that window (js has no exported per-entry
  interrupt; `Runtime.interruptEntry` is internal).


---
## Security review requests (2026-12-22, from SECURITY_STATUS.md top 10)
- [Top 1] file: documents need an opaque origin per document, or at least cross-origin treatment for fetch/XHR, so a local HTML file cannot read other files (see netload/TODO.md).
- [Top 3] DONE (navui.go): page-initiated navigations never cancel a pending browser-initiated one; OnURL reports the pending browser-initiated URL or the committed URL and is re-sent on every commit, cancel and Navigate call.
- [Top 4] DONE (mimecheck.go): strict stylesheet MIME (quirks same-origin exception) and classic-script nosniff/image/audio/video/csv blocking.
  - For webapi: `Window.fetchScript` (webapi/security.go, used by webapi/domhooks.go when the engine hook is not installed) needs the same classic-script check as engine `scriptMIMEBlocked`; worker scripts and `importScripts` on non-HTTP schemes (data:, file:) have no image/csv block.
- For js: a way to pause the per-entry time limit while the loop is blocked in a JavaScript dialog (e.g. `rt.PauseTimeLimit() (resume func())`). navui.go `afterDialog` approximates it by clearing a time-limit interrupt that fired during the dialog, which leaves the rest of that entry without a time limit (Stop and the unresponsive-page notice still work).
- [Top 6] DONE (imagebudget.go): per-page/process decoded-image budgets with LRU discard + re-decode, 256 MiB per-image cap, per-page/process web-font budgets. Open: SVG image documents, SMIL rasters, canvas patterns/ImageBitmaps and glyph caches are not counted; re-decode runs on the event loop.
  - For gfx/text: an API to read a WOFF2 file's declared total sfnt size so the font budget can refuse it before decompressing (today up to 64 MiB is decompressed first).
- [Top 8] DONE: requestFullscreen consumes per-document activation; after a user exit the activation of the whole tree is cleared and re-entry is rate-limited (1 s, doubling per exit within a minute); a JavaScript dialog leaves fullscreen first.
- Next tier DONE: page-opened tabs keep their initiator (`Config.OnNewTab`, `Page.NavigateFrom`); traversal to or reload of a POST entry shows a "Confirm Form Resubmission" interstitial; dialogs (`Config.OnJSDialog`) with cross-origin-frame / allow-modals / suppression rules; `TerminalSafe` for terminal output. Still open: allow-forms is not enforced; an opaque opener is passed as its URL (SameSite judged by the URL, not as a null site).

---
## Input latency on heavy pages (amazon.fr cookie banner, 2026-12-22)
- Pointer moves are coalesced in `SendInput` (fixes clicks that queued
  behind a burst of moves). Still slow on that page: each rendering step
  after a hover change costs ~330 ms on a lab Xeon, most of it in
  gfx `Canvas.ClipRect` -> `ClipPath` rasterizing a path per clip
  (`layout.painter.applyClipChain`, ~70% of paint time). An axis-aligned
  rect clip fast path in gfx (needs gfx owner) would make hover repaints
  cheap. Wheel events are not coalesced yet.
