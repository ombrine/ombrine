# css: known gaps and cross-package notes

## Integration notes (for dom / layout / engine glue)

- `css.Element` implementations must be **comparable** (pointer types, or
  small structs wrapping a pointer such as `struct{ a *dom.ElementAdapter }`).
  Identity is used for `:scope`, `:has()`, the nth-index cache and the
  ancestor bloom filter. A typed-nil return from `Parent()` / sibling methods
  is tolerated (treated as nil).
- `ElementState.String()` returns the pseudo-class name ("hover",
  "checked", ...), so a wrapper can map states with
  `adapter.StateByName(s.String())`.
- Optional interfaces an Element may implement:
  - `DirElement{ Dir() string }`: answers `:dir()` (otherwise ancestors'
    `dir` attributes are consulted; `dir=auto` is skipped, so auto-direction
    detection needs `DirElement`).
  - `AttrNSElement{ AttrNS(ns, local string) (string, bool) }`: namespaced
    attribute selectors (`[xlink|href]`).
  - `HTMLElementInDocument{ IsHTML() bool }`: HTML element in an HTML
    document (case-insensitive type/attribute matching). Without it the
    HTML namespace decides. `dom.ElementAdapter` already has all three
    method shapes (Dir via glue if wanted).
- `Lang()` must return the inherited language (nearest `lang`/`xml:lang`,
  or the document's default), `""` if unknown.
- Quirks mode: call `Engine.SetQuirks(true)`; this enables case-insensitive
  class/ID matching and adds the quirks UA sheet (`QuirksUAStylesheet`).
  For `querySelector`, pass `&MatchContext{Scope: el, Quirks: q}` to
  `SelectorList.MatchesContext`.
- Compute top-down: `Engine.Compute(el, inline, parentStyle, PseudoNone)`;
  pseudo-elements use the element's own style as `parent`. The Engine is
  **not** safe for concurrent use (scratch buffers); use one per goroutine.
  `DefaultUAStylesheet()` is shared and must not be mutated.
- Inline declarations passed to `Compute` are compiled lazily and cached in
  the `Declaration` values (the slice elements are mutated). Prefer
  `DeclarationBlock.Declarations()`, which caches the compiled form.
- `@import`: the loader fetches `ImportRule.URL` (already resolved; see also
  `Stylesheet.Imports`), parses it with `ParseStylesheet`, stores it in
  `ImportRule.Sheet`, then calls `Engine.Invalidate()`. Media/supports/layer
  conditions of the import are applied by the Engine.
- After any CSSOM mutation of a sheet's rule list call `Engine.Invalidate()`
  (or `SetSheets` again). `ParseRule` parses text for `insertRule`.
- Container queries (container.go): the Engine evaluates `@container`
  rules (size features width/height/inline-size/block-size/aspect-ratio/
  orientation incl. ranges, `not/and/or`, names, nested rules, `style()`
  queries on custom properties) and cq units (cqw/cqh/cqi/cqb/cqmin/cqmax)
  through `Engine.Containers` (a `ContainerHost`: flat-tree parent, cached
  ancestor style, laid-out content-box size). `style.Resolver` implements
  it and installs itself; layout records container sizes after a pass with
  `Resolver.SetContainerSizes` and lays out again when a size changed and
  styles depended on container queries (`Engine.UsesContainerQueries`),
  at most 4 extra passes. Until a container is laid out, size queries are
  false and cq units use the viewport. The legacy `Engine.ContainerQuery`
  hook, when set, still overrides rule evaluation. Gaps: em/rem in query
  values use 16px (not the container's font); `style()` on standard
  properties is false (as Chromium); scroll-state() queries are false;
  ::slotted()/::part() rules inside @container query from the slot/host.
- Custom properties are a persistent `*CustomProps` (customprops.go): a
  child shares its parent's set and an element that changes variables
  gets a small overlay over a shared flat base (flattened when the overlay
  grows past a quarter of the base). `ComputedStyle.Custom` must never be
  mutated; use `Get`/`Range`/`Names`/`Map`.
- `@supports` / `CSS.supports()` report the properties in
  `unimplementedProps` (properties.go) as unsupported although they parse
  (anchor positioning, scroll-driven animations, scroll snap,
  scrollbar-gutter, initial-letter, field-sizing, backdrop-filter, zoom,
  shape-outside, -webkit-line-clamp, border-image, ...): pages then take
  their fallback path. Remove an entry when layout/paint implement it.
- Lengths: `ComputedStyle` keeps `Length{Value, Unit, Calc}`; after
  computation only px, %, calc(px + %) and keywords (auto, none, normal,
  min-content, max-content, fit-content[(arg)], stretch, content) remain.
  Layout resolves with `l.ResolvePx(percentBase)` or
  `l.Resolve(base, fontSize, rootFontSize, viewport)`.
- Border/outline/column-rule widths are float64 px, snapped per
  css-values-4 at DPR 1. Border widths are already zero when the style is
  none/hidden; outline-width and column-rule-width are NOT zeroed (Chromium
  reports e.g. `outline: rgb(0, 0, 0) none 3px`), so check the style before
  drawing or reserving space for them.

## Known gaps

- Colors: computed colors keep their color space like Chromium (lab(),
  lch(), oklab(), oklch(), color(), color-mix() results in the mixing
  space, relative colors; hsl()/hwb()/hex/named stay `rgb()`), carried in
  an unexported `Color` field next to the sRGB R,G,B,A (oracle cases
  `css/color-*`). Remaining gaps: gamut mapping to the sRGB channels used
  for painting is plain clipping (no CSS Color 4 OKLCh chroma reduction);
  oklab()/oklch() values converted from other spaces differ from
  Chromium's in the 5th-6th significant digit (its exact OKLab pipeline is
  not reproduced; lab()/color() conversions use Chromium's skcms D50
  matrices and match); a computed legacy color used as `currentcolor`
  inside color-mix() has lost its hsl()/hwb() hue (stored as RGBA bytes);
  transitions/animations (`InterpolateColor`) interpolate in sRGB and
  produce `rgb()` (Chromium interpolates non-legacy colors in oklab and
  serializes `oklab()`); the `highlight` system color is
  `rgba(0, 65, 198, 0.8)` in headless Chromium, ours `rgb(181, 213, 255)`.
- Colors (cross-package, canvas): `css.ParseColor` now preserves the
  color space, so canvas `fillStyle`/`strokeStyle` getters return
  `color(...)`/`lab(...)` for non-opaque modern colors like Chromium, but
  `canvas.SerializeColor` still returns `#rrggbb` for opaque ones; Chromium
  returns e.g. `lab(50 40 30)` and `color(srgb 0.5 0 0.5)`. Fix in canvas:
  `if !c.IsLegacy() { return c.String() }` first.
- `@property`: `inherits` and `initial-value` are honored. Single-type
  syntaxes (`<length>`, `<length-percentage>`, `<percentage>`, `<number>`,
  `<integer>`, `<angle>`, `<time>`, `<color>`) get typed computed values
  (`calc(1em + 1px)` → `11px`; mismatches are invalid at computed-value
  time). Other syntaxes (`*`, combinations, `+`/`#` lists) stay untyped;
  the syntax descriptor is not validated at parse time and custom
  properties are not animated.
- `@counter-style` rules are parsed but list markers only support the
  predefined counter styles (`symbols()` is approximated).
- `@starting-style` and `@page` rules are parsed/stored but not applied by
  `Compute` (`Engine.PageRules()` exposes @page).
- `@scope` supports `(root) to (limit)` and implicit scopes; scope
  proximity is not part of the cascade order.
- Logical properties/shorthands map to physical ones assuming
  `horizontal-tb` + `ltr` (no writing-mode-dependent mapping).
- Specified-value serialization (`DeclarationBlock`) re-serializes tokens
  with light normalization (math functions simplified, numbers canonical,
  `url("…")` quoted, comma spacing, unitless 0 → `0px` for lone lengths and
  in translate()/rotate()/skew(), box/text-shadow reordered); colors are not
  canonicalized and background-position keywords are normalized to
  percentages/calc. Custom property values keep their source whitespace and
  quote style (comments are dropped).
- Computed `transform` serializes as `matrix()` / `matrix3d()` (non-affine);
  lists with percentages keep their functions because the reference box is
  unknown to css: getComputedStyle should use
  `ComputedStyle.ResolvedTransform(w, h)` (see webapi/TODO.md).
- Font-relative units ex/ch/cap/ic/rex/rch use fixed ratios of the font
  size (no font metrics in css).
- `attr()` is only supported inside `content`.
- Shadow DOM: `:host`, `:host()`, `:host-context()`, `::slotted()`,
  `::part()` (+ exportparts) and `:state()` match through the
  `ShadowElement`/`CustomStateElement` interfaces and per-scope rule sets
  (`Engine.SetScopeSheets`). `@keyframes`, `@font-face`, `@property` and
  `@page` inside shadow trees are ignored (only document-level rules
  apply); `:host` inside `:is()`/`:not()` nested in complex selectors is
  matched only in the subject compound. Unknown vendor pseudo-elements
  parse but never match.
- Animations: `ApplyKeyframe` + interpolation helpers are provided; timeline
  management (play state, iteration, fill) is left to the engine. Additive
  composition, `animation-timeline`, scroll/view timelines are ignored.
  Transition of discretely-animatable properties flips at 50%.
- Media queries: `update`, `overflow-*`, `environment-blending`,
  `video-*` features use fixed screen values; `(grid)` is false.
- `@supports font-format(woff2)` is false (no brotli in the allowed deps);
  `font-tech()` is always false.
- The ancestor bloom filter is disabled in quirks mode. Only compounds
  reached through a descendant/child combinator are required ancestors
  (`A ~ B C` requires B, not A); pseudo-classes are never hashed.
- System colors use fixed Chrome-like light/dark palettes.
- **`::highlight(<custom-ident>)` (request from webapi).** css/selector.go
  parses `::highlight(...)` as `PseudoUnsupported`, so the rules never
  match. webapi implements `CSS.highlights` (webapi/highlight.go) and
  layout is asked to paint highlights (layout/TODO.md "::highlight()
  painting"). Needed: a `PseudoHighlight` pseudo-element that keeps the
  argument (e.g. `Selector.HighlightName string`), only a single
  `<custom-ident>` argument accepted, and a way for the style resolver to
  compute the ::highlight(name) style of an element per name (as
  ::selection does). Only color, background-color, text-decoration,
  text-shadow, -webkit-text-stroke-color, -webkit-text-fill-color,
  stroke-color/fill-color apply; the other properties are ignored.
  Inheritance follows the highlight inheritance model (from the parent's
  ::highlight(name), not from the originating element).

## Site-compat findings

Fixed: the `table[border]` rules were removed from css/ua.css. The
presentational hints in style/hints.go already add the outset table
border and the inset cell borders only when `border` parses to a value
above 0.


1. **`<table border="0">` gets borders.** `css/ua.css:196-200`
   (`table[border] { border-style: outset }` and
   `table[border] > ... > :is(td, th) { border-width: 1px; border-style: inset }`)
   apply for any `border` attribute. The HTML standard marks these rules
   "only if border is not equivalent to zero". Repro:
   `<table border="0"><tr><td>x</td></tr></table>` draws a 1px inset border
   around the cell. A fix is `table[border]:not([border="0"])` (or handling
   it in the presentational hints instead). Seen on Hacker News: every
   story cell is boxed.

## Performance hot spots (engine pipeline benchmark)

From `go test ./engine -run '^$' -bench 'Pipeline$/Style'` (5.6k elements
plus ::before/::after/::marker, cold cache, ~134 ms/op, 112 MB/op) with
`-cpuprofile`:

- `Engine.build` is 60% of style CPU (1.13 s of 1.89 s cum in the
  profile). Two parts dominate: the `for _, d := range propsByPriority()`
  loop over every property with `if !w.set` checks (280 ms flat on the
  `!w.set` line alone), and the fresh `&ComputedStyle{}` plus the
  `ResetStyle = initialStyle.ResetStyle` copy (~390 ms, and the GC cost of
  ~2 KB per style: `runtime.scanObject` is 24% of the profile). Iterating
  only the touched winners (already tracked in `e.touched`, sorted by
  priority), and sharing unchanged reset groups between styles, would
  cut most of it.
- `Compute` for `::before`/`::after` with no matching rule still runs the
  full build (43% of style time on the stress page). style.Resolver now
  offers `PseudoBox` (skips the build via `MatchedSelectors` when nothing
  matches), but an early exit in `Compute` (zero entries → inherit-only
  style, cached per parent style) would help every caller.
- `HasPseudoRules` does `ensureIndex` plus a map lookup on every call
  (~2% of Layout); a `[PseudoUnsupported+1]bool` array refreshed in
  `ensureIndex` would be enough.

## Oracle findings

Found by the differential harness against headless Chromium
(`go run ./cmd/oracle -filter <case>`, cases in `testdata/oracle/`, marked
`known_failure`; remove the marker when fixed — the run reports XPASS).

- **CSSOM inline colors lose precision** (no case marked; the
  `css/color-precision` case uses a stylesheet to avoid it): after
  `el.style.color = 'oklab(0.5 0.1234567 -0.0000123)'`, both
  `el.style.color` and the computed value are `oklab(0.5 0.123457
  -0.000012)` (Chromium: `-0.0000123`); `lab(0.0000001 0 0)` computes to
  `lab(0 0 0)` (Chromium `lab(1.00000e-7 0 0)`). The specified-value
  serializer (`serializeSpecified`, css/calc_specified.go) writes numbers
  with 6 decimals and the inline value is recomputed from that text.
  Inside color functions Chromium uses 6 significant digits
  (`formatColorNum` in css/color.go).

- **css/cs-*** (getComputedStyle serialization corpus): fixed in css —
  computed shorthands now list every component as Chromium does (`border`,
  `border-*`, `outline`, `list-style`, `flex-flow`, `background` with all
  layer components, `grid` as six `/`-separated longhands,
  `-webkit-text-stroke`), `text-decoration` omits initial/currentcolor
  parts, `transition`/`animation` omit initial components (animation name
  last, durations kept before a delay, lists repeat to the name/property
  count); `outline-width`/`column-rule-width` no longer zeroed by style
  none; `matrix3d()`; `rotate: x 90deg`; `letter-spacing: 0` → `normal`,
  `word-spacing: normal` → `0px`; `justify-items: legacy` → `normal`;
  `vertical-align` percentages kept; quoted font-family names; counter
  properties; `font-feature-settings` sorted with value 1 omitted;
  steps()/cubic-bezier() spelling kept; content strings merged and
  `attr()` resolved; 3-value `<position>` rejected for object-position /
  perspective-origin; `inset()` shapes minimized; `tab-size: calc()`;
  `rotate: 0 0 1 30deg` parse; specified-value calc simplification.
  Remaining: `text-emphasis`, `mask` and `offset` computed shorthands
  serialize as "" (Chromium: `none rgb(0, 0, 0)`, `none`,
  `none 0px auto 0deg`).


---
## Security review requests (2026-12-22, from SECURITY_STATUS.md top 10)
- [Top 9] DONE (2026-12-22). getComputedStyle on deep trees was O(depth^2): `ancestorFilter` walked up to 10000 ancestors per element and `TreeScope` walked to the root per element. Now: ancestor filters are cached per parent and built incrementally (`bloomCache`, two generations of 4096; `ResetAncestorCache` on every doc Version change, which also fixes a stale-filter bug under incremental invalidation), and style.Resolver answers tree-scope queries down a chain through `dom.Document.SetScopeHint`. 20k depth 12 s -> 0.3 s, 200k depth 2.6 s. Matching polls `MatchContext.Interrupt` / `Engine.Interrupt` every 4096 steps (pathological :has / nth-of on large trees now stop within ms of an interrupt). Left: a single `Compute` of an element with thousands of matching rules is not split further; @scope `to (...)` limits are still O(depth) per element (interruptible).
