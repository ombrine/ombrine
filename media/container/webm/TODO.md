# media/container/webm

Owner: webm agent (media video team).

## Status

- Progressive `webm.Open(src)` -> `*webm.Demuxer` (media.Demuxer) works: Tracks, Duration, ReadSample
  (SimpleBlock, BlockGroup, all lacing modes), Seek (Cues, else a bounded cluster scan). vp9core and
  others can use it for tests: `d, _ := webm.Open(src); for { s, err := d.ReadSample(); ... }` with any
  media.Source (see `memSource` in build_test.go for a 30-line complete in-memory source).
- MSE `webm.NewSegmentParser()` (media.SegmentParser) per the WebM byte stream format.
- Registered as "webm" for video/webm, audio/webm, video/x-matroska, audio/x-matroska. Chromium 150
  answers canPlayType "maybe" for all four, "probably" for `audio/x-matroska; codecs="opus"` and
  `video/x-matroska; codecs="avc1.42E01E"` (H.264 is not allowed in video/webm), and
  MediaSource.isTypeSupported is false for x-matroska: media/support decides that (see below).

## Behaviour notes

- Sample.PTS = (cluster Timestamp + block offset) * TimestampScale (* TrackTimestampScale), unshifted
  by CodecDelay, as Chromium's WebM parser (MSE buffered 0-1.021 s for an ffmpeg Opus file); CodecDelay
  is reported in Track.CodecDelay and the decoder discards that much output at the start (ffmpeg/ffprobe
  instead subtract it: the oracle test adds it back to ffprobe's pts).
  DTS = PTS (Matroska stores no DTS). Duration: BlockDuration, else DefaultDuration, laces split the
  block duration evenly; else Opus packets get their TOC duration (as Chromium); else 0. DiscardPadding (positive only) goes on the last
  lace of a BlockGroup.
- Key: SimpleBlock flag / BlockGroup without ReferenceBlock for video; audio and text are always key.
- Track.Config: nil for VP8/VP9 (CodecPrivate feature list only feeds CodecString "vp09.PP.LL.DD"),
  av1C for AV1, avcC/hvcC, AudioSpecificConfig for AAC (built from A_AAC/MPEG{2,4}/{MAIN,LC,SSR,LTP,LC/SBR}
  + SamplingFrequency/OutputSamplingFrequency/Channels when CodecPrivate is missing; SBR uses AOT 5
  hierarchical signalling), OpusHead (synthesised for mono/stereo when missing), Vorbis Xiph-laced
  headers as stored, FLAC: the 34-byte STREAMINFO body (the "fLaC" magic and block header are
  stripped), PCM: pcm.Format (A_PCM/INT/LIT, INT/BIG (8-bit = unsigned, as ffmpeg), FLOAT/IEEE).
  WebVTT (D_WEBVTT/*, S_TEXT/WEBVTT): KindText, Data = cue payload (BlockAdditions not exposed).
- Unsupported codecs (AC3, DTS, ...), unsupported ContentEncodings and codec/TrackType mismatches are
  reported with Track.Codec "" (media/README.md: consumers skip them; their samples are still delivered,
  raw). Disabled tracks (FlagEnabled 0) and track types other than video/audio/subtitle/metadata are
  dropped and their blocks skipped. Track.Encrypted for ContentEncryption tracks (frames passed through
  undecoded).
- ContentEncodings: header stripping (algo 3, prefix <= 64 bytes) is applied; zlib is accepted for
  text tracks only (256 KiB per frame cap); audio/video zlib, bzlib and lzo tracks get Codec "".
- Colour: Matrix/Primaries/Transfer copied, FullRange = Range 2; a video track without
  MatrixCoefficients gets MatrixUnspecified (2) so the zero value (Identity) is never implied.
  DisplayUnit 0 (pixels) and 3 (aspect ratio) set DisplayWidth/Height; PixelCrop* is ignored.
- Seek: Cues (the video track's cue points when present) else a scan of cluster headers (bounded
  per call, index kept); then a header-only walk finds the last video keyframe at or before t inside
  the chosen cluster(s), and ReadSample drops earlier video frames (audio from the cluster start is
  delivered). Cues behind the downloaded part: falls back to the scan; target not downloaded: ErrNeedMore.
- Open on a downloading file returns ErrNeedMore until Info + Tracks arrived. Only the first Info/Tracks
  of a Segment counts (progressive); MSE treats every Tracks as a new init segment.
- Chained segments (a second EBML header in a progressive file) end the stream.

## Tests

- `go test ./media/container/webm` runs unit tests on synthetic files (known/unknown sizes, Cues at
  front/end/none, progressive download, all lacings, BlockGroups, header stripping, encryption,
  track timestamp scale), MSE chunking (whole / 1 byte / random), and the committed clips in
  testdata/ against their ffprobe goldens (TestTestdata).
- Oracle (lab host): `WEBM_VECTORS=dir1:dir2 [WEBM_PROBES=dir] go test -run Oracle ./media/container/webm`
  compares every *.webm/*.mkv with its ffprobe golden (F.json beside it or $WEBM_PROBES/F.json):
  packet count, stream, size, MD5 of data, PTS, duration, key flag; MSE output with random chunking;
  seeking (first video sample after Seek(t) == last keyframe <= t) for files with Cues; TestOracleOneByte
  feeds files <= 400 KiB one byte at a time. Goldens:
  `ffprobe -v error -show_packets -show_data_hash MD5 -show_streams -show_format -of json F > F.json`.
  Generator scripts (scratch, not in the repo): gen.sh (ffmpeg: vp9/vp8/av1 aom+svt/h264+aac/flac/
  mp3/pcm, -dash 1, -live 1, -cluster_size_limit, -reserve_index_space, opus 5.1, 10-bit) and tiny.sh
  (the testdata clips).
- Fuzz: FuzzOpen (complete + progressive equivalence + seeks), FuzzSegmentParser (whole vs random
  chunking equivalence, Reset), FuzzLacing, FuzzEBML: 10 min each on the lab host (2026-12-23: 7.1M,
  16.0M, 25.2M and 8.8M execs), no findings. A mutation hunt found earlier progressive/complete divergences
  (duplicate Tracks), fixed: only the first Info/Tracks of a Segment counts.
- Bench (BenchmarkDemux / BenchmarkSegmentParser, 22 MB synthetic 720p file, one core): ~3.3 GB/s and
  ~3.1 GB/s (the cost is copying frame data).

## Gaps / ideas

- CueRelativePosition is not used (seek lands on the cluster start, then skips by block header).
- No resync after a damaged element (Chromium fails too); damaged files end with ErrInvalid.
- Laced audio without DefaultDuration/BlockDuration: all laces get the block PTS (ffmpeg gives NOPTS).
  Opus durations come from the TOC (as Chromium); Vorbis durations would need the setup header.
- HEVC CodecString is empty; Matroska BlockAdditions (VP9 alpha, WebVTT settings) are ignored.
- Duration is 0 when Info has none (no estimate from the last cluster/Cues).

## Cross-package needs

- DONE (stale, verified 2026-12-25: already in media/support/support.go): media/support (pipeline agent): add video/x-matroska and audio/x-matroska as progressive-only
  (mse: false) entries, allowing h264/hevc/aac/mp3/flac/pcm in addition to the WebM codecs, to match
  Chromium (codecs="avc1..." is "probably" there, "" for video/webm).
- DONE (stale, verified 2026-12-25: already in media/codec/audio/opus/audio.go): Audio (Opus) decoders: with unshifted timestamps, discard Track.CodecDelay worth of samples at the start
  (and after a Flush/seek: SeekPreRoll handling is the pipeline's), and give the first kept sample the
  first packet's PTS (Chromium AudioDiscardHelper: discarded frames do not advance the output timestamp).
