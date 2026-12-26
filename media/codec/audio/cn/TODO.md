# media/codec/audio/cn

Owner: OPUS-ENC seat (second workload). RFC 3389 comfort noise.

Done: payload encode/decode (level byte in -dBov, reflection coefficients
quantized k = 258 (N - 127) / 32768), Analyze (RMS level; Levinson-Durbin
on a Hann-windowed, 60 Hz Gaussian lag-windowed, 1.0001 white-noise
corrected autocorrelation; order <= MaxOrder = 32), Generator (8-96 kHz,
Gaussian excitation through a reflection-coefficient lattice, 20 ms
parameter glide, excitation scaled so the output RMS matches the level).

Tests: level within 0.5 dB both ways; generated RMS within 1.5 dB of the
target at 8/16/48 kHz for lowpass/highpass/white sources; k round trip
within half a step; lag-1 autocorrelation of the synthesized noise within
0.12 of the source (spectral shape). FuzzCNDecode.

Open:
- Sign convention of k follows A(z) = 1 + sum a_i z^-i (lowpass noise
  has k1 < 0), as WebRTC's CNG does; confirm against Chromium once the
  signal pages land (a flipped sign mirrors the spectrum).
- No VAD here: the sender decides when to send CN (encoder/RTP owner).
- Level reference: 1.0 RMS = 0 dBov (full-scale square wave). WebRTC
  computes its level on int16 energy; check the offset in interop.

## Cross-package needs

- DONE (2026-12-25: added in media/media.go): media: add `CodecCN = "cn"` (RTP payload type 13 at 8000 Hz; dynamic
  for 16000/32000/48000).
