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
- From layout/engine (tile cache): `text.DrawText` places glyphs at `iy := int(math.Round(y))`
  (draw.go). `math.Round` rounds halves away from zero, so a baseline at device y = k+0.5
  lands on k+1 when positive but on k when the canvas origin is shifted so that y is
  negative (-0.5 -> -1). The tile cache paints bands with an integer device offset, and a
  glyph crossing a band's top edge with a half-pixel baseline is drawn one pixel higher in
  the band than in a direct frame paint (seen at DPR 1.5: 6 pixels of one glyph stem). Fix:
  `int(math.Floor(y + 0.5))` (and the same for any other origin-dependent rounding, e.g.
  shadow offsets). engine's TestTileCacheRandomMutations uses DPR 1 and 2 until then.
- `svg`: filters live in `gfx/filter` (pixel-space primitives; region/unit resolution and
  primitive chaining are the svg package's job). `RadialGradient.ClampFocalSVG11` for SVG 1.1
  focal clamping; SVG 2 focal circles map directly to the two-circle model. A degenerate SVG
  linear gradient (x1==x2, y1==y2) must be painted by the caller with the last stop color
  (gfx follows canvas and paints nothing). Markers/textPath: `Path.Iterate`,
  `Path.PointAtLength`, `Path.Flatten`.

## gfx
- Parallel rasterization (deferred.go): `Canvas.BeginParallel(n)` records drawing/state
  operations (closures; gradients/patterns resolved against the recording CTM, clips
  computed once at record time and shared read-only) and `Flush` replays them in
  cost-balanced horizontal stripes on n goroutines, each stripe a Canvas on a SubImage of
  the target; drawing ops outside a stripe's rows are skipped, state ops run on every
  stripe. Output is pixel-identical to direct painting (TestDeferredMatchesDirect, 500
  random scenes incl. layers, shadows, unbounded ops and Target() rewrites). engine's
  paintInto and tile band paints use it with GOMAXPROCS workers. Target()/Image() with
  layers open rasterize the recording with the open layers as full-size shared images
  (each stripe writes its rows) and recording resumes once those layers are popped.
  Falls back to direct painting with an interrupt hook (SetInterrupt) or a layer open at
  BeginParallel. A recording is bounded by 1M ops and ~32 MiB (copied paths, masks,
  converted images, clip coverage; each buffer counted once): the operation that would
  exceed either first rasterizes what was recorded, then starts the next recording (or
  runs directly while layers are open), so the state at the cut is exact
  (TestDeferredOpLimitAtStateOp, TestDeferredByteBudget). A panic during replay is
  contained and reported by `ReplayFailed`; engine then repaints the region directly and
  does not keep the band as valid (TestTileCacheReplayFailure). Remaining sequential work during a
  recorded paint is the caller's (layout traversal, svg styling, layout's blurredFill
  shadow masks) plus clip setup; one Canvas is still single-threaded while recording.
- Lazy path clips (lazyclip.go): ClipPath with a bounding box of 4K+ device pixels keeps
  the flattened edges bucketed by 16-row chunk and rasterizes chunks on first use
  (sync.Once; stripes share them). The clip box is the bounds of the edges, which can be
  one pixel larger than the eager path's (that shrinks to nonzero 8-bit coverage); pixels
  are identical (TestLazyClipMatchesEager), but ClipBounds-dependent code (layer sizes,
  layout's text-shadow offset rounding) can see the difference.
- Pooled pixel buffers (bufpool.go): layers, shadow temporaries and stripe scratch come from
  power-of-two sync.Pools. A layer's image returned by Target is invalid after PopLayer.
- Compositing kernels (won't do, owner decision 2026-12-26: SIMD/assembly kernels only
  in the experimental GOEXPERIMENT=simd variant, never in the normal build): after the
  parallel replay, srcOverSpan/srcOverSolid with unpack4/pack4/mul4 are ~25-30% of stripe
  CPU on amazon.fr (bilinearRow ~9%, rasterizer.render ~15%). Measured on a Zen3 lab
  host (1024-px rows in L1): srcOverSpan 4.8 ns/px for translucent sources, 6.0 ns/px with
  a coverage mask, 1.8 ns/px for opaque/transparent runs (after the 32-bit load/store
  rewrite, which made the run case 1.7x faster; scratch benchmark, not in the repo). An
  SSE2/AVX2 kernel does 4-8 pixels per multiply (pmullw + the same /255 rounding) at
  well under 1 ns/px: >5x on those loops, ~1.2-1.4x on total stripe time. Won't do in
  the normal build.
- Done (2026-12-25): recorded canvas shadows (SetShadow) now bound `recDraw` to
  `box ∪ shadowBox` and compute the blurred alpha once per multi-stripe op
  (`sharedShadow` with `sync.Once`, released after `Flush`) when within
  `shadowBandPixels` and a per-recording 16 MiB shared-shadow budget, avoiding
  redundant per-stripe blurs without unbounded memory retention; single-stripe
  and over-budget/large shadows keep the per-stripe banded path. Memory is bounded (shadowblur.go): only the clip box's part of a shadow is computed,
  in row bands of at most 4 M pixels, and blurs above sigma 32 run on a grid downsampled
  to sigma ~16 (a 1000 px text-shadow used to need ~150 MiB of temporaries per stripe). layout's box-shadows don't use SetShadow (blurredFill blurs at record time), so this
  matters for canvas 2D and text-shadow. Without a mip cache (SetMipCache), every stripe
  also builds its own DrawImage mipmaps.
- Not done: text.drawMasked looks up/rasterizes glyph masks and merges a run's glyphs
  into one Alpha at record time (sequential, ~5% of the recording time on amazon.fr);
  only the final FillMask is striped. Merging per stripe (a recorded op holding the
  placed glyphs) would move that part to the stripes.
- Gradient colors come from a 1024-entry LUT for smooth gradients; hard stops and
  narrow stop intervals (< 4/1024) evaluate stops directly via binary search
  (done 2026-12-25, paint.go); no dithering.
- Shadow offsets are rounded to whole device pixels; shadow blur uses gfx/filter.BlurAlpha,
  on a downsampled grid with bilinear upsampling above sigma 32 (within 3/255 of the full
  resolution blur; Skia downsamples large blurs too).
- DrawImage mipmaps: cached across calls when a MipCache is installed (SetMipCache,
  mipcache.go, and ScaledCache, scalecache.go; stale note updated 2026-12-25); rebuilt
  per call only without a cache (windowed to the clip box, `mipWindow`); box-filter
  reduction only.
- Blend modes and non-source-over Porter-Duff ops use a float32 per-pixel path (correct but
  ~5-10x slower than source-over); source-over uses SWAR integer kernels.
- No conic gradient color-space interpolation options beyond premultiplied/unpremultiplied;
  no CSS `in oklab` style interpolation.
- Stroker: curves are flattened before offsetting (round joins at curve-interior vertices);
  SVG 2 `arcs` join is not implemented (MiterClip is). Dashes on closed paths join the
  wrap-around dash.
- Layers allocate (from the pool) an RGBA buffer the size of the current clip bounds; depth
  capped at 64 (deeper pushes are no-ops that draw directly).
- Clips (clip.go): pixel-aligned rects only shrink the clip box; rects with fractional
  edges under axis-aligned transforms are stored as row bands sharing one coverage row
  (O(width), no mask); other paths as 8-bit coverage over their nonzero bounds. Clip
  results are cached per Canvas (keyed by the previous clip, path content, transform and
  rule; bounded to 512 entries / 32 MB), so re-applying a clip chain is a few lookups.
  Rounded-rect clips still rasterize a dense mask (once per Canvas thanks to the cache);
  their straight middle rows could use row bands too.
- Interruption (docs/security-status.md top 9): `Canvas.SetInterrupt(func() bool)` is polled every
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
  - AAT: only 'morx' contextual, ligature and noncontextual subtables with
    each chain's default flags, applied when a font has no GSUB
    (ot/morx.go; Apple Color Emoji sequences); no rearrangement/insertion
    subtables, no feature-to-flag mapping, no kerx/trak; no Graphite;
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
  Font hinting and LCD subpixel AA: won't do (owner decision 2026-12-26:
  never run TrueType bytecode).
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
  ≤ 1 GiB (only headers are read at scan time), faces ≤ 64 MiB in memory
  (big sbix/CBDT tables of system fonts are read lazily, below). Roots are
  symlink-resolved and deduplicated. WalkDir does not follow directory
  symlinks, so loops are impossible. Symlinked files are indexed once.
- Large system color fonts (2026-12-23, text/lazyfont.go): a system face
  that does not fit the 64 MiB in-memory cap (Apple Color Emoji.ttc is
  192 MB on macOS 26, nearly all one shared sbix table) is loaded as a
  standalone sfnt without its sbix/CBDT tables, which stay in the file and
  are read per glyph with ReadAt (otcolor.ParseSbixAt/ParseCBDTAt; only the
  sbix strike offset arrays, at most 32 strikes, or the CBLC index are
  resident; one glyph record ≤ 4 MiB). The rest of the face must still fit
  64 MiB; the file ≤ 1 GiB. ReadAt, not mmap: same code on every OS, no
  SIGBUS if the file is truncated (short reads = missing glyphs), and the
  open descriptor keeps reading a replaced file's old inode. The file stays
  open while the face lives (FontDB keeps system faces for the process
  lifetime). Resolved bitmap metrics are memoized per (glyph, ceil ppem) so
  cached decoded glyphs are drawn without file reads. Web/@font-face and
  embedded fonts never take this path and keep the 64 MiB cap. Fonts that
  fit (Noto Color Emoji, Segoe UI Emoji COLR) load in memory as before.
  Checked on macOS 26 (2026-12-23): Apple Color Emoji's strikes are PNG,
  and its ZWJ sequences, skin tones, flags and keycaps form through
  'morx' (ot/morx.go), one glyph each. Its sbix bitmaps are drawn
  appleEmojiShift (0.125 em) lower than the font data places them, as
  CoreText/Safari do (measured; advances already matched Safari). A strike
  in Apple's 'emjc' (LZFSE) graphic type would still be skipped.
- Done (2026-12-25): localized name-table family names (IDs 1 and 16, capped at
  32 per face) are indexed under `db.byKey` so CSS font-family matches localized
  CJK names ("微软雅黑", "ＭＳ ゴシック", "ヒラギノ角ゴ ProN") without duplicating
  canonical `Families()`.
- Done (2026-12-25): CJK fallback follows `ShapeOptions.Language` (`ja`, `ko`,
  `zh-Hant`/`tw`/`hk`/`mo`, `zh-Hans`/`cn`/`sg`, `yue`) via per-OS CJK fallback
  lists (`FaceForRuneLang`, `fontdisco.go`).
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
- Done (2026-12-25): Linux `fontDirsFor` includes `/usr/share/texmf/fonts/opentype`
  so `math` finds Latin Modern Math like Chromium.
- Done (2026-12-25): `local()` and `HasLocalFont` now match localized Full and
  PostScript names as well as English names (still system fonts only, not embedded
  Go fonts).
- Done (2026-12-25): `FontDB.MatchLoaded` skips unloaded/loading web faces without
  starting loads or returning invisible glyphs, and `canvas/text.go` uses it (with
  generation-tracked face cache), matching Chrome.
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
- Parallelization / Morphology (done 2026-12-25): GaussianBlur/BlurAlpha already
  parallelize via `parallelFor` (parallel.go); Morphology now parallelizes both
  passes using block-based van Herk/Gil-Werman with O(radius) per-worker scratch
  (at most ~125 KiB) and 16-pixel (64-byte) cache-friendly vertical strips
  (morph.go). Other primitives remain single-threaded.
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

## cold-render (2026-12-23): text shaping

- gfx/text/shapecache.go: Shape results for MatchedFace faces are cached
  per document font database (attached to it; root-database matches share one
  process cache) (key: font DB + generation, matched style, fallback chain face
  IDs, size, options, text; two generations of 8 MB per cache, 48 MB for all
  caches together; texts up to 2 KB; calls with font features or variations
  bypass it). FlushShapeCache drops them all. A process-wide cache kept destroyed
  documents' web fonts alive and leaked cross-document timing.
  Relayouts of amazon-sized pages hit fully; wikipedia-sized pages exceed
  the budget (Glyph is 80 bytes: a compact cached form would fit 2-3x more).
- ot fallbackMarkPosition (fonts without GPOS marks) looked up the
  outline extents of every base glyph, marks or not; it now looks them up
  at the first mark, and sfntFace caches outline bounds (glyphbounds.go).
  It was half of Shape in the amazon-search scenario.

## Scaled-image cache and FillRing (perf round, 2026-12-23)

- scalecache.go: when the MipCache also implements `ScaledCache` (the
  engine's per-document paint cache does), axis-aligned filtered
  `DrawImage*` calls keep the resampled device pixels, filled lazily per
  row (parallel stripes fill disjoint rows), keyed by source identity and
  pixel buffer, src/dst rects, CTM, filter, clamp and the painted span.
  Output is byte-identical (TestScaledCacheDifferential). Rotated/skewed
  draws, nearest filtering, windowed patterns, shadows and recording
  canvases are not cached. Entries over 16 MB are not cached.
- ring.go: `FillRing` (border rings): straight runs are computed
  analytically, corners rasterized; pixel-identical to the even-odd path
  fill when every side is at least one device pixel (even-odd area
  folding differs for thinner sides; FillRing is the exact one there).
  `rasterizer.render` now reuses its `active` scratch slice (it was
  allocated on every call). Corner rasterization (addLine/accumulate)
  is what is left of the border cost.

## Request from engine (compositor-thread scrolling, threadscroll agent, 2026-12-23)
- A detachable, immutable recording ("picture") of draw calls that can be replayed into any band from
  another goroutine after the recording canvas is gone (the deferred recording of BeginParallel/Flush
  is close; it would need to own its images/paths and be clipped per replay). engine/compositor.go would
  raster missing bands from the last commit's picture instead of showing white until the loop paints.

## Allocation (gcgap, 2026-12-23)

- Done: recording operation slices are pooled across recordings
  (recOpsPool, capped at 64K ops); filter.GaussianBlur takes its two
  uint16 work buffers from the u16 pool.
- Left (9 heavy perfbench scenarios, one run each): lazyMask.render
  allocates each chunk's coverage (0.5 GB; pooling needs the clip
  stack to release masks); PushLayerWith layer structs, image.RGBA
  headers and clipRegion (0.6 GB); getPix pool misses (0.45 GB: sync.Pool
  is emptied every two GC cycles and layers are often larger than what
  was pooled); syncMips.LoadScaled newScaled (0.45 GB);
  Canvas.Save stack growth (0.3 GB).
- Done (gcgap round 2): one recycling mechanism, internal/scratch
  (size-classed free lists that survive GC cycles, trimmed after cycles
  they sat unused, dropped by internal/gctune when the process goes
  quiet). getPix/putPix (layer and shadow pixels), the rasterizer's
  coverage accumulator (borrowed per render call: a canvas made for one
  band allocated its own), filter's uint16 blur rows and text run masks
  (Canvas.TempAlpha/ReleaseTemp: released at once in direct mode, after
  Flush ran the recorded operations otherwise, never for a vector sink)
  use it; replay canvases keep their Save stack in canvasScratch.
- Left: lazyMask chunk coverage (lives as long as the clip mask cache
  entry; returning chunks to pixPool needs an eviction hook);
  PushLayerWith layer structs and image headers; newScaled.

## Canvas rect fast paths (dogfood round 3, 2026-12-23)

- Done: ClearRect zeroes rows directly for whole-pixel rects under axis-aligned
  transforms with no clip or a rectangular one (clearRectFast); the Clear
  operator zeroes full-coverage runs (clearSpan); translucent solid fills
  composite two pixels per 64-bit step (srcOverSolidRun); full-coverage runs
  are found eight bytes at a time (run255). 1280×800: clearRect 41.7 → 0.3 ms,
  translucent fillRect 15.2 → 4.5 ms (lab Xeon).
- Left: translucent drawImage at 1:1 (srcOverSpan, per-pixel alpha) is still
  ~11 ms per 1280×800 on the same host; a 32-bit two-lane SWAR per pixel (no
  spread4/gather4) would roughly halve it.

## Note from engine compositor3 (2026-12-23)
- Added `(*Canvas).MipCache()` getter (gfx/mipcache.go, one line) so layout's isolated filter
  layers (layout/isolate.go) paint with the parent canvas's mip cache. Please keep it.

## From ytperf (video playback, 2026-12-24)
- Done in gfx (2026-12-25): added concurrency-safe `ClipCache` (`NewClipCache`,
  `Reset`) and `(*Canvas).SetClipCache`/`ClipCache()` (clip.go, canvas.go) so
  multiple canvases can share cached clips and lazy path clip masks. Engine
  wiring awaits reserved `engine/paintcache.go` / `engine/render.go`.

## Ideas from other engines (2026-12-26)

Merged from independent-engine studies (pure Go, no SIMD assembly, no
in-process GPU drivers, never execute TrueType bytecode). Gain figures
are study estimates to confirm with benchmarks before landing.

- **9-patch rounded-rect clip segmentation and shared clip cache**:
  Decompose axis-aligned rounded-rect clips into 9 segments so only the
  4 small corner rects rasterize alpha masks while the center and straight
  edge bands use unmasked rect clips, and add a per-document `SetClipCache`
  (like `SetMipCache`) so tile-band canvases reuse rounded clip masks
  across frames (`gfx/clip.go`, `lazyclip.go`, `canvas.go`,
  `engine/paintcache.go`; pairs with 9-patch box shadows in
  `layout/TODO.md`). Estimated gain: 8–11% CPU reduction on rounded-corner
  video/card repaint frames and major drop in `lazyMask` allocations
  (~0.5 GB in perfbench) (estimate). Effort: small–medium. Risk: low (fall
  back for non-axis-aligned transforms or overlapping radii; verify with
  `TestLazyClipMatchesEager`). Idea from: WebRender (Servo).

- **Pointer-free compact `text.Glyph` struct diet (80 B -> ~28–32 B)**:
  Move the 16-byte `Face` interface and `Size` off every `text.Glyph` to
  the enclosing run/segment and pack `X`, `Y`, `Advance`, `XOffset`,
  `YOffset` as `float32` plus `int32` `Cluster` and `uint32` `ID`
  (`gfx/text/shape.go`, `shapecache.go`, `layout/inline.go`,
  `layout/painttext.go`). Putting `[]Glyph` in Go `noscan` spans removes
  GC scanning and triples `shapeCache` capacity. Estimated gain: 2.5x–2.8x
  smaller glyph heap (~115 MB -> ~40 MB on 70k-element pages), 2.5x–3x
  higher `shapeCache` hit rate on Wikipedia, and 15–25% lower text-layout
  GC CPU (estimate). Effort: medium. Risk: low (verify `float32` accuracy
  against oracle tests; keep multi-face splitting and `aliased` sharing).
  Idea from: NetSurf (LibCSS), Blitz.

- **Compact opaque pixel storage (`RGB24` / `Gray8`) with opaque blitting**:
  Add a pure-Go `gfx.RGB24` (3 B/px) and native `*image.Gray` (1 B/px)
  source path alongside `*image.RGBA` for opaque images >= 64 KiB, using
  an opaque copy/resample path with zero alpha premultiplication or
  `srcOver` blending (`gfx/image.go`, `draw.go`, `mip.go`, and
  `engine/imagebudget.go`). Estimated gain: 25% less decoded-image RAM for
  opaque photos (75% for grayscale) and 5–15% faster image-heavy raster
  stripes (estimate). Effort: medium. Risk: low (benchmark 3-byte stride
  loads vs 4-byte aligned opaque RGBA for small icons before opting them
  in). Idea from: Dillo.
