# rtc/audiodevice — TODO

Landed 2026-12-23 (RX): render loop (mix, limiter, echo reference incl. AddRenderReference, output
reopen and device switch), capture loop (shared per device, processing, fan-out, loss recovery),
mstream.Source for microphones. Measured: 9 Opus streams through neteq into a 20 ms real-time
device with GC churn, 0 deadline misses (RX_REALTIME=<s> go test -run Realtime).

Open (RX):
- AUDIO-PROC request below, first item: ProcessorConfig has no OS-processing flags yet; the
  engine wiring passes audioproc.Config directly for now. Add an `OS` field when CAPTURE exposes
  ptypes.AudioProcessingFlags through Input.
- DONE (2026-12-25): `streamDelay()` now uses live `Output.Latency()` sampled by the render loop (falling back to 20 ms `targetLatency` when not rendering; `TestStreamDelayUsesLiveOutputLatency`).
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

## LEAD-PC wiring (2026-12-23)
- DONE: engine/rtcaudio.go creates the process engine (platform adapters: OpenInput over
  platform.OpenAudioInput, OpenOutput via VoiceOutputter.OpenVoiceOutput when a VPIO capture is
  open, else platform.OpenAudio; NewProcessor = audioproc.New). `ProcessorConfig.OS` carries the
  input's OS processing (optional `OSProcessor` Input extension; the engine maps
  `Processing()`), so audioproc skips what the OS does.
- DONE: remote call audio stays on media elements (coordinator decision). Every page output stream
  (engine webHost.OpenAudio) feeds `AddRenderReference` while a processing microphone is open
  (`WantsReference`); with no playout the reference owner microphone's capture loop hands 10 ms of
  reference to every processor per captured frame (`feedReference`), the render loop does it
  otherwise. Test: TestReferenceWithoutPlayout.
- DONE (macOS, unverified on hardware): page output streams move to the VPIO voice output while a
  Voice capture implementing VoiceOutputter is open and back to a normal output when it ends
  (engine callStream; TestCallStreamFollowsVoiceOutput with a fake). 2026-12-24: every page
  stream moves at once (not on its next write) and the voice outputs are mixed, so nothing plays
  on a normal output during a call; checked on the macOS VM (rtc/TODO.md). The engine's own
  playout output (openCallOutput) is opened on a voice output when a capture is open but is not
  moved when one opens later (no playout is used today: remote audio plays through media
  elements).
- Open: the processed fake-microphone tone arrives about 15 dB lower (NS/AGC on a stationary
  tone: rms 0.18 -> 0.03 in the loopback page); check AGC's target level against Chromium with a
  speech file.
