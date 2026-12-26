# media/codec/audio/flac

Owner: audio agent (audio-mp3flac sub-agent). Also owns media/container/flac.

Config: 34-byte STREAMINFO (also "fLaC"+metadata blocks, metadata blocks
alone, or the MP4 dfLa box body). Bit-exact decoder; the decoder
follows each frame's channels / bit depth / rate even when they differ
from STREAMINFO. The container takes the first frame as the reference
and treats frames with other channels / bit depth / rate as non-frames
(skipped), so mid-stream format changes (IETF "uncommon" 01-04) play only
the part matching the first frame.

## Cross-package needs

- DONE (stale, verified 2026-12-25: audio.CodecDelaySetter exists in audio.go): media/codec/audio/audio.go: optional interface for SetCodecDelay (see
  ../pcm/TODO.md).

## Leftovers

- Sample rates above media.MaxSampleRate (e.g. 768 kHz) are rejected.
- DONE (2026-12-25): Raw FLAC streams without the "fLaC" marker (starting at a frame header,
  verified by frame CRC-16) are now opened by media/container/flac (`flac.go`).
- MD5 of STREAMINFO is not verified during playback (tests do it).
