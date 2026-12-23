# layout

Box tree construction, layout (block, inline, flex, grid, table,
multi-column, positioned and vertical writing modes) and painting through a
display list. `TODO.md` lists the gaps and limits.

```go
t := layout.Layout(doc, resolver, provider, layout.Viewport{W: 1280, H: 800, DPR: 1})
t.SetScroll(nil, 0, scrollY)
t.Paint(canvas, dirtyRect) // canvas translated by (-scrollX, -scrollY)
```

## Queries

| API | Purpose |
| --- | --- |
| `HitTest(x, y) (*dom.Node, geom.Point)` | topmost element at a document point |
| `BorderBox(n)`, `ClientRects(n)`, `Offset(n)`, `ContentBox(n)` | geometry |
| `BoxEdges(n)`, `GridTracks(n)` | used margins/borders/paddings; used grid track sizes |
| `ScrollInfo(n)`, `SetScroll(n, x, y)`, `ScrollPosition(n)` | scrolling (`n == nil`: viewport) |
| `CursorAt`, `LinkAt` | pointer feedback |
| `FrameAt(x, y) (frame *dom.Node, fx, fy float64, ok bool)` | frame hit-test delegation |
| `TextPositionAt`, `RangeRects`, `CaretRect` | text positions, selection, caret (below) |

All coordinates are document coordinates (CSS px, viewport scroll not
applied). Transforms, the clip chain, `clip-path`, `pointer-events` and
`visibility` are honored by every query.

## Text positions, selection and carets

```go
func (t *Tree) TextPositionAt(x, y float64) (node *dom.Node, offset int, ok bool)
func (t *Tree) RangeRects(startNode *dom.Node, startOff int, endNode *dom.Node, endOff int) []geom.Rect
func (t *Tree) CaretRect(node *dom.Node, offset int) geom.Rect

type Selection struct {
    StartNode   *dom.Node
    StartOffset int
    EndNode     *dom.Node
    EndOffset   int
}
t.Selection = &layout.Selection{...} // painted by the next Paint; nil clears it
```

- Offsets are DOM offsets: UTF-16 code units into a text node's data, or a
  child index for element boundary points. These are the same as
  `Range.setStart` and `Selection.anchorOffset`.
- `TextPositionAt` returns the nearest text position (a text node and an
  offset) for a point. The point can be in a line's gap, beside a line or
  below the last line, as with caret placement on click. It uses each
  glyph's half-advance to decide between the offsets before and after it,
  and handles RTL runs. ok is false when no text is near.
- `RangeRects` returns one rectangle per selected line fragment, each the
  full line height. The boundary points can be in any order, and element
  boundary points are accepted. Collapsed whitespace and `display: none`
  text produce no rectangles.
- `CaretRect` returns a 1px wide rectangle (line height tall) at a
  position. An element boundary point uses the nearest text position, and
  an empty block uses its content-box start.
- Selection painting draws the background behind the selected glyphs, then
  repaints them in the selected color, honoring `::selection` (`color`,
  `background-color`). The default is a translucent blue background with
  the text color unchanged.
- `cmd/render -select <id>` selects an element's contents, for visual
  checks.

## Masks and clip paths

- `mask-image` (and `-webkit-mask-*`, plus the `mask`/`-webkit-mask`
  shorthands): url() images (raster and SVG), gradients, `image-set()`,
  and references to an SVG `<mask>` in the same document (`url(#m)`), with
  `maskUnits`/`maskContentUnits` and `mask-type`. Also supported:
  `mask-size`, `mask-position`, `mask-repeat` (including space/round),
  `mask-origin`, `mask-clip`, `mask-mode` (alpha/luminance) and
  `mask-composite` (add/subtract/intersect/exclude, and the -webkit-
  keywords). A mask image that is not loaded yet hides the element, as in
  browsers. CSS images used by backgrounds and masks are prefetched at
  layout time, so the engine loads them before the first paint.
- `clip-path`: `inset()`, `circle()`, `ellipse()`, `polygon()`, `path()`,
  `rect()`, `xywh()`, with `round` radii and a geometry box
  (margin/border/padding/content/fill/stroke/view-box). Also
  `url(#clipPath)` references with `clipPathUnits`. Basic shapes clip
  both painting and hit testing. SVG references clip painting only,
  through a mask layer; hit testing ignores them.

## ::first-letter and ::first-line

Generated for block containers when a rule targets them. `::first-letter`
covers leading punctuation and can be floated (drop caps). `::first-line`
applies font, color, text-decoration and similar properties to the first
formatted line. When those properties change the font metrics, the line is
broken again with the first-line style, iterating until it is stable.

## Iframes

When the resource provider implements `resource.FrameProvider`,
`<iframe>`/`<frame>` content is painted by `PaintFrame` at the element's
place in the paint order. Transforms, clips, opacity, border-radius and
overlapping content all apply. `FrameAt` maps a document point to a frame
and to coordinates in its content box.

## Scrollbars

Classic, space-reserving scrollbars as in desktop Chrome on Linux:
`ScrollbarSize = 15` (`ThinScrollbarSize = 11` for
`scrollbar-width: thin`, nothing for `none`). Space is reserved for
`overflow: scroll`, for overflowing `overflow: auto`, and for the viewport
when the document overflows it. Set `layout.ScrollbarSize = 0` for overlay
scrollbars.

## Multi-column and vertical writing modes

Basic implementations, described at the top of `multicol.go` and
`vertical.go` (gaps are in `TODO.md`). Multi-column supports
`column-count`, `column-width`, `column-gap`, `column-rule`,
`column-fill` and `column-span: all`. Vertical writing modes support
`vertical-rl`, `vertical-lr`, `sideways-rl` and `sideways-lr` for block
containers. The CSS logical properties (`margin-inline-start` and so on)
are resolved by the cascade from `direction` and `writing-mode`.

## Tiled paint caches

`bands.go` lets an embedder cache the page in document-space bands (the
engine's tile cache, engine/tiles.go):

```go
func (t *Tree) ScrollLayerSplit() bool                                // can the display list be split?
func (t *Tree) PaintScrollLayer(c *gfx.Canvas, dirty geom.Rect)       // content that scrolls with the document
func (t *Tree) PaintViewportLayer(c *gfx.Canvas, dirty geom.Rect)     // fixed / viewport-sticky content, viewport scrollbars
func (t *Tree) BandHashes(bandHeight float64) []uint64                // per-band hash of the scrolling layer
func (t *Tree) BandHashesFor(bandHeight float64, bands []int) []uint64 // the same for some bands only
func (t *Tree) BandItemsFor(bandHeight float64, bands []int) ([]uint64, [][]BandItem) // with each band's items
func DiffBandItems(old, cur []BandItem) (rects []geom.Rect, ok bool)  // what changed in a band
func (t *Tree) VolatileRects() []geom.Rect                            // canvas, frames, form controls
const BandMargin = 64
```

- The split exists when the viewport layer is a suffix of the display
  list outside any effect group, and the scrolling layer has no
  `background-attachment: fixed` and no blur/drop-shadow filters (their
  result depends on the painted region). Otherwise paint with `Paint`.
- Painting the scrolling layer, then the viewport layer, is identical to
  `Paint`. Paint a band with its rectangle grown by `BandMargin`
  vertically: an item belongs to every band its ink rectangle grown by
  `BandMargin` touches, for painting and hashing alike.
- A band hash covers each item's kind, world matrix (so element scroll
  offsets), rectangle, clip chain, effect group, box geometry, glyphs and
  the paint-relevant computed style fields (by value, so a relayout that
  produces the same items yields the same hashes). Items clipped out of a
  band (by their clip chain) do not count for it. Items that paint state
  read outside the tree (canvas, iframes, form controls, inline SVG) are
  not covered: `VolatileRects` reports them, and the embedder repaints
  those rectangles whenever the state may have changed, including with
  every new tree. Groups with SVG mask/clip references get a per-tree
  nonce, so their bands always change on relayout.
- `BandItemsFor` also returns each band's items (item hash and a
  conservative document ink rectangle, bounded by the clip chain). An
  embedder that keeps the items a band was painted with repaints only the
  rectangles `DiffBandItems` returns: the items not matched, in paint
  order, by a longest common subsequence of the old and new lists (a
  hover color change repaints the link, not the band). `ok` is false when
  the lists are too different to compare cheaply.

## Embedder hooks

`RenderSVG`, `SVGIntrinsicSize`, `SVGHitTest` and `RenderSVGDocument` are
function variables set by the embedder (see `cmd/render` and
`engine/svgwire.go`). Masks and clip paths also use them.

## SVG foreignObject

`PaintForeignObject` and `HitTestForeignObject` (foreign.go) implement
package svg's `RenderForeignObject` / `HitTestForeignObject` hooks;
`InstallSVGHooks()` sets both (svg cannot import layout). The children of
a `<foreignObject>` get their own `Tree` whose root box is the
foreignObject itself (its inherited properties, initial non-inherited ones,
`display: block`, exactly box.W()×box.H()), laid out with the normal
entry point (`layoutPass` with `Tree.buildRoot`) against a viewport of the
box size, so it is a stacking context and the containing block of
absolute/fixed descendants; no viewport scrollbars, no canvas background
(fo's `background-color` fills the box). It is painted translated to
box.Min under the canvas' current transform; svg applies the transform,
overflow clip, opacity, filters and masks. Hit testing maps p by -box.Min
and uses the tree's hit test; hitting only the root returns nil. Nested
inline `<svg>` goes through the normal replaced path. The main tree never
has boxes for foreignObject children (the `<svg>` is replaced).

Trees are cached per foreignObject node (at most 32, LRU), keyed by
doc.Version, resolver, `r.Style(fo)` pointer (new after any style
invalidation), box size and font DB/generation, and re-validated against
the computed-style pointers of every element in the subtree and the
availability of images that were missing. Each entry is locked while in
use; a re-entrant use of a busy entry, nesting deeper than 8, or a
panic paints nothing. Layout work is bounded by the usual box/depth/work
budgets.
