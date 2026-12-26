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

- membudget.go `showOutOfMemory`: the `Recount(true)` retries at +1 s and
  +5 s ask for a collection through the process-wide limiter
  (internal/gctune.ForceGC, one forced collection per 5 s). The collection
  that ended just before (the budget's own) usually makes both skip, so
  the stopped page's weight drops at the next automatic collection
  instead. Schedule the last retry after `gctune.ForceGCDelay()`.
- Referrer policy (done 2026-12-24, referrer.go; SECURITY.md "Referrer
  policy"). Open, all minor:
  - Requests a style sheet makes (@import, url() images, fonts) use the
    document as referrer and the document's policy; Chromium uses the
    sheet's URL and its response's Referrer-Policy (WPT
    referrer-policy/css-integration).
  - Reload and history traversal send no Referer and reset
    document.referrer; Chromium keeps the entry's original referrer
    (needs histEntry to keep referrer + policy).
  - window.open(url, "", "noreferrer") still sends a referrer: webapi
    OpenWindow only passes noopener (needs a noreferrer flag in
    webapi.WindowOpener).
  - Location assignment on another same-origin window (frames[i].location
    = url) runs with the target window as the source, so an about:blank
    target sends no Referer; Chromium uses the incumbent (calling)
    document. Needs webapi to pass the calling window (CrossNavigator).
  - A static module import's referrer is the document URL, not the
    importing module's (the policy is right: the script element's).
  - Script fetches made by webapi (scriptFetchCtx: module graphs,
    importScripts) from an about:srcdoc document use the document URL as
    referrer source (no Referer) instead of the container's.
  - document.referrer after a redirect whose Referrer-Policy widened the
    policy is the Referer actually sent (spec); Chromium recomputes it with
    the original policy (oracle websec/referrer-redirect-docref, XFAIL).

- CSP (done 2026-12-23, csp.go; SECURITY.md "Content Security Policy").
  Redirects are checked before they are followed (netload/secfetch
  CheckRedirect), popups inherit the opener's list, top-level
  navigations to the page's own host are upgraded by
  upgrade-insecure-requests. Open: report-uri / report-to delivery is
  not implemented (known gap; must stay unsent until a bounded
  Reporting design exists). modgraph.go's
  PrefetchModuleGraph passes no element, so a module only the root's
  nonce allows is fetched at link time instead of prefetched (webapi
  could take the nonce as a parameter).

- Capture permission / no device (handover winfix -> capfix, 2026-12-23):
  capfix owns permissions.query for camera/microphone and the no-device
  behaviour from now on; winfix no longer edits engine/permissions.go,
  engine/capture.go or webapi/clipboard.go for it. Already in the tree from
  winfix (keep or rework freely): webapi/clipboard.go permissionState asks
  CaptureHost.PermissionState for camera/microphone/display-capture (it used
  to answer a fixed "denied"); engine.CaptureNotice (permissions.go),
  Config.OnCaptureNotice (page.go) and pageCapture.notice/lastNotice
  (capture.go, afterDevices: one notice per 10 s per page, NotFoundError
  unchanged); tests TestCaptureNoDevice (engine) and
  TestCapturePermissionQuery (webapi/mediastream_test.go). ui/permission.go
  (winfix) turns OnCaptureNotice into the toast "No camera found. Connect a
  camera and try again." If capfix renames or replaces the hook, please keep
  an equivalent callback and update ui/permission.go permConfigure.

- Frames (dogfix-challenges, 2026-12-23): a frame's window.name set by
  script does not survive a navigation of the frame (the new window starts
  from the name attribute again; HTML keeps the navigable's target name).

- XML documents (xmldoc.go, added by the XML/encoding work): XHTML and other
  XML MIME types are parsed by package xml in one task (no incremental
  parsing; parser-blocking external scripts wait synchronously as for HTML).
  A top-level XML document whose root is not XHTML/SVG/MathML and has no
  xml-stylesheet PI shows its source. Well-formedness errors are shown in a
  `<parsererror>` box above the partial document (Chromium style).
  `<?xml-stylesheet?>` is not applied (see xml/TODO.md); image/svg+xml still
  loads as an image page.
- document.characterSet: HTML documents get the sniffed encoding
  (netload.DecodeHTMLParent: BOM, HTTP charset, tokenizer-based meta scan,
  XML declaration, same-origin parent's encoding, UTF-8 detection,
  windows-1252). about:blank and srcdoc documents stay UTF-8.

- Frames: no `<frameset>` layout, `sandbox` handles scripts, origin
  (`allow-same-origin`) and nothing else (forms, popups, top navigation
  are not restricted). Frame navigations add no session history entries.
  `loading=lazy` is ignored. Cross-window `new otherWindow.Ctor()` does not
  work (see webapi/TODO.md).
- SVG image fragments (images.go, svg.ApplyFragment): `sprite.svg#a` and
  `sprite.svg#b` are separate image entries, each fetching and parsing the
  sprite (the fragment is applied to the entry's own document). Chromium
  fetches the resource once and applies the fragment per draw. Share the
  fetch (and clone the parsed document) per URL without fragment.
  svgView(transform(...)) is accepted but ignored.
- Animated images are decoded whole once when they arrive, within a pixel
  budget (40M px per image, 100M px per document; larger animations show
  their first frame only), which costs the CPU of one full decode and,
  briefly, one canvas. Only animations under 1 MB of frames (8 MB per
  document) keep them; the others decode each frame again as they play
  (animdec.go), about 0.1-0.2 ms a frame for a 250x250 GIF. A frame that
  is not decoded in time shows late (the previous one stays); the frame
  count and delays come from the first pass, so the timeline does not
  drift. An animation away from the viewport stops decoding (its
  timeline goes on); when script reads it again (canvas drawImage of an
  <img> that is far away or not in the document) the first read gets the
  frame it stopped on, the next ones follow the timeline. CSS background
  animations repaint the whole viewport (and drop the tile cache).
- Quiet-time trim of far bitmaps (imagetrim.go): after a jump further
  than 1.5 viewports into trimmed territory (End, a fragment link,
  scrollTo), bitmaps that are not short to decode appear a frame or two
  late, as on a page that reached its image budget. Bands prepainted
  further ahead than 1.5 viewports are painted with the placeholder and
  again when the bitmap is back (one extra band paint per image). Not
  trimmed: images used by CSS/SVG, images in subframes, images far to
  the side only. Neither the far trim nor the hidden-page trim runs
  during a print session, and a print layout decodes the discarded
  bitmaps it shows (noteMipSource).
- Print job painted after a discard: (1) PrintPreview lays the document
  out and keeps the job (printPreviewJob); its boxes hold the images'
  stable *image.RGBA. (2) While the session is open the page reaches
  its image budget (a canvas drawImage, an image arriving, another
  frame painting) and makeImageRoom discards a bitmap the job shows:
  only screen paints pin bitmaps (lastUse), the job does not. (3)
  PrintToPDF with PreviewJob, or a later preview page, paints
  job.t.PaintPage outside prepareImages: that image is the transparent
  placeholder (a JPEG still reaches the PDF through jpegSource; other
  formats and the preview rasters are blank). Wanted: drawPage decodes
  the discarded bitmaps of the page it paints first (redecode with now
  set, as canvas does), or the session pins the bitmaps of its job.
- Decoded size of large images: every still is decoded at full size and
  kept, with the reduction (gfx.downsample) and the resampled copy
  (gfx.newScaled) painting made of it. A photo shown at half size or
  less could keep only its reduction: that needs paint-cache keys that
  survive discarding the full bitmap (MipKey/ScaledKey name the pixel
  buffer) and a full decode whenever canvas, WebGL, zoom, print or a
  larger box asks for more. A JPEG decoded at 1/2, 1/4, 1/8 in the IDCT
  would also save the decode time and the transient full bitmap, but its
  pixels differ from decode + box filter, so it has to be checked
  against the reference renderings first.
- Tile cache (tiles.go) falls back to painting whole frames when the
  display list cannot be split into scrolling and viewport layers: a
  `position:fixed`/viewport-sticky element painted below later scrolling
  content that overlaps it at the current scroll offset (perf-incremental-2:
  when nothing painted after it overlaps it, it is moved to the viewport
  layer, `layout.Tree.ScrollLayerSplitIn`; amazon's nav flyout), or in an
  effect group (opacity, filter, blend) that also holds scrolling content,
  `background-attachment: fixed`, blur/drop-shadow filters in
  the scrolling layer, or a scroll offset that is not a whole number of
  device pixels (JS `scrollTo(0, 10.3)`, fractional DPR steps). Horizontal
  scrolling drops the cache. Bands span the viewport width only. The
  frame is recomposited from bands on every frame (a memcpy) and compared
  with the previous frame to compute the dirty rectangle (~0.5 ms at
  1280x800).
- Selection: no keyboard selection in page content outside editing hosts
  (Shift+arrows), and triple-click selects the nearest block-level
  ancestor by tag name, not by computed display.
- No downloads. Back/forward cache: see "Back/forward cache" below.
- Storage (storagekey.go): partitioned by (top-level site, origin).
  about:settings can only clear all site data (`sitedata`); a per-site
  list/clear UI over `profile.SiteDataUsage`/`ClearSiteData` is missing.
  `storage` events between pages sharing a localStorage area are not
  fired. Per-page memory buckets (no profile, opaque top level) are not
  closed on page shutdown (dropped with the page).
- contenteditable (editable.go): plain editing, with undo/redo
  (editundo.go: Ctrl+Z/Ctrl+Y/Ctrl+Shift+Z and execCommand('undo'/'redo'),
  one history per document, owned by the control or host edited last;
  Chromium keeps one undo stack per page, across elements). Missing:
  formatting commands and
  execCommand on editing hosts other than insertText/insertHTML/delete/
  forwardDelete/undo/redo (clipevents.go), document.designMode, Enter in an empty
  list item does not end the list, plaintext-only inserts <br> rather than
  "\n", no goal-x for Up/Down, caret movement is logical (no bidi visual
  order), no vertical writing modes, the caret is not drawn for an empty
  inline editing host without a box, and dropping a selection drag inside
  the same editing host copies instead of moving.
- Drag and drop (dnd.go): within one document only (no drags across
  frames; OS drag and drop into/out of the window needs platform support,
  see platform/TODO.md). Links and images are not draggable by default
  (only draggable="true" and text selections); no drag image/feedback
  painting (setDragImage is a no-op), drag/dragover fire on pointer moves
  only (not every 350 ms while the pointer rests), dragging selected text
  out of a text control is not supported.
- Pointer capture (pointercapture.go): mouse only; implicit capture of
  touch pointers is wired but the platform layer has no touch input;
  capture is not released when the document is unloaded mid-drag.
- Text fields do not scroll horizontally when the value is wider than the
  field (layout paints the value from the left edge, clipped).
- List boxes (`<select multiple>`, size > 1; listbox.go, drawn by
  layout/listbox.go): rows are the select font's normal line height, not
  laid-out option boxes, so `option.getBoundingClientRect()` is empty,
  option styles other than color/background-color are ignored, the
  event's offsetX/Y stay relative to the select, and drag autoscroll
  only advances on pointer moves (no timer). No focus ring on the
  active option.
- Select dropdowns (selectkeys.go, fs-webapp): the wheel scrolls the
  open popup (elsewhere it closes it); Home/End/PageUp/PageDown and
  type-ahead work in the popup, on closed dropdowns (oracle
  interact/select-dropdown-keys) and in list boxes. Leftovers: the popup
  scroll thumb cannot be dragged; Alt+ArrowDown / F4 do not open the
  popup; type-ahead ignores the 1 s pause after a non-matching prefix
  edge cases Chromium special-cases (e.g. a space inside a prefix).
- beforeunload prompt (beforeunload.go): fires and may prompt for
  navigations, reloads, cross-document traversals and tab/window close
  (Page.ConfirmClose); not for iframe navigations of their own document,
  nor when the UI closes several tabs at once (ui/TODO.md). Closing a
  tab whose documents never had user activation skips beforeunload
  entirely (Page.MayPromptOnClose, so the UI closes synchronously);
  Chromium still runs the handlers then (it skips only pages without
  handlers), so a handler's side effects (sendBeacon) are lost there.
- Platform integration (platform.go, ime.go, fullscreen.go, primary.go,
  favicon.go): contenteditable gets composition events and the committed
  text (insertCompositionText) but no inline preedit, and its "caret"
  reported to the IME is the element's top-left corner; the textarea preedit is drawn on one line at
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
- layout: incremental layout is done (dogfix-layout-incremental,
  2026-12-23; layout/TODO.md "layout reuse"). render.go passes the
  previous tree to `layout.Relayout` except after resource arrivals
  (resGen bumps not made by animations: `ds.animGen` counts those) or a
  RestylePaint that panicked; a Relayout that panics with a previous tree
  is retried from scratch. Image arrivals no longer do (perf-frames,
  images.go `imgChanged`/`imageArrived`): request starts bump nothing; an
  `<img>` whose displayed image changes goes to `ds.imgDirty` and
  `layout.Tree.NoteImagesChanged` rebuilds only its boxes (the carry-over
  keeps unchanged sizes paint-only); CSS images damage the boxes that use
  them (`bgAnimRect`) and rebuild those elements' boxes (list markers,
  generated content). Fonts, SVG documents and >4096 dirty images still
  lay out from scratch. On amazon.com hover
  (CPU profile) layout is now ~12% of CPU; tile band repaint (~30%), JS
  (~22%) and style recomputation inside the box builder dominate.
  Update (perf-incremental-2): amazon hover was painted directly (fixed
  flyout inside the nav bar: no layer split) and repainted its form
  controls and inline SVG icons on every content change; now tiled, with
  volatile items repainted only when their state signature changes
  (`layout.Tree.VolatileItems`) and up to 8 separate dirty regions per
  band (`tileBand.addDirty`). Hover `do` median 80 -> ~17 ms on the
  replay (see layout/TODO.md perf-incremental-2 for the numbers). The page
  still renders continuously after the first hover (JS timers mutate the
  DOM every frame): each frame relayouts, rehashes the visible bands and
  repaints the canvas/iframe volatile rects.
- style: form values (dom bumps Version without a record) fall back to
  the full flush. DONE (perf-incremental-2): a new or removed `<style>`/
  `<link rel=stylesheet>` sheet and CSSOM rule edits restyle only the
  subjects of the rules involved (style/rulechange.go); sheetsChanged no
  longer drops the layout tree (sheetGen alone forces the relayout, which
  reuses unchanged subtrees).
  DONE (dogfix-style): `:has()` and class/id/attribute changes go through
  invalidation sets; element state changes reach the resolver through
  `dom.Document.AddStateObserver` -> `Resolver.NoteState` (doc.go).
- js/webapi: `Page.StopScript` interrupts the runtime of the document
  whose task runs; if that task ends at the same instant, the interrupt
  can hit the next script of that window (js has no exported per-entry
  interrupt; `Runtime.interruptEntry` is internal).

- Paint caches (paintcache.go, dogfix-webapi-perf): mipmap reductions of
  downscaled still images (gfx.MipCache) and SVG image rasters (<img
  src=x.svg>, CSS SVG backgrounds) are cached per document, charged to the
  image budget, LRU-bounded (paintCacheMax) and dropped first by
  makeImageRoom. Left: SVG rasters are keyed on ds.loadGen, so every image
  or font arrival re-renders them (only data: loads and font loads matter
  for SVG images; a dedicated counter would avoid that); child frames
  painted into the parent's canvas use the parent's cache (their images
  are refused, i.e. not cached); `imageFor`'s canvas raster (`e.raster`)
  still keys on resGen, which changes on every CSS animation frame.
- Damage-driven direct paint (perf-frames, damage.go): when the tile cache
  declines (no layer split, e.g. amazon product page "hoistable:overlap"),
  a stationary direct frame keeps what it painted (`p.direct`) and the
  next frame diffs the visible items (`layout.Tree.ViewItems`, effect
  stack included), volatile rects, animated-image rects and the selection,
  then repaints only the changed device rects (`paintDevRects`; nothing
  when nothing changed). Falls back to a full paint on scroll/resize/DPR
  change, loadGen moves, overlays (editing, IME, popups), blur/drop-shadow
  groups touching the damage, or >60% damaged area. `forceDirectPaint`
  (tests) exercises it under the tile-cache random mutations. Animated
  GIFs: CSS-background users damage only their boxes (URL -> nodes index,
  `imgEntry.bgNodes`, 64 max), offscreen frames go to `animOff` and only
  invalidate their tiles instead of dropping the cache. Left: a scroll
  without a split still repaints the whole viewport (blit by dy + exposed
  strip + fixed items would fix it: see "Compositor-thread scrolling",
  phase 2); offscreen GIFs still decode frames.
- x.com (logged-out profile) is painted directly on every scroll frame
  (`paintFrame -> paintInto`, not the tile cache): the display list does
  not split into scrolling/viewport layers there (see "Tile cache" above;
  recheck since the perf-incremental-2 hoisting).
  Image and SVG work is now cached, but the whole viewport is still
  repainted per frame.

---
## Security review requests (2026-12-22, from docs/security-status.md top 10)
- From dom (security review P1-6): `frameRemoved` unloads a removed frame (pagehide/unload handlers run) synchronously from the removal record, which can be the removal half of a node move. dom now re-validates the insertion after that record (the tree cannot become cyclic any more), but the handlers still see a half-done DOM operation. Chromium disconnects child frames before it touches the tree (ChildFrameDisconnector) and forbids script during the tree change; consider deferring the unload to after the outermost DOM call.
- [Top 1] file: documents need an opaque origin per document, or at least cross-origin treatment for fetch/XHR, so a local HTML file cannot read other files (see netload/TODO.md).
- [Top 3] DONE (navui.go): page-initiated navigations never cancel a pending browser-initiated one; OnURL reports the pending browser-initiated URL or the committed URL and is re-sent on every commit, cancel and Navigate call.
- [Top 4] DONE (mimecheck.go): strict stylesheet MIME (quirks same-origin exception) and classic-script nosniff/image/audio/video/csv blocking.
  - For webapi: `Window.fetchScript` (webapi/security.go, used by webapi/domhooks.go when the engine hook is not installed) needs the same classic-script check as engine `scriptMIMEBlocked`; worker scripts and `importScripts` on non-HTTP schemes (data:, file:) have no image/csv block.
- For js: a way to pause the per-entry time limit while the loop is blocked in a JavaScript dialog (e.g. `rt.PauseTimeLimit() (resume func())`). navui.go `afterDialog` approximates it by clearing a time-limit interrupt that fired during the dialog, which leaves the rest of that entry without a time limit (Stop and the unresponsive-page notice still work).
- [Top 6] DONE (imagebudget.go): per-page/process decoded-image budgets with LRU discard + re-decode, 256 MiB per-image cap, per-page/process web-font budgets. Open: SVG image documents, SMIL rasters, canvas patterns/ImageBitmaps and glyph caches are not counted; re-decode runs on the event loop.
  - For gfx/text: an API to read a WOFF2 file's declared total sfnt size so the font budget can refuse it before decompressing (today up to 64 MiB is decompressed first).
- [Top 8] DONE: requestFullscreen consumes per-document activation; after a user exit the activation of the whole tree is cleared and re-entry is rate-limited (1 s, doubling per exit within a minute); a JavaScript dialog leaves fullscreen first.
- Next tier DONE: page-opened tabs keep their initiator (`Config.OnNewTab`, `Page.NavigateFrom`); traversal to or reload of a POST entry shows a "Confirm Form Resubmission" interstitial; dialogs (`Config.OnJSDialog`) with cross-origin-frame / allow-modals / suppression rules; `TerminalSafe` for terminal output. allow-forms is enforced (sandbox_forms.go, 2026-12-23). Still open: an opaque opener is passed as its URL (SameSite judged by the URL, not as a null site).

---
## Input latency on heavy pages (amazon.fr cookie banner, 2026-12-22)
- Pointer moves and wheel events are coalesced in `SendInput` (fixes
  clicks that queued behind a burst of moves).
- Paint (done): gfx rect clips no longer rasterize masks and clip results
  are cached per canvas; the tile cache repaints only the items that
  changed in a band (layout.DiffBandItems), form controls repaint as their
  own rectangle, and items clipped out of a band (hidden carousel slides
  with running animations) don't invalidate it. Lab Xeon, amazon.fr
  replay: hover render step 578 -> 47 ms median, full viewport paint
  560 -> 122 ms.
- Still slow: every :hover change restyles and relayouts the whole
  document (~90 ms on amazon.fr, ~770 ms on pkg.go.dev/net/http).
  `dom.SetState` bumps `Doc.Version` without a mutation record, so
  style.Resolver drops every cached style, and layout is not incremental.
  A paint-only path needs (style owner) hover invalidation sets: restyle
  only the elements whose matched rules can change with the hovered
  chain (rules with :hover in their selector, and their subjects'
  descendants for inheritance), then (layout/engine) skip relayout when
  every changed computed property is paint-only (color, background-color,
  border-color, outline, text-decoration-color, opacity, visibility
  without box changes, box-shadow, filter without blur) and update the
  display list items of those boxes in place.
  - Style side DONE (dogfix-style, 2026-12-23): state changes restyle only
    the elements whose rules depend on them (invalidation sets indexed by
    the compound's id/class/attr/type, so hovering `<body>` does not reach
    `a:hover span`). `Resolver.Settle()` returns (layout, paint)
    generations: render.go `layoutTree` keeps the tree when neither moved
    (a hover nothing reacts to: no restyle, no relayout). When only the
    paint generation moved, `Resolver.PaintChanges()` lists the elements
    whose style changed in paint-level properties only (css.DiffStyles /
    css.StylePaint: colors, backgrounds, border colors, outline, shadows,
    opacity, transforms, filters, visibility, text-decoration; their
    pseudo-element styles inherit the change, so re-read PseudoStyle);
    layoutTree calls `RestylePaint([]*dom.Node) bool` on the tree if
    layout.Tree implements it (true = boxes and display list updated in
    place), and relayouts otherwise. Left for layout: implement
    `(*layout.Tree).RestylePaint` (swap Box.Style of the principal and
    continuation boxes, text boxes and anonymous boxes that inherit from
    them, refresh the display-list items; return false when unsure, e.g.
    stacking-context changes from opacity/transform/filter/z-index).
    Update: layout now implements it (layout/restyle.go). Since the tree
    pointer stays the same, layoutTree calls `tileCache.recheck` (tiles.go)
    after an in-place restyle so cached bands compare their hashes again
    (TestRenderFrameAndHover caught the stale frame).
- Tile cache invalidations that remain on that page: each image or web
  font arrival (`ds.loadGen`) drops the whole cache (a per-image dirty
  rectangle from the boxes that use the image would do), and CSS
  animations repaint their rectangles every frame.
- Pre-existing tile-cache pixel difference (also before the paint work
  above, commit 18622ea): on the amazon.fr replay, frames painted from
  freshly painted bands differ from a direct paint in 10-24 pixels, off
  by one in one channel, along the left edge of a carousel image (device
  x=334, y from 336). Incremental band repaints match freshly painted
  bands exactly there, and go.dev matches exactly. gfx fills, rect and
  rounded clips and image draws are translation-invariant
  (gfx TestPaintTranslationInvariant), so the cause is elsewhere (a group
  layer's bounds, or the dirty rectangle reaching layout's painter);
  not yet found.
- The cookie-banner click still waits ~1.7 s behind the 40 moves before
  it: the page's mousemove handlers call getBoundingClientRect, which
  forces a style + layout per move (style ~0.5 s and layout ~0.75 s of
  the 2.5 s profile); the moves are coalesced, but each handled one costs
  a full relayout (see above).

## Independent review (Neon) findings (2026-12-23)
- H3 fixed (`TestNeonImportCycleNotRefetched`): `loadImports` skips an
  @import whose URL (without fragment) is on the chain of importing sheets,
  as Chromium does (a sheet importing itself 6 times cost 2512 fetches).
  See css/TODO.md for the rest of the review.

---
## Independent review (Neon) findings (2026-12-23)
Report: engine/ui review with probes. Regression tests in
`engine/neon_review_test.go` and `ui/neon_review_test.go` (each failed
before its fix).
- 1 POST resubmission: FIXED. A POST that a 301/302/303 redirect turned
  into a GET leaves a GET entry (netload now reports `Response.Method`); a
  resubmitted POST that ends as a GET demotes the entry; POST entries keep
  their initiator and the confirmed resubmission sends it (opaque if
  unknown), never as browser-initiated. `TestNeonPOSTResubmitRedirectAndInitiator`.
- 2 Fullscreen notice from the pending URL: FIXED. `Config.OnFullscreen`
  is now `func(on bool, origin string)` with the fullscreen document's
  origin; the UI names it. `TestNeonFullscreenReportsOrigin`, ui
  `TestNeonUIFullscreenNoticeNamesDocument`. (Not done: refusing
  fullscreen while a browser-initiated navigation is pending; the notice
  is what identifies the page.)
- 3 Double activation / modifier keys: FIXED. One notification per
  platform input event (`pagePlat.inputSeq`), keydown of Escape, bare
  modifiers and auto-repeat is not activation-triggering.
  `TestNeonActivationOncePerInput`.
- 4 Address bar via UI queue saturation: FIXED (engine part: OnHistory
  deduplicated; ui part in ui/TODO.md). `TestNeonHistoryBoundedAndNotFlooding`.
- 5 Unbounded history via fragmentNavigate: FIXED. Every append goes
  through `pushHist`: 200 entries and 64 MiB of URLs/titles/bodies (oldest
  first, never the current entry). `TestNeonHistoryBoundedAndNotFlooding`,
  `TestNeonHistoryByteBudget`.
- 6 UI freeze on huge URL/title: FIXED in ui (see ui/TODO.md).
- 7 Dialogs during beforeunload/pagehide/unload: FIXED (`docState.unloading`,
  checked on the document and its ancestors). `TestNeonNoDialogsWhileUnloading`.
- 8 Invalid page-initiated URL: FIXED. Unparsable/unsupported URLs of
  page-initiated navigations only log; `showError` (browser-initiated)
  cancels the pending navigation. `TestNeonInvalidPageNavigation`.
- 9 Preload cache: FIXED. Preloads are keyed by (destination, URL); the
  scanner skips the contents of script/style/textarea/title/template
  (nesting counted, linear)/xmp/iframe/noembed/noframes/plaintext and
  noscript when scripting. `TestNeonPreloadDestination`,
  `TestNeonSkipTemplateNesting`. Residual: the scanner still reads tags
  inside attribute values (only a wasted fetch now).
- 10 Same-document Back/Forward vs pending navigation: FIXED (the user's
  traversal cancels it). `TestNeonSameDocumentBackCancelsPending`.
- 11.1 Budget leak on Stop: FIXED (`onDoneOr` releases a decoded bitmap
  that is never installed). `TestNeonStoppedDecodeReleasesBudget`.
- 11.2 SVG rasters: FIXED (released when rendering fails; evictable by
  `makeImageRoom`). `TestNeonSVGRasterEvictable`.
- 11.3 Cross-tab `procImageBudget` starvation: DEFERRED. Needs a
  process-wide registry of pages for `makeImageRoom` and the UI calling
  `SetVisible(false)` on background tabs; with 512 MiB per page and 2 GiB
  per process, four huge background tabs still blank images in a fifth.
- 12 Scripts on error pages / the interstitial: FIXED (`newDocIn` disables
  scripting for failed loads). `TestNeonErrorPagesNoScripts`.
- S1 ClearInterrupt clearing other interrupts: CONFIRMED (a page closed
  during a legacy `OnDialog` dialog kept running its script forever) and
  FIXED: every engine interrupt bumps `pageSec.intrs`, and `afterDialog`
  clears the time-limit interrupt only if none arrived. Residual: an
  interrupt arriving between that check and `ClearInterrupt` (a few
  instructions) is still lost; needs the js pause API above.
  `TestNeonDialogKeepsOtherInterrupts`.
- Noticed, not fixed: a commit of a traversal uses `req.histIdx` from
  when the navigation started; history trimming meanwhile (pushState of
  the old document past the cap) can shift indexes.

## Request from webapi (Neon review H2, 2026-12-23)
- `Page.Close` interrupts only `p.running`'s window (`ds.interrupt`).
  webapi now abandons a synchronous XHR / module fetch as soon as the
  blocked window's runtime is interrupted, but a sync XHR in a frame is
  then only stopped by the frame's time limit (30 s). Please interrupt
  `p.taskDoc` too (as `StopScript` does) when closing.

## Request from js (dogfix-js-compat, 2026-12-23)
- Done: the initial about:blank document of a script-created iframe is
  `readyState === "complete"` synchronously (oracle case
  `js/initial-about-blank-realm` passes; its `W.Array.of` half was the
  cross-window membrane not forwarding a function's own properties, fixed
  in webapi/frames.go with `js.(*Object).SetHostHooks`).

## From layout (dogfix-layout-box, 2026-12-23)
- `iframe.contentDocument.documentElement.clientWidth/clientHeight` read 0
  in the parent's load handler for a srcdoc iframe (Chromium: 300/74); the
  child document seems to have no layout tree yet at that point. Repro:
  testdata/oracle/overflow/iframe-scrolling-no.html with a js probe of
  `document.getElementById('a').contentDocument.documentElement.clientWidth`.
- Done here: `viewport()` sets `layout.Viewport.NoScrollbars` for frames
  with scrolling=no; `scrollBy` lets the wheel scroll body when body is
  its own scroll container (`layout.Tree.IsScrollContainer`: root overflow
  not visible, so body's overflow is not propagated). In quirks mode
  `setElementScroll` still routes body to the viewport even then.

## Requests from webapi (clipboard, dogfix-webapi-compat)
- Done here: engine/clipboard_glue.go implements webapi.ClipboardHost
  (Config.Clipboard, or an in-process clipboard when the page has none,
  e.g. headless) and webapi.UserActivationHost (activation.go), so
  navigator.clipboard.writeText / execCommand('copy') work during a user
  gesture.
- clipboard-read (clipboard_perm.go, fs-webapp): per top-level origin,
  prompt with transient activation (PermissionRequest.ClipboardRead),
  Allow/Block remembered in prefs "clipboardPermissions", 3 dismissals =
  7-day embargo; cross-origin frames denied. Leftovers: the decisions are
  not listed or revocable in about:settings / the site info panel yet
  (ClipboardReadDecision/SetClipboardReadDecision exist for the ui); no
  Permissions-Policy "clipboard-read" delegation to cross-origin frames;
  permission change events; Chromium's "Allow on every visit" vs one-time
  distinction (we only remember).
- Done (clipevents.go): user Ctrl/⌘+C/X/V and the context menu fire
  copy/cut/paste ClipboardEvents with clipboardData in text controls,
  contenteditable and the page; paste inserts sanitized HTML into
  contenteditable. Gaps: the platform clipboard is text only, so the
  formats of a copy (text/html, page formats) only survive within this
  process (richClip) and HTML copied in other applications pastes as
  text; no image/file items on paste (DataTransfer.files is empty, items
  are strings only); the default copy's text/html wraps the selection in
  its inline formatting ancestors but inlines no computed style; the
  HTML insertion splits only the caret's block (pasting <li>s into a list
  item nests blocks rather than merging lists).
- Scroll into view (scrollintoview.go): scrollIntoView()/focus()/fragment
  navigation scroll every scroll container ancestor (overflow
  auto/scroll/hidden; abspos/fixed containing-block aware), then the
  viewport, then same-origin embedding documents, with scroll-margin and
  scroll-padding (the viewport's from the root). Gaps: behavior smooth is
  instant; cross-origin frames do not scroll their embedder (Chrome does,
  with restrictions); sticky elements are aligned at their current
  (stuck) position; keyboard paging (PageUp/Down, Space) and the wheel
  ignore scroll-padding; no scroll snapping.

## From layout (dogfix-layout-inline, 2026-12-23): RTL text fields

Layout paints input/textarea text bidi-reordered and shaped in the
control's direction (layout.FieldAlignOffset gives the alignment);
engine/edit.go caretRect/caretFromPoint mirror the caret for RTL fields,
but treat mixed-direction values as all RTL. Proper visual caret and
selection positions in mixed text (and textarea lines) need the bidi runs.

## Dogfood news fixes (2026-12-23): follow-ups for other packages

- layout: francetvinfo.fr home still lays out wrong after its async CSS now
  applies: the grid `.top-home__first-part` gets a 9324 px first column
  because an `<img style="width:100%; aspect-ratio:16/9">` (natural width
  ~4654 px) contributes its natural width to min-content sizing. Replaced
  elements with a percentage width are compressible and should contribute
  0 (CSS Sizing 3 section 5.2.2).
- css: `::-webkit-scrollbar` styling beyond hiding (width/height/colours)
  is not drawn; `display:none` or `width:0;height:0` on it maps to
  `scrollbar-width: none` (css/webkitscrollbar.go). `::-webkit-scrollbar:horizontal`
  is still an invalid selector here (valid in Blink).
- engine: Page.Abandon interrupts the running script and style recalc;
  layout and paint of a stuck task do not poll it yet.

## Memory (memory-gc, Dec 2026)

- `tileBudget` is 128 MB per visible page; at 1280 px wide that keeps ~25
  viewports of bands. Chromium keeps tiles near the viewport (about one
  viewport ahead/behind). Consider evicting bands more than ~3 viewports
  from the visible range once the page is idle, and a smaller budget at
  DPR 2. (raster owns gfx buffers.)
- Hidden pages (SetVisible(false)) no longer paint and drop p.frame /
  p.prevFrame (8 MB per tab at 1280x800, 32 MB at DPR 2) besides the tile
  bands; ui/browser.go switchTab now calls SetVisible, which it never did
  (background tabs kept painting, animating and holding tiles).
- leak_test.go (TestClosedPagesAreFreed) opens and closes 50 pages with the
  real bindings: every document must be collected. Two process-wide caches
  used to keep every closed page alive (layout font caches keyed by the
  document FontDB, layout foreignObject cache keyed by node) plus the blob
  URL store and the per-face OpenType state map.

## Request from js (js-parse, perf round): code cache partition
See webapi/TODO.md "turn on the JS code cache": pass the top-level site
(+ private marker) as `webapi.Options.CodeCachePartition` when creating a
window, so navigations within a site (amazon home -> results -> product)
reuse compiled bundles instead of compiling them again.
- Off-thread script compilation: when an external classic script's body
  has arrived (parser-blocking, async or defer), start
  `go js.PrecompileScript(url, src, js.PrecompileOptions{CodeCachePartition:
  <same key>, Interrupt: <page closed>})` and run the result with
  webapi's ExecutePrecompiled when the script's turn comes (execution
  order unchanged, so results stay deterministic). With N scripts in
  flight this uses N cores instead of compiling serially on the loop
  goroutine (amazon home: ~14 scripts, ~200 ms of compile on one core).
- Done (js perf round 2, 2026-12-23): `docState.codeCachePartition`
  (webapi_glue.go: top-level site; "" in private browsing, i.e. an
  in-memory profile, and under an opaque top-level origin) and
  `precompileAfter` (scripts.go): every external classic script is
  decoded and compiled on its fetch goroutine (process-wide at most
  GOMAXPROCS, 2..16, at once), then run in the usual order through
  `ExecutePrecompiled`; if the encoding decided at run time differs, it
  is decoded and compiled again on the loop. Test: codecache_test.go.
  amazon-search (a lab host, instrumented run, 2 rounds): JS compile CPU on the
  loop goroutine, home 280 -> 280 ms, results 485 -> 310 ms, product
  762 -> 518 ms. What is left on the loop is mostly lazy compilation of
  functions on first call plus inline scripts. Preloaded scripts
  (`startPreload`) could start compiling when the preload completes.

## External review 2026-12-23 (docs/security-audits/2026-12-23.md)

- P2 "started lazy images retain detached DOM nodes": fixed. The started
  flag of a loading=lazy image is node user data naming the document
  (`lazyStartedKey`, a `*nodeOwner` token that does not reference the
  docState); `lazy.pending` holds connected elements only (nodeRemoved
  drops them, a never-inserted lazy image is not recorded). The same
  pattern in the image bookkeeping is fixed too: `imgNodes` used to keep
  every never-inserted `new Image()` with a src for the document's
  lifetime; now the current request of an element that is not connected
  lives on the element (`engine/imgnode.go`: imgCurrent, setImgCurrent,
  parkImg) and `imgNodes` is the registry of connected images. Side
  effect: a removed image keeps its current request, so drawImage,
  img.complete and reinsertion no longer refetch it or fire a second load
  event. Tests: `TestLazyImagesRemovedAreCollected` (weak pointers + GC),
  `TestLazyImageReinsertedStaysStarted`.
  Other per-node maps checked: sheets, elemScroll, frames/frameNavs,
  imgPending (removed in nodeRemoved, or on completion), framesPainted and
  scrollEvents (rebuilt each frame), autofocus (capped at 64, cleared),
  svgImageDocs/smil images (image-cache documents, capped). Remaining:
  `imgEntry.nodes` holds elements whose fetch is in flight (released when
  it completes or the document is unloaded), and repeated src flips of one
  element while both URLs load append it more than once.
- Request for style (found by the GC test): `style/changes.go`
  `changeLog.sub` records every mutated element and its ancestors,
  removed or never-inserted ones included (an attribute set on a detached
  element), and only forgets them at the next unattributed change or past
  `maxChangeLog` (2^17) entries. Each entry keeps the element's whole
  subtree alive, so a page can pin up to 2^17 detached subtrees. Entries
  older than the oldest epoch a consumer still holds could be dropped, or
  removed elements skipped. The engine test calls `InvalidateStyles` first
  to measure only the engine's bookkeeping.
  Done (perf-incremental-2): the log records only connected nodes, drops
  the entries of removed subtrees with the removal record, records
  inserted subtrees on insertion (moved subtrees still report a change)
  and prunes entries older than the previous ChangeEpoch; the
  PaintChanges backing array is cleared too. Test:
  `style.TestChangeLogReleasesDetached` (weak pointers + GC, no full
  reset). The `InvalidateStyles` call in the engine test is no longer
  needed.
- P2 "clipboard thenable can invoke authorized completion repeatedly"
  (engine part): `webHost.WriteClipboard`/`ReadClipboard` (the privileged
  receiver) now refuse a document that is not current (navigated away
  from, frame removed, ancestor not current) or is running
  beforeunload/pagehide/unload handlers. Test:
  `TestClipboardReceiverNeedsActiveDocument`.

## Page-load pipeline (load-pipeline, perf round, 2026-12-23)
- fetch.go: priority scheduling (style/font > blocking scripts/frames >
  defer/module scripts > images/async scripts > favicon; fetchpriority
  adjusts), HTTP/2 origins get 32 concurrent requests (Loader.Multiplexed
  or the connection's ALPN), an https origin of unknown protocol gets one
  request until its connection is up (no burst of six TLS dials to an h2
  server), low-priority jobs limited to 2 while a style sheet is pending
  and 6 while more important jobs are pending (an h2 server shares its
  bandwidth between all streams). Fixed a slot leak: a job admitted by
  pump whose context ended before its goroutine ran never gave its slot
  back.
- lazyimg.go: loading=lazy images (scripting on) load once a rendering
  step finds them within 1250px of the viewport; they do not delay load.
  WaitIdle waits for the first check. Not done: lazy iframes, lazy images
  inside scrollers measured against the scroller's clip.
- Preload scanner (scripts.go): resumable over a streamed document;
  finds images (src/srcset/sizes, <picture> sources with the same
  selection code as updateImage: chooseImageSource), module and
  crossorigin scripts (CORS preloads reused by fetchCORS with the same
  credentials mode), <link rel=preload> as=style/script/image/font, and
  <base> in document order. Not done: modulepreload (the module graph
  fetches through webapi), imagesrcset on preload links, @import and font
  URLs inside fetched CSS (fonts are discovered at layout).
  The scanner (preloadscan.go) tokenizes like the HTML tokenizer (tags
  with attributes, comments, raw text and script escape states,
  plaintext, CDATA in foreign content), simulates namespaces (svg/math,
  breakouts, integration points) and template inertness, and applies the
  consumer's conditions; `TestPreloadScanMatchesParser`. Open:
  - Referrer policy (done 2026-12-24, referrer.go): the consumers apply
    the element's referrerpolicy and the document's policy (header,
    <meta>); a preload is only reused by a consumer with the same
    effective policy (future.refPol).
  - CSP (done, csp.go): the scanner's preloads are checked silently
    against the document's policy (startPreload -> cspPrecheck) with the
    element's nonce; it stops at <meta http-equiv=content-security-policy>.
  - html: the scanner has its own tokenizer for tags; an exported
    incremental tag tokenizer in package html (attribute decoding
    including the legacy named references) would remove the duplication
    and the "inexact value: not preloaded" fallback for &para-style
    references without ';'.
- streamparse.go: top-level HTML documents are parsed as they arrive
  (netload.FetchStream): commit at the headers, preload scan per chunk,
  parseStep feeds complete tags, the first paint may happen as soon as the
  parser waits for the network (render.go parserStarved) instead of
  firstPaintDelay. Frames and non-HTML documents still load whole.
- Lazy images: an image already in the list of available images loads
  at once; a deferred one reports a loading state (img.complete false);
  layout does not re-run updateImage for it; loading=lazy -> eager starts
  it; lazy loads never delay the load event (Chrome).
- Navigation timing of a streamed document: streamTake sets
  perf.Fetch.ResponseEnd at the body's end, but webapi copies the
  navigation entry when the window is created (installPerfTimeline), so
  performance.getEntriesByType('navigation')[0].responseEnd still reports
  the headers' time. Needs a webapi hook to update the entry
  (recorded in webapi/TODO.md).
- `<link rel=expect blocking=render>` is not implemented: WPT
  html/dom/render-blocking passes only because small documents arrive in
  one piece (netload reads what has arrived with the prefix) and parse
  without yielding. A document streamed over a slow network would paint
  and run rAF before the expected element. Also rAF callbacks run while
  style sheets block rendering (lightStep), unlike the spec.
- style.Resolver.SheetNodes() (style/style.go) caches the sheet node
  list while mutation records say no style/link/base/meta node changed;
  Resolver.Sheets() and webapi documentSheets (Resolver.SheetsKey) use
  it. amazon.fr reads document.styleSheets after nearly every mutation,
  which walked the DOM twice per call (10.5 s of a 328 s amazon-search
  lab profile). Bench, 15k-node document with one unrelated
  attribute change per call: Sheets() 244 us -> 7.4 us.
- preloadlink.go: `<link rel=preload>` (as=style/script/image/font/
  fetch, type and media checks, crossorigin) and `rel=modulepreload`
  elements, parser- or script-inserted, fetch into the preload cache /
  module map and fire load or error (React 19 / Next.js navigations wait
  for it); integrity is checked (sri.go). Not done: imagesrcset/
  imagesizes on preload links, as=track/audio/video/document/worker,
  the "unused preload" console warning.
- modgraph.go: a module script runs once its static import graph is
  fetched (webapi PrefetchModuleGraph: concurrent, loop not blocked).
  dynamic import() still loads its graph through the synchronous
  LoadModule path (js hostLoad on the loop); it should go through the
  same prefetch before linking (needs a js hook: an async host load for
  dynamic import).
- Still parser-blocking: a classic script in the body blocks the event
  loop while it downloads (fut.wait), so nothing paints meanwhile;
  Chrome paints the content above it. Needs the html parser to pause at
  a script and resume from a task.

## Parallel raster (raster, perf round, 2026-12-23)

- render.go `paintInto` and tiles.go `paintBand` wrap the layout paint in
  `c.BeginParallel(rasterWorkers())` ... `c.Flush()` (tiles.go owns
  `rasterWorkers`/`parallelRaster`): layout records, gfx rasterizes in
  horizontal stripes on GOMAXPROCS goroutines, pixel-identical to the
  sequential path. Set `parallelRaster = false` to compare. Anything that
  needs the pixels mid-paint (Canvas.Target/Image) still works (gfx
  rasterizes what was recorded and resumes recording later).

amazon-settle (2026-12-23):
- CSS animation / Web Animation ticks now restyle the animated elements
  through `style.Resolver.RestyleElements` (recompute + DiffStyles) instead
  of dropping their subtrees, and layoutTree reuses the tree (RestylePaint)
  when every resGen bump since it was built came from animations and only
  paint-level properties changed: the amazon.fr home skeleton shimmer
  (background-position) relaid out and fully repainted ~18 times/s before.
- `imageFor`'s SVG raster keys on loadGen, not resGen (re-rasterized on
  every animation frame before).
- Left: image arrivals lay out from scratch (layout/TODO.md amazon-settle)
  and drop the tile cache (loadGen).
- Left (paint, perf-incremental-2): the amazon.fr product page never
  settles because 7 skeleton-loader elements (`._aXZlL_ske*`, CSS
  background-position shimmer) animate forever and animated images used
  as CSS backgrounds set `animFull` (markAnimDirty: bgUse), which drops the
  whole tile cache on every image frame. Per frame after the restyle fixes
  (pick-variant step, 30 s, a lab host): renderStep 6.7 s = paintTiled 2.5 s
  (layerSplit -> buildDisplayList 1.9 s: RestylePaint's lazyDisplayList
  rebuilds the whole display list for a paint-only change of 7 boxes) +
  paintFrame 2.5 s (direct full-viewport paint when paintTiled declines)
  + layoutTree/RestylePaint 1.0 s; GC 7 s. Wanted: a display-list patch for
  RestylePaint swaps, a dirty rect (boxes using the image) instead of
  animFull for background GIFs, and skipping repaint of animated boxes
  outside the viewport.

## External SVG resource documents (dogfix-dev round 2, 2026-12-23)

`<use href="sprite.svg#id">` (svgres.go, `provider.SVGResource`, svg.ExternalDocuments): CORS mode
"same-origin" fetch (secfetch.SameOrigin; cross-origin URLs and redirects fail, data:/blob:/file: are refused),
image/svg+xml or XML MIME types only, at most 8 MiB and 200k nodes per document and 64 documents per page,
parsed off the loop, never scripted, marked as an SVG image document (restricted provider: no subresources).
The fetch delays the load event; arrival repaints (loadGen), no relayout. Left:
- Hit testing (`layout.SVGHitTest = svg.HitTest`) runs without the provider, so external instances are not hit
  (the `<svg>` element is). A hook variant taking the provider would fix it.
- The documents are per page (no cross-page memory cache beyond the HTTP cache).

## Small mutations on large documents (dogfix-dev round 2, 2026-12-23)

For the dogfix-reference ("every click relays out the whole document") and amazon product-page agents: the
GitHub blame scroll regression had generic causes, fixed in layout/dom/style/css (details in layout/TODO.md,
"dogfix-dev: small mutations on large documents"): layout `langDirty` from records whose target is detached or
a shadow root (disabled all box reuse), full style flushes from custom element upgrades and attachShadow
(unrecorded bumps), whole-subtree restyles from custom-property-only changes and from featureless
child-combinator subjects after `:first-child` flips. If your sites still relayout everything, check those
first (layout `reusable`/langDirty, `Doc.UnrecordedVersion` changes between frames).

## <picture> relevant mutations (dogfix picture-source-no-img-src, 2026-12-23)
Done: inserting/removing a `<source>` before an img in a `<picture>`, changing a source's
srcset/sizes/media/type/width/height, and viewport changes (media-conditioned sources) re-run the img's
source selection (images.go pictureSourcesChanged, doc.go onMutation/attrChanged/viewportChanged);
`currentSrc` is the selected URL (webapi ImageCurrentURLer). Deferred:
* The selected `<source>`'s width/height attributes are not yet the img's "dimension attribute source"
  (HTML: they map to the img's width/height presentational hints when that source is selected). Needs
  style/hints.go to ask the engine which source was selected (or the engine to expose it as a hint hook).
  Not observable when the img's natural size matches (the apple.com case).
* Sibling walks over a `<picture>` are capped at 256 children (maxPictureWalk): a source after the 256th
  child is never a candidate (pathological markup only; keeps script-driven insertion linear).
* The img's own crossorigin change is an HTML relevant mutation too (referrerpolicy is handled since
  2026-12-24), but attrChanged only re-selects on src/srcset/sizes/referrerpolicy (updateImage's comment assumes crossorigin is included). Left alone here:
  crossorigin provenance has dedicated security tests (security_reaudit_test.go churn cases); verify there.

## Off-loop CSS parse / font decode, render-blocking sheets (perf-parse agent, 2026-12-23, done)
Done: style sheets (link and @import) are decoded and parsed on the fetch worker (styles.go
parseSheetOffLoop, via decodeAfter; the charset fallback is the document's at fetch start, the
nosniff/MIME check and byte accounting stay on the loop, applySheet installs in document order and
parses inline only when the worker did not); web fonts are WOFF2/WOFF-decoded and validated on the
worker (webfonts.go decodeFontOffLoop; opaque responses are not decoded); syncFontFaces reuses faces
by rule pointer, then by family+base+text for re-parsed sheets. Only parser-inserted (or XML), media-
matching sheets block scripts; those and `blocking=render` ones block rendering (sheetBlocking;
sheetblock_test.go).
Left: non-matching (media=print) sheets are still fetched at normal priority (browsers fetch them
at lowest priority, after the critical path). Inline <style> sheets are still parsed on the loop
(they are needed synchronously).

## Ctrl+wheel / default-passive wheel listeners (dogfix ctrl-wheel-not-delivered, 2026-12-23)
Done: `wheelzoom.go` (`Page.SendZoomWheel`: dispatch at the innermost frame, cancelable, no scroll, reports
canceled); `SendInput` Ctrl+wheel is dispatched without scrolling too (headful browsers zoom instead);
webapi applies the DOM default-passive rule (wheel/mousewheel/touchstart/touchmove on window, document,
root, body). Pointer events report detail 0 and got/lostpointercapture are PointerEvents. Left:
- No legacy `mousewheel` event. Wheel events scrolled by the compositor (compositor.go: no blocking
  listener on the target chain) are dispatched afterwards with cancelable=false, as Chromium does; those
  that go through the loop are always cancelable (no wheel scroll latching: Chromium makes the rest of a
  sequence non-blocking after an uncanceled first event).

## Back/forward cache (bfcache agent, 2026-12-23)

engine/bfcache.go (design in its header comment); webapi/bfcache.go is the
window side (blockers, freeze, eviction requests, notRestoredReasons).
Eligibility follows Chromium 156 as checked with the oracle
(testdata/oracle/interact/bfcache-*.json; the new spec field
`"cacheable": true` serves a case with no-cache instead of no-store):
a document whose main resource has Cache-Control: no-store is cached and
restored unless a fetch()/XHR of it received a no-store response (reasons
masked, response-cache-control-no-store,
response-cache-control-no-store-with-js-network-request) or its cookies
changed since it committed, before it was left or while cached
(response-cache-control-no-store); an unload listener blocks and is
reported as "masked" (Chromium desktop), event order pagehide ->
visibilitychange -> freeze / resume -> visibilitychange -> pageshow, and a
timer due while frozen fires after pageshow.

Coordination: bfRestore calls ds.fireTraversal (doc.go, owned by the
reference-dogfix agent) when the restored document is entered at another of
its own entries (pushState entries); the only doc.go edits are the
docState.bf field and `ds.bf.frozen` in checkpoint(). nav.go: commit calls
bfStore/bfNotRestored, historyGoFrom calls bfRestore before the POST
check, trimHist/commit call bfPrune.

Not done / gaps:
- "related-active-contents": a page with a live opener or with popups
  that still have it as opener is not cached (popup.go relRelated).
- No WebTransport/WebRTC (no blockers needed). `storage` events are not
  implemented at all (see Storage above), so none can reach frozen pages.
- Tasks of a frozen document are queued (bounded, eviction past 4096) and
  run after pageshow, except "navigation" tasks (pagehide handlers, meta
  refresh), which are dropped: a meta refresh pending when the page was left
  does not resume after a restore (Chromium resumes it).
- Subresource fetches still on the network when a page is frozen (lazy
  images, script-inserted loads after load) complete into the queue; only
  fetch()/XHR in flight block caching (Chromium buffers and evicts on
  redirect/size/timeout instead).
- A running worker task is not interrupted by the freeze (workers stop at
  their next task boundary).
- notRestoredReasons reports the top-level document only (children is
  empty; frame reasons are merged into the top-level list).
- Cleared cookies/site data evict other pages' caches lazily (on Back or
  the next 30 s expiry check); there is no Clear-Site-Data header support.
- Chromium also refuses some plain no-store pages under the oracle harness
  with "response-cache-control-no-store-with-js-network-request" although
  they make no request (only in some runs, so no oracle case asserts that a
  plain no-store page is restored); testdata/oracle/interact/
  bfcache-no-store-restored.* actually checks the XHR variant (rename it to
  bfcache-no-store-xhr-not-restored; this agent cannot move files).
- Chromium gives no-store pages a shorter cache lifetime; not done.
- A frozen document's CSS animations and document timeline keep wall-clock
  time (they jump forward on restore, as the timeline is time-based).
- Byte budget (bfbudget.go, 2026-12-24): bfProcBudget is a sixteenth of
  physical memory (internal/gctune.PhysicalMemory), clamped to
  256 MB-1.5 GB (unknown memory keeps 1 GiB; phones keep the earlier
  tenth, 640 MB-1.5 GB, scaled by mobilemem.go). The user's setting
  (Automatic, Smaller, Off: settings_bfcache.go) and ten minutes after a
  memory pressure report (TrimMemory) lower it. An entry over the budget
  by itself is evicted once measured, after the page's older entries: a
  523 MB Washington Post page is no longer restorable with 8 GB or less,
  and leaving such a page also costs the tab's older entries (evicting
  the oversized entry alone would keep them). The budget is process-wide but
  enforced by the page that adds an entry, which evicts its own oldest
  entries: another tab's older entries are not evicted first. A
  process-wide list of entries (page, time) with eviction posted to the
  owning page's loop would make it globally oldest-first. A discarded tab
  (ui/discard.go) frees its entries with its page.

## Hit memo and scaled images (perf round, 2026-12-23)

- hitmemo.go: cursor/status updates, frame routing and the event target
  share one layout.HitInfo query per pointer position, memoized while the
  tree, its HitState, doc.Version and p.frames are unchanged.
- paintcache.go also stores gfx.Scaled entries (device-size resampled
  images) under the same byte budget/LRU; dropSource drops them with the
  image's mips.

## History traversal scroll and fragments (dogfix-reference, 2026-12-23)

- Same-document traversal follows HTML "update document for history step
  application": popstate, then "restore persisted state" (webapi calls
  `webHost.RestorePersistedState` from `Window.PopState`, doc.go
  `restoreTraversal`): the entry's persisted scroll (histEntry.scrollSaved)
  is restored with scrollRestoration "auto", the fragment is scrolled to
  only without one; :target follows the entry; hashchange is a task.
  Fragment navigations fire popstate (state null) before the scroll and
  hashchange, as Chromium and Firefox do.
- Cross-document traversals and reloads (ds.restoreScroll) restore as soon
  as the document is tall enough (`tryRestoreScroll`, after each layout in
  render.go `layoutTree`), clamped at the load event; the user's scrolling
  (scrollBy, scrollbar drag) cancels a pending restoration. A page restored
  from the back/forward cache (bfcache agent) keeps its live scroll offsets
  and does not need this path: don't set restoreScroll for it.
- Empty fragments: `*url.URL` cannot carry "#" with an empty fragment, so
  docState.emptyFrag / histEntry.emptyFrag keep it (`setURLFrag`,
  `urlString`); dom.Document.ResolveURL keeps the "#", Location reads the
  document URL string. Not yet: a cross-document navigation to "page#"
  commits without the "#" (commit builds the entry from finalURL), and
  scrollRestoration is per window, not per entry.

## Scroll presentation (from platform, present-perf agent, 2026-12-23)
X11 now presents through MIT-SHM (platform/x11/shm.go): a full 1280x800 frame costs ~1.5 ms
(encode into shared memory ~0.9 ms + server copy ~0.6 ms; was 5–7 ms over the socket), 2560x1600
~5 ms (was 20–25 ms). A wheel scroll still reports the whole viewport dirty (damage.go: "a scroll ...
repaint[s] the whole frame"), so every scrolled frame is also copied three more times on our side:
OnFrame into the tab image (engine goroutine, ui/browser.go), into the ui back buffer, and into the
segment. Possible next step, only worth it once engine scroll latency is in the tens of ms (amazon
results scroll is seconds today, so presentation is < 1% there): report scrolls as "frame = previous
frame with rect R moved by dy, plus damage D" (OnFrame variant or an extra callback; fixed/sticky
boxes and the viewport layer of tiles.go go into D). The ui could then shift its back buffer and the
platform could CopyArea the window by dy and send only the exposed strip (X11 CopyArea needs
GraphicsExpose handling for obscured parts; Wayland/Windows/macOS have no server-side copy, so they
would only save our-side copies). Expected saving ~1 ms/frame at DPR 1, ~3–4 ms at DPR 2.
(Not done by the threadscroll round either: see "Compositor-thread scrolling", phase 3.)


## Load budgets (secfix load agent, 2026-12-23)
Done: web font decodes charged before inflating and run two at a time
(webfonts.go decodeFontBudgeted, fontDecodeSem); per-document byte cap
enforced when a queued fetch starts (fetch.go docBytes); unconsumed
preloads counted, evicted past 64 MiB / 512 entries and dropped 3 s
after load with Chromium's warning, keys without fragment
(preloadbudget.go); inline <style> parsed when the parser closes it
(styleblock.go); parser-blocking waits inside document.write end at an
interrupt (blockwait.go); preload scanner fails closed in foreign content
it cannot follow and never preloads with a <meta> referrer policy that
sends more than the default (preloadscan.go).
Open:
- The image cache is keyed by URL with fragment and keeps the encoded
  bytes of every still image for re-decode, but the image budget counts
  only bitmaps: `<img src=/big#1>`..`#100` hold 100 copies (bounded now
  by the per-document byte cap, 256 MiB). Count len(enc) against the
  image budget, and share entries across fragments for raster images
  (SVG fragments select views, so they must stay distinct).
- The parser still blocks the event loop while it waits for a
  parser-blocking script (up to 30 s; inside document.write the wait now
  ends at an interrupt). HTML pauses the parser instead and returns to
  the event loop.

## Network latency round (2026-12-23)
Done: `<link rel=preconnect>` / `dns-prefetch` from the preload scanner,
connected links and the document's `Link` headers (hints.go: http(s)
only, 6 preconnects / 16 DNS prefetches per document, each origin once;
netload.Loader.Preconnect/PrefetchDNS apply the address/Mixed Content/
partition rules). A preloaded classic script (`<link rel=preload
as=script>` or the preload scanner) starts compiling when its fetch
completes (scripts.go compileWhenFetched); precompileAfter uses that
compile only for the same response and the same code cache partition.
A `<link rel=stylesheet>` whose media does not match is fetched at
prioLowest and does not count as a pending sheet (styles.go sheetPrio,
fetch.go). TestLinkPreloadElements compared events across different URLs
in arrival order (a networking task per fetch completion, so the order is
genuinely unordered): it now compares them by key.
Open:
- amazon.fr search "readyState complete, then loading" (investigated):
  not an engine bug. Traced by polling Page.Eval every 20 ms from a fresh
  page: about:blank (complete) stays the active document until the
  response commits (+160 ms, readyState loading, new timeOrigin); that
  first document is amazon's HTTP 202 interstitial (1990 bytes, a script
  that sets a cookie and calls location.reload(true)); it reaches
  complete (+205 ms), stays the active document while the reload is
  fetched, and the reloaded real page commits at +435 ms (loading, new
  timeOrigin, status 200). The old document is never shown as the new
  one and the new one is not exposed before commit. Two follow-ups:
  - webapi (not engine): `location.reload()` (webapi/globals.go) calls
    `host.Navigate(docURL, true)`, a replace navigation, instead of a
    reload: PerformanceNavigationTiming.type reads "navigate" instead of
    "reload" and the request is not sent with the reload cache mode
    (engine's navRequest.reload sets netload.CacheNoCache). The engine
    already has the hook: `host.HistoryGo(0)` (engine/host.go) calls
    `host.Reload`, which does both (top level: reloadFrom(true), with
    the POST resubmit prompt; frames: navigate with reload). Change
    location.reload to call `w.host.HistoryGo(0)` (or add Reload to the
    Host interface).
  - Measuring: the interstitial costs every cookie-less amazon search
    load ~300-450 ms before the real page starts; the netlat timings are
    those of the reloaded document (its own timeOrigin).
- Preconnect hints are not re-checked against CSP (browsers don't either)
  and crossorigin is ignored (netload has one pool for both).
- Image decode admission (2026-12-23, decodesched.go): every page image
  decode (arrival, paint-time redecode, animations) takes a process-wide
  slot and charges its working set (imagecodec.DecodeInfo); slow
  redecodes (estimated over syncDecodeMax) run on a worker and install
  via a networking task; a redecode that fails marks the entry
  decodeBroken and is never retried. Not yet through it: favicons
  (favicon.go, small: 4096x4096 cap) and webapi createImageBitmap (own
  semaphore; see webapi/TODO.md).
- From layout (amazon.fr results during load, 2026-12-23): layoutTree
  passes prev=nil to layout.Relayout whenever resGen moved for something
  other than images (a web font or SVG document arriving), which lays the
  page out from scratch and also drops layout's per-lineage caches (style
  hashes of the tile cache's band hashes, anchor memo). Seen once per load
  window on amazon (res 54->70 with img 47->62). Layout cannot carry boxes
  across a font change, but a variant that keeps the caches (e.g.
  Relayout(prev, ...) with a "no box reuse" flag) would avoid rehashing
  every style on the next frame. Layout side: layout/TODO.md "Layout perf:
  amazon.fr results scrolled while loading".
  DONE (layout perf round 2): fontsChanged(families...) records the
  families whose faces changed (ds.fontFams, deduplicated, at most
  maxNotedFontFamilies; no family or more: ds.fontFamsAll) and bumps
  ds.fontGen; layoutTree keeps the tree when every resGen bump since it
  came from animations, images or fonts and calls
  layout.Tree.NoteFontsChanged(families, font database generation): only
  the boxes using those families are built and laid out again (a database
  change not routed through fontsChanged moves the generation and layout
  starts from scratch). fontsChanged no longer drops ds.tree. An SVG image
  arriving whose users are all known (its `<img>` elements, e.bgNodes
  outside inline SVG; svgUsersKnown) rebuilds those elements' boxes
  (imgChanged) and drops the cached paint (loadGen) instead of a layout
  from scratch. Contract: every change of the document font database
  (webfonts.go) must be followed by fontsChanged with the face's family.

## Compositor-thread scrolling (threadscroll agent, 2026-12-23)
Done (compositor.go, design in its header comment): wheel and viewport-scrollbar scrolls (press, drag,
track paging) of the top-level root scroller no longer wait for the event loop. SendInput moves the
compositor offset and a compositor goroutine composites the bands the tile cache already rasterized,
the viewport layer (fixed content, captured transparent once per commit) and a replica of the viewport
scrollbar (verified against layout's pixels at commit time) and presents the frame; the loop applies the
delta at its next turn (`syncCompositorScroll`, without relayout), fires scroll events / IO / lazy
loading as for any scroll, and dispatches the wheel event afterwards with cancelable=false. Band images
are copy-on-write once committed (`tileBand.shared`); bands around the viewport are pre-rasterized
(`prepaintBands` ahead in the last scroll direction, one behind; 2 per frame, 1 while layout keeps
changing, 3 when no task is queued, as the page may render no further frame); missing bands show
white. Under
image-budget pressure a prepainted band beyond the image margin may hold placeholders until its images
are decoded again (which invalidates it). Declines (event goes through the loop, as
before): no usable commit (any non-tiled frame, loop-made scroll, resize, zoom, navigation), non-passive
wheel listeners on the target chain (passive by default on window/document/root/body), nested scroll
containers / overscroll-behavior / frames under the pointer, horizontal deltas, Ctrl, fractional device
offsets, offsets where a viewport-sticky box would move (`stickyRange` probes the layout tree at
commit time), engine overlays (caret, IME, popups), discrete input still queued (hit-testing order),
`Config.NoThreadedScroll`. Tests: compositor_test.go (busy loop: frame at new offset in ~2 ms; pixel
equality with the loop's frame incl. scrollbars and a stuck sticky header; listener/nested/sticky
declines; click order; scrollbar drag; checkerboard; -race stress).
Measured (lab, perfbench amazon-search, ours, 3 runs each, base vs this change): wheel SendInput to
the presented frame containing the scroll (OnFrame, hand-instrumented) during load p50 114-143 ms ->
1-2 ms, p95 531-874 -> 109-113 ms; after quiet p50 97-98 -> 1 ms, p95 131-147 -> 2 ms (product page:
direct paint, unchanged). perfbench's own JS-observed metric is unchanged within noise (it waits for a
main-thread rAF + task); its p50 after quiet is ~10 ms higher (111 -> 125 ms, medians of 8 runs),
from the main-thread cost below.
Left, in order of value:
- Main-thread cost: on amazon results scrolling the rendering step costs ~20% more (5-7% of the
  loop's CPU): mostly `BandItemsFor` hashing the prepainted band again whenever layout produced a new
  tree (amazon relayouts continuously), plus commits (wheel-region walk, viewport-layer capture,
  ~2%). Prepaint could move to idle turns of the loop (after the frame is delivered, only when no task
  is queued, then republish the commit with the extra bands: bands are document-space, so the copy
  keeps sy/infl), or hash pre bands at most every N ms while the tree keeps changing.
- Missing bands are only rasterized by the loop, so a fling past the pre-rasterized bands shows white
  until the loop is free. Off-loop raster needs an immutable recording of the scrolling layer that does
  not reference layout boxes or the resource provider (gfx/TODO.md, layout/TODO.md); then the
  compositor can raster missing bands on workers from the last commit's recording.
  Until then, touch flings run fling raster steps on the loop (tilefling.go): low bands ahead, the
  bands on the way to the predicted offset, the commit published without a loop frame. Missing
  rows show the page's canvas colour. On 2 slow cores, the profile of those steps points at other
  packages:
  - webapi perf_render.go contentfulElement calls host.ImageFor, which re-decodes evicted JPEGs
    synchronously on every rendering step (~6% of CPU on amazon results while flinging). It should
    use the image state, without decoding.
  - gfx: low bands (1/4 scale) downsample every image at full quality: a low band of 1024 rows
    costs ~46 ms where a full band costs ~17 ms. A draft-quality mode (nearest or box filter on a
    mip) for low-scale canvases would make low bands cheap.
  - layout PaintLayers/computePlan are recomputed on each step during a fling (~5%) though only the
    offset changed. captureViewportLayer runs on each commit while touch is active (~4%).
  - Results page measured on 2 pinned cores with 2 spinners (about one free core): up to ~0.5 s of
    partly blank viewport per fling remains (vs ~0.2 s on 2 free cores).
- perfbench measures input-to-frame with JS on the main thread (rAF + task, then scrollY), so the
  compositor's frames do not show in it; see internal/perfbench/TODO.md for a presented-frame metric
  (the lab measurement for this round instrumented OnFrame instead).
- Nested scrollers (and frames) always go through the loop: needs per-scroller layers (the display
  list split per scroll container) and scroll chaining / overscroll-behavior on the compositor side.
- Keyboard scrolling stays on the loop (as in Chromium: keydown is dispatched, cancelable, first).
  Chromium does scroll on the compositor after an uncanceled keydown; we could hand the loop's
  computed delta to the compositor only when the loop is about to be busy, but it is the loop anyway.
- Sticky: the compositor does not position sticky boxes; it declines outside the range where none
  moves. Exporting sticky constraints from layout (layout/TODO.md) would let it model them (Chromium's
  sticky position constraints on the compositor).
- When scroll snapping, smooth user scrolling, scroll anchoring or scroll-driven animations land, the
  commit must decline (set `noFast`) or model them; overscroll-behavior on the root is ignored (no
  rubber-banding either way).
- DONE (compositor round 2, see "Quiet pages and scroll blit" below): wheel regions cached on
  geometry and `dom.WheelListenerGen`, non-allocating listener reads; phase 2 (scroll blit for direct
  paint).
- Wheel regions are still walked from scratch for every new layout tree (amazon results while
  loading: ~45 ms per scroll-during-load step); an incremental walk would need layout to report
  which boxes changed.
- Phase 3, scroll presentation (see "Scroll presentation" above): OnFrame variant "previous frame
  moved by dy + damage D" so ui shifts its back buffer and X11 CopyAreas the window (GraphicsExpose
  handling); the compositor knows dy exactly for its frames (prev commit offset vs new), so it is the
  natural producer once the platform side exists.


## Request from webapi (Speedometer 3 correctness check, 2026-12-23): stale frame viewport

- A frame document's geometry queries (clientWidth, getBoundingClientRect,
  getComputedStyle widths, matchMedia, ResizeObserver's first size) use
  `ds.frameW/frameH` as last set by the parent's rendering step
  (`updateFrameSizes`/`paintInFrame`). A freshly created iframe keeps the
  300x150 default until the parent renders, so script that runs in the frame
  between its load event and the next parent frame sees a 300px wide viewport.
  Browsers update the parent's layout first ("update the rendering" of the
  frame's container document is part of a layout flush of a nested
  document). Seen in Speedometer Charts-chartjs, iteration 2 (cached
  resources, no rendering between the frame's load and the first step):
  Chart.js sized its canvas 284x142 (300 - 2*8px body margin) instead of
  784x392 inside an 800px wide frame; Chromium always draws 784x392.
  Suggested fix: call `ds.syncFrameSize(0)` (engine/scrollintoview.go) at the
  start of the layout flush used for script geometry queries of a frame
  document (and before its media query evaluation), not only in
  scrollIntoView.

## Compositor: prepaint image arrivals (from the image security fixer, 2026-12-23)
When a prepaint-margin image finishes decoding later, imagebudget invalidates its tiles as before. If the compositor keeps its own copies of prepainted bands (engine/compositor.go), those copies must be dropped on that invalidation too, or a stale placeholder band can be shown while scrolling. Verify and add a test.

## Find in page (feat-browse, 2026-12-23)
engine/find.go: `Page.Find(query, FindOptions)`, `Page.StopFind(selectActive)`, `Config.OnFind`; layout/find.go does the
search (`Tree.NewTextFinder`) and paints `Tree.Highlights`. Shared-file hooks (keep them when refactoring):
`syncSelection` calls `ds.syncFind(t)` (every paint path hands the highlights to the tree there);
`selectionRects` (tiles.go) appends `t.HighlightDamage(1)` and the tile, damage and vpcache paths compare
old/new lists with `rectsChanged` (symmetric difference for long lists). Leftovers:
- Same-origin iframes are not searched (top-level document only); text in form controls (input/textarea
  values), SVG <text> and canvas is not searchable; matches crossing a shadow boundary are counted but the
  highlight covers only their end nodes (layout walks the node tree, not the flat tree).
- Re-search after DOM changes runs on every new layout tree with a changed doc.Version (debounced 150 ms,
  in the background); a page relayouting continuously keeps re-searching (bounded per step).
- Chrome's full case folding (ß = ss) and kana/width equivalences are not done (simple folding + NFD
  accent stripping only).

## Requests from ui (tab management agent, 2026-12-23)
- **Audio indicator / mute** (ui/tabaudio.go): add `Config.OnAudible func(audible bool)`, called
  (from any goroutine) when the page starts or stops producing sound (any HTMLMediaElement playing
  unmuted with volume > 0 and audio tracks, or a running AudioContext connected to its destination
  that is not suspended); and `(*Page).SetAudioMuted(bool)`, which silences all of the page's audio
  output (frames included) without changing `muted`/`volume` as seen by script (Chromium tab mute).
  The ui sets OnAudible by reflection and calls SetAudioMuted through an interface assertion, so
  both start working as soon as they exist with exactly these signatures. Please call OnAudible
  again after a navigation (false) and keep reporting while muted (the speaker icon stays, struck
  through).
- **Memory pressure**: export the check `bfMemPressure` uses (e.g. `engine.MemoryPressure() bool`);
  ui/discard.go has its own copy of the heap-vs-soft-limit part but cannot see the decoded-image
  budget (`procImageBytes`).
- **Discard / restore state**: a way to reload a document with a saved scroll position without
  script, e.g. `(*Page).NavigateRestore(url string, scrollX, scrollY float64)` reusing
  `docState.restoreScroll` (as reload/traversal do). The ui now uses `Page.Eval("scrollTo(...)")`
  after load, which does nothing with JavaScript off. Form controls are restored by the ui through
  `Page.Do` (dom SetChecked/SetSelected); text inputs are never discarded.
- **Hover card memory**: a cheap per-page memory estimate (e.g. `(*Page).MemoryEstimate() int64`:
  DOM node count × size + decoded images + layers + JS heap if tracked), for the tab hover card
  ("Memory usage: 85 MB") and to pick the largest tab first under memory pressure.

## Caret browsing and accessibility media preferences (feat-a11y, 2026-12-23)
- caretbrowse.go: `Page.SetCaretBrowsing` (F7 in the ui). The caret is the
  document selection; movement reuses editable.go with the body as host
  (`ceOwns`), `inputState.cbStrict` makes `ceVisible` skip unrendered
  leaves during a move. While on, the caret is an engine overlay
  (`overlaysActive`), so the tile cache / viewport cache are bypassed and
  each blink repaints the viewport: fine for an opt-in mode, but a caret
  layer (like the text-field caret on the compositor) would avoid it.
  `docState.caretBrowsePos()` feeds the a11y caret. Gaps: no Page
  Up/Down caret moves, no caret in iframes entered by arrow keys (only
  the focused frame), bidi visual order follows DOM order.
- mediaprefs.go: `MediaPrefs` / `Page.SetMediaPrefs` feed
  prefers-reduced-motion, prefers-reduced-transparency, prefers-contrast
  (forced colors alone gives `custom`) and forced-colors; forced colors
  mode is style.Resolver.ForcedColors (style/forced.go). The engine has
  no smooth scrolling, so reduced motion only affects pages.
- Requests to css: system color keywords in author styles resolve with the
  light/dark tables, not the forced palette (visible only in
  forced-color-adjust:none content); `css.ForcedPalette.SystemColor`
  exists for that. Layout's native form-control painting and the text
  selection highlight do not read the palette.

## Requests from platform (macOS/Windows VM test, 2026-12-23)
- DONE (platfix, 2026-12-23): macOS editing bindings. `editCommand`
  (editkeys.go) maps keys to editing commands for both conventions and
  drives `editKey` (text controls) and `ceKey` (contenteditable): ⌘ is the
  accelerator on macOS (⌘A/C/X/V/Z, ⇧⌘Z), ⌥←/→ word, ⌘←/→ line, ⌘↑/↓ text
  edges, ⌥↑/↓ paragraph, ⌥⌫/⌥⌦ word and ⌘⌫/⌘⌦ line deletion, ↑/↓ to the
  ends of a single-line field, Cocoa's Emacs keys (Ctrl+A/E/F/B/N/P/D/H/K);
  Ctrl elsewhere, plus Ctrl+Delete, Shift+Insert, Ctrl+Y. Password fields
  treat word moves/deletions as whole-line ones. The page's keymap is
  `Page.plat.keymap` (default runtime.GOOS; tests inject either).
  keyDefault's copy/select-all, ⌘↑/↓ page scrolling and the PRIMARY hook
  use `Page.accel`. New: undo/redo for text controls (diffs) and editing
  hosts (snapshots), editundo.go, with historyUndo/historyRedo
  beforeinput. Tests: editkeys_test.go.
- Open: caret browsing (caretbrowse.go) still uses the Ctrl bindings; the
  ui's Alt+←/→ (history) runs before the page, so ⌥←/→ never reach page
  fields on macOS (see ui/TODO.md); undo snapshots of editing hosts clone
  custom elements, which queues upgrades for the detached clones;
  `document.execCommand('undo'/'redo')` is not wired to the history.

## about:history / about:bookmarks (feat-browse, 2026-12-23)

- internalpages.go: history grouped by local day (paging with `before`,
  site view `host=`, per-row/day/site/selected deletes), bookmarks folder
  tree with edit/move/new folder/delete, search with folder paths,
  Netscape import (local path) and export (download folder). Actions need
  an internal-page initiator and a single-use token, as before.
- Gaps: no favicons on either page (profile.Favicons could be inlined as
  data: images).
- profile/history_pages.go adds History.DeleteVisitRanges (one journal
  rewrite for several URL/day ranges) for the history page.

## Downloads (feat-downloads, 2026-12-23)
- downloads.go: navigations whose response must be downloaded (Content-
  Disposition other than inline, non-renderable MIME types incl. Chromium's
  unsupported text types) hand their open stream to Config.Downloads
  (download.Manager.StartResponse); `<a download>` (same origin, blob: of
  the same origin, data:) and Alt+click save links; sandboxed frames
  without allow-downloads are blocked with a console error.
  downloadspage.go: about:downloads (channel actions, internalchannel.go)
  and the Downloads section of about:settings.
- Gap: a download from an iframe navigation goes through the complete-body
  fetch (50 MB DestIframe limit) instead of the stream handover.
- Done: "Clear browsing data" clears download history by time range
  (settings_sections.go clearBrowsingData: Manager.ClearHistory for all
  time, Remove per finished item otherwise).
- Gap: window.open()/target=_blank download navigations open a tab that is
  closed again (OnDownloadInEmptyTab) rather than never shown.

## Printing (print.go, printjob.go, printpdf.go)
- Leftovers: @page size with PreferCSSPageSize=false is ignored (Chromium lays out at the CSS size
  and scales to the paper); @page margin boxes and named pages; iframes print their screen-media
  layout (their own print layout is not done); window.print() does not block the script (Chromium's
  does); the PDF is not tagged (Chromium writes tagged PDFs: needs element begin/end markers from
  layout painting into gfx/pdf content streams).
- Done (fs-save): outline from h1-h6/role=heading (printoutline.go), Info Title falls back to the
  URL without scheme (as Chromium), Subject = page URL (http(s) only, no credentials/fragment),
  Lang from <html lang>, ModDate. SVG images still print as 96 ppi rasters (Chromium: vectors).
- Done (dogfood round 3): print styles start no transitions or animations (anim.Timeline
  SetSuspended around the print restyle); element scroll offsets carry over to print layout, an
  offset at a child's start staying at that child (snapped carousels: cdiscount product images
  printed blank, printscroll.go); prepareForPrint waits for loading <img> images instead of page
  idleness (BeginPrint's lazy images were not waited for in the GUI).
- Left (dogfood round 3, unreduced): zalando product pages render their gallery by script per
  breakpoint (matchMedia), so the print breakpoint's gallery is not in the DOM when print layout
  runs; booking's open date picker prints without its white background over the hero, its day grid
  collapses and the right edge clips. scroll-snap-type is not kept in computed styles (css ignored
  property), so printscroll.go treats any offset at a child's start as snapped. Clipped text
  (overflow) is still written to the PDF text layer (Chromium culls it).

## Session history menu (feat-browse, 2026-12-23)
engine/sessionhist.go: `Page.SessionHistory(fn)` (entries + current index, on the page loop) and
`Page.GoToOffset(delta)` for the back/forward button menus. histEntry has no title of its own: the
current entry uses the page title, others the profile history title (`History.TitleOf`); entries of
private profiles or pages never titled show their URL. Storing the title in histEntry on title change
would be better.

## Password manager and autofill (autofill.go) — gaps

- Saved logins and addresses work only in the top-level document; Chromium
  also fills same-origin frames of the top-level origin (we never fill any
  frame).
- dom: `:autofill` / `:-webkit-autofill` never match (dom computes
  `StateAutofill` false; see dom/TODO.md); filled fields get no highlight.
- No credit-card autofill (cc-* tokens are ignored).
- `clip-path` hiding a field is not detected by the visibility check
  (opacity, size, visibility, clip: rect() and tiny overflow-clipping
  ancestors are).
- Reauthentication on about:passwords is a click-through plus the primary
  password when set; there is no OS authentication prompt (Windows Hello,
  Touch ID, polkit).

## prefers-color-scheme and dark internal pages (feat-theme, 2026-12-23)
- `Config.PrefersDark` / `Page.SetPrefersDark` (colorscheme.go):
  prefers-color-scheme for every document of the page, re-evaluated live
  (matchMedia change events fire from the next rendering update); forced
  dark mode also reports dark. bfcache entries remember the value.
- webapi's matchMedia now starts from the host's media environment
  (`webapi.MediaEnvHost`, implemented by engine's host) instead of a bare
  MediaEnv, so every media feature the engine knows reaches matchMedia.
- `<meta name=color-scheme>` is applied by style (metascheme.go) as a
  zero-specificity `:root{color-scheme:…}` author rule, so
  getComputedStyle(:root).colorScheme reports the meta value where
  Chromium reports "normal" (Chromium keeps the meta as a document-level
  fallback). Used colours match; only that computed value differs.
- Internal pages (internaldark.go): `color-scheme: light dark` plus dark
  overrides of their own CSS. New internal page CSS should get matching
  `:root …` rules in internalDarkCSS.
- The compositor's viewport scrollbar repaint calls layout's exported
  painters (dark scrollbars), so it no longer has its own copy.
- `Config.ClassicScrollbars` (layout.Viewport.ClassicScrollbars), for the
  oracle's `scrollbars` cases.

## PDF viewer (pdfview.go, feat-pdfview, 2026-12-23)
- `<embed>`/`<object>` PDFs get a nested browsing context with the viewer,
  but layout does not paint or hit-test replEmbed frames yet and treats
  `<object>` as a container (layout/TODO.md); until then they show a white
  box (embed) or the fallback content (object).
- Navigation bodies are capped by netload's 50 MiB limit; larger PDFs are
  truncated (pdfread's recovery shows what it can). A streamed viewer
  (linearized/range requests) would lift that.
- Select All (Ctrl+A) in the viewer also selects the outline sidebar
  (selectAll and selectedText ignore user-select: none); copying then
  starts with the outline titles.
- Print: the viewer prints through the ordinary print path (print CSS
  gives each page its sheet; canvases rendered synchronously at 2 device
  px per CSS px). Sending the original PDF to the printer when no page
  range/scale is set would be faster and lossless.
- Forms (AcroForm fields) are shown through their appearance streams
  only; they are not editable. No annotation popups or comments sidebar.

## Media playback (media pipeline agent, 2026-12-23)
engine/media.go, engine/media_audio.go: webHost implements webapi.MediaHost (OpenAudio through
platform.OpenAudioOrSilent, wrapped per page) and webapi.StickyActivationHost (docState.stickyActivation,
set by notifyActivation); provider implements layout.MediaProvider (frames, intrinsic size, paint
signature, default controls/captions from media/controls). Clicks on media controls are handled after
the click dispatch (input.go click → mediaClick); keyboard shortcuts in keyDefault (mediaKey: Space/k,
arrows, j/l, Home/End, m, f, c, <, >) for a focused media element or, when nothing is focused, the
element whose controls were used last (dom does not make `<video controls>` focusable yet: dom/TODO.md).
- Done for ui (tab audio): `Config.OnAudible func(bool)` (non-silent samples written by any of the
  page's streams, media and Web Audio alike, 2 s hold-off) and `(*Page).SetAudioMuted(bool)` (the
  wrapper writes silence; script-visible state unchanged). Audible is not forced to false at
  navigation; the hold-off reports it within 2 s once the old document's streams stop.
- Per frame, only the video's item repaints (its volatile signature changes); the frame rate drives
  `p.dirty` (MediaFrameChanged). Leftover: frames are scheduled by the webapi media timer (Update at
  the next frame due time), not aligned to the platform vsync.
- Video repaint cost (mh-android, 2026-12-24; m.youtube.com on the Android emulator, ~3-4 fps
  presented): a frame costs ~115 ms of loop CPU plus stripe painting at the phone's 2.6x scale;
  decoding is cheap (the frame path is under 1%). The fix is video as its own composited layer
  (on Android its own hardware layer: in progress, after the release), so a frame does not
  repaint the bands and layers it touches. Done meanwhile: frames converted at the painted size
  when enlarged (media/pipeline), and rectangle clip paths (this engine's dirty-region clip in
  paintRegions, SVG viewports) clipped by row bands instead of masks (gfx clipRectAA), which also
  keeps clips nested in them mask-free. Tried and dropped as video-specific: a per-document cache
  of curved clip coverage across repaints (it hit on every video frame, but pays off only while
  something repaints inside the same rounded clip every frame). Seen once, not reproduced: images around the video (a 640x480 thumbnail, a 130x130 image in
  a scaled, blurred layer) rescaled by the bilinear shader on every frame, ~13% of the CPU, in a
  transient page state; in the steady state the scaled-image cache hits.
- Controls auto-hide while playing follows hover only (no 3 s idle timeout yet); no drag on the
  seek bar/volume slider (click-to-position only); no context menu entries (loop, PiP, download).

## Accessibility tree (engine/a11y.go, a11y/axtree, feat-a11y, 2026-12-23)
Built only while a Mirror is attached (`Page.SetAccessibility`). Coverage
against Chromium (`go run ./cmd/oracle -a11y`): roles of semantic nodes
99.7%, role+name 99.4%, generic containers 97.5% (42 extra), StaticText 99.9%
over the 712 oracle pages. Known differences: `<object>` without plugin is
EmbeddedObject (Chromium PluginObject), video error names ("Unable to play
media."), a few inline-block/flex-item generic inclusion rules, iframes
created by document.write. Gaps: `Env.PageFocused` is always true (the ui
knows whether the chrome or the page has the keyboard; a
`Page.SetPageFocused`/`FocusFromChrome(dir)` would let the page tree emit
focus exactly when it gets the keyboard, requested by ui/TODO.md); no
text attributes (bold, font, spelling) in the model; caret browsing does
not enter iframes.

## Paint gap: stationary frames, frame signatures, clustered damage (paintgap agent, 2026-12-23)
Done (vpcache.go). A tiled frame at the same scroll offset as the last one used to be composited from
every band plus a full repaint of the viewport layer, even when nothing visible changed (guardian and
spiegel: a fixed Sourcepoint consent iframe repainted at ~21 fps because an offscreen infinite CSS
animation kept the loop rendering). Now `recompositeStationary` keeps the last tiled frame (`vpCache`)
and repaints in place only the device rects of the bands about to be repainted (`bandDamage`) and of
the viewport-layer items that changed: a diff of `Tree.ViewportItems` (recomputed only when
`Tree.ViewportGen` changes, which RestylePaint patches of scrolling-layer boxes leave alone),
`ViewportVolatile` signatures, the animation rect and selection changes. A frame with no change
paints nothing. It falls back to the old path when there is no previous frame, on scroll, resize, dpr,
loadGen, engine overlays, NoTileCache, damage over 60% of the frame, or a change touching a
blur/drop-shadow group. Frame elements have volatile signatures now (`layout.FrameStateProvider`,
`provider.FrameState`): the child document's layout-tree generations (Version, resGen, sheetGen,
imgGen, fontGen, loadGen), scroll offsets, render blocking, its own volatile items (form controls,
inline SVG, nested frames, recursively) and `docState.paintGen` (bumped by renderStep for a nested
document's animated images and SMIL); 0 (always repaint) while it has a caret, a selection, find
highlights, engine overlays, decoded images not laid out yet, or a canvas/media item. Toggles:
`stationaryFrames`, `clusterDamage`. Tests: vpcache_test.go (dpr 1 and 2; every step pixel-equal
with a direct paint, including frame checkbox, frame element scroll and a fixed-box animation;
mutation-checked: dropping a signature input or the ViewportGen bump fails it).
- Compositor hook (compositor.go, the threadscroll agent's file; small, please review):
  `commitCompositor` captured the viewport layer again on every non-scroll-only tiled frame (~14 ms
  per frame on guardian, the whole remaining paint there). It keeps the capture when `vpCache.vpSame`
  says the frame was recomposited in place with no viewport-layer change inside the frame and the
  capture belongs to the previous tiled frame (`vlCache.seen`), with no viewport-sticky boxes.
  TestStationaryFramesKeepCompositorCapture checks that a header change is captured again and that
  a compositor frame still equals the loop's frame.
- Direct damage paint (damage.go `paintDevRects`): far-apart damage rects are painted as up to 3
  clusters (`clusterRects`) instead of one paint clipped to their union. Effect layers are sized by
  the clip's bounding box, so a ticker at the bottom and a spinner at the top composited every layer
  over the space between them (stripe: ~126K px of damage, layers over ~1.75M px per frame). Pixel
  equality of separate painting: gfx/clipinside_test.go.
Measured (lab, perfbench, load step, ours, medians of 3; base = same tree with the toggles off; the
host was shared with fuzzers, load 5-17): guardian quiet 30 s cap -> 2.5 s (Chromium 0.8 s), main
CPU 18.8 -> 2.1 s, paint 19.2 -> 1.0 s; spiegel cap -> cap (idle 582 -> 276 ms/s, threshold 250),
main 18.1 -> 9.8 s, paint 16.6 -> 7.0 s; stripe paint 23.0 -> 13.9 s, main 17.7 -> 15.4 s; discord
paint 26.7 -> 14.2 s, process CPU 47.4 -> 33.9 s (gfx: tall stretched images now use the scaled
cache; opaque source-over runs are copied).
Left, in order of value:
- DONE (compositor round 2, see "Quiet pages and scroll blit" below): the per-frame wheel regions,
  ViewportItems / ViewportVolatile scans and present diff of unchanged frames. Left: rendering
  observers (webapi); ticking offscreen animations whose effect cannot be seen at a low rate (as
  Blink throttles them) would remove the frames altogether.
- discord: a JS rAF mutates the DOM inside blur groups every frame, so paintDamaged declines
  (fragile union ~ the viewport) and the whole frame is repainted. Blur groups could be repainted as
  their damage grown by the blur radius instead of declining. JS itself is ~11 s of the 30 s.
- stripe: no layer split (direct path); each frame still repaints ~126K px from a JS rAF and a CSS
  spinner; `groupBounds` (layout/paint.go) is recomputed per paint (2.5 s): a memo across paints
  keyed by display list generation and device transform would remove it.

## Allocation (gcgap, 2026-12-23)

- Done: band images replaced by own() after being published to the
  compositor are retired and reused once the compositor can no longer
  read them (tileCache.retired, compositor.using/releasedLocked); every
  repaint of a published band allocated a fresh band image (ikea: ~0.8
  GB per run, 0.15 GB on amazon-search).
- Seen while measuring (not from this change: also without it, and on
  the tree before the gcgap edits): mdn-array's "click" step now fails
  with "no frame within 10s" in perfbench (it passed earlier today with
  p50 31 ms); probably the in-progress present/damage changes in
  compositor.go.

## Quiet pages and scroll blit (compositor round 2, 2026-12-23)
Spiegel is not an inner-scroller page: while the Sourcepoint message is open, `html.sp-message-open`
makes `<body>` position:fixed (32952 px tall) under an overflow:hidden root, so the document cannot
scroll at all (Chromium neither) and all ~12K items sit under the fixed spatial node, i.e. in the
viewport layer. No root-scroller promotion applies there; what made every frame expensive was
per-frame work that does not depend on that classification:
- compositor.go: a commit checks "not scrollable" (root overflow hidden or no scroll range) before
  the wheel regions, so such pages never walk their boxes. `wheelInfo` caches the regions on the tree,
  `Tree.GeometryGen` (paint-only RestylePaint patches such as offscreen animations keep it),
  `dom.WheelListenerGen`, the frame count and (at most every 250 ms) the element scroll generation,
  with a 1 s safety refresh; listener reads use `Node.ListenersIfAny` (no rare data allocation).
- layout damage.go: ViewItems / ViewportItems are memoized and brought up to date with the items
  patched since (layout/TODO.md "Paint-side memos"); volatile items are indexed.
- present: the partial paint paths (vpcache.go recompositeStationary, damage.go paintDamaged) record
  the device rectangle they changed (`Page.frameDmg`); when the previously delivered frame was the
  loop's last painted one (`compositor.prevLoop`, `prevSeq` = `Page.paintSeq`), present diffs only
  inside it (nothing for an unchanged frame). Compositor frames and loop frames replaced by one
  clear `prevLoop`. TestPartialPresent / TestPartialPresentAfterCompositorFrames apply the dirty
  rectangles to a mirror like the ui and require it to equal the frame (mutation-checked).
- Phase 2, scroll blit (damage.go `scrollBlit`): a direct frame scrolled vertically by a whole
  number of device rows (less than 60% of the frame, whole device offset) is shifted in place
  (`shiftRows`) and only the exposed rows plus what differs between the ViewItems summaries of both
  offsets are repainted: fixed and viewport-sticky content, the viewport scrollbar strips, fixed
  backgrounds (their hashes mix in the offset) and content changes. Groups with blur/drop-shadow in
  view decline (not shift-invariant at the frame edges). `recordDirect` now describes frames painted
  while scrolling too. Damage rectangles of a blit are added with `addLoose` (no bounding-box merge of
  the header, the exposed strip and the scrollbar strip); paintDevRects whitens per cluster, so
  clusters may overlap. TestScrollBlit compares every frame with a full paint (classic and overlay
  scrollbars, DPR 1 and 2, fixed background, sticky, blur; mutation-checked).
- Root-scroller promotion (an inner scroller filling the viewport treated as the document scroller,
  Chromium's implicit root scroller) is not done: none of the measured pages needs it. It needs layout
  to split the display list around that scroller's scroll node (an underlay for what paints below its
  content, its content in bands of its own scroll space, the rest on top), the tile cache to composite
  three layers, and the compositor to scroll an element (scroll events, its own scrollbar model and
  sticky range).
Measured (perfbench, 3 runs, medians; base rerun / new): guardian quiet 1375 -> 1176 ms, idle
151 -> 78 ms/s; spiegel idle 164 -> 95 ms/s; amazon-search scroll during load p50/p95 81/269 ->
70/248 ms, product-step ViewItems 365 -> 75 ms (pprof). stripe and discord stay busy (their
own animations), unchanged.

### Threaded scrolling fallbacks, smooth scrolling (same round, dogfood round 3)
- Why social and shopping sites scroll on the loop: every frame is painted directly (no tile cache,
  so no commit: the compositor declines with "no commit"). Debug builds on bsky, mastodon, tumblr:
  bsky: full-viewport transparent fixed portal containers and bordered fixed columns painted below
  positioned feed content (hoistable overlap) — fixed: layout boxInkParts models boxes that paint at
  most a border (TestHoistBorderOnly, TestHoistBorderOnlyFixed). mastodon: a blur filter
  (content-warning conceal); tumblr: drop-shadow filters — still a fallback (below).
- Fallback reasons are now counted: tileStats.fallback, layout Tree.SplitFailure, public
  Doc.ScrollStats (tiled/direct frames, fallback reasons, declined wheel reasons, checkerboard
  frames, animations); perfbench writes a `scroll-stats:` line to each ours run's stderr log.
- Smooth wheel scrolling on the compositor (scrollAnim, Chromium's curve and inverse-delta
  duration, retargeting keeps the speed; Config.NoSmoothScroll, prefers-reduced-motion; deltas
  under 40 px jump). Left: wheel scrolls the loop makes itself (declined wheel events, nested
  scrollers) still jump; scrollTo/scrollBy/scrollIntoView({behavior:'smooth'}) are instant
  (webapi/scrollintoview.go; an engine smooth-scroll entry point driving the same scrollAnim
  from the loop would serve both: wanted); the platform backends do not say whether a wheel
  delta is precise (touchpad) — the 40 px threshold stands in (ptypes.WheelEvent needs a
  Precise flag: platform TODO).
- Checkerboarding on fast threaded scrolls: bands ahead now grow with the scroll speed
  (prepaintAhead: what 0.4 s of the scroll covers, up to 12 bands; at least 2 prepainted per
  frame while fast). Not measured on booking/decathlon/zalando yet.
- DONE (first step): blur and drop-shadow groups that paint nothing visible (hidden content,
  transparent boxes, a 0x0 SVG, content offscreen at negative coordinates: cnn's hidden blurred
  div, the verge's filter SVG) no longer turn the tile cache off (layout inertFilterGroup;
  TestInertFilterGroups, TestInertFiltersKeepTiles).
- LEFT: bsky still falls back: a fixed column whose border lies under opaque feed content painted
  after it — a real overlap that two layers cannot express (Chromium promotes the overlapping
  content to a third composited layer). A "scrolling content above the viewport layer" third layer
  (bands for it, composited over the viewport layer) would cover it.
- LEFT: page goes white while the compositor scrolls during a long script (cnn, dogfood news #3):
  the compositor only has the bands the loop rasterized (prepaint ahead plus visible), and nothing
  rasterizes while the loop runs a script. Chromium rasterizes on raster threads from the
  committed display list. Here that needs an immutable display list snapshot per commit (the loop
  patches the display list in place: RestylePaint) so that a raster goroutine can paint missing
  bands; cheaper steps: keep prepainting further ahead while idle (no rendering step is scheduled
  for prepaint alone today), or a low-resolution whole-document band set shown stretched.
- LEFT, the big one: visible blur and drop-shadow in the scrolling layer turn the tile cache off for
  the whole page (layout scrollLayerWhy). Bands cannot hold them because the painter bounds a filter
  group's layer by the canvas clip (band or viewport), so a blur near the band edge misses what is
  beyond it — and the full-viewport reference paint has the same viewport-edge dependence (which
  is why direct damage treats them as fragile). Plan: paint filter groups viewport-independently
  (layer = the group's ink grown by the filter margin, clipped by the group's own clip chain only,
  capped in area; layout paint.go push/groupBounds + gfx layers larger than the target), after
  which bands may hold them (paint bands whose rows meet such a group with the group's full
  extent) and damage tracking no longer needs the fragile rule. Chromium composites the filtered
  element as its own layer; the same effect, with rasterization in bands.
  DONE (compositor3, below): layout/isolate.go.

### Compositor round 3 (compositor3, 2026-12-23)
- Filtered groups as layers: visible blur/drop-shadow groups (bounded extent <= 1.5M CSS px^2, no
  canvas/backdrop/unbounded items inside) are painted isolated (layout/isolate.go: the group's whole
  document extent offscreen, independent of the canvas clip, cached translation-invariantly), so
  bands hold them and the split no longer fails ("blur filter"/"drop-shadow filter" gone on
  mastodon, tumblr, verge, cnn). blur(0) no longer counts as a blur (mastodon). tileCache grows
  invalidations by isolated extents. Tests: TestFilteredLayersTiled/Compositor, TestInertFilterGroups.
- Viewport-layer groups with filters/masks may be hoisted (only non-source-over blends refuse);
  hoistable is tighter (hoistMargins per item kind, scrollbar strips only where bars show, filter
  reach of enclosing groups, row buckets instead of a 4096-rect cap). TestHoistNearMisses.
- backdrop-filter in the viewport layer (layout/vpbackdrop.go): top-level fixed backdrop groups keep
  the split; the compositor captures the viewport layer in segments and applies each backdrop over
  the composed frame (compCommit.segs, layout.ApplyBackdrop); vpcache recomposites whole when damage
  touches a backdrop box. TestBackdropTiled/Compositor. Backdrops inside the scrolling layer or
  nested still fall back ("backdrop-filter": guardian's consent dialog).
- Nested scrollers make wheel regions only when vertically scrollable or overscroll-contain
  (TestCompositorHorizontalScroller); the viewport scrollbar is verified in separate strips so
  overlay bars over fixed headers no longer decline (TestCompositorBarOverFixedHeader).
- No white: commits carry stale bands (earlier tree/scroll state) shown where no current band exists
  (ScrollStats.Stale); an idle page prepaints prepaintIdleAhead bands ahead, a few per step,
  wantsFrame asking for steps while tc.more (bounded by maxPrepaintSteps per scroll/content
  change). TestCompositorBusyNoWhite. Low-res fill and off-thread raster from an immutable
  display-list snapshot: not done.
- Wheel-to-present latency metric per burst (ScrollStats.Latency, perfbench scroll-stats line).
  Note: perfbench's own "scroll" number (wheel -> rAF+timeout in the page) is ~2 frames on the
  threaded path (ikea already showed 33 ms before): it measures the loop catching up, not the
  presented frame.
- Tiled frames with a focused text field / caret no longer recomposite whole: recompositeStationary
  bounds engine overlays with overlayBounds (overlaydmg.go) like the direct path (TestOverlayDamage
  runs both modes).
- LEFT: real overlaps need a "layers in paint order" model (fixed content painted below later
  scrolling content: bsky's fixed column border under the z0 feed container, cdiscount's sticky
  banner under the z910 header, decathlon's sticky header links under header__container z1,
  verge's fixed iframe under a z10 card, tumblr's fixed nav under the drop-shadow reach of sticky
  avatars, mastodon's absolute column header under the search input). Plan: swept overlap
  (viewport item rect x [y0, y1+scroll range]) to partition the list into alternating S/V layers,
  transparent bands per extra S layer, composited in order.
- DONE: compositor offsets are restricted to where hoisting holds (layout Tree.HoistRange: viewport
  items swept over the scroll range; declines count as "sticky range"). TestCompositorHoistRange.
- paintTiled backs off tiled frames after an offset-dependent overlap (tileCache.hoist: 600 ms,
  doubling up to 4.8 s while tiled frames do not last 2 s): flipping between tiled and direct
  mid-scroll repainted every band and recaptured the viewport layer (cdiscount scroll p50 16 -> 33
  ms without it). TestTileCacheHoistedFixed checks the backoff.
- Measured (perfbench on a lab host, 3 runs, wheel-to-present p50/p95 ms from scroll-stats; base -> new):
  mastodon 17/54 -> 3/3, ikea 33/60 -> 2/3, cnn 20/41 -> 5/39, bing 16/73 -> 2/73 (loop-handled
  first wheels), amazon-search results scroll 1/26 -> 1/2; still on the loop (real overlaps):
  bsky 17/27 -> 17/25, cdiscount 16/103 -> 16/92, tumblr 30/44 -> 31-41/44-68, verge 36/119 ->
  41/120-200 (noisy, tree moved between runs); guardian/decathlon: perfbench cannot scroll them.
- DONE (round 4): cnn/amazon/bing "fractional scroll offset" frames (scrollTo with fractions) paint direct.

### Compositor round 4 (comp4, 2026-12-23)
- Layers in paint order (layout PaintLayers, complayers.go): the tile cache keeps an ordered list of
  scrolling and viewport layers (greedy overlap, viewport rects swept over the scroll range, at most
  16 layers). Bands are keyed per scrolling layer (bandKey: layer<<24|band); upper scrolling layers
  are transparent (bands holding no item of the layer share an empty image), composited
  source-over with gfx's rounding (overRow). Viewport layers are captured one by one for the
  compositor (compCommit.layers). The old hoist backoff (tileCache.hoist) and the compositor's
  HoistRange are gone: the plan covers the whole scroll range, else a few viewports around the
  offset (aligned to the viewport height), else layout HoistRange's range, else the offset alone;
  the compositor keeps to the plan's range (tileCache.planLo/Hi). TestComposeLayersRandomOffsets
  (DPR 1/2, two pages, random offsets, tile + commit frames vs a direct paint), TestOverRow,
  TestTileLayersRestrictedRange.
- Backdrop-filter inside scrolling content (guardian's caption overlays): top-level scrolling
  backdrop groups go into layers above what they overlap; the backdrops are applied over the
  layers below before compositing their layer (also by the compositor, moved with the scroll).
- Fractional offsets: renderStep paints at the offset snapped to whole device pixels (hit testing and
  script keep the exact one); a compositor wheel from a fractional offset lands on the nearest
  device pixel instead of declining. TestCompositorFractionalOffset.
- Viewport horizontal scrollbar: captured with the viewport layer (it does not depend on the
  vertical offset) instead of declining "scrollbar". TestCompositorHorizontalBar.
- Low-resolution fill (lowres.go): an idle page paints 1/4-scale bands of the whole document (16 MB
  budget), shown scaled up where neither a current nor a stale band exists. TestCompositorLowResFill.
- Quiet-page trim (tiletrim.go): no tiled frame for 30 s trims the bands to the viewport plus the
  prepaint margin in every layer (hidden pages already drop everything in SetVisible) and republishes
  the commit. TestTileTrimQuiet. Timers hold the page weakly (TestClosedPagesAreFreed caught it).
- Animated images of scrolling content no longer recapture the viewport layer (vpcache vpSame,
  layout ViewportImagesIn). A viewport layer that keeps changing (a stationary frame repainted
  viewport content, or a new display list once the page has loaded) and whose capture takes over
  4 ms is captured at most every 250 ms while no wheel event came for 1 s; the commits in between
  decline with "viewport layer animating". tumblr's animated fixed content made every frame
  recapture the fixed layers, so its load never went quiet. (Without the wheel condition the verge
  lost the compositor: 9-14 of 20 wheels on the loop, p50 6-75.) TestViewportLayerChurn, TestAnimatedImageKeepsCompositorCapture.
- Measured (perfbench on a lab host, 3 runs, wheel-to-present p50/p95 ms from scroll-stats, base ->
  new): bsky 16-17/21-30 -> 4/29-37 (the compositor takes 15-16 of 20 wheels, was 0); verge
  51-95/146-236 -> 3/82-109 (16 of 20, was 0-2); cnn 5-6/43-60 -> 5-6/47-75 (fractional fallbacks
  62-67 -> 0); bing 2/73 -> 2/65 (no declines); mastodon 3-5/4-9 -> 3/3-4; ikea 3-19/61-109 ->
  2-3/4-9; guardian fallback "backdrop-filter" -> none (perfbench cannot scroll guardian).
  Unchanged: cdiscount 16-28/91-116 -> 17-23/98-184 (now tiled, but its viewport layer animates and
  the bar capture still declines in a corner case); tumblr 27-34/42-69 -> 32-42/45-67 (now tiled;
  its main column is a nested scroller, so wheels are declined as "region").
  Fixed amazon-search regression ("scroll results during load", 15 wheels: 11 declined "sticky
  range", p50 31-43, after the first cut). Amazon's sticky bar is painted before the multiply-blended
  product images, so the plan failed over the whole range and fell back to point ranges. Now
  mix-blend-mode groups that must go above fixed content get blend layers (layout
  PaintLayer.Blend, as Chromium composites such a group): bands painted with the groups isolated,
  composited with the blend mode (blendRows) on the loop and on the compositor. Remeasured with the
  churn limiter's wheel condition: amazon-search during load 3 of 15 on the loop, p50 3-4, p95 69-149
  (base 3 of 15, p50 2-5, p95 62-158); bsky 4/30-31; verge 3/83-90.
- LEFT: off-main-thread raster from an immutable display-list snapshot (the loop patches the display
  list in place: RestylePaint); loop frames with several scrolling layers could composite the
  viewport layers from the compositor's captures instead of repainting them (tumblr); a churning
  viewport layer could be recaptured in part (damage) instead of whole; nested backdrop groups and
  nested non-source-over blends (inside a group above fixed content) still fall back; perfbench
  cannot scroll guardian.


## about:passwords / about:addresses: move to the privileged internal-page channel
- These pages (internalpages_passwords.go) still perform actions through POSTed forms carrying a
  single-use token (`newActionToken`/`consumeActionToken`) plus an internal-initiator check. When the
  privileged internal-page channel that replaces token URLs lands (engine/SECURITY.md), port their
  actions (setup-pp, plaintext, unlock, protect-plain, retry, reveal, export, import, edit/delete,
  address edits) to it and drop the tokens here. Keep: secrets never in URLs or history, reveal and
  export behind the primary password when one is set.

## Internal page channel (featfix-pages, 2026-12-23)
- internalchannel.go: about:history/bookmarks/settings/downloads act
  through an in-document channel (form submissions and data-apply="change"
  controls handled by the engine, DOM morphed in place; toasts, modal
  dialogs, data-guard input protection). No action URLs or tokens remain
  on these pages.
- Left for the security-fix agent: about:passwords and about:addresses
  (and the "Autofill and passwords" settings section, which still has a
  Save button: add data-apply="change" to its form and drop the button)
  still use token POST navigations; adopting the channel = an entry in
  channelPages + viewKeys, forms without token inputs (engine/SECURITY.md).
- "Clear browsing data": the HTTP cache and HSTS have no per-entry times
  exposed by netload, so they are cleared entirely for every time range;
  site storage has no modification times (profile), so a ranged clear
  deletes the storage of sites that set a cookie or were visited in the
  range. netload/profile could expose entry times for exact ranges.
- The browser does not remember the dialog's last time range and kinds
  (Chromium keeps them in prefs): would need profile.Prefs fields.
- Rows removed by an action lose focus (the focused Remove button goes
  away); Chromium moves focus to the next row.
- downloadspage.go: while moving the actions to the channel, the "show"
  case of downloadAction was rewritten from the downloads agent's
  showFolderWait/showFolderFallback version (same logic, now returning
  (msg, warn, confirm)); downloads agent: please re-check it.

## From layout (dogfix3-layout, 2026-12-23): backdrop-filter

- layout paints backdrop-filter (layout/backdrop.go) by filtering the
  canvas target under the element at its push. That is only correct when
  what lies below was painted into the same target in the same pass:
  Tree.ScrollLayerSplit(In) is now false for any display list with a
  backdrop-filter element (no tile/band caching, no viewport-layer
  hoisting), and layout.ViewItems widens the damage rect of every item
  painted under such an element to the element's whole border box. A
  compositor that caches fixed/sticky content as a separate layer
  (vpcache, compositor.go) must not composite a backdrop-filter element
  from a cache over freshly scrolled content: it has to repaint it over
  the current frame (or fall back like the split does). YouTube's
  masthead and x.com's sticky header take this path on every scroll.

## React scheduler / MessageChannel freezes (dogfix3-freeze, 2026-12-23)

- Fixed: mutations of disconnected nodes (React's render phase builds the
  new tree off-document in 5 ms slices yielded through MessageChannel) no
  longer dirty the page: rendering steps and the layout cache compare
  docState.renderVer() (connected mutation records + element state
  changes + unrecorded bumps) instead of doc.Version. tumblr post open:
  45 slices each followed by a 50-60 ms full rendering step (style walk,
  relayout prepareReuse, paint) are gone; frame after the URL change 5.1-5.7 s
  -> 3.9-4.6 s (lab host). Tests: TestDetachedDOMNoRenderSteps,
  TestMessageLoopStillRenders (schedyield_test.go).
- Left, plain JS volume (no scheduling fix helps): tumblr ~1.9 s of React
  render/commit in posted-message tasks plus ~1 s of memory-accounting walk
  (js/TODO.md); twitch Back: one 7.4-7.9 s popstate handler (synchronous
  React route render) of which ~2.2 s is the memory walk; youtube watch/Back:
  2-4 s rendering steps = rAF callbacks (Polymer, ~3 s JS) + a full direct
  repaint with blur filters (~2 s, layout applyFilters/GaussianBlur).
- A rendering step with real changes still costs 10-60 ms on these pages
  (layout prepareReuse walks the whole tree calling Style; svg.Render
  rebuilds svg.cachedAuthorIndex per inline SVG paint, 0.5 s of the tumblr
  post window): see layout/svg owners.

## Typing over costly backgrounds (dogfix3-freeze, 2026-12-23)

- Done: damage-tracked direct frames no longer repaint the whole viewport
  while a text field, editing host or caret-browsing caret is shown
  (overlaydmg.go). netflix.com/fr email field: raster CPU while typing
  94.6 s -> 1.8 s per 60 keys, in-page key->frame median 94 -> 54 ms; the
  rest is the site's React input handlers (~32 ms/key in js vm.run1) and
  requestIdleCallback work.
- Select popups and spelling markers inside editing hosts still repaint
  whole direct frames (overlayBounds declines); bound them too.
- Tiled path: vpcache.go recompositeStationary and compositor.go still
  decline while ds.overlaysActive() (each frame copies the visible bands
  and repaints the viewport layer). overlayBounds/overlayState could let
  them repaint only the overlay rectangles (compositor owner).
- spotify.com search typing (155-400 ms/key) is mostly JS (55%), style
  recalc with :has() (16%) and GC (16-21%); no paint problem.

## Blocking wheel listeners and rAF-heavy pages (dogfix3-freeze, 2026-12-23)

- Done: a blocking wheel event (non-passive listener) the page does not
  cancel is scrolled by the compositor as soon as the loop dispatched it
  (compositor.ackedWheel, Chromium's ack-then-compositor-scroll), instead
  of the loop scrolling and painting after its next rendering step (which
  runs the page's rAF callbacks first). The rest of that scroll sequence
  (wheel events within wheelLatch = 500 ms of the previous one) is
  dispatched non-cancelable and scrolled by the compositor at once, as
  Chromium's wheel latching does. Commits with a window/document-level
  blocking listener now carry bands and regions (compCommit.blocking).
  Probe page (150 ms rAF + passive:false window listener, a lab host): wheel ->
  frame p50 303 ms -> 150 ms (ack only) -> 22 ms (with latching; the first
  notch of a burst still waits for the running task). Tests:
  TestCompositorBlockingListenerAck.
- Left: latched events over a nested scroller still go through the loop
  (dispatched cancelable; Chromium keeps the sequence latched to the root
  scroller there). Wheel events over an element-level blocking listener
  inside a nested scroller go through the loop as before.
- Left, JS volume: bing.com's settled-scroll jank is the MSN feed's FAST
  element rendering that scrolling triggers (custom element
  connectedCallbacks: one cs-carousel 3.7 s, cs-content-card 2.3 s/40
  calls, inside FAST's rAF update queue: 8.4 s of rAF callbacks in 13
  calls during a 25-notch burst; 181 rAF callbacks in 15 s, i.e. we do not
  run rAF more often than Chromium). Profile: js vm.run1, polymorphic
  property ICs, dictionary lookups (js owner). The first notch of each
  burst waits behind that work.
- Left, the bigger bing.com cause: its frames never use the tile cache,
  so there is no compositor commit at all (every wheel declines "no
  commit" and waits for the loop: ack and latching cannot help). Fallback
  reasons on the settled home page: "fixed content overlapped by
  scrolling content" (37), "no layer split" (30), "fixed content with a
  filter, mask or blend mode below scrolling content" (6) per run
  (layout/bands.go split; layout + compositor owners).

## From HWCODEC (seat 10, 2026-12-23): decoded video surfaces in the image budget
- `media/codec/video/hw` charges every decoded frame from an OS/hardware decoder to an accountant
  (default: its own 1 GiB process budget, 256 MiB on 32-bit). To count video surfaces in the engine's
  process-wide decoded-image budget, call `hw.SetAccountant(a)` at start-up with an adapter over
  engine/imagebudget.go implementing `Charge(n int64) bool` / `Refund(n int64)` (see hw/frame.go).

## srcset selection (dogfix3, images.go chooseImageSource)
- Done: with width descriptors the src is not a candidate; srcset
  descriptors are validated (w or x, h only with w); the chosen
  candidate's density divides the natural size (layout through
  resource.ImageDensityProvider, naturalWidth through
  webapi.ImageDensityHost). Gaps: `sizes` lengths are px/vw/em/rem only
  (no calc(), no sizes=auto for lazy images: falls back to 100vw); the
  pick is "smallest density >= DPR" (no preference for an already cached
  larger candidate); an image over the decode budget reports
  naturalWidth 0 although its header size is known.

## Camera, microphone, display capture and WebRTC wiring (PERM-UI, seat 14, 2026-12-23)

Files: permissions.go (types, stored decisions, embargo), permpolicy.go (Permissions Policy),
capture.go (webapi.CaptureHost, prompt flow, capture registry, StopCapture), tabcapture.go ("this
tab" source and built-in platform-capture adapters), rtc.go (webapi.RTCHost, network policy,
about:settings section "media"). Policy: engine/SECURITY.md "WebRTC, capture and permissions".

Hooks added in files owned by others (one line each, commented with the PERM-UI file name):
- page.go: `Config.OnPermissionRequest`, `Config.OnCaptureState` (contract b.6); the
  `capt pageCapture` field of Page; `p.captureClose()` in `Close`; `defer p.captureVisible(visible)`
  in `SetVisible`.
- doc.go: `ds.p.captureDocGone(ds)` in `destroy`; `ds.notePermissionsPolicy(resp.Header)` in
  `loadResponse`.
- bfcache.go: `p.captureBFBlockers(d)` in `bfBlockers` (live capture or pending prompt).

Requests:
- settings_sections.go `clearBrowsingData`: when "cookies and other site data" is cleared (all
  time or a range), call `ResetMediaDeviceIDs(prof.Prefs())` (device ids must rotate with site
  data, design b' 7); clearing a site's data could also call `ClearMediaPermissions(ps, origin)`.
- webHost must not implement webapi.ActivationConsumer: `RequestDisplayCapture` checks and
  consumes the activation itself (if it is ever implemented, drop the check in capture.go).
- Open (PERM-UI): the "Allow this time" grant used by the ICE address policy (`grantTops`) lasts
  for the page, not the document; tab audio for display capture is not captured (ShareAudio is
  ignored); tab capture renders nothing while the tab is hidden (muted); the built-in sources in
  tabcapture.go are placeholders until WEB-MEDIA's capture adapters register with
  `SetCaptureSources`; `rtcBlocked` does not consult the content blocker (needs a netload
  `Blocker` kind "webrtc", design e.5).

## Agent automation API (agentapi*.go, MCP effort, 2026-12-23): requests to other packages

- File inputs (done 2026-12-23): `Doc.AgentSetFiles` stores the selection
  with `webapi.SetInputFiles` (works with JavaScript off too; FormData,
  webapi and engine form submission send the bytes). File chooser done
  2026-12-23 (filechooser.go): activation (click, label, keyboard,
  el.click()/showPicker() with transient activation) calls
  `Config.OnChooseFiles`; `FileChooserRequest.Reply` sets the files with
  input/change or fires cancel; `LoadChosenFiles` reads chosen paths
  (folders for webkitdirectory, webkitRelativePath). Drags from other
  applications: `Page.ExternalDrag(platform.DragEvent)` (extdrag.go;
  files readable at drop only, a drop on a file input sets its files).
  Open: the control still draws "No file chosen" (layout,
  textgrid: they cannot see the selection, which lives in webapi user data;
  dom could own it).
- webapi: no Go accessor for the navigation timing marks the Window
  records (domContentLoadedEventStart, loadEventStart): `AgentNavTiming`
  reads them through `performance.timing` in the realm (page script can
  shadow it; absent without scripting). Wanted:
  `func (w *Window) NavigationMarks() (dcl, load time.Time)` or the engine
  recording DOMContentLoaded/load times in docState itself.
- a11y/axtree: a collapsed `<select>` has no option children (Chromium
  exposes them under the MenuListPopup); the agent snapshot lists them
  from the DOM itself (agentSelectOptionNodes).
- cmd/browser owner: with `--use-fake-ui-for-media-stream` and a temporary test profile only
  (refuse it otherwise), set `Config.OnPermissionRequest = engine.AutoAcceptPermissions`; with
  `--use-fake-device-for-media-stream` call `platform.UseFakeCapture` (CAPTURE). The interop harness
  pages (API-INTEROP) use the same hook.
- WEB-MEDIA (seat 12) requests to PERM-UI, 2026-12-23:
  - Default `currentCaptureSources()` to `capturesrc.Sources{}` (media/mstream/capturesrc; it
    implements `CaptureSources` structurally and cannot import engine) instead of the
    tabcapture.go placeholders. It runs constraint selection within the chosen device, opens the
    selected native format and makes `mstream.NewTrack` apply the selected size/frame rate
    (crop-and-scale, decimation) through `mstream.InitialTrackSource`. Overconstrained devices
    return `*mstream.OverconstrainedError` (openErr already maps it).
  - `pickDevice`: choose among devices with `capturesrc.SelectSettings(devs, kind, c)` (Chromium's
    full selection: facingMode, resolution, frame rate, groupId, advanced sets) after mapping
    page-hashed deviceId/groupId constraint values back to backend ids; the prompt's choice still
    wins. Today only deviceId is considered.
  - Tab/window/screen capture: `capturesrc.Sources.Display(vc, label, surface, c)` scales down
    for max/ideal width/height/frameRate and reports displaySurface/logicalSurface.
  - Optional: call `webapi.Window.StopMediaCapture()` when a document is torn down if the registry
    ever misses a source (it stops every non-remote, non-generated source the window holds).

## From LEAD-PC (WebRTC, 2026-12-23)
- DONE (LEAD-PC, coordinator-authorised small hunks): cmd/browser calls
  `engine.SetRTCNet(pc.SystemNet())`; rtc.go creates the process-wide mDNS responder lazily
  (`rtcMDNS`, no socket until a name is registered) and sets Env.MDNS; RTCEnv tests
  `ds.unloaded` instead of `ds.current()` (the window is created before Page.install makes the
  document current). Test hooks for cmd/browser switches: `SetRTCPrefsOverride` (-webrtc),
  `SetAutoplayWithoutGesture` (--autoplay-policy=no-user-gesture-required), `SetFakeMediaUI`
  (--use-fake-ui-for-media-stream: AutoAcceptPermissions for in-memory profiles only).
- DONE: capture sources default to media/mstream/capturesrc (tabcapture.go builtinSources wraps
  capturesrc.Sources: deviceId/groupId dropped from the constraints since the engine already chose
  the device, group id = groupOf); pickDevice runs capturesrc.SelectSettings over the devices with
  their per-origin ids (default device first). Test: TestCaptureConstraintSelection.
- DONE: rtcaudio.go (LEAD-PC): process audio engine (Env.Audio), microphones with processing
  through it (procMicSource keeps the selection's label, ids and settings), every page output
  stream is a callStream (echo reference; follows the macOS VPIO voice output). Remote audio
  still plays through media elements. Tests: TestCallStreamFollowsVoiceOutput,
  TestGetUserMediaProcessedMic.
- Flaky, pre-existing (also on HEAD): TestStationaryFramesKeepCompositorCapture fails ~2/5 when
  run with -run 'Capture|Permission|Media' on a loaded host (compositor frame differs).
- a11y/axtree: `builder.posInSet` walks all siblings for every list item
  (quadratic): a fresh tree of a page with one 20000-item `<ul>` takes
  ~20 s (`Doc.BuildA11yTree`, hence an agent snapshot; screen readers
  pay it on the first full update too). Repro: TestAgentSnapshotHuge with
  20000 items. Wanted: compute positions once per parent (cache keyed by
  parent and tree generation).

## Back/forward cache on amazon.fr (dogfix3-freeze, 2026-12-23)

- Done: the results page was evicted as "cache-limit" on every Back
  (Chromium restores it, notRestoredReasons null): the per-page byte
  budget (384 MB) counted the JS heap as Runtime.MemoryUsage, i.e. the
  last measurement plus everything charged since, garbage included
  (330-450 MB charged for 90-130 MB reachable). Entries over a byte budget
  are now measured (MeasureMemory, on a goroutine of its own: the cached
  runtime is frozen; eviction and restore wait for the walk) before
  eviction (bfcache.go bfMeasure; TestBFCacheMeasuresBeforeBudgetEviction,
  TestBFCacheMeasureOffLoop). Live: 5/5 runs restored (JS state, scroll
  1027, no refetch), was 0/5; Back to first frame on an idle lab host
  161-166 ms (was 217-245 ms, a reload).
- Left: on a loaded lab host Back to the first frame is still ~0.45-0.7 s
  either way: amazon's pageshow handler (~110 ms JS) forces a broad
  restyle + layout (130-280 ms, most elements recomputed: find what
  invalidates them on restore), then overdue timers run a 2.4 s promise
  chain. Chromium shows the cached frame at once (its compositor keeps the
  surface); we could present the frozen document's last frame (or paint
  from its retained layout tree) before pageshow handlers run.
- The heap walk costs ~2.5 ms/MB (234-400 ms of a core on amazon, off the
  loop); a cheaper live-size figure from the JS accounting would avoid it.
  A restore that comes while a walk runs waits for it.
- A page left before its load event (amazon results while still loading
  subframes) is not cached ("loading", "outstanding-network-request-
  others"); check Chromium's rule for subframes still loading.
- Done (news sites, same day): the per-page byte budget (384 MB) is gone,
  like Chromium (6 entries per tab, eviction under memory pressure only):
  measured live sizes of news front pages are 160-360 MB, the Washington
  Post 523 MB (was evicted "cache-limit" even after measuring). The
  process budget (bfProcBudget, 1 GB) and memory pressure still bound the
  total. Live on an idle lab host, Back to first frame: bbc 12-13 ms (was
  a 192 ms reload), cnn 37-64 ms (456), guardian 103-114 ms (278),
  wapo 132 ms (635-791), lefigaro restored either way (48-96 ms);
  nytimes still reloads, "masked" (Chromium reloads it too).
- Left: over the process budget a page measures and evicts only its own
  entries, even when another tab's (unmeasured, garbage-inflated)
  estimates are what overflows it: measure every page's entries first, then
  evict the least recently used entry process-wide.
- SPA navigation profiling (2026-12-23): after the style fixes, notion pricing (~214
  posted-message React tasks ≈ 5 s, TreeWalker+NodeFilter callbacks 2.4 s) and vercel
  pricing (~250 posted-message tasks ≈ 1.5–2.8 s) are dominated by plain JS execution.
  discord first paint is 0.5 s with 6 cores but 1.4 s with GOMAXPROCS=2: profile the
  constrained case (blur filter raster sync, script compile).

## First-run page (about:welcome, 2026-12-23)
- DONE: welcomepage.go (postures Strict/Balanced/Compatible through the
  internal page channel, toolbar tour, privacy summary), firstrun.go (the
  `firstRun` prefs section), ui/firstrun.go + menu "Welcome and tour",
  cmd/browser `-no-first-run`, text mode's one-line hint (tui).
- DONE (owner decisions 2026-12-23): new profiles start in Strict
  (FirstRunBegin applies it when the GUI first opens the page); Strict
  also turns on HTTPS-Only, "secure DNS only" (Cloudflare) and the
  recommended threat lists; Balanced/Compatible turn secure DNS and the
  threat lists off (TestPosturesSetExactly).
- DONE (owner decisions 2026-12-24): "Compatible" became "Chrome-like"
  (`PostureChromeLike`: blocker off, third-party cookies allowed, no GPC,
  HTTPS-Only and secure DNS as Balanced); every posture turns the
  recommended threat lists on, and they no longer count in posture
  detection. No posture id is stored, so nothing to migrate: an old
  Compatible profile keeps its settings and reads as custom
  (TestOldCompatibleProfileKeepsSettings).
- Left: strings are English only (no i18n mechanism for internal pages
  yet); the tour's icons are SVG copies of the ui glyphs (a change to
  ui/jsbutton.go, ui/jstier.go, ui/shield.go or ui/themebutton.go should
  update `welcomeIcon*`). A profile that existed before this page also
  sees it once (it has no `firstRun` section) but keeps its settings:
  "new profile" is a heuristic (no history, bookmarks or JavaScript
  choice), since the profile has no creation marker.
- Left: the posture buttons are separate buttons with aria-pressed, not a
  radio group (the engine has no arrow-key navigation between radio
  buttons in internal pages); fine for keyboard and screen readers, but a
  real radiogroup would announce "1 of 3".

## Containers (fs-containers, 2026-12-23)
- Done: permissions (camera/microphone decisions, device-id salt) use
  `Profile.PermissionPrefs()` (a container's own store); WebRTC settings stay in `Prefs()`
  (rtcPrefs). The code cache partition and webapi `Options.StorageNamespace` carry
  `Profile.Namespace()`. about:settings "Containers" (settings_containers.go); "Clear browsing
  data" also clears every container's cookies/site data, cache and HSTS.
- Request (ui): a `Config.OnTopLevelNavigation(url) (handled bool)` hook so the UI can reopen an
  in-tab navigation to a site assigned to another container in that container (Firefox does).
- No service workers exist yet: when they land, their registrations must live in the Profile (or
  be keyed by Namespace) to stay per container.

## about:settings: adding a section (layout, groups, search)

The page is laid out by engine (settings_groups.go, settings_layout.go, settings_search.go);
features only register sections. To add one (any package, from init):

```go
engine.RegisterSettingsSection(engine.SettingsSection{
	ID: "doh", Title: "Secure DNS", Group: engine.SettingsGroupPrivacy, Order: 230,
	Keywords: "dns https resolver doh", // extra search words for the whole section
	Render: func(c *engine.SettingsContext) htmltemplate.HTML { ... }, // html/template only
	Action: func(c *engine.SettingsContext, f url.Values) string { ... },
})
```

- Group: one of `SettingsGroupYou`, `SettingsGroupPrivacy`, `SettingsGroupSites`, `SettingsGroupAppearance`,
  `SettingsGroupSearch`, `SettingsGroupDownloads`, `SettingsGroupBlocker`, `SettingsGroupAssistant`,
  `SettingsGroupAutomation`, `SettingsGroupAdvanced`, `SettingsGroupAbout` (sidebar order). Unknown or empty →
  Advanced. Order sorts within the group only. Built-in sections are placed by `settingsSectionGroups`
  (by ID; it overrides their Group field), so add your ID there only if you want to move a section you do
  not own. Suggested homes: updates → About (Order > 100); DoH, phishing protection, clear on exit (ID
  `clear-on-exit`), per-site data (ID `site-data`) → Privacy and security; JS tiers → Privacy and security
  (privacy section, 200-220); containers, profile export/import (ID `profile-transfer`) → You and your data.
- Markup conventions (they make search, highlighting, accessibility and the 600 px layout work):
  one setting per row `<div class="opt"><span class="lab">Label<div class="desc">Help</div></span>CONTROL</div>`;
  radio buttons in `<span class="radio"><label><input type=radio> Text</label>…</span>`; sub-headings
  `<h3 class="sub">`; tables `<table class="sites">` (each `<tr>` with cells is a search row); add
  `data-keywords="…"` to a row for synonyms; `data-row` makes any element a search row. Controls in a row
  without their own label get `aria-label` (the row's label) and `aria-describedby` (its .desc)
  automatically; a control elsewhere needs a `<label>` or `aria-label`. Status colours: `.st-ok`, `.st-err`;
  a progress bar: `<div class="bar"><div style="width:N%"></div></div>`. No fixed widths over ~500 px.
- Search hides non-matching rows with the `hidden` attribute (they still submit with their form), so a
  `data-apply="change"` form must not depend on a row being visible. A section without matches is left out.
- Live parts: an open about:settings rebuilds itself in place (checked every second,
  settings_filter.go) when preferences or site settings change anywhere (PrefStore.Subscribe), the
  history/bookmark counts or the content blocker's status change, or a section's `Live(prof) uint64`
  value changes: set `Live` for state kept outside the prefs (connected agents, downloads in progress).
  No rebuild happens while a modal dialog is open.
- Leftovers: per-site data list and clear-on-exit wait for fs-privacy's data model (profile); the layout
  for them is the `opt` row / `table.sites` above. The site-information popup (ui/siteinfo.go) should
  word the pop-ups setting as in popups.go (Allow = without a gesture; Block = no window.open).

## JavaScript trust tiers (fs-jstiers, 2026-12-23): API for neighbours

Three tiers, `profile.JSTier`: `JSBlocked`, `JSFirstParty` ("first-party
only": inline scripts, event handler attributes, javascript: URLs, data:
script URLs and scripts on the top-level page's site run; scripts from
other sites and every script of a third-party frame do not), `JSAllowed`.
Enforcement and the exact rules: engine/sitesettings.go (header comment).
Default (owner decision 2026-12-23): Allowed, in the GUI and text mode
too (cmd/browser no longer calls `SetJavaScriptDefault(false)`); a global
tier the user chose in about:settings stays; no first-run posture
touches JavaScript (welcomepage.go).

- Store (profile/jstier.go): `Prefs.JSTier()` / `PrefStore.SetJSTier(t)`
  for the global default (marks the choice as the user's, so the GUI's
  run default no longer overrides it); `PrefStore.SetSiteJSTier(site, t)`
  remembers a tier for a site (the toolbar pin's write);
  `Effective.JSTier` is the resolved tier of a URL (`Effective.JavaScript`
  stays "some scripts run"). `profile.ToggleFirstParty` is the new
  `SiteSettings.JavaScript` value. fs-firstrun: the Balanced posture is
  `ps.SetJSTier(profile.JSFirstParty)`, Strict `JSBlocked`, Compatible
  `JSAllowed` (superseded 2026-12-23: postures do not touch JavaScript).
- Engine: `Config.SiteJSTier func(top *url.URL) (profile.JSTier, bool)`
  is a tab's temporary tier (wins over the two-state
  `Config.SiteJavaScript`, which stays for old callers).
  `Page.JavaScriptTier() (tier, scripts, known)` is the toolbar's view:
  the tier the current page was loaded with and the number of scripts it
  did not run because of it; `Page.JavaScriptState()` is unchanged
  (blocked is true only for the Blocked tier). `Config.OnScriptsBlocked`
  also fires for first-party refusals.
- fs-jsfix (JS-off fix-ups, ui/jsinfobar.go): `jsInfobarAllow` now sets
  `profile.JSAllowed` in the tab's map (tabJS holds tiers); the bar still
  shows only for the Blocked tier (`!v.on`). A page that looks empty under
  first-party only (its app shell on a CDN) could offer "Allow" too:
  `v.tier == profile.JSFirstParty` with `Page.JavaScriptNeeded`.
- Closed (review, 2026-12-23): the window's own script fetches (module
  graph, import(), importScripts, audio worklets, document.write after
  document.open) go through `webapi.Options.ScriptURLAllowed`
  (`docState.scriptURLGate`), with or without the blocker, and the
  window's requests carry the document's content-blocking page
  (`contentblock.WithPage` in `Options.NetContext`), so the blocker no
  longer depends on finding the page by its top-level URL.
- Open: a same-site classic script that redirects to another site is
  fetched (and not run) when there is no blocker; with the blocker the
  hop is refused. A redirected module script's graph is not fetched.

## window.open / opener (popup.go)

window.open returns a WindowProxy for the new tab (webapi/winproxy.go),
window.opener points back, postMessage both ways, close()/closed, focus()
with activation, location assignment, named popup reuse, COOP severing.
Leftovers:
- The popup's initial about:blank has an opaque origin (the first
  navigation comes from Page.NavigateFrom without a source document); in
  Chromium it inherits the opener's origin. `window.open('')` followed by
  document.write into the popup is therefore not possible (no cross-page
  document access anyway).
- Named targets are only found among the popups the same page opened (not
  every window of the profile, nor by the popup's own window.name).
- An opener that is a frame is held per document: when that frame
  navigates, the popup's opener reads closed (Chromium keeps the frame).
- The COOP of a document restored from the back/forward cache is not
  re-evaluated (pages with relationships are not cached).
- agent/headless.go popup() still calls NavigateFrom; it should call
  Page.NavigateNewTab so window.open in agent tabs returns a usable proxy.
- Address space of navigations started by another page (opener -> popup
  location assignment) is AddressUnknown (no source document crosses
  pages), as for the first navigation of every page-opened tab.


## Privacy defaults (fs-privacy, 2026-12-23)
- Storage Access: the sandbox token `allow-storage-access-by-user-activation` is not parsed
  (sandboxed frames are always denied); `requestStorageAccessFor` / top-level storage access are not
  implemented; a grant applies to every frame and request of the embedded site under the top-level
  site (Firefox's model), not per document as in Chromium.
- HTTPS-Only: only top-level navigations are upgraded (http frames of an upgraded page are mixed
  content); "Continue to HTTP site" replays the navigation as a GET (a POST is not resubmitted).
- Printing (from fs-print, 2026-12-23): CSS paged media gaps vs Chromium: named pages (`page`
  property, @page NAME), `:blank`, `page-orientation`, page-margin boxes (@top-center etc. with
  `content: counter(page) " / " counter(pages)`, Chrome 131+; needs css/ to keep the nested at-rules
  of @page, see css/TODO.md, then engine/printjob.go to lay them out in the margins instead of the
  built-in header/footer). "Selection only" printing (Chrome/Firefox offer it when text is
  selected: print a fragment holding only the selection's range). Pages per sheet for Save as PDF
  (impose several PrintToPDF pages per sheet as form XObjects in gfx/pdf). Fit-to-paper scale.

## Passkeys (engine/passkey.go)

- The watch for a document going away polls every 400 ms while a
  ceremony runs; a docState teardown hook (like captureDocGone) would end
  it at once.
- USB security keys, hybrid, OS verification: webauthn/TODO.md.

## about:inspect, the console for people (inspectpage.go) — leftovers

- No highlight of the inspected element in the page and no "pick an
  element" mode: both need an engine overlay on the inspected page
  (contentblock_picker.go draws one that could be generalized).
- CSP: violations reach the console in Chromium's wording (csp.go,
  webapi ReportCSP); a network entry refused by CSP should still carry a
  flag like NetEntry.Blocked (requests CSP refuses never start, so they
  are simply absent from the network list today).
- The blocking rule shown for a blocked request is looked up by URL in
  the content blocker's page log (the newest 500 entries): a request
  that fell out of the log shows no rule. A rule on the netload
  BlockedError would be exact.
- No matched CSS rules, no DOM tree view beyond path and children, no
  `$0` in the JavaScript input, single-line input only, no paste
  protection beyond the warning line.
- Copy as cURL (inspectcurl.go): the loader's own Accept,
  Accept-Language, client hints, Sec-GPC and cached HTTP auth
  (Authorization from httpauth_fetch.go) are not in the command, since
  the netload Observer sees the request before the loader adds them; the
  Cookie header is the jar's now, not the one sent. A netload hook that
  hands observers the final sent headers would make it exact. Copies are
  buttons, not a row context menu (internal pages have no custom context
  menu); no "Copy link address as cURL" in the link menu.

## Saving pages (savepage.go, savepage_dom.go, mhtmlview.go; fs-save 2026-12-23)
- Leftovers: shadow-root adoptedStyleSheets are found by position in style.Resolver.ScopeSheets
  (own sheets first) and document ones as Sheets() minus SheetOwners(): accessors in style
  (AdoptedSheets(root), ExtraSheets()) would be sturdier. Linked sheets are fetched
  again (HTTP cache) rather than kept from the load. Only web fonts the page loaded are saved
  (others stay links). Images in CSS url() are saved even when no rule matched (Chromium skips
  them: github/wikipedia archives 1.2-1.5x Chromium's size). Lazy images never loaded are saved from their src (data-src lazy loaders are not
  understood, as in Chromium). <video>/<audio> sources stay links. Fragment links of an opened
  Chromium archive are mapped only for the top-level document; a fragment navigation leaves the
  base on the file URL (relative URLs of other producers then miss the archive and fail closed).
- Archive documents have no script realm at all (not even for same-origin parents): media elements
  in them do not play.

## Modal dialogs (mcpfix-dialog, 2026-12-23)

User and agent hit tests honour inertness (layout skips inert nodes; the
backdrop hits the top modal dialog), Tab/focus skip inert elements
(`dom.Node.IsFocusable`). Left: Escape on a page with an open modal
dialog should fire `cancel` and close it (Chromium close watcher); needs a
scriptWindow hook into webapi's requestClose. iframes behind a modal
dialog are not entered (the parent hit test skips the inert frame
element), but a frame's own document is not marked inert (focus already
inside such a frame stays there).

## Script-free page fix-ups (engine/jsoff.go) — leftovers

- The empty-shell check counts DOM text minus what computed style hides
  (display/visibility/opacity, at the load event). Pages that hide content
  by other means (off-screen positioning, zero-size boxes, skeleton
  placeholders with some text) still slip through: in the 2026-12-23 sample
  instagram.com (logo splash) and www2.hm.com (blank) were missed. A
  layout-based measure (painted text and image area in the first viewport)
  would catch them; layout has no cheap "visible text" query yet.
- Lazy images: lazysizes-style class swaps (`lazyload` → `lazyloaded`) and
  `data-bgset` are not done; images only revealed by a class a script
  adds (`.lazyload { opacity: 0 }`) stay invisible. No sampled site
  needed it (they all ship `<noscript>` copies), so measure before adding.
- Text mode (-text/-dump) and MCP (`browser_snapshot` / AgentInfo) could
  report `Page.JavaScriptNeeded` too (cmd/browser, mcp, agent: other
  owners).

## Notifications (notifications.go) — follow-ups
- Icons/badges/images are parsed but not fetched or shown (the OS
  backends would need a decoded, size-capped image: D-Bus image-data,
  a temp file for toast XML).
- ServiceWorkerRegistration.showNotification / getNotifications and
  actions (persistent notifications) are not implemented; Notification is
  not exposed in workers.
- Window raising on a click exists only on Windows (platform.Raiser);
  X11 (_NET_ACTIVE_WINDOW) and Wayland (xdg-activation with the token of
  the D-Bus ActivationToken signal) could implement it (platform owners).
- macOS reports no dismissals (needs a category with
  UNNotificationCategoryOptionCustomDismissAction).

## Reader view (reader.go) — follow-ups
- Session restore (session save/restore owner): histEntry.reader is not
  saved, so a restored tab shows the original page.
- The probe runs once after load plus one re-probe 2.5 s later; pages
  that build their article later by script only get the address-bar
  icon on reload (SetReader(true) still works).
- Printing in reader view prints the reader document through the normal
  print path; the reader CSS has a print block (black on white, no
  toolbar). A "print the article" entry from a non-reader page would
  need a print API that takes a separate document.


## Video frames as a compositor layer (capfix-perf, 2026-12-23)
- Now: a <video> frame change repaints the element's rect through the tile
  cache (paintRegions replays the display list over the rect, copies into
  the band, the compositor diffs and presents). The frame itself is
  converted from YUV straight to the painted device size
  (layout.MediaFrameScaler -> pipeline Live/Player.CurrentFrameScaled) and
  copied 1:1, so the remaining per-frame cost is the tile/compose/present
  path (about 10 % of a core for a 640x360 preview at 30 fps on a Zen3
  host, measured with a 1080p fake camera).
- Next: give a video whose box is not overlapped by later content its own
  layer: the page paint leaves a hole (or the poster), the compositor
  copies the scaled RGBA frame into the presented frame on each new video
  frame without re-running page paint or diffing tiles. Needs layout to
  report "video item, unobscured, device rect, clip" (like VolatileItems)
  and engine/compositor to blit it.

## Agent API hardening from the assistant's security review (fs-assist, 2026-12-23)

- Doc.AgentQuery has no agentInternal check (AgentSnapshot, AgentText
  and AgentEval do): on an internal page (about:settings) it returns
  nodes if the controller's blockedURL check runs against a stale tab
  URL. Add the same guard; Page.Snapshot (screenshots) likewise.
- Doc.AgentOuterHTML prints the value attribute of password inputs in
  cleartext (browser_query html:true). Mask it as the snapshot does.
- Notifications: tag replacement, the per-origin cap and the rate bucket
  are per (profile namespace, origin) (notifKey), but maxLiveTotal is
  still process-wide: a page opening many notifications evicts the
  oldest of any profile. Make the total cap per namespace too (with a
  larger process-wide bound) if this matters.

## Third-party notices (about:credits, credits.go) — follow-ups in other packages (2026-12-23)

THIRD_PARTY_NOTICES.md (root, canonical; `go generate ./engine` copies it)
now carries the notices. Licence pass of 2026-12-24 (done):
- In-file provenance lines ("Derived from libvpx/HarfBuzz/libwebp/...;
  see THIRD_PARTY_NOTICES.md") added to the vp8/vp9 decoder files, the
  HarfBuzz-derived gfx/text/ot shapers, imagecodec/internal/webp/vp8,
  imagecodec/internal/jpeg/color.go, pdfrender/color.go, reader/extract.go
  and the Unicode/CLDR/WHATWG/X11 tables (generators updated where they
  exist); "Modified by the Ombrine project" lines in the copied wazero
  files (Apache-2.0 4(b)).
- h264syntax/tables.go no longer cites a missing file.
- pdffont: the lcdf-typetools texglyphlist.txt names (GPL-2.0) were
  replaced by our own table and rules (pdffont/texnames.go).
- js/internal/jsmath/fdlibm.go now cites fdlibm 5.3 only (plus the
  Shimizu credit line for the expm1/log1p polynomial order).
Still open:
- media/codec/audio/opus: decoder.go, multistream.go, packet.go, head.go,
  audio.go, enc_audio.go, enc_red.go have no header (covered by doc.go).
- media/codec/audio/aac: sbrproc.go, ps.go and most of sbr.go follow
  FFmpeg's LGPL code closely (see the media/codec/audio/aac/TODO.md
  licence note); decided 2026-12-24: removed from the build. DONE
  2026-12-24: clean-room SBR/PS from ISO/IEC 14496-3 (sbr_*.go, ps_*.go);
  the old files stay //go:build ignore until deleted.

## From ytperf (video playback, 2026-12-24)
- Compositor video layer (compositor phase-4 owner): a playing <video>
  still repaints its rect in the tile bands on every frame (layout skips
  what lies under an opaque frame, layout/occlude.go, but the frame is
  converted, composited into the band and the band copied out each
  frame; the rounded-corner rows around it repaint the page under them).
  Giving the video its own layer (frame + cached corner mask, composited
  at output) would make a new frame cost one scaled conversion.
- tileCache.paintRegions copies the whole band into scratch per region
  (runtime.memmove ~10% of a 720p60 playback profile): copying only the
  dirty rows would do.
- TestVideoPlaybackPerf (BROWSERGO_VIDEO_PERF=1, engine/media_perf_test.go)
  measures the engine's frame path with a free decoder; docState.layouts
  counts layout passes for TestVideoPlaybackNoRelayout.

## Cross-origin isolation (engine/coi.go; requests to netload)

- CORP is read from the final response only. Chromium also blocks a
  redirect response whose own CORP header refuses the requester:
  netload.Request.CheckRedirect (RedirectHop.Header) now gives the
  redirect responses' headers before each redirect is followed, so
  coi.go can check them there (chain it like cspGate does,
  chainRedirectCheck in csp.go).
- COEP credentialless: a same-origin request that is redirected away
  and back is credentialed again on the last hop (netload's
  CredentialsSameOrigin compares each hop with the initiator URL; Fetch
  says a redirect-tainted request stays uncredentialed). The HTTP cache
  is not keyed by whether cookies were sent (unverified against
  Chromium).
- COOP reporting (report-to, -Report-Only) goes to the console only; no
  Reporting API delivery.

## Image orientation and SVG natural size (webgl-lead, 2026-12-24)
- DONE (imgorient, 2026-12-24): EXIF orientation. Still raster images
  are decoded upright once (decodeRasterStop/decodeStill/rasterInfo via
  imagecodec.Orient/DecodeOriented), so painting, canvas, createImageBitmap,
  WebGL (ImageForWebGL) and naturalWidth/Height all see it oriented. CSS
  `image-orientation: none` (CORS-same-origin images only) uses a second
  bitmap made on demand, charged to the image budget and kept in step with
  discards/re-decodes (imgorient.go, resource.ImageOrientationProvider);
  2D drawImage follows the canvas element's image-orientation (Chromium).
  CTS exif-orientation passes. Leftovers: animated GIF/APNG/WebP frames are
  not oriented (decodeAnimated); EXIF in a PNG zTXt "Raw profile type exif"
  is not read (WPT image-orientation-exif-png, F-exif-early.png); drawImage
  of an ImageBitmap on an image-orientation:none canvas draws it upright
  (Chromium keeps the orientation in the bitmap; WPT tentative
  drawImage-from-bitmap-swap-width-height-orientation-none).
- naturalWidth/Height (and width/height of a detached <img>) of an SVG
  without width/height attributes report the 300x150 raster size; Chromium
  reports 0 (CTS tex-image-svg-image-no-natural-width-and-height, 12/13).

## Service Workers (sw, 2026-12-24)

- The registry's `ScriptAllowed` calls `Config.SiteJavaScript` /
  `SiteJSTier` of the profile's first page from worker goroutines. Fixed
  2026-12-24 (race sweep): both are now documented as goroutine-safe.
  The ui (tabJS) and tui (siteJS) implementations hold a mutex, and
  TestSWScriptAllowedConcurrent checks the path under -race. Still open:
  the first page's callbacks decide for every worker of the profile, so
  one tab's temporary JavaScript choice applies to workers that other
  tabs start, and it stays in effect after that tab closes.
- `ShowNotification`, `NotificationPermission` and `OpenWindow` are not
  wired yet: `registration.showNotification()` rejects with TypeError,
  `clients.openWindow()` with InvalidAccessError.
- about:serviceworkers is reachable from the address bar only (not in
  policy.go's list of internal pages other internal pages may link to).

## Memory governor follow-ups (from resbudget, 2026-12-24)

- `Page.StopOutOfMemory` interrupts script and queues the error page, but
  a render step stuck in layout (huge unbroken text, layout/TODO.md) runs
  to completion first; a page-level abort that layout and style poll
  outside script would let the governor cut it.
- Hidden pages still lay out in `renderStep` (seen with a background
  hostile page); skipping layout for hidden pages until script or
  visibility needs it would also save CPU for background tabs.
- A million `appendChild` calls from script take longer than the 30 s
  script time limit (~34 µs per call on a 1M-child body); worth a profile.

## GPU WebGL policy (gpu-policy, 2026-12-24): wiring for other packages
- [Done 2026-12-24, gpu-lead] `engine.GPUHelperShutdown` and
  `engine.GPUHelperAvailable` are wired to platform/gpu/client in
  engine/gpuclient.go.
- [Done 2026-12-24, gpu-mirror] webapi's getContext asks
  `WebGLGPUPolicy.WebGLUseGPU()` once per context creation; workers
  capture their creator's answer at construction. Caveat: a decision is
  recorded for every worker created, even ones that never use WebGL.
- Compositor (for the compositor owner; gpu-lead): a GPU WebGL frame
  reaches paint as today's canvas bitmap: the helper reads the drawing
  buffer into shared memory, the browser copies it out (hostile memory)
  and flips it into an image.RGBA (two copies of w*h*4 per presented
  frame; ~1.4 ms at 1080p). MapLibre at 1080p is now limited by this
  per-present work, not by GL. Options, in order of effort: (1) let
  webgl present into a caller-provided, reused buffer (no allocation);
  (2) pipeline the readback with a PBO ring (one frame of latency);
  (3) later, zero-copy dma-buf presentation once the compositor itself
  can take GPU buffers (EGL_MESA_image_dma_buf_export is available on
  both lab drivers; needs DRI3/Present or linux-dmabuf in the platform
  backends).
- A document restored from the back/forward cache keeps the contexts it
  had; a policy change does not reach bfcached documents (they are not
  current), so they come back with their old renderer until reloaded.

- Android memory (android-fixes, 2026-12-24; engine/mobilemem.go): the
  budgets scale by gctune.BudgetScale at init and Page.TrimMemory frees
  caches on memory pressure. [Done 2026-12-24, framemem: hidden and
  closed pages keep no viewport-sized buffer (dropFrameBuffers); the
  viewport layer capture borrows a pooled frame and checks the scrollbar
  in edge strips; the mobile viewport presents from compositor.prev
  instead of its own copy; the ui paints from compositor.prev through
  Page.ReadFrame; the multi-band paint scratch goes after 2 s without a
  tiled frame. See framemem.go.] Still: a visible page keeps p.frame,
  compositor.prev and compositor.buf (3 frames; buf could go after the
  compositor has been idle a while, at the cost of an allocation at the
  start of the next compositor scroll); layout/shadowcache.go budgets (32 MB per document, 96 MB
  per process) and internal/scratch pool caps (gfx pixPool 128 MB, u16Pool
  64 MB) have no knob to scale by RAM class; animated image frames are
  never discarded.

## Request from webapi (offscreen, 2026-12-24): compositor hook for worker canvases

OffscreenCanvas transferred to a worker (webapi/offscreen_xfer.go) now
reaches the screen through the loop: each worker commit posts one task
that calls RequestRender, and paint reads the frame via
`Window.CanvasBitmap`. To show worker frames without the page's loop
(video players, maps), the compositor could use
`(*webapi.Window).PlaceholderFeed(n *dom.Node) *webapi.PlaceholderFeed`
(nil when n is not a placeholder; window goroutine):
- `Grab() (img *image.RGBA, seq uint64)`: latest committed frame
  (goroutine-safe, a buffer reserved for the compositor until its next
  Grab, so no copy is needed); nil = transparent.
- `SetNotify(fn func())`: fn runs on the worker goroutine after each
  commit; while it is set, commits that keep the canvas size post no
  repaint task (a size change still does: layout must resize the box).
Needs from the engine: record each placeholder's device rect, clip,
object-fit and occlusion at commit time (the volatile item list has the
rect), and on notify recomposite that rect from Grab() into the
presented frame (or into a dedicated layer). Until then, nothing is
needed: the loop path works and is cheap (one small band repaint per
worker frame).
- In-page translation (translate.go): only the top-level document is
  translated; frames (even same-origin) are skipped.
  Placeholder reordering falls back to the whole block in one node.

## Mobile viewport (engine/viewport.go) leftovers
- The layout viewport height is the visible height (window / render
  dpr), so it changes with the page scale: vh units and fixed bottom
  bars relayout after a pinch. Chrome keeps the height at the minimum
  scale. That needs a visual viewport crop in the compositor (tiles
  addressed horizontally) instead of the wide frame.
- The minimum scale fits the layout viewport, not the content: content
  wider than the layout viewport can't be zoomed out to (Chrome's
  shrink-to-fit). Also no text autosizing.
- Zoomed in, popups and context menus reported to the ui in device px
  are not shifted by the visual offset. The caret rect is.
- During a pinch the frame is scaled with nearest-pixel sampling, and
  what lies above or below the frame is gray.
- The frame copy (vvOnFrame) doubles frame memory while visible
  (freed when hidden). The 4-window cap bounds zoom on 980 px pages
  (about 1.7x on a 1080 px phone).
- innerWidth/visualViewport before the first rendering step after the
  meta arrives still report the previous spec. Element scrollbars
  inside pages are still classic (only the viewport is overlay).
- Touch scrolling (touch.go TouchScroll) pans a zoomed-in visual
  viewport before the scroll chain, so a horizontal swipe on an inner
  scroller moves the visual viewport first. Chrome's order is: inner
  scrollers, then the visual viewport (ds.visualPan), then the root.
  Fix: call visualPan in touchScrollBy once the chain reaches the
  top-level root, and drop the vvPan at the TouchScroll entry.
- (profile safety, 2026-12-24) Page.Close unload: DONE
  (closeunload.go): visibilitychange (hidden), pagehide, unload in
  every frame, bounded by closeUnloadBudget (1 s); no navigation,
  window.open or dialogs from them; sendBeacon outlives the window
  (webapi globals.go, context.WithoutCancel).
- Referer of a web font (2026-12-24, netload echo-server comparison): a
  @font-face URL from an external stylesheet is fetched with the
  document as Referer; Chromium (and the CSS spec) use the stylesheet's
  URL. Same for other stylesheet-initiated loads (background images).
- (touch selection and form pickers, 2026-12-24, m2-touch) Done:
  touchsel.go (TouchLongPress, the touch selection's report, handle
  moves, commands), touchforms.go (<select> list sheets and date/time/
  color pickers drawn by the ui), touchind.go (overlay scrollbars:
  Config.OverlayScrollbars and scroll indicators), rangeinput.go (range
  thumb drags by mouse and touch). Left: an insertion handle for a
  collapsed caret in a field (Chrome's single handle); auto-scrolling
  while a handle is dragged to the viewport's edge; selection handles
  inside a single-line field that scrolls horizontally (caretRect
  ignores the field's scroll); vertical (writing-mode/orient) and RTL
  range sliders; the indicator of a compositor-scrolled element (only
  the root and elements scrolled through scrollBy are reported).

## Idle CPU (andweb cpu, 2026-12-24): render throttling and leftovers

- Done: hidden cross-origin frames (frame element display: none or outside the top-level viewport)
  are render-throttled as in Chromium (framethrottle.go): no rAF, CSS/WAAPI/SMIL updates or rendering
  steps; oracle js/raf-throttle-hidden-frames. Not done: overflow clips of ancestors (a frame clipped
  away keeps rendering), Chromium's IntersectionObserver throttling inside throttled frames.
- A small visible infinite CSS animation costs ~16 ms per frame on a lab Xeon (x.com's "Get the app"
  modal: 6 tap-hand animations of scale/translate/opacity, 13-17 fps, 60-70 % of a core): paintDamaged
  + groupMask/maskLayersAlpha, the full-frame present diff, ViewItems, rendering observers. Chromium
  runs these on the compositor. Desktop x.com takes the direct paintFrame path (full repaint).
- Animations whose effect cannot be seen (under opacity: 0, visibility: hidden, clipped to nothing)
  still tick and restyle every frame (no painting): 5-8 % of a core each, one clipped case allocates
  ~23 MB/s. Skipping them must keep getComputedStyle and animation events exact.
- A transform animation of the last box of the document changes the scrollable overflow every frame,
  so the viewport scrollbar thumb is repainted at the frame rate (Chromium does not relayout for
  composited transform animations).
- Idle CPU (2026-12-24, 14 replayed tabs, one visible): the visible amazon.fr home page runs a
  skeleton shimmer at 60 rendering steps a second whose boxes are not on screen (no frame is
  presented). Each step rehashed every visible band (0.13 of a core); the layout band scan memo
  brought the steps from ~200 to ~80 ms per second. What is left is the animation itself (style,
  restyle patch, layer split, volatile items, rendering observers): see the item above on
  animations that cannot be seen. Background tabs paint nothing; their 1 Hz steps cost under
  5 ms/s each except pages that keep animating (stripe.com: 30-45 ms/s, a layout every second
  or two; ikea: ~10 ms/s).
- Wheel scrolls lost during a smooth scroll (2026-12-24): when the loop scrolls the viewport for
  a wheel event itself (ackedWheel declined: a horizontal or modified wheel, a region) while a
  compositor smooth scroll runs, mainScrolled cancels the animation where it is, so the rest of
  the earlier notches' distance is lost (TestWheelCoalescing under heavy load with smooth
  scrolling on: final offset 147 or 267 instead of 307, about 1 run in 50). A user wheel scroll
  taken by the loop should start from the animation's target (or add to it), as in Chromium;
  only script scrolls should cut the animation short. The test now runs without smooth scrolling.

- Headless -full screenshots: images with loading="lazy" below the first
  viewport stay unloaded and are captured blank (seen on the website's
  features page). Before a full-page capture, treat the whole page as in
  the viewport for lazy-loading (as Chrome's full-page capture does) and
  wait for those images.

## Ideas from other engines (2026-12-26)

Merged from independent-engine studies (pure Go, bounded work, skipping
separate GPU compositor processes). Gain figures are study estimates to
confirm with benchmarks before landing.

- **Header-only image ingestion deferred to viewport**: Instead of eagerly
  decoding every downloaded image on visible pages (even 10 viewports below
  the fold), ingest headers only (`imagecodec.DecodeInfo` + existing
  `placeholderRGBA`) by default and decode pixels eagerly only when
  `size <= speculativeImageBytes` (e.g. 256 KiB desktop / 64 KiB low-RAM)
  or `fetchpriority="high"` / box already within `[scrollY - 0.5H,
  scrollY + 1.5H]`, letting `prepareImages`, `img.decode()`, and
  `drawImage` decode on demand (`engine/imagebudget.go`, `images.go`,
  `mobilemem.go`). Estimated gain: 30–70% lower peak decoded-image RAM and
  20–50% less total image-decode CPU on long/catalog pages, aiding FCP and
  JS on 2–4 core machines (estimate). Effort: small. Risk: low (decode
  above-the-fold heroes up to a cap before first paint to avoid pop-in).
  Idea from: NetSurf.

- **Solid-color (`OneColor` / clear) and opaque bands, 2D tiles, and
  desktop compositor surfaces**: (A) Classify empty, uniform solid-color,
  and fully opaque bands so clear/solid bands allocate zero RGBA buffers
  (4-byte color only) and opaque bands copy instead of alpha-blending;
  (B) split bands into 2D tiles (e.g. `512x256` device px) so horizontal
  scrolls reuse tiles; (C) extend `VideoLayerer`/`companim.go` so desktop
  `<video>` and opaque `<canvas>` composite directly on the compositor
  goroutine with cutout checks (`engine/tiles.go`, `compositor.go`,
  `layout/bands.go`, `layout/videolayer.go`). Estimated gain: 20–40% lower
  tile RAM and 15–30% faster compositing on sparse/multi-layer pages (A),
  no horizontal-scroll cache drops (B), and large main-loop paint savings
  during desktop video playback (C) (estimate). Effort: small (A), medium
  (B), medium–high (C). Risk: low (A) / medium (B–C; fix `gfx/text/draw.go`
  half-pixel rounding before 2D tiles). Idea from: Ladybird (Compositor),
  WebRender (Servo).

- **Compositor `opacity` animations, caret overlay, and read-only off-loop
  hover**: Extend `companim.go` to animate pure `opacity` (and `transform`
  + `opacity`) sprites on the compositor goroutine; move text caret blinks
  to a tiny `compCaret` overlay on `compCommit` (like `compBar`) so 500 ms
  blinks never wake `renderStep` or disable compositor animations; add a
  read-only cursor/hover check when no hit-chain element matches `:hover`
  or pointer listeners (`engine/companim.go`, `compositor.go`, `render.go`,
  `input.go`, `layout/companim.go`). Estimated gain: near-100% reduction in
  main-loop frame work for pure `opacity` animations and caret blinks, plus
  snappier cursor updates during JS stalls (estimate). Effort: small
  (caret), small–medium (`opacity`), medium (off-loop hover). Risk: low
  (caret/`opacity`; fall back on `0 <-> >0` hit-test/backdrop edges) /
  medium (hover). Idea from: WebRender (Servo), Ladybird (LibWeb /
  Compositor).

- **Auto-detected low-RAM mode, abandoned-graph GC hints, and non-script
  layout abort**: Activate `mobilemem.go` budget scaling automatically on
  desktop/SBC machines with `<= 4 GiB` RAM (and expose scaling for
  `layout/shadowcache.go` and `internal/scratch` caps), skip layout for
  hidden tabs until visible or queried, poll a page-level abort flag in
  `layout`/`style` outside script so `StopOutOfMemory`/close stops
  pathological layouts immediately, and signal `internal/gctune` on
  navigation/tab close/allocation-rate drop (under its 5 s rate limiter)
  while flushing idle JS caches (`engine/mobilemem.go`, `render.go`,
  `nav.go`, `layout/interrupt.go`, `internal/gctune`). Estimated gain:
  stable operation without OOM on 512 MiB–2 GiB devices, lower post-nav
  RSS / `memWalker` stalls, and no multi-second uninterruptible layout
  hangs (estimate). Effort: small. Risk: low. Idea from: NetSurf, Dillo,
  Ladybird (LibGC).

- **Target-size decoded-image retention and early header dimension sizing**:
  Downsample oversized photos shown at <= half natural size on decode and
  retain only the target-sized bitmap (keying `paintCache` so it survives
  full-bitmap eviction while `enc` re-decodes full resolution on zoom,
  canvas, WebGL, or print), and sniff `(w, h)` from the first 4–16 KiB of
  `netload.FetchStream` for large `<img>` fetches to reserve layout space
  early (`engine/images.go`, `imagebudget.go`, `paintcache.go`). Estimated
  gain: 50–90% less RAM for oversized/thumbnail photos and zero late layout
  shift for unsized `<img>` tags on slow links (estimate). Effort: small
  (early sniff) / medium (target-size retention). Risk: low. Idea from:
  Dillo.
