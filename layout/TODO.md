# layout — TODO and known gaps

## Basic implementations (see README.md for details)

- **Multi-column layout** (multicol.go): content is laid out as one column
  and cut into line boxes and monolithic blocks, which are then moved into
  balanced columns. Gaps: a block that straddles a column break keeps
  only its first fragment's box (no box fragments in later columns, so no
  background, border or `box-decoration-break` there). Spanners must be
  direct children. `break-before/after/inside` are ignored, as are RTL
  column order and nested multicol fragmentation. Intrinsic sizes of
  multicol containers ignore the columns.
- **Vertical writing modes** (vertical.go): orthogonal flow roots (a block
  container whose vertical writing-mode differs from its parent's) are
  laid out in a rotated logical space. Gaps: all glyphs are set sideways
  (no upright CJK, `text-orientation` ignored). A horizontal element
  nested inside a vertical one is laid out as vertical. In vertical-lr,
  asymmetric borders and padding of descendants paint mirrored. The
  root's intrinsic size contributions to its parent use its logical
  (horizontal) sizes. Grid containers can be vertical roots (rows run
  along the physical x axis); flex/table containers cannot. A vertical
  root element does not change the viewport scroll origin. Abspos
  children of a vertical grid root use the logical (swapped) sizes and an
  unrotated static position (WPT abspos/grid-abspos-staticpos-align-self-
  vertWM-last-baseline-003/004). Grid items whose writing mode is
  orthogonal to a vertical grid root are laid out unrotated
  (alignment/grid-self-alignment, layout-algorithm/grid-item-sizing-
  orthogonal-flows-001). offsetLeft/Top/Width/Height map boxes inside
  vertical roots to physical coordinates (query.go).

## Known gaps

- `box-decoration-break: clone` is ignored (inline fragments are always sliced).
- `vertical-align` on table cells: only top/middle/bottom/baseline (see the
  layout/table gaps).
- Hyphenation (`hyphens: auto`) isn't done. Soft hyphens are break
  opportunities, but no hyphen glyph is drawn.
- `text-overflow: ellipsis` is only handled for LTR lines and only at the
  end of the line (no string values).
- Text is shaped with the gfx/text OpenType shaper. Adjacent text items
  with the same font, shaping options and bidi level are shaped as one
  run (`shapeItems`), so Arabic joins and ligatures cross inline element
  boundaries. Across a font change, Arabic joining is kept with a ZWJ
  context, but Indic syllables are not.
- Bidi: runs are reordered per line (UAX #9 L2). `unicode-bidi` on inline
  boxes inserts the matching control characters (embed, override,
  isolate, isolate-override, plaintext) for level resolution only. Tab
  stops are not applied on lines that contain bidi text.
- Synthesized small caps (0.7 × uppercase) are used only when the face has
  no `smcp`. This is detected by shaping "a" with smcp, since gfx/text has
  no feature query.
- `text-decoration-thickness: from-font` is parsed as `auto` by css, so
  it uses the auto thickness (size/10).
- `position: sticky` is basic: it uses the nearest scroll container or the
  viewport and is constrained by the parent's content box. It ignores
  scroll-padding and nested sticky interactions.
- Abspos grid children: `grid-area` names resolve through the line names
  (`a-start`/`a-end`); `span` against an `auto` line resolves to the
  padding edge. Abspos descendants (not only children) whose containing
  block is a grid container use their grid area; a grid child with auto
  insets is statically placed at its grid area (justify-/align-self).
- Compressible replaced elements (CSS Sizing 3 §5.2.2, intrinsic.go
  `compressedMin`): img/video/canvas/iframe/svg/object with a percentage
  `width`/`max-width`, and form controls (not buttons, checkboxes,
  radios) with a percentage `width`, contribute only border+padding
  (clamped by min-width) to min-content, in block, flex, grid, table and
  shrink-to-fit sizing; grid also compresses the content size
  suggestion, flex only for form controls (Blink). Gaps: the default
  width of a text input is 153px (Blink 185px), checkbox heights and
  video/object default sizes differ between engines.
- Grid: `min-width: min-content/max-content/fit-content` on items resolve
  from the item's content widths. WPT css-grid/grid-flex-spanning-items-001
  expects 300px but Blink and Gecko give 50px (we match the engines). Grid
  lanes (masonry) are not implemented.
- Scrollbars are classic (15px, 11px for `scrollbar-width: thin`, none for
  `none`) and reserve space for `overflow: scroll` and for overflowing
  `overflow: auto`. Overflowing `auto` boxes need a second layout pass (at
  most 3 passes in total, including the viewport scrollbar guess).
  `scrollbar-gutter` is ignored. Set `layout.ScrollbarSize = 0` for
  overlay scrollbars.
- Filters: `url()` filters are ignored. The other functions are applied to
  the layer image covering the current clip, so a blur at the clip edge
  fades against transparent.
- `mask-border-*` is ignored. `mask-clip: no-clip` clips to the border box.
  SVG `<mask>`/`<clipPath>` references must be in the same document.
- `::first-line` is not applied to `::before`/`::after` content or to
  `::marker`. `::first-letter` does not look inside inline-blocks or table
  cells nested inside the block, and has no `initial-letter`.
- Selection painting covers text only. Replaced elements are not tinted,
  and selected line ends are not extended.
- `background-clip: text` is approximated by the border box.
- `background-blend-mode` composites each layer with the backdrop below it,
  not only with the element's own lower layers.
- Form controls are painted in a fixed light theme. `accent-color` is
  honored. `color-scheme: dark` is not.
- Incremental layout (incremental.go, prebuild.go, restyle.go; see the
  dogfix-layout-incremental section below). SetScroll never relayouts nor
  rebuilds the display list: spatial nodes are evaluated at paint time.
- Quirks mode: html/body fill the viewport, auto-height blocks are skipped
  when resolving percentage heights, and the UA default margins of the
  first/last child of body and table cells are ignored. The cascade
  origin is not recorded, so "UA default margin" is recognized by value
  (the element's default em margin, e.g. p 1em, h1 0.67em) and only for
  direct children (Blink also lets the quirk pass through nested empty
  margins).
- HitTest returns elements, never text nodes (TextPositionAt returns text
  positions). For pseudo-element boxes it returns the originating element.

- Container queries (container.go, added by the css owner): after each
  layout pass `containerPass` hands the content-box sizes of
  `container-type: size | inline-size` boxes to
  `style.Resolver.SetContainerSizes`; when a size changed and styles used
  container queries, styles are dropped and the document is laid out
  again (at most 4 extra passes, not counted against the scrollbar
  passes). Chromium interleaves style and layout per container instead;
  a full relayout per pass is the simple, non-invasive version.
  Inline-size containment is applied to intrinsic widths
  (`inlineSizeContained` in contentWidths: container-type size /
  inline-size, contain: size / inline-size). Gaps: block-size containment
  (`container-type: size` / `contain: size` with `height: auto` should be
  as tall as if empty) is not applied; vertical writing-mode containers
  report physical sizes; table and replaced boxes are not contained.

## Implementation limits (robustness)

- Box tree depth is capped at 600 (`maxBoxDepth`). Deeper content is
  flattened into text runs of the last box. Layout recursion is capped at 900.
- At most 2M boxes, 10k floats per BFC and 20k table columns.
- A work budget (64 × boxes + 100k box layouts) turns every further layout
  into an O(1) approximation, so pathological inputs always terminate.
  Nested flex/grid/table items use a per-box layout cache, so normal
  nesting stays linear.
- All lengths are clamped to ±1e7 px and NaN/Inf become 0. Layout and Paint
  recover from internal panics and record them in `Tree.err` (checked by
  the tests).
- Interruptible layout (SECURITY_STATUS top 9, interrupt.go): `Layout`
  polls `dom.Document.InterruptHook` every 1024 steps (boxes built, laid
  out or put in the display list, inline items collected/shaped, line
  segments, 32 KiB shaping pieces, 64 KiB line-breaking pieces). When it
  fires, layout unwinds and `Layout` returns nil, so the engine keeps its
  previous tree and lays out again next time (no engine change was
  needed: `layoutTree` already ignores a nil tree and keeps `treeVer`).
  The tree stops polling once `Layout` returns. foreignObject layouts do
  not poll (they are cached). Remaining non-polled single steps on a
  20 MB paragraph: whitespace processing, break tailoring, bidi and
  cluster passes (each ~0.1–0.2 s at that size), and HTML parsing.
- Painting (`Tree.Paint`) does not poll: it only runs from engine frames,
  never inside a binding. A forced relayout reuses the unchanged subtrees
  of the previous tree (incremental.go), but still walks the whole tree a
  few times (clean walk, overflow, spatial nodes), so a write+read loop on
  a 13k-element page costs ~25 ms per read; each read is interruptible.
- Quadratic paths fixed for the interrupt probes: `sliceGlyphs` rescanned
  an item's glyphs from the start for every line (100k words: minutes →
  0.5 s); `emergencyCut` grapheme-segmented the whole rest of a long word
  per line (30k letters: ~30 s → 0.6 s); float placement scanned all
  floats per query (pruned list, 100k floats 22 s → ~4 s, 40k: 0.9 s).
  Deep `<table><tr><td>` nesting (parser-capped at 512) is still ~5–10 s,
  spent in css descendant matching of deep ancestors (css/style owners).

## Cross-package needs

- svg: none. The hooks `RenderSVG`, `SVGIntrinsicSize`, `SVGHitTest` and
  `RenderSVGDocument` are wired by the embedder (cmd/render, engine). Masks
  and clip paths reuse `RenderSVG` to render `<mask>`/`<clipPath>` children.
- engine/svg: `RenderSVGDocument(doc, w, h, res)` gets the destination in
  device pixels and has no scale parameter, so at DPR > 1 an SVG image
  without viewBox *and* without an absolute width/height (laid out at the
  destination size, not scaled) is laid out in device pixels and its
  content looks DPR times smaller. Images with a viewBox or an absolute
  intrinsic size are scaled correctly (svg.imageScale). Fix: a hook
  variant that passes the device scale through to
  `svg.RenderOptions.Scale`.
- engine: call `Tree.SetScroll(nil, x, y)` and translate the canvas by
  (-scrollX, -scrollY) before `Paint`. Fixed-position content compensates
  for the viewport scroll by itself. The viewport client size (without the
  classic scrollbar) is `ScrollInfo(nil)`'s clientW/clientH. Frame
  hit-testing can use `Tree.FrameAt(x, y)`, which honors transforms, in
  place of `HitTest` plus `BorderBox` (engine/frames.go frameAt).
- style: animations need the `Resolver.Override` hook and
  `Resolver.InvalidateStyles` described in anim/README.md.

## Bugs found in other packages

1. **css: `InitialStyle()` keeps medium border/outline widths with style
   `none`.** css/properties.go:182 (`buildInitialStyle`) stores
   `BorderTopWidth = 3` (and the other sides, plus `OutlineWidth = 3`) while
   the style is `none`. CSS says the computed width is 0 when the style is
   none/hidden. The cascade's fixup zeroes it for elements, but code that
   starts from `InitialStyle()` (anonymous boxes) gets 3px borders.
   Repro: `cs := css.InitialStyle(); fmt.Println(cs.BorderTopWidth, cs.BorderTopStyle)`
   prints `3 none`.
   Workaround: `layout/fc.Border` treats none/hidden as 0.
2. **css/ua.css: `th` is not centered.** css/ua.css:174 has only
   `th { font-weight: bold; }`. The HTML rendering section (and all
   browsers) also apply `text-align: -internal-center` (centered unless an
   author rule changes it). Repro: `<table><tr><th>wide header</th></tr><tr><td>xxxxxxxxxxxxxxxxxxxx</td></tr></table>`
   renders the header left-aligned.
   Workaround: layout/hints.go centers `th` whose text-align equals its
   parent's.
3. **css/ua.css: `table[border]` cells get black borders.** css/ua.css:197-200
   sets `border-width: 1px; border-style: inset` on the cells but no
   color, so the cells use `currentColor` (black). Browsers give them
   `border-color: inherit` (gray, from `table { border-color: gray }`).
   Repro: `<table border=1><tr><td>x</td></tr></table>` shows black inset
   cell borders.
   Workaround in layout/hints.go.
4. **style/css: no HTML presentational hints.** The style system ignores
   `width`/`height` on img/table/td/col, `bgcolor`, `align`, `valign`,
   `cellpadding`, `cellspacing`, `border` on table/img, `hspace`/`vspace`,
   `<font color/face>`, `<body text/bgcolor/background>` and `hr size/color`.
   Repro: `<img src=x width=100>` computes `width: auto`.
   Workaround: layout/hints.go maps them onto a clone of the computed style.
   It cannot tell an author's explicit initial value from the default, so
   the hints apply only while the property still has its initial value.
5. **style: deep documents lose inheritance.** style/style.go:306
   (`maxDepth = 4096`): beyond that depth `Style(n)` is computed with a nil
   parent, so inherited properties reset to their initial values. This is
   not a crash; layout caps the box tree at 600 levels anyway.
6. **gfx: layers cannot apply filters.** gfx.LayerOptions (gfx/canvas.go:900)
   only has Opacity/Op/Mask. CSS `filter` needs a per-layer hook. Layout
   applies the gfx/filter functions to `Canvas.Target()` in place just
   before `PopLayer`, which relies on Target() returning the layer image.

7. **style/hints.go: canvas width/height attributes are mapped to CSS
   `width`/`height`.** style/hints.go:286 lists `canvas` with img/video/
   iframe/embed/object for `dimHint`. In HTML (§15.4.3) only img, video,
   embed, iframe, object and input type=image get dimension hints; the
   canvas attributes set the bitmap size, which is the natural size (and
   `aspect-ratio: auto w/h`). Repro:
   `<canvas width=600 height=200 style="max-width:150px;display:block">`
   is 150x200 instead of 150x50 (oracle block/replaced-canvas-ratio,
   block/replaced-min-max-ratio). Fix: drop "canvas" from that case (keep
   the aspect-ratio mapping). layout/hints.go no longer maps them either.

## Requests from integration

Done: frames are painted through `resource.FrameProvider.PaintFrame` at the
replaced element's place in the paint order (paintrepl.go), and
`Tree.FrameAt` / `Tree.ContentBox` support hit-test delegation. The
engine's overlay fallback (engine/frames.go paintFrames) is now disabled.


1. **Paint nested frames through `resource.FrameProvider`.**
   `resource.FrameProvider` (resource/resource.go) is implemented by the
   engine's provider. In `layout/paintrepl.go`, the `case replIframe` branch
   (it currently fills the content box white) should become:
   ```go
   case replIframe:
       if fp, ok := t.res.(resource.FrameProvider); ok && fp.PaintFrame(p.c, b.node, content) {
           break
       }
       p.c.FillRect(content, solid(white))
   ```
   Call it at the replaced element's normal place in the paint order, with
   the current transform, clip and opacity layers applied. That way content
   positioned over an iframe covers it, and transforms/opacity/border-radius
   clipping apply to the frame. `content` is the frame's content box in user
   space. PaintFrame clips to it itself and paints the child document's
   canvas background.
   Until this is done, the engine paints frames that layout did not paint
   (it records PaintFrame calls) as an overlay after `Tree.Paint`, on top of
   everything. That breaks stacking and clipping (for example, a sticky
   header scrolled over an iframe is covered by the iframe).
   `<frame>`/`<frameset>` need the same branch. Frameset layout itself is
   not implemented.

## Site-compat findings

Both fixed: (1) cell content positions were reset by `cellItem.Layout` even
when the item layout cache skipped relayout, so the vertical-align shift
was applied twice (layout/zz_valign_test.go); (2) gfx/text now applies
GSUB ligatures, and layout's font cache is keyed by
`FontDB.Generation()`, so web fonts that arrive after the first layout are
used (the go.dev icons failed for that reason, not only for ligatures).


1. **`vertical-align: middle` (and `bottom`) in table cells is applied
   twice.** Cell content ends up at the bottom of the cell (middle) or below
   it. Repro:
   ```html
   <table style="border:1px solid"><tr>
   <td style="vertical-align:middle;background:#eef"><div><img src="x.png" width=50 height=20></div></td>
   <td style="vertical-align:middle">middle text</td>
   <td>1<br>2<br>3<br>4<br>5<br>6</td></tr></table>
   ```
   Expected: the image and "middle text" are centered vertically. Actual:
   they sit at the bottom edge (offset = 2 × (cell height − content
   height) / 2). Seen on Wikipedia (the ambox "?" icon is drawn 180px
   below its message box, over the article text) and Hacker News (the
   default `vertical-align: middle` of `<td>` together with
   `.title { overflow: hidden }` clips the story titles).
2. **Ligatures (`liga`) are not applied, so icon fonts show their ligature
   names.** This is gfx/text shaping (GSUB lookup type 4), reported here
   because layout drives shaping. Repro: load Material Icons
   (`https://fonts.googleapis.com/css?family=Material+Icons`, a woff2) and
   render `<span class="material-icons">home</span>`. Measured width is
   96px at 24px (4 glyphs) instead of 24px (1 ligature glyph). Seen on
   go.dev: the nav shows "Why Goarrow_drop_down", "Docsarrow_drop_down".

## Performance hot spots (engine pipeline benchmark)

Profile note (dogfix-webapi-perf, 2026-12-23, live github.com with the
working tree of that day): `layout.(*carrier).shallowEq` -> `reflect.DeepEqual`
(layout/incremental.go, `Tree.carry` / `carrier.match`) was 49% of CPU on
the file view (net/http/server.go: 60 s to idle, 48 s loop stall) and 34% on
an issue page; most of it from forced layouts (`getBoundingClientRect`,
`getComputedStyle(...).width`). A field-wise comparison of the compared
structs instead of reflection would remove most of it. (Done: shallowEq
compares style pointers first and then uses css.DiffStyles, and prebuilt
subtrees skip the comparison entirely.)

Measured with `go test ./engine -run '^$' -bench 'Pipeline$|ScrollFrame'
-benchtime 3x -benchmem` (engine/pipeline_bench_test.go: ~5.6k-element
stress page, 1280x800, DPR 1; engine/tiles_test.go; AMD Ryzen 5 8540U).
Wall times are noisy (shared machine); cpu-ns/op and B/op are steadier.

Done (2026-12):
1. **Outer box-shadow hole bounded** (paintborder.go `paintOuterShadows`):
   the even-odd hole's outer rect reaches |offset| + spread + the blur
   reach (3σ·deviceScale + 4 device px, divided by the transform's
   smallest singular value, `minScale`) instead of 1e5, so `ClipPath` no
   longer rasterizes a clip-box-sized mask per shadowed box. Inset shadows
   were already bounded. PaintViewport 131 → 29-36 ms CPU, 68.8 → 3.3 MB;
   PaintFull 17.0 s → 0.40 s CPU, 10.77 GB → 37 MB.
3. **addPseudo uses `Resolver.PseudoBox`** (build.go): no ::before/::after
   style is computed unless a rule targets it. Relayout 194.7 → 148 MB/op;
   A/B at GOMAXPROCS=2: ~600 → ~425 ms CPU (-30%). ::marker,
   ::first-letter/-line, ::selection, ::placeholder callers unchanged.
5. **Effect-group layers bounded by ink** (paint.go `push`,
   `groupBounds`/`itemInk`/`growFilters`): before pushing the layer the
   clip is narrowed (pixel-aligned, mask-free ClipRect) to the device-space
   union of the group's items (rect + inkMargin + 4, collapsed table
   borders + max border width), nested groups grown by their blur /
   drop-shadow reach (`filter.BlurMargin`), memoized per paint (linear).
   Unknown extent (dCanvas, `<video>` posters, non-finite/huge transforms,
   unterminated ranges) keeps the clip-sized layer; empty groups are
   skipped. ScrollFrame effects/direct 85.6 ms / 19.4 MB → ~36 ms / 3.1 MB
   (compositing no longer shows in the profile).
   Tests: layout/paintbounds_test.go compares against the unbounded paths
   (`boundShadowHole` / `boundEffectLayers` = false) at several DPRs/scrolls.

Open:
2. **Culling walks every display item** (paint.go `visibleItem`):
   `inkMargin` + `docRect` run for all ~10k items of the document on every
   Paint, even for a 800 px viewport (~20% of PaintViewport CPU). Cache
   each item's document-space ink rect per paint generation, or keep a
   coarse y-bucket index of top-level items. Not done.
4. Layout proper (warm style cache) is ~89 ms; the biggest subtrees are
   grid intrinsic sizing (`grid.contentWidths` → `lctx.contribution` →
   `tableWrapperWidth` / `table.IntrinsicWidths`, 22% of Layout), line
   breaking (`runLines`/`lineBreaker.finish`, 11%) and box tree building
   (10%). `lctx.font` map lookups (fontKey struct hashing) show up at 1-2%.
   GC is ~25% of Layout CPU (292k allocations per layout).
6. painttext.go `shadowRun` (text-shadow) rounds the shadow offset
   `m.ApplyVec(offset - k)` to whole pixels where k depends on the clip
   box size, so rotated text-shadows shift by a subpixel depending on the
   clip (tiles, layers). Harmless but makes such output clip-dependent.

## Requests from svg

**foreignObject rendering: done** (layout/foreign.go, README "SVG
foreignObject"). `layout.PaintForeignObject` and
`layout.HitTestForeignObject` implement the svg/foreign.go hooks. The
engine must call `layout.InstallSVGHooks()` (or set
`svg.RenderForeignObject` / `svg.HitTestForeignObject` itself) in
`engine/svgwire.go`; cmd/render already does.

## Requests from text shaping

All eight requests are done (2026-12):
1. Features: `fontFeatures` (fonts.go) maps font-variant-* and then
   `font-feature-settings`. Synthesized small caps only apply when the face
   has no smcp (see Known gaps).
2. Variations: `font-variation-settings`; `font-optical-sizing: none`
   pins opsz to the axis default.
3. Language: the inherited `lang` goes into `ShapeOptions.Language` and
   into the shaping cache key.
4. Glyph X/YOffset are kept by all slicing paths and hashed in bands.go.
5. Line breaking (`insideCluster`, emergency cuts) never splits a cluster.
6. selection.go converts offsets with the UTF-16 helpers, and divides a
   ligature's advance evenly among its grapheme boundaries. A cluster made
   of several glyphs stays whole.
7. Whole bidi level runs are shaped across inline items (`shapeItems`) and
   sliced by cluster.
8. Color glyphs are not recolored. Text-shadow paints only outline glyphs
   (`shadowRun` when `text.IsColorGlyph`).

Tests: layout/textshape_test.go.

Open (gfx/text): itemization gives a Common-script run the script of the
text before it, even when the run falls back to another face. An emoji
after Devanagari or Bengali text is then shaped with the Indic shaper,
which breaks ZWJ sequences and flags apart: `हिन्दी 👩🏽‍💻 🇯🇵` in FreeSerif
draws woman + swatch + laptop and the letters "J P". Arabic, Hebrew and
Latin are fine. Fix: use the Common script, or reset it at a face change,
for runs whose face differs from the preceding script run.

## Oracle findings

Differences from headless Chromium found by the differential harness
(`go run ./cmd/oracle -filter <case>`; cases in `testdata/oracle/<case>.html`
+ `.json`, marked `known_failure` so a fix shows up as XPASS — then delete
the `known_failure` line). Viewport 800x800, DPR 1, `layout.ScrollbarSize = 0`.
Rects are border boxes `[x, y, w, h]` in document px, rounded.

Fixed (box-level): block/aspect-ratio, sites/video-grid, sites/form-grid,
block/margin-collapse-empty-block, hit/empty-and-margin-areas,
block/quirks-body-height, flex/absolute-child, position/absolute-rtl,
hit/block-links. sites/video-grid carries `tolerance: 1`: the remaining
difference is Blink's LayoutUnit (1/64 px) snapping of fr track sizes and
of ratio-derived heights (242.67px tracks → 136/137px tall cards).

Fixed (inline/text/paint, 2026-12):
- Font metric rounding (`roundFontMetrics`): ascent, descent and line gap
  are rounded separately, and half-leading is floored on the ascent side.
- overflow:clip and text-overflow:ellipsis now keep scrollWidth
  (`ellX1`, the clipsOverflow scroll size). Line boxes take part in the
  block extent of scrollable overflow.
- List markers (markers.go): Blink's disc/circle/square geometry, outside
  and inside positions, and the marker's share of the first line's height.
- Groove/ridge/inset/outset colours follow Blink's Color::Dark/Light
  (`border3D`).
- Text decorations: Blink thickness, underline position and band
  snapping.
- Tab stops, text-indent each-line/hanging, the break-spaces wrap
  opportunities, no break after "/" before an ASCII letter or digit,
  overflow-wrap:anywhere in min-content, nowrap boxes containing
  white-space:normal spaces, bdo/bidi-override, RTL inline box extents,
  and ::first-line styles on child spans and after atomic inlines.
- Text item widths are ceiled to 1/64 px (`ceilLU`), as Blink does.

## Requests from webapi

Both done: `Tree.GridTracks` and `Tree.BoxEdges` (layout/query.go).
`Tree.GridLineNames` adds the track-list line names of each resolved
line; webapi (`gridLineNamer`) uses it for resolved grid-template-*
values.

- **Used grid track sizes.** getComputedStyle's resolved value of
  `grid-template-columns`/`grid-template-rows` on a grid container is the
  list of used track sizes, implicit tracks included (Chromium:
  `30px 20px 20px`). Please add
  `func (t *Tree) GridTracks(n *dom.Node) (cols, rows []float64, ok bool)`
  (px, untransformed, in track order; ok=false if n is not a laid-out grid
  container). webapi (cssom_used.go, interface `gridTrackSizer`) detects it
  by type assertion and uses it with no further change; oracle case
  css/grid-template-resolved-content (known_failure) should then XPASS.
- **Used box model.** webapi rederives margins/paddings for
  getComputedStyle from BorderBox/ContentBox and percentage resolution. An
  exported `func (t *Tree) BoxEdges(n *dom.Node) (margin, border, padding
  [4]float64, ok bool)` (top, right, bottom, left; used values, scrollbar
  gutters NOT included in padding) would make auto margins of flex/grid
  items and transformed boxes exact.

- **::highlight() painting (CSS Custom Highlight API).** webapi now has
  `CSS.highlights` (webapi/highlight.go). For painting, the engine/layout
  can read `(*webapi.Window).Highlights() []webapi.CustomHighlight` (Name,
  Priority, Type, and Ranges as dom boundary points: StartContainer,
  StartOffset, EndContainer, EndOffset; in registration order) on the
  event-loop goroutine. `HighlightsGeneration() uint64` changes on every
  registry or Highlight change, and that change requests a render (DOM
  edits that move live ranges do not change it, so resolve ranges again
  per paint or per layout). Suggested data flow: a
  `Tree.Highlights []layout.Highlight{Name string; Priority int; Ranges
  []Selection}` set by the engine before paint, painted like the selection
  (selection.go `fragSelection`), with each name's ::highlight(name) style
  (only color, background-color, text-decoration, text-shadow,
  -webkit-text-stroke-color/-webkit-text-fill-color apply). Overlaps:
  higher priority on top; at equal priority the one registered later.
  Skip ranges whose containers are not in the tree, and collapsed ranges.
  Layer order (css-pseudo-4): custom highlights paint below ::selection
  and above spelling/grammar errors. The ::highlight(name) style needs css
  support (see css/TODO.md).

## Race/flake findings (lab)

Status: fixed. The bound scales with `raceSlowdown`
(racebuild_{on,off}_test.go) and, in normal builds, with a calibration
loop timed next to each layout run (`perfCalibration`; skipped when the
machine is >4x slower than the reference). `<img>` boxes now take the
engine's current request through the optional `ElementImageProvider`
(replaced.go `loadImage`, foreign.go `valid`) instead of guessing the
first srcset candidate.

Open (layout owner): `painter.resolveImage` / `prefetchImages` pass the
box's element to `res.Image` for CSS images; for an `<img>` element
(`<img style="background:url(bg.png)" src=fg.png>`) the engine answers
with the element's own image, so the background shows fg.png. Pass nil
(or the element only for `content:`-less replaced cases) for CSS url()
images.

* `TestPerformance2000Elements` fails under `-race` (443 ms vs. the 100 ms
  bound; the race detector slows code 5-20x). It already skips the bound
  with `-short`; also skip it in race builds (a `//go:build race` const, see
  js/review_race_test.go or svg/racebuild_on_test.go). No data races in
  layout (`go test -race -count=5 -cpu 1,2,8 ./layout/...`).

## Independent review (Neon) findings (2026-12-23)
- M8 fixed (`TestNeonVerticalDescendantContainerSize`): `containerPass`
  records physical container sizes for boxes laid out in a vertical root's
  rotated space (see css/TODO.md for the rest of the review).

## Request from style (dogfix-style, 2026-12-23): paint-only restyle

The resolver now restyles only what element state / class changes reach
and reports, through `style.Resolver.Settle()` and `PaintChanges()`, the
elements whose computed style changed in paint-level properties only
(`css.DiffStyles` == `css.StylePaint`). engine/render.go `layoutTree`
skips relayout when nothing changed, and for paint-only changes calls
`RestylePaint(nodes []*dom.Node) bool` on the `*layout.Tree` if it
implements that method (checked with a type assertion, so nothing breaks
until it exists). Wanted: swap the new styles into the boxes of those
elements (principal and continuation boxes, text boxes, anonymous boxes
that inherit from them, ::before/::after/::marker boxes via
`Resolver.PseudoStyle`) and refresh their display-list items; return false
(full relayout) when unsure, e.g. a stacking-context change.

## dogfix-layout-box (2026-12-23): dogfood fixes and what is left

Done: body→viewport overflow propagation (build.go `propagateOverflow`:
the root box carries the viewport's overflow, body's box gets a clone with
overflow: visible); stacking contexts with blending descendants are
isolated groups (`Box.isoGroup`); intrinsic keywords and `stretch` for
min/max-width of flex items, `width: stretch` (-webkit-fill-available,
-moz-available) for flex items, floats, inline-blocks, abspos and replaced
boxes; `content-visibility: hidden`; sticky table rows/cells; BFC roots
with a percentage height that behaves as auto contain floats; select and
range with appearance: none; video without a frame; iframe scrolling=no
(`Viewport.NoScrollbars`).

Left:
- Incremental layout (for dogfix-layout-incremental): the root and body
  boxes' styles are fresh clones on every build when overflow is
  propagated, so they compare by value (`reflect.DeepEqual`) in `carry`
  and anonymous children of body miss the anon-style cache. Passing the
  old box index into the builder and reusing the old clone when it is
  equal would keep the pointers stable. Any paint-only restyle
  (`RestylePaint`) must not swap the resolver's style back into those two
  boxes (it would undo the propagation); re-derive with `propagateOverflow`
  or relayout when root/body change.
- `::-webkit-slider-thumb` / `::-webkit-slider-runnable-track` (and the
  `::-moz-range-*` aliases) are not parsed by css, so an appearance: none
  range paints the element's own background plus the default (accent
  colour) thumb; thumb styles (size, colour, radius) are ignored.
- `contain-intrinsic-size` is an ignored property in css, so
  `content-visibility: hidden` boxes always size as empty;
  `content-visibility: auto` lays out and paints normally (it is a BFC,
  stacking context and containing block, but its paint containment clip
  is not applied and off-screen content is not skipped). `contain: size`
  itself is not implemented (see the container-query entry above).
- `height: stretch` / `-webkit-fill-available` is treated as auto.
  `min-width`/`max-width: fit-content(<length>)` is treated as fit-content.
- Select listboxes (`multiple`, `size` > 1) still paint the drop-down
  chevron.
- Video controls are a plain strip with a play symbol (no timeline).

## dogfix-layout-inline (2026-12-23): dogfood fixes and what is left

Done: intrinsic sizes round each text item up to 1/64 px like the line
builder (no spurious text-overflow ellipsis); outlines of plain inline
boxes; lines whose first content does not fit beside floats move below
them (floats at the line start are placed first); legacy `-webkit-box`
(orient/align/pack, inline children wrapped, not blockified) and
`-webkit-line-clamp` (lineclamp.go); ex/ch/cap/ic from font metrics
(fontunits.go); bidi-shaped, direction-aware text in inputs/textareas;
RTL text-overflow ellipsis; RTL root overflow past the right edge is not
scrollable. Left:
- RTL scrolling: overflow to the left of an RTL viewport (and of RTL
  scroll containers) is still unreachable; right overflow of RTL scroll
  containers still counts as scrollable. Needs negative scroll offsets.
- `-webkit-line-clamp`: lines are counted in layout order through
  `lctx.clamp`; the layout cache is disabled inside clamp boxes
  (`l.noCache`). Unprefixed `line-clamp` is not parsed (Chromium 156
  ignores it too). Blocks without lines after the clamp point still make
  `more` false (no ellipsis) — Blink treats any following content as cut.
- Line breaking: "cherry-pick-3f2a" breaks after "cherry-" where
  Chromium breaks after "pick-" (oracle: plain 260px div); a lone inline
  span at the end of a long paragraph reports 2 client rects (Chromium 1).
- (dogfix-layout-incremental: the stale frag style after a paint-only
  change on font-relative-units-metrics.html no longer reproduces; the
  page passes the differential on several seeds.)

- Oracle note (coordinator): the `#cs` probe (10cap, default sans-serif) was removed from
  testdata/oracle/fonts/font-relative-units-metrics.json because it is environment-dependent: on lab pc4
  Chromium gives 300px and we give 292px (cap ratio 0.75 vs 0.73), while it matched on the laptop. Likely
  a different default sans-serif face on that host (our font matching vs fontconfig). Investigate the
  sans-serif face choice on pc4 and restore the probe.

## dogfix-layout-incremental (2026-12-23): layout reuse

How a Relayout reuses work (incremental.go has the full invariants):
- Prebuild (prebuild.go): before building, a walk over the DOM marks the
  old boxes whose whole subtree would build the same: same computed style
  pointers (`Box.src`), attribute signatures, pseudo-element style
  signature (::before/::after/::first-letter/::marker/::first-line) and
  flat-tree child signature, and nothing volatile inside (counters other
  than list-item, quotes, vertical writing modes, collapsed table
  borders, ::first-letter, non-image replaced content). The builder puts
  those old boxes straight into the new tree (`builder.prebuilt`).
- Carry-over: the rebuilt tree is matched against the old one; equal
  subtrees keep their boxes and layout results. Paint-only style changes
  carry too (`paintCompatible`, `swapStyles`).
- Layout cache (`Box.lc`, keyed by width, containing block size, forced
  height, margins and float context) answers a carried box's layout
  without descending; the per-pass item memo (fcglue.go) keeps
  measurements of carried flex/grid/table items (pending until settled,
  `settlePending`, also before abspos layout, `settleBeforeAbs`).
- RestylePaint (restyle.go) answers the style owner's request above: the
  engine calls it with `Resolver.PaintChanges()`; boxes get the new
  styles in place, overflow is recomputed when a transform changed, and
  it refuses (full Relayout) on anything it cannot prove: root/body,
  display changes, continuations, ::first-line, scroll/doc size or
  viewport scrollbar changes. The display list is rebuilt lazily.
- Display list: after a Relayout it is built on first use
  (`Tree.displayList()`); Layout() without a previous tree still builds
  it eagerly because tests read `tr.dl`.
- Item memo (fcglue.go): a measurement answered from an entry that is
  not the subtree's current state now marks the box pending, so it is laid
  out again that way at the end of the enclosing layout unless a later
  call supersedes it. Before, flex callers that keep an item as measured
  left it in the state of an older layout (a `height: 100%` child of a
  stretched flex item kept its unstretched height in fresh layouts too).
- engine/render.go keeps the previous tree across CSS/Web animation
  frames (`animGen`): only resource arrivals (resGen bumps other than
  animations) and a failed RestylePaint lay out from scratch.

Checks: TestIncrementalDifferential / FuzzIncremental compare every
incremental layout (and RestylePaint step) with a from-scratch layout of
the same DOM: box geometry, fragments, glyphs, display list and pixels
(incremental_test.go). Benchmarks: incremental_bench_test.go
(ForcedLayout, PaintOnlyChange, RestylePaint, ScrollLinked).

Measured (lab, 16-thread Zen3, engine TestPerfPage; e69a42f without
layout reuse vs now, and now with reuse disabled in render.go):
shopping forced-layout-full-restyle 150–190 → 25–30 ms per write+read
pair (160–200 ms with reuse disabled); scroll-linked-restyle-jank frame
p95 1.7–2.9 s → 50–97 ms, mean 32–44 ms (2.2 s / 470–570 ms disabled);
pkg.go.dev hover 370–382 → 75–78 ms per move (103 ms disabled); amazon.com
hover 260–360 → 190–300 ms (noisy: tile repaint, JS and style dominate).

Left:
- The clean walk is O(document) on every Relayout (~10–20% of a forced
  layout on big pages, mostly `Resolver.PseudoBox` lookups). Wanted from
  style: a per-element style generation or dirty bit (set when the
  computed style of the element or of one of its pseudo-elements is
  recomputed), so the walk can stop at clean subtrees.
- Whole-tree passes still run per layout: computeOverflow, spatial node
  assignment, box index, subStats, prefetchImages, containerPass,
  gutter collection. Making them incremental (dirty ancestors only) is
  the next step for large pages; flex containers with many items
  re-run the flex algorithm even when only one item changed.
- css.DiffStyles: `visibility: collapse` should count as layout-affecting
  (table rows/columns); today RestylePaint relies on carry refusing it.
- Counters other than list-item and quotes make a subtree volatile (never
  prebuilt); style changes that affect counters outside the subtree are
  handled by rebuilding.
- The display list is rebuilt whole after each change (lazily); an
  incremental display list would remove the paint side of hover cost
  (amazon hover is dominated by tile repaint, JS and style, not layout).
- display.go owns `buildDisplayList`; the lazy wrapper lives in
  incremental.go. If display.go is split, keep `displayList()` the only
  reader of `t.dl` outside tests.
- A gfx/text note: glyph choice depends on the language (locl), so a box
  laid out for one language must not be carried into another; NoteMutation
  flags lang changes and moves across language regions (`langDirty`).
