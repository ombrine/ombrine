# media/codec/audio/opus

Owner: audio agent (opus sub-agent). Pure-Go Opus decoder: see doc.go.

Cross-package needs:
- DONE (stale, verified 2026-12-25: media/container/ogg exists): media/container: Opus in Ogg needs an Ogg demuxer (only ADTS exists today); WebM CodecPrivate and MP4 dOps
  (converted to OpusHead layout) feed Decoder.Configure. Opus tests here use a tiny Ogg reader in ogg_test.go.
- DONE (stale, verified 2026-12-25: audio.CodecDelaySetter exists in audio.go): media/codec/audio (audio.go): Configure does not receive media.Track.CodecDelay. Decoder.SetCodecDelay exists
  (as in the pcm decoder); an optional interface in audio.go (e.g. `interface{ SetCodecDelay(time.Duration) }`)
  would let the pipeline set it generically. The OpusHead pre-skip is used either way (the larger wins).
- DONE (stale, verified 2026-12-25: audio.go follows Chromium AudioDiscardHelper; discarded pre-skip does not advance PTS): Pipeline: Buffer.PTS = Sample.PTS + trimmed pre-skip (same convention as the pcm decoder). With Matroska the
  block timestamps include CodecDelay, so the pipeline (or container) must subtract CodecDelay if it wants the
  first audible sample at t=0; with MP4 edit lists the container handles it.
- Pipeline: on a missing packet, Decoder.ConcealFEC(next, gap) uses the next packet's in-band FEC (LBRR) when
  present; Conceal(gap) (audio.Concealer) runs plain PLC.

Leftovers:
- Mapping family 3 (ambisonics with demixing matrix) is rejected as unsupported; family 2 is decoded as discrete
  channels (no layout beyond DefaultLayout for the channel count).
- libopus 1.5 neural extensions (deep PLC, DRED, OSCE) are not implemented (not normative).
- Streams that feed no output channel are skipped (framing parsed, not decoded): their final range is not
  included in MultistreamDecoder.FinalRange (libopus decodes them).

## Encoder (enc_*.go, internal/{silk,celt}/enc_*.go, internal/ec/enc.go; owner: videoconf OPUS-ENC seat)

Port of the libopus 1.5.2 encoder: opus_encoder.c and analysis.c/mlp.c (float build), the float CELT encoder,
the fixed-point SILK encoder. StreamEncoder is the raw API; AudioEncoder implements audio.Encoder (registered
for media.CodecOpus). RED (RFC 2198) packing: REDEncoder/ParseRED.

Status and thresholds:
- CELT-only and the Opus layer on CELT paths (restricted-lowdelay, forced CELT, 2.5 to 60 ms, mono/stereo,
  16/48 kHz, CBR/VBR/CVBR, complexity 5 to 10 with tonality analysis) are bit-exact with libopus 1.5.2 float
  (built with FLOAT_APPROX, the x86/ARM default) on 23 reference streams (TestEncoderMatchesReference,
  OPUSENC_REF-gated; the reference files are lab-only, produced by a harness linked against libopus).
- SILK/hybrid packets are not bit-exact with the float libopus build by design (float SILK there, fixed-point
  SILK here); the SILK encoder itself is checked bit-exact against silk_Encode of the fixed-point build in
  internal/silk. Quality vs libopus float (opus_compare weighted error against the input, same bytes within
  1 to 6%): ratio 0.51 to 1.08 (TestEncoderQualityVsReference).
- Every packet decodes with our decoder to the same final range (round-trip tests, FuzzOpusEncode).
- Speed (Ryzen 7 5700G, loaded host): VoIP 48 kHz mono 32 kb/s c9 0.43 ms/20 ms frame (2.1% of a core;
  libopus without intrinsics 0.28 ms); CELT 48 kHz mono 64 kb/s 0.16 ms (libopus 0.13 ms). 0 allocs/frame.
- In-band FEC: lost-frame SNR 14 to 15 dB from LBRR vs 5 dB PLC (TestEncoderFECRecovery). DTX: SILK DTX
  (complexity < 7) and Opus DTX (analysis) both emit 1-byte frames after 200 ms, refresh every 400 ms.

Leftovers:
- No DRED, no surround/multistream encoder, no OPUS_SET_EXPERT_FRAME_DURATION (frame size is the argument).
- SILK encoder speed: ~1.5x libopus; NSQ/pitch/LPC loops are the hot spots if the 0.5 ms budget gets tight.
- Chromium interop (concealedSamples=0, FEC recovery in Chromium) waits for internal/rtctest signal pages.
