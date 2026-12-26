# media/codec/audio/g722

Owner: OPUS-ENC seat (second workload). ITU-T G.722 SB-ADPCM, written
from the Recommendation (09/2012) clause 6 text; no reference C code used.

Done: transmit/receive QMF (24 taps, codec delay 22 samples at 16 kHz),
lower 6-bit / higher 2-bit ADPCM, decoder modes 1/2/3, audio.Encoder and
audio.Decoder "g722" (16 kHz mono PCM; RTP clock 8000 per RFC 3551 is the
caller's business).

Verification: `G722_VECTORS=<dir> go test -run ITU` runs the Appendix II
digital test sequences (little-endian binaries bt1c1.xmt ... bt3h3.rc0,
from the ITU-T G.722 electronic attachment, not committed): all 11
comparisons (encoder 2, decoder 3 x 3 modes, higher band) bit-exact.
The QMF is not covered by the sequences (the Recommendation leaves its
rounding open); TestQMFPerfect requires >= 50 dB reconstruction SNR
(measured 60.9 dB) and the codec round trip >= 15 dB on lowpass noise
(18.0 dB), sines 22-61 dB.

Missing / thresholds:
- Encoder modes 2/3 are a decoder-side choice (the encoder always
  produces 6-bit codes); bit-rate switching via SetBitrate is a no-op.
- No PLC (G.722 Appendix III/IV); the jitter-buffer owner conceals by
  repeating/fading, or this package could grow one.
- Speed: about 38 us per 20 ms frame to encode or decode on the laptop
  (about 0.2% of a core).

## Cross-package needs

- DONE (2026-12-25: added in media/media.go): media: add `CodecG722 = "g722"` (used locally).
- RTP/SDP owner: a=rtpmap:9 G722/8000 although audio is 16 kHz; the RTP
  timestamp advances by 1 per byte (8000 Hz), not per PCM sample.
