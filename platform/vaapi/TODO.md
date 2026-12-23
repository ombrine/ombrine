# platform/vaapi: status and next steps

Owner: seat 9 (LINUX-HWCODEC).

## Status (2026-12-23)

- libva loaded with purego (no cgo). Every call runs on a per-session executor goroutine (locked
  OS thread) with timeouts; a hung call marks the session dead. The probe caches per render node.
- ABI mirrors (types.go) are checked against C offsets (layout_test.go; libva 2.22 headers,
  x86-64).
- H.264 decode: h264syntax parses the stream (parameter sets, slice headers, POC, DPB, reference
  lists) and this package builds VA picture, IQ-matrix and slice buffers.
  - Reads back NV12 surfaces into hw.FrameFromNV12.
  - JVT AVCv1 now 130 of 135 (after the MMCO5 POC and raster IQ fixes); FRExt 44 of 44 decodable
    (rest: 4:2:2 and monochrome, rejected; 14 have no reference YUV).
  - FM1_BT_B, FM1_FT_E, FM2_SVA_C (FMO/ASO) and SP1_BT_A, sp2_bt_b (SP/SI) are not decodable
    by VA.
- H.264 encode: IPPP, one slice per picture, driver CBR (VBR or CQP fallback), our packed
  SPS/PPS/slice headers (h264hdr.go; Mesa requires them), Annex B output.
  - Two temporal layers: odd pictures are non-reference.
  - Validated by seat 10's wrapper and by ffmpeg (dev oracle).
  - Round trip with the VA decoder: 640x360 Y-PSNR avg 36.4 dB at 1.2 Mb/s; 1280x720 avg 34.8 dB
    at 3 Mb/s. Encode about 4 ms per frame.
- Registered with media/codec/video/hw (backend "vaapi", H.264 decode + encode).

## Next

- One unexplained FRExt mismatch, seen once under heavy load: HCHP1_HHI_B at frame 3,
  HPCV_BRCM_A and HPCVNL_BRCM_A. It didn't reproduce in 6 stressed reruns. Watch for it: a
  surface used before its decode finished, or a driver issue.

- hw/all: seat 10 creates the package. Then add `hw/all/all_linux.go` with
  `import _ "browser/platform/vaapi"` and `_ "browser/platform/v4l2m2m"` (seat 9 owns that file).
- Switch the header writer to h264syntax's once it lands, and delete h264hdr.go (needs approval:
  no deleting files without the user).
- HEVC decode: needs an HEVC syntax layer (VPS/SPS/PPS, slice header, RPS, DPB). Seat 10's
  hw/hevc.go only validates. A large item.
- VP8 decode and encode: the next item in scope (coordinator, 2026-12-23: videoconferencing
  needs H.264 and VP8).
  - No lab GPU offers VA VP8: radeonsi has no VP8 entrypoint. Intel iHD/i965 does.
  - Decode needs the VP8 frame header (segmentation, loop filter, quantizer, probability
    updates, bool-coder state at the first partition) in the VA buffers.
  - It can't be tested here without Intel hardware. Until then the Go VP8 decoder serves.
- Later (outside M1-M4): VP9 / AV1 VA decode. The Go decoders are bit-exact and real time at
  1080p30, so this waits. It would need exported frame-header parsers from the vp9/av1 owners.
- HEVC and AV1 encode (radeonsi offers both): only if WebRTC needs them.
- Max slice size (packetization-mode 0): VAEncMiscParameterTypeMaxSliceSize, then advertise
  SliceSizeLimit.
- Zero-copy: vaExportSurfaceHandle (DMA-BUF) to the compositor instead of CPU readback.
- NVIDIA: no VA driver on the lab host (a lab host has the proprietary driver without
  nvidia-vaapi-driver and no render node). NVDEC/NVENC would need a separate backend.
- Linking: importing this package makes the Linux binary dynamically linked (purego fakecgo).
  `-tags novaapi` builds the stub. The coordinator should decide whether release builds want
  that.
