// Package audioproc is the capture-path audio processing module for calls:
// echo cancellation, noise suppression, automatic gain control, a high-pass
// filter and voice activity detection, on 10 ms frames at 8, 16, 24, 32 or
// 48 kHz.
//
// Owner: AUDIO-PROC seat (videoconferencing design, d.1 #8). Own design
// throughout (no ported code):
//
//   - delay.go: render-to-capture delay estimation (band-limited,
//     decimated to 4 kHz, a coarse 640 ms adaptive filter whose earliest
//     strong tap is the direct path).
//   - aec.go: linear echo canceller, a partitioned-block frequency-domain
//     adaptive filter (one partition per 10 ms frame, 220 ms long) with a
//     double-talk-robust optimal step size and foreground/background filters.
//   - suppress.go: residual echo suppression, noise suppression (minima
//     controlled noise tracking, decision-directed Wiener gain, 18 dB deep)
//     and comfort noise in one STFT (sqrt-Hann, 10 ms window, 5 ms hop:
//     this is the module's only added latency, 5 ms, and only when echo
//     cancellation or noise suppression is on).
//   - agc.go: adaptive digital gain toward a -20 dBFS speech level (at most
//     6 dB/s up, never lifting noise above -50 dBFS, frozen while residual
//     echo is likely so a call between two rooms cannot howl) and a
//     -1 dBFS limiter.
//   - constraints.go: getUserMedia echoCancellation / noiseSuppression /
//     autoGainControl defaults and the "already done by the OS" flags.
//
// Threading: AnalyzeRender (render loop) and ProcessCapture (capture loop)
// may run concurrently; the render reference crosses through a mutex-guarded
// ring of about 1.2 s. ProcessCapture does not allocate in steady state.
//
// Tests: quality_test.go (TestQualityReport, skipped with -short) runs
// synthetic rooms (sim_test.go: formant speech, room responses with early
// reflections and an exponential tail, delays, loudspeaker distortion, double talk, delay jumps,
// noise) and checks ERLE, near-end attenuation, re-convergence and noise
// reduction; api_test.go covers the API, allocation, concurrency, gain
// control and a two-room loop; FuzzAudioProc feeds hostile samples and
// configuration changes.
//
// Limits and hostile input: frames of the wrong length are passed through
// clamped; NaN and infinities are zeroed, samples clamped to +-4 before
// processing and to +-1 on output; filter states are flushed when they go
// non-finite or denormal; every loop is bounded by the frame size; render
// frames longer than 100 ms are ignored; channels are limited to 8.
//
// The package imports nothing outside the standard library and never touches
// devices, time or goroutines: audiodevice drives it.
package audioproc
