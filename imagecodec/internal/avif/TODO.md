## av1/grain (film grain synthesis)

- Done: spec 7.18.3 complete (8/10/12-bit, 4:2:0/4:2:2/4:4:4/mono, overlap, chroma_scaling_from_luma,
  clip_to_restricted_range, MC_IDENTITY). Bit-exact with dav1d's C film grain on 40 cases (hashes in
  grain_test.go) and with a literal spec transcription on 300 random parameter sets plus FuzzApply.
- Speed: about 5.7 ms for a 1000x1000 4:2:0 frame with noise on all planes and overlap (one Zen3 core;
  the scalar per-sample kernel is about 1.5 ns). Possible later win: fuse the chroma averageLuma / merged /
  noise passes, or apply in place when the caller does not need the pre-grain frame.
- The dav1d comparison harness (C, compiled from dav1d sources) lives outside the repo; TestMatchesDav1d
  writes its inputs when GRAIN_DUMP_DIR is set, so the hashes can be regenerated with any build of dav1d's
  src/filmgrain_tmpl.c + src/fg_apply_tmpl.c.
- Core responsibilities (not done here): load_grain_params/update_grain (keep the new grain_seed),
  reset_grain_params when apply_grain is 0 or the frame is neither shown nor showable, and passing
  UpscaledWidth x FrameHeight. Apply rejects the 4:2:0 rule "num_cb_points and num_cr_points both zero
  or both non-zero" itself.

## av1/itx (dequantisation, inverse transforms, reconstruction)

- Done: spec 7.12.3 + 7.13 complete: DCT 4..64, ADST 4/8/16, flips, identity 4..32, lossless WHT,
  64-point zeroing, rectangular scaling, row/column clamps and shifts, quantizer matrices. Bit-exact with
  dav1d's C itx (src/itx_tmpl.c + src/itx_1d.c) on 2808 cases (every size x type dav1d implements, 8/10/12
  bit; hashes in itx/testdata/dav1d_golden.txt) and with a literal spec transcription (ref_test.go) on random
  inputs including arbitrary int32 coefficients; FuzzReconstruct compares the two.
- The butterfly networks are generated straight-line code (itx/gen.go -> transforms_gen.go, `go generate`),
  with variants for blocks whose trailing inputs are zero. The dav1d harness that produced the golden
  hashes is a scratch dev tool, not in the repo; genCase in golden_test.go documents the inputs.
- Speed (one Zen3 core, 8-bit): 4x4 ~190 ns, 8x8 dense ~0.7 us, 16x16 dense ~2.9 us, 32x32 dense ~12 us,
  32x32 with a few low-frequency coefficients ~5 us, DC-only 32x32 ~0.9 us. Possible later wins: a
  specialised 4x4/8x8 path (per-call overhead dominates small blocks), using eob plus the scan tables to
  bound the coefficient scan, and fusing the column transform with the frame add.
- Non-conformant combinations the spec leaves undefined (ADST wider than 16, identity of 64, lossless with
  a size other than TX_4X4) fall back to the DCT / the normal path; they never panic.

## av1/ipred (intra prediction)

- Done: spec 7.11.2 complete (edge preparation with the haveAbove/haveLeft defaults and maxX/maxY clamping,
  Paeth, recursive filter intra, directional with filter corner / edge filter strength / edge filter / upsample
  selection / upsample, DC in all four availability cases, smooth / smooth-V / smooth-H) and 7.11.5 CfL.
  Bit-exact with dav1d's C intra prediction (src/ipred_tmpl.c + src/ipred_prepare_tmpl.c) on 164k blocks:
  every mode x angle delta x transform size x 16 availability combinations x edge filter off/on with both
  filter types, filter intra modes, CfL 4:2:0/4:2:2/4:4:4, at 8, 10 and 12 bits (group hashes in
  ipred/testdata/golden.txt; the C harness is a scratch dev tool, golden_test.go documents the generator).
  Also checked against a literal spec transcription (ref_test.go) on random inputs incl. non-transform sizes,
  and FuzzPredict compares the two.
- Speed (one Zen3 core, 8-bit, 16x16): V 76 ns, DC 32x32 190 ns, smooth 360 ns, Paeth 570 ns, directional
  0.5-1.1 us (with edge filtering), filter intra 1.1 us, CfL 4:2:0 1.1 us. No allocations.
- The spec package lacks Sm_Weights_Tx_4x4 and Sm_Weights_Tx_8x8 (in 10.additional.tables.md they are
  written `Sm_Weights_Tx_4x4  [  4 ]`, with spaces before the bracket, which the generator seems to skip);
  ipred defines them locally under other names, so fixing the generator will not clash.
- Caller (core) responsibilities: compute FilterType with get_filter_type (7.11.2.8) and MaxX/MaxY per plane;
  predict from pre-loop-filter samples (CurrFrame before 7.14+, i.e. run the post filters after the whole
  frame is decoded); Predict writes the whole w x h block even past MaxX/MaxY, as the spec does, so planes
  need the padding the brief describes. A Predictor is not safe for concurrent use: one per tile worker.
  Predict returns without writing when parameters are invalid (mode/size/bit depth out of range, x > MaxX,
  haveLeft at x == 0, or any read/write outside buf); PredictCfL likewise, and it is a no-op for alpha == 0.

## av1 (core: OBUs, headers, entropy decoding, block syntax, reconstruction driver)

- Done: OBU parsing (low-overhead format, operating point 0 drop rules), sequence header (reduced still and
  full, profiles 0-2, 8/10/12-bit, 4:0:0/4:2:0/4:2:2/4:4:4), intra frame header (key and intra-only frames,
  superres, tiles uniform/explicit, quantizer + qmatrix, segmentation, delta q/lf, loop filter, CDEF, loop
  restoration, tx mode, film grain), tile groups, symbol decoder with CDF adaptation, all intra block syntax
  (partition, modes, angle deltas, CfL, palette with cache and color maps, filter intra, intra block copy with
  find_mv_stack/assign_mv/is_mv_valid and bilinear chroma, var-tx, tx types and sets, coefficients),
  reconstruction driver, then post (loop filter, CDEF, superres, LR) and grain. Bit-exact with libdav1d on all
  134 OBU vectors in imagecodec/testdata/avif/obu (libaom, rav1e, SVT-AV1 streams; see vectors.tsv; the two
  1000x1000 benchmark streams are checked by SHA-256); the symbol decoder is checked against a literal transcription of spec 8.2.
- Still images (Decode, the AVIF entry point) are unchanged: one frame per call, inter frames rejected
  (ErrUnsupported), show_existing_frame only of the frame just decoded, more than one frame before the
  first shown frame unsupported, Annex B / length-delimited streams unsupported, operating point 0 only.
- Video (VideoDecoder, video.go; exported through imagecodec/av1video and media/codec/video/av1): full
  AV1 decoding, profiles 0-2, 8/10/12-bit, all chroma formats. Temporal units with any number of frames
  (bounded to 16 per call), hidden frames, show_existing_frame (key frame reload included), repeated or
  changed sequence headers, redundant frame headers, operating point 0 with the drop rules (with several
  spatial layers only the last shown frame of a TU is output, as libaom/dav1d do). Full uncompressed
  header (header.go): frame refs short signaling, frame size with refs, superres, scaled references
  (2x down / 16x up checked), interpolation filter, motion modes, ref frame mvs, reference select, skip
  mode, warped and global motion (PrevGmParams), film grain update/load, frame ids, error resilient /
  primary_ref_frame loading (CDFs, loop filter deltas, segmentation params and map), reference update
  7.20 / loading 7.21 into 8 refcounted slots (vframe.go). Inter block syntax (inter.go) with all CDF
  contexts, MV prediction 7.9/7.10.2-4 and motion field storage 7.19 (mvpred.go), prediction driver
  (predict.go: rounding, MV scaling, warp selection, OBMC, wedge/diffwtd/distance/average compound,
  inter-intra, sub-8x8 chroma) over package mc (owned by the MC agent).
- Video conformance: bit-exact (per-frame MD5) on all 240 libaom IVF test vectors (av1-1-b8-*, b10-*,
  incl. film grain, SVC L1T2/L2T1/L2T2, mfmv, cdfupdate, intra-only/intrabc, all sizes), on 24
  self-made clips covering libaom cpu-used 0/1 (OBMC, warped, global motion, wedge, inter-intra, dual
  filter), 2x2 tiles, 10/12-bit, 4:4:4, 4:2:2, superres, random resize (scaled references), error
  resilient, lossless, aq/delta q, 128x128 SB, screen content (palette/intrabc), film grain, odd sizes,
  SVT-AV1 and rav1e streams, and on the three bench clips (720p/1080p 8-bit, 1080p 10-bit), all against
  libdav1d's framemd5. Tests: TestVideoConformance reads $AV1_VECTORS (dir of .ivf + libaom-style .md5,
  names starting with av1-), AV1_VECTOR filters; the oracle md5 files come from
  `ffmpeg -c:v libdav1d -i X -noautoscale -fps_mode passthrough -f framemd5 -` (scratch scripts, not in the
  repo).
- Threading (VideoOptions.Threads > 1, pipeline.go; design 2026-12-23): within a frame, entropy
  decoding and reconstruction are split. Parsing (symbol decoder, CDF adaptation, mode info, MV
  prediction, coefficients) never reads reconstructed samples, so each tile's parse runs ahead and
  records per superblock row a compact block list (blockRec: modes, refs, warp params, palette
  colors/maps; MVs stay in the frame mode-info arrays) and the nonzero coefficients (packed
  eob/txType header + value<<10|pos); reconstruction (intra/inter prediction, inverse transforms)
  replays them. Recon of SB (r, c) waits for parse of row r past c and recon of row r-1 past c+1
  (intra above-right reaches at most 64 samples into the next 64/128 SB; inter/OBMC read only
  references and parsed mode info), i.e. a wavefront per tile. Tasks (per tile: one parse, one recon
  per SB row; per 64-row band: loop filter V/H per plane, CDEF directions, CDEF per plane; per LR
  stripe and plane: restoration) go into one list in priority order with ready-predicates; idle
  workers take the first ready task and only recon tasks block (on tasks already started), so it
  cannot deadlock (a stall would be reported as an error). The post filters run as band tasks behind
  recon through post.Rows (see av1/post), so a frame finishes almost as soon as its last SB row is
  reconstructed. Exceptions: frames with allow_intrabc (intrabc reads the current frame) keep the
  interleaved mode with tile parallelism; superres frames and frames split over several tile groups
  run the whole-frame post.Apply (row-parallel, post/parallel.go). The motion field projection
  (7.9.2) runs in parallel over 8-row bands (MAX_OFFSET_HEIGHT is 0, so bands are independent).
  Workers are goroutines of the Decode call, all joined before it returns: no goroutine outlives a
  call, nothing to leak on Close; Stop and errors abort through the scheduler. Race-checked (-race on
  a 19-vector subset at threads 2/3/8 and the 720p bench clip at 8).
- Frame-level threading: decided against for now. It needs per-row progress tracking on reference
  frames and either adds output delay (frames decoded ahead) or breaks the synchronous Decode
  contract; the intra-frame pipeline already reaches the target (1080p30 > 60 fps on 8 threads) with
  zero added delay, so Decode stays synchronous and Flush has nothing extra to return. Revisit for 4K
  or single-tile high-bitrate streams, where one tile's parse becomes the critical path (~6 ms per
  1080p tile per frame here).
- Video speed notes (single thread, 1080p 8-bit bench clip, 2026-12-23 profile): inter prediction
  ~51% (mc horizontal 4-lane kernel ~14%, packed vertical ~9%, compound Average ~6%, warp ~6%), post
  filters ~23% (loop filter ~11%, CDEF ~12%), residual/itx ~9%, mode info parse ~7%, coefficients +
  symbol decoder ~5%. Frame arrays, post-filter buffers and frame buffers are recycled between frames.
- Video fps (BenchmarkVideoDecode, $AV1_BENCH; park_joy 150 frames, libaom cpu-used 6, 2x1 tiles,
  ~2.4 Mb/s; lab host with 16 threads), threads 1/4/8:
  before the pipeline (1-min load 4-9): 1080p 8-bit 16.6/27.1/27.8, 1080p 10-bit 17.9/31.7/31.4,
  720p 8-bit 28.3/46.6/48.2;
  with the pipeline (load 6-7): 1080p 8-bit 17.4/53.7/70.9, 1080p 10-bit 16.5/52.6/71.6, 720p 8-bit
  31.0/93.0/106.9. At 8 threads ~15% of worker time is idle (wavefront ramp-up/down at frame
  boundaries); the per-tile parse spans ~55% of the frame time.
- Possible later work for video: overlapping the next frame's parse with the current frame's
  reconstruction tail (needs per-row reference progress), faster single-thread kernels (see av1/mc and
  av1/post), Annex B input, operating point selection / output of all layers.
- Truncated input: a frame whose OBUs/tile sizes run past the data is never returned (ErrTruncated). A tile
  whose symbol decoder reads more than 16 bits past its data (conformance allows none, 8.2.4) also fails as
  truncated; this stops garbage/zero-padded tiles early (a 64-byte 4096x4096 frame fails in ~50 ms instead
  of decoding 16 Mpx of padding).
- Resource bounds: frame size checked against Limits (CheckDims) before any allocation; all per-frame arrays
  are O(MiRows*MiCols); work per frame is O(pixels) (coefficient golomb lengths capped, eob bounded by scan).
  Intra-heavy lossless content costs ~60-130 ns/pixel, so the pixel limits are the real time bound.
- Speed (one Zen3 core, lab): 1000x1000 4:2:0 photo 21 ms (libaom cpu-used 6, 22 KB), 28 ms (crf 18, 47 KB),
  50 ms (SVT-AV1, CDEF-heavy: CDEF is ~40% of the profile). Possible later wins: tile-parallel decoding,
  post filters per superblock row while hot in cache, a faster CDEF kernel, 8-bit sample planes.
- Test hooks: AV1_VECTOR=name filters TestOBUVectors; AV1_EXT_FILE=x.obu (with x.yuv) and AV1_BENCH_FILE run
  out-of-tree conformance/benchmark files; FuzzAV1 seeds from the OBU vectors.
- spec/tables_gen.go is generated by spec/gentables.py from the spec markdown (see spec/doc.go).

## avif (container, item graph, color conversion, integration)

- Done: ftyp/meta/hdlr/pitm/iloc (v0-2, sizes 0/4/8, construction methods 0 and 1, multi-extent items)/
  iinf+infe (v2/v3)/iref (v0/v1, multiple targets)/iprp (ipco, several ipma, 7/15-bit indices, essential
  bit)/idat; properties ispe, pixi, av1C, colr (nclx; ICC noted but not applied), irot, imir, clap, auxC
  (both alpha URNs), lsel, a1op, a1lx, with libavif's essential-flag rules (clap/irot/imir/lsel/a1op must
  be essential, a1lx must not); grids (MIAF rules as libavif: tiles >= 64x64, even sizes with subsampled
  chroma, exact cover with overhang, no tile listed twice), alpha items (incl. libavif's implicit alpha
  grid made of per-tile alpha items), 'prem' (un-premultiplied into NRGBA), irot then imir.
- Source selection as libavif's AVIF_DECODER_SOURCE_AUTO: major brand 'avis' -> tracks, 'avif' -> primary
  item, otherwise tracks if any; the other source is used when the preferred one is missing. Tracks: the
  color track is the first av01 track with a track_ID and samples that is not an 'auxl' of another; the
  alpha track is an av01 track with tref 'auxl' to it and an alpha auxi (or none); tref 'prem' supported.
  Sample 0 of each is decoded; as libavif does with a known file size, a sequence whose later samples run
  past the end of the file is refused (ErrTruncated), and a truncated 'avis' file without its moov is
  ErrTruncated.
- clap is parsed and the crop is implemented and tested, but disabled (var applyClap) because Chromium
  ignores clap (its PNGs of the mk_clap_* vectors are uncropped). Enable it if browsers start cropping.
- Alpha samples are used as full range whatever their AV1 color_range flag: Chromium 156 shows the
  limited-range alpha track of libavif/animated_alpha_sample_without_shown_frame.avif unscaled (libavif
  itself would expand it).
- Matches Chromium screenshots within 2-3 levels on every vector and libavif test file Chromium decodes
  (TestVectorsEndToEnd with the real AV1 decoder; TestVectorsColorConversion with the .yuv.gz references
  standing in for the decoder). Files whose nclx has a non-sRGB transfer or primaries are compared loosely
  (Chromium colour-manages them, e.g. BT.709 transfer: up to 6 levels), PQ/HLG not at all.
- Color: bilinear 4:2:0/4:2:2 chroma upsampling with libavif's 9/3/3/1 weights (chroma_sample_position is
  ignored, as libavif and libyuv do); Options.NoFancyUpsampling gives nearest. Fixed-point (20 fractional
  bits) vs libavif's float math: within 1 level; vs Chromium (libyuv) within 2-3. ~6.6 ms for 1000x1000
  4:2:0 8-bit on one Zen3 core (12 ms 10-bit with premultiplied alpha). Matrices 0 (GBR), 1, 4, 5/6, 7,
  8 (YCgCo), 9/10; everything else (including 2 = unspecified, 12/13 chromaticity-derived, 14 ICtCp,
  YCgCo-R) falls back to BT.601 like libavif's table. MC 12 could be computed from the primaries (libavif
  does); not done.
- No colour management: ICC profiles, transfer functions (PQ/HLG, BT.709) and primaries are ignored (as
  for the other formats). HDR images therefore look washed out / dim compared with a colour-managed
  browser.
- Lenient where libavif/Chromium refuse: alpha items or tracks whose declared size differs from the color
  image, or that carry unsupported essential properties, are ignored (image shown opaque); a grid where
  only some tiles have alpha is opaque; pixi is not checked against the decoded frames. An alpha item
  without ispe whose decoded frame is smaller than the color image is an error.
- Not done: animation (DecodeAll returns one frame; needs the full sample tables, inter-frame decoding in
  av1 and timing); gain maps (tmap: base image shown, as Chromium without HDR does); 'iovl' overlays and
  'sato' sample transforms (ErrUnsupported); construction method 2; external data references; layered
  images: lsel layer 0 / all layers decode the first shown frame (layer 0, i.e. the lowest quality of a
  progressive a1lx image), which needs an av1.Options field to select the operating point / output all
  layers (request for the core); lsel > 0 is ErrUnsupported; a1op is ignored.
- Chromium differences seen: Chromium (its libavif) rejects color_grid_alpha_grid_shared_tiles.avif,
  which current libavif and we decode. trunc_mk_still_idat_635/642 decode here (the image data is
  complete; the manifest's own note says Chromium shows them at 128x96) although the manifest expects an
  error; imagecodec's TestAVIFVectors tolerates trunc_* rows that decode.
- netload/mime.go has no AVIF entry: the MIME Sniffing Standard's image table has none (imagecodec sniffs
  the ftyp brands itself).

## test vectors (imagecodec/testdata/avif, agent vectors)

- Layout, reference formats and licences: imagecodec/testdata/avif/README.md; every file is listed in
  vectors.tsv. The generator scripts are scratch dev tools outside the repo (ffmpeg/libaom/SVT-AV1/rav1e
  encodes, a hand-written ISOBMFF writer for the mk_* files, Chromium for the PNGs); the exact commands are
  in the manifest's last column.
- Not covered: delta_lf_multi=1 (no available encoder sets it), large_scale_tile, inter-frame OBU streams
  (only inside the animated AVIFs ff_k23_anim_5f.avif and libavif/colors-animated-*.avif), intrabc at
  12 bits.
- Filter intra use cannot be proven from outside (disabling it changes a sequence header flag, which
  changes the bitstream whatever the encoder chose); k23_128_filterintra has enable_filter_intra=1 and was
  encoded at a quality where libaom normally picks it.
- Chromium ignores clap, so PNGs of clap files are uncropped; the manifest gives the spec crop rectangle.
  PNGs are Chromium's float16-canvas readback rounded to 8 bits; container tests should allow a few levels
  of YUV to RGB difference.
- Large references are hash-only (sha256 of the raw planes in the references column): the 1000x1000
  benchmark streams and libavif's kodim23/cosmos files. Bigger benchmark inputs (1000x1000 10-bit,
  2000x1500 with 2 tile columns, AVIF copies) live in the scratch dir, with references and SHA256SUMS.
- Go only reads fuzz corpora from the fuzz test's own package directory: the seeds in
  imagecodec/testdata/fuzz/FuzzAV1 and FuzzAVIF (single []byte values) are picked up only by a FuzzAV1 or
  FuzzAVIF defined in package imagecodec. The existing fuzzers in av1/ and avif/ already add the vector
  files as seeds themselves.
- Leftover empty (0-byte) files in imagecodec/testdata/avif are generator leftovers (stray *.raw, PNGs
  of files Chromium could not render, and two oversize references now given as hashes); delete them with
  `find imagecodec/testdata/avif -size 0 -delete` (the generating agent may not delete files).

## av1/post (loop filter, CDEF, superres upscaling, loop restoration)

- Done: spec 7.14 (all filter sizes, delta LF single/multi, segmentation and ref/mode deltas), 7.15 (CDEF
  directions, pri/sec filtering, 64x64 skip rules, CdefAvailable edges), 7.16 (superres with saved LR lines
  upscaled too) and 7.17 (Wiener and self-guided, 64-row stripes offset by 8 rows, deblocked rows above and
  below each stripe, UpscaledCurrFrame vs UpscaledCdefFrame), 8/10/12-bit, 4:2:0/4:2:2/4:4:4/mono. Checked
  against a literal whole-frame spec transcription (ref_test.go) on random frames and against dav1d's C
  kernels (loopfilter, cdef, cdef_dir, wiener, sgr, resize; hashes in dav1d_golden_test.go). Corrupt
  per-block values never panic (TestCorruptInputsDoNotPanic, FuzzApply: 1.8M execs clean).
- Speed (one Zen3 core, 1024x1024 4:2:0, all tools on): LF 4.4 ms, CDEF 21 ms, Wiener 10 ms, self-guided
  28 ms, superres 7 ms. Possible later wins: CDEF kernel (filterBlock ~1 us per 8x8 with both strengths),
  8-bit sample planes, per-superblock-row filtering while hot in cache.
- The CDEF constrain() tables are cached per (strength, shift); at 12-bit the worst case is about 4 MB per
  frame (all 32 strength/damping pairs used), freed with the frame.
- The dav1d harness that produced the golden hashes is a scratch dev tool (not in the repo); genCase-style
  generators in dav1d_test.go document the inputs. dav1d's LR kernels skip the bottom context rows for
  stripes shorter than 8 or odd heights, so those generated cases are restricted to what decode can produce.
- Band pipeline (rows.go, 2026-12-23): post.Rows runs the same filters per 64-luma-row band so the
  core can schedule them right behind reconstruction: LoopFilterV(b, p) once bands b and b+1 are
  reconstructed, LoopFilterH(b, p) after V of bands b-1 and b (it also saves the CDEF boundary snapshot
  of band b and the LR lines of stripe boundary b+1, which later stages need unfiltered),
  CdefDirections(b) after luma H of bands b and b+1, Cdef(b, p) after that and H of bands b, b+1 in
  plane p, Restore(s, p) after Cdef of bands s-1 and s. Results equal Apply exactly
  (TestRowsMatchApply: random topological orders, serial and concurrent). Superres frames are
  rejected (whole-frame Apply). The loop filter skips the columns inside a transform block (no edge
  there) instead of testing each 4x4 position.
- Spec package: SUPERRES_SCALE_MASK is defined locally in post.go (missing from av1/spec).
- Hostile-input bounds (2026-12-23): one frame per Decode (a second frame
  header or a temporal delimiter inside a frame is an error, so repeated
  headers cannot allocate a frame each); a sequence header inside a frame
  must repeat the active one; tile sizes are checked in 64-bit before int
  conversion (32-bit hosts); item references are indexed by map (refsOut,
  refsIn, refSet), iref boxes capped separately (maxRefBoxes); av1C is
  checked against the sequence header before decoding. WorkingSet gives
  the peak decode memory (measured peaks: 18-20 B/px for grids with
  alpha, ~1.7 KiB per row for 1-px-wide 4:4:4 12-bit); still open is
  reducing it (8-bit sample planes, less padding for narrow frames,
  decoding grid tiles straight into the canvas).

## av1/mc (inter prediction sample processes, spec 7.11.3)

- Done, bit-exact with the spec and with dav1d's C code (all functions of mc.go):
  BlockInter / BlockInterPixels (7.11.3.4: 8-tap regular/smooth/sharp, bilinear, the 4-tap variants for
  w/h <= 4, scaled positions and steps, edge clamping), SetupShear (7.11.3.6), BlockWarp (7.11.3.5),
  WarpEstimation (7.11.3.8), ObmcMask + OverlapBlend (7.11.3.10), WedgeMask / WedgeSign (7.11.3.11),
  DifferenceWeightMask (7.11.3.12), IntraModeVariantMask (7.11.3.13), MaskBlendCompound /
  MaskBlendInterIntra (7.11.3.14), Round / Average / DistWeighted (7.11.3.1).
- Added (stub signatures could not express the spec):
  - MaskBlendInterIntraSub: wedge inter-intra on chroma uses the luma-resolution wedge mask subsampled
    like the compound case (7.11.3.14, interintra with wedge_interintra = 1); MaskBlendInterIntra assumes
    a plane-resolution mask (right for the smooth II masks and for luma).
  - BlockWarpPixels: BlockWarp + non-compound rounding to pixels (the single-reference warp fast path).
- Notes for av1core:
  - WedgeMask(bsize, wedge_sign, wedgeIndex) is the spec's mask: pass wedge_sign directly (0 for wedge
    inter-intra). Do not XOR with WedgeSign: the table already folds each wedge's flipSign in. WedgeSign
    only reports that flipSign (the stub comment suggested an XOR; mc.go's comments now say so).
  - WarpEstimation's valid is LocalValid (det != 0) only; run SetupShear on the result (7.11.3.1 step 3).
    It also returns invalid for more than 8 candidates or candidates more than 2^14 (1/8 units) from the
    block centre, which find_warp_samples never produces.
  - BlockWarp ignores bd and writes the full 8x8 block (warped blocks are multiples of 8).
  - Accepted ranges (anything else writes nothing): w, h 1..128, xStep/yStep 1..2048, round0 0..14,
    round1 0..20, postRound 0..20, bd 1..16, LastX/LastY < 2^20, plane and destination fully inside their
    slices. Reference samples must be < 2^bd (the in-bounds integer-MV path copies samples unclamped, as
    the spec's rounding is then the identity).
  - MaskBlendCompound treats subX = 0, subY = 1 like the spec's else branch (2x2 average), as the spec
    does; 4:4:0 does not occur in AV1.
- Tests: ref_test.go is a literal transcription of the spec pseudo-code; mc_test.go compares every function
  with it on random inputs (bit depths 8/10/12, compound and not, scaled steps, sizes up to 128, positions
  far outside the plane), checks that nothing outside the block is written, that hostile arguments never
  panic and that calls do not allocate. golden_test.go reproduces 25 groups of cases (put / scaled put /
  avg / w_avg / mask / w_mask / OBMC / inter-intra / wedge / warp at 8/10/12 bit, plus 3000 affine
  estimations) whose final pixels match dav1d's C code (hashes in mc/testdata/dav1d_golden.txt). The dav1d
  harness is a scratch dev tool built from dav1d's mc_tmpl.c, warpmv.c, wedge.c and tables.c, not in the
  repo; set MC_DUMP_DIR to make TestMatchesDav1d write its inputs. FuzzBlockInter, FuzzBlockWarp,
  FuzzWarpEstimation and FuzzMaskBlend compare with the reference too.
- mc.Plane.BitDepth (optional hint, set by refPlane in predict.go): 8 enables the four-lane horizontal
  kernels in BlockInter (compound and masked predictions); BlockInterPixels infers it from bd. Without it
  everything stays bit-exact, just slower.
- Speed: kernels are generated (mc/gen.go -> kernels_gen.go, `go generate`); two outputs per 64-bit
  multiply (two 32-bit lanes in one int64), and for 8-bit samples four outputs per multiply in the
  horizontal stage (AV1 taps are all even, so halved taps keep each sum in 16 bits); the 2D intermediate
  kept packed and filtered vertically in one flat loop, filter taps that are zero for every phase skipped
  (6-tap regular/smooth, 2-tap bilinear), the whole block filtered in place when the reference area is
  inside the plane, phase-0 horizontal stages as shifts, stack scratch only. BlockWarp does two taps per
  multiply (tap pairs packed as one int64, the dot product read from the middle 32 bits), reads the
  reference in place and packs the intermediate rows in place.
  Speed on one Zen3 core (8-bit, ns per call): BlockInterPixels 8x8 int/h/v/hv 55/167/265/349, 16x16
  85/531/818/1108, 64x64 351/7.5k/10.9k/14.6k; compound 8x8 hv+hv+Average 760, 64x64 31.7k; Average
  8x8/64x64 100/5.1k; MaskBlendCompound 8x8 luma 139, 4:2:0 249; BlockWarp 8x8 765; WarpEstimation 75.
  Single-thread decode of the bench clips, same core code with the old and the new mc: 1080p30 8-bit
  14.4 -> 16.8 fps, 10-bit 14.7 -> 15.5 fps, 720p30 8-bit 24.8 -> 30.8 fps.
  Possible later wins: three 21-bit lanes for 10/12-bit horizontal filtering and for the 8-bit vertical
  stage, fusing the compound average into the second prediction's vertical pass, a dedicated scaled
  kernel (now one 8-tap sum per sample), caching SetupShear across the 8x8 blocks of one warped block.
  Share of a single-thread 1080p 8-bit bench decode (2026-12-23, after the core's threading work):
  hQb6 13.9%, vQI6 9.4%, Average 5.5%, warp (warpH + filter) 6.3%, hIb6/hQ6/vQP6 ~2.5% each, hQcopy
  1.8%. With 8 threads the core is CPU-bound (~85% busy), so these kernels are now the main lever for
  more multi-thread headroom too.

## Header-only AV1 parser for hardware decoders (vaapivp9, 2026-12-24)

- av1/syntax.go (added by vaapivp9, additive; the AVIF and software video
  paths do not use it) exports `HeaderParser`: the VideoDecoder's own OBU
  walk, sequence header and uncompressed_header() parsers without tile
  decoding, with the reference update process on placeholder slots, plus
  `ApplyFilmGrain` (the grain package's synthesis on external planes).
  Re-exported as aliases by imagecodec/av1video/syntax.go for
  media/codec/video/hw and platform/vaapi. Its Parse mirrors
  VideoDecoder.Decode's OBU loop and finishFrame's reference update: av1
  owners, keep the two in step when they change (TestHeaderParserMatchesDecoder
  runs both on the media clips and, with $AV1_VECTORS, the libaom vectors).
