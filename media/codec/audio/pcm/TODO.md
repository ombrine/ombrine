# media/codec/audio/pcm

Owner: audio agent (audio-mp3flac sub-agent). Also owns media/container/wav.

## Config record (media.Track.Config for media.CodecPCM)

`pcm.Format{Encoding, Channels, Layout}.Encode()` (12 bytes, see pcm.go);
`pcm.ParseConfig` reads it. An empty Config means s16le with the channel
count passed to Configure. Container owners map their formats as follows
(mp4/webm already do; listed here as the reference):

- MP4/QuickTime: `sowt` S16LE (or by sample size: 8-bit S8, 24 S24LE, 32
  S32LE), `twos` S16BE (8-bit S8, 24 S24BE, 32 S32BE), `raw ` U8, `in24`
  S24BE/LE (`enda`), `in32` S32BE/LE, `fl32` F32BE/LE, `fl64` F64BE/LE,
  `alaw` ALaw, `ulaw` MuLaw, `lpcm` from the v2 flags (float, big-endian,
  signed, bits), `ipcm`/`fpcm` from `pcmC` (format_flags bit 0 = little
  endian, PCM_sample_size).
- Matroska/WebM: `A_PCM/INT/LIT` S16LE/S24LE/S32LE, 8-bit U8 (as FFmpeg);
  `A_PCM/INT/BIG` S16BE/S24BE/S32BE, 8-bit U8 (FFmpeg) ; `A_PCM/FLOAT/IEEE`
  F32LE/F64LE by BitDepth.
- Layout: WAVE dwChannelMask bits when the container has them, else 0
  (decoder uses audio.DefaultLayout). Samples need not be frame-aligned
  per packet boundary, but a trailing partial frame in a packet is dropped.

## Cross-package needs

- DONE (2026-12-25: updated in media/media.go): media/media.go (media agent): the CodecPCM comment says "PCMConfig ...
  (see PCMFormat)"; there is no such type. Please point it at
  `pcm.Format` / `pcm.ParseConfig` in media/codec/audio/pcm.
- DONE (stale, verified 2026-12-25: audio.CodecDelaySetter exists in audio.go): media/codec/audio/audio.go (audio agent): mp3, flac and pcm decoders
  (like aac/opus) implement `SetCodecDelay(time.Duration)` to honour
  Track.CodecDelay; please add an optional interface (e.g.
  `audio.CodecDelaySetter`) so the player can call it generically.

## Leftovers

- No ADPCM (IMA/MS) or GSM in WAV; 12/20-bit containers are read as their
  storage width (correct, low bits zero).
