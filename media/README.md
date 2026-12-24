# media/ — containers, codecs and playback (pure Go)

All media bytes are hostile input, parsed by our own memory-safe Go code (no C codecs, no OS codecs).
Shared types live in package `media` (media.go, container.go, ranges.go); see media/TODO.md for owners.

## Package map

| Package | Owner | Purpose |
|---|---|---|
| `media` | shared | Track, Sample, ColorInfo, limits, errors; Source/Demuxer/SegmentParser interfaces and the container registry; time Ranges |
| `media/container/mp4` | video agent | ISO BMFF: progressive MP4 (moov sample tables) and fragmented MP4 (moof/traf/trun, MSE byte stream format) |
| `media/container/webm` | video agent | Matroska/WebM: EBML, Tracks, Clusters, SimpleBlock/BlockGroup, Xiph/EBML/fixed lacing, Cues; MSE byte stream format |
| `media/codec/video` | video agent | Decoder interface, Frame, registry + Caps, RFC 6381 codec-string parsing, YUV->RGBA conversion (yuv.go) |
| `media/codec/video/vp9` | video agent | VP9 decoder, profiles 0-3 at 8/10-bit (internal/itx, lf, ipred, mc hold the DSP kernels) |
| `media/codec/video/av1` | video agent | Adapter over imagecodec/av1video (the AVIF AV1 decoder extended with inter frames) |
| `media/codec/audio/...` | audio agent | Audio Decoder interface and opus/aac/vorbis/mp3/flac/pcm decoders |
| `media/mse`, `media/pipeline`, ... | pipeline agent | MediaSource, playback pipeline, A/V sync |
| `media/recorder` | recording | MediaRecorder's Go side: track sinks, encoding off the producer goroutines, Chromium's mimeType rules |
| `media/container/webmmux`, `media/container/mp4mux` | recording | WebM/Matroska (live, finalized when delivered whole) and fragmented MP4 writers |

## Containers (contract)

Each container package registers a `media.ContainerFormat` from `init` (name, MIME types, `Sniff`,
`Open` for progressive files, `NewSegmentParser` for MSE byte streams). The pipeline blank-imports
`media/all` so every container and codec registers once.

- Track: canonical `Codec` name (media.Codec*), `CodecString` (RFC 6381 when derivable), `Config`
  (codec configuration, normalised so decoders see one format per codec, see below), sizes / sample
  rate / channels, `ColorInfo` (MP4 `colr nclx`, Matroska `Colour`), `CodecDelay`/`SeekPreRoll`.
- Sample: `Track` (= Track.ID), `PTS`/`DTS`/`Duration` as time.Duration, `Key` (sync sample /
  keyframe flag), `Data` (owned by the receiver), `DiscardPadding`.
- Config by codec:
  - vp8/vp9: nil or ignored (MP4 vpcC / WebM CodecPrivate feature list are informative only);
  - av1: the AV1CodecConfigurationRecord (av1C payload == WebM CodecPrivate), configOBUs may hold the
    sequence header;
  - h264: avcC; hevc: hvcC;
  - aac: AudioSpecificConfig; opus: OpusHead layout (MP4 dOps converted); flac: the 34-byte
    STREAMINFO body (no "fLaC" marker, no block header); vorbis: the three headers Xiph-laced (as
    Matroska CodecPrivate); pcm: the pcm.Format record (see media.go CodecPCM).
  - Track.Codec "" = codec we do not know: skip the track (MSE: isTypeSupported / append error).
- Timing follows Chromium's parsers: MP4 applies the first edit-list entry to every track (AAC/MP3
  priming and Opus pre-skip arrive with negative PTS; a leading empty edit delays the track); WebM
  keeps raw block timestamps (Opus too; Track.CodecDelay set, durations from the Opus TOC when the
  block has none). Audio decoders behave like Chromium's AudioDiscardHelper: trim CodecDelay (Opus:
  max(CodecDelay, pre-skip)) from the front of the stream WITHOUT advancing the output PTS, discard
  SeekPreRoll after a seek, trim DiscardPadding at the end; the MSE frame processor does append-window
  trimming like Chromium. Fragmented files without an edit list may start at a non-zero PTS.
- MP4 AV1 tracks muxed with empty_moov may carry an empty av1C: Config is nil and CodecString "av01";
  the AV1 decoder takes the sequence header from the first key frame's OBUs.
- Limits: media.MaxSampleSize per sample, media.MaxTracks, index sizes bounded by the input size;
  incremental parsers buffer at most one top-level element / box (bounded) and return
  `media.ErrNeedMore` on progressive sources that have not downloaded the bytes yet.
- Encrypted (CENC / WebM ContentEncryption) tracks are reported but samples are not decodable;
  the pipeline answers MEDIA_ERR_SRC_NOT_SUPPORTED for them (no EME).

## Video decoders (contract)

`video.Decoder`: `Configure(cfg, w, h)`, `Decode(media.Sample) ([]*video.Frame, error)`,
`Flush() []*video.Frame`, `Close()`. Create with `video.New(codec)` or `video.NewWithOptions(codec,
video.Options{Threads: n, ...})`. `video.SupportsCodecString("vp09.02.10.10")` answers
canPlayType / isTypeSupported from each decoder's registered `Caps` (profiles, bit depths).

- After creating a decoder, if it implements `video.ContainerColorSetter`, call
  `SetContainerColor(track.Color)` (used when the bitstream's colour description is unspecified).
- AV1 (`media/codec/video/av1` over `imagecodec/av1video`): Configure takes the av1C record; a sample
  is one temporal unit (low-overhead OBUs; hidden frames and show_existing_frame handled, operating
  point 0, highest spatial layer output); film grain applied to output only; 8-bit output in pooled
  byte planes, 10/12-bit in Y16/U16/V16 without copying.
- One goroutine drives a decoder; decoders use up to `Options.Threads` internal workers (VP9: tile
  columns and loop-filter rows; AV1: tiles and post-filter rows).
- Frame: planar YUV, `Y/U/V []byte` (8-bit) or `Y16/U16/V16 []uint16` (10/12-bit), `YStride`,
  `UVStride`, `ChromaShiftX/Y`, `BitDepth`, `Width/Height` (visible), `DisplayWidth/Height`
  (render size), `PTS`, `Duration`, `Color` (bitstream colour config, falling back to the container's).
  Frames are immutable and may be copied by value (copies share one release); call `Frame.Release()` when done so the decoder can recycle the buffers
  (optional: unreleased frames are garbage collected). `Frame.Bytes()` is the budget charge.
- Errors wrap `video.ErrCorrupt` / `ErrUnsupported` / `ErrTooLarge` (themselves wrapping the media
  sentinels); `ErrNeedKeyFrame` before the first key frame. A decoder stays usable after an error.
  Decoders recover panics at the boundary (`video.Guard`) as defence in depth only.
- Painting: `video.ToRGBA(dst, f)` (frame size) and `video.ToRGBAScaled(dst, rect, f)` (one-pass
  scale, for object-fit) convert with the frame's matrix (BT.601/709/2020, unspecified = 709 for
  >= 720 lines, else 601) and range (limited/full), 8/10/12-bit, in parallel; output is opaque RGBA.
