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
- DONE (vaapivp9, 2026-12-24): VP9 profile 0/2 and AV1 main (8/10-bit 4:2:0) decode
  (vp9dec_linux.go, av1dec_linux.go; buffers filled in vp9params.go / av1params.go from
  vp9.HeaderParser / av1video.HeaderParser headers that hw validated). On radeonsi (Mesa 25.0.7,
  Navi32): libvpx vectors 233 pass, 0 fail, 71 refused (under 64x64, profiles 1/3, 12-bit,
  a stream starting with an intra-only frame); libaom vectors 206 pass, 0 fail, 36 refused (under
  64x64, monochrome, 2 spatial layers). Film grain is applied by the driver
  (current_display_picture), or in Go (av1DriverGrain = false, show_existing_frame); both match
  libaom. Open:
  - AV1 inter frames with references of another size (dynamic resize, no key frame) decode
    wrongly on radeonsi and are refused before submission (av1RefScaling); the stream then
    continues in Go from the next key frame. No VA attribute says whether a driver does this, so
    it is off for every driver; turn it on per driver once one is known to work (Intel iHD).
  - AV1 monochrome (VA has mono_chrome; untested) and VP9 streams starting with an intra-only
    frame (the context is created only at a key frame) go to Go.
  - DONE (2026-12-25): `backend.Probe` now scans all render nodes (first node per codec/direction, matching `FindDevice`); frames are still read back synchronously (no pipelining).
  - DONE (2026-12-25): `H264Decoder.output` now releases the frame on `unmapX` error; `H264Encoder` clamps bitrates at 400 Mb/s so `uint32` VA fields cannot wrap.
- HEVC and AV1 encode (radeonsi offers both): only if WebRTC needs them.
- Max slice size (packetization-mode 0): VAEncMiscParameterTypeMaxSliceSize, then advertise
  SliceSizeLimit.
- Zero-copy: vaExportSurfaceHandle (DMA-BUF) to the compositor instead of CPU readback.
- NVIDIA: no VA driver on the lab host (a lab host has the proprietary driver without
  nvidia-vaapi-driver and no render node). NVDEC/NVENC would need a separate backend.
- Linking: importing this package makes the Linux binary dynamically linked (purego fakecgo).
  `-tags novaapi` builds the stub. The coordinator should decide whether release builds want
  that.

## MJPEG camera decode (capfix-perf, 2026-12-23)
- UVC webcams deliver 720p/1080p only as MJPEG at full rate. The pure-Go
  fast path (platform/internal/mjpeg/fast.go, decodes straight to I420,
  restart intervals in parallel) costs ~18 ms of CPU per 1080p frame on a
  Zen3 core under load (image/jpeg: ~33 ms), i.e. ~45 % of a core at
  24 fps. VA-API's VAEntrypointVLD for VAProfileJPEGBaseline (AMD VCN,
  Intel) would decode it on the GPU: worth wiring for platform/v4l2
  (decode into an NV12 surface, read back or map to I420).
- (ytperf 2026-12-24) YouTube serves AV1 (and VP9) first; VP9/AV1 VA
  decode is now wired and media/support stops hiding them per profile and
  bit depth where the device decodes them. The NV12 readback (vaDeriveImage /
  vaGetImage + FrameFromNV12 copy) is ~15% of a 1080p60 profile: handing
  NV12 to the converter without the I420 copy would halve it.

## Media helper (2026-12-24)
Since the owner decision of 2026-12-24 this backend runs only inside the sandboxed media helper
(platform/mediahelper; the browser registers a proxy under the same name). Consequences for changes here:
- Every file, device or sysfs path the backend opens must be granted by the helper policy
  (platform/mediahelper devices_linux.go: render nodes, non-USB /dev/video* codec nodes, their sysfs
  directories, /usr, /etc/libva.conf). New paths need a policy change there, or they fail with EACCES/ENOENT.
- System calls after initialisation must be in the seccomp base set (platform/helper); probing runs
  before lock-down, decoding after.
- Frames should come from hw.NewFrame/NewFrame16 (they land in the shared frame arena, zero-copy).
- `BROWSER_MEDIA_HELPER=0` runs the backend in the browser process for debugging (unsafe).
