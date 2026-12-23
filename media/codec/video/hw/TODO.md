# media/codec/video/hw — TODO (HWCODEC, seat 10)

## Test results (2026-12-23)
- Windows 11 24H2 VM (AMD GPU-PV without video): Microsoft H.264 decoder MFT (software; the
  adapter exposes no H.264 DXVA profile, so no hardware path) and H.264 encoder MFT. PCM exact, MP4 B-pyramid
  order, encode/decode round trip (0 frame latency, forced IDR, slice size control: max NAL 1088 for a
  1200 limit, Constrained Baseline SPS 42c0). JVT AVCv1 116/135 bit-exact (17 unsupported, CVFC1 differs:
  the MS decoder leaves the 26 columns/rows past width-left_crop black when frame_crop_left/top are set),
  FRExt 43/69 (25 unsupported, alphaconformanceG: auxiliary alpha pictures). No HEVC/VP9/AV1 MFTs on that
  image (Store extensions not installed).
- Wine 10 (pc lab, winegstreamer/libav): AVCv1 115/135, FRExt 43/69; MR4/MR5_TANDBERG_C differ after an
  MMCO5 (the MS decoder is exact on them). Re-run after the h264syntax switch: same numbers (Wine returns
  CVFC1 already cropped on the left/top; the MF adapter now keeps the SPS offsets only when they fit the
  returned frame).
- macOS 26.7 Intel VM (macOS VM, paravirtual GPU): VideoToolbox reports hardware H.264/HEVC decode and a
  hardware H.264 encoder (only >= 640x360; every frame an IDR, bitrate not honoured: paravirtual
  encoder). PCM exact (hardware and software), MP4 order, HEVC Main decode, software encoder round trip.
  JVT AVCv1 with the Apple software decoder: 115/135 bit-exact (interlaced included: field pictures are
  paired into one sample), 17 unsupported; MR9_BT_B differs (36/58 frames), CVFC1 differs (VideoToolbox
  returns the top-left width x height region, ignoring left/top cropping). The VM's "hardware" decoder:
  59/135 (refuses interlaced; MR4/MR5 wrong after MMCO5). Re-run after the h264syntax switch: identical
  (AVCv1 115/135 software, 59/135 hardware; FRExt 41/69 software, 19/69 hardware; unit tests and the
  640x480 hardware round trip pass).

## Verify / open
- DXVA hardware decode on a Windows machine with a real GPU (D3D11 video device with the H.264 VLD
  profile); the code path (D3D11 device manager, D3D11-aware MFT) is untested.
- MS encoder: CODECAPI_AVEncCommonRateControlMode LowDelayVBR (4) is refused (E_INVALIDARG), CBR is used.
  Temporal layer count untested (MaxTemporalLayers stays 1).
- Async hardware encoder MFTs (NVENC/AMF/QSV MFTs) are listed by mf.HardwareEncoders() but not used:
  they need the METransformNeedInput/HaveOutput event loop.
- macOS: full-range streams (session outputs '420v'), interlaced H.264 on real Apple hardware
  decoders, MaxH264SliceBytes, Constrained Baseline profile on a real Mac; Apple Silicon (arm64 build
  vets but is untested).

## Features
- VP9/AV1 through OS decoders: needs pre-validators (uncompressed headers, sequence header OBUs) first;
  until then the pure-Go decoders handle them (hw.SetFallback).
- HEVC Main10 / H.264 High 10: P010 readback into 16-bit frames.
- Zero-copy GPU surfaces (D3D11 textures, IOSurface) instead of CPU readback.

## Requests from VP8-ENC (media/codec/video/vp8enc): done 2026-12-23 (by VP8-ENC, coordinator's authorisation)
- `AccelGo` added: never filtered by Policy/BROWSER_HWCODEC, ranked after hardware and OS software; vp8enc uses it.
- Encoder size rule per backend: `Capability.AnySize` and `encodeFits` (default even, 16..4096 or the capability's
  Min/Max); Configure re-chooses the backend when the current one cannot take a new size.
- `RecoveryRequester` / `SpeedSetter` (SpeedAuto, SpeedFastest) implemented by the wrapper and forwarded.
- vp8enc is blank-imported by media/all (not hw/all, which waits on the dynamic-linking decision).
