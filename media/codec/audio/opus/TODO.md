# media/codec/audio/opus

Owner: audio agent (opus sub-agent). Pure-Go Opus decoder: see doc.go.

Cross-package needs:
- media/container: Opus in Ogg needs an Ogg demuxer (only ADTS exists today); WebM CodecPrivate and MP4 dOps
  (converted to OpusHead layout) feed Decoder.Configure. Opus tests here use a tiny Ogg reader in ogg_test.go.
- media/codec/audio (audio.go): Configure does not receive media.Track.CodecDelay. Decoder.SetCodecDelay exists
  (as in the pcm decoder); an optional interface in audio.go (e.g. `interface{ SetCodecDelay(time.Duration) }`)
  would let the pipeline set it generically. The OpusHead pre-skip is used either way (the larger wins).
- Pipeline: Buffer.PTS = Sample.PTS + trimmed pre-skip (same convention as the pcm decoder). With Matroska the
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
