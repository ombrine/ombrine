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
  hook, when set, still overrides rule evaluation. Relative lengths in
  query values resolve against the container's font. Gaps: `style()` on standard
  properties is false (as Chromium); scroll-state() queries are false;
  ::slotted()/::part() rules inside @container query from the slot/host.
- Custom properties are a persistent `*CustomProps` (customprops.go): a
  child shares its parent's set and an element that changes variables
  gets a small overlay over a shared flat base (flattened when the overlay
  grows past a quarter of the base). `ComputedStyle.Custom` must never be
  mutated; use `Get`/`Range`/`Names`/`Map`.
- `@supports` / `CSS.supports()` report the properties in
  `unimplementedProps` (properties.go) as unsupported although they parse
  (scroll-driven animations, scroll snap,
  scrollbar-gutter, initial-letter, field-sizing, backdrop-filter, zoom,
  shape-outside, -webkit-line-clamp, border-image, ...): pages then take
  their fallback path. Remove an entry when layout/paint implement it.
- Anchor positioning (anchor.go, anchor_props.go): anchor-name,
  anchor-scope, position-anchor, position-area, position-try-fallbacks /
  -order / position-try, position-visibility, `@position-try` and
  anchor() / anchor-size() (CalcAnchor / CalcAnchorSize leaves in insets,
  margins and sizes; resolved by layout through
  `ComputedStyle.ResolveAnchorFunctions`, invalid at computed-value time
  outside abspos boxes). Gaps: no `CSSPositionTryRule` CSSOM in webapi
  (rule type 23 exists, `cssRules` exposes it as a generic rule:
  at-position-try-cssom.html, 265 subtests); anchor names and
  `@position-try` names are not tree-scoped (layout prefers anchors of the
  same tree); position-area / anchor() do not animate (discrete); the
  `anchored()` container query (container-queries/at-container-anchored-*)
  is unparsed; `anchor-scope` matches names, not tree-scoped names.
- Property names and aliases match Chromium 156 (vendor_alias_test.go):
  no `-moz-`/`-o-`/`-ms-` aliases, no `-moz-`/`-o-` keyframes and no
  Safari-only properties (`-webkit-touch-callout`, `-webkit-hyphens`,
  `-webkit-backdrop-filter`, `-webkit-text-decoration*`, ...): Chromium
  drops those declarations, and pages sniff them (Leaflet's
  `'OTransition' in style`, `@supports (-webkit-touch-callout: none)` for
  iOS). `internalProps` (mask-position-x/y) parse internally but are not
  exposed. Values: `appearance` takes Chromium's keyword list only;
  `font: -apple-system-body` is invalid; the -moz-/-o-/-ms- value aliases
  of display, cursor, text-align, white-space, user-select,
  image-rendering, overflow and gradients are gone, as is
  `position: -webkit-sticky`. Remaining value-level gap: the
  `-moz-available`/`-moz-fit-content`/`-moz-min-content`/`-moz-max-content`
  sizing keywords are still accepted (Chromium rejects them; kept while the
  layout stretch work uses them, see layout's tests). To re-check against a new Chromium,
  compare `CSS.supports(name, 'initial')` over every name we know.
- `@supports at-rule(@name)` is true for the at-rules the parser
  implements (`supportedAtRules`); `@font-feature-values`,
  `@font-palette-values`, `@position-try`, `@view-transition`, `@function`
  and page-margin rules are false (Chromium says true: not implemented).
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
  transitions/animations interpolate legacy colors in premultiplied sRGB
  and others in Oklab (interp_values.go `interpColor`; `InterpolateColor`
  is the older sRGB helper); the `highlight` system color is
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
- Font-relative units ex/ch/cap/ic come from the primary font's metrics
  through `Engine.FontRatios` (fontunits.go; the engine installs
  layout.FontRatios and re-resolves styles when web fonts change, see
  `Engine.FontUnitsUsed`). Without the hook, and for the root-relative
  rex/rch/rcap/ric, they still use fixed ratios (0.5/0.5/0.7/1 em).
  Container query and animation length contexts use the fixed ratios.
- `attr()` (typed, css-values-5) and `if()` are arbitrary substitution
  functions (substfuncs.go); `ident()` is not implemented (Chromium 156
  does not ship it). Gaps:
  - `revert` / `revert-layer` produced by a substitution act as `unset`
    (a real revert needs the cascade's candidate list in `apply`).
  - `attr(prefix|name)` with an `@namespace` prefix never matches (the
    prefix map is not available at substitution time); `|name` works.
  - `::part()` rules read attributes of the part element, not the host
    (attr-pseudo-element-originating expects the host).
  - Quirks-mode unitless lengths in `supports()` (if-supports-quirks).
  - Registered-property tests depend on `CSS.registerProperty` (a stub in
    webapi): attr-cycle 32/33, attr-security `--registered-*`.
  - attr() taint is per token (`Token.Tainted`) and survives custom
    properties and registered typed values; interpolation / transitions /
    discrete animations do not carry it yet (attr-security-animation,
    attr-security-transition-2/-discrete): animation code must taint its
    output when an endpoint value is tainted (wpt-anim).
  - style/ restyles an element and its pseudo-elements on any attribute
    change when their styles applied attr() (`ComputedStyle.UsesAttr`).
    Left in attr-pseudo-elem-invalidation*: getComputedStyle(el,
    '::first-letter' / '::first-line') of an empty element returns ""
    (webapi), and ::details-content is not recomputed.
- Shadow DOM: `:host`, `:host()`, `:host-context()`, `::slotted()`,
  `::part()` (+ exportparts) and `:state()` match through the
  `ShadowElement`/`CustomStateElement` interfaces and per-scope rule sets
  (`Engine.SetScopeSheets`). `@keyframes`, `@font-face`, `@property` and
  `@page` inside shadow trees are ignored (only document-level rules
  apply); `:host` inside `:is()`/`:not()` nested in complex selectors is
  matched only in the subject compound. Unknown vendor pseudo-elements
  parse but never match.
- Animations: `ApplyKeyframe` + interpolation by computed-value type
  (interp*.go: `InterpolateProperty`, `Interpolable`, `CompositeProperty`
  add/accumulate, `AccumulateIteration`, stored-string properties such as
  the gap decoration lists in interp_stored.go); timeline management is in
  anim/. `animation-timeline`, scroll/view timelines are ignored.
  Discretely animated properties flip at 50%.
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
  Remaining: `mask` and `offset` computed shorthands serialize as ""
  (Chromium: `none`, `none 0px auto 0deg`). (`text-emphasis` done
  2026-12-24.)


---
## Security review requests (2026-12-22, from docs/security-status.md top 10)
- [Top 9] DONE (2026-12-22). getComputedStyle on deep trees was O(depth^2): `ancestorFilter` walked up to 10000 ancestors per element and `TreeScope` walked to the root per element. Now: ancestor filters are cached per parent and built incrementally (`bloomCache`, two generations of 4096; `ResetAncestorCache` on every doc Version change, which also fixes a stale-filter bug under incremental invalidation), and style.Resolver answers tree-scope queries down a chain through `dom.Document.SetScopeHint`. 20k depth 12 s -> 0.3 s, 200k depth 2.6 s. Matching polls `MatchContext.Interrupt` / `Engine.Interrupt` every 4096 steps (pathological :has / nth-of on large trees now stop within ms of an interrupt). Left: a single `Compute` of an element with thousands of matching rules is not split further; @scope `to (...)` limits are still O(depth) per element (interruptible).

---
## Independent review (Neon) findings (2026-12-23)
Review of css/, style/ and layout/container.go. Regression tests:
css/neon_review_test.go, css/neon_review_ext_test.go, css/neon_container_test.go,
style/neon_review_test.go, layout/neon_container_test.go, engine/neon_import_test.go.
- H1 fixed (`TestNeonH1VarRetention`): a custom property that is a single
  `var()` shares the referenced tokens; fresh substituted tokens beyond 64
  per element are charged to a per-Engine budget (`maxRetainedCustomTokens`
  = 2^20 tokens, ~110 MiB) released by `runtime.AddCleanup` when the tokens
  are collected; a value that does not fit is invalid at computed time.
  Per-element production budget lowered to 2^18 tokens.
- H2 fixed (`TestNeonH2NestingDAG`, `TestNeonH2InterruptAcrossRules`,
  `TestNeonH2HostInterrupt`): nesting-selector parent lists are memoized per
  match context (`matchNesting`), a nested rule whose expanded selector size
  exceeds 2^16 simple selectors is invalid (`maxSelectorCost`), the interrupt
  poll counts steps over the context's lifetime (`MatchContext.total`), an
  element's matching stops after 16M steps, and :host/::slotted/::part/
  @scope sub-contexts share the interrupt.
- H3 fixed (`TestNeonH3ImportDAG`, `TestNeonH3ScanImportDAG`,
  `TestNeonImportCycleNotRefetched`): `addRules`, `Stylesheet.FontFaces` and
  the style feature scan visit each imported sheet once; engine `loadImports`
  skips an @import whose URL (sans fragment) is on the importing chain, as
  Chromium does.
- H4 fixed (`TestNeonH4ScopeLinear`): `scopedMatch` tests a selector without
  :scope once, walks ancestors once (limits without :scope tested once per
  ancestor), and polls the interrupt.
- M1-M4 fixed (style/invalidate.go; `TestNeonM1..M4`, all compared against a
  fresh resolver): element-aware :last-child check, preceding same-type
  sibling dropped for any change, :empty flips drop following siblings
  (full flush with nth-of), `of` detected from the AST (`SelectorsUseNthOf`).
- M5 fixed (`TestNeonM5StyleMediaAttr`): `<style media>` is part of the
  sheet cache entry; a media change updates `sheet.Media` in place.
- M6 fixed (`TestNeonM6HasChainedNextSibling`): `:has(+ a + b)` tests the
  k-th next sibling; sibling-only relative selectors no longer search
  descendants.
- M7 fixed (`TestNeonScopeSemantics`): nested @scope requires the inner root
  in the outer scope and the subject not past an outer limit (checked
  against Chromium 156); the nth "of S" cache is keyed by scope root, :has()
  anchor and shadow host. Note: Chromium 156 shows the old (cache-collision)
  answer for `:scope.a .y:nth-child(1 of :scope > .x, .y)` with nested
  roots; we follow the spec there.
- M8 fixed (layout/container.go; `TestNeonVerticalDescendantContainerSize`):
  container sizes are recorded physically for boxes inside vertical roots.
- M9 fixed (`TestNeonContainerRelativeUnitsAndStyleImportant`): relative
  lengths in @container queries resolve against the container's font and
  the viewport at evaluation time; @media em = 16px and vw/vh = viewport
  (vw/vh were 0 before).
- L1 fixed (`TestNeonL1NBSPClass`): class/part/`~=` lists split on ASCII
  whitespace only (rule index, bloom filter, quirks, attribute match).
- L2 fixed (same test as M9): only `! important` is rejected in `style()`.
- L3 fixed (`TestNeonL3TopLevelGroupRuleList`): top-level @media/@supports/
  @layer/@container/@starting-style bodies are rule lists (Chromium 156:
  `garbage; b {}` drops b, `--x: 1 .a {}` drops only that rule); @scope
  bodies stay block contents. TestParserRecovery's expectation updated.
  Gap: declarations directly inside @scope are still dropped (Chromium
  applies them to :scope).
- L4 fixed (`TestNeonL4SupportsCustomProperty`): `CSS.supports("--x", v)`
  checks `<declaration-value>`; `""` is false as in Chromium.
- Suspected #5 fixed (`TestNeonHasSearchDeepTreeIterative`): `hasSearch` is
  iterative. #1-#4 (bounded relayout, linear group parsing, nesting depth
  caps, overlay accounting): confirmed bounded, no change.

## Style invalidation and cascade performance (dogfix-style, 2026-12-23)
- invalidation.go: `RuleFeatureSet` (invalidation sets per class, id,
  attribute name and element state; :has() argument features, anchors and
  the anchor invalidation set). Approximations, all conservative: features
  in non-subject compounds of :is()/:where()/:not()/:nth-child(of) and of
  nesting parents with combinators widen to whole subtrees (plus all
  following siblings when sibling combinators are involved); `@scope`
  roots/limits invalidate whole subtrees; ::slotted() compounds are a full
  invalidation; state sets are indexed by one feature of the compound
  (id, class, attribute, type) but class/id/attribute sets are not (".a.b
  .c": a change of class a on an element without b still walks its
  descendants). Sibling sets select any sibling in range, not only those
  matching the intermediate compounds (Blink keeps them).
- styldiff.go: `DiffStyles` classifies changes (paint / layout / inherited)
  over the ComputedStyle groups (restyled elements; layout's incremental
  carry for every rebuilt box). The field comparison is generated
  (styldiff_gen.go, ~30x faster than the reflection loops, which remain
  the reference and the fallback): after changing InheritedStyle,
  ResetStyle, RareResetStyle or the structs they hold (or
  paintOnly/childVisible), run
  `go test ./css -run TestStyleDiffGenerated -gen-styldiff`. A stale file
  is detected by its type-shape signature (DiffStyles then uses
  reflection, TestStyleDiffGenerated fails);
  TestStyleDiffGenMatchesReflect checks both agree on random field
  changes. `ComputedStyle.inheritsReset` marks styles that took a
  non-inherited property from the parent ('inherit').
  A stale file also switches style-group sharing off silently: the
  rare group dedupe (raresharing.go) and inherited group sharing
  (inhshare.go) compare with the generated functions only, so after a
  ComputedStyle field change without regenerating, every style owns
  its groups again (about +1.5 KB per style). TODO: fall back to a
  reflection comparison there instead of not sharing, or fail a
  cheap always-run test.
- invalidation.go: :has() pseudo-classes are also kept per argument
  (`HasRules`, up to 1024 groups per feature set, merged by argument
  text): style applies only the groups whose argument mentions a changed
  feature (or that any mutation can flip), instead of the union of every
  :has() of the sheets at every matching anchor (amazon search results:
  a class change under any anchor dropped whole result subtrees because
  some other :has() rule had a `*` descendant set).
- registered.go (not done, from the custom-property fork): a registered
  non-inheriting typed @property (`--x: 1em`, inherits: false) is
  recomputed per element in `computeRegisteredTyped`, which stops custom
  set sharing below that point; reuse the parent's slice when equal.
- Compute still walks the declarations of every matched rule with custom
  properties even when the computed-custom cache hits (~15% of the 180 x 5k
  benchmark).
- DONE (2026-12-23, dogfood2 apps): nested `@scope` is memoized too
  (scopememo.go keeps (root, parent-scope root) pairs per element). notion.so
  nests its theme scopes in `@scope(.nds)`; the walk in isScopeRoot was 63% of
  its main thread (event loop blocked up to 37 s on a lab host; after: p50 0.1 ms,
  p95 0.84 s; Pricing nav 4.7 s vs never). BenchmarkScopeNested 537 -> 51 ms.
  Context-free typed custom values (`--tw-x: 0` under `@property`) are
  memoized per Engine (registered.go typedCustom).
  Left on notion (a lab host profile, 67 s run): buildCustom 24% (registered
  defaults + typed values set per element and per ::before/::after by
  Tailwind's `*,:before,:after{--tw-*}`, each building a new custom set),
  layout's pseudoSig computing ::before/::after styles of every element
  (17%), GC 30%.
- supports.go: `at-rule(@scope)` answers false (Chromium true), so sites
  like notion apply their `@supports not at-rule(@scope)` fallback copy too.
- Structural pseudo-classes: `RuleFeatureSet.ForPosition` (forward:
  :first-child, :nth-child, :*-of-type, :only-*; backward: :last-child,
  :nth-last-*, :*-of-type, :only-*) indexed like the state sets; style
  restyles only matching siblings after an insertion or removal. Sibling
  combinators (+, ~) still drop the following siblings' subtrees on a
  child-list change (a per-inserted-element sibling set would scope it).
- Rule-level invalidation (DONE, perf-incremental-2, style/rulechange.go,
  css/rulesubjects.go): CSSOM insertRule/deleteRule/addRule/removeRule,
  selectorText and rule.style edits, replaceSync, sheet.disabled/media,
  @media media and @keyframes edits go through
  `Resolver.NoteRulesChanged(sheet, rules)`; `<style>` insertion/removal/
  text and media changes, `<link>` sheets (SetLinkedSheet) and
  adoptedStyleSheets re-collect the sheets and diff the old and new sheet
  lists (`collectIncremental`). Either way only the cached elements that
  are subjects of the changed rules (`css.RuleSubjectsOf`: features of
  the subject compound; for ".a *"/".a > *" descendants/children of
  elements with the features of the compound left of it; for @keyframes
  the elements animated with them) are restyled at the next sync,
  through flushRestyle (Settle/PaintChanges stay exact); the rules'
  features are added to the sheet's invalidation sets. The rule index is
  still rebuilt whole (lazily, once per sync) after an edit.
  BenchmarkInsertRule (5k elements, 500 rules, insert + style pass):
  130 ms -> 3.7 ms. Left: @import, named @layer blocks and @layer
  statements, @property, @counter-style, @namespace, @scope,
  ::slotted()/::part() rules, rules inserted into nested style rules,
  edits of imported sheets and forced dark mode take the full path; a
  featureless subject not narrowed by its left compound (":root",
  ":is(...)", "&", "+ *") restyles every element (pointer stable, but a
  full recompute); an incremental append to the rule index (no rebuild)
  would make back-to-back insertRule + getComputedStyle pairs O(1) in the
  rules.
- nytimes load (perf-incremental-2 measurement): after rule-level
  invalidation, CSSOM edits no longer drop styles (1055 -> ~50
  `Invalidate` calls per load), but the number of style computations is
  unchanged (~150k per load): ~650k `markRestyle` calls come from the
  :has() anchor path (`childListChanged -> hasAnchors -> applySet ->
  applyDesc`), recomputing ~60-80k styles in flushRestyle, and
  `css.DiffStyles` (reflection) is ~30% of flushRestyle. Narrowing the
  :has() descendant sets (Blink's per-argument invalidation) and a
  hand-written DiffStyles are the next style wins there.
  Both done since (per-argument :has() groups, generated DiffStyles).

## wpt-math -> wpt-color-values

- Done: `simplifiedMathWithKeywords(fn *ComponentValue, keywords []string)
  (string, bool)` in calc_specified.go: idents in `keywords` (pass them
  lowercase; matching is ASCII case-insensitive) are symbolic <number>
  leaves; serialized as the lowercase ident. `calc(g * 2)` -> `calc(2 * g)`,
  `calc(r / 2)` -> `calc(0.5 * r)` (as Chromium), `calc(alpha + 0.1)` ->
  `calc(0.1 + alpha)`. `simplifiedMath(cv)` is the keyword-less form.
- sibling-index()/sibling-count() in color channels (tree-counting
  tests: `color(srgb calc(0.1 * sibling-index()) 0.5 0.5)`, gradient stops)
  fail because color.go folds math with `n.simplify(&lengthCtx{})`, which
  leaves tree-counting functions unresolved. Use `provisionalFold(n)`
  (values.go) there instead: it counts them as 1 at parse time, and the
  declaration is re-parsed at computed-value time with the element
  (`needsComputeMath` / `resolveComputeMath`, calc.go), so the real index
  ends up in the computed color.

## Math functions: open items (wpt-math)

- Tree-counting invalidation (perf-incremental-2): styles using
  sibling-index()/sibling-count() (directly, through var(), or in
  ::before/::after/::first-letter/::first-line) must be recomputed when an
  earlier sibling is removed/inserted (sibling-index) or any sibling is
  (sibling-count); today only selector-driven sibling invalidation exists
  (tree-counting/sibling-function-invalidation.html: "after removal"
  subtests). A per-style flag "uses tree counting" set from
  `CalcNode.hasTreeCounting` in the cascade would let style restyle all
  following siblings of the changed position.
- Keyframes (wpt-anim): keyframe values are compiled once
  (animation.go uses `propDecl.value`); declarations with
  `propDecl.mathToks != nil` must be re-parsed per element with
  `resolveComputeMath(decl.mathToks, &cx.lc)` like cascade.go `apply` does
  (tree-counting/sibling-index-keyframe-*-dynamic.html).
- Registered custom properties (`@property` typed <length>/<number>/...)
  do not resolve sibling-index() (registered.go computeRegisteredTyped).
- Math in @container size/style queries, @media and descriptors
  (@font-face, @page) does not reject / resolve tree-counting functions.
- `line-height: calc(10% / 1px)` (typed arithmetic with percentages
  resolved against font-size) is not parsed: lineHeightP would need
  `parseCalcFuncPct(c, catLength)` and accept catNumberPct as a number.
- Negative calc() times (`animation-duration: calc(1s * -infinity)`) are
  rejected at parse time by timeItem; calc() results should be accepted
  and clamped at computed-value time.
- calc() with fr / resolution in grid-template-* / image-resolution.

## wpt-color-values -> wpt-anim

- dynamic-range-limit (css/dynamic_range.go, `DynamicRangeLimit` field,
  CSS Color HDR §3) is "animation type: by dynamic-range-limit-mix()":
  interpolate the two computed shares linearly, `Standard` and
  `Constrained` (percent; no-limit is the rest), i.e.
  `DynamicRangeLimit{Standard: lerp(a.Standard, b.Standard, t), Constrained:
  lerp(a.Constrained, b.Constrained, t)}`; the String() method gives the
  expected serialization (css/css-color-hdr/interpolation.html, 34
  subtests). Done (wpt-anim): interpAny `DynamicRangeLimit` case.
- currentcolor-dependent colors (wpt-color-values): a computed Color whose
  `ext.dep` is non-zero (color-mix()/relative color/light-dark()/
  contrast-color() containing currentcolor) is re-resolved per element by
  `finalizeColors` (`resolveColorDep(x, cs.Color)`). interp.go
  `resolveCurrent` only handles the bare currentcolor keyword; transitions
  between such colors should resolve both endpoints with
  `resolveColorDep(x, endpointStyle.Color)`.

## wpt-calcsize -> wpt-anim

calc-size() and interpolate-size parse and compute (calc_size.go); their
interpolation is not implemented (css/css-values/calc-size/animation/*,
~3000 subtests; about 110 of them passed only by accident before calc-size()
parsed, because the invalid expected value fell back to the same underlying
value). Contract:
- A computed calc-size() value is a `Length` with `IsCalcSize()`; `Calc` is
  a `CalcSize` node, `Args[0]` the basis (a `CalcKeyword` leaf named as the
  keyword, `Name == "any"` for any, a <length-percentage> tree, or a nested
  `CalcSize`), `Args[1]` the calculation (a <length-percentage> tree whose
  `size` keyword is a `CalcKeyword` leaf named "size"). `Length.Unit` is
  the basis keyword unit, or `UnitCalc` for <length-percentage>/any bases.
  Today `interpLength` treats keyword-unit calc-size values as discrete
  (fine) but would mix `UnitCalc` ones into a calc() sum (wrong: guard with
  `IsCalcSize()` first).
- Before interpolating, `prepareCalcSize(n)` (calc_size.go) does "prepare
  for interpolation": nested bases are substituted, a <length> basis
  becomes `any`, a basis with % becomes `100%` (percentages
  de-percentified to `size * N`), the calculation is simplified; ok=false
  (substitution over 4096 nodes) means "cannot interpolate".
- Two prepared values interpolate iff their bases are identical (same
  keyword Name or both 100%) or one is `any` (the result takes the other
  basis); the result's calculation is the interpolation of the two
  calculations (`wa*A + wb*B`, e.g. via scaledCalcTerms; keep `size`
  terms symbolic). Serialization matches the tests, e.g.
  `calc-size(auto, 50px + (0.5 * size))`.
- A plain value against a calc-size(): treat a <length-percentage> as
  `calc-size(any, value)` and a sizing keyword as `calc-size(keyword, size)`.
  calc-size(any, ...) always interpolates with a keyword; a bare keyword
  and a bare <length-percentage> interpolate only when the element's
  computed `ComputedStyle.InterpolateSize == InterpolateSizeAllowKeywords`
  (inherited; for transitions, the after-change style), and never two
  different keywords. `none` (max-*) never interpolates this way.
- Clamping: calc-size() results are clamped at used-value time
  (`evalCalcSize`), so interpolated negative calculations are fine.
- interpolate-size itself is not animatable (discrete). It is still listed
  in `unimplementedProps` (properties.go), so CSS.supports() answers false
  (interpolate-size-computed.html, 2 subtests); remove it from that list
  when keyword interpolation lands.

## wpt-anim -> css / style / webapi

- `@starting-style` (css-transitions starting-style-*.html, ~20 subtests
  and reftests): the cascade needs a mode that also applies the rules
  inside `@starting-style` (addRules skips them; index them with a flag
  that normal matching ignores), and style.Resolver an entry point
  computing that starting style for an element that has no before-change
  style; anim.Timeline.Apply would then use it as `prev` when `prev` is
  nil and the element has transitions.
- Keyframe values are computed (clamped) before they composite: an
  opacity keyframe `2` (replace) under `-2` (add) gives 1 instead of 0
  (web-animations clamping-001.tentative.html: the clamp should apply to
  the composited result). Needs unclamped computed values for keyframe styles
  (ApplyKeyframe), e.g. a flag on computeCtx.
- webapi CSSOM: setting `el.style.x` writes the serialization (6
  decimals) to the style attribute and the cascade re-parses that text, so
  `cubic-bezier(0, 1.8333333333333333, ...)` becomes `1.833333`: eased
  progress then carries 2.5e-7 errors (interpolation tests round them
  away: roundInt, roundTiny). Keeping the CSSOM block's parsed values
  would avoid it.
- webapi commitStyles writes resolved computed values (`matrix(...)` for
  transforms); browsers write the animated value as specified
  (`translateX(25px)`) (transform-interpolation-inline-value.html, 35).
- About 8,900 interpolation subtests in the wpt-anim suites fail only
  because `CSS.supports` rejects the property (unimplementedProps in
  properties.go: offset-*, shape-outside, backdrop-filter, scrollbar-color,
  anchor positioning, ...; text-emphasis-* implemented 2026-12-24). Interpolation needs no
  change for most once they parse and compute (stored-string properties
  animate discretely; add a case in interp_stored.go for interpolable
  ones).

## Perf notes from dom-bindings (2026-12-23)

- dom-bindings added css/selector_query.go (`Selector.SubjectFilter`, the
  subject compound's type/ID/classes for querySelector prefilters; see
  style/query.go) and small matcher tweaks in match.go (`nextCandidate`
  replaces a per-call closure; type selectors compare the local name before
  the namespace/HTML checks). declblock.go: `shorthandsFor` uses a map built
  once (was a scan of every shorthand per longhand per CssText), and
  `Declarations()` reuses each entry's compiled Declaration
  (`compiledEntry`) instead of recompiling every entry after any change.
- For the tokenizer owner: `Tokenizer.intern` pre-sizes its table to 256
  entries (`make(map[string]string, 256)`) on the first name of every
  Tokenize call. Short inputs pay for it on each call: setting
  `el.style.width = '10px'` allocates ~40 KB (webapi
  BenchmarkDOM/styleSetGet: 40 KB/op, Tokenize+intern 15% of CPU). Sizing
  the hint from the input length (or no hint below a few hundred bytes)
  would avoid it.

## Memory: ComputedStyle size (memory-gc, Dec 2026; for cold-render)

- Was: unsafe.Sizeof(ComputedStyle) = 5904 B (InheritedStyle 1160 B and
  ResetStyle 4728 B embedded by value), 45% of the amazon.fr product
  page's heap. Done since (discordcss, 2026-12-24), all copy on write:
  - RareResetStyle (~80 rare reset properties, 3.2 KB) shared with the
    initial style, and between styles of the same matched entries
    (raresharing.go);
  - step 1: InheritedStyle by pointer, shared with the parent's group when
    equal (inhshare.go);
  - step 2: ResetStyle split into six sub-groups by pointer (computed.go:
    BoxResetStyle, SpacingResetStyle, BorderResetStyle,
    BackgroundResetStyle, FlexResetStyle, MiscResetStyle; resetshare.go).
    The cascade writes into a pooled scratch block (beginReset); endReset
    points each group equal to the initial one at the initial style's,
    else at a copy. The inline fields left are the ones almost every
    style sets (display, position, float, box-sizing, the
    currentcolor-derived colors, overflow, opacity, zoom, Extra).
    ComputedStyle is now 392 B (ResetStyle 320 B).
  - bounded dedupe: children of one parent group that differ from it the
    same way share one inherited group (Engine.inhShare, 4 per parent,
    512 parents); non-initial reset sub-groups are shared between styles
    with the same cascade inputs (shareGroups/shareReset, keyed like
    shareRare). The tables are dropped on an index rebuild.
  - guards: every holder of a group another style may hold is marked
    (inhShared, rareShared, resShared bits: the parent a child shares
    with, the original of a CloneSharedRare copy, a style whose group
    went into a table); ownInherited/ownRare/ownReset copy before a write,
    and also whenever the group is the initial style's. Clone copies all
    six sub-groups in one allocation (code outside css writes fields of
    clones directly). CheckInitialStyle (run by css TestMain and a style
    test) fails when the shared initial groups were written.
  - Live heap after GC (lab, 1440x900, 3 runs, before -> after step 2
    with the dedupe): en.wikipedia France 213 -> 186 MB, fr.wikipedia
    Paris 357 -> 301 MB, amazon.fr search 510 -> 484 MB, a Discord-like
    app mirror 91 -> 90 MB.
- Left (reset groups):
  - a content-hash dedupe of the rare and reset groups (independent of
    matched entries: shareRare misses groups whose entries have no key or
    differ; 17.5k non-initial rare groups, 53 MB, in a 10-tab mix);
  - d.set could skip ownRare/ownReset and the write when the new value
    equals the current one (shorthands resetting rare longhands copy the
    3 KB rare group in the cascade, shareRare drops it afterwards);
  - the sharing tables are cleared on index rebuilds only, not on a
    document-level restyle (needs a hook from style);
  - Clone always copies the six sub-groups (~1.4 KB): forced dark and
    forced colors clone every style; a clone API that shares groups
    until a field is written (setters only) would avoid it;
  - an optional debug "frozen group" check in the setters (test-only
    variable) was not done;
  - layout's style hash walks the sub-groups field by field
    (stylePlan: group, sub-group, field); a per-group hash memo keyed by
    group pointer would skip the initial groups.
- DiffStyles (styldiff.go) compares fields through reflection
  (reflect.Value.Field/Equal, and reflect.DeepEqual on boxed copies for
  non-comparable fields): 41 s of CPU (12% of all samples) in the
  perf-harness amazon-search baseline (a lab host), plus boxing allocations
  (reflect.packEface 1.9 s). A generated comparator (go generate from the
  same field tables) or a pointer-equality fast path on shared sub-structs
  would remove it.
- Allocation: collect() now reuses a scratch result buffer, collectSet's
  candidate buffer is kept up to 64k entries, and sortEntries uses
  slices.SortStableFunc (sort.SliceStable allocated a reflect swapper per
  element): style benchmarks -26..-30% allocs/op, -6..-9% time
  (ClassToggleBody/untracked, HoverToggle/untracked, AppendRestyle/full;
  memory-gc, Dec 2026). Bytes/op are dominated by ComputedStyle (above).

## cold-render (2026-12-23): first style resolution

Done (css/style): attribute-keyed rule buckets (ruleSet.byAttr; elements
that implement AttrNamesElement get only the rules for attributes they
carry), touched-only cascade application in priority order (buildCustom
walked all ~400 properties per element), lazy declaration compilation of
author style rules (stylesheet.go lazyDecls: compiled on first match),
tokenizer name interning and fewer token copies in the parser,
PseudoBox/PseudoStyle negative caches gated by Engine.HasMatchingRules,
the RareResetStyle group (computed.go: ~80 rarely set reset properties
behind a copy-on-write pointer shared with the initial style; cs.ownRare()
before writing one), and a negative :has() memo (hasmemo.go, kept in the
ancestor-filter cache). amazon.fr search page: style 456 -> ~245 ms (a lab host).

Open, in order of size on the amazon pages:
- Matched-properties cache / style sharing between siblings with the same
  matched rules and parent style: not done because layout's carrier
  (incremental.go `swap`, keyed by *ComputedStyle) patches fragments by
  style pointer; two boxes sharing a style would be patched together. Needs
  the swap keyed by box first (perf-incremental-2's area).
- Parsing is ~25% of the remaining style time (2.4 MB of CSS on the results
  page): selector parsing and SelectorText serialization in makeStyleRule
  could also be made lazy (only needed for CSSOM and the rule feature set).
- style.addSheetFeatures (RuleFeatureSet.AddSheet, invalidation features)
  is ~20% of collectSheets on a cold load; it could be built lazily on the
  first mutation after the load.
- Done (discordcss 2026-12-24): InheritedStyle and most of ResetStyle
  are shared copy on write (see "Memory: ComputedStyle size").

amazon-settle (2026-12-23): restyle storms on the amazon.fr search workflow
- Fixed (invalidation.go): a :has() in an :is()/:where()/:not() argument
  compound without features of its own took "every element" as anchors
  and the widened set (every descendant) as invalidation:
  `:is(.a-container:not(:has(... > .celwidget)) .ape-wrapper[data-slot-name=x])`
  made every inserted div drop the whole document's styles (each ancestor
  dropped its subtree). Now anchors come from the enclosing compound
  (`anchorCtx`) and non-subject compounds of :is()/:where()/:not()
  arguments get descendant sets with the argument's subject features
  (`argSet`) instead of `widen` when the outer set has no sibling part.
- Fixed: HasRules groups are keyed by argument and anchor filter: merging
  `.card:has(.x) :has(.x)` (anchors: all elements, Self) with its .card
  compound (Desc all) gave "all anchors, drop every descendant".
- Left: `:nth-child(An+B of S)` and `:host-context()` still use the
  widened sets.
- Fixed (perf-frames, style/invalidate.go insertMovesForms): inserting or
  removing a form control flushed every style when any sheet used a form
  pseudo-class (amazon: `option:checked`, `:checked + .a-icon-radio`).
  Now only the cross-element ones (`:valid`/`:invalid` of forms and
  fieldsets, `:default`, `:indeterminate` of radio groups:
  `selFeatures.formsCross`) flush on any control; with `:checked` alone
  only options/optgroups/selects/datalists and radios flush (a select's
  selected option, radio groups); other controls take the targeted path
  (their own pseudo-classes are matched when they are styled).
  TestFormInsertRandom compares both sheet kinds against a fresh resolver.
  Left: attribute changes behind form states still flush (stateAttr).
- DiffStyles: the generated comparison (styldiff_gen.go) is what the
  amazon profiles of HEAD 166f588 lacked (reflect.Value.Equal 12% of CPU);
  with the fixes above most diffs also short-circuit on pointer-equal
  styles. layout/restyle.go transformChanged still uses reflect.DeepEqual
  (animated transforms only; small).

## Process-wide state (cross-document review)

- Fixed: the cssText -> declarations memo behind lossless reparsing of
  element.style (declblock.go DeclMemo) was process-wide and carried the
  writer's base URL: identical style text in another document (another
  origin) resolved url() against the writer's base and read its values.
  It is now one memo per document (style.Resolver.InlineMemo, set on
  element.style blocks by webapi) holding base-free declarations.
- Left: colorDeps (color_parse.go) interns currentcolor-dependent colors
  process-wide and never evicts; entries are a pure function of their key
  (no cross-document data), but once 65535 distinct ones exist, later
  documents resolve such colors eagerly (against black). Needs a
  per-engine table or eviction.
- Checked, per document or keyed by owner: customcache (per Engine),
  scopememo / hasmemo (per Engine bloom cache), fontQueryEngine (no
  document data), gfx/text shape cache (keyed by font DB, generation and
  face IDs; shared timing only).

## Custom-property rebase (dogfix-dev, 2026-12-23)

customdep.go: every ComputedStyle records a bloom of the custom
properties its matched declarations reference (`varRefs`, from
var() in values and pending-substitution shorthands); style/reinherit.go
uses CustomOnlyChange/ReadsCustom/RebaseCustom to give descendants a
changed inherited custom set in place. Disabled (full restyle as before)
when a container style() query was ever evaluated by the engine, when a
changed name is @property-registered, and for animating/transitioning
styles. Left: env()/attr() references are covered by attrDep/the diff
only; a per-container style() dependency would let style queries keep
the fast path.

## Security review fixes (secfix-css, 2026-12-23)

- Fixed: `sibling-index()`/`sibling-count()` walked the sibling list per
  occurrence (O(K x N^2), uninterruptible). sibindex.go memoizes them per
  element in the Engine's bloomCache (dropped by ResetAncestorCache):
  O(N) walks per sibling list per tree state, in any styling order.
- Fixed: `simplifySum` merged each value by scanning every term
  (quadratic in sums of unresolved terms); it now keeps one position per
  unit.
- Fixed: registered custom properties cost O(#@property) per element:
  computeRegisteredTyped visits only the own layers of the custom sets
  when they tell which names changed, and applyRegisteredDefaults skips
  sets known to hold the defaults (regDefaultsMemo).
- Fixed (selector matching): `:nth-child()` / `:nth-last-child()` /
  `:nth-of-type()` / `:nth-last-of-type()` with N siblings were quadratic
  (40000 `<p>` with `p:nth-child(2n+1)`: ~20 s). Plain indexes (no
  "of S") are now cached per element like Blink's NthIndexCache
  (`nthMemo` in match.go): per tree state in the engine's bloomCache
  during style passes (dropped by ResetAncestorCache), per MatchContext
  otherwise; a walk stops at the nearest cached sibling and records every
  sibling it passed, and an of-type walk passing 64 other-type siblings
  indexes the whole list at once (distinct tag names). Tests:
  TestNthIndexLinear, TestNthIndexContextLinear (hop bounds). Left:
  `:nth-child(An+B of S)` keeps its per-context cache (selector side
  effects); a single querySelectorAll over a huge list is linear only
  within one MatchContext.

## Matching / allocation pass (2026-12-23)

- Done: rule index buckets for :root, rare and common element states,
  :any-link and :is()/:where() whose arguments all have a key (an entry
  may sit in several buckets, deduped by epoch); ruleRef carries the
  rightmost compound's bloom hashes inline; attribute buckets are scanned
  through an engine-owned callback so MatchContext stays on the stack;
  plain nth indexes shared across a style pass; PseudoContentRules lets
  style skip computing ::before/::after styles whose matched rules set no
  `content`; HasPseudoRules memoized per rules generation. dom keeps
  position hints for the id/class attributes.
- Left: ComputedStyle is 3208 bytes, 8 over the 3200 size class (every
  style costs 3456). Shrinking varRefs (NameBloom [4]uint64) or putting
  it behind a pointer (customdep.go) gets it back; moving BorderImage*
  (288 bytes) to the rare struct reaches 3072 but changes the field
  layout that layout's generated style hash (layout/stylehash_gen.go)
  depends on: coordinate with layout.
- Done: style keeps the old ComputedStyle pointer of elements whose
  cached style was dropped (descendants of a restyled element, container
  query drops, full flushes) when the recomputed style is equal
  (style.Resolver.reuse, KeepDeps merged). For that, computed calc()
  lengths reuse the node computed last time from the same specified node
  (Engine.calc, values.go absolutize): DiffStyles compares Length.Calc by
  pointer, so every recompute of a style with a calc() length used to
  differ (75 of 11k amazon result elements after a plain full flush).
  Other pointer-compared computed values (images, grid templates, ...)
  may still differ on recompute; a full flush of the amazon page now
  keeps all 11k pointers.
- Left: a matched-properties cache (skip the computation itself). In the tracked
  amazon benchmarks 99.9% (hover) and 95% (html class toggle) of
  flushRestyle recomputations produce a style equal to the old one.
  Storing an exact key of the matched inputs (matched declaration blocks,
  parent style, engine generation) in ComputedStyle would let
  flushRestyle keep the old pointer, but element-dependent inputs must
  be excluded first (attr(), sibling-index()/count(), cq units, font
  units, presentational hints, element-type adjustments in compute).
  Layout assumes style pointers are unique per box (carrier swap/patch),
  so the cache must not share one pointer between elements.
- For style (invalidation owner): FeatureFilter.HasClass/HasAttr map
  lookups in matchesFilter are ~25% of the hover benchmark; a bloom
  fast-reject in front of the maps would cut most of it.

## Matched-properties cache, ComputedStyle size, filter fast reject (style2, 2026-12-23)

- DONE: per-element matched-properties cache (matchcache.go,
  `Engine.ComputeReusing`). A computed style records its cascade inputs
  (`matchKey`): the sorted matched entries as identities (`entID`: the
  compiled declaration block by identity, specificity, origin, layer
  rank, order; stable across rule index rebuilds) with their tree
  contexts, the inline and hint declaration blocks (identity), the
  parent style (pointer) and its custom set, the environment (`envGen`:
  media, quirks, @property registrations) and BaseURL. style passes the
  element's old style (flushRestyle, the kept styles of dropped elements,
  reinherit); when the key matches, matching still runs but the old
  style comes back without building a new one. Styles that read the
  element beyond the matched rules get no key: attr()/if() (attrDep, now
  also set by `content: attr()`), sibling-index()/sibling-count()
  (siblingCache.used), cq units (cqCtx.physical), font-metric units
  (fontUnits.ratios), animation-name (anim.Timeline.Apply resolves
  @keyframes only for a new base style pointer; @keyframes edits change
  no matched entry). Pseudo-element and @position-try styles are never
  keyed; a Clone (animated values, forced dark, fullscreen) never reuses
  the original's key (matchKey.self); style skips the cache under forced
  dark/colors. KeepDeps hands the fresh key to the old style it keeps.
  `css.SameStyle` compares whole styles without the bookkeeping (tests;
  layout's styleSame uses it). `Engine.NoMatchCache` turns it off;
  `MatchCacheStats` counts hits/misses.
- DONE: ComputedStyle 3208 -> 2896 bytes (3456 -> 3072 B size class):
  border-image-* moved to RareResetStyle (stored, not rendered; writers
  call ownRare). TestComputedStyleSize guards <= 3072. styldiff_gen.go and
  layout/stylehash_gen.go regenerated.
- DONE: FeatureFilter keeps a 256-bit one-hash bloom of its names
  (`MayHave`, case-insensitive cheap hash of length + 3 bytes);
  style.matchesFilter and featureBag.selectedBy test it before the map
  lookups.
- DONE: declRefs: a declaration using if() reads every custom property
  (ReadsCustom yes): `if(style(--v: 3px): ...)` under an element whose
  --v changed in place (reinherit) kept its old value.
- Left (style, pre-existing): incremental invalidation does not track
  sibling-index()/sibling-count(): inserting/removing/moving a sibling
  leaves the other siblings' values stale until a full flush (also via
  var(): `.v { --w: calc(sibling-index() * 1px) } .v > * { margin-left:
  var(--w) }`). A scan of the sheets' declaration text for those
  functions could turn on the first/last sibling restyles.
- Left: a cross-element (sibling) cache for first computations would
  need copies (style pointers are unique per element); on the amazon
  results page only ~11% of elements match like their previous sibling.
- Left: pseudo-element styles are never reused (the resolver drops an
  element's pseudo set on restyle and PseudoStyle/PseudoBox compute
  fresh). On ikea ~750 unkeyed computes/s (pseudo-element or
  @position-try styles; the counter did not tell them apart) continue
  while the page is otherwise idle: worth finding what recomputes them
  every frame; keying pseudo styles (old pseudo set kept like prev)
  would make them cheap.
- Left: on a hit matching still runs (collect + sort): with most
  restyles now hits, matching is the bulk of the style phase.

## Allocation (gcgap, 2026-12-23)

- Done: `ComputedStyle.CloneSharedRare` (rareShared flag, ownRare copies
  a shared group before a setter writes a rare property): anim composes a
  clone of the base style per animated element and frame and almost never
  writes a rare property, but Clone copied the 3184-byte RareResetStyle
  every time (ikea: 2.2 -> 1.0 GB per run). SameStyle ignores the flag.
  TestCloneSharedRare. Only for copies written through the property
  setters; plain Clone still deep-copies (layout/style/engine clones
  assign fields directly).
- Left: `ownRare` in the cascade copies the whole 3184-byte rare group
  when an element sets any rare property (0.8 GB over the 9 heavy
  perfbench scenarios; transform, box-shadow, filter, animation-*,
  grid-* are in it). Splitting it into a few groups by usage (grid,
  animation, mask, svg, scroll, transform/effects) would cut most of it;
  it changes the field paths that layout/stylehash_gen.go hashes, so
  coordinate with layout. buildCustom's own ComputedStyle allocation is
  the largest css site (1.7 GB); addStyleSrc ruleEntry (0.7 GB),
  Tokenize (0.7 GB), addToRuleSet (0.4 GB) follow.
- Left (gcgap round 2, Fable's item 5, not started: cascade.go and
  ruleincr.go were being edited by another agent): rule index rebuilds
  (ensureIndex) allocate 1.1 GB over the 9 heavy perfbench scenarios
  (addStyleSrc ruleEntry 0.7 GB, addToRuleSet 0.4 GB); 80% of them run
  from compute after SetSheets/Invalidate marked the index dirty, 17%
  from FontFaces. Two steps: (1) appending a sheet at the end of the
  author sheets (the common case while a page loads) could add its
  entries like UpdateRules does for inserted rules instead of rebuilding;
  (2) per-sheet immutable rule sets keyed by sheet content, base URL and
  origin, shared across the documents of a session (iframes, the next
  page of the same site), copy-on-write on CSSOM mutation; layer ranks
  and cascade order would then be assigned per document over the list of
  sets.
- Numbers (busy lab host, interleaved). Amazon microbenchmarks, ms/op
  and MB/op, start of this pass -> now (now with NoMatchCache):
  full style 255/61.0 -> 146/14.3 (255/59.6); subtree restyle
  287/68.4 -> 187/21.6 (316/70.4); tracked hover 156/18.3 -> 113/3.7
  (148/17.7); JS class toggle 186/24.8 -> 127/5.3 (178/24.9); a
  <style> added then hover 180/23.8 -> 142/10.5 (169/23.6).
  perfbench, same tree with the cache off -> on, 3 runs each (style
  phase of the profiled run; main CPU median): ikea total style 28.6 ->
  17.5 s, scroll main 8.3 -> 2.9 s, hover 2.1 -> 1.4 s, click 3.0 -> 1.5 s,
  load 24.1 -> 21.8 s. amazon-search total style 26.7 -> 23.5 s;
  scroll results during load style 3.8 -> 2.9 s, main 14.6 -> 13.3 s,
  alloc 3.4 -> 3.0 GB; results FCP + 1 s about unchanged (1.7 s main,
  mostly first computations); type query style 2.1 -> 1.6 s; hover
  results style 0.69 -> 0.51 s, main 1.41 -> 1.33 s.

## Request from contentblock (2026-12-23)
- The rule index has no attribute buckets: a user-origin sheet of
  attribute selectors (`[id^="div-gpt-ad"]`, `a[href^="https://x/"]`) is
  matched against every element (or every `<a>`). contentblock now keys
  most of them itself and injects only those whose attribute appears, but
  bucketing rules by attribute name (as Blink does) would make the ~100
  remaining always-injected selectors nearly free. Also,
  `Engine.SetUserSheets` rebuilds the whole index; an append path for
  user sheets would make adding hiding rules mid-load cheaper.

## Atomic CSS class buckets (dogfix3 shopping stalls, 2026-12-23)
- Done: a compound with several classes is keyed on the class with the
  fewest index entries so far (`rarestClass`, ruleindex.go); removal and
  CSSOM lookups try every class of the compound (`lookupKeys`). airbnb's
  8.5k `.dir.atm_*` rules were all keyed on `dir` (on every element):
  css collect was 58 s of an 82 s run, max loop stall 21.7 s -> 1.0 s.
- Left: the choice depends on insertion order (a class that is rare when
  a rule is added can grow large later; nothing rebalances). If a site
  shows it, key on a per-sheet class frequency computed before insertion.

## Style invalidation leftovers (SPA navigation profiling, 2026-12-23)
- Done (styleperf3): form-state changes (checkbox/radio toggles, selectedness, indeterminate,
  values typed into fields) stay unrecorded bumps for layout and a11y but are also delivered to
  state observers with `dom.StateFormControl`; the resolver accounts for that bump and restyles
  the control, its radio group / select options, form owner and fieldsets (formsCross), :has()
  anchors and nth-of siblings (style/formstate.go). See "Form state and sheet changes" below.
- `:nth-child(... of S)` dependencies (`NthOfDeps`) fall back to a full flush for subjects using
  pseudo-classes other than :not/:is/:where/states/links (`All`); refine if a site needs it.
- svg image documents (`engine imageFor` -> svg.RenderDocument) create a fresh resolver per
  render (notion: ~36 in 12 s); cache or reuse them.

## Form state and sheet changes (styleperf3, 2026-12-23)
- Done: `Engine.SetSheets` keeps the rule index for the same sheet list (disabled flags and media
  lists unchanged: `sheetSnap`) and extends it for sheets appended at the end (`appendSheets`,
  ruleincr.go: the build state of the author origin is kept; new layers rank after the existing
  ones); style.sheetsChanged no longer drops the index (a sheet changed in place does, through
  recordChangedSheet). ikea perfbench run: 94 index builds -> 31, of which 25 are first builds of
  new engines (svg image resolvers, frames); doc-level rebuilds ~60 -> ~6 (sheets inserted in the
  middle, media changes). TestAppendSheetsRandom.
- Done: `style.Resolver.SetMedia` with an unchanged media environment and forced color inputs
  keeps every style (layoutTree re-measured frames to the same size: 7 full restyles per ikea run).
- Done: typing into a field was a full restyle per key (SetValue bumped the unrecorded version):
  spotify search 39k element styles for 16 keys -> 4.5k (new results), key->frame 19 -> 3 ms on an
  idle lab host. Amazon's pageshow handler sets an input's `value` attribute: on bfcache restore
  that was a full restyle (11.8k elements); attributes behind form pseudo-classes on controls are
  targeted now (formRelated), back -> first frame 226 -> 52 ms (idle host).
- Left: sheets inserted between existing ones (out-of-order <link> loads) or removed still rebuild
  the index; a middle insertion would need renumbering the later entries and has layer-order and
  "later @keyframes/@font-face wins" constraints. Each ikea rebuild is a few ms.
- Left: inserting or removing a `<form id=...>`, and `form` attribute / form id changes, still
  flush (form owners of controls elsewhere change); dom matches `:default` of buttons and the
  validity of forms/fieldsets only through ValidityHook, so formRelated's form/fieldset part is
  conservative.
- Left: `Engine.SetUserSheets` (contentblock) still rebuilds the whole index.
- Done: slot assignment changes are delivered to state observers (dom `StateFlatTree` on the slot
  whose assigned nodes changed) instead of an unrecorded bump; the resolver drops the host's
  subtree (the light children) and the slot's, and dropping a slot also drops its assigned nodes,
  bounded by `maxSlotDrop` (style/invalidate.go). `slot` / slot `name` attribute changes no longer
  flush. These were the 7 remaining "unexplained" full flushes per ikea run. TestSlotChangeRandom.
- Done (memory): rare reset groups (ComputedStyle.RareResetStyle, ~3 KB) that a style copied
  while it was built are shared after the cascade (raresharing.go): a group equal to the initial
  one goes back to it (shorthands reset rare longhands: `td { border: ... }` gave every cell its
  own copy of initial border-image values), and an equal group built for the same matched
  entries / inline style / hints is reused (copy on write through rareShared; Clone still
  copies). Groups are compared with the generated rareEqualGen (styldiff_gen.go, early exit,
  typed loops for transform lists): a first version with reflect.DeepEqual and a reflective
  per-longhand check made style computation 2.5x slower in a microbenchmark. 70k-element
  test page (tables + cards): live heap after GC 421-427 -> 397-399 MB, css style memory in the
  heap profile 59 -> 42 MB; peak RSS unchanged within noise (735-840 MB, dominated by layout
  and raster); ikea perfbench style CPU unchanged within noise (3 alternating rounds).
  TestRareGroupSharing; TestStyleDiffGenMatchesReflect checks rareEqualGen against diffRareGen.
- Left (memory): one ComputedStyle (~1.5 KB with InheritedStyle and ResetStyle inline) per
  element is the remaining 37 MB there. Sharing whole styles between siblings (Blink's style
  sharing) needs layout to stop keying boxes on style pointers (carrier.swap, see cold-render);
  splitting ResetStyle into shared groups (box, surround, background, visual) like Blink's
  StyleRareNonInheritedData would get most of it without that.
  (Done 2026-12-24: ResetStyle split into six copy-on-write sub-groups and
  InheritedStyle shared, ComputedStyle 392 B; see "Memory: ComputedStyle size".)
- Microbenchmarks (laptop): a checkbox toggle on a 4000-element page with :checked /
  :has(:checked) rules, 7.0 ms -> 0.15 ms (BenchmarkCheckboxToggle); a small sheet appended after
  a 3000-rule sheet, 1.5 ms -> 5 us (BenchmarkAppendSheet).
- @page page-margin boxes (from printing): the parser drops the nested at-rules of @page
  (@top-left ... @right-bottom, css-page-3 section 4.2); keep them on PageRule (e.g.
  `Margins map[string][]Declaration`) so engine/printjob.go can lay them out (engine/TODO.md).
  Also the `page` property for named pages.
- Memory (from the Android port, heap profile on a phone, 2026-12-24): with 4
  Wikipedia articles open, `(*Engine).buildCustom` holds 138 MB in use (about
  35 MB per page), almost all of it flat at `cs := &ComputedStyle{}`
  (cascade.go): every element that takes the custom-property path gets a
  fresh full ComputedStyle. Wikipedia sets custom properties widely, so this
  is most of its style memory. Worth sharing the ComputedStyle when the
  element's custom set and declarations equal its parent's (or a sibling's,
  via the custom cache), and checking the struct's size. Desktop pays the
  same; on phones it is a quarter of the per-tab heap.

## SVG foreignObject / text display (discordcss, 2026-12-24)
- ua.css now has Chromium's `svg|text, svg|foreignObject { display: block }`
  and no longer the rules that made HTML children of a foreignObject block
  and HTML descendants of defs/mask/clipPath/... inline (both differed from
  Chromium: a `<span>` child of a foreignObject computes to inline there).
  Left: Blink's style adjuster also turns any inline-level display value
  (inline, inline-block, inline-flex, inline-grid, ...) of `foreignObject`
  and `text` into `block`, and `display: contents` on most SVG elements
  into `none`; that belongs in fixup (cascade.go), which needs the element.
  Oracle: testdata/oracle/svg/foreignobject-geometry (res.display).
- Standard font (from the Android port, 2026-12-24): the initial font-family
  is "serif" (props_def.go), like desktop Chrome's Times default. Chrome for
  Android's standard font is sans-serif (Roboto), so pages that set no
  font-family render in serif on our Android build, unlike Chrome there. Make
  the initial family a UA setting ("standard font", as Chrome's
  webkit.webprefs.fonts.standard): sans-serif when internal/androidenv.Active().

## Parsed sheet memory (memcss, 2026-12-24)

What a parsed author sheet keeps was about 2.6 KB per style rule on amazon.fr
(34 000 rules, 90 MB): the declarations as component values (104 bytes per
value, 80 per declaration), the selectors (160 bytes per simple selector),
the rule index and the invalidation sets.

- Done: compact declarations (`compactRuleDecls`, parser.go, on). A style
  rule (and a NestedDeclarationsRule) of an author or user sheet keeps the
  source text of its declaration block (`lazyDecls.src`, shared between
  identical blocks of a sheet) instead of `Decls`; the parser only skips
  over the declarations (`parser.skipDeclaration`, a non-building twin of
  `consumeDeclarationMode`). The text is parsed back when the rule first
  matches (compile) and on CSSOM reads (`StyleRule.Declarations()`, not
  cached: 4 us per rule). A block with something between its declarations
  that the text alone would not reproduce (an at-rule or a `{}` block that
  yields no rule) keeps `Decls` as before. UA sheets and rules parsed
  without a sheet are unchanged.
  - Readers outside css: `Declarations()`, `NumDeclarations()` (no parse)
    and `EachDeclarationName(fn)` (no parse: the parser records the names,
    `lazyDecls.names`, one string per distinct list of names of a sheet).
    Never the `Decls` field of a `*StyleRule` or `*NestedDeclarationsRule`
    (nil for a compact rule): TestNoDirectDeclsReaders scans the module for
    it. A reader that runs per restyle, per element or per index rebuild
    must use the names or keep its own result: svg's author index did call
    `Declarations()` on every rule at each rebuild (120 MB allocated per
    page load) before it moved to the names.
  - Guards: TestCompactDecls*, FuzzCompactDecls (every sheet parsed both
    ways: declarations token by token, names, cssText, error counts),
    TestEachDeclarationName, TestParsedSheetRetainedBytes (584 bytes per
    rule of the test sheet, was about 1750), TestRuleStructSizes.
  - Cost for sheets whose rules nearly all match: the declarations are
    tokenized twice (skip, then compile). On the measured pages (amazon.fr,
    github, wikipedia) total CPU and allocation of a load are equal or
    lower with the switch on.
- Done: selector struct diet. `simple` 160 -> 56 bytes (raw name,
  namespace, attribute value, an+b and arguments behind `simple.x`, set
  for the few selectors that need them), `Selector` 128 -> 48
  (::slotted()/::part() behind `Selector.shadow`), and the simple
  selectors of a complex selector in one array of the exact size (the
  parser collects them in a pooled scratch buffer, `selScratch`).
- Measured (membench, style owner, MB): amazon.fr search 129.7 -> 69.8,
  github repo 59.4 -> 35.8, wikipedia 25.0 -> 20.3, ten-tab mix 393 -> 276.
- Left, by size (amazon.fr search page, MB live): invalidation sets 9
  (`InvalidationSet` is 256 bytes for every class name, nearly all "Self"
  only: FeatureFilter with its four maps and the bloom words behind one
  pointer makes it 48, but FeatureFilter values are copied in a dozen
  places of invalidation.go, which then share the maps: every copy needs
  an explicit clone); rule entries 8 (`ruleEntry` 176 bytes per selector,
  cascade.go: pack the flags, `containers`/`hashes` slices); selectors 12
  (`compound` is 32 bytes for a slice and a combinator); StyleRule 5
  (176 bytes: SelectorText could be made from Selectors on demand).
- cssText of a compact rule parses its text on every read (6.4 us per rule
  against 1.9 before); `rule.style` is parsed once (webapi caches the
  block on the rule wrapper). A cache of the serialized text on the CSSOM
  wrapper would cover scripts that read cssText of the same rules
  repeatedly (webapi/TODO.md).
- Token array: `Tokenize` keeps 80 bytes per token for the whole sheet
  while it is parsed and its size hint (one token per 5 bytes) is low for
  minified sheets, so the array is grown (copied) once or twice: 210 MB
  allocated to parse a 2 MB sheet. A streaming parser (or 1-byte token
  types plus a side table for values) would cut most of the 3 GB allocated
  to load one amazon page.

### Design: sharing parsed sheets between documents (not started)

The same sheet bytes are parsed again for every tab and frame (7 amazon tabs:
7 times 34 000 rules). What a parsed sheet depends on, and what is mutable:

- Depends on: the bytes, the base URL (baked into `ImportRule.URL`, font
  face sources, and through `lazyDecls.base` into compiled `url()` values)
  and the origin (parse mode). Media queries, @supports and container
  conditions are evaluated when an Engine builds its index, not at parse
  time; namespaces come from the sheet itself.
- Per document: `Stylesheet.Media`, `Disabled`, `ImportRule.Sheet` (set by
  the loader), and everything the CSSOM changes: webapi edits the `Rules`
  slices of the sheet and of grouping and style rules in place, replaces
  rule objects (insertRule, deleteRule, selectorText, style writes all
  re-parse one rule), sets `StyleRule.Parent`, and edits `FontFaceRule`
  and keyframes in place. It never edits a style rule's selectors or
  declarations in place.
- Immutable after parsing, hence shareable: `Selector` values and selector
  lists, selector text, declaration text and the compiled declarations
  (the lazy compile is already serialized by `lazyMu` and its result
  depends on text and base URL only).

Proposed shape:
1. `lazyDecls` becomes a pointer to a shared declaration block (text, base,
   pending, compiled), so rule copies share the compile.
2. `css.SheetCache` (one per partition, see below), keyed by SHA-256 of the
   bytes plus base URL plus origin, holding weak pointers
   (`weak.Pointer`, cleanup when the last document drops the sheet: no
   eviction policy, nothing is kept alive by the cache). A hit returns a
   clone: fresh `Stylesheet`, fresh rule structs and `Rules` slices (about
   200 bytes per rule), sharing selectors, texts and declaration blocks.
   Clones are private to their document, so the CSSOM needs no
   copy-on-write and webapi stays as it is. `@import` and @font-face
   rules are cloned deep (they are few).
3. Callers: engine/styles.go (linked sheets) and style/style.go,
   style/shadow.go (`<style>` text) call `cache.Parse(src, base, origin)`
   in place of `css.ParseStylesheet`.
4. Second step, larger: the per-Engine index (rule entries, buckets,
   bloom hashes) and the per-sheet `RuleFeatureSet` are then the bulk of
   what a further tab costs (about 25 MB on amazon). Sharing them needs
   an index per (shared sheet, media result, quirks) as Blink's RuleSet;
   that is in cascade.go / ruleindex.go and the style resolver.

Security: a document only asks the cache after it has fetched the bytes
under its own rules (CSP, CORS, cookies), so a hit never gives it content
it could not read. What a hit reveals is time: the parse is skipped. Any
page can time that for bytes it already has, so a process-wide cache would
tell a page whether another site's (public) sheet is in use in another
tab, a signal the network cache does not give across sites when it is
partitioned. So: one cache per profile session and top-level site (the
network cache's partition key; private windows get their own), never
process-wide. Tabs of one site (the amazon case) still share everything.
Rules shared between documents must stay immutable: audit in-place writes
(`rule.Decls = ...` in svg/authorindex_cache_test.go is the pattern to
forbid) and identity-keyed caches (webapi `ruleObjs`, the resolver's
per-sheet feature sets, `Engine.UpdateRules`) before coding.

Memory pressure: the cache holds weak pointers only, so closing the last
tab that uses a sheet frees it and there is nothing to trim. If entries
are ever kept strongly (to survive a reload, say), they must be bounded
and the cache must export `css.TrimSharedSheets()` for the pressure path
(`engine.TrimSharedCaches`, engine/mobilemem.go). The per-parser pools of
this package (`declScratchPool`, `selScratchPool`) are sync.Pools with
size caps: the garbage collector empties them.

## Ideas from other engines (2026-12-26)

Merged from studies of independent rendering engines (covering both `css/`
and `style/`; pure Go, partitioned against cross-site leaks). Gain figures
are study estimates to confirm with benchmarks before landing.

- **Pre-matching style sharing cache (siblings and cousins)**: Before
  matching or cascading, probe a bounded per-pass LRU (~32 entries) of
  recently styled siblings and cousins (up to ~8 levels) keyed by parent
  style identity, tag/namespace, states, selector-tested classes
  (`TestedNames`), inline style, hints, and a small revalidation-selector
  bitvector (`style/style.go`, `css/ruleindex.go`, `css/cascade.go`, new
  `css/stylesharing.go` and `css/revalidation.go`). Full pointer sharing
  also needs `layout/incremental.go`'s `carrier.swap` decoupled from
  `*ComputedStyle` (and a `shared` guard on `RebaseCustom`), though shallow
  copies sharing all sub-groups already skip matching and cascading.
  Estimated gain: 25–60% faster cold style on repetitive pages and 30–60%
  lower `ComputedStyle` live heap (estimate). Effort: medium–high. Risk:
  medium (conservative revalidation for `:nth-*`, `:has()`, `@scope`,
  `@container`, `::part()`, `attr()`, `sibling-index()`, quirks mode;
  differential-fuzz against uncached `Compute`). Idea from: Stylo (Servo),
  Ladybird (LibWeb), NetSurf (LibCSS).

- **Fine-grained `RestyleHint` bitflags and selector-match bypass**: Widen
  `style/invalidate.go`'s `restyle` map from `bool` to a bitmask
  (`hintMatchSelf`, `hintPseudo`, `hintStyleAttr`, `hintAnimation`,
  `hintRecascadeSelf`, `hintRecascadeDesc`) and retain each element's
  matched rule list or shared rule-trie node (dropped on `indexGen` bumps)
  (`style/invalidate.go`, `style/style.go`, `css/cascade.go`,
  `css/matchcache.go`). Animation ticks then call `Resolver.Override` on
  the cached base style with zero matching/cascading, and inline `style` or
  inherited changes recascade without re-running `collect` + `sortEntries`.
  Estimated gain: 60–90% less style CPU during CSS animations and
  `el.style.*` edits, and 40–70% faster inherited-property subtree restyles
  (estimate). Effort: small–medium. Risk: low–medium (fall back when sheets
  use `[style]`, `:has()`, or `@container style()`). Idea from: Stylo
  (Servo).

- **Cross-element matched declarations cache and content-hash sub-group
  interning**: Add a bounded per-`Engine` cache (~2k–4k entries, dropped on
  `envGen`) keyed by matched rule IDs, inline/hint blocks,
  `parent.InheritedStyle` pointer, and dependency flags (plus an SVG
  geometry fast path) so non-siblings skip cascading/computing, and intern
  `RareResetStyle`/`ResetStyle`/`InheritedStyle` sub-groups by generated
  content hashes scoped per document/partition (`css/matchcache.go`,
  `css/cascade.go`, `css/raresharing.go`, `css/resetshare.go`,
  `css/inhshare.go`, `css/styldiff_gen.go`). Estimated gain: 20–40% faster
  cold style on component/SVG pages and 15–35% lower live style heap
  (cutting ~53 MB of rare groups on 10 tabs) (estimate). Effort:
  small–medium. Risk: low–medium (never share intern tables across sites).
  Idea from: Ladybird (LibWeb), Stylo (Servo), NetSurf (LibCSS), Dillo.

- **`RareResetStyle` struct diet, reverse-order bitset cascade, and
  precomputed static values**: Split the 3,184 B `RareResetStyle` into ~5
  usage-clustered sub-groups (effects/transform, grid, animation, mask/SVG,
  scroll/misc) and skip `ownRare`/`ownReset` on no-op writes; precompute
  context-independent static declarations at compile time to bypass
  `d.compute`/`any` boxing; walk declarations highest-precedence-first with
  a `[8]uint64` seen-longhand bitmask after priority properties
  (`css/computed.go`, `css/raresharing.go`, `css/cascade.go`,
  `css/declblock.go`, `css/styldiff_gen.go`, `layout/stylehash_gen.go`).
  Estimated gain: 15–30% lower style allocations (~25–40 MB on 10 tabs) and
  10–20% faster cold cascade CPU (estimate). Effort: medium. Risk:
  low–medium (guarded by generated diff/hash tests). Idea from: Stylo
  (Servo), Ladybird (LibWeb), NetSurf (LibCSS).

- **Stack counting ancestor Bloom filter, attribute/single-`:is()` hashes,
  and negative reject caches**: Replace per-parent heap-allocated
  `bloomFilter`s with one reusable 4 KiB `[4096]uint8` counting filter +
  LCA push/pop stack, hash attribute local names and single-selector
  `:is()`/`:where()` compounds in `ancestorHashes`, and add a small inline
  `[16]rejectEntry` cache plus per-pass preorder negative ancestor memo
  for quirks mode and deep `<table>` trees (`css/cascade.go`, `css/match.go`,
  `css/ruleindex.go`; pairs with per-node descendant Bloom summaries in
  `dom/TODO.md`). Estimated gain: 5–15% faster attribute/quirks matching,
  zero bloom-cache churn, and huge speedups on deep nested DOMs (estimate).
  Effort: small. Risk: low (saturating counters; clear on
  `ResetAncestorCache`). Idea from: Stylo (Servo), Ladybird (LibWeb),
  NetSurf (LibCSS), Dillo.

- **Streaming zero-token-array CSS parser and partition-scoped compiled
  `SheetCache`**: Replace whole-sheet `[]rune` + `[]Token` allocation in
  `ParseStylesheet` with a streaming UTF-8 tokenizer with a small lookahead
  ring buffer, and share immutable parsed selectors, `lazyDecls`, and
  per-sheet compiled `SheetIndex`/`RuleFeatureSet` via weak pointers keyed
  strictly per `(profileNamespace, topLevelSite, privateMode)`
  (`css/token.go`, `css/parser.go`, `css/stylesheet.go`, `css/cascade.go`,
  `css/invalidation.go`, `style/style.go`, `style/shadow.go`,
  `engine/styles.go`). Estimated gain: 60–85% fewer CSS parse allocations
  (210 MB -> ~25–40 MB on a 2 MB sheet), 20–35% faster cold parse, and
  50–80% lower multi-tab/Shadow DOM CSS heap (estimate). Effort: medium.
  Risk: low–medium (strict site partitioning; verify error recovery with
  `FuzzCompactDecls`). Idea from: NetSurf (LibCSS), Stylo (Servo).

- **Coarse-grained parallel cold/subtree style traversal**: Split immutable
  `RuleIndex` from per-worker scratch (`winners`, `touched`, `matchedBuf`,
  counting Bloom filter, sharing cache) and style large dirty subtrees
  (>= 64–256 elements) across `min(GOMAXPROCS, 4..8)` goroutines, merging
  results into `Resolver.cache` after join (`css/cascade.go`,
  `style/style.go`). Estimated gain: 2x–3.5x faster wall-clock cold style on
  4–8 cores (estimate). Effort: high. Risk: medium–high (pre-warm/guard
  lazy state like `Node.Adapter()` and `lazyDecls`; verify under `-race`).
  Idea from: Stylo (Servo), Ladybird (LibWeb).
