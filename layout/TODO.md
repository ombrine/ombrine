# layout — TODO and known gaps

## Basic implementations (see README.md for details)

- **CSS anchor positioning** (anchor.go): anchored abspos/fixed boxes are
  placed after their containing block's content, anchors resolved by name
  with the acceptable-anchor rules (inside the containing block, laid out
  before the box; abspos queues sorted in tree order), position-area,
  anchor()/anchor-size(), anchor-center, position-try-fallbacks (tactics,
  @position-try, position-try-order; at most 16 options per layout; last
  successful option remembered at rendering updates), position-visibility,
  and scroll compensation by painting the box in its default anchor's
  scroller's spatial node (fixed boxes anchored in the document: the root's
  or a one-axis fixed node). Gaps: anchors in vertical writing-mode
  containing blocks resolve in the logical space without mapping the
  sides (anchor-position-writing-modes-001: 864 of 1296 subtests); anchors
  under transforms use untransformed geometry; sticky anchors use their
  unstuck position; fallback choice uses scroll 0 (not the scroll
  snapshot); implicit anchors only for ::before/::after (no popover
  invokers, no top layer, so popover-anchor tests fail); a scroll
  container nested between the anchor and its nearest scroller is
  compensated only through that nearest scroller's spatial chain; the
  default scroll shift does not reach the inset-modified containing block
  for the fallback decision.

- **Multi-column layout** (multicol.go): content is laid out as one column
  and cut into line boxes and monolithic blocks, which are then moved into
  balanced columns. Gaps: a block that straddles a column break keeps
  only its first fragment's box (no box fragments in later columns, so no
  background, border or `box-decoration-break` there). Spanners must be
  direct children. Forced column breaks (`break-before/after: column |
  always`) and RTL column order are supported; `break-inside: avoid`,
  page breaks and nested multicol fragmentation are ignored. A
  non-monolithic block taller than its content (a specified height)
  contributes only its lines' extent to the column height. Intrinsic sizes of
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
- `background-clip: text` (bgcliptext.go) masks the text-clipped layers
  with the glyph coverage of the box's text (own, descendants',
  ::before/::after, atomic inline descendants), rendered per paint into a
  device-space mask bounded by the box and the canvas clip. Gaps: text
  decorations and text shadows are not part of the mask (the
  -webkit-text-stroke area is, whatever its color, as in Blink); text of
  nested scroll containers is not clipped by their overflow in the mask;
  the mask is not cached across frames. `-webkit-text-fill-color` fills
  glyphs (painttext.go).
- `-webkit-text-stroke` (painttext.go): glyph outlines are stroked after
  the fill (or before it with `paint-order: stroke`), miter joins limit 4,
  text-shadow cast by the fill only (all as Chromium; oracle
  paint/webkit-text-stroke). Gaps: selected text uses the ::selection
  color for the fill and for a currentcolor stroke, but ignores
  -webkit-text-fill-color/-webkit-text-stroke-* set in ::selection itself
  (and an explicit element fill color that Blink would keep); color
  glyphs (emoji) with a stroke are untested; strokes wider than 32
  device px, or glyphs over 256 device px, skip the stroked-glyph mask
  cache (gfx/text/strokemask.go) and stroke the run path on every paint;
  symbols (list markers,
  paintSymbol) and labels (drawLabel, form controls) are not stroked;
  vertical-writing-mode text uses the same path but is untested.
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
- Grids (gridmem.go): at most 10000 explicit tracks per axis and lines
  clamped to ±10000 (Firefox's clamp; Blink allows 100k tracks but sizes
  ranges of tracks, not tracks). Grids being laid out at the same time
  (nested in each other's items) share a meter of 512k tracks; a grid that
  does not fit gets a smaller line clamp (at least 16). What grid boxes
  keep (used track sizes, line names, abspos track edges, adopted subgrid
  tracks) counts against 32 MB per document; beyond it a grid keeps no
  track data (abspos children use the padding box, getComputedStyle the
  computed track list) and grid items are not subgrids. Known cost left:
  a grid in progress still holds one `track` (64 B) per track; sizing
  ranges of tracks as Blink does would make that per range.
- Anchor lookups (anchor.go anchorTarget) filter the candidates once per
  name, containing block and tree scope and search them by tree order;
  their steps are budgeted per pass (32 × boxes + 1M), beyond which
  anchor() finds nothing (fallback values).
- Abspos registration (registerAbs) and old-box matching (carrier.find,
  per-parent index beyond 32 children) are linear in the number of
  siblings.
- Memory per box is 3.4-5.8 KB of Go heap (style, box, display list) and
  is charged to no budget: 2M boxes allow ~10 GB for one document. One
  long paragraph peaks at ~270 B of heap per byte of text during layout
  (2 MB of text: ~550 MB; glyphs are 80 B each but a minority). A
  per-document layout memory budget needs an engine-side process budget
  to pair with (not done).
- A work budget (64 × boxes + 100k box layouts) turns every further layout
  into an O(1) approximation, so pathological inputs always terminate.
  Nested flex/grid/table items use a per-box layout cache, so normal
  nesting stays linear.
- All lengths are clamped to ±1e7 px and NaN/Inf become 0. Layout and Paint
  recover from internal panics and record them in `Tree.err` (checked by
  the tests).
- Interruptible layout (docs/security-status.md top 9, interrupt.go): `Layout`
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
- gfx/text (shape cache): keying shaped runs by database generation makes
  every web font change reshape all text laid out again, also text whose
  families did not change. Keying by the matched faces' identity alone
  (stable IDs for a segment face of an unchanged family) would keep them.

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

- webapi (wpt-color-values, 2026-12-23): absolutely positioned boxes whose
  containing block has a vertical writing mode get a wrong static/inset
  position. In css/cssom/getComputedStyle-insets-absolute.html and -fixed
  (about 48 subtests each, all `vertical-lr`/`vertical-rl` containers), a
  box with `top: auto; bottom: 3px` inside a 184px-tall vertical-lr
  container gets offsetTop 421 where 197 is expected, so the used insets
  returned by getComputedStyle are off. getComputedStyle-insets-grid also
  needs the grid area as the containing block of an abspos grid child.

- css (wpt-calcsize, 2026-12-23): `calc-size()` (CSS Sizing 4 §7) now
  parses and computes for width/height/min-*/max-*/logical sizes and
  flex-basis (css/calc_size.go). Layout does not resolve it yet; today a
  keyword-basis value behaves exactly like its basis keyword, which is
  safe but wrong for anything but `calc-size(<kw>, size)`
  (css/css-values/calc-size/*: calc-size-width/height/out-of-flow/
  min-max-sizes/flex-*/aspect-ratio, ~150 subtests and ~20 reftests).
  Representation (computed `css.Length`):
  - `l.IsCalcSize()`: `l.Calc.Op == css.CalcSize`.
  - `l.Unit` is what the value acts like: the basis keyword unit
    (`UnitAuto`, `UnitMinContent`, `UnitMaxContent`, `UnitFitContent`,
    `UnitStretch`, `UnitContent` for flex-basis) for a keyword basis
    (also through nested calc-size() bases), `UnitCalc` for a
    <length-percentage> or `any` basis.
  - `UnitCalc` calc-size values need nothing: `Resolve`/`ResolvePx`/
    `CalcNode.Eval` evaluate the calculation with size bound to the basis
    and clamp at 0; `HasPercent` sees percentages in basis and calculation.
    One difference: an `any` basis is always definite, so with an
    indefinite percentage basis `calc-size(any, 31%)` resolves its
    percentages against 0 (height 0px), not as auto (today the
    `cbH < 0 && HasPercent()` paths make it auto); a <length-percentage>
    basis such as `calc-size(50%, size)` does act like `calc(50%)` there.
    Detect with `b, _ := l.CalcSizeBasis(); b.Unit == css.UnitNone`.
  - Keyword basis: compute the used size S of the basis keyword as today
    (auto / min-content / max-content / fit-content / stretch / content),
    then `used := l.ResolveCalcSize(S, pctBase)` (finite, >= 0; pass
    pctBase 0 when percentages are indefinite: the spec resolves
    percentages in the calculation against 0 then). For all other
    purposes (definiteness, margin collapsing, intrinsic-ness, aspect
    ratio, table/flex/grid keyword handling) keep treating it as the
    basis keyword. Apply it in specW/specH, minMaxW/H, flex `sizeKeyword`
    / flex-basis, grid item sizing, abspos widths and intrinsic
    contributions (calc-size() resolves to its calculation there too).
  - `l.CalcSizeBasis()` returns the innermost basis as a Length (keyword
    Length, px/%/UnitCalc Length, or `Unit: UnitNone` for `any`).
  - Caution: `UnitFitContent` with a non-nil `Calc` used to mean only
    `fit-content(<length-percentage>)`; check `!l.IsCalcSize()` before
    treating `l.Calc` as the fit-content() argument (layout/flex/item.go
    `sizeKeyword` returns (0, false) for calc-size(fit-content, ...) with
    unknown available space instead of max-content).
  - `@supports`/`CSS.supports()` answer false for calc-size() until this
    lands (css/supports.go `hasCalcSize`, css/zz_sup_probe_test.go pins it);
    remove that check when layout resolves calc-size().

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

## Requests from css (gradient color interpolation, 2026-12-23)

- css.LinearGradient/RadialGradient/ConicGradient now carry the color
  interpolation method: `Space` (canonical color space name from
  `in <space>`, "" when omitted) and `Hue` ("" = shorter, else longer /
  increasing / decreasing). rasterizeGradient ignores both and always
  interpolates in sRGB. Per CSS Images 4 §3.1 / CSS Color 4 §12, when
  `Space` is "" the default is srgb if every stop color is legacy
  (`Color.IsLegacy()`), else oklab; otherwise interpolate premultiplied in
  `Space` with the hue method (css/color.go has the conversions:
  mixColors/colorSpace). The default-srgb case must stay as it is.
- ColorStop.Angle (conic only) marks positions written as angles; Pos is
  still a percentage of a turn, so painting needs no change for it.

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
- (dogfix-dev: fixed. "cherry-pick-3f2a" now breaks after "pick-" like
  Blink/WebKit: tailorBreaks adds the ASCII-table break between '-' and a
  digit after an ASCII letter/digit (Firefox keeps UAX #14 HY x NU); an
  inline box opening at a line's break starts the next line, so it no
  longer reports an empty client rect at the previous line's end
  (oracle inline/linebreak-hyphen-digit, inline/webkit-box-line-clamp-
  inline-children). Not emulated: Blink also breaks between two hyphens
  ("ab-|-12").)
- (dogfix-layout-incremental: the stale frag style after a paint-only
  change on font-relative-units-metrics.html no longer reproduces; the
  page passes the differential on several seeds.)

- Oracle note (coordinator): the `#cs` probe (10cap, default sans-serif) was removed from
  testdata/oracle/fonts/font-relative-units-metrics.json because it is environment-dependent: on lab host
  Chromium gives 300px and we give 292px (cap ratio 0.75 vs 0.73), while it matched on the laptop. Likely
  a different default sans-serif face on that host (our font matching vs fontconfig). Investigate the
  sans-serif face choice on a lab host and restore the probe.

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
  viewport scrollbar changes. The display list is patched in place
  (perf-frames, `patchDisplayList`) when the swapped styles keep every
  display-list structural property (`dlStyleEq`: stacking, effects,
  clips, outline/background presence) and the spatial/clip nodes
  reassign identically: ink memos are reset and effect pushes take the
  new opacity/blend/filter/mask; anything else rebuilds lazily.
  TestRestylePaintPatch checks patched trees against fresh layouts
  (pixels and dlDiff, which now also compares blend, mask, filters, ink
  margins and world matrices).
- Image arrivals (perf-frames): `Tree.NoteImagesChanged` marks `<img>`
  elements whose current image changed; the next Relayout(prev) does not
  reuse their boxes (prebuild `imgs`, ancestors via `imgPath`) and the
  carry-over keeps ancestors whose size did not move. Lists with
  `list-style-image` are volatile. `ViewItems`/`ViewVolatile`/`NodeInk`
  (damage.go) serve the engine's damage-driven direct paint.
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
- (Done, perf-incremental-2: the clean walk stops at subtrees the style
  change log says are unchanged, `Resolver.SubtreeChangedSince`; the
  whole-tree passes skip unchanged subtrees, see the section below.)
- Flex containers with many items re-run the flex algorithm even when
  only one item changed.
- css.DiffStyles: `visibility: collapse` should count as layout-affecting
  (table rows/columns); today RestylePaint relies on carry refusing it.
- Counters other than list-item and quotes make a subtree volatile (never
  prebuilt); style changes that affect counters outside the subtree are
  handled by rebuilding.
- The display list items are still rebuilt whole after each change
  (lazily, cheap: ~0.1 ms per 1000 cards); positions and spatial/clip
  nodes are incremental (assign). The band hashes (engine tile cache)
  still hash every item of the visible bands after a change: item-level
  damage from carry/RestylePaint would let them skip unchanged items.
- display.go owns `buildDisplayList`; the lazy wrapper lives in
  incremental.go. If display.go is split, keep `displayList()` the only
  reader of `t.dl` outside tests.
- A gfx/text note: glyph choice depends on the language (locl), so a box
  laid out for one language must not be carried into another; NoteMutation
  flags lang changes and moves across language regions (`langDirty`).

## perf-incremental-2 (2026-12-23): incremental passes and tiles

Whole-tree passes of a Relayout now stop at unchanged subtrees:
- Clean walk (prebuild.go): `style.Resolver.ChangeEpoch` /
  `SubtreeChangedSince` (style/changes.go) mark subtrees whose element
  and pseudo styles did not change since the previous tree's epoch; the
  walk stamps them clean without visiting (`deepen` hands the stamp to
  children when the builder rejects a clean box for other reasons).
- Carry marks kept subtrees (`Box.kept`, `Tree.keepPass`; swapStyles
  marks the visited boxes of kept subtrees with style swaps, `sdiff`):
  subStats, logicalizeVertical, the box index (`indexChanges`: the old
  index minus removed boxes plus new ones), prefetchImages and
  containerPass skip them (`sflags` subtree bits: vertical, container,
  scroller, blend).
- Overflow skips `cleanRoot` subtrees: a layout entry made in an
  earlier pass, still valid, no escaping abspos, no style swap since the
  overflow was computed (`swapAt` vs `ovSeq`).
- Gutter collection skips subtrees without scroll containers only (a
  clean-subtree skip was wrong: pruneGutters can drop a guessed gutter a
  clean subtree needs; FuzzIncremental 21d87a7f92ff609a, d144015882fcb669).
- assign (display.go) reuses each box's own spatial and clip nodes in
  place (persistent root/fixed nodes and `spEnv` shared by the trees of a
  lineage; paint generations are global, `paintGenSeq`) and skips the
  descendants of a box whose outputs did not change and whose subtree's
  layout entry is the one it had at the previous assign (`amade`), with
  no escaping abspos, style swaps (`swapAt`), blending or vertical
  writing modes below. Boxes moved after their layout was recorded
  (table cell vertical-align `ShiftContent`, column fragmentation) call
  `assignDirty`.
- carrier.paintCompatible compares styles without custom properties
  (they matter only through the properties using them, compared, and
  descendants' styles) and memoizes pairs: on github, custom property
  map comparison was 40–50% of forced layouts.
- `isolation: isolate` without blending descendants no longer emits an
  effect group (it paints the same); such a group around the whole page
  (github) kept fixed content from the tile cache's viewport layer.
- Textareas wrap only the lines down to the painted region (a code
  view's hidden textarea holds the whole file: 15–19% of github frames).
- Band hashes reuse the previous tree's style hashes (styles are
  immutable; `oldStyleHashes`).
- Tile cache split (bands.go): fixed content painted inside scrolling
  content (amazon's flyout inside the nav bar) goes to the viewport layer
  when its effect groups are homogeneous and nothing painted after it
  overlaps it at the current scroll offset (`ScrollLayerSplitIn`,
  `hoistable`). Volatile items carry state signatures
  (`VolatileItems`: form control value/checkedness/attributes, inline
  SVG subtree without outside references) so unchanged controls and
  icons are not repainted on every content change.

Checks: TestIncrementalDifferential (seeds 0–77), TestIncrRegressions,
FuzzIncremental (corpus entries above plus 6bca87396db8a5f4, 83c03fff2dda8084),
TestWrapTextBounded; engine TestTileCacheRandomMutations,
TestTileCacheHoistedFixed, TestTileBandAddDirty.

Lab (a lab host, 16-thread Zen3), cards benchmarks before -> after:
BenchmarkForcedLayout 25.0 -> 2.5 ms, PaintOnlyChange 23.1 -> 1.15 ms,
RestylePaint 4.2 -> 0.48 ms, ScrollLinked 6.6 -> 1.1 ms.

Left:
- The display list items and band hashes are recomputed whole after a
  change (see above).
- Fixed content in an effect group that also holds scrolling content
  (opacity, filters, blending) still forces direct painting.

amazon.fr search workflow (flagship; home, type "dentifrice", results
page wheel/hover, product page), second round:
- The results and product pages restyled whole result subtrees on most
  attribute changes: all :has() rules of a sheet shared one merged
  invalidation set, and one of them (`.text\/x-APE-lightAds ...`) had a
  `*` descendant set. css keeps :has() groups per argument now
  (`RuleFeatureSet.HasRules`); style applies only the groups a change
  concerns (`hasChange` in style/invalidate.go).
- css.DiffStyles is generated code (styldiff_gen.go, ~30x faster than
  reflection): layout's carry compares every rebuilt box's styles with
  it (`paintCompatible`), which was 30% of the results page.
- Item ink margins are memoized in the display list items and
  translation-only document rects skip the corner products
  (`xformRect`): band paints walk the whole list once per band.
- style/changes.go no longer keeps detached nodes alive (connected nodes
  only, removed subtrees forgotten, entries before the previous
  ChangeEpoch pruned); TestChangeLogReleasesDetached.
- Left: band paints still walk every display list item (a y-sorted or
  per-stacking-context index would make them proportional to the band);
  hover frames are now mostly raster (gfx) and GC.

## Memory and allocation (memory-gc, Dec 2026)

- Font and font-ratio caches (fonts.go, fontunits.go) and the foreignObject
  cache (foreign.go) are now per FontDB / per document
  (text.FontDB.Attached, dom.Document.Attached): global caches keyed by a
  document's FontDB or nodes kept whole closed pages alive.
- Allocation during load of en.wikipedia.org/wiki/France (lab): 4.4 GB
  total, of which lineBreaker.run 2.26 GB cumulative (lineBreaker.finish
  760 MB flat, sliceGlyphs 693 MB, segment 340 MB, run 455 MB),
  dlBuilder.emit 366 MB, builder.newBox 294 MB. The GC spent 39% of
  mutator+GC CPU on that load. Reusing line/glyph slices across lines (a
  per-lctx arena or sync.Pool for line item buffers) would cut most of it.
- Scrolling that page with the wheel allocated 767 MB for 30 wheel events
  (frames 300 ms apart); not profiled separately yet (engine or layout).
- What the layout of a page keeps (memory round, 2026-12-24; membench
  10-tab mix, layout owner 228 MB before):
  - itemMemo (flex and grid items, table cells) held two arrays of six
    72-byte entries (1 KB); it now holds two slices that grow to the
    entries used (three, then six) and swap between passes.
    TestItemMemoSize, TestItemMemoGrowth. 18 MB to 7 MB.
  - Box is 568 bytes (was 680; the 576-byte size class instead of 704):
    the list marker, multi-column, grid and anchor data, scroll offsets,
    sizes and gutters, the DOM text offset, the ::first-line style and
    the escape mark are in boxRare, read through nil-safe methods of Box
    (b.sbW(), b.scrollX(), b.marker(), b.mc(), b.grid(), b.anc(), ...)
    and written through setters that allocate only for a non-zero value
    (setGutters, setScrollPos, setScrollSize, setMarker, setMC,
    gridOrNew, setAnc, ...). colSpan/rowSpan are uint16, depth and inLay
    int16. A Box of 576 bytes would take 640: objects over 512 bytes
    that hold pointers get an 8-byte allocation header. TestBoxSize.
  - Left-to-right text fragments share the glyphs of their inline item
    instead of copying them (lineBreaker.sliceGlyphs rebases X in place;
    right-to-left, justified and tab-stop fragments still get a copy).
    Rule: glyphs a fragment shares are never written again, so a later
    run of the lines of the same inline formatting context copies an
    item's glyphs before rebasing them differently (ifcData.aliased,
    lineBreaker.fresh/cow), and nothing may write or append to
    frag.glyphs in place. glyphshare_test.go. 25 MB to 0.
  - The items of an inline formatting context are kept in an array of
    their number: collectInline gathers them in a buffer of the layout
    pass (lctx.itemBuf, at most maxItemBuf items) and keepItems copies
    them out (grown by append, a third of the arrays was spare
    capacity; splitBidi presizes its output). inlineItem is 192 bytes
    (was 216) and frag 176 (was 192): small fields grouped.
    TestInlineSizes, TestInlineItemsExact. 41 MB to 34 MB (items, bidi
    split and fragments together).
  Looked at and left (each under about 5 MB on the mix, or not a
  mechanical change):
  - Box, 568 bytes. Under 512 bytes it would lose the allocation header
    and take the 512-byte class (6 MB on the mix), but that needs 56
    bytes: margin/border/padding behind one pointer would give 88 (most
    boxes have none; written but neither tested nor landed: the three
    hottest fields of a box, used in 30 files). Without them:
    lines could move into ifcData (24 bytes; every write of Box.ifc must
    then carry the lines over, and the paginator gives lines to boxes
    without one), and the rest would have to come from the reuse
    snapshot (attrs, kids, src, pse, oldPar, reuse), which a relayout
    reads for every box, or from packing the twenty one-byte flags into
    bits. boxRare cannot take pse, oldPar, lastOff or memo: 5 to 40% of
    the boxes of a page have one of them, and a boxRare is 240 bytes.
  - lineBreaker.finish (18 MB): fragments, one per break segment (a
    word) of a text item, 5 glyphs each on an article. Offsets as int32
    and gen behind a pointer would give 144 bytes (3 MB). One fragment
    for all the parts of an item on a line would cut the fragments and
    the display items of text by 2.5, but moves glyphs by up to 1/64 px
    (each part's width is snapped to layout units): a rendering change,
    to be checked against the Chromium oracle, not a memory patch.
  - layoutDone (12 MB): layoutEntry, 320 bytes per box whose layout is
    kept for the next relayout; 96 of them are the margin, border and
    padding it was laid out with (compared on reuse).
  - The display list (22 to 26 MB; two lists are alive while a frame is
    painted): ditem is 128 bytes (TestDitemSize) and buildDisplayList
    presizes with 6% to spare. filters, opacity and inkP1 are used by
    few items (side tables indexed by item would give 96 bytes, 5 MB),
    but every paint and compositor path reads these items.
  - painter.isoImage (17 to 19 MB): not waste inside layout but the
    paint cache (paintCacheT: filtered and isolated group images, 32 MiB
    per document, 96 MiB per process), kept between paints so that a
    scroll does not filter again. What a hidden tab keeps of it is the
    engine's call: layout has no exported way to drop a document's
    paint cache yet (it would be a few lines in shadowcache.go).
  - Inline item glyphs (27 MB, allocated in gfx/text): text.Glyph is 80
    bytes (a Face interface, int Cluster, six float64), and the shape
    cache keeps its own copy of each run besides the items' copies.



## From gfx (raster, perf round, 2026-12-23): paint-side costs

engine now paints frames and tile bands through gfx's deferred parallel
raster (`Canvas.BeginParallel`/`Flush`): layout's Paint records and the
pixels are produced on all cores afterwards. What is left sequential is
layout's own work while recording (amazon.fr results page, lab, par 16):
- Band paints (`PaintScrollLayer` per 256-device-px band): ~60% of a band's
  time is `painter.visibleItem` -> `inkMargin`/`docRect`/`TransformRect`
  over the whole display list, once per band (16 bands = 16 full walks).
  A y-sorted index or per-stacking-context ink bounds cached across bands
  would make band paints proportional to their content.
- `blurredFill` (box-shadow) rasterizes and blurs its mask at record time
  (RasterizeMask + BlurAlpha, ~10% of a viewport paint on amazon.fr, blur
  now multi-threaded inside gfx/filter). Outer shadows now come from the
  per-document shadow mask cache (shadowcache.go, below), so only the
  first paint of a shadow blurs; inset shadows still blur every paint.
- `maskLayerAlpha` (mask.go) paints CSS mask images on its own canvas,
  directly at record time (apple.com at DPR 2: radial-gradient masks are
  ~30% of a band paint). `c.BeginParallel(n)` after `gfx.NewCanvas(img)` and
  `c.Flush()` before reading the pixels would stripe it (n from the caller's
  canvas or GOMAXPROCS; pixel-identical).
- Concurrency: `Tree.Paint` must not run on two goroutines at once (painter
  caches), so tiles are still painted one band after the other; a
  concurrency-safe Paint (read-only tree during paint) would let the
  engine record the next band while gfx rasterizes the current one.

## cold-render (2026-12-23): first layout

- sizecache.go: a block container laid out at a forced height equal to the
  height its auto-height layout produced reuses that layout (cachedLayout,
  incremental.go, calls sizeOnlyHit). Grid/flex measure-then-stretch no
  longer lays out stretched items twice, and the item's single-entry `lc`
  cache stops alternating between the two layouts across passes
  (wikipedia: cold layout 880 -> 650 ms, warm 650 -> 445 ms on a lab host).
- Still costly on wikipedia: the scrollbar-gutter passes (collectGutters
  finds overflow: auto dropdowns, a whole new layoutPass follows; Chromium
  re-lays out only the scroll container) and float-heavy BFCs, whose
  children miss cachedLayout whenever the BFC has any float
  (`f.floats > 0`), so the second and third passes redo most of the article.
- Style sharing is blocked by carrier.swap keyed by style pointer (see
  css/TODO.md, cold-render).
- lineBreaker.finish / sliceGlyphs allocate a fresh glyph slice per text
  fragment (80-byte Glyph structs): ~20% of wikipedia layout time with GC.

amazon-settle (2026-12-23), for the layout owners:
- Image arrivals still lay out from scratch (engine passes prev=nil on
  resGen bumps other than animations): on the amazon results page 3-5
  from-scratch layouts per 2 s while lazy images arrive. The prebuild
  cleanWalk (prebuild.go) only compares styles, attributes and children,
  so a reused `<img>` subtree would keep its broken/loading box; checking
  the element's current image (elementImage / res.Image vs ob.repl.img,
  svgDoc, broken) in cleanWalk for kindReplaced `<img>` boxes (other
  replaced kinds and pseudo/marker images are already volAny) would let
  engine pass the previous tree after image arrivals. CSS background
  images are read at paint time; check the display list does not cache
  "not loaded" for them before relying on it.
- Band hashing (bands.go hashReflect, reflection) is ~3% of the amazon
  results scroll step after the restyle fixes (perf-incremental-2).

## Hash-based reuse (review)

- Fixed: the builder's subtree reuse (prebuild.go) and the carry-over
  compared 32-bit unseeded FNV signatures of attributes (and 64-bit FNV
  of pseudo-element style pointers and children; select option texts in
  replaced.dsig): page-controlled collisions reused stale boxes. They now
  compare exact snapshots (incremental.go "build-time snapshots").
- Fixed: band hashes (bands.go hasher) were an unkeyed multiply-xorshift
  chain with state-independent collisions and skipped values nested more
  than 12 reflection levels deep (calc() in gradients, border-radius,
  background-size). The hasher is keyed (hash/maphash, per-process seed),
  hashReflect goes 64 levels deep and makes values beyond its depth or
  work budget unique. Band validity still rests on that keyed 64-bit hash
  (an exact comparison would keep every band's display items); its output
  is never exposed to pages.
- Allocation volume (GC costs ~1 CPU-s per GB allocated in the amazon-search
  scenario; perf-gc-alloc): after presizing display list rebuilds, the top
  allocation site is builder.newBox (6 GB per run, 20%): Box is 944 bytes
  (1 KB size class). Moving the rarely used groups (grid tracks/names,
  table data, multicol/vertical, scrolling, intrinsic-size caches, prebuild
  snapshots) into lazily allocated side structs would roughly halve it.
  Next: inline text (lineBreaker.finish frags, sliceGlyphs copies with
  text.Glyph at 80 bytes, collectInline items, segment parts: ~5 GB),
  layoutDone entries (0.5 GB), bandScan per-band item slices (0.4 GB, could
  be presized from the band's previous items).
- Block-in-inline margins (dogfood round 2, social): a block inside an inline
  (`<div style="margin-bottom:10px"></div><a><p style="margin:12px 0">`) does
  not collapse its margins with siblings outside the inline (ours: p at 342,
  Chromium 332), so its client rects are offset too. The empty rects Blink
  reports after such a block also sit below its bottom margin.
- Intrinsic percentage basis (intrinsic.go lctx.mmH): only grid fit-content
  (fc.ContentWidthsH from grid itemWidth) and shrink-to-fit boxes
  (shrinkWidthCB) supply the percentage-resolution height; flex item
  ContentWidths (flex/item.go cw) does not yet, so a block flex item holding
  an image with a percentage max-height of the item's definite height uses
  the image's natural width. The row-flex max-content of the item itself
  does transfer its own cross min/max (flex.go contentMain).
- Line clamp exact fit: lineBreaker.finish now snaps each text item's run on
  a line (not each word) up to 1/64 px, matching runAcc; the dogfood
  line-clamp-exact-fit and ellipsis-line-clamp-grid oracle cases pass. Any
  remaining -webkit-box clamp probe is the dev-dogfix agent's.

## dogfix-reference round 2 (2026-12-23): RTL markers/multicol, flex min, overflow

- Done: outside markers of RTL lists (and of right/centre-aligned items)
  were laid out right-aligned in their 1e6 px measuring box and painted a
  million px away (block.go layoutMarker); RTL multicol column order and
  forced column breaks (multicol.go); column flex items' content size
  suggestion ignores their own height (fc.Result.ContentHeight, from
  Box.autoH set in usedHeight); scrollable overflow drops abspos boxes of
  the scroller (or the ICB) wholly above/left of the scroll origin, and
  abspos boxes escaping a scroller/clipper count in their containing
  block instead (overflow.go; ovUnreach forces recomputation of such
  subtrees under cleanRoot).
- Left: Chromium counts an in-flow child translated wholly left of a
  scroller's origin (translateX(-100%)) in scrollWidth (700 vs our 300 in
  a 300 px scroller); Firefox agrees, WebKit does not. Overflow from
  escaping abspos boxes under a transformed or vertical-writing-mode
  ancestor still goes to the tree parent (positions unknown there).
- Overlap note for the incremental/perf agents: overflowOf now takes an
  ovPos (scroller-relative and document position) and may revisit clean
  subtrees whose ovUnreach is set.

## dogfix-dev (2026-12-23): paint result caches (shadowcache.go, filtercache.go)

- Outer box-shadow masks (blurred rounded rects) are cached per document
  (`paintCacheT`, LRU bounded by `paintCacheBudget` = 32 MiB, one mask at
  most `shadowMaskMaxPx` = 6M px) under their device-space size, sub-pixel
  offset, device radii and blur deviation, and painted with FillMask at any
  integer device offset. The cached mask covers the whole shadow, not the
  clip, so tile bands and dirty regions share it; a shadow mostly outside
  the clip is cached on its second use only. Non-axis-aligned transforms
  and oversized masks take the uncached path. Pixels are identical to the
  uncached path (TestShadowCacheMatchesUncached, ...BandsAndDeferred,
  ...MostlyClipped). GitLab-style 1030x740 shadowed panel around a
  scroller (repro box-shadow-reblur-per-scroll-frame, lab host): wheel
  input->frame median 41.8 -> 18.4 ms at DPR 1 (no-shadow control 19.9),
  121.6 -> 57.5 ms at DPR 2 (control 52.5).
- `filter` effect groups: the filtered layer is cached in the same LRU,
  keyed by the band hash of every item of the group plus base transform,
  device clip bounds, dirty rect and selection; a hit copies it into the
  pushed layer and skips the group's items (compositing unchanged, pixels
  identical: TestFilterCacheMatchesUncached, TestFilterCacheInvalidation).
  Layers under 64K px are not cached. Not cached (paint reads state the
  item hash does not cover): groups containing replaced content (images:
  animated display buffers change in place; frames, form controls, SVG),
  CSS url()/image-set() images, masks, the canvas background, scrollbars.
  News repro blur-repaint-input-latency (blur(40px) hero, spinning
  square, lab host): 11.5-12 -> 33 frames/s; blur is gone from the
  profile, the rest is full-frame compositing (damage-driven repaint is
  the engine's part). Left: (1) blurred groups containing images: needs
  an image content generation from the resource provider (e.g. a
  per-image frame counter) to key on; (2) keys use absolute world
  matrices, so a blurred layer that scrolls with the page misses on each
  new offset (keying on transforms relative to the group plus the integer
  device offset would let scrolling reuse it); (3) backdrop-filter is not
  implemented at all (css parses it; the repro's glass panel paints
  nothing behind it); (4) inset box-shadows are not cached.

## dogfix-dev (2026-12-23): small mutations on large documents

GitHub blame view (~40k elements, virtualized lines): each wheel step
cost 1.5-1.7 s on lab host (style ~3000 elements + relayout of nearly
everything, 0.9-1 s). Root causes found and fixed (they are generic and
likely also behind "every click relays out the whole document" on other
sites — dogfix-reference / amazon product-page agents, please re-measure):
- `langDirty` (incremental.go NoteMutation) was set for any added node
  whose record target's Lang() differed from the document's: targets that
  are detached (React/innerHTML builds rows off-document, Lang() is "")
  and shadow roots (relative-time, Lang() "") qualified, so every step
  disabled all reuse. Now only connected targets count, a lang attribute
  on a detached element is ignored, and added subtrees that never had
  boxes (`hadBoxes`) cannot have stale lang-dependent boxes.
  TestDetachedBuildKeepsReuse.
- dom: custom element upgrades (SetCEState) and attachShadow were
  "unrecorded" document bumps, i.e. a full style flush each (GitHub
  upgrades ~28 elements per step). They are now delivered to state
  observers (dom.StateDefined / dom.StateFlatTree) and style scopes them
  (style TestDefinedAndShadowAttachScoped).
- style: a custom-property-only change of an inherited set (the wrapper's
  inline `--blame-virt-total-size` on every step) dropped the whole
  subtree; now only descendants whose declarations read a changed
  property are recomputed, the others get the new set in place
  (style/reinherit.go, css/customdep.go; pointers unchanged, so prebuild
  keeps their boxes).
- css/style: `.x > :first-child > :first-child` (featureless subject,
  child combinators only) invalidated whole subtrees on every sibling
  insertion; now only the reachable levels (FeatureFilter.MaxDepth,
  style restyleLevels).
Result (a lab host, 25 wheel steps of 120px): 1.5-1.7 s -> mostly 30-60 ms per
step with periodic 200-450 ms steps; relayout 0.9-1 s -> 20-60 ms; style
~3000 -> ~600 computes on segment-insertion steps.
Left: the remaining slow steps insert ~80-100 new segments (new boxes are
laid out; style ~600 computes, about 70 elements with ::before/::after
whose pseudo styles block the in-place rebase); blob view
(github.com/.../blob/...) still alternates 20 ms / 300-1000 ms steps (not
profiled yet).

## Hit-testing index and solid border fast path (perf round, 2026-12-23)

- hitindex.go: `hitBox` uses a lazy per-display-list index (items grouped
  by spatial node, 128 px Y buckets in node-local coordinates, so scrolling
  does not rebuild it; rebuilt when `t.dl` or `dl.gen` changes, so
  `patchDisplayList` and display list rebuilds must keep bumping/replacing
  them). Candidates are tested with the same predicate as the old scan, in
  the same order (`hitItem`: the per-group candidate runs are merged from
  their tops through a heap, stopping at the first hit; groups whose item
  bounds miss the point are skipped); `invertFast` replaces matrix inversion for
  translation-only nodes (bit-identical). `HitInfo` answers node, cursor,
  link and frame in one query; `HitState` (dl.gen, SetScroll count) lets
  the engine memoize (engine/hitmemo.go). TestHitIndexDifferential
  compares with the linear scan (`LAYOUT_HIT_SEED`, `LAYOUT_HIT_N`).
  Lab probe (1000 cards): HitTest 230 us -> 1.1 us, mousemove with cursor
  and link lookups 690 us -> 3.2 us. On amazon.fr search results,
  scripts call elementFromPoint during scroll; what is left there is the
  per-group worldMatrix/inverse (pages with hundreds of spatial nodes):
  caching each group's inverse per spatial generation would remove it.
- paintborder.go: uniform rings go through `gfx.Canvas.FillRing` (straight
  runs as rectangles, only the rounded corners rasterized; pixel-identical
  to the even-odd fill for sides of at least one device pixel). Square
  non-uniform borders paint a solid side with no visible neighbour as a
  rectangle. Not done: sides with differently coloured neighbours still
  clip each side's trapezoid and fill the ring (`sideClip`); square ones
  could paint the trapezoids directly. FillRing corner rasterization is
  now the main border cost.

## dogfix-reference: click relayout on long pages (2026-12-23)

Dogfood: every click on a long Wikipedia article (TOC link, footnote,
Back) relaid most of the document. Done:
- Float-aware layout cache (incremental.go `qRel`, floats.go
  `noteQuery`/`maxBottom`): a box that does not establish a BFC was cached
  only when its BFC had no float at all, so a floated sidebar or a single
  floated thumbnail made everything after it uncacheable. Every float
  query (line space, clearance, BFC-root avoidance, nextEdge,
  hasFloatsBelow) now records its y, also when the BFC has no floats; a
  layout is cached when no float reached down to its highest query, and
  answers again while that holds at its new position (hits propagate the
  recorded query to the enclosing layouts). lineSpace and block float
  avoidance return the float-free answer exactly when a band has no float
  (they computed `(x0+cw)-x0`, which differs from `cw` in the last bit).
  Synthetic repro (float sidebar + 1500 paragraphs, lab host): layout per
  click 1.2–1.35 s -> 42–80 ms; click to idle 1.56–1.74 s -> 0.28–0.56 s.
  TestFloatAndStretchLayoutReuse.
- sizecache.go: a cbH-only change no longer misses for blocks that do not
  establish a BFC when their own sizes do not refer to cbH (not anonymous
  blocks in block flow): the body of a stretched grid/flex item.
Left (measured on he.wikipedia ירושלים, lab, footnote click: still
~1.1–1.3 s of layout over 6–9 relayouts per click):
- Each click runs 6–9 relayouts (mousedown :active/:focus, the click,
  the fragment scroll's synchronous layout, :target, Vector's hashchange
  class toggles, the frame). Each is incremental, but each walks the
  ancestors of every change and re-runs the grid of the page.
- Border-collapse tables are never carried (`shallowEq`: collapsedBorder
  and `border-collapse: collapse` cells) nor prebuilt: all td/th of the
  wikitables are rebuilt and laid out in every relayout (~3900 cell boxes
  per footnote click), and their sections with them.
- Table cells are measured (forcedH -1) and then laid out at the row
  height: the single-entry cache thrashes between the two (~3000
  cbH/forcedH misses per click). A second entry, or reusing the auto
  layout when the content is top-aligned and nothing refers to the
  forced height, would fix it (sizeOnlyHit only covers h == forcedH).
- The many fresh boxes per relayout (p, section, figure, sup.mw-ref) need
  a closer look: Parsoid's reference counters (`counter-increment:
  mw-Ref`, `::after { content: counter() }`) make subtrees volatile for
  prebuild; check whether carry also refuses them.
- After layout: the hit index (hitindex.go) and the display list are
  rebuilt after every relayout (~50 ms + ~55 ms per click on the repro);
  tile repaint after the fragment scroll 150–270 ms (perf agents' area:
  display.go, engine tile cache).

## dogfix-subgrid (2026-12-23): CSS Grid 2 subgrid

Done: `grid-template-columns/rows: subgrid [<line-name-list>]` (grid/subgrid.go,
fc.Subgrid / fc.SubgridItem, fcglue `SubgridItems`/`SetSubgrid`). Subgridded axes
adopt the parent's tracks, line names (also the clamped `-start`/`-end` lines of
overlapping parent areas), and gaps (the subgrid's own gap overrides them). Subgrid
items size the parent's tracks, with the extra margin/border/padding layer at the
edges (hypothetical empty items included). Placement and negative line numbers are
clamped to the subgrid's explicit lines, so no implicit tracks. Nesting depth is
bounded by grid.maxSubgridDepth (16): deeper levels lay out as plain grids. Baseline
groups are shared across subgrid levels. Resolved values are "subgrid [..]". Flex
and grid containers now report their own last baseline (Box.lastOff), not the first.
Oracle: testdata/oracle/grid/subgrid-*. WPT css/css-grid/subgrid: 35.9% -> 85.9%.

Left:
- Orthogonal subgrids: a grid item in a vertical writing mode is not a subgrid
  (SubgridItems ok=false), nor is a subgrid inside a vertical grid root. WPT:
  orthogonal-writing-mode-001..005, grid-gap-007/008/009, subgrid-stretch,
  standalone-axis-size-010..013, repeat-auto-fill-003/006.
- Baselines: justify-self baseline across subgrid levels is not shared; partial
  subgrid-baseline-001/002/004/006/008/009 and baseline-001.
- Percentage gaps of a nested subgrid resolve against an indefinite size while the
  parent sizes its tracks (they resolve properly in the final layout).
- Smaller WPT diffs: independent-formatting-context(-fieldset), line-names-012
  (painting order), repeat-auto-fill-002/004, item-aspect-ratio-001,
  subgrid-item-with-margin-left-auto.
- grid-lanes/subgrid/* (8 tests) passed by chance before: `display: grid-lanes` is
  not supported, and their references now render real subgrids.

## dogfix-shopping (2026-12-23): dogfood round 2, shopping sites

Fixed:
- table.IntrinsicWidths: a fixed-layout table whose percentage width
  cannot resolve (shrink-to-fit ancestor) now has min-content = the fixed
  columns at zero space + spacing + border/padding (content ignored) and
  max-content = 1e6 px (Blink kTableMaxWidth; Gecko nscoord_MAX), so the
  flex item / float / inline-block holding it fills the offered space
  (booking.com date-picker months 211 -> 281 px). Oracle
  table/flex-item-pct-width-fixed, table/pct-fixed-intrinsic.
- flex.contribution: an auto-width, non-replaced item with aspect-ratio
  and a definite height contributes the transferred width (clamped by
  min/max-height, then min/max-width), like layout/sizing.go ratioWidth
  does for block flow (cdiscount.com header logo 0 -> 174.8 px). Oracle
  flex/aspect-ratio-nested-intrinsic, flex/aspect-ratio-intrinsic-variants
  (grid already did this).

Checked, not layout bugs (Chromium shows the same with classic 15 px
scrollbars; the dogfood reference ran with --hide-scrollbars):
- ikea.com/fr results 3 columns instead of 4: `.plp-product-list` is an
  inline-size container whose 4-column query needs ~890 px; 881 px with a
  scrollbar, 896 px without.
- amazon.fr product page "+75 px gap": an English-locale in-line ad slot
  (desktop-detail-ilm, 55 px + 20 px margin) that Chromium in English
  shows too; the horizontal scrollbar came from that ad placement being
  sized 1280 px (innerWidth) on a 1265 px layout viewport.
- booking.com Genius modal horizontal scrollbar and airbnb photo-grid
  tiles shrinking after a modal: not reproducible on the current tree
  (the old tree left the modal's SVGs at their 50 px / 592 px attribute
  sizes; the grid stays 416 px with 208/200 px tiles as in Chromium).
- layout/flex (not ours): `state.result` takes the container's first/last
  baseline from the first/last item in order-modified document order. CSS Flexbox
  §8.5 asks for the main-start-most / main-end-most item, so row-reverse and
  column-reverse pick the wrong item. This is now visible because last baselines
  are no longer the first baseline: WPT css-grid alignment/grid-align-baseline-flex-001
  (7, 15, 31, 39, 47), -003 (13), and the matching css-flexbox flex-align-baseline-flex
  tests. Fix: when st.dirRev, use items[end-1] for the first baseline and
  items[start] for the last.
- `baseline-source` is not implemented (css). An inline-block takes its last
  baseline, so alignment/grid-container-baseline-inline-block-first-001 (which
  uses `baseline-source: first`) fails now that a nested grid reports its real
  last baseline.

## Layout perf: amazon.fr results scrolled while loading (2026-12-23)

perfbench amazon-search "scroll results during load": ~380 layouts forced
by script plus ~90 frames in 15 s while result cards arrive. Done:
- Band and filter hashes (bands.go styleHash, hashItem) no longer use
  reflection: stylehash_gen.go (generated by TestStyleHashGenerated, see
  stylehash_gen_test.go) writes the same words and counts the same steps
  as hashReflect, so the hashes are bit-identical
  (TestStyleHashGenMatchesReflect: 20k random styles and filter lists);
  a stale generated file falls back to reflection. About 3.3x faster per
  style (the keyed hasher's block hashing is now most of the cost).
- The style hash cache survives layouts that hash nothing (forced
  layouts between frames): oldStyleHashes keeps the two newest non-empty
  generations, and is carried also when the previous tree's boxes are not
  reusable.
- Subtree reuse (prebuild.go) was defeated by form controls: every result
  card has an add-to-basket `<input type=submit>`, and volAny propagates
  to every ancestor, so no card (nor the grid) was reused: ~4800 new boxes
  per forced layout. Form controls are now reusable when what the builder
  reads of them (controlLabel: value, selected option; replDOM) is
  unchanged; subtrees holding controls are walked (not skipped as
  unchanged) when the document's UnrecordedVersion moved. Inline SVG roots,
  canvases, iframes, embeds and audio are reusable too (natural size from
  attributes and style; content painted from the DOM or by the embedder).
  Still volatile: video posters and `<input type=image>`.
  TestControlSubtreeReuse, controlStep mutations in the differential test.
- Border-collapse tables (see the dogfix-reference note above) are reused
  as a whole when nothing in them changed: the collapse cells' volatility
  (volCollapse) stops at the table wrapper instead of making every
  ancestor volatile (volAny). Cells of a table that changed are still
  rebuilt and not carried (their borders come from their neighbours).
  TestCollapseTableReuse, collapsePage in the differential test.
- collectGutters only walks into subtrees with overflow: auto boxes
  (subScroller no longer includes overflow: hidden, which every card has).
- bandScan computes an item's ink only for items in a listed band.
Result (lab host, perfbench amazon-search, ours only, 3 runs, HEAD vs
HEAD + these changes): "scroll results during load" input-to-frame p95
5.7 s -> 3.1 s, layout phase 4.7 s -> 2.5 s, allocated 6.1 GB -> 3.9 GB,
GC 12.3 s -> 7.5 s; "scroll results" p50 236 -> 122 ms; "open product"
layout 2.7 s -> 2.1 s. BenchmarkAppendResults 14.6 -> 5.3 ms and
4.2 -> 1.0 MB per arrival; BenchmarkStyleHash 23 -> 6.4 us per style.
Left (measured on the same window, instrumented lab run):
- style (not ours): restyles drop descendant styles (dropDescendants /
  dropSubtree), and the recomputed styles get new pointers even when they
  equal the old ones (DiffStyles 0 for ~42k of ~43k elements whose style
  pointer changed in the window). Layout's subtree reuse compares style
  pointers, so those subtrees are built again (~820 new boxes per forced
  layout), and the recomputation itself is most of "layout" time (lazy
  Resolver.Style calls from the clean walk), plus buildCustom's 0.5 GB of
  allocations. Keeping the old pointer when a recomputed style equals the
  dropped one (as flushRestyle does for restyled elements) would fix it.
  Layout could alternatively accept equal styles and swap the pointers
  in reused subtrees as the carrier does (swap, patch), which is more
  involved for whole prebuilt subtrees.
- style (not ours): Resolver.NoteMutation → hasAnchors walks the flat
  tree on childList mutations: 2.8-7.6 s of the 15 s window.
- Escaping abspos, list items, Box size: done (layout perf round 2,
  below). indexChanges still clones the previous tree's boxOf map per
  layout (~0.5 MB on 10k boxes) because the previous tree may still be
  queried (compositor).

## Layout perf round 2 (2026-12-23): escapes, list items, Box size, fonts

Done:
- Escaping abspos (amazon's `.a-offscreen` in every result card) no
  longer defeat clean subtrees. overflowOf reuses a clean subtree's
  overflow when its escaping boxes did not move either (cleanEscRoot:
  their layout entries are clean, layoutEntry.moved is older than the
  subtree's ovSeq, at most maxEscReplay of them) and gives their overflow
  to the containing blocks they escape to again from their offsets
  (replayOvEsc; layoutEntry.ovCB/ovDec record how the last computation
  counted each one: its containing block, fixed, escaped). A subtree under
  a transform or writing-mode rotation (ovPos.absOK false) is computed as
  before; a clean subtree reached with another absOK is recomputed.
  assignClean skips such subtrees too and assigns only their escaped
  boxes (scAncestor gives their stacking context).
- RestylePaint with a transform change recomputes only the overflow of
  the swapped boxes and their ancestors (geo = noPass, cleanRoot) instead
  of all of it plus a scroll size snapshot of every scroller; ovScroll
  tells when a scroll size changed. transformChanged compares the
  transform lists directly (no reflect).
- patchDisplayList is proportional to the swaps: its assign (patchSeq)
  visits only the boxes markSwaps stamped (an unstamped child of a box
  that kept its nodes keeps its own and its subtree's: nothing moved,
  and node identity changes only with a swapped box's own nodes, which
  rebuilds the list; not with blending or anchored boxes), and the items
  are reached through per-box chains built once per display list
  (displayList.indexItems, Box.dlFirst/dlID, ditem.next) instead of a scan
  of every item. RestylePaint skips elements under one it already rebuilt
  and matched (an inherited paint change lists the whole subtree).
- List items are prebuilt (volItem): a list item whose marker does not
  depend on its ordinal (no marker, a bullet, a string; counter-increment
  none or list-item) is reused, and the builder replays its list-item
  increment. TestListItemReuse.
- Box is 680 bytes (was 1008; the 704-byte size class instead of 1024):
  grid data in gridData, vertical/table/positioned geometry in boxRare
  (vmat, tableRes, cellShift, staticX/Y, relX/Y; nil while zero), the
  intrinsic size cache in mmCache, pendCBH in itemMemo, colSpan/rowSpan
  and depth int32, small fields packed. TestBoxSize guards 680.
- Web font changes no longer lay out from scratch: the engine tells the
  previous tree which families' faces changed (Tree.NoteFontsChanged,
  with the font database generation they bring it to; a change not
  noted, or another generation, still starts from scratch). The elements
  of boxes using those families (style or ::first-line font-family) are
  built again (prebuild treats them like changed images) and the carrier
  does not carry such boxes; everything else is reused (when most boxes
  use them, the body text's family, the layout starts from scratch:
  cheaper than matching the old tree). The SVG raster
  cache is not carried then (SVG images may draw text). A document
  database matches a family name only against faces of that name and
  system fonts, so this is exact. TestFontArrivalReuse.
- FuzzIncremental fixes: stale static position of carried abspos boxes
  whose new parent placed nothing (freshKids), anchored boxes'
  visibility (shallowEq with Tree.anchored), anchor-size from a cached
  layout (layoutEntry.style, sameSizing).
- Script rect queries: docRectOf translates (no 4-corner transform) when
  the world matrix is a translation; Offset looks up document.body once.
- perfbench (one lab host, ours 3 runs, layout phase ms, before -> after,
  Chromium): amazon-search 9251 -> 6760 (1086), ikea 2091 -> 1372 (228),
  aljazeera 1794 -> 1233 (124), spiegel 1794 -> 499 (157), stripe 1354
  -> 994 (287), guardian 831 -> 360 (198), discord 870 -> 610 (1156);
  those 9 scenarios 19792 -> 13433, GC 108297 -> 101791, alloc 58.8 ->
  56.2 GB (the after binary also has the css/style/gfx work of the day).
  amazon's layout phase is now led by damage.go viewItems (1625 ms, paint
  side, see below), BorderBox (405, script queries), RestylePaint (385).
Left:
- TestRestylePaintPatch with LAYOUT_PATCH_SEEDS=40 fails at random5 seed
  7 step 11 (also at 7374dde): a bistable viewport scrollbar (404x303
  without the bar, 389x300 with it); the tree keeps the state of the
  previous step while the fresh oracle, started from tree.guess(), lands
  on the other one. Oracle limitation (both are fixed points), not
  RestylePaint.
- Font changes still drop the shape cache (gfx/text keys it by database
  generation, and a document match gets new segment face IDs): the text
  laid out again is shaped again even in families that did not change
  (see Cross-package needs).
- DONE (engine compositor round 2, see "Paint-side memos" below):
  damage.go ViewItems scans every display item per frame.
- RestylePaint builds the whole subtree of every restyled element again
  (elementBox) to compare it (ikea: carousels); a shallow path for
  changes that leave descendants' styles alone would avoid it.

## Paint-side memos (engine compositor round 2, 2026-12-23; for review by the layout owners)
- damage.go `viewItems` keeps a memo per kind (`Tree.vmemo`: ViewItems, ViewportItems): the
  candidates of the last pass (items that may paint in the view, with their clipped ink and the hash
  of the item alone, plus every push/pop). The next pass with the same display list, scroll state
  (`scrollGen`, viewport offset), view and layer selection re-evaluates only the items patched in place
  since (`displayList.patchLog`, appended by `patchItems`; restarted past `maxPatchLog`), unless a
  patch changed geometry (`displayList.geoGen`: set by `patchDisplayList` when a swap changed a
  transform or the values of the box's own spatial/clip nodes, `ownNodesHash`; a clip-path counts as
  always changed). Group hashes are mixed into the item hashes on every pass (an item's BandItem hash
  is now hash(group stack hash, item hash) instead of one stream: only ViewItems results are compared
  with each other). The view test comes first (one transform for culled items; docInk and the clip
  bound only for candidates); docInk uses xformRect's translation fast path. TestViewItemsMemo
  compares memo and scratch passes over random patches and scrolls (mutation-checked).
- `Tree.GeometryGen()`: changes with a new display list or a geometry-changing patch; the engine keys
  its wheel regions on it (paint-only patches of offscreen animations keep them).
- `displayList.volatileIdx()`: ViewVolatile, ViewportVolatile and VolatileItems iterate the volatile
  items only (spiegel: 0.25 s of per-frame scanning).
- ViewItems at two scroll offsets compare like at one (engine scroll blit, damage.go): items with a
  fixed background mix the viewport offset into their hash; the viewport scrollbars item reports two
  strips (right, bottom) instead of the whole viewport.
- Left: `layerSplit` is computed again for every patched generation (spiegel ~0.15 s/30 s); a patch
  that keeps spatial/clip structure, adds no blur and no fixed background could carry the split over.

## Requests from engine (compositor-thread scrolling, threadscroll agent, 2026-12-23)
- Sticky constraints: engine/compositor.go declines compositor scrolls outside the offsets where no
  viewport-sticky box moves (it probes `SetScroll` + `BorderBox`). An export of each viewport-sticky
  box's constraints (sticky rect, containing-block rect, insets; Chromium's StickyPositionConstraints)
  plus a way to paint it into its own layer would let the compositor position them.
- `PaintViewportLayer` without the viewport scrollbars (the compositor replays its own replica of
  `classicBar`/overlay bars and verifies it against layout's pixels every commit; an option to skip
  them, or a scrollbar geometry/colour export, would remove the verification).
- DONE (see "Paint-side memos"): direct-paint scroll blit: ViewItems hashes differ between offsets
  exactly for what moves with the viewport.
- Off-loop raster of tile bands: a recording of the scrolling layer that holds no *Box / spatial /
  scroll state references (resolved matrices and clips, decoded image handles) so another goroutine
  can raster bands from it while the loop mutates the tree (see gfx/TODO.md).

## Find in page (feat-browse, 2026-12-23)
layout/find.go: `Tree.NewTextFinder`/`FindText` (incremental search of the IFC paragraph text in flat
tree order, per IFC, KMP, cap 1000 by default), `Tree.Highlights`/`HighlightGen` painted in paintText
before the selection (resolved once per HighlightGen into per-text-node spans, binary search per frag),
`HighlightRects`/`HighlightDamage` (computed from the lines of the IFC roots holding highlighted text
only; doc rects re-mapped when DisplayGen or scrollGen change). The filter cache key includes the
highlight index. Leftovers: generated content and list markers are not searchable (as Chromium);
multi-node highlights are split by walking the DOM node tree (bounded), so a match crossing a shadow
boundary highlights only its end nodes; a ::first-letter split text node uses its principal box's
IFC root for rects.

## Paged media (paged.go)
Paginate fragments a fresh print layout by inserting struts (lines, monolithic boxes, rows; forced
breaks incl. left/right blank pages; break-inside/before/after: avoid; orphans/widows; repeated
thead/tfoot when <= 1/4 page; per-page fixed boxes; collapsed table borders follow the rows).
Leftovers: page boxes of different widths (layout uses the first page's area width: :left/:right
margins only shift horizontally); @page margin boxes (@top-center ...), named pages (`page`
property) and :blank; box-decoration-break: clone; a break before the first child does not
propagate margins exactly as Chromium (truncation of margins adjoining unforced breaks is
approximated by moving the border edge to the page top); rows taller than a page break per cell
but rowspan cells are not stretched; floats beside text are fragmented independently of the lines
next to them (overlap possible when only one side moves); abspos boxes move with the flow at
their static position and are not fragmented themselves; transformed boxes are sliced; multicol
inside a page is monolithic; break-after: avoid only pulls back the previous sibling when it lies
whole on one page.

## Color schemes (feat-theme, 2026-12-23)
- colorscheme.go: light/dark native control and scrollbar colours
  (Chromium 150 samples), `Tree.usedDark`, dark canvas #121212 when the
  root's used color-scheme is dark. Exported for the engine compositor:
  `PaintClassicScrollbar`, `PaintOverlayScrollbar`,
  `Tree.ViewportScrollbarDark`.
- `Viewport.ClassicScrollbars`: per-tree scrollbar sizes (Tree.sbSize /
  sbThin now drive every gutter), so the oracle can compare classic
  scrollbars of single cases while ScrollbarSize is 0 for the process.
- Leftover: an iframe whose used scheme differs from its embedder should
  get a transparent canvas only when both match (css-color-adjust "opaque
  canvas" rule); today a dark iframe document always paints #121212.
- Leftover: <meter> low/high/optimum regions all paint the "good" colour.

## PDF viewer in `<embed>`/`<object>` (feat-pdfview, 2026-12-23)
- The engine gives `<embed>`/`<object>` elements showing a PDF a nested
  browsing context (engine/frames.go isFrameElement, engine/pdfview.go
  isPDFEmbed), like an iframe. Layout still paints replEmbed as a white
  box and treats `<object>` as an ordinary container (its fallback
  content shows). Needed: (1) paintrepl.go: call
  `resource.FrameProvider.PaintFrame` for replEmbed too; (2) query.go
  frameOf / hit testing: route input into replEmbed frames; (3) bands.go
  volatileSig: frameSig for replEmbed; (4) replaced.go: `<object>` is a
  replaced element (default 300x150, like replEmbed, children not
  rendered) when the engine reports a nested browsing context for it
  (e.g. a `resource.FrameProvider.HasFrame(n)` query), else fallback
  content as today.

## Media (media pipeline agent, 2026-12-23)
layout/media.go: optional `MediaProvider` on the resource provider (current frame, intrinsic size,
paint signature, overlay painting of controls/captions). <video>/<audio> items are now volatile
(volatileSig → mediaSig), so a new frame repaints only the element's rect; `replaced.vidW/vidH` carry
the media's intrinsic size (compared in replEq; the engine reports size changes via imgChanged).

## Paint gap changes in layout (paintgap agent, 2026-12-23; for review by the layout owners)
- damage.go: `ViewportItems` / `ViewportVolatile` (the viewport layer only; scrolling-layer items and
  their effect groups are skipped, as groups hold one layer's items) and `ViewportGen` (DisplayGen
  for the viewport layer: kept by a RestylePaint patch whose boxes have no viewport-layer item, see
  the end of restyle.go `patchDisplayList` / `viewportLayerBox`; `displayList.vpGen`). Used by
  engine/vpcache.go to repaint a stationary tiled frame in part.
- bands.go: frame elements get volatile signatures from `FrameStateProvider` (the engine's provider);
  `svgSig` follows same-document references (`<use href="#id">`, `url(#id)` paints, gradient and
  pattern hrefs, markers; toggle `svgFollowRefs`), so sprite icons are no longer volatile with Sig 0
  (repainted every frame, in bands and in the viewport layer). Tests: svgsig_test.go.
- Idea: `painter.groupBounds` is recomputed for every paint (2.5 s of 30 s on stripe, which repaints
  damage every frame); it depends on the display list generation, the device transform and the
  spatial nodes' world matrices only, so it could be memoized across paints.
- layout/zz_tmp_svgsig_test.go is an empty leftover (package clause only) of the paintgap agent:
  delete it.

## Request from engine (autofill security fixes, 2026-12-23)
- Done (2026-12-25): `Tree.VisualHitTest(x, y)` (visualhit.go) performs a paint-order
  visual hit test honoring clips and stacking order while ignoring `pointer-events`
  and skipping transparent/opacity:0 boxes. Left: wire `engine/autofill.go` `afUncovered`
  to call `t.VisualHitTest`.

## Allocation (gcgap, 2026-12-23)

- Done: ditem 144 -> 128 bytes (blend as a uint8 in the header padding;
  bgBox is now a method: the dCanvas item's box); TestDitemSize.
  DiffBandItems takes its LCS table from a pool (lcsPool).
- Left (9 heavy perfbench scenarios, one instrumented run each, after
  the above): buildDisplayList's item array is still allocated per tree
  (2 GB: reusing the previous tree's array needs to know the engine
  dropped that tree; a side table for the effect fields, filters and
  opacity, of the few dPush items would take ditem to ~96 bytes);
  newBox 1.1 GB (+ incrSigs 0.35 GB: `b.pse = &p` and snapshots);
  maps.clone of boxOf in indexChanges 0.34 GB; bandScan per-band
  BandItem slices 0.35 GB (could be presized from the band's previous
  items, engine passes them); viewItems 0.34 GB; clipDocBounds memo maps
  per scan 0.29 GB.
- Done (gcgap round 2): DiffBandItems' LCS table comes from
  internal/scratch; viewItems presizes a new tree's candidate list from
  the lineage's last pass (spEnv.cands); bandScan and viewItems reuse the
  lineage's clip bound memo map (clipMemoMap, cleared per pass).
- Left: the display list array per tree is still the largest layout site.
  The engine holds old trees in several places (tile bands' b.tree,
  vpcache, find, a11y, an abandoned layout keeps the previous tree), so
  recycling an array needs an explicit release from the engine when a
  tree is dropped everywhere (Tree.Release putting dl.items into the
  lineage's spare slot), not a double buffer.

## Dogfood round 3 fixes (dogfix3-layout, 2026-12-23)

- Done: ratio-only replaced boxes with a percentage width contribute the
  300px default object width (clamped by max-width) to shrink-to-fit
  containers (sizing.go replacedSizeMode; oracle svg/viewbox-percent-
  width-shrink-to-fit); column flex measurements resolve percentage
  heights against an indefinite size (flex.measure; oracle flex/column-
  nested-percent-shrink); whitespace-only text runs of flex/grid
  containers are dropped whatever white-space says (build.go wrapItems;
  oracle flex/preserved-whitespace-text-run); Tree.TextClientRects for
  Range rects of partial text nodes (oracle dom/range-rects-partial-text);
  backdrop-filter (backdrop.go; oracle paint/backdrop-filter);
  appearance:none checkboxes/radios are plain inline-blocks with
  ::before/::after (oracle paint/checkbox-appearance-none-pseudo);
  text-indent on input button labels, painted and in the intrinsic width
  (oracle paint/submit-label-text-indent).
- Left (flex, Chromium differs): a column flex item's post-flex size is
  treated as definite for its children's percentages even when the
  container's main size is indefinite (auto-height card > auto-height
  body > column item with a height:100% child: Chromium 28px, ours
  stretched to the flexed size). The fc.Item contract has no way to pass
  "forced but indefinite" (Layout(w, h >= 0, ...) is always definite).
- Left (flex): the content size suggestion of a column item with a fixed
  height (height:150px) lays its contents out against that height;
  Blink measures with the item's own block size indefinite
  (SetIsInitialBlockSizeIndefinite), so percentage-height children shrink
  to their content there. Needs a measure mode in item.layout that skips
  the layout memo.
- Left (backdrop-filter): inline boxes ignore it; the -webkit- alias is not
  accepted (Chromium 156 has none either). Done (2026-12-25): empty
  backdrop-filter groups (no painted inner items, e.g. backgroundless table
  rows) now emit a summary entry in `viewItems` (damage.go) so changing only
  their filter produces damage; band split for top-level viewport/scrolling
  backdrops is already handled by vpbackdrop.go/layers.go (stale).

## Layer split: border-only fixed boxes, failure reasons, filters (engine compositor round 2)
- DONE: hoistable models boxes that paint at most a border (boxInkParts: transparent portal and
  overlay containers spanning the viewport paint nothing; bordered columns paint their edges), so
  such fixed content below positioned scrolling content no longer turns the tile cache off (bsky).
- DONE: Tree.SplitFailure names why ScrollLayerSplitIn failed (engine fallback statistics).
- DONE: blur and drop-shadow groups that paint nothing visible (hidden, empty, 0x0 SVG, offscreen
  at negative coordinates) do not fail the split (inertFilterGroup, itemMayPaint).
- LEFT: visible blur and drop-shadow groups in the scrolling layer still fail the split for the whole page
  (mastodon, tumblr, many shops). Needs viewport-independent filter layers in the painter (see
  engine/TODO.md "Threaded scrolling fallbacks"); then bands can hold them.
- LEFT: boxInkParts does not model box-shadow (outer shadows could be their ring), backgrounds
  clipped to small areas or text/replaced items with transparent pixels.

- Print: `position: sticky; bottom: 0` boxes. We print them once using the first page area as the viewport (scroll 0). Chromium moves them by a different amount (a bottom-sticky box at the end of a test document landed about 1250px down, on page 2). Check against Blink's print viewport size.

## Fuzz campaign findings (2026-12-23, fuzzcamp agent)
- DONE: FuzzIncremental picks the page by name hash (incremental_test.go incrPageRing/
  incrPageByKey: first page whose FNV-1a name hash is >= page<<16), so a stored input keeps naming
  the same document when oracle pages are added (before, `page` indexed the sorted name list and
  shifted with every new page). The corpus entries in testdata/fuzz/FuzzIncremental written before
  this change now point at other pages (they all pass); their original documents are lost.
- Fixed (2026-12-24): hash-c-intrinsic-track-keywords (a height:100% inline-block in an anonymous
  block of a stretched grid item: sizecache.go kidsUseCBH now looks through anonymous blocks in
  block flow); regressions testdata/fuzz/FuzzIncremental/hash-c-intrinsic-track-keywords,
  TestPctInAnonStretchedItem, oracle grid/pct-in-anon-stretched.
- Fixed (by the layout owner, 2026-12-24): position/fixed-in-contain.html RestylePaint overflow
  mismatches found by the fuzz campaign; regressions testdata/fuzz/FuzzIncremental/hash-e*-fixed-in-contain.
- Fixed (2026-12-24): css/custom-property-reinherit.html "style differs" (hash-b, and the older
  seed 363 "Left:" case as hash-b2): the derived styles layout carries (table wrapper/grid, anonymous
  boxes) keep the custom properties and invalidation deps the resolver later changes in place in the
  styles it keeps (css KeepDeps, RebaseCustom); no computed value differs. The test's styleSame now
  compares computed values only. Seeds hash-b*-custom-property-reinherit.
- Fixed (2026-12-24): position/anchor-fallback-scroll-flip.html "display list has 12 items, want 13"
  (hash-d): clearLayout kept a box's anchor placement (b.anc), so an anchored box that was no longer
  laid out (body became display:table-column) stayed hidden by its old position-visibility verdict.
  Seeds hash-d*-anchor-fallback-scroll-flip, TestClearLayoutAnchorState.
- Transforms on non-atomic inlines (do not apply; establishesFixedCB and overflow already ignore
  them, per Chromium, oracle position/fixed-in-inline): `isStackingContext` (display.go) now ignores
  transforms, perspective and `will-change` transform/perspective/contain on non-atomic inlines
  (done 2026-12-25); `offsetParent` walk (`query.go` Offset) still counts them.
- overflow/abspos-escapes-scroller.html, seed 745 w=245 (document size 1122x2176 vs 250x300 after a
  paint-only transform step) failed on the 14:05 tree and passes on the 20:00 tree: fixed meanwhile.

## Isolated filter groups and viewport-layer backdrops (compositor3, 2026-12-23)
- isolate.go: visible blur/drop-shadow groups are painted over their whole document extent
  offscreen (independent of the canvas clip) so tile bands and the viewport paint agree; decisions
  memoized per display list in splitInfo.iso; paint cache key isoKey. Limits: isoMaxArea,
  isoMaxDevPx, isoMaxItems. Not isolated: groups holding canvases, backdrops, unbounded items.
- vpbackdrop.go: top-level backdrop-filter groups of the viewport layer keep the split;
  ViewportSegments / PaintViewportSegment / ApplyBackdrop let the engine compositor reapply them.
- bands.go: hoistMargins (tighter per-kind margins), scrollbarParts only where bars show,
  hoistable row buckets; scrollLayerWhy ignores blur(0).
- DONE (compositor round 4): "layers in paint order", below.

## Layers in paint order, scrolling backdrops, large blurs (compositor round 4, 2026-12-23)
- layers.go: PaintLayers partitions the display list into ordered scrolling/viewport layers by
  greedy overlap (Chromium-like; units = top-level items or whole top-level groups; viewport rects
  swept over the scroll range so the plan holds at every offset; at most maxPaintLayers = 16;
  memoized in splitInfo.plan). PaintLayerTo / LayerBandItemsFor (bandScanSel) / LayerBackdrops.
  A top-level scrolling group with a blend mode that must go above the first layer goes into a
  blend layer (PaintLayer.Blend; groups of one mode that do not overlap each other; PaintLayerTo
  with backdrop false paints them without the mode, the engine composites the layer with it:
  amazon's multiply product images under its sticky bar). Fails (engine falls back to direct
  paint) on nested blends or viewport blends above the first layer, unbounded content, more than
  16 layers or maxPlanChecks rectangle tests.
- Top-level backdrop-filter groups of the scrolling layer no longer fail computeSplit
  (splitInfo.sBackdrop): they go strictly above whatever they overlap, several per layer
  (they overlap nothing of their layer painted before them); the engine applies them over what it
  composited below (Backdrop.Translated moves one with the scroll). ScrollLayerSplit(In) stays
  false for such lists (only the layers path can paint them). Nested backdrops still fail.
- gfx/filter/blurdown.go: Gaussian blurs with sigma >= 32 device px downsample by a power of two
  (box average, reduced sigma >= 8), blur, and upsample bilinearly, as Skia does (max 1-2 levels
  off the full blur in TestBlurDownMatchesFull). lemonde's `filter: blur(10rem)` cards: headless
  full page 1.4-1.9 s -> 0.9 s. LEFT: blurred groups containing images are still not cached (the
  filter cache excludes replaced content, see item (1) above), so such a group reblurs on every
  paint that touches it (now ~4x cheaper).
- LEFT: HoistRange is no longer used by the engine (the plan covers the whole scroll range); kept
  exported.

## List boxes (fs-webapp, 2026-12-23)
- layout/listbox.go draws `<select multiple>` / `<select size=N>` (N > 1) as a list of rows (options, optgroup
  labels), scrolls them through SetScroll/ScrollPosition/ScrollInfo and includes the rows' state in the select's
  volatile signature (bands.go). Rows are not laid-out option boxes (Chromium lays options out as blocks): row
  height is the select font's normal line height (Chromium: the option's line box plus 1px padding, so 16px
  DejaVu Sans rows are 20.2px there, 19.25px here), option styles other than color and background-color are
  ignored and options have no client rects. A real block layout of the options inside the select would fix all
  three; the engine's hit mapping (engine/listbox.go) would then use the boxes.
- Print page count (features dogfood, 2026-12-23, forwarded by fs-print): a Wikipedia article prints
  12 pages here vs 10 in Chromium (MDN 5 = 5, Go blog 3 = 3). Likely the print-media layout of
  Wikipedia's print styles (wider/narrower content, figure/table break avoidance or line heights)
  rather than the page size, which matched on the other sites. Worth a reduced testdata/print case
  for internal/printoracle (compare per-page first/last lines to find where pagination diverges).
- File inputs: `replFile` always draws "No file chosen"; with a selection (webapi.SetInputFiles, set by the agent API) it should show the file name or "N files". The selection lives in webapi user data (`webapi.InputFiles(n)`), which layout cannot import: needs dom to own the selection or a hook (engine/TODO.md, file inputs).

## Top layer (mcpfix-dialog, 2026-12-23): modal dialogs (toplayer.go)

Done: `dom.Document.ModalDialogs()` paint after the root stacking context,
each as its own stacking context (skipped where `collect` meets them), over
a viewport-sized `::backdrop` box (background only) that hit-tests as the
dialog; hit testing skips inert nodes (`dom.Node.Inert`: behind a modal
dialog, `inert` attribute) in `hitItem`, a miss gives the top modal dialog;
find in page skips inert text. Left:
- The top-layer box keeps its place in the box tree: an ancestor with a
  transform/filter/contain (fixed containing block) still positions and
  transforms it, and its clip chain is assign's (fixed boxes escape
  ordinary overflow clips). Spec: containing block = ICB, no ancestor
  effects. Needs reparenting under the root at build time.
- `::backdrop`: done (2026-12-25) — borders, padding/background-clip, box-shadows,
  opacity, filter, backdrop-filter, outline and clip-path are now painted (toplayer.go).
- The display list is rebuilt only by layout: a modality change that
  changes no computed style (author styles equal to the UA `dialog:modal`
  ones) leaves the old paint order until the next layout.
- Popover (`:popover-open`) top layer can share topLayerBoxes once dom
  tracks a general top layer list.

## Glyph copies (styleperf3 for the GC agent, 2026-12-23): layout/gfx-text boundary
70k-element test page (paragraphs, small tables, svg): after GC, shaped glyphs hold about
115 MB of the 400 MB live heap in three copies of the same `text.Glyph` values (80 bytes each:
Face interface, ID, Size, Cluster, X, Y, Advance, XOffset, YOffset):
- gfx/text shapeCache.put stores a copy (15.5 MB), and shapeCache.get returns a fresh copy,
  which becomes `inlineItem.glyphs` (shaper.shape: 43 MB);
- layout sliceGlyphs copies each line's part again for its fragment, rebased to x=0 and
  reversed for RTL (56.5 MB), plus lineBreaker.finish frags (28 MB).
Proposal (needs the layout and gfx owners):
1. Fragments reference the item's glyphs: `frag.glyphs = it.glyphs[g0:g1:g1]` plus `frag.gx0`
   (the X of the first glyph), with paint/hit-testing/selection reading `X - gx0`; RTL parts
   keep a copy (or a `reversed` flag read by the painters). Every writer of fragment glyphs
   (applyTabs, justifyGlyphs, the ellipsis code in inline_line.go, interrupt.go cluster
   offsets) copies first (an `ownGlyphs` flag), as the item writers do (inline.go letter- and
   word-spacing, fonts.go cluster rebasing).
2. shapeCache.get returns the cached slice with its capacity clipped (read-only contract);
   layout copies only where it writes (item 1's writers).
3. Compact Glyph: Face and Size per run (the fragment has the font already); float32 X /
   Advance / offsets; int32 Cluster: 80 -> 32 bytes, which shrinks every copy that is left.
1 and 2 alone remove ~70 MB on that page and most of lineBreaker/sliceGlyphs' allocation
volume (also ~20% of wikipedia layout time with GC, see above).

## From ytperf (video playback, 2026-12-24)
- layout/occlude.go: paintLayer skips the items under an opaque playing
  video (MediaFrameOpaquer) and applies rounded clips as rectangles where
  the canvas clip is away from their corners (also outside video pages).
- Isolated filter groups now cache a group holding one still <img>
  (isoKey.img: the bitmap the embedder's paint cache vouches for, kept
  alive by the key), and occluded passes share one isolated image per
  paint (painter.isoMemo). YouTube's blurred thumbnail behind the player
  (ytd-thumbnail, filter: blur(15px)) is still re-blurred once per video
  frame (~9% of a 1080p60 profile): the group holds more than the <img>
  (overlay icons: inline SVG, which isoKeyFor refuses). Accepting inline
  SVG whose DOM did not change (an SVG generation in the key) would make
  it a copy.

## Huge text runs (from resbudget, 2026-12-24)

A hostile page that appends a few multi-megabyte text nodes without break
opportunities (`'x'.repeat(4<<20)` sixteen times, 64 MB, under the DOM
budget) keeps the page's loop in layout for more than 18 s, the heap
growing by about 100 MB/s (`collectInline` concatenating the run,
`lineBreaksLong` / `segment.LineBreaks` per relayout); 268 MB of such text
reached 42 GB of heap. Layout polls the interrupt hook only while script
runs, so neither Stop nor the memory governor (`Page.StopOutOfMemory`)
cuts it. Wanted: bound the work and memory per inline run (cap the text
laid out per run, or lay out unbroken runs in slices without
concatenating), and an abort flag the engine can raise outside script.
Partial (2026-12-25): `lineBreaksLong` (interrupt.go) now splits and polls
on huge non-letter runs (digits, punctuation, CJK, emoji) using a bounded
scan window and context overlap.

## image-orientation (imgorient, 2026-12-24)

- `image-orientation` (css InheritedStyle.ImageOrientation, layout-
  affecting) is applied by replaced.go loadImage (<img>, video poster,
  list-style-image, content: url()) and paintbox.go resolveImage (CSS
  backgrounds, masks, border-image) through
  resource.ImageForOrientation; svg/image.go does the same for SVG
  <image>. Providers return upright images; `none` asks the optional
  resource.ImageOrientationProvider. Still failing: WPT
  image-orientation-none-cross-origin-svg (foreignObject <img> and
  SVG-as-image data: images inside a none subtree). CSS cursor images
  were not checked (WPT image-orientation-cursor is manual).

## text-emphasis (dfmisc-emph, 2026-12-24)

- Implemented in emphasis.go (marks painted by paintText, line spacing by
  emphasisShift from finish, matched against Chromium 156 in
  testdata/oracle/{paint,inline,writing-mode,css}/text-emphasis-*).
- Done (2026-12-25): marks now cast `text-shadow` (paintEmphasisShadow) and
  recolour inside `::selection` when `text-emphasis-color` is `currentcolor`
  (emphasis.go, painttext.go).
- Vertical writing modes: marks go around the em box centred on the
  central baseline; Chromium puts circle marks up to 2px further from
  the text than ours (dot marks match), see the tolerance of
  writing-mode/text-emphasis-vertical. CJK stays sideways in our
  vertical modes, so marks follow the sideways glyphs.
- Line spacing: the first line of a block continues the annotation
  space of the line box right before it only when nothing separates
  them (prevLineAnno: no margin, border or padding); Chromium also uses
  margins as space (a margin smaller than the overflow moves the line
  less), not modelled. Ruby annotations, which share Blink's mechanism,
  are not handled.
- The mark glyph comes from the text's primary font (with fallback) at
  half size; Blink takes the mark font's metrics from the fallback font
  that has the mark, we use the em box of the primary font.

## foreignObject geometry queries (discordcss, 2026-12-24)
Done (foreignquery.go): BorderBox, ClientRects, TextClientRects, Offset
(the foreignObject is the offsetParent, as in Chromium), ScrollInfo and
the new `SVGViewport` answer for foreignObject content and for <svg>
inside it, mapped through the svg box's transforms, content box,
viewBox and SVG transforms (svg.ForeignObjectPlacement); inline SVG hit
testing passes the tree's resources (`SVGHitTestWith`) so hits use the
painted layout; the per-document cache holds 256 trees. Left:
- Scroll containers inside foreignObject content: SetScroll /
  ScrollPosition do not reach them (and the cached tree is rebuilt on any
  change), so scrollTop=, scrollIntoView inside them and wheel scrolling
  do nothing there.
- Done (2026-12-25): CaretRect, RangeRects, TextPositionAt, ClipChain and OwnClip
  now support content inside `<foreignObject>` (foreignquery.go, clipchain.go,
  selection.go). Left: LinkAt/CursorAt details in query.go.
- foreignKey includes the document's Version: any DOM mutation anywhere
  relays out every cached foreignObject tree at the next paint; per-tree
  dependency tracking (the subtree's change epoch) would avoid it on
  busy pages (chat apps).
- webapi ResizeObserver sizes come from BorderBox, i.e. transformed (for
  foreignObject content in a scaled viewBox, but also for any CSS
  transform): they should be untransformed layout sizes (webapi/observers.go).
- Shapes inside <defs>/<mask>/<clipPath>/<symbol> (not rendered) report
  the outer <svg>'s content box from getBoundingClientRect (Discord's
  avatar masks: path/use/rect at 16,32 40x40); Chromium answers 0,0 0x0
  for them, and for filter primitives (fe*) display none vs Chromium's
  computed inline.

## Custom scrollbars (::-webkit-scrollbar, webkitscrollbar.go)
Done: gutters from the ::-webkit-scrollbar width/height (min/max, auto =
default, display:none / 0 hide), scrollbar-width/scrollbar-color != auto
select the standard bars (Chromium 121+), bar/track/thumb/corner painted
as boxes, viewport from the root's (else the body's) style,
scrollbar-color on classic bars. Left:
- ::-webkit-scrollbar-button and -track-piece are not drawn (they parse
  and never match); :hover/:active on the thumb never match (no thumb
  hover tracking); opacity, box-shadow and thumb margins are ignored.
- The viewport's horizontal bar stays an overlay bar (no gutter), as for
  classic bars; find-in-page tick marks are not drawn on a custom
  vertical viewport bar.
- engine/scroll.go startScrollbarDrag: the hit strip is scrollbarHitW
  wide whatever the bar's thickness, and it starts drags on hidden bars
  (custom display:none / 0, scrollbar-width: none); its thumb geometry is
  the overlay one (no min-height, no track margins).
- webapi parsePseudo (getComputedStyle(el, '::-webkit-scrollbar')) does
  not know the scrollbar parts (css.PseudoScrollbar...).

## Idle paint cost (2026-12-24): band scan memo

bandmemo.go keeps, per display item, its band range and its hash between
band scans (BandItemsFor), so that a display list patched in place every
frame (amazon.fr's skeleton shimmer: about 1,700 boxes restyled at 60 Hz,
none of them on screen) rescans only the patched items. What is left per
animation frame on that page (lab Zen3, 60 steps/s):
- layerSplit runs again after every patch (dl.gen changes): about 0.3 ms
  a frame, mostly fixedBackground over every item (cache misses). A patch
  that touches no group, filter, background-attachment or ink margin
  could keep the split, but the layer plans it memoizes depend on item
  inks: carrying them over needs care.
- VolatileItems (volatileSig) runs on every content change: about
  0.2 ms a frame.
- The memo costs 56 bytes per display item of a painted tree. The engine
  drops it when a page is hidden and when a tree is replaced
  (DropPaintMemos).

## Ideas from other engines (2026-12-26)

Merged from independent-engine studies (pure Go, bounded work, skipping
fixed-point rewrites and GPU-only paths). Gain figures are study estimates
to confirm with benchmarks before landing.

- **9-patch box-shadow mask cache (outer and inset)**: Key cached blurred
  box-shadow masks by `(radii, blurSigma, clipMode, dpr)` over a minimal
  `2*(maxRadius + 3σ) + 2` rectangle rather than full box `(w, h)`,
  stretching the 4 edges and skipping the hollow center for outer shadows,
  and cache inset shadows the same way (`layout/shadowcache.go`,
  `layout/paintborder.go`; pairs with 9-patch rounded clips in
  `gfx/TODO.md`). Estimated gain: 5x–30x lower box-shadow blur CPU and
  10x–50x lower shadow-cache memory across differently sized cards/panels
  (estimate). Effort: small–medium. Risk: low (fall back to full-size blur
  when `2*(maxR + 3σ) >= w` or `h`, or under non-axis-aligned transforms;
  verify with `TestShadowCacheMatchesUncached`). Idea from: WebRender
  (Servo).

- **Partial relayout boundaries (subtree-isolated relayout)**: Classify
  layout-isolated roots (definite-size `contain: layout size` / clipped
  BFCs, abspos/fixed boxes with saved inputs, in-flow `<svg>` viewports,
  with no escaping abspos/fixed descendants or anchor fallbacks); when all
  dirty nodes stay inside one root, relayout only that root from its saved
  `Box.lc` inputs and splice overflow and display items in place
  (`layout/incremental.go`, `prebuild.go`, `overflow.go`, `display.go`).
  Estimated gain: 5x–20x faster forced relayouts (~10–25 ms -> 1–3 ms on
  13k-element pages) inside modals, panels, and virtualized lists
  (estimate). Effort: large. Risk: high (escaping abspos, counters,
  baselines, and ancestor overflow; fall back to full `Relayout` whenever
  isolation breaks). Idea from: Ladybird (LibWeb), Servo.

- **Cached width-independent `PreparedInlineContent` and tail-only wrap**:
  Separate inline formatting into cached width-independent preparation
  (whitespace collapse, UAX #14 breaks, bidi, OpenType shaping, baseline
  extents) surviving across intrinsic probes, flex/grid retries, scrollbar
  passes, and resizes, plus width-dependent line breaking; keep `mmCache`
  on height-only edits and optionally rewrap only from `wrapRef` when
  appending to simple float-free LTR blocks (`layout/inline.go`,
  `intrinsic.go`, `box.go`, `incremental.go`). Estimated gain: 25–45%
  faster resizes and multi-pass text layouts, 15–30% faster initial
  flex/grid layouts, and 2x–5x faster streaming appends (estimate). Effort:
  medium (`PreparedInlineContent`/`extremesDirty`) to high (tail-only
  wrap). Risk: low–medium (invalidate on font/text/style/`::first-line`;
  bound cache bytes; keep tail wrap off for floats/bidi/justify).
  Idea from: Ladybird (LibWeb), Dillo.

- **Multi-slot observation-driven layout/intrinsic caches and `FlowMemo`**:
  Keep a dedicated `final` layout slot separate from a lazily allocated
  4–8 slot measure cache with clock-hand LRU (ending 2-state measure vs
  row-height thrashing in table cells and flex/grid items), add a 1-byte
  observed-input mask on `layoutEntry` and intrinsic caches so unobserved
  `cbW`/`cbH` changes still hit, and add a compact `FlowMemo` for O(1)
  vertical repositioning of unchanged non-BFC blocks (`layout/incremental.go`,
  `fcglue.go`, `sizecache.go`, `intrinsic.go`, `block.go`,
  `table/layout.go`). Estimated gain: 15–50% faster layout and incremental
  relayout on nested grid/flex/table and scroll-linked pages (estimate).
  Effort: small–medium. Risk: low–medium (guard every unobserved bit with
  `FuzzIncremental`). Idea from: Taffy, Ladybird (LibWeb).

- **Spatial Y-bucket band index, memoized `groupBounds`, and chunked
  display lists**: Build a lazy per-spatial-node Y-bucket index of
  top-level display items/effect groups (like `hitindex.go`) and memoize
  `painter.groupBounds` per `(dl.gen, transform, spatialGen)` so band
  paints stop scanning the whole list; retain per-stacking-context display
  chunks and hoisted stacking-context lists on carried boxes so
  `buildDisplayList` copies clean subtrees verbatim (`layout/display.go`,
  `paint.go`, `bands.go`, `spatial.go`). Estimated gain: 40–60% faster
  sequential band recording, ~8% CPU saved on frequent-repaint pages, and
  30–80% faster incremental display-list rebuilds (estimate). Effort:
  small–medium (Y-buckets/`groupBounds`) to medium–large (chunks). Risk:
  low–medium (cut chunks at stacking contexts / self-contained BFCs to keep
  CSS Appendix E paint order). Idea from: WebRender (Servo), Ladybird
  (LibWeb), Blitz.

- **General front-to-back opaque rectangle occlusion culling**: Extend
  `layout/occlude.go` beyond playing `<video>` frames to collect up to
  16–32 large, opaque, axis-aligned `dBox` (inscribed inner rect for
  rounded corners) and opaque `dReplaced` images outside effect groups,
  skipping earlier items hidden behind modals, banners, sticky headers, and
  full-bleed sections (`layout/occlude.go`, `layout/paint.go`). Estimated
  gain: 10–30% faster viewport/band rasterization on layered pages, <0.1 ms
  overhead when capped (estimate). Effort: small. Risk: low (strictly
  require `alpha == 255`, `opacity == 1`, no filter/mask/blend/backdrop
  above, axis-aligned transform). Idea from: WebRender (Servo).

- **Coarse-grained parallel text shaping and independent-subtree layout**:
  Phase 1: pre-shape dirty IFCs across `min(GOMAXPROCS, 4..8)` goroutines
  when >= 16 IFCs or >= 8 KiB text need shaping (with concurrency-safe
  `gfx/text` shape cache). Phase 2: fork independent BFC, flex, grid, and
  table-cell subtrees once `subtreeSize >= 64–128` and `activeFloats == 0`,
  merging per-worker `absq` and atomic `work` budgets in DOM order after
  join (`layout/layout.go`, `inline.go`, `block.go`, `flex/flex.go`,
  `grid/grid.go`, `table/layout.go`, `gfx/text/shapecache.go`). Estimated
  gain: 1.5x–2.5x faster cold shaping and 1.4x–2.5x faster cold layout on
  4–8 cores (estimate). Effort: medium (Phase 1) / large (Phase 2). Risk:
  medium–high (data races, deterministic ordering, interrupt polling; test
  with `-race -cpu 1,2,8`). Idea from: Blitz, Servo, Ladybird (LibWeb),
  Ekioh Flow.

- **Display-list (`dl.items`) recycling and modest `Box` slab allocation**:
  Recycle `dl.items` slices via an explicit `Tree.Release()` into
  `internal/scratch` / lineage spare slot once the engine drops old trees
  (and move rare `dPush` effect fields to a side table, shrinking `ditem`
  128 B -> ~96 B), and allocate fresh `Box`es from 32–64-box slabs copying
  lone carried survivors out of mostly-dead slabs (`layout/display.go`,
  `build.go`, `engine/render.go`, `internal/scratch`). Estimated gain:
  15–30% fewer layout allocations (~2 GB `dl.items` + ~1.1 GB `newBox` in
  perfbench) and 10–15% lower Layout + GC CPU (estimate). Effort: medium.
  Risk: low–medium (only release after tiles/compositor/vpcache drop old
  trees; prevent slab pinning on carried boxes). Idea from: NetSurf, Dillo,
  Blitz.
