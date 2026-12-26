# platform/v4l2m2m — open items

## Adapter to media/codec/video/hw
- Done: backend.go registers backend "v4l2m2m".
  - Decoders are offered for H.264 and HEVC only, the codecs with a validator in front.
  - Encoders are offered for H.264, VP8, VP9 and AV1, with MaxTemporalLayers 1.
  - The first device offering a codec serves it. The encoder opens the device at its first
    Configure.
  - Tested over fake devices (backend_test.go). No lab host has a real m2m device.
- DONE (2026-12-25, stale): `media/codec/video/hw/all/all_linux.go` already blank-imports this package.
- DONE (2026-12-25): `hwBackend.Probe` now advertises codec `Profiles` and `BitDepths` (previously `nil`, causing `hw.Capability.hasProfile` to reject every H.264/HEVC stream).
- The probe opens every /dev/videoN node (bounded at 64 nodes and 10 s). Webcams are opened
  briefly and closed.

## Later
- DONE (2026-12-25): Fill `video.Frame.Color` from the CAPTURE format (`colorspace`, `ycbcr_enc`,
  `quantization`, `xfer_func`) in `rawfmt.go`.
- DMABUF export to the compositor instead of copying into I420.
- 10-bit CAPTURE formats (P010, NV15) for HEVC Main10 / VP9 profile 2.
- Stateless (Request API) decoders: separate package or mode; needs the
  h264/hevc parsed headers as controls.
- Fast path on resolution change (reuse buffers when big enough).
- DONE (2026-12-25, stale): `ARCHITECTURE.md` already has a row for `platform/vaapi`, `platform/v4l2m2m`.

## Media helper (2026-12-24)
Since the owner decision of 2026-12-24 this backend runs only inside the sandboxed media helper
(platform/mediahelper; the browser registers a proxy under the same name). Consequences for changes here:
- Every file, device or sysfs path the backend opens must be granted by the helper policy
  (platform/mediahelper devices_linux.go: render nodes, non-USB /dev/video* codec nodes, their sysfs
  directories, /usr, /etc/libva.conf). New paths need a policy change there, or they fail with EACCES/ENOENT.
- System calls after initialisation must be in the seccomp base set (platform/helper); probing runs
  before lock-down, decoding after.
- DONE (2026-12-25): 8-bit decoded frames now allocate via `hw.NewFrame` (shared frame arena +
  memory budget) and release discarded frames on overflow/Reset/Close; 10-bit (`hw.NewFrame16`) waits on P010/NV15.
- `BROWSER_MEDIA_HELPER=0` runs the backend in the browser process for debugging (unsafe).
