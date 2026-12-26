# media/codec/video/av1 TODO

- DONE (stale, verified 2026-12-25: media/pipeline/workers.go calls video.ContainerColorSetter): Pipeline (owner of the code that builds decoders from media.Track): call
  `(*av1.Decoder).SetContainerColor(track.Color)` after creating the AV1 decoder
  (type-assert on `interface{ SetContainerColor(media.ColorInfo) }`) so streams
  whose sequence header leaves colour unspecified (2) use the container's MP4 colr /
  Matroska Colour. video.Decoder has no way to pass it today.

- Threading (2026-12-23): Options.Threads (default video.DefaultThreads()) is passed to the core,
  which decodes each frame with a parse/reconstruct wavefront plus pipelined post filters
  (imagecodec/internal/avif/TODO.md, "Threading"). Zero added delay: Decode stays synchronous, no
  frames are held back, so Flush returns nothing extra. 1080p30 bench clips decode at ~70 fps with 8
  threads on the lab host (~17 fps single-threaded).
