# imagecodec — known gaps and follow-ups

All decoders are from scratch (no image/png, image/jpeg, image/gif,
x/image/webp, x/image/bmp). Stdlib encoders/decoders appear only in
`_test.go` files as oracles.

## Cross-package notes (for gfx)

- `gfx.DecodeImage` (ARCHITECTURE.md) should become a thin wrapper over
  `imagecodec.Decode` / `DecodeAll` / `DecodeConfig`. The contract text in
  ARCHITECTURE.md still says "via stdlib/x/image"; whoever owns that file
  should update it.
- 16-bit PNGs decode to `*image.Gray16` / `*image.RGBA64` /
  `*image.NRGBA64` (exact). If gfx wants 8-bit only, convert in the
  wrapper (or ask for an option here).
- `Orientation(data)` exposes EXIF orientation (JPEG APP1, WebP EXIF, PNG
  eXIf); nothing is rotated. Layout/gfx must apply it for
  `image-orientation: from-image` (the CSS default).
- Animation delays are reported raw. Browsers clamp tiny GIF delays
  (<= 10 ms -> 100 ms); that policy belongs to the player.

## PNG
- Truncated interlaced images are displayed progressively (completed
  passes replicated into blocks, partial pass rows drawn on top); a
  truncation inside pass 1 leaves undecoded pixels transparent.
- Adler-32 mismatches are ignored unless `Options.StrictCRC`.
- gAMA/cHRM/iCCP/sRGB are not applied (no color management).
- Out-of-range palette indices decode as opaque black (libpng behaviour).

## JPEG
- Arithmetic coding, 12-bit precision, lossless and hierarchical modes:
  `ErrUnsupported`.
- Missing Huffman tables are an error (no default MJPEG tables).
- No DNL marker support (height 0 in SOF is rejected).
- CMYK without an Adobe APP14 marker is assumed inverted (Skia behaviour).
- No ICC handling (CMYK conversion is the naive formula).
- Progressive decoding keeps the full coefficient buffer in memory.

- Sequential JPEGs with one component per scan (non-interleaved color) are
  covered only through shared code paths; no dedicated vector.
- Decoding work is capped at 16 full-image passes for progressive files and
  2 for sequential ones (each block is charged at least 8 coefficient
  visits); files that exceed it stop with ErrLimit and a partial image.
- A scan whose entropy-coded data ends at a marker before all MCUs are
  decoded is ended there (with restart intervals: skipped up to the next
  restart marker actually present), as libjpeg does; the missing blocks stay
  untouched (gray for sequential files). No error is reported for this.

## GIF
- Frames without any color table are a format error (some browsers paint
  them black).
- LZW errors end the current frame silently (lenient, like browsers);
  only budget/limit violations are reported.
- The canvas is enlarged to contain the first frame if the logical screen
  is smaller (Chrome behaviour); later frames are clipped.

## WebP
- Loop-filter mode/ref deltas follow libwebp but no test vector exercises
  them (libwebp's encoder never emits them).
- Animation starts from a transparent canvas and disposes to transparent;
  the ANIM background color is ignored (as browsers do).
- A frame outside the canvas, or a VP8X still whose bitstream size differs
  from the canvas, is ErrFormat.
- Truncation inside the first lossy partition, inside VP8L headers, or
  before the image chunk yields ErrTruncated with no partial image.
- Animated frames composite in premultiplied space: up to 2 levels of
  difference from libwebp on translucent blended pixels.
- No dithering, no SIMD. 2000x2000: lossy ~170 ms, lossless ~230 ms.
- vp8/tables.go holds the RFC 6386 constant tables (transcribed; same
  values as golang.org/x/image/vp8, which is not imported).

## BMP / ICO
- BI_JPEG / BI_PNG embedded BMPs, OS/2 Huffman 1D and RLE24: `ErrUnsupported`.
- Color profiles in V5 headers are ignored.
- ICO selection uses directory sizes (largest area, then depth); the
  directory's 8-bit size fields can lie; we fall back to other entries if
  decoding the preferred one fails.
- CUR hotspots are not exposed.
- Fallback attempts stop once the entries tried so far add up to
  `Limits.MaxPixels` decoded pixels (entries may alias one payload).

## AVIF
- Container, grids, alpha, transforms and YUV->RGB in internal/avif; the
  AV1 decoder in internal/avif/av1. Details and open items:
  internal/avif/TODO.md.
- Animated AVIF is decoded as a still: the first frame of the image
  sequence track (with its alpha track) or the primary item, chosen by
  the major brand as libavif/Chromium do; `DecodeAll` returns one frame.
  No partial images: any error (truncation included) yields no image.
- TestCorpus fails on 0-byte PNGs in testdata/avif (generator leftovers
  of the vectors agent, listed in internal/avif/TODO.md); they need
  deleting, which agents may not do.
- irot/imir are applied by the decoder; `Orientation` reports 1.
- No colour management (ICC, PQ/HLG transfer, wide-gamut primaries).

## General
- `Limits.MaxTotalFramePixels` is enforced by `DecodeAll` for still images
  too (a one-frame result larger than the limit is ErrLimit); `Decode` of
  an animated file is not subject to it.
- Security review notes (review_test.go files): the default limits allow a
  sub-kilobyte file to allocate a full 64M-pixel canvas (up to ~1 GiB
  transiently for 16-bit PNG, progressive JPEG or VP8L); callers decoding
  many images concurrently may want lower limits. Inflate of streams made
  of empty dynamic blocks runs at ~2.5 MB/s of input (linear; see
  BenchmarkEmptyDynamicBlocks).
- `DecodeConfig` reads incrementally (4 KiB doubling) and re-parses each
  time; total work is O(n) but a format that needs data far into the file
  (JPEG after a large APP segment, ICO entry at the end) reads that far.
- No streaming/incremental pixel decoding API (input is buffered fully up
  to `Limits.MaxInputBytes`); partial images are produced from whatever
  prefix is available.
- `DecodeInfo` reports `WorkingBytes`, the decoder's peak working memory
  estimate (AVIF: padded 16-bit planes, superres/grain copies, grid and
  alpha canvases, conversions; other formats: a plain 2x-output
  estimate). Only AVIF is modelled precisely; JPEG progressive
  coefficient buffers and WebP lossless transforms use the generic
  estimate. `Options.Stop` is polled by AVIF/AV1 only (per superblock row
  and between post-filter stages); other decoders run to the end.

## Requests from media/codec/video (camera MJPEG capture)

`video.ConvertToI420` decodes `PixMJPEG` webcam frames with
`imagecodec.DecodeBytes` (limits = the declared frame size). Two gaps:

- **Default Huffman tables.** UVC webcams send MJPEG frames without DHT
  segments (the AVI1 convention: decoders assume the standard tables of
  ITU-T T.81 Annex K.3). Our decoder rejects them ("jpeg: missing DC
  Huffman table 0"). media/codec/video works around this today by
  inserting the Annex K tables before SOS (`withDefaultDHT` in convert.go);
  native support would remove that copy.
  Request: when a scan references a table that was never defined, install
  the Annex K luminance/chrominance DC/AC tables (as libjpeg's
  jpeg_std_huff_tables / FFmpeg's mjpeg decoder do), at least for baseline
  frames.
- **Decode into YCbCr.** The decoder always converts to RGBA (fancy
  upsampling + YCbCr->RGB), and the video path converts straight back to
  limited-range I420: ~10 ms per 720p frame on a lab Zen3 core, about
  5 MB and 8000 allocations a frame. Request: an entry point that returns
  the planar component data without colour conversion, e.g.
  `DecodeYCbCr(data []byte, o Options) (*image.YCbCr, error)` for
  YCbCr JPEGs (4:4:4 / 4:2:2 / 4:2:0 / 4:4:0 / 4:1:1, Rect at (0,0),
  `ErrUnsupported` for CMYK/RGB/grayscale is fine), ideally decoding into a
  caller-provided image when its planes are big enough so steady-state
  capture allocates nothing. `video.convertImage` already handles
  `*image.YCbCr` (full-range to limited-range mapping, 2x2 chroma
  averaging per subsampling ratio) and `*image.Gray`.

## AVIF decode throughput (dogfix3 shopping stalls, 2026-12-23)
- Not a main-loop stall (decodes run in engine's off-loop decodeAfter
  workers), but av1.Decode is the largest non-JS CPU cost on image-heavy
  shops: IKEA results ~3.2-3.4 s of 13.5 s CPU (23-25%), Decathlon 9.0 s
  of 34 s (26%). It competes with the main thread on small machines and
  delays images. Worth profiling avif/av1 (decodePixels) for hot loops.
- Done (styleperf3, 2026-12-23), all bit-exact (pixel hashes of the 185
  AVIFs of the ikea/decathlon perfbench archives unchanged; IKEA's are
  10-bit 4:4:4, Decathlon's 8-bit 4:2:0):
  - Still-decode buffer pool (av1 stillBufs via sync.Pool): planes, mode
    info arrays and post-filter caches (CDEF LUTs etc.) are reused across
    Decode calls; avif returns them (Frame.Release) after the RGBA
    conversion / grid tile copy. Planes are cleared on reuse (no data from
    an earlier image can leak); entries over 24M samples are not pooled.
  - CDEF: filterInner for blocks off the frame border views each tap row
    as *[8]int16 (no per-tap bounds checks; band buffer keeps 8 samples of
    slack).
  - Coefficients: padded level buffer (tileState.levels) for the base/br
    contexts (no range tests), unrolled symbol4 for the 4-symbol CDFs,
    bool() for signs/golomb bits; coeffs records the non-zero row/column
    bound and itx.ReconstructNZ scans only that region. The column
    transform adds straight into the frame (no residual pass).
  - Loop filter: masks/flatness as maxima (fewer unpredictable branches),
    wide filters as running sums.
  - YUV->RGBA: fused rows for opaque 4:2:0/4:2:2 (chroma terms multiplied
    once per chroma sample) and 4:4:4, table clamp, 32-bit stores.
  - Numbers (one Zen3 core, whole corpus, decode + RGBA as engine does):
    5.19 s -> 4.66 s (-10%), allocations 1410 -> 600 MB per pass (-57%;
    IKEA 748 -> 256 MB). Perfbench ikea (instrumented run, all steps):
    image_decode 1241 -> 1058 ms (-15%).
- Remaining profile (per corpus pass): CDEF filter ~14% (12 LUT taps +
  min/max per sample; SWAR does not pay off without SIMD), coefficient +
  symbol decoding ~17%, itx ~11%, loop filter ~10%, YUV->RGBA ~10% (big
  flat images: up to 35%), self-guided LR ~7%, CDEF direction ~5%. Ideas
  left: CDEF chroma 4x4 blocks pay 12 view setups per 4-sample row; a
  vertical-linearity trick for 4:2:0 conversion (multiply chroma rows once,
  not per output row); per-4-sample loop filter kernels with array views.
  Intra-image threading (the VideoDecoder pipeline) is not used for stills:
  engine already decodes up to GOMAXPROCS images at once, so it would add
  CPU without cutting total work.
- Alpha AVIFs come out as *image.NRGBA and engine converts them to RGBA
  (gfx.ToRGBA): one extra full-size copy. A premultiplied output option
  would save it (engine/gfx decision).
- BMP alpha: an image with an explicit alpha mask (V4/V5 header,
  BI_ALPHABITFIELDS, 56-byte BI_BITFIELDS) whose alpha is all zero is
  shown opaque (as Firefox). Chromium 156 shows it fully transparent
  (checked with canvas getImageData); kept opaque on purpose, revisit if
  strict Chromium parity is wanted.

## EXIF orientation (imgorient, 2026-12-24)

- Added orient.go: Orient (model-preserving 8-way transform),
  OrientRGBA, OrientedSize, InverseOrientation and DecodeOriented. The
  engine decodes still images upright with them (image-orientation:
  from-image); engine/imagegl.go's private copy was removed.
- PNG: an eXIf chunk after IDAT is now ignored (PNG 3; WPT
  image-orientation-exif-png), and Orientation stops scanning at IDAT.
- Not read: EXIF stored in a PNG zTXt/iTXt "Raw profile type exif" text
  chunk (ImageMagick style; WPT support/F-exif-early.png, which Chromium
  shows rotated).
- DecodeAll does not orient animation frames (APNG/animated WebP with
  EXIF); the engine shows them unrotated.

## Ideas from other engines (2026-12-26)

Merged from independent-engine studies (pure Go, bounded limits before
allocation). Gain figures are study estimates to confirm with benchmarks
before landing.

- **Streaming / progressive scanline decoding for JPEG and PNG**: Add an
  optional chunk-fed incremental decoder API alongside whole-buffer
  `DecodeBytes` so JPEG and interlaced PNG images emit completed scanlines
  and progressive passes as network chunks arrive, tracking completed rows
  in a bitmask so `engine` can repaint new strips at <= 5–10 Hz on slow
  links (`imagecodec/imagecodec.go`, `internal/jpeg/`, `internal/png/`).
  Estimated gain: noticeably faster perceived First Paint / LCP on slow or
  mobile connections, neutral on fast LANs (estimate). Effort: medium–high.
  Risk: low–medium (preserve existing 16-scan progressive limit and
  pre-allocation pixel/memory caps). Idea from: Dillo.

- **Optional 1/2, 1/4, 1/8 JPEG IDCT downscaled decoding**: Add an opt-in
  reduced-scale IDCT mode for baseline and progressive JPEGs displayed much
  smaller than their natural dimensions, avoiding full-resolution IDCT CPU
  and transient full-size pixel buffers (`imagecodec/internal/jpeg/`,
  `imagecodec.go`; pairs with target-size retention in `engine/TODO.md`).
  Estimated gain: 50–90% lower transient decode RAM and 2x–4x faster decode
  for oversized thumbnail JPEGs (estimate). Effort: medium. Risk:
  low–medium (verify reduced-IDCT pixels against oracle tolerances; never
  use for canvas, WebGL, or print). Idea from: Dillo.
