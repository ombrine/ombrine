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
  (horizontal) sizes. Flex/grid/table containers are never orthogonal
  roots, and a vertical root element does not change the viewport scroll
  origin.

## Known gaps

- `box-decoration-break: clone` is ignored (inline fragments are always sliced).
- `text-align: -webkit-center` only centers inline content. It does not
  center block children.
- `vertical-align` on table cells: only top/middle/bottom/baseline (see the
  layout/table gaps).
- Hyphenation (`hyphens: auto`) isn't done. Soft hyphens are break
  opportunities, but no hyphen glyph is drawn.
- `text-overflow: ellipsis` is only handled for LTR lines and only at the
  end of the line (no string values).
- Text shaping is per item with the gfx/text shaper. Arabic has no joining
  forms (gfx/text limitation, see gfx/TODO.md). GSUB support covers
  standard ligatures only.
- Bidi: runs are reordered per line (UAX #9 L2). `unicode-bidi` values
  other than `normal` are treated as `normal` (isolates ≈ embeddings).
- Tab stops are approximated by `tab-size` × space width. They don't snap to
  real tab stops.
- `position: sticky` is basic: it uses the nearest scroll container or the
  viewport and is constrained by the parent's content box. It ignores
  scroll-padding and nested sticky interactions.
- Abspos grid children: `grid-area` names resolve through the line names
  (`a-start`/`a-end`); `span` against an `auto` line resolves to the
  padding edge.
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
- Incremental layout is not implemented: Layout always rebuilds the box tree.
  SetScroll does not need a relayout or a display-list rebuild, because
  spatial nodes are evaluated at paint time.
- Quirks mode: html/body fill the viewport, auto-height blocks are skipped
  when resolving percentage heights, and the UA default margins of the
  first/last child of body and table cells are ignored. The cascade
  origin is not recorded, so "UA default margin" is recognized by value
  (the element's default em margin, e.g. p 1em, h1 0.67em) and only for
  direct children (Blink also lets the quirk pass through nested empty
  margins).
- HitTest returns elements, never text nodes (TextPositionAt returns text
  positions). For pseudo-element boxes it returns the originating element.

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

## Cross-package needs

- svg: none. The hooks `RenderSVG`, `SVGIntrinsicSize`, `SVGHitTest` and
  `RenderSVGDocument` are wired by the embedder (cmd/render, engine). Masks
  and clip paths reuse `RenderSVG` to render `<mask>`/`<clipPath>` children.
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

gfx/text.Shape is now an OpenType shaper (GSUB/GPOS, script shapers,
variable and color fonts, emoji clusters). The API is backward compatible;
these changes let layout use the new parts.

1. **Pass CSS font features** in `shapeOpts` (layout/fonts.go) through
   `text.ShapeOptions.Features` (`[]text.Feature{Tag, Value}`, applied after
   the defaults, so later entries win):
   - Font variants, in this order, then `font-feature-settings`:
     - `font-variant-ligatures`: common → liga, clig; discretionary → dlig;
       historical → hlig; contextual → calt; `no-*` → the same tags = 0.
       Keep `NoLigatures` for `none`.
     - `font-variant-caps`: small-caps → smcp; all-small-caps → smcp + c2sc;
       petite-caps → pcap; all-petite-caps → pcap + c2pc; unicase → unic;
       titling-caps → titl.
     - `font-variant-numeric`: lining-nums → lnum; oldstyle-nums → onum;
       proportional-nums → pnum; tabular-nums → tnum;
       diagonal-fractions → frac; stacked-fractions → afrc; ordinal → ordn;
       slashed-zero → zero.
     - `font-variant-east-asian`: jis78/83/90/04 → jp78/jp83/jp90/jp04;
       simplified → smpl; traditional → trad; full-width → fwid;
       proportional-width → pwid; ruby → ruby.
     - `font-variant-position`: sub → subs; super → sups.
   - `font-feature-settings` (`cs.FontFeatureSettings`) goes last, verbatim.
   - Synthesized small caps should only be used when the face lacks smcp
     (`text` has no query yet; keep the current behavior until then).
2. **Pass `font-variation-settings`** (`cs.FontVariationSettings`) as
   `ShapeOptions.Variations` (`[]text.Variation{Tag, Value}`). Weight,
   width and slant already go through `FontDB.Match`.
   `font-optical-sizing: auto` is applied automatically (opsz = font size
   in px). For `none`, pass `Variation{"opsz", <axis default>}`; get the
   default from `text.VariationAxes(face)`.
3. **Pass the content language** (the `lang` attribute, inherited) as
   `ShapeOptions.Language` (BCP 47, e.g. "tr", "sr-Latn", "ur"). It selects
   the OpenType language system (Turkish i, Serbian forms, Urdu digits).
   It must be part of any shaping cache key.
4. **Mark offsets.** `text.Glyph` has new `XOffset` and `YOffset` fields
   (GPOS mark and cursive displacement in px, y down). `DrawText` and
   `Glyphs.Path` draw at `X+XOffset, Y+YOffset`.
   - sliceGlyphs, justifyGlyphs and the RTL and tab re-basing in inline.go
     copy whole Glyph structs, so the offsets survive. Keep it that way:
     never rebuild Glyphs from only ID, X and Advance.
   - The paint-band hash in bands.go (around line 516) must also hash
     `g.XOffset` and `g.YOffset`. Otherwise a change in mark position can
     reuse a stale band.
5. **Cluster semantics.**
   - `Glyph.Cluster` is the UTF-8 byte offset of the cluster start.
   - A cluster can span several characters (ligatures, Indic syllables,
     emoji ZWJ sequences, flags, base + marks), and several glyphs can
     share one cluster. Marks have `Advance == 0`.
   - Clusters are monotonic: non-decreasing for LTR, non-increasing for an
     RTL run (visual order), so the `it.cum` loop in inline.go is valid once
     RTL runs are reversed to logical order.
   - Line breaking and `sliceGlyphs` must never split a cluster.
   - justifyGlyphs should widen only the last glyph of a cluster whose
     source byte is a space. It already does this, because space clusters
     are single glyphs.
6. **Caret, selection and DOM offsets.**
   - Use `text.UTF16Offset(s, byteOff)`, `text.ByteOffset(s, u16)` and
     `Glyphs.UTF16Clusters(s)` to convert between glyph clusters and DOM
     (UTF-16) offsets.
   - Inside a multi-character cluster (an "ffi" ligature, an Indic
     conjunct), selection.go should split the cluster advance evenly among
     its grapheme boundaries (`text.GraphemeBoundaries`). Never place a
     caret inside an emoji sequence or a syllable whose glyphs were
     reordered.
7. **Bidi and script.**
   - Shape one bidi level run at a time with `RTL` set, as now.
   - Script itemization and font fallback (including the color emoji font
     for emoji-presentation clusters) happen inside Shape. Pass whole level
     runs; do not split by script or font in layout. Splitting breaks
     Arabic joining and Indic syllables across the split.
   - Arabic joining also crosses inline element boundaries in browsers
     (`<b>` inside a word). To get that, shape the whole text of the
     paragraph's level run once and slice the glyphs per element by cluster,
     instead of shaping each inline item separately.
8. **Color glyphs.** `DrawText` draws COLR/CPAL, CBDT and sbix glyphs
   itself. Do not replace a glyph's paint with the text color for emoji.
   Text-shadow and `color` only affect outline glyphs (and COLR
   foreground-color layers), as in browsers.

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

- **block/replaced-canvas-ratio, block/replaced-min-max-ratio** — style
  bug 7 in "Bugs found in other packages" (canvas width/height
  attributes become CSS sizes).
- **Font metric rounding** (inline/strut-line-box, inline/image-baseline-gap,
  inline/inline-block-shrink-to-fit, flex/inline-flex) — Blink rounds the
  primary font's ascent and descent to whole pixels and floors the
  half-leading; we keep them fractional. DejaVu Sans 16px with
  line-height 20px: our baseline is at 15.54px (half-leading 0.6875 +
  ascent 14.85), Chromium's at 15 (0 + 15). A 10x10 inline-block on that
  line: expected `[0,5,10,10]`, actual `[0,6,10,10]`. DejaVu Sans Mono 20px
  inline content area: 23.28px vs Chromium 24px (19+5). A 50px
  inline-block line box: 54px vs 55px. Every text line is affected by up to 1px.
- **overflow/overflow-clip-margin** — `overflow:clip;width:100px` with a
  200px child: expected scrollWidth 200, actual 100 (ScrollInfo).
- **overflow/text-overflow-ellipsis-size** — `width:100px;white-space:
  nowrap;overflow:hidden;text-overflow:ellipsis` with 25 monospace chars at
  20px: expected scrollWidth ≈301 (the same as without ellipsis, which we
  get right), actual 100: the ellipsis truncation shrinks the scrollable
  overflow.
- **paint/hr-inset** — UA `<hr>` (1px inset border, computed colours equal
  in both engines): painted top/bottom border rows are rgb(77,77,77) /
  rgb(192,192,192), Chromium rgb(154,154,154) / rgb(238,238,238). Inset /
  outset shading differs from Blink.
- **paint/list-markers-hr** — `ul{font:16px/20px "DejaVu Sans"}`,
  `li{height:20px}`: Chromium paints a 5x5 disc whose left edge is at
  x=23 and a 5x5 square; ours paints the disc at x≈28 and an 8x9 square.

## Requests from webapi

Both done: `Tree.GridTracks` and `Tree.BoxEdges` (layout/query.go).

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

## Race/flake findings (lab)

* `TestPerformance2000Elements` fails under `-race` (443 ms vs. the 100 ms
  bound; the race detector slows code 5-20x). It already skips the bound
  with `-short`; also skip it in race builds (a `//go:build race` const, see
  js/review_race_test.go or svg/racebuild_on_test.go). No data races in
  layout (`go test -race -count=10 -cpu 1,2,8 ./layout/...`).
