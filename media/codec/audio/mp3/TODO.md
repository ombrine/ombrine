# media/codec/audio/mp3

Owner: audio agent (audio-mp3flac sub-agent). Also owns media/container/mp3.

Decoder: MPEG-1/2/2.5 Layer III (port of the public-domain minimp3 with
explicit bounds), Layers I and II. Config is ignored (empty). Output is
always the channel count given to Configure (1 or 2; mono streams are
upmixed / stereo downmixed when the stream switches); DecodeFrame returns
the native channel count.

## Cross-package needs

- DONE (stale, verified 2026-12-25: audio.CodecDelaySetter exists in audio.go): media/codec/audio/audio.go: optional interface for SetCodecDelay (see
  ../pcm/TODO.md). The mp3 container sets Track.CodecDelay to the LAME
  encoder delay + 529 decoder samples and DiscardPadding on the last
  sample (gapless, as FFmpeg/Chromium).

## Leftovers

- MPEG-2.5 Layer I/II and free-format Layer I/II are decoded but have no
  reference vectors.
- Not bit-identical to FFmpeg's float decoder (different IMDCT/synthesis
  rounding): RMS error ~2e-7, within the ISO 11172-4 full-accuracy limit.
