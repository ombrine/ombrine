# media/container/mp4

ISO BMFF demuxer (MP4 / M4A / M4V / QuickTime-style MOV / fragmented MP4) and the MSE ISO BMFF byte
stream parser. Owner: video team (mp4 agent).

## Status

Registered as `mp4` for video/mp4, audio/mp4, audio/x-m4a, video/x-m4v (Chromium's set; video/quicktime
is not a Chromium MIME type, MOV files still play when sniffed). `Sniff` accepts ftyp/styp files (not
HEIF/AVIF image brands unless an mp4/iso/dash compatible brand is listed) and ftyp-less QuickTime files.

Progressive (`Open` -> `*Demuxer`):
- top-level scan (ftyp, moov anywhere incl. at the end, sidx, first moof), 32/64-bit and size-0 boxes,
  `media.ErrNeedMore` while the needed bytes are not downloaded (nothing is allocated before the bytes
  exist).
- moov: mvhd, trak/tkhd/edts/elst, mdia/mdhd (timescale, duration, language)/hdlr (vide/soun only),
  stbl/stsd first entry, mvex/mehd/trex.
- sample entries: avc1/avc3 (avcC), hvc1/hev1 (hvcC, Annex E codec string), vp09 (vpcC: codec string and
  colour), vp08, av01 (av1C, "av01.P.LLT.DD"), mp4a/esds (OTI 0x40 + 0x66-0x68 AAC with ASC -> rate/channels
  and "mp4a.40.<aot>", 0x69/0x6B MP3), .mp3, Opus (dOps -> OpusHead, CodecDelay = pre-skip, SeekPreRoll 80
  ms), fLaC (dfLa -> 34-byte STREAMINFO), PCM sowt/twos/raw/NONE/in24/in32/fl32/fl64/alaw/ulaw/lpcm (QT v2
  flags)/ipcm/fpcm (pcmC) -> `pcm.Format` record; QuickTime sound description v1/v2 and `wave`
  nesting; srat; encv/enca via sinf/frma (Track.Encrypted, Codec = original); colr nclx/nclc -> Color;
  pasp -> DisplayWidth/Height (Chromium natural-size rule). Unsupported codecs: track reported with
  Codec "" and CodecString = fourcc / "mp4a.XX".
- sample tables expanded once in O(samples + chunks): stts, ctts (v0 read as signed like FFmpeg/Chromium,
  v1 signed), stss (absent = all sync; audio always sync), stsc, stsz/stz2 (4/8/16-bit), stco/co64.
  PCM frames are grouped per chunk into samples of <= 4096 frames.
- timing (Chromium TrackRunIterator): DTS/PTS minus the media time of the first non-empty edit, plus a
  leading empty edit's duration (presentation delay); further entries are ignored. B-frame streams
  start at PTS 0; AAC/MP3 priming samples get negative PTS; Opus first PTS = -pre-skip when the elst
  says so (Chromium has no Opus special case: edit shift, and codec_delay = dOps PreSkip).
- interleaved read order across tracks by file offset; truncated files end with io.EOF.
- Seek: governing track = first video track; last sync sample with PTS <= t, other tracks start at their
  last sync sample <= that key's PTS; Seek(t <= first key) restarts every track at sample 0 (keeps
  priming).
- fragmented files read progressively (moof/traf/tfhd/tfdt/trun + mdat, also after a non-empty moov);
  seeking uses sidx (one level, reference_type 0) when present, else indexes moofs by scanning forward;
  Duration from mvhd, else mehd, else track durations, else (complete fragmented files) the end of
  the last sample found by indexing up to 4096 moofs at Open (a sidx may index one segment only).

MSE (`NewSegmentParser`): init segment = moov (ftyp/styp/sidx/emsg/prft/free/skip/uuid/mfra skipped,
streamed without buffering); media segments moof + mdat(s); trun data_offset, default-base-is-moof /
base_data_offset / ISO "end of previous traf" base, tfhd defaults over trex defaults, first_sample_flags,
sync = !sample_is_non_sync_sample, composition offsets (signed), tfdt v0/v1 (absent: continues from the
previous fragment), several trafs and truns per moof, senc/saiz/saio/sbgp/sgpd tolerated. Buffers at most
one moov (64 MiB cap) or moof (16 MiB cap) plus one sample (media.MaxSampleSize); mdat payloads are
streamed. Errors: media segment before init, traf of an unknown track, size-0 boxes, sample data outside
the following mdat(s), moof before the previous fragment's data arrived, caps exceeded. Reset() drops
partial state, keeps the last init segment. Identical output for any chunking (tested 1/3/7/100/1000/4096
byte chunks, fuzzed with random chunking).

Limits: MaxMoovSize 64 MiB, MaxMoofSize 16 MiB, MaxSamples 4M expanded table entries (all tracks) and
the file size (complete sources: one byte per sample), per moof min(1M, 128K + moof bytes) samples,
media.MaxTracks tracks, 64K top-level boxes before the moov. Every count is checked against the bytes
holding it before allocation; public entry points recover panics (defence in depth).

## Tests

- golden_test.go: per-packet comparison (PTS/DTS in track ticks minus the edit offset, duration, size,
  key flag, MD5 of the data) against `ffprobe -ignore_editlist 1 -show_packets -show_data_hash MD5`
  goldens (testdata/*.golden; FFmpeg's DTS shift for negative ctts and its frame_size durations for
  fragmented audio are allowed for). Fragmented files are also run through the segment parser in 0/1/7/
  4096-byte chunks against the same golden. `MP4_VECTORS=dir` runs every `FILE` + `FILE.golden` there.
- mp4_test.go: registration/sniffing, track metadata (codec strings, OpusHead, STREAMINFO, PCM record,
  colr/pasp), edit-list shift, interleaving, progressive download with ErrNeedMore equivalence, Seek
  (tables and fragments), segment parser errors / Reset / DASH chunking, encrypted entries (box tree
  rewrite), hostile stsz/trun counts.
- fuzz_test.go: FuzzOpen (full and half-downloaded sources, reads + seeks), FuzzSegmentParser (whole vs
  random chunking must agree), FuzzBoxes (moov/moof/sample-entry/descriptor parsers). A watchdog turns
  inputs slower than 20 s into crashers with goroutine stacks.
- Fuzzed on the lab host 2026-12-23 (nice 19, -parallel 2, heavily loaded host): FuzzSegmentParser 15 min
  (9.5M execs) + 6 min, FuzzOpen 15 min (11.7M), FuzzBoxes 16 min (7.8M); no findings after the moof
  sample-count cap / sorted-check fix.
- 185k packets of $MP4_VECTORS-style remuxed AV1 1080p/720p clips and 20-minute H.264+AAC files
  (progressive and fragmented) match ffprobe exactly.
- bench_test.go: BenchmarkOpen/Demux/SegmentParser (`MP4_BENCH_DIR` with long.mp4 / long_frag.mp4).

Oracle scripts (scratch, not in the repo): `gen.sh OUTDIR` on the lab host builds the clips with ffmpeg
(libx264 B-frames +faststart / moov-at-end / negative_cts_offsets, libvpx-vp9 + libopus, libaom-av1 +
flac, libsvtav1, libx265 hvc1, frag_keyframe+empty_moov+default_base_moof (+dash+global_sidx),
libmp3lame in MP4, aac m4a, pcm in mov (sowt/twos) and mp4 (ipcm), setsar+colr, -itsoffset empty edit,
`-f dash -dash_segment_type mp4` VP9+Opus representations concatenated) and converts
`ffprobe ... -of json` output to .golden with golden.py (format in testdata/README).

## Gaps / TODO

- An empty/invalid av1C (FFmpeg empty_moov) is accepted: Config nil, CodecString "av01" (Chromium
  requires av1C).
- Only the first stsd entry is used (sample_description_index switching is ignored).
- Edit lists: only a leading empty edit + the next entry are applied (Chromium behaviour); later entries
  (gaps, rate changes) are ignored.
- Encrypted tracks: reported (Track.Encrypted); senc/saiz/saio/pssh are not parsed (no EME).
- mfra/tfra are not used for seeking; sidx hierarchies (reference_type 1) are not followed.
- Fragmented progressive files without tfdt: seeking reparses moofs out of order, so continued decode
  times can drift (tfdt is present in every real-world fMP4 we know).
- Files with both moov samples and fragments seek only within the moov tables.
- Text tracks (wvtt, tx3g, stpp) and metadata tracks are not exposed.
- AC-3/E-AC-3/ALAC/AMR: reported with Codec "" (no decoders).
- sampleInfo is 32 bytes per sample; a 4M-sample table costs 128 MiB (bounded by the file size for
  complete sources, by MaxSamples while downloading).

## Cross-package notes (for the lead / pipeline)

- media/README.md: FLAC Config is the 34-byte STREAMINFO body (no "fLaC" marker / block header);
  PCM Config is the pcm.Format record; Track.Codec "" = unsupported codec (skip the track / MSE
  isTypeSupported failure).
- Pipeline: AAC/MP3 priming arrives as samples with negative PTS (edit list), CodecDelay 0 - drop
  decoded audio before 0 (MSE append window start / Chromium's frame processor do this). Opus: first
  sample PTS = -pre-skip and CodecDelay = pre-skip; the decoder trims CodecDelay and must advance the
  output timestamp by the trimmed amount (else audio is 6.5 ms early); do not also drop "negative"
  Opus output after the trim.
- Fragmented files usually start at a non-zero PTS when there is no edit list (FFmpeg frag_keyframe
  without elst: video at 200 ms); MSE buffered ranges start there, as in Chromium.
