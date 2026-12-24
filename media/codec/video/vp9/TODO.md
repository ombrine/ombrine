# media/codec/video/vp9 — status

Owner: vp9core (everything in this package except `internal/`, which belongs
to the VP9 DSP agents: `internal/itx`, `internal/lf` = vp9dspA,
`internal/ipred`, `internal/mc` = vp9dspB).

## Status

Complete VP9 decoder (profiles 0-3, 8/10/12-bit, 4:2:0, 4:2:2, 4:4:0,
4:4:4), bit-exact with libvpx 1.14.1, registered for `media.CodecVP9`
(`video.Register` + `video.RegisterCaps{Profiles 0-3, BitDepths 8/10/12}`),
implements `video.Decoder` and `video.Tunable`.

| file | contents |
|---|---|
| decoder.go | Decoder API, superframe index, frame orchestration, reference refresh, compressed header |
| header.go | uncompressed header, colour config, segmentation/LF/quant/tile params, setup_past_independence |
| probs.go | frame contexts, default probs, delta updates, backward adaptation |
| bool.go | bool decoder (libvpx vpx_reader semantics incl. find_end), bit reader |
| state.go | per-frame state, tile setup, dequant/LF tables, scale factors |
| tile.go, modeinfo.go, mvref.go, tokens.go | entropy parse: partitions, mode info + contexts, MV prediction, coefficient tokens |
| recon.go | intra/inter reconstruction (scaled MC, chroma MV averaging, compound, edge emulation), residual |
| loopfilter.go | loop filter masks and order (libvpx filter_block_plane_non420, filter_selectively_*) |
| sched.go | job scheduler: parse / recon wavefront / loop filter pipeline |
| frame.go | refcounted pooled frame buffers, video.Frame export |

Design notes:
- Reference frames have no borders: inter prediction reads the reference
  directly when the filter footprint is inside the visible (crop) area
  and otherwise builds an edge-replicated copy (libvpx decoder semantics),
  so there is no border extension pass at all.
- Threading: per frame, P(t,r) parses superblock row r of tile column t
  (sequential per tile column), R(t,r) reconstructs it (wavefront: SB
  (r,c) after (r-1,c) and (r,c-1)), L(r) loop-filters row r behind
  reconstruction (needs R of rows r and r+1 up to column c+1 and L(r-1) up
  to c+2). Jobs are claimed only when everything they may wait on is
  claimed, so the pipeline cannot deadlock; superblock progress is
  published with atomics + a condition variable. One-tile streams scale
  through the recon/LF wavefront. Parse output is a per-SB sparse
  coefficient stream in a ring of `ringLen = min(sbRows, max(3, 2*threads))`
  rows per tile column (bounded memory). Workers are persistent; Close (or
  a GC cleanup for unclosed decoders) stops them.
- Colour: color_space -> media.ColorInfo matrix (CS_UNKNOWN/RESERVED ->
  unspecified, RGB -> identity), range from color_range; implied
  primaries/transfer for known spaces (2 when unknown). Implements
  video.ContainerColorSetter: the container matrix is used for
  CS_UNKNOWN streams and container primaries/transfer override the
  implied ones whenever specified (VP9 does not signal them; HDR).
- Errors: a corrupt frame returns `video.ErrCorrupt` and does not touch
  the reference slots; the decoder stays usable. Inter frames before the
  first key/intra-only frame or after Flush return `video.ErrNeedKeyFrame`.

## Conformance (libvpx test vectors, per-frame MD5)

`VP9_VECTORS=<dir> go test -run TestVectors ./media/codec/video/vp9/`
(`VP9_THREADS=n`, `VP9_FILTER=substr`). 305 vectors (vp90-2-*, vp91-2-04-*,
vp92-2-20-*, vp93-2-20-*): **304 pass bit-exact** with Threads=1, 4 and 8,
also under `-race` (subset: tiles, resize, 4:4:4/4:2:2/4:4:0, high bit
depth). The one failure is `vp90-2-13-largescaling.webm` (19200x108),
rejected with `video.ErrTooLarge` by the `media.MaxVideoWidth` (8192)
policy, not a decoder limitation.

Committed testdata (testdata/README): six tiny clips (alt-ref superframes,
lossless, 4:4:4, 10-bit, 12-bit 4:2:2, two tile columns + error resilient)
with libvpx MD5s, run by TestTestdata without any environment.

## Oracle scripts (dev only, kept outside the repo)

- `cmp.sh VECTOR [nolf] [threads]`: decodes a vector with a locally built
  libvpx 1.14.1 `vpxdec --rawvideo` (patched with an env switch for
  `VP9_SET_SKIP_LOOP_FILTER`) and runs `TestCompareYUV`
  (`VP9_CMP_IN`/`VP9_CMP_YUV`/`VP9_NOLF`), which reports the first differing
  sample with its neighbourhood. Separates reconstruction from loop filter
  bugs.
- `mktestdata.sh`: encodes the testdata clips with ffmpeg/libvpx-vp9 and
  writes per-frame MD5s with vpxdec.
- `benchclips.sh`: encodes the shared bench clips (park_joy 1080p50
  source, 150 frames retimed to 30 fps): vp9-720p30-8bit (1.5 Mb/s),
  vp9-1080p30-8bit (2.5 Mb/s), vp9-1080p30-10bit (profile 2, 2.5 Mb/s);
  libvpx-vp9 -tile-columns 2 -row-mt 1 -g 150 -auto-alt-ref 1
  -lag-in-frames 25.

## Fuzzing

FuzzDecode (one sample), FuzzDecodeSequence (length-prefixed samples on
one decoder, random thread count, Flush), FuzzHeaders (uncompressed +
compressed header + tile setup); seeds are the testdata clips; frame size
limited to 512x512 (sequence: 256x256) for throughput.

- FuzzDecode: 12 min, -parallel 2, 2.46 M execs, no crashes.
- FuzzDecodeSequence: 12 min (+6 min earlier run), 0.9 M execs, no crashes.
- FuzzHeaders: 10 min, 30 M execs, no crashes.
- Finding fixed before that run: a sample without superframe index
  could hold thousands of frames (e.g. a run of 1-byte
  show_existing_frame headers, or tiny inter frames); now capped at 8
  frames per sample like a superframe (TestFramesPerSampleCap).

## Performance

`VP9_BENCH=<dir with vp9-*.ivf> go test -run X -bench BenchmarkDecode`
(`VP9_BENCH_THREADS=1,4,8`). Lab host: Ryzen 7 5700G (8C/16T), shared, so
the 1-min load average of the run is shown with the numbers. Clips:
park_joy, 150 frames, see benchclips.sh. Frames/s, two runs:

| clip | T1 | T4 | T8 | load |
|---|---|---|---|---|
| 720p30 8-bit 1.5 Mb/s | 95.7 / 74.4 | 198 / 185 | 296 / 250 | ~10 / ~10 |
| 1080p30 8-bit 2.5 Mb/s | 43.7 / 32.8 | 106 / 90 | 163 / 115 | ~10 / ~10 |
| 1080p30 10-bit (profile 2) | 28.7 / 26.0 | 74 / 70 | 114 / 95 | ~10 / ~10 |

(The first run predates the ring-buffer reuse fix, which removed ~2000
allocations per frame at T>1; the difference between runs is mostly host
noise.) Single-thread profile (1080p): MC kernels ~43 %, loop filter
kernels ~25 %, entropy parse ~17 %, the rest recon/LF mask glue.

## Experimental SIMD build (GOEXPERIMENT=simd, amd64 AVX2; 2026-12-24)

Optional, unsupported experimental variant (owner decision 2026-12-24: release
and CI builds stay plain Go, GOAMD64=v1; docs/building.md, "Experimental
SIMD build"): `GOEXPERIMENT=simd GOAMD64=v3 go build ./cmd/browser`. The
default build is unchanged: each DSP package has `simd_amd64.go` (tag
`goexperiment.simd && amd64`, `simd/archsimd`), a `simd_stub.go` whose
hooks inline to false otherwise, and `simd_amd64_test.go` (SIMD vs scalar
on random blocks with `useAVX2` flipped, plus a fuzz target). Every path
is bit-identical to the scalar code; the libvpx vectors pass in the SIMD
build (304/305 at Threads 1 and 4, as plain).

- internal/mc: Predict (unscaled, any filter, w = 4 or 8k, at least one
  non-zero phase), 8-bit (pmaddubsw tap pairs + wrapped 16-bit sums, the
  SWAR range argument) and 16-bit (biased samples, pmaddwd; exact for any
  uint16 contents, bilinear unclamped like the scalar code); 2-D passes
  keep an 8-row sliding window in registers, w = 4/8 blocks put two rows
  in one 256-bit vector. Falls back near the end of ref (loads read up to
  13 samples / 2 rows past the block). PredictScaled stays scalar.
  `FuzzPredictSIMD` 16.7 M execs, `FuzzConvolve` 3.2 M in the SIMD build.
  Constant vectors come from tables, not Broadcast*: the compiler spilled
  the scalars with legacy-SSE moves, which cost more than an 8x8 filter.
- internal/lf: 8 edge positions per pass (int16 lanes, 8x8 transpose for
  vertical edges), 8/10/12-bit, early out when no lane passes the mask;
  edges shorter than 8, odd addressing and out-of-range uint16 samples go
  to the scalar kernels. `FuzzLFSIMD` 48 M execs. Later: Filter4/8 "dual"
  entry points (16 lanes), 16x8 transpose for vertical 16-wide edges.
- internal/itx: 8/16/32-point row/column passes generated from
  transforms_gen.go by `gensimd.go` (rerun after gen.go), V = plain int32
  lanes below the generated `rowVLim`/`colVLim`, W = split-operand exact
  rounding up to 2^24; residual and DC adds vectorised. Still scalar: 4x4,
  row passes with fewer than 4 rows, AddWHT. `FuzzITXSIMD` 4.6 M execs.
- YUV->RGBA (media/codec/video, see its TODO.md): ToRGBA ~4.5x faster,
  scaled paths 1.3-2x.

Decode fps, a Ryzen 7 5700G desktop, BenchmarkDecode, plain -> SIMD, mean of
2 runs: 1080p30 8-bit T1 45.5 -> 70.1, T8 194 -> 287; 1080p60 8-bit T1
47.9 -> 71.6, T8 200 -> 301; 1440p30 8-bit T1 21.6 -> 33.1, T8 85 -> 124;
1080p30 10-bit T1 27.9 -> 57.5, T8 118 -> 243. GOAMD64=v3 alone is within
noise. Remaining single-thread profile (8-bit, SIMD build): entropy parse
~20 %, LF (kernels + mask glue) ~30 %, MC ~25 %.

## Gaps / leftovers

- Frames wider than 8192 (media.MaxVideoWidth) are rejected by policy.
- libvpx's frame-parallel / resync quirks after corrupt frames are not
  mirrored (we keep decoding inter frames from whatever the slots hold).

## DSP contract notes (for the internal/ owners)

- mc.PredictScaled: VP9 allows references 2x larger to 16x smaller, so
  steps are 1..32 (the stub comment said 8..32; the implementation accepts
  1..80, fine).
- Sub-8x8 chroma in 4:2:0 is predicted as one 4x4 block with the averaged
  MV (libvpx), not 2x2 blocks; the kernels handle any w,h, fine.

## Possible later work (from the DSP status notes)
- SIMD-free speedups for the full 16x16/32x32 inverse transforms (fused
  column pass + add), and a SWAR DC-only path for 10-bit (uint16) blocks.
  Current timings: internal/itx benchmarks.

## Header-only parser for hardware decoders (vaapivp9, 2026-12-24)

- syntax.go (added by vaapivp9, additive): `HeaderParser` / `Frames` /
  `FrameHeader` export the uncompressed header and the reference state it
  needs for VA-API (media/codec/video/hw, platform/vaapi), running the
  decoder's own parseUncompressedHeader without decoding tiles. Its
  `segmentParams` duplicates the dequant/loop-filter level code of
  setupFrame: vp9core, if you change one, change the other (or factor them
  into one helper); TestHeaderParserMatchesDecoder catches drift.
