# vp8enc TODO

Status (2026-12-23): complete real-time encoder; see doc.go for scope.

## Verification done
- Every test frame is decoded by media/codec/video/vp8 and compared with the encoder's reconstruction
  (sizes 1x1..176x144, odd sizes, 1-3 threads, all speeds, temporal layers decoded at every layer, recovery,
  resize, first-partition overflow fallback). FuzzEncode checks the same on hostile input.
- libvpx vpxdec --i420 --md5 gives the same MD5 as our decoder for 17 rate-controlled clip encodes
  (foreman/park/mobile, CIF to 720p, 4 threads).
- Chromium WebCodecs VideoDecoder('vp8') output (copyTo I420, SHA-256 per frame) equals our decoder's for
  360p/720p multi-thread and multi-partition streams, L1T3, odd size with forced keys, recovery and
  rate jumps, resize, q0 and q127 (TestWriteInteropPage writes the page).

## Next steps
- Quality: SPLITMV (helps low-rate, detailed motion), segmentation-based adaptive quantisation (static
  background), rate-distortion optimised quantisation (trellis). Each is ~0.3-0.8 dB in libvpx realtime.
- Rate control: models over/undershoot on scene cuts at 720p speed 3 (park720 2 Mb/s at speed 3: +12 %);
  per-layer buffer models (now one buffer with layer weights).
- Speed: SAD/SATD are plain Go (no SIMD without assembly); a 2x2-subsampled first motion search stage or
  a multi-resolution search would roughly halve the motion search time.
- Spatial scaling on CPU overload (encode a lower resolution) belongs to rtc/pc (needs a scaler, then
  Configure with the new size).
- Altref noise reduction / temporal denoising: not planned.

## Cross-package
- Done: media/all imports this package; hw has AccelGo (never filtered by policy), per-backend size limits, and
  forwards RequestRecovery/SetSpeed (hw.RecoveryRequester, hw.SpeedSetter).
- rtc/pc: use RequestRecovery on loss reports where a key frame is not required (not wired yet).
