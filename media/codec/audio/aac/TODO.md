# media/codec/audio/aac (+ media/container/adts)

## Cross-package needs

- media/all (pipeline agent): blank-import `browser/media/container/adts` so the ADTS container
  (audio/aac, audio/aacp, audio/x-aac; progressive Open and MSE segment parser) registers.
- Pipeline: pass `media.Track.CodecDelay` to decoders that have `SetCodecDelay(time.Duration)`
  (aac, mp3, opus and pcm all do). It could become an optional interface in
  media/codec/audio/audio.go.
- media/container/mp3 Sniff returns true for any ID3v2 tag, so ADTS files that start with ID3
  (Icecast captures, the aacPlus check files) are sniffed as MP3 if mp3 registers first. The mp3
  sniffer should check for an MPEG audio frame after the tag, as adts.Sniff does.
- media/container/mp4: AAC encoder priming (edit list media_time / iTunSMPB) is not exposed as
  Track.CodecDelay. FFmpeg and Chromium trim it (usually 1024 or 2112 samples), so our output
  starts that much earlier than theirs on MP4 files with edit lists.

## Known gaps

- SBR with 960-sample frames: the core is decoded without SBR. FFmpeg does not support it either.
- AAC Main/SSR/LTP and the error resilient object types are not supported. Coupling channel
  elements are parsed and ignored (FFmpeg applies them; streams that use them are very rare).
- A stereo configuration (chcfg 2) that carries only one SCE per frame is decoded as left = SCE
  and right = silence. FFmpeg reports "ChannelElement 0.1 missing" and its right channel holds
  stale data.
- When a PS frame has errors, FFmpeg's error handling is matched, but a few hostile streams (the
  faad hang-regression files) still differ from FFmpeg after the frames it rejects.

## Leftovers

- sbr_stub_tmp.go holds only `package aac`. It was created by mistake and can be deleted
  (agents cannot delete files).
