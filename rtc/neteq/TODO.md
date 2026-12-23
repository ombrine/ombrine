# rtc/neteq — TODO (RX, seat 6)

Landed 2026-12-23: adaptive jitter buffer (delay.go), decision logic and playout (api.go), pitch-period
accelerate / pre-emptive expand (stretch.go), decoder PLC or pitch-repetition fallback with merge,
Opus in-band FEC through `opus.Decoder.ConcealFEC` (SILK/hybrid packets only), RED (RFC 2198)
de-duplication, sender DTX as comfort noise, overflow flush, Playout() for lip sync. Fuzz:
FuzzNetEqInsert. Measurements: TestMeasureProfiles (RX_MEASURE=<file> writes the table).

Open:
- M4 (Teams): RFC 3389 comfort noise payload (PT 13) and G.711/G.722 at 8/16 kHz clock rates (the
  ClockRate hook and the resampler path exist; CN generation does not).
- M4: RFC 4733 telephone-event (DTMF) receive: today the packets are dropped as unknown PT.
- Stats: FEC recovery is counted as FECSamples even when the next packet carried no LBRR (the
  decoder API does not say); exact accounting needs an LBRR flag from the Opus decoder.
- The 10 ms GetAudio quantum makes the steady delay land anywhere in target +-10 ms; with +100 ppm
  drift the mean is about 21 ms above p95 jitter (acceptance: within 20 ms). A finer hysteresis
  (5 ms) would tighten it at the cost of more stretch operations.
- Opus multistream (more than 2 channels) is not negotiated by WebRTC; the decoder supports it.
