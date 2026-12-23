# VP9 DSP A (itx, lf): status for the VP9 core

Owner: vp9dspA. Packages `internal/itx` and `internal/lf`. Signatures and
documented semantics of the original stubs are unchanged; all functions
below are implemented, tested and fuzzed. No allocations, no panics on any
argument combination (invalid arguments return without writing).

## itx

| function | status |
|---|---|
| `Add` 4x4/8x8/16x16, DCT_DCT/ADST_DCT/DCT_ADST/ADST_ADST, 8-bit | done |
| `Add` 32x32 (DCT; ADST types fall back to DCT like libvpx) | done |
| `Add` 10/12-bit (uint16 planes) | done |
| `AddWHT` (lossless; eob 1 and full), all depths | done |

Contract details the core must respect:
- `eob` is the bitstream eob for the scan libvpx uses with (txSize,
  txType), `vp9_scan_orders[txSize][txType]`: default scan for DCT_DCT,
  ADST_ADST, all 32x32 and all chroma blocks; row scan for ADST_DCT; column
  scan for DCT_ADST. Coefficients at scan positions >= eob must be zero (the
  token reader guarantees it). Add derives from eob which rows/columns can
  be non-zero (tables checked against the scans in TestRegionTables), runs
  reduced butterflies for those only, and clears only that region of coef.
- `bd` must be 8, 10 or 12 (8 for uint8 planes); `stride >= n`.
- Arithmetic: libvpx's high-bitdepth build (vpx_highbd_*) at every depth,
  identical to libvpx's 8-bit build for every valid stream (the 8-bit build
  differs only when intermediate values overflow int16, which conformance
  forbids). Invalid streams get libvpx's range handling (1-D inputs with
  magnitude >= 2^25 give zero output; DC-only path without that check).

Implementation: `gen.go` executes the spec's butterflies symbolically and
writes `transforms_gen.go` (straight-line 1-D transforms for 1, 2, 4, ...
non-zero inputs, plus whole-block 4x4 transforms); it also proves that no
intermediate value can overflow int32 for valid-range inputs and derives
the fast-path input bounds (`fastLimit*`). DC-only 8-bit blocks use a SWAR
saturating add.

## lf

| function | status |
|---|---|
| `Filter4`, `Filter8`, `Filter16`, both orientations, any n, 8-bit | done |
| same, 10/12-bit | done |

Kernels are generated (`lf/gen.go` -> `filter_gen.go`), specialised by
width, orientation (across == 1 is the contiguous vertical-edge case;
anything else uses the general path) and 8-bit vs other depths.

## Verification

- Spec transcriptions in `itx/ref_test.go` (8.7.1/8.7.2) and
  `lf/ref_test.go` (8.8.5) compared on random and extreme inputs, uint8 and
  uint16 planes (`TestAddVsReference`, `TestFilterVsReference`).
- libvpx 1.15.2 golden hashes (`testdata/libvpx_golden.txt` in both
  packages): 16320 itx blocks in 255 groups (all sizes, types, WHT, bd
  8/10/12, including coefficients up to +-2^31) and 9216 loop filter edges
  in 36 groups. The generator is documented in the golden tests; the C
  harness (dev-only, not in the repo) links a generic-gnu libvpx built with
  --enable-vp9-highbitdepth and calls the decoder's dispatch functions
  (vp9_highbd_iht*_add, vp9_highbd_idct32x32_add, vp9_highbd_iwht4x4_add,
  vpx_highbd_lpf_*); it also confirmed that libvpx's 8-bit functions agree
  with the high-bitdepth ones on all valid-range inputs.
- Fuzz targets: `itx.FuzzAdd`, `lf.FuzzLoopFilter` (fast vs reference plus
  arbitrary addressing).
- Regenerate code with `go generate` in itx/ and lf/.

## Status of hardening and performance (2026-12-23)

- Fuzzing on the lab host, -parallel 2: FuzzAdd 11 min (14.3M execs) plus
  an earlier 6.5 min run, FuzzLoopFilter 11 min (12.8M execs); no findings.
- Benchmarks (`go test -bench . -cpu 1`, lab host under load ~12, median
  of 3), 8-bit: 4x4 ~40 ns DC / ~80 ns full; 8x8 80 / 230 (low) / 360-470
  (full); 16x16 150 / 720-1130 / 1270-1580; 32x32 575 / 4000 / 5200; WHT
  44 ns. Loop filter per 8-sample edge: f4 105-130 ns, f8 140-170, f16
  150-190. 10-bit is within ~20% of these, except DC-only blocks (no SWAR
  path: 16x16 285 ns, 32x32 1090 ns).
- Possible later work: SIMD-free speedups for the full 16x16/32x32
  transforms (fused column pass + add), a SWAR DC path for uint16.
