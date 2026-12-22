# gfx / gfx/text — known gaps and cross-package notes

## Cross-package
- `gfx.DecodeImage` / `DecodeImageAll` call `browser/imagecodec` (Decode, DecodeConfig,
  DecodeAll) through the overridable hooks `gfx.Decoder`, `gfx.ConfigDecoder`,
  `gfx.AllDecoder` (installed in codec.go). Limits: `MaxImagePixels`, `MaxImageDimension`,
  `MaxImageBytes`. SVG is sniffed and returned as `ErrSVGImage` for the svg package.
- `canvas` package: path coordinates for canvas are transformed when added (spec); our
  `Path` is coordinate-agnostic, so `arcTo`/`ellipse` under a non-uniform CTM must be built
  in user space and then `Transform`ed by the canvas package (or kept in user space per
  subpath). Canvas `isPointInPath`/`isPointInStroke` should use `Path.Contains` and
  `StrokeToPath` with the inverse CTM applied to the point.
- `layout`: use `FillRect` (analytic coverage) for borders/backgrounds where possible;
  `RoundRect` + `CornerRadii.Normalized` implement CSS border-radius; box-shadow can be built
  with `RasterizeMask` + `BlurAlpha` + `FillMask`; text decorations from `text.MetricsAt`.
- `svg`: filters live in `gfx/filter` (pixel-space primitives; region/unit resolution and
  primitive chaining are the svg package's job). `RadialGradient.ClampFocalSVG11` for SVG 1.1
  focal clamping; SVG 2 focal circles map directly to the two-circle model. A degenerate SVG
  linear gradient (x1==x2, y1==y2) must be painted by the caller with the last stop color
  (gfx follows canvas and paints nothing). Markers/textPath: `Path.Iterate`,
  `Path.PointAtLength`, `Path.Flatten`.

## gfx
- No row-parallel rasterization/compositing yet (single goroutine per Canvas).
- Gradient colors come from a 1024-entry LUT (hard stops are smeared over ~1/1024 of the
  gradient length); no dithering.
- Shadow offsets are rounded to whole device pixels; shadow blur uses gfx/filter.BlurAlpha.
- DrawImage mipmaps are rebuilt per call (no cache across calls; the reduction covers only
  the part of the source around the clip box, `mipWindow`); box-filter reduction only. A
  cache keyed by image would need to know which images are immutable (decoded images
  are, canvas bitmaps are not).
- Blend modes and non-source-over Porter-Duff ops use a float32 per-pixel path (correct but
  ~5-10x slower than source-over); source-over uses SWAR integer kernels.
- No conic gradient color-space interpolation options beyond premultiplied/unpremultiplied;
  no CSS `in oklab` style interpolation.
- Stroker: curves are flattened before offsetting (round joins at curve-interior vertices);
  SVG 2 `arcs` join is not implemented (MiterClip is). Dashes on closed paths join the
  wrap-around dash.
- Layers allocate a full RGBA buffer the size of the current clip bounds; depth capped at 64
  (deeper pushes are no-ops that draw directly).
- Clips (clip.go): pixel-aligned rects only shrink the clip box; rects with fractional
  edges under axis-aligned transforms are stored as row bands sharing one coverage row
  (O(width), no mask); other paths as 8-bit coverage over their nonzero bounds. Clip
  results are cached per Canvas (keyed by the previous clip, path content, transform and
  rule; bounded to 512 entries / 32 MB), so re-applying a clip chain is a few lookups.
  Rounded-rect clips still rasterize a dense mask (once per Canvas thanks to the cache);
  their straight middle rows could use row bands too.
- Interruption (SECURITY_STATUS top 9): `Canvas.SetInterrupt(func() bool)` is polled every
  ~64K work units (edge rows, pixels) by path flattening/rasterization, rect/mask coverage,
  compositing, unbounded ops, shadows (also before/after the blur) and DrawImage mipmaps;
  `StrokeToPathStop` polls every ~4K points. An interrupted operation leaves a partially
  painted bitmap; an interrupted ClipPath sets an empty clip. Not covered: gfx/filter
  primitives (one GaussianBlur/DropShadow of a 16k layer is ~0.5 s; polled only between
  primitives by canvas), `Path.Contains`, `pathDeviceBounds`/`ControlBounds` (linear in
  points, ~tens of ms at canvas's 1M-point cap), SVG rendering (svg does not set a hook).

## gfx/text
- Shaping is an OpenType engine in gfx/text/ot. It covers:
  - GSUB 1-8 and GPOS 1-9 with GDEF classes and mark filtering sets;
  - script/language selection, FeatureVariations, and the default features
    per script plus ShapeOptions.Features;
  - Arabic/Syriac/N'Ko, Hebrew, Thai/Lao, Hangul, Indic (deva/beng/guru/
    gujr/orya/taml/telu/knda/mlym, new and old spec), Khmer, Myanmar, and a
    USE subset (Sinhala, Tibetan, Javanese, ...);
  - normalization, fallback mark positioning, and legacy `kern` when there
    is no GPOS kern.
  Budgets: operations ≤ max(16384, 64·n), buffer ≤ max(8192, 32·n),
  nesting 16, context 64, digest build ≤ 4M entries. recover() falls back
  to cmap+advance shaping.
- Gaps against HarfBuzz:
  - no AAT (morx/kerx) and no Graphite;
  - the USE category table is derived from Indic_Syllabic_Category, not
    HarfBuzz's generated USE table, so rare scripts can cluster differently;
  - no Arabic MCM reordering (modifier combining marks);
  - no vertical shaping (vert/vrt2, vertical origins);
  - no `aalt`/random alternates UI;
  - mark fallback positioning is basic (no per-class tables);
  - Myanmar has no pre-base reordering of kinzi;
  - Indic Telugu/Kannada split matras and Malayalam dot-reph are not tested
    because no installed font covers them.
- Variable fonts (gfx/text/otvar): fvar/avar/gvar/HVAR/MVAR. CFF2
  outlines at instance coordinates come from gfx/text/sfnt's blend
  interpreter (advances from HVAR); VVAR is not supported.
  GPOS/GDEF device deltas use the GDEF ItemVariationStore.
- Color fonts (gfx/text/otcolor): COLR v0/v1 + CPAL, CBDT/CBLC, sbix
  (PNG). SVG-in-OpenType is not supported.
- Emoji: grapheme-level clusters (ZWJ, VS15/16, modifiers, tags, regional
  indicator pairs, keycaps), UTS #51 presentation, and a color-font
  fallback (the generic "emoji" family, then fallbackFamilies).
- Small text (< 24px) gets a gamma/contrast boost on glyph masks
  (`SmallTextContrast`, default 0.25, 0 = linear coverage), so stems look
  closer to Skia on Linux. Path-rendered (rotated) text is not boosted.
  There is no hinting and no LCD AA.
- Glyph masks are positioned at 1/4 px horizontally and whole pixels vertically for
  unrotated text (path rendering otherwise); cache is a global 8192-entry map, cleared when full.
- Synthetic bold does not widen advances.
- Fallback search reads cmap coverage of every indexed system face lazily (one-time cost
  on the first uncovered character); results cached per (rune, weight, style).
- Vertical text (writing-mode vertical-*) metrics/rotation not implemented.
- face.go still parses the legacy GSUB ligature table at load (gsub.go).
  It is used only by shapeSimple (non-sfnt faces) and could be made lazy.
- Benchmark: a 10k-char Latin paragraph (DejaVu Sans, kerning plus
  ligatures) takes about 3.2 ms CPU, single-threaded
  (BenchmarkShapeLatin10k).

## gfx/text/sfnt (font parser)
- Our own hardened parser for every font gfx/text loads (system and web
  fonts, the embedded Go fonts); golang.org/x/image/font/sfnt is only a
  test oracle now. See the package comment for coverage and limits.
- Hinting is intentionally never executed (TrueType instructions and CFF
  hints are skipped/counted only).
- Faces quantize metrics and outline coordinates to 1/32768 em
  (`sfntFace.quantize`), the grid of the former x/image loader, so advances
  are bit-identical. Outlines differ from x/image only where x/image rounded
  in font units (truncated TrueType implied midpoints, rounded composite
  transforms and CFF 16.16 operands); those glyphs move by < 1 font unit
  (≤ 7/255 alpha at 16 px). Our outlines match fontTools exactly.
- Gaps: CFF FontMatrix is ignored (as before); seac with Expert charsets;
  cmap format 8; Apple kern state tables; VVAR; vertical origins (VORG).
- Composite SCALED_COMPONENT_OFFSET follows FreeType (offset scaled by the
  matrix row norms); fontTools applies the full matrix (they differ only
  for rotated/skewed components).
- Possible follow-ups (cross-file, kept out of the switch): sfntmeta.go
  (discovery) could use `sfnt.ParseNames`/`NameRecords` (localized family
  names for the "only the English family is indexed" gap below);
  `sfntFace.rawTable`/`hasTable` could use `sfnt.Font.Table`/`HasTable`
  instead of a second directory parse; otvar's glyf decoder duplicates
  sfnt's (it needs raw points + phantom points for gvar).

## gfx/text system font discovery (fontdisco.go)
- Directories: Linux/BSD /usr/share/fonts, /usr/local/share/fonts, ~/.fonts,
  ~/.local/share/fonts; Windows %WINDIR%\Fonts plus
  %LOCALAPPDATA%\Microsoft\Windows\Fonts (no registry); macOS
  /System/Library/Fonts(+/Supplemental), /Library/Fonts, ~/Library/Fonts and
  /System/Library/AssetsV2/com_apple_MobileAsset_Font* (glob, 16 dirs max).
  The OS is chosen by runtime.GOOS and there are no build tags.
  `newFontDB(goos, dirs)` and `fontDirsFor(goos, getenv, home)` let the
  tests run the Windows and macOS behaviour on Linux with a fake tree.
- Generic families, aliases and fallback lists are per OS
  (`platformFontsFor`): native fonts come first, followed by the Linux
  lists. On Windows sans-serif is Arial then Segoe UI (Chrome/Edge/Firefox
  default to Arial; system-ui is Segoe UI), serif is Times New Roman,
  monospace is Consolas, and emoji is Segoe UI Emoji. On macOS they are
  Helvetica/Arial, Times, Menlo and Apple Color Emoji. CJK fallback order is
  YaHei > Yu Gothic > Malgun Gothic on Windows and PingFang SC > Hiragino >
  Apple SD Gothic Neo on macOS.
- Containers: TTC/OTC members are indexed from headers and loaded as a
  standalone sfnt holding only their own tables (`extractSFNT`), so a
  collection larger than 64 MiB still works when one member fits.
  .dfont (Mac resource fork) 'sfnt' resources are supported.
- Bounds: 20000 font files, 200000 directory entries, depth 8, containers
  ≤ 1 GiB (only headers are read at scan time), faces ≤ 64 MiB. Roots are
  symlink-resolved and deduplicated. WalkDir does not follow directory
  symlinks, so loops are impossible. Symlinked files are indexed once.
- Gap: Apple Color Emoji.ttc (~180 MB, sbix shared by its members) does not
  fit the 64 MiB per-face cap, so it is skipped and macOS emoji fall back to
  Apple Symbols or tofu. Fixing this needs sbix strikes read lazily from the
  file instead of `rawTable("sbix")` on in-memory font data (colorglyph.go).
- Gap: only the English (or first) name-table family is indexed, so
  localized family names in CSS ("微软雅黑", "ＭＳ ゴシック", "ヒラギノ角ゴ
  ProN") do not match. Fallback still finds the font by coverage.
- Gap: CJK fallback does not depend on `lang`; Han characters always use the
  Simplified Chinese font first.
- Gap: on Linux, fontconfig configuration (fonts.conf aliases, extra
  directories) is ignored.

## gfx/text web fonts (webfont.go) and generic families
- Web faces live in a per-document child FontDB (`NewDocumentDB`); the
  root holds embedded and system faces. `AddPendingWebFont` registers a
  lazy face; matching groups the tied faces of a family into a segFace
  that picks a member per cluster by unicode-range and requests loads
  through the need callback (engine/webfonts.go drives fetching, the
  font-display timers and invalidation). Blocked text is shaped with the
  fallback's advances and painted with an invisibleFace.
- Descriptors: weight/style/stretch ranges (matching and variable
  instance clamping), font-feature-settings (prepended to the property's),
  font-variation-settings (applied after the matched instance),
  size-adjust and ascent/descent/line-gap-override (override × size-adjust,
  as in Chromium).
- Generic families follow Chromium on Linux (sans-serif and serif are
  Liberation via the Arial and Times New Roman defaults; monospace is
  DejaVu Sans Mono; system-ui is DejaVu Sans). Only metric-compatible
  aliases are used; a missing family falls through to the next one in the
  list. The UA default font is used only when no listed family matched.
- Gap: `math` gives DejaVu Math TeX Gyre; Chromium finds Latin Modern Math
  under /usr/share/texmf, which we don't scan.
- Gap: local() matches system fonts only (not the embedded Go fonts) and
  uses English full and PostScript names.
- Gap (canvas): text drawn with an unloaded web font is invisible during
  the block period. Chrome draws the fallback and doesn't start the load
  from canvas.
- Gap: font-display:optional doesn't reuse a font that arrived too late
  for the next page load (Chrome does, from the memory cache).
- Gap: @font-face rules inside shadow trees are ignored (Chrome ignores
  them too, except in the document scope).

## gfx/text/segment (from its author)
- Bidi L1 trailing-whitespace reset is applied per paragraph, not per laid-out line; layout
  should re-run `BidiLevels` per line or reset trailing whitespace itself.
- Removed bidi characters (embedding controls, BN) take the previous character's level.
- No dictionary-based word breaking for Thai/Lao/Khmer/Myanmar.
- CSS `line-break: loose` == normal; no language-specific CSS Text tailorings.
- Tables generated from local Unicode 15.1 data (gen_tables.go); Unicode 16 needs rule updates.
- No sentence boundaries (UAX #29).

## gfx/text/woff (from its author)
- WOFF metadata/private blocks ignored; WOFF2 hmtx transform only for glyf fonts (CFF with
  that transform is rejected per spec); TTC output always uses a v1.0 header; brotli
  large-window extension rejected; rebuilt glyf is equivalent but not byte-identical.

## gfx/text font parsers: independent review (Neon) findings (2026-12-23)
Regression tests are `neon_review_test.go` in each package; probe inputs are fuzz seeds
(`testdata/fuzz/*/neon-*`, regenerate with `NEON_WRITE_SEEDS=1 go test -run Neon`). All
tests fail on the pre-fix code (32-bit ones under GOARCH=386) and pass on amd64 and 386.
- H1 CPAL heap blowup (otcolor): fixed. numEntries > numRecords is rejected; records are
  decoded once and palettes are capacity-capped windows into them (truncated when the
  font's indices run past the records), so retained memory is 4 bytes per input byte.
  `TestNeonCPALHeapBlowup`.
- H2 WOFF2 reconstructed size (woff): fixed. A running budget (MaxDecodedSize minus
  directories and plain tables) is charged before each transformed glyf/loca/hmtx is
  allocated; plain-glyf xMins are computed once per (glyf, loca, head); glyf
  preallocation uses only the glyph-data streams (nil for 0 glyphs, 16 MiB ceiling).
  Brotli (both copies) now reserves each meta-block with capped doubling: under 2x the
  output allocated instead of ~5x. `TestNeonWOFF2CollectionHmtxBudget`,
  `TestNeonWOFF2GlyfPrealloc`, `TestNeonWOFF2TransformedGlyfBudget`. Not done: checking
  reconstructed sizes against origLength (encoders differ for glyf; the budget bounds it).
- H3 ItemVariationStore.Delta CPU (otvar): fixed. Region scalars are cached per coords on
  the store (atomic, safe for concurrent use) and Delta/DataRegionScalars use them; region
  indices per ItemVariationData are capped at 1024, regions at 8192 and regions x axes at
  65536 (larger subtables/region lists are dropped/rejected). Lookups now cost one step
  per region index; no op budget was needed. `TestNeonIVSDeltaAmplification`.
- H4 DeltaSetIndexMap 32-bit overflow (otvar): fixed (divide, not multiply).
  `TestNeonDeltaSetIndexMapOverflow`.
- M5 WOFF1 eager 64 MiB allocation (woff): fixed. origLength above 1032x the compressed
  size (deflate's maximum ratio) is rejected; otherwise the buffer grows with the data
  actually inflated, and the Adler-32 trailer is now checked. `TestNeonWOFF1EagerAlloc`.
- M6 name decode attempts (sfnt): fixed, ParseNameRecords stops after 512 attempts.
  `TestNeonNameRecordAttempts`.
- M7 xMinsFromGlyf negative loca on 32-bit (woff): fixed (int64 offsets).
  `TestNeonWOFF2NegativeLoca`.
- L8 gvar negative dataOff / glyph offsets on 32-bit (otvar): fixed.
  `TestNeonGvarNegativeDataOffset`.
- L9 cmap format 12 glyph-ID wraparound (sfnt): fixed (uint64). `TestNeonCmap12Wraparound`.
- L10 appendSimple 32-bit overflow (sfnt): fixed (divide). `TestNeonSimpleGlyphOver16MiB`
  (no fuzz seed: the input is 16 MiB).
- S1 WOFF2 collection numFonts (woff): fixed, capped at 512 like sfnt.MaxCollectionFonts;
  the directory size is charged to the budget in int64. `TestNeonWOFF2CollectionFontCap`.
- S2 bounds-helper off+N wrap (otvar be16/be32, otcolor u16/u24/u32, TablesFromFont idx):
  fixed (it also wrapped on 64-bit for off near MaxInt). `TestNeonBoundsHelperWrap` in
  otvar and otcolor.

## gfx/filter (from its author)
- Offset/DropShadow round fractional offsets to pixels; DisplacementMap uses nearest sampling.
- Lighting ignores kernelUnitLength; light positions must be in pixel space.
- ToLinearRGB/ToSRGB use 8-bit LUTs (precision loss in darks).
- Turbulence verified by sanity tests only (no reference image).
- Single-threaded; Morphology vertical pass is cache-unfriendly.
- No feImage, filter region or primitive-chain resolution (svg package).

## Performance notes (engine pipeline benchmark)

- (resolved, 2026-12-22) Clip cost on heavy pages: on amazon.fr ~70% of paint time
  went to `ClipRect` -> `ClipPath` rasterizing a mask over the clip box for every
  fractional rect clip, for every re-application of a clip chain by layout's painter.
  Row-band rect clips plus the per-canvas clip cache took a full viewport paint there
  from ~560 ms to ~180 ms (lab Xeon); faster mipmap reduction, mipmap windows and a
  bilinear fast path (all four taps inside the image) then to ~122 ms. What remains is
  image sampling (bilinear), box-shadow blurs and mipmap reduction.
- (resolved) gfx/text `sfntFace.ligatures` lookups: sfnt faces now shape
  through gfx/text/ot, which uses digest-filtered lookups and lock-free
  cmap and advance caches for Latin-1.
