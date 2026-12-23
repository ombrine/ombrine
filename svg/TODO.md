# svg: open issues and cross-package notes

## Needs from other packages (worked around inside svg/)

1. **Presentation attributes**: style.Resolver now installs presentational hints
   (style/hints.go), so `Resolver.Style(svgElement)` sees `fill="red"` etc. svg/style.go
   still computes SVG element styles itself, because it must (a) inherit through `<use>`
   instances from the `<use>` element, (b) inject SMIL-animated properties and
   attributes on top of the cascade, and (c) map the `mask` attribute (not in
   style's hint list) to the `mask` shorthand. It also applies `Resolver.Override`
   (CSS animations/transitions) to SVG elements. The duplicated hint declarations
   are harmless (svg's copies win only where no author rule competes).

2. ~~No `mask` shorthand in css~~: css now has the `mask` shorthand. svg maps
   the `mask` presentation attribute to it (author `mask`/`mask-image` rules
   win, `mask: none` in a sheet disables `mask="url(#m)"`), and masks are
   read only from `MaskImage`.

3. css resolves `url(#id)` in style sheets against the document URL (`url(doc.svg#id)`).
   svg handles this by accepting same-document absolute URLs in `fragmentID`.
   This is not a bug, but noted for anyone else who resolves paint and clip references.

## Not implemented / known gaps

- SMIL (svg/anim*.go, contract in README.md): `wallclock()` begin/end values never resolve;
  `accessKey()` needs the engine to call `TriggerAccessKey`. Syncbase instance times are
  re-derived when an interval changes, but SMIL's "interval pruning" on restart is
  simplified. `<animate attributeName="transform">` (not animateTransform) is discrete.
  Interpolation of lengths with different relative units (`%` vs `em`) is discrete;
  absolute units are converted to px. `min`/`max` clamp the active duration only.
  Values of CSS properties that are not presentation attributes animate only with
  `attributeType="CSS"`. The base value of a CSS property for to/by/additive animations
  is its presentation attribute, else the computed value for colors, paints, opacities,
  stroke-width, stroke-dashoffset, stroke-miterlimit and font-size; other properties
  without an attribute animate as if the base were empty (discrete).
  getBBox/getCTM (svg.BBox etc.) ignore animated values.
- `<foreignObject>` renders through `RenderForeignObject`/`HitTestForeignObject`, which
  the engine must wire to layout (layout/TODO.md, engine/TODO.md "Requests from svg");
  until then it paints nothing and hit tests return the foreignObject.
- Mask hit testing renders the mask for the pixel under the pointer and compares it with
  `MaskHitThreshold` (0.5); browsers ignore masks for hit testing.
- `BackgroundImage`/`BackgroundAlpha` read the pixels already painted on the current
  canvas target (the nearest group/layer, e.g. an opacity group), not an
  `enable-background` accumulation buffer. `FillPaint`/`StrokePaint` fill the filter
  region with the element's fill/stroke paint (gradients relative to its bbox).
- Filters on rotated or skewed content run in the element's user space (axis aligned,
  scaled to device resolution) and are then transformed to device space, as the spec
  requires. Huge filter regions are rendered at reduced resolution (cap `MaxBufferPixels`).
- `stroke-linejoin: arcs` is exact for straight segments (miter-clip); joins touching
  curves use bevel stroking plus a computed arcs region (osculating circles of the offset
  curves, clipped at the miter length), rasterized as one coverage mask. Dashed and
  non-scaling strokes fall back to miter-clip. Text strokes use miter-clip.
- Text: no bidi reordering inside SVG text beyond the per-run direction, no `text-overflow`/
  `inline-size` (SVG 2 auto-wrapped text), no SVG fonts. `textLength` spreads the difference
  over the characters' advances (`spacing`) or scales glyphs horizontally
  (`spacingAndGlyphs`), innermost element last. Vertical writing modes
  (`vertical-rl/lr`, `sideways-*`, SVG 1.1 `tb`): text-orientation `mixed` uses a simplified
  UAX #50 table (CJK/Hangul/Kana/emoji upright), upright glyphs advance by ascent+descent
  (no vertical metrics/`vert` features), textPath stays horizontal, decorations are not
  drawn under upright glyphs. `dominant-baseline`/`alignment-baseline` use font metric
  approximations (ideographic, mathematical, hanging).
- `enable-background`, `color-profile`, `color-rendering`, `shape-rendering` and `text-rendering` are ignored (always anti-aliased).
- `clip-path` with `<geometry-box>` keywords (e.g. `clip-path: circle() stroke-box`) uses the fill box.
- `vector-effect` values other than `non-scaling-stroke` (`non-scaling-size`, `non-rotation`, `fixed-position`) are ignored.
- `pointer-events: bounding-box` uses the fill bbox. Hit testing on text uses glyph cells, not outlines.
- `requiredFeatures` is ignored (SVG 2 behavior). `requiredExtensions` is true only for the XHTML namespace once foreignObject rendering is wired.
- External references in `<use href="other.svg#id">`, paint servers, filters and clips in other documents are unsupported (by design).
  `<image>` and `feImage` do load external rasters/SVGs through `resource.Provider`.
- Self-referencing `<image href="self.svg">` renders up to `MaxImageDepth` levels deep; Chrome renders nothing.
- XML: entity references declared in an external DTD are not expanded (see xml/TODO.md).
- `Render`/`HitTest` with a nil resolver now create a resolver for the document (presentation
  attributes need a cascade), so document style sheets apply there too.

## Performance notes

- The author-rule index used to drop presentation attributes that an author rule overrides
  (style.go `authorIndex`) is cached per style engine and rebuilt only when
  `css.Engine.IndexGeneration` changes (sheets, CSSOM edits, media). Per render, the styles of
  the SVG's elements are still computed afresh (`styler.compute`, ~50 µs for a 1-path icon);
  a per-element computed-style cache keyed on the resolver's invalidation would remove that too.
- `RenderDocumentWith` creates a fresh `style.NewResolver` per call (re-parses the image's sheets);
  the engine caches SVG image rasters by size (engine/paintcache.go), so this only costs on a miss.

## Housekeeping

- An accidental `go build ./cmd/svgrender` in the repo root left an 11 MB binary `/home/cde/browser-go/svgrender`.
  It is untracked and safe to delete. It was not removed because file deletion was not allowed.
- `svg/dbg_test.go` is an empty placeholder left from debugging (contains only `package svg`). It can be deleted.
