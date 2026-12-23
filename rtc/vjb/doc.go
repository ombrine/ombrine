// Package vjb is the video receive buffer of one remote stream: packet
// buffer and frame assembly per codec, reference finder (VP8 picture id /
// TL0PICIDX, VP9 modes, H.264 by sequence continuity, AV1 by dependency
// descriptor), frame buffer with decodability tracking, NACK list,
// key-frame requests (PLI/FIR), jitter estimate and render time,
// playout-delay extension, A/V sync from sender reports.
//
// Owner: RX (videoconferencing design, seat 6).
//
// Threading: Insert and Poll run on the transport loop, NextFrame on the
// decode goroutine; the Stream is goroutine-safe between them. Limits
// (rtc.Limits): 2048 packets, frames up to 4 MiB and 2048 packets, 512
// frames or 10 s, NACK list 1000; on overflow the stream flushes and asks
// for a key frame (at most one per second). Fuzz: FuzzVJBInsert per codec.
//
// Decodability: key frames; VP8 with picture ids and TL0PICIDX: TL0
// frames need the previous TL0, higher layers need their TL0 and every
// frame between (so losing droppable layers never stalls the base layer);
// otherwise sequence continuity across received padding. Frames are
// handed out in order; older undecodable frames are dropped when a later
// one is delivered. Timing (timing.go): 97th percentile of frame arrival
// jitter + decode time + render delay, bounded by the playout-delay
// extension, moving at most 100 ms per second. NACK (nack.go): first
// request after the observed reordering time, repeats every RTT, 10 at
// most. Key frame requests: when stalled for max(200 ms, 3 RTT), on
// overflow or NACK failure, then at most once per second. Sync (sync.go)
// computes lip-sync delays for an audio/video pair from their sender
// reports and playout positions.
package vjb
