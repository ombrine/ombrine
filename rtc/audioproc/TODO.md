# rtc/audioproc — TODO (AUDIO-PROC seat)

Status 2026-12-23: own design (no ported code) meets the design's acceptance bar on the
synthetic fixtures (`go test ./rtc/audioproc -run QualityReport -v`); AEC3 fallback (design
e.4) not needed so far.

Scope (coordinator, 2026-12-23): macOS VoiceProcessingIO is out. This canceller is the only one on
every OS, macOS included, so it has to stand alone; the OS "already processed" flags stay for backends
that report them, but no backend is expected to.

Update (CAPTURE seat, 2026-12-23: the user reversed the trim above for macOS): with
echoCancellation the macOS capture backend opens the microphone through VoiceProcessingIO, and
the OS then does AEC, NS and AGC: `Processing()` reports EchoCancelled, NoiseSuppressed and
GainControlled (read back from the unit), so `Config.OS` makes this package skip those stages there.
VPIO cancels only what it renders itself, so call playback must go through the capture's
`platform.VoiceOutputter` (`OpenVoiceOutput`), not `OpenAudio` (RX seat, rtc/audiodevice). When the
unit cannot be set up the backend falls back to an AudioQueue with no flags, and this canceller runs
as before. Other OSes are unchanged.

## Next
- Standalone priority: MacBook and other laptop speakers driven hard (non-linear, close to the mic)
  are the common case now; the non-linear residual term below and real-hardware runs come first.
- Recorded rooms: run the fixtures on real far-end/near-end recordings (laptop speakers and mic,
  two rooms) once capture lands; add them as a WAV-driven variant of the quality report
  (keep them out of the repo if large).
- Two-laptop loopback call in one room (the "no howling" acceptance item) on real hardware;
  `TestNoHowlingLoop` is the simulated version.
- Long reverberation (RT60 0.6 s): ERLE about 22 dB overall vs 40+ dB for 0.3 s. Options: a
  longer filter (CPU) or a reverberation-tail model in the suppressor with an estimated decay.
- Strong loudspeaker distortion at 48 kHz: about 22 dB overall ERLE. A non-linear (power-law)
  residual term in the suppressor.
- Double talk that starts before the filter has converged: near-end attenuation about 2 dB,
  SDR 5-8 dB (after convergence: 0.1-1 dB and 14-28 dB).
- 44.1 kHz capture (frame of 441 samples, FFT factor 7): today audiodevice must resample to
  48 kHz. Chromium also processes at 48 kHz.
- Multichannel: processing runs on the downmix and writes it to every channel (Chromium reports
  processed tracks as mono, so this matches what pages see).
- `echoCancellation: "remote-only"`: needs audiodevice to keep call audio and other page audio
  apart in the reference; today both are treated as "all".
- Noise suppression depth is fixed at 18 dB; AGC target -20 dBFS RMS. Expose if a caller needs it.
- Performance: 48 kHz, all stages: ~0.29 ms per 10 ms frame on the laptop (two 22-partition
  filters at 481 bins dominate). A 16 kHz linear filter with full-band suppression would cut it
  by about 3x if needed.
