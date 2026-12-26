# media/codec/audio/g711

Owner: OPUS-ENC seat (second workload). ITU-T G.711 PCMU/PCMA.

Done: table expansion (exact Table 1a/2a values, tested for all 256
codes against the Recommendation's formulas), Sun-g711.c-compatible
compression (all 65536 int16 inputs tested), float32 paths (FLOAT2INT16
rounding, NaN maps to the negative limit, saturating), audio.Encoder and
audio.Decoder registered as "pcmu"/"pcma".

Encoder: 8 kHz mono only; frames 1-120 ms in 125 us steps (default 20
ms); n = frame bytes (always > 2, so never read as DTX). Use package
media/codec/audio/cn for comfort noise / VAD.

Decoder: defaults to 8000 Hz mono; accepts other rates/channel counts
(interleaved) for container use; trailing partial frames are dropped.

## Cross-package needs

- DONE (2026-12-25: added in media/media.go): media: add `CodecPCMU = "pcmu"` and `CodecPCMA = "pcma"` constants (this
  package uses the same strings locally). Note media/codec/audio/pcm also
  decodes A-law/mu-law via its Format config record (container use);
  the RTP path should use these names.
