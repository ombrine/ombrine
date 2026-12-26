# media/codec/video/vp8 — status

Owner: vp8 (whole package).

## Status

Complete VP8 decoder (RFC 6386, versions/profiles 0-3), bit-exact with
libvpx 1.14.1, registered for `media.CodecVP8` (`video.Register` +
`video.RegisterCaps{Profiles 0-3, BitDepths 8}`), implements
`video.Decoder` and `video.Tunable`. Output: 8-bit I420 `video.Frame`,
BT.601 limited range (VP8's only defined colour space; color_space=1
is reserved and clamping_type does not change the range), pooled
refcounted immutable buffers released through `SetRelease`.

| file | contents |
|---|---|
| decoder.go | Decoder API, limits, frame orchestration, reference updates, per-MB tokens/recon glue |
| header.go | frame tag, frame header (segmentation, LF, quant, refresh flags, prob updates), token partitions |
| bool.go | bool decoder (libvpx vp8_dboolhuff semantics incl. the overrun marker) |
| modes.go | per-MB modes: key frame contexts, inter near/nearest search, split MVs, MV decoding |
| tokens.go | coefficient tokens with contexts, dequantisation (int16 semantics) |
| idct.go | IDCT, WHT, DC-only paths |
| predict.go | intra prediction (16x16, chroma, 4x4 with above-right rules) |
| inter.go, mc.go, mc_gen.go | inter prediction: MV clamping, chroma MVs, edge emulation, 6-tap (generated, per filter) and bilinear/full-pixel MC |
| loopfilter.go, lfkern.go | filter levels (segment/ref/mode deltas), per-MB edge order, normal and simple kernels |
| sched.go | multi-threaded pipeline (mode parse / token parse / recon wavefront / loop filter) |
| frame.go | frame buffers, pool, `video.Frame` export |
| tables.go, tables_gen.go | constant tables (tables_gen.go generated from libvpx sources, see below) |

Design notes:
- Reference planes are MB-aligned (16 px) and borderless. Inter
  prediction reads them directly when the filter footprint lies inside
  the plane and otherwise builds an edge-replicated window, which is
  equivalent to libvpx's 32+16 px border extension together with its
  MV clamping (clamp_mv_to_umv_border when the MB needs clamping, the
  same for chroma with clamp_uvmv).
- Intra prediction uses unfiltered neighbours of the current frame
  (libvpx decoder order: loop filter of row r-1 runs after row r is
  reconstructed), with the libvpx border values (127 above, 129 left)
  and above-right rules (row 0 = 127; last column replicates the
  above row's last pixel; B_PRED rows 4/8/12 reuse the MB above-right).
- Frame order: copy flags (alt, then golden from the already updated
  alt), golden/alt refresh, last refresh; refresh_entropy_probs=0
  restores the saved probabilities after the frame.
- Threading (Options.Threads, up to 64): jobs M(r) parse row r's modes
  from the first partition, P(r) its tokens (partition r % n), R(r)
  reconstructs it (wavefront: MB (r,c) after (r-1,c+1)) and loop-filters
  row r-1 one MB behind; jobs are claimed in index order so the
  pipeline cannot deadlock. Coefficients go through a ring of
  min(max(2*threads,2),16) rows. Worker panics are recovered and
  re-raised on the caller goroutine so `video.Guard` turns them into
  errors.
- Hardening: key frame dimensions and `video.Limits` are checked before
  any allocation; partition sizes are validated (libvpx rules); bool
  decoder overrun reads zeros (libvpx behaviour) and a truncated first
  key frame is reported as corrupt; inter frames before a key frame (or
  after a size change / failed key frame) return `video.ErrNeedKeyFrame`.
  A zero-length sample decodes nothing (no frame, no error); libvpx
  instead re-shows the last frame as "corrupt" — the pipeline should not
  rely on either.

## Conformance

- libvpx test vectors vp80-00-comprehensive-001..018, vp80-01..05
  (62 streams, 1924 frames): all bit-exact with the libvpx .md5 files,
  with Threads 1, 2, 3, 4 and 8; race detector clean with Threads 4.
  Run: `VP8_VECTORS=<dir with vp80-*.ivf and .ivf.md5> go test -run
  TestVectors ./media/codec/video/vp8/` (optional `VP8_FILTER` name
  prefix, default `vp80-`; `VP8_THREADS`). Vectors come from
  https://storage.googleapis.com/downloads.webmproject.org/test_data/libvpx/
  and are not committed.
- testdata/: five tiny vpxenc clips (~25 KB) covering hidden alt-ref
  frames, odd sizes, 8 partitions, sharpness, versions 1 and 3, realtime
  error-resilient mode; per-frame MD5 goldens from vpxdec, cross-checked
  with ffmpeg's libvpx and native decoders (see testdata/README).
- Benchmark clips (720p 2 Mb/s 2 token partitions, 1080p 4 Mb/s 4
  partitions and 1 partition, from the Xiph park_joy clip, vpxenc
  1.14.1 two-pass): bit-exact against ffmpeg -c:v libvpx framemd5.

## Performance

`VP8_BENCH=<dir with vp8-*.ivf> go test -run '^$' -bench BenchmarkDecode
./media/codec/video/vp8/` (`VP8_BENCH_THREADS`, default 1,4,8).
Lab machine, 16 cores, decode only (fps, 150-frame clips):

| clip | T1 | T2 | T4 | T8 |
|---|---|---|---|---|
| 720p30 2 Mb/s, 2 partitions | 74 (88 at load 7) | 102 | 142 | 152 |
| 1080p30 4 Mb/s, 4 partitions | 34 (40 at load 7) | 53 | 80 | 103 |
| 1080p30 4 Mb/s, 1 partition | 35 (40 at load 7) | 56 | 82 | 123 |

(1-min load 10-12 during the table run, other agents' jobs active.)
Profile (T1): ~50% inter prediction (6-tap kernels), ~30% loop filter,
<10% bool decoding/tokens.

## Fuzzing

- FuzzDecode (one sample, fresh decoder, Threads 1-3, MaxPixels 256x256):
  12 min (~12M execs, before the MC/loop filter kernel rewrite) +
  11 min (~8.9M execs, final code); no findings.
- FuzzDecodeSequence (up to 16 samples on one decoder, Threads 1-4,
  occasional Flush, MaxPixels 128x128): 12 min (~6.1M execs, before the
  kernel rewrite) + 11 min (~3.3M execs, final code); no findings. Use a short
  `-fuzzminimizetime` (5s): with the default 60s the run spends nearly
  all its time minimising multi-KB sequence inputs.
- Seeds come from the testdata clips; corpora are not committed.

## Scratch tooling (not in the repo)

The vp8 agent's scratch directory holds: `gentables.py` (regenerates
tables_gen.go from a libvpx checkout), `genmc.py` (regenerates
mc_gen.go from the 6-tap table), `gen.sh` (encodes the tiny clips and
benchmark clips with vpxenc 1.14.1 built for VP8, writes vpxdec/ffmpeg
MD5 goldens), `dl.sh` (downloads the libvpx vectors). Tests never exec
anything.

## Known gaps

- libvpx quirk not emulated: in version 3 (full-pixel) streams libvpx
  skips building chroma prediction for a 16x16 inter MB whose chroma MV
  points outside the extended border (it leaves the buffer content);
  we predict normally. Only reachable with corrupt/out-of-spec MVs.
- copy_buffer_to_gf/arf value 3 (invalid) is ignored like libvpx does
  (no copy).
- Frame-size changes on key frames flush references and reallocate;
  there is no reference scaling (VP8 has none).
- Horizontal/vertical scale bits are exported only as
  DisplayWidth/DisplayHeight hints (no upscaling), as requested.
- Possible speedups: branchless loop filter, inlined bool decoder in the
  token loop, assembly-free SWAR MC. Not needed for the targets.

## Cross-package requests

- DONE (stale, verified 2026-12-25: already in media/all/all.go): media/all (lead/pipeline): add `_ "browser/media/codec/video/vp8"` to
  the video codec blank imports so canPlayType/MSE see VP8 (the oracle
  case media/canplaytype lists video/webm;codecs="vp8").
- DONE (stale, verified 2026-12-25: already marked DONE in media/TODO.md): media/TODO.md (lead): the "no VP8 decoder" note can be dropped once
  media/all imports this package.

## Decode cost at 1080p (capfix-perf, 2026-12-23)
- A 1080p30 VP8 file (4 Mb/s) played in a <video> costs ~1.6 cores on a
  loaded Zen3 host. About 40 % of decode samples are in the loop filter
  (innerFilterV/H, mbFilterV/H, sclamp, abs32), ~15 % in predictInter
  (mostly memmove of whole blocks). Filtering several pixels per uint64
  (as media/codec/video.half2x2 does) is the obvious next step.
