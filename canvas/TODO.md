# canvas — known gaps and cross-package notes

## Bugs found in other packages (worked around here)

- **gfx/canvas.go:537-560 (`paintWithShadow`)**: the shadow padding is computed from the
  unclamped deviation (`pad := int(math.Ceil(sigma*3)) + 1`) and used to size
  `image.NewAlpha`/`image.NewRGBA` buffers. Repro:
  `g := gfx.NewCanvas(image.NewRGBA(image.Rect(0,0,20,20)));
  g.SetShadow(gfx.Shadow{Blur: 1e7, OffsetX: 1, Color: color.NRGBA{A: 255}});
  g.FillRect(geom.RectXYWH(2,2,5,5), color.NRGBA{R: 255, A: 255})` panics with
  "makeslice: len out of range" (Blur 1e12: "NewAlpha Rectangle has huge or negative
  dimensions"). Workaround: canvas clamps the blur handed to gfx to 400 (σ = 200).
- **gfx/image.go:199 (`ToRGBA`)**: allocates `image.NewRGBA(src.Bounds())` without a size
  check, so `gfx.ToRGBA(image.NewUniform(color.White))` panics (and any huge image.Image
  allocates unbounded memory). Workaround: canvas rejects sources over `MaxPixels` before
  converting (drawImage draws nothing; createPattern raises InvalidStateError).
- **gfx/canvas.go:696 (`Canvas.Stroke`) + gfx/stroke.go:342 (`arcSteps`)**: the stroke
  tolerance is `DefaultTolerance/maxScale(ctm)` with no lower bound relative to the line
  width. Under a strongly non-uniform transform every curve is flattened into 4096 segments
  and every flattened vertex gets a round join of up to 1024 points. Repro:
  `g.SetTransform(geom.Scale(1e12, 1)); p := &gfx.Path{}; p.Circle(0, 20, 10);
  g.Stroke(p, gfx.StrokeStyle{Width: 1}, color.NRGBA{A: 255})` on a 64×48 canvas takes
  ~1.4 s (a stroked text run took >20 s in the fuzzer). Workaround: canvas strokes via
  `gfx.StrokeToPath` with a tolerance floored at 1e-4 × the half width, then fills.
- css (not a bug, a missing API): there is no standalone "parse and compute the `font`
  shorthand / `filter` value" function. canvas runs a declaration block through
  `css.Engine.Compute` with a dummy element (cssglue.go). Patching `InitialStyle().FontSize`
  for the parent does not work because the computed style keeps a private "derived from
  the medium keyword" flag that `em`/`%` sizes follow, so the parent style is itself computed
  from explicit declarations. A public `css.ComputeFont(value, parentSize, parentFamilies)`
  (and the same for `filter`) would remove this indirection.

## Gaps

- Text: no small-caps/all-small-caps synthesis (`fontVariantCaps` is stored and serialized;
  gfx/text has no GSUB); `textRendering` and `lang` are stored only; `fontStretch` is used
  for font matching only when the font database has stretch variants.
- TextMetrics: `hangingBaseline` is 80% of the ascent and `ideographicBaseline` is the
  descent line (Chromium's approximations); BASE tables are not read. Ink bounds ignore
  synthetic bold/oblique.
- `filter`: `url()` references are accepted and ignored (SVG filters need a document);
  blur deviations are capped at 100px and filters may spread at most 256px from the clip
  bounds. Color functions operate in sRGB.
- `drawImage`/patterns: the source image's natural size is its pixel size (no density-
  corrected sizes or SVG images; webapi rasterizes those first). `imageSmoothingQuality`
  "low"/"medium" are bilinear (with mipmaps for downscales), "high" bicubic.
- `globalCompositeOperation` "normal" is accepted as an alias of "source-over"; "plus-lighter"
  and "plus-darker" are rejected.
- `colorSpace: "display-p3"` and `desynchronized`/`willReadFrequently` are stored only;
  all pixels are sRGB.
- The save() stack stores at most 4096 states; deeper saves are counted and the matching
  restores are no-ops (the state is not restored for those levels).
- Paths keep at most 2^20 points; further segments are dropped. Dash patterns whose estimated
  dash count exceeds ~4M stroke solid.
- Interruption: `SetInterrupt(func() bool)` (webapi passes the window's host-interrupt poll)
  makes fill/stroke/clip/isPointInStroke, shadows, drawImage, filters (between primitives)
  and get/putImageData stop within milliseconds of Stop/time limit/close. Residual: one
  filter primitive (~0.2-0.5 s on a large layer) and linear passes over a 1M-point path
  (bounds, flattening setup; tens of ms) are not interruptible.
- Path operations are ignored while the CTM is non-invertible (Chromium behavior); fills of
  device-space paths with gradients/patterns under a singular CTM paint nothing.
- `drawFocusIfNeeded` takes the focus decision from the bindings and draws a fixed 2px ring.
- `scrollPathIntoView`, hit regions and `ImageBitmap` rendering contexts are not provided.
- Tainting is manual: the bindings call `Taint()` after drawing cross-origin images.

## Requests from css (color serialization)

- `css.Color` now keeps its color space (lab/oklch/color()/...). Chromium
  returns non-legacy colors from `fillStyle`/`strokeStyle`/`shadowColor`
  getters in their own space even when opaque (`lab(50 40 30)`), while the
  canvas getters print opaque colors as `#rrggbb`. Fix: in the getter's
  serializer, `if !c.IsLegacy() { return c.String() }` before the hex path.
