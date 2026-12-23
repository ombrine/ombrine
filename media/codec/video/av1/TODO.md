# media/codec/video/av1 TODO

- Pipeline (owner of the code that builds decoders from media.Track): call
  `(*av1.Decoder).SetContainerColor(track.Color)` after creating the AV1 decoder
  (type-assert on `interface{ SetContainerColor(media.ColorInfo) }`) so streams
  whose sequence header leaves colour unspecified (2) use the container's MP4 colr /
  Matroska Colour. video.Decoder has no way to pass it today.
