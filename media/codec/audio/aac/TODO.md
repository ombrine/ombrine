# media/codec/audio/aac (+ media/container/adts)

## Cross-package needs

- DONE (stale, verified 2026-12-25: already in media/all/all.go): media/all (pipeline agent): blank-import `browser/media/container/adts` so the ADTS container
  (audio/aac, audio/aacp, audio/x-aac; progressive Open and MSE segment parser) registers.
- Pipeline: pass `media.Track.CodecDelay` to decoders that have `SetCodecDelay(time.Duration)`
  (aac, mp3, opus and pcm all do). The optional interface `audio.CodecDelaySetter` is DONE (stale, verified 2026-12-25); pipeline call remains open.
- DONE (stale, verified 2026-12-25: fixed in media/container/mp3/mp3.go with sniff_id3_test.go): media/container/mp3 Sniff returns true for any ID3v2 tag, so ADTS files that start with ID3
  (Icecast captures, the aacPlus check files) are sniffed as MP3 if mp3 registers first. The mp3
  sniffer should check for an MPEG audio frame after the tag, as adts.Sniff does.
- media/container/mp4: AAC encoder priming (edit list media_time / iTunSMPB) is not exposed as
  Track.CodecDelay. FFmpeg and Chromium trim it (usually 1024 or 2112 samples), so our output
  starts that much earlier than theirs on MP4 files with edit lists.

## SBR/PS: clean-room implementation (2026-12-24)

The earlier SBR/PS code followed FFmpeg's LGPL code too closely and was taken out of the build
(owner decision 2026-12-24; sbr.go, sbrproc.go, ps.go, qmf_test.go and sbr_stub_tmp.go are
`//go:build ignore` and wait for deletion). Its replacement is a clean-room implementation written
from ISO/IEC 14496-3 alone (4.6.18 SBR, 8.6.4 and Annex 8.A PS, the syntax tables of 4.4.2.8
and 8.4, the Huffman tables of Annex 4.A.6.1 and 8.B.1) by an agent that read neither the removed
files nor any other decoder's SBR/PS source:

- sbr_tool.go (tool, concealment, X assembly), sbr_parse.go (syntax, delta decoding,
  dequantisation, CRC), sbr_freq.go (frequency band tables, patches, limiter table), sbr_qmf.go
  (32-band analysis, 64-band and downsampled 32-band synthesis via the package FFT), sbr_hf.go
  (HF generation and adjustment), ps_parse.go and ps_proc.go (PS syntax, hybrid filterbank,
  decorrelation, transient attenuation, mixing, 20/34 bands, IPD/OPD).
- sbr_huff.go holds the SBR/PS codeword tables in the specification's index order (transcribed by
  a script from the specification text, which cannot be redistributed; TestSBRHuffmanTables checks
  sizes, prefix-freeness and completeness). The spec tables in tables_gen.go (qmfWindow,
  sbrNoiseTable, sbrOffset, psKToI20/34) were checked against the specification.
- Conformance: every ISO/IEC 14496-26 SBR/PS stream with a reference (al_sbr_*: 64 streams incl.
  al_sbr_ps_00..06 against the unrestricted-PS references) matches within the 16-bit RMS
  criterion; the largest difference is 1.3 LSB, the rest stay below one LSB. Run it with
  BROWSERGO_SBR_CONF set to a directory holding the al_sbr_*.mp4 streams and their al_sbr_hq_*.wav
  / al_sbr_ps_*_ur.wav references (TestSBRConformance).
- Readings of the specification that the references required (commented in the code): bs_amp_res
  is per channel (FIXFIX with one envelope forces 0 for that channel only); a header reset only
  restarts the gain/noise smoothing and indexNoise (bwArray', bs_invf_mode', S'IndexMapped and
  l'A carry over); l'A is "none" at start-up; PS stereo starts at the first decodable ps_data()
  after a header (8.6.5.1 asks for num_env > 0); H(n_-1) starts at the default-parameter matrix,
  not zero; the first PS parameter region interpolates from position -1; more than 5 patches are
  accepted (the 3GPP aacPlus streams need 6).

## Plug-in interface for the clean-room SBR/PS (ext.go)

sbr_tool.go implements `sbrTool` and sets `newSBRTool` from an init function; nothing else in the
decoder depends on the implementation. Without it SBR never turns on.

```go
type sbrParams struct {
	CoreRate  int  // AAC core sampling frequency (ASC samplingFrequency / ADTS)
	OutRate   int  // 2*CoreRate (dual rate) or CoreRate (downsampled SBR)
	Channels  int  // 1: SCE or LFE (sbr_single_channel_element), 2: CPE (sbr_channel_pair_element)
	LFE       bool // never carries SBR data; only resample to OutRate
	StereoOut bool // the SCE of a mono stream where PS is signalled or not ruled out
}

type sbrTool interface {
	Parse(payload []byte, bits int, crc bool) error
	Synthesize(core, out [2][]float32)
	Reset()
}

var newSBRTool func(p sbrParams) sbrTool // nil: no SBR
```

- One tool per channel element of the layout, created when SBR is active: explicit signalling in
  the AudioSpecificConfig, or implicit (SBR data in the first decoded frame of a stream that does
  not rule SBR out). SBR is only used with 1024-sample frames and when 2*CoreRate <= 96000. The
  output format is fixed then and never changes mid-stream.
- `Parse` gets one sbr_extension_data(id_aac, bs_crc_flag) per EXT_SBR_DATA(_CRC) fill element
  that follows the element, after the element's core was decoded: payload holds the bits MSB
  first starting right after extension_type (bs_sbr_crc_bits first when crc, then
  bs_header_flag, sbr_header(), sbr_data() with any ps_data() inside its extended data); bits is
  8*cnt-4 (at most 1072); trailing bits are fill. The decoder ignores the error; the tool
  conceals on its own.
- `Synthesize` runs once per raw_data_block per element, after Parse: core[0] (core[1] for a CPE)
  holds the 1024 core time samples (full scale +-32768); fill out[0] (out[1] for a CPE or for
  StereoOut) with 2048 samples (1024 when OutRate == CoreRate) in the same scale. It is also
  called for frames without SBR data and for LFEs: output the core resampled then (QMF analysis
  and synthesis without HF generation). For StereoOut, render PS stereo once ps_data() appears
  and the mono SBR signal on both channels before that.
- `Reset` on Flush (seek).
- Test material: the SBR/PS conformance streams and reference decodes live outside the tree
  ($BROWSERGO_SBR_CONF for TestSBRConformance; $BROWSERGO_AUDIO_VECTORS/aac-files: al_sbr_*,
  File1-7, radio captures with FFmpeg references, which TestFiles compares again now that the tool
  is present).

## Known gaps

- SBR/PS vs FFmpeg (outputs only): File1-7 and the sbr_*-ps_* streams agree to 120 dB. Radio
  captures differ in the first frames after PS starts (FFmpeg fades H in from zero, the
  conformance references do not); al_sbr_i_*_1_new differ in the high band where FFmpeg diverges
  from the ISO references.
- SBR with 960-sample frames: the core is decoded without SBR. FFmpeg does not support it either.
- AAC Main/SSR/LTP and the error resilient object types are not supported. Coupling channel
  elements are parsed and ignored (FFmpeg applies them; streams that use them are very rare).
- A stereo configuration (chcfg 2) that carries only one SCE per frame is decoded as left = SCE
  and right = silence. FFmpeg reports "ChannelElement 0.1 missing" and its right channel holds
  stale data.

## Leftovers

- DONE (stale, verified 2026-12-25: files already deleted): sbr_stub_tmp.go, sbr.go, sbrproc.go, ps.go and qmf_test.go are `//go:build ignore` and wait
  for deletion (agents cannot delete files).
