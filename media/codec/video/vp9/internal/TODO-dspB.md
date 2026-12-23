# VP9 DSP B (ipred, mc): status for the VP9 core

Owner: vp9dspB. Packages `internal/ipred` and `internal/mc`. Signatures and
documented semantics of the original stubs are unchanged (doc comments
extended with the exact accepted ranges).

## ipred

| function | status |
|---|---|
| `Predict`, all 10 modes, 4x4..32x32, 8-bit | done, tested (libvpx transcription + libvpx goldens + fuzz) |
| same, 10/12-bit (and 8-bit content in uint16 planes) | done, tested |
| 8-bit fast paths: H (word stores), TM (SWAR) | done |

Notes for callers:
- Edge rules are libvpx's decoder (= spec 8.5.1): above-right samples are
  only read for 4x4 transform blocks with `HaveAboveRight` (the spec's
  notOnRight / libvpx `have_right = (aoff + txw) < bw`); for 8x8 and larger
  the above row's last sample is replicated whatever `HaveAboveRight` says.
- `MaxX`/`MaxY` = `((MiCols*8) >> ss) - 1` (libvpx's aligned plane size).
  Samples past them replicate the last valid one, as in the spec.
- Requirements (else no write): BitDepth 8 for uint8, 8/10/12 for uint16;
  `0 <= X`, `X+n <= stride`, `0 <= MaxX < stride`, `MaxY >= 0`, block inside
  buf; `X >= 1` when the mode reads the left column or the top-left sample
  with `HaveLeft`, `Y >= 1` when it reads the above row with `HaveAbove`.
- The libvpx goldens drive the decoder's own `vp9_predict_intra_block` with a
  real MACROBLOCKD (frame sizes 8..128, all subsamplings, tile-edge left
  unavailability, blocks crossing the right/bottom edge): 160 groups x 64
  cases, all identical.

## mc

| function | status |
|---|---|
| `Predict` unscaled, all filters, copy / h / v / 2-D, avg, 8-bit | done, tested (libvpx transcription + libvpx goldens + fuzz) |
| `Predict` 10/12-bit | done, tested |
| `PredictScaled` 8/10/12-bit, steps 1..80 | done, tested |
| 8-bit SWAR fast path (w % 8 == 0 or w == 4) | done |

Notes for callers:
- Every path equals the spec's 2-D formula (phase 0 is the identity, so
  libvpx's copy / horiz-only / vert-only / scaled_* selection gives the same
  samples); goldens call libvpx through `sf->predict[..][..][avg]` exactly
  like `inter_predictor()`: 64 groups x 48 cases, all identical.
- `Predict` accepts w, h in 1..64 and only needs the source samples the
  passes actually read: columns -3..w+3 only if mx != 0, rows -3..h+3 only
  if my != 0.
- `PredictScaled` accepts steps 1..`MaxStepQ4` (80, the spec's bound;
  libvpx asserts <= 32 for 64-row blocks) and needs the area
  [-3, ((w-1)*xs+x0)>>4 + 4] x [-3, ((h-1)*ys+y0)>>4 + 4]; large steps are
  processed in row bands (bit-exact).
- Both functions return without writing on invalid parameters or
  out-of-range addressing; no allocation; `dstStride >= w`.
- Fast path is taken for `[]uint8` slices (named ~uint8 types use the generic
  scalar code, same results).

## Tests and tools

- `*/ref_test.go`: literal Go transcriptions of libvpx's C (oracles).
- `*/golden_test.go` + `*/testdata/golden.txt`: hashes from a dev-only C
  harness linked against libvpx 1.15.2 (generic-gnu,
  --enable-vp9-highbitdepth), kept outside the repo; the Go tests document
  and regenerate the exact inputs. `VP9_IPRED_CASES` / `VP9_MC_CASES` point
  to the harness's per-case output to locate a mismatch.
- Fuzz: `FuzzPredict` (ipred), `FuzzConvolve` (mc, incl. scaled).
- Benchmarks: `BenchmarkPredict8/10` (both), `BenchmarkScaled8/10`,
  `BenchmarkPredict8Generic` (mc scalar path, for A/B).

## Performance (lab host, Zen3, load ~14/16 threads, ns per call)

mc 8-bit, regular 8-tap (generic scalar path in parentheses):

| block | copy | avg | h | v | 2-D | 2-D avg |
|---|---|---|---|---|---|---|
| 4x4 | 29 | 46 | 68 (105) | 114 (133) | 180 (385) | 189 |
| 8x8 | 45 | 49 | 128 (280) | 186 (445) | 254 (820) | 273 |
| 16x16 | 103 | 116 | 570 (825) | 646 (1211) | 770 (2096) | 780 |
| 64x64 | 461 | 1298 | 7088 (11727) | 9420 (13446) | 12204 (25838) | 12188 |

mc 10-bit (scalar): 8x8 2-D 782, 64x64 2-D 35031. Scaled 2:1 2-D:
8-bit 8x8 1529 / 64x64 60240; 10-bit 1942 / 68210.
ipred 8-bit: 4x4 24..56, 8x8 46..99, 16x16 58..226, 32x32 178..572
(TM slowest); 10-bit up to 1500 (32x32 TM).

## Possible follow-ups

- High-bit-depth mc fast path (32-bit lanes) if 10-bit streams matter.
- 2-D 8-bit path: inline the 8-column horizontal kernel / process two rows
  per call to cut call overhead on small blocks.
