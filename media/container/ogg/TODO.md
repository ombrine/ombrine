# media/container/ogg

Ogg demuxer (owner: audio-vorbis sub-agent of the audio agent). Vorbis, Opus and FLAC-in-Ogg audio;
other logical streams (Theora, Skeleton, ...) are skipped.

Conventions:
- Track.Config: Vorbis = the three headers Xiph-laced (comment header replaced by an empty one);
  Opus = OpusHead; FLAC = the 34-byte STREAMINFO (as media/container/flac).
- Sample.PTS: start of the audio the packet decodes to (Vorbis: prev/4 + cur/4 samples; the first packet
  has duration 0). Opus PTS = (granule - pre-skip)/48 kHz, so the first packet starts at -pre-skip and
  Track.CodecDelay = pre-skip (the decoder trims it and its output starts at 0), as FFmpeg reports.
- End trimming of the last page -> Sample.DiscardPadding (distributed backwards when it exceeds the last
  packet). A single-page stream whose granule is below the packet total is end-trimmed from 0.
- Seek does not subtract the Opus 80 ms pre-roll: Track.SeekPreRoll is set and the pipeline subtracts it (as for webm/mp4).

Cross-package needs:
- media (Demuxer interface): no way to report a mid-stream format change. Chained links continue on the
  same track only when the codec allows it: Vorbis links pass their header packets in-band (the Vorbis
  decoder reconfigures; Buffer reports the new rate/channels); Opus/FLAC links must keep rate/channels
  (Opus: also no pre-skip trimming of the new link, the opus decoder has no in-band OpusHead support).
  Other links are dropped. A Demuxer "format changed" event (or new-track notification) would fix this.

Leftovers:
- Seek and Duration only cover the first link of a chained file (duration 0 when the tail belongs to
  another link; seeking past the first link lands at its end and plays on).
- Seek bisects on the first track; other tracks start from the same page.
