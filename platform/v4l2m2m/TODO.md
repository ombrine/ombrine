# platform/v4l2m2m — open items

## Adapter to media/codec/video/hw
- Done: backend.go registers backend "v4l2m2m".
  - Decoders are offered for H.264 and HEVC only, the codecs with a validator in front.
  - Encoders are offered for H.264, VP8, VP9 and AV1, with MaxTemporalLayers 1.
  - The first device offering a codec serves it. The encoder opens the device at its first
    Configure.
  - Tested over fake devices (backend_test.go). No lab host has a real m2m device.
- hw/all/all_linux.go must blank-import this package once seat 10 creates hw/all.
- The probe opens every /dev/videoN node (bounded at 64 nodes and 10 s). Webcams are opened
  briefly and closed.

## Later
- Fill video.Frame.Color from the CAPTURE format (colorspace, ycbcr_enc,
  quantization, xfer_func).
- DMABUF export to the compositor instead of copying into I420.
- 10-bit CAPTURE formats (P010, NV15) for HEVC Main10 / VP9 profile 2.
- Stateless (Request API) decoders: separate package or mode; needs the
  h264/hevc parsed headers as controls.
- Fast path on resolution change (reuse buffers when big enough).
- ARCHITECTURE.md has no row for this package yet (lead to add).
