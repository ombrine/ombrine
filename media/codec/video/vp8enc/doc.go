// Package vp8enc is a small real-time VP8 encoder (RFC 6386) for WebRTC
// senders: Jitsi, Whereby and Meet send VP8 and most GPUs cannot encode
// it, so this is the one software video encoder the browser ships (user
// decision 2026-12-23). It implements video.Encoder and registers (AccelGo) as the
// software VP8 backend of the hardware/OS codec registry
// (media/codec/video/hw), which prefers a hardware VP8 encoder when the
// capability probe reports one.
//
// Owner: VP8-ENC seat (videoconferencing design). Reads the decoder
// package media/codec/video/vp8 only in tests.
//
// Scope (libvpx realtime mode subset):
//
//   - I420 input of any size from 1x1 to 16383x16383 (media limits apply);
//     key frames and inter frames predicting from the last frame, the
//     golden frame (long-term reference, refreshed periodically, used for
//     recovery: RequestRecovery) and, with three temporal layers, the
//     altref frame;
//   - intra modes DC/V/H/TM (16x16 and chroma) and B_PRED (all ten 4x4
//     modes at speeds 0-1, four at 2-3); inter modes ZEROMV, NEARESTMV,
//     NEARMV and NEWMV (no SPLITMV);
//   - motion search: hexagon then small diamond on full pixels from the
//     best of zero, the near vectors and the co-located vector of the
//     previous frame, then half- and quarter-pixel steps on the bilinear
//     approximation (libvpx's sub-pixel variance);
//   - forward DCT/WHT (libvpx dct.c), dead-zone quantiser with zero-run
//     boost (libvpx vp8_regular_quantize_b), per-frame coefficient
//     probability updates, 1-8 token partitions, loop filter level chosen
//     by filtering sample rows at candidate levels, libvpx's default
//     reference/mode filter deltas;
//   - error resilience: refresh_entropy_probs is 0 in every frame, so
//     each frame decodes from the default probabilities (no cross-frame
//     probability state), as libvpx's error-resilient mode;
//   - CBR rate control (ratecontrol.go): buffer model (1 s, optimal
//     600 ms), per-frame bitrate and frame rate from SetRates, frame
//     dropping below 30 % of the optimal level and on gross overshoot, key
//     frames capped at 900 % of the average frame;
//   - temporal layers L1T2 and L1T3 with WebRTC's 60/40 and 40/20/40 bit
//     splits; EncodedFrame.TemporalID, LayerSync and Droppable describe
//     each frame for the RTP layer and SFUs;
//   - resolution changes through Configure (next frame is a key frame);
//   - row-parallel encoding and loop filtering (wavefront, Threads up to
//     16; output is identical for any thread count) and parallel token
//     partition packing.
//
// Speed: SetSpeed 0-3, or automatic (the default) from the measured
// encode time against the frame interval.
//
// Bit-exactness: the reconstruction uses the decoder's inverse
// transforms, predictors, 6-tap filters and loop filter (copied from
// media/codec/video/vp8 with attribution; constant tables from RFC 6386
// and libvpx, BSD-3-Clause, Copyright (c) 2010 The WebM project authors).
// Tests decode every encoded frame with our decoder and compare it with
// the encoder's reconstruction; libvpx's vpxdec and Chromium's WebCodecs
// decoder produce the same pictures (see TODO.md).
//
// Robustness: frames are validated with video.CheckI420; Configure
// rejects sizes, rates and layer counts out of range; Encode and
// Configure recover panics into errors (video.Guard), including panics in
// row workers; loops are bounded by the frame size. FuzzEncode drives
// hostile sizes, contents and control sequences.
package vp8enc
