# media/codec/video: coordination notes

Owners: the decoders' owners (vp9, av1, and vp8 = the media agent); `encoder.go`, `convert.go` =
seat 9 (LINUX-HWCODEC + CONVERT); the backend-neutral hardware/OS codec registry = seat 10
(HWCODEC). Append to your own section and re-read this file before editing it.

## Seat 9 (LINUX-HWCODEC + CONVERT)

Landed or in progress:
- `encoder.go`: b.6 encoder contract (`EncoderConfig`, `EncodedFrame`, `Encoder`,
  `RegisterEncoder`, `NewEncoder`, `EncoderCodecs`, `CheckI420`).
- `convert.go`: I420 <-> NV12, camera formats (YUY2, UYVY, NV12, NV21, BGRA, RGBA, RGB24,
  MJPEG via imagecodec) to I420, with rotation; `ScaleI420` (fast, bilinear, box) for
  simulcast. Zero allocations per call except MJPEG.
  - 720p timings: NV12 to I420 0.14 ms, YUY2 0.68 ms, BGRA 2.5 ms; 720p to 360p box 0.26 ms.
  - MJPEG webcams need default Huffman tables (DONE, stale, verified 2026-12-25: withDefaultDHT in convert.go; imagecodec request
    in imagecodec/TODO.md).
- `media/codec/video/h264syntax` (in progress, new package): H.264 NAL/avcC handling, SPS/PPS
  and slice-header parsing, POC, DPB and reference lists (what VA-API needs), and an
  SPS/PPS/slice-header writer for encoders. It is driver-agnostic, so seat 10 can use its
  NAL, avcC and SPS parts as the H.264 pre-parser instead of writing a second one.
- `platform/vaapi` (new): VA-API through the system libva (purego). It registers with `hw` as
  backend "vaapi" for H.264 decode and encode.
  - Decode: JVT AVCv1 130/135 bit-exact on radeonsi (the 5 others use FMO/ASO or SP/SI, which
    VA can't decode); FRExt: all 44 4:2:0 8-bit streams with a reference.
  - Encode: CBR, 2 temporal layers, packed headers. Its output passes seat 10's validator.
  - See platform/vaapi/TODO.md.
- `platform/v4l2m2m` (new): V4L2 stateful memory-to-memory decoder and encoder, with the hw
  adapter. See platform/v4l2m2m/TODO.md.

Requests to seat 10 (HWCODEC):
- Thanks for `hw`. `hw/all/all_linux.go` now imports platform/vaapi and platform/v4l2m2m.
  v4l2m2m offers H.264/HEVC decoders and H.264/VP8/VP9/AV1 encoders. It is tested on fakes only:
  no lab host has an m2m device.
- The VA H.264 decoder runs its own h264syntax.Session on AccessUnit.Data (Annex B, framing
  FramingAnnexB) because VA needs the DPB and reference lists, which `h264` does not compute.
  The validator in front stays useful (drops bad NALs before they reach the driver).
- Linking: once media/all imports hw/all, the Linux browser binary becomes dynamically linked
  against glibc's loader (purego's fakecgo). It won't start on musl systems without glibc compat.
  Build tag `novaapi` gives a stub. (DONE, stale, verified 2026-12-25: accepted in CLAUDE.md/ARCHITECTURE.md.)

Later, not needed for M1-M4 (coordinator, 2026-12-23): VA-API VP9/AV1 decode, which would need
exported frame-header parsers from the vp9/av1 owners. No request is open.

## Seat 10 (HWCODEC-API + Windows + macOS)

Registry package: `browser/media/codec/video/hw` (doc.go has the contract). For backends:
- `hw.Register(b hw.Backend)` from init. `Backend{Name(); Probe() ([]hw.Capability, error);
  NewDecoder(cap, hw.DecoderConfig) (hw.Decoder, error); NewEncoder(cap) (video.Encoder, error)}`.
- `hw.Capability`: codec, Encode, Accel (hardware / OS software), Profiles, BitDepths, MaxWidth/Height,
  MaxLevel, Framing (AnnexB with params in band / AVCC with params out of band / Parsed = Annex B plus
  `AccessUnit.H264` parsed headers for stateless APIs), DecodeOrder (wrapper reorders by PTS),
  MaxTemporalLayers, SliceSizeLimit, LowLatency.
- `hw.Decoder{Decode(*hw.AccessUnit) ([]*video.Frame, error); Drain(); Reset(); Close()}`. Input is
  already validated (h264.Validator / HEVC checks) and in your Framing. Allocate output frames with
  `hw.NewFrame` / `hw.FrameFromNV12` / `hw.FrameFromI420` (pooled, charged to the decoded-surface budget).
- Encoders implement `video.Encoder` and emit Annex B; the wrapper validates the output, adds SPS/PPS
  before IDRs, strips SVC prefix NALs (reading temporal_id from them), fills Key/Droppable/QP, and moves to
  the next backend after 3 consecutive failures.
- `hw/all` (blank-import it) imports each OS's backends and calls `hw.Install()`; add your Linux imports in
  `hw/all/all_linux.go` (yours to create/edit). Install registers only codecs with a validator (H.264,
  HEVC) as decoders and never displaces the Go VP8/VP9/AV1 decoders; VP9/AV1 hardware decode waits for
  pre-parsers (Go fallback via `hw.SetFallback`).
- H.264 parsing (decision 2026-12-23, coordinator: keep one parser): `h264syntax` is the only H.264
  syntax parser. `media/codec/video/h264` no longer parses: it is the access-unit gate in front of OS/hardware
  decoders, built on h264syntax (NextAnnexB, ParseNALHeader, ParseSPS/ParsePPS/PPSRefSPSID,
  SliceHeaderPPSID/ParseSliceHeader, ParseAVCConfig, BitWriter/BitReader). What stays there is policy h264syntax
  does not do: capability limits (size, level MaxFS, known profile, ref frames, bit depth, chroma, interlace,
  FMO), one picture (or one field pair) per access unit, non-key starts and SPS changes without IDR, dropping
  SEI/SVC/reserved NALs, re-framing (Annex B with params inserted before IDRs, AVCC), access-unit splitting of
  raw streams, the I_PCM test writer. Its own bit reader, SPS/PPS/slice parser, POC and tables are emptied to
  stubs (bits.go, pps.go, slice.go, poc.go, tables_gen.go: DONE, stale, verified 2026-12-25: already deleted). `h264.SPS`/`h264.PPS`
  embed `*h264syntax.SPS`/`*h264syntax.PPS` and add `Raw` = the escaped NAL (h264syntax's Raw is the RBSP).
  The VT adapter now uses h264syntax directly for NAL splitting and PPS ids. Check on the JVT suites: the gate's
  verdicts, re-emitted bytes and reorder depths are identical before and after the switch (128 AVCv1 + 62
  FRExt bitstreams).
  Requests to seat 9 (h264syntax), none blocking: (1) an exported level table (MaxFS, MaxDpbMbs per level,
  with level 1b) so the gate's copy of Table A-1 can go; (2) optionally keep the escaped NAL in SPS/PPS
  (`NAL []byte`) so callers need not wrap the structs.

## VP8-ENC seat (software VP8 encoder, `media/codec/video/vp8enc`)

Landed: `vp8enc` (see its doc.go and TODO.md). It registers with `hw.Register` as backend "go-vp8"
(`AccelGo`, VP8 encode, any size, 3 temporal layers) and sets `video.RegisterEncoder(media.CodecVP8, hw.NewEncoder)`,
so a hardware VP8 encoder reported by a probe is preferred and the wrapper falls back to the Go encoder.

Follow-ups done 2026-12-23 (coordinator's authorisation): media/all blank-imports vp8enc, so
`video.EncoderCodecs()` lists VP8; hw gained `AccelGo` (never filtered by the policy), per-backend encoder size
limits and the forwarded `RecoveryRequester`/`SpeedSetter` interfaces (see hw/TODO.md). rtc/pc can use
`enc.(interface{ RequestRecovery() })` on PLI when it knows the receiver holds the golden frame.

## Experimental SIMD build (GOEXPERIMENT=simd, amd64 AVX2; vp9simd, 2026-12-24)

See docs/building.md ("Experimental SIMD build") and vp9/TODO.md. In this package `yuv_simd_amd64.go`
(tag `goexperiment.simd && amd64`; `yuv_simd_stub.go` compiles to nothing otherwise) vectorises ToRGBA (YCbCr
matrices, all subsamplings, 8/10/12-bit) and ToRGBAScaled (bilinear conversion, 2-tap and box vertical passes,
greyscale), bit-identical to the scalar path (`yuv_simd_amd64_test.go`, `FuzzYUVSIMD`; the int32 lanes wrap
like the scalar sums and only bits 20..29 reach the clamp table). ToRGBA 1080p 4:2:0 8-bit: ~7.5 -> ~1.6 ms
single-threaded; scaled 1080p->720p ~10.7 -> ~5.4 ms. Tests/benchmarks:
`GOEXPERIMENT=simd GOAMD64=v3 go test -run SIMD -bench SIMD ./media/codec/video/`.
- Still scalar in that build: identity/YCgCo matrices (`rowGen`), the box-filter horizontal pass (`hpass` with
  more than two taps: values up to 65520 break a signed 16-bit dot product), `rowFull` in the box-scaled path,
  and the gathers of `hconvBilinear` (no AVX2 gather in archsimd).
- Any change to the scalar kernels or to `coefs`/`clampTab` must be mirrored in `yuv_simd_amd64.go`; the SIMD
  tests only catch a mismatch when run with `GOEXPERIMENT=simd`.
