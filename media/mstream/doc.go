// Package mstream is the Go-side MediaStream model: Track, Stream and
// Source (camera, microphone, screen, remote RTP receiver, canvas later),
// sink fan-out for raw video frames and 10 ms audio chunks, constraint
// resolution (the getUserMedia fitness-distance algorithm),
// settings/capabilities, and per-source adapters (frame-rate decimation,
// scaling/cropping per track). A capture device that can switch its
// native format implements Reconfigurable (reconfig.go):
// applyConstraints on the only track of an unshared camera reopens it at
// the selected mode; capturesrc shares an open camera between
// getUserMedia calls (capturesrc/share.go).
//
// Owner: WEB-MEDIA (videoconferencing design, seat 12). The M0 skeleton
// (types.go, track.go) was landed by LEAD-PC from contract b.6; the owner
// extends it (constraints, sources, adapters).
//
// Layering: mstream is imported by rtc/pc and rtc/audiodevice, so it must
// not import platform (design b.1: rtc never depends on platform, even
// transitively). Capture-backed sources are built where platform is
// available (engine, or a subpackage) and handed in as Source values.
//
// Threading: sinks are called on the producing goroutine (capture backend,
// audio capture loop, decode worker) and must not block; frames handed to
// VideoSink.OnFrame are immutable and garbage collected (no Release
// contract across sinks); AudioChunk data is valid during the call only.
package mstream
