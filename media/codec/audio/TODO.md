# media/codec/audio — status and cross-package notes (audio agent)

Packages (audio agent): `media/codec/audio` (Decoder interface, Buffer, Layout, Guard, errors; the
interface itself was written by the pipeline agent), `.../opus`, `.../aac`, `.../vorbis`, `.../mp3`,
`.../flac`, `.../pcm`, `.../resample`, `.../mix`; audio-only containers `media/container/{ogg,adts,mp3,
flac,wav}`; `media/webaudio` (Web Audio engine) and `webapi/webaudio.go` (its bindings); platform audio
output (`platform/internal/ptypes/audio.go`, `platform/audio*.go`, `platform/pulse`,
`platform/headless/audio.go`, `platform/windows/audio_windows.go`, `platform/darwin/audio_darwin.go`).

## Conventions
- PCM: interleaved float32, nominal [-1, 1], not clipped by decoders; channels in WAVE/SMPTE order
  (FL FR FC LFE BL BR FLC FRC BC SL SR), `Buffer.Layout` says which (0 = DefaultLayout).
- Decoders never panic (Guard at the boundary is defence in depth only); every allocation is bounded
  by the packet size and configured format.

## Resampler and mixer (for the pipeline)
- `resample.New(ch, inRate, outRate)`: polyphase Kaiser-windowed sinc, 128 taps at full band, flat to
  ~0.92 Nyquist, > 90 dB stopband; exact phase tables for common rate pairs; streaming
  (`Process`/`Flush`/`Reset`), time aligned (no group delay). ~7 ms CPU per second of stereo
  44.1k->48k on a laptop core.
- `mix.New(inCh, inLayout, outCh, outLayout)`: Chromium's ChannelMixingMatrix rules (mono up-mix at
  unity, stereo->mono at 1/2, everything else folded at 1/sqrt2, LFE kept), fast paths for identity,
  remap, stereo->mono.

- `stretch.New(ch, rate)`: WSOLA tempo change with preserved pitch (Chromium's AudioRendererAlgorithm
  approach: 20 ms Hann windows, +-15 ms similarity search), silence outside [0.5, 4] like Chromium;
  streaming, `Buffered()` reports the held-back input for the clock mapping. ~14 ms CPU per second of
  48k stereo at 1.5x.

## Requests to the pipeline agent (media/pipeline, engine media glue, webapi/media.go)
- (done) engine: `MediaHost.OpenAudio` uses `platform.OpenAudioOrSilent`.
- pipeline: open the output at the decoder's rate (PulseAudio/WASAPI/AudioQueue all convert), or
  resample with `resample` if a fixed device rate is wanted; down-mix > 2 channels with `mix` when the
  device has fewer channels (`platform.AudioStream.Config()`).
- pipeline: replace the per-buffer linear varispeed (`stretch` in media/pipeline/workers.go: shifts
  pitch and clicks at buffer boundaries) with one `stretch.Stretcher` per output stream when
  preservesPitch is true (the default), and `resample` (in rate = round(rate*playbackRate)) when false.
- pipeline: before `dec.Configure`, call `if s, ok := dec.(audio.CodecDelaySetter); ok {
  s.SetCodecDelay(track.CodecDelay) }` (encoder delay for AAC/MP3 in MP4, Opus pre-skip in MP4).
  Seeking: the pipeline's `SeekPreRoll` subtraction is the only one (ogg no longer subtracts it).
- (done) webapi/media.go routes element audio through `w.mediaAudioRoute` (MediaElementAudioSourceNode).

## Requests to the video agent (media/container/mp4) and the media.go owner
- mp4: expose AAC/MP3 encoder priming (the edit list's media_time of the first edit, or iTunSMPB)
  as `Track.CodecDelay`, with the trailing padding as DiscardPadding on the last sample; the decoders
  trim it through `audio.CodecDelaySetter`. Three FFmpeg comparison files differ by exactly 1024
  samples until then.
- DONE (2026-12-25: updated in media/media.go): media.go: the `CodecPCM` comment names a nonexistent "PCMFormat"; the record is `pcm.Format`
  (`pcm.ParseConfig` / `Format.Encode`).

## Known gaps (audio)
- Chained Ogg: seek/duration cover the first link only; a chained Opus link's pre-skip is not
  trimmed (no in-band OpusHead in the decoder); `media.Demuxer` cannot signal a format change.
- AAC: Main/SSR/LTP and ER object types, SBR with 960-sample frames.
- FLAC mid-stream format changes; WAV ADPCM.
- Web Audio: DynamicsCompressor detector differs from Chromium's (fingerprint hashes differ).
