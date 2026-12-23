// Package check holds pure-Go detectors for the synthetic media of the
// WebRTC test pages and fake devices (design d.2), so that a test can
// measure what a peer really received from pixels and PCM:
//
//   - Frame marker (marker.go): the 16-bit frame counter drawn as a block
//     code in the top-left corner. PageLayout is the encoding of
//     internal/rtctest/signal/pages/common.js (block = width/40, row 0 the
//     counter bits MSB first with white = 1, row 1 an alternating
//     white/black sync row); FakeLayout is internal/rtctest/fake's (8 px
//     blocks, no sync row). Decode/DecodeY read RGBA images or I420 luma
//     planes; Encode/EncodeY draw the code (tests, synthetic sources).
//   - Sequence (sequence.go): lost, reordered, repeated frames, counter
//     resets and freezes from a stream of decoded counters.
//   - Tone (tone.go): dominant-frequency estimate (Hann-windowed FFT with
//     interpolation), Goertzel amplitude at one frequency, onsets of the
//     1 kHz burst sent every second (latency marker: MatchOnsets pairs
//     sender and receiver onsets), and a glitch count (phase jumps and
//     dropouts of the steady tone) for float32 PCM.
//
// Limits: every entry point is bounded (MaxSamples PCM samples, at most
// MaxBursts / MaxGlitchTimes recorded events, marker sampling of at most
// 5x5 points per block) and never panics on any input, including NaN and
// infinite samples, empty or inconsistent planes and odd geometry. The
// glitch detector sees phase jumps of about 0.25 rad and more (4 samples
// at 440 Hz and 48 kHz) and dropouts longer than about 10 ms; a single
// dropped sample is below its resolution.
//
// Owner: API-INTEROP (videoconferencing design, seat 13). Test-only: never
// linked into the browser.
package check
