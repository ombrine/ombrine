# media/codec/audio/vorbis

Pure-Go Vorbis I decoder (owner: audio-vorbis sub-agent of the audio agent).

Status: complete Vorbis I decode (codebooks lookup 1/2, floor 0/1, residue 0/1/2, coupling, submaps,
short/long windows, FFT IMDCT), first-packet rule, DiscardPadding end trimming, in-band header packets
(chained Ogg links reconfigure the decoder), Vorbis -> WAVE channel order with Buffer.Layout for 1-8 channels.
Matches FFmpeg's float decoder within 3.6e-7 (libvorbis-encoded q-1..10, 8-96 kHz, 1-8 ch) and the
FFmpeg FATE Vorbis samples (incl. floor 0 / beta streams) within 1.7e-6.

Leftovers / ideas:
- Streams with more than 8 channels are rejected (media.MaxChannels).
- Performance: radix-2 FFT; a split-radix/radix-4 FFT and fusing window+overlap would help further.
- Residue type 2 with a partition size not a multiple of the channel count follows the spec (as FFmpeg);
  libvorbis restarts the channel counter per partition. No known encoder produces such streams.

Cross-package needs: none.
