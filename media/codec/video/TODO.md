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
  - MJPEG webcams need default Huffman tables (being added in convert.go; imagecodec request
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
  Build tag `novaapi` gives a stub. The coordinator should decide whether that's acceptable or
  whether release builds should default to `novaapi`.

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
- H.264 pre-parser: `browser/media/codec/video/h264` (Validator, SPS/PPS/slice header, avcC, POC, reorder
  depth; fuzzed). It overlaps `h264syntax`: both landed the same afternoon. Proposal: keep `h264` as the
  validator used in front of every backend; once `h264syntax` (Session/DPB/writer) is stable, either the
  Validator delegates its SPS/PPS/slice parsing to it or `h264syntax` takes `h264.AccessUnit` as input.
  Coordinator to decide; no change needed for your backend now (AccessUnit.H264 carries parsed headers,
  AccessUnit.Data carries the Annex B bytes, so a Session can also re-parse them).
