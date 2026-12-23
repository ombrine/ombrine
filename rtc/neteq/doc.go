// Package neteq is the audio receive path of one remote stream: jitter
// buffer with adaptive target delay (inter-arrival histogram), decode on
// demand, Opus in-band FEC and PLC through the existing decoder
// (audio.Concealer), accelerate/preemptive-expand with WSOLA
// (media/codec/audio/stretch), comfort noise for DTX, DTMF events, RED
// de-duplication; always produces 10 ms on request.
//
// Owner: RX (videoconferencing design, seat 6).
//
// Threading: Insert runs on the transport loop, GetAudio on the audio
// render loop; the Stream is goroutine-safe between those two. Limits: 200
// packets or 4 s buffered (rtc.Limits); zero steady-state allocation.
// Fuzz: FuzzNetEqInsert.
//
// Design: the target playout delay is the 95th percentile of the relative
// arrival delay (delay.go: offset to the fastest packet of the last 4 s,
// exponentially forgotten 5 ms histogram) plus one 10 ms output quantum,
// at least 20 ms (design b.5), plus SetMinimumDelay/SetSyncDelay. The
// delay actually played is measured at each decode (time from the packet's
// earliest possible arrival to its first sample's playout) and steered
// into target +-10 ms by removing or repeating whole pitch periods
// (stretch.go). Losses are concealed until the gap is covered (decoder
// PLC, else pitch repetition with a merge cross-fade); a missing packet
// whose successor carries Opus LBRR is rebuilt from FEC; sequence-
// contiguous timestamp jumps are sender DTX (comfort noise, not
// concealment). Playout reports the timestamp being played for lip sync
// (rtc/vjb.Sync).
package neteq
