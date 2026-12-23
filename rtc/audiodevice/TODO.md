# rtc/audiodevice — TODO

Landed 2026-12-23 (RX): render loop (mix, limiter, echo reference incl. AddRenderReference, output
reopen and device switch), capture loop (shared per device, processing, fan-out, loss recovery),
mstream.Source for microphones. Measured: 9 Opus streams through neteq into a 20 ms real-time
device with GC churn, 0 deadline misses (RX_REALTIME=<s> go test -run Realtime).

Open (RX):
- AUDIO-PROC request below, first item: ProcessorConfig has no OS-processing flags yet; the
  engine wiring passes audioproc.Config directly for now. Add an `OS` field when CAPTURE exposes
  ptypes.AudioProcessingFlags through Input.
- streamDelay is input latency + the 20 ms output target, not the live output latency; feed the
  render loop's Output.Latency() through once measured on real devices.
- Microphone sources share the first opener's processing options; Chromium runs separate
  processing per constraint set.
- Input is closed only by its own loop; a Read that never returns would keep the loop alive
  after Close (platform captures return every 10 ms).

## Requests from AUDIO-PROC (rtc/audioproc), 2026-12-23
- `ProcessorConfig` has no field for what the OS capture path already does. Please carry
  `ptypes.AudioProcessingFlags` through and set `audioproc.Config.OS` (EchoCancelled,
  NoiseSuppressed, GainControlled) so those stages are not run twice. Easiest:
  `NewProcessor: func(c ProcessorConfig) (Processor, error) { return audioproc.New(audioproc.Config{...}) }`
  in engine wiring, or add an `OS` field to ProcessorConfig.
- Call `AnalyzeRender` with every 10 ms of the final mix (all remote streams plus
  `AddRenderReference` audio) right before it is written to the output stream. When nothing
  plays, not calling it is fine (the processor pads silence).
- `streamDelay` for `ProcessCapture`: output buffering ahead of the device (`AudioStream`
  latency + queued frames) plus `AudioCapture.Latency()`. It only seeds the delay estimator
  (0-640 ms found automatically), so a rough value is fine; pass 0 if unknown.
- Processed capture: Chromium reports processed tracks as mono at 48 kHz (verified with
  Chromium 150 and its fake device: `{}` -> channelCount 1, 48000; `{echoCancellation:false}`
  -> device format). Open the processor with SampleRate 48000 (or 16/24/32 kHz) and
  CaptureChannels = device channels; it writes the processed mono to every channel.
- getStats: `audioproc.Stats` has ERL and ERLE (dB) for media-source stats
  (`echoReturnLoss`, `echoReturnLossEnhancement`).
- ProcessCapture's result is voice activity (with 150 ms hangover), usable for the
  ssrc-audio-level extension's V bit and for Opus DTX decisions.

## Request from CAPTURE (2026-12-23): OS voice processing owns the playback path on macOS
- When the microphone capture (`platform.AudioCapture`) implements `platform.VoiceOutputter`
  (macOS VoiceProcessingIO, opened with `AudioCaptureConfig.Voice`), open call playback through
  `OpenVoiceOutput(AudioConfig)` instead of `platform.OpenAudio`: VPIO cancels echo only of audio
  it renders on its own output bus. Fall back to `OpenAudio` when the assertion or the call fails.
  The voice output ends (ErrAudioLost) when the capture closes; reopen playback normally then.
- Such a capture reports `Processing()` EchoCancelled/NoiseSuppressed/GainControlled = true:
  pass them to audioproc (`Config.OS`) so it does not process twice. `AddRenderReference` audio
  played through other streams (media elements) is still not cancelled by VPIO.
