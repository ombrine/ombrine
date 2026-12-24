// Package remote runs the hardware and OS video codecs (VA-API, V4L2
// M2M, Media Foundation, VideoToolbox) in the sandboxed media helper
// process instead of the browser process (owner decision 2026-12-24:
// video streams are untrusted, so native codec and driver code must not
// run where the profile, cookies and network live).
//
// # Split
//
// Browser process: the hw wrapper (media/codec/video/hw) keeps every
// check it makes today (bitstream parsing and validation, size limits,
// capability checks) and talks to proxies registered with hw.Replace
// under the real backends' names. A proxy forwards only validated access
// units, plus the stream's codec description, to the helper.
//
// Helper process: Serve answers with the in-process backends through the
// same hw wrapper, restricted to the backend the browser chose
// (hw.DecoderOptions.Backend, hw.NewEncoderFor), so the helper re-parses
// and re-validates every unit with its own stream state before any native
// code sees it. For H.264 the proxy sends Annex B rebuilt from the
// wrapper's validated NAL units with the current parameter sets in front
// whenever they change and at the first key frame after (re)opening; HEVC
// goes as the wrapper's Annex B with parameter sets; VP9 and AV1 as the
// sample, with the configuration record.
//
// # Transport
//
// One message socket (SOCK_SEQPACKET on Linux) and one shared memory
// region created by the browser. Messages are at most MaxMessage bytes:
// a 16-byte header (op, flags, token, session, channel) and fixed-width
// little-endian fields; every length and value is bounded on read
// (reader never panics; see fuzz tests). The region is split into
// Channels equal channels; a call that moves bulk data holds one channel:
// the browser writes the sample (or the frame to encode) at offset 0, the
// helper writes decoded frames (tightly packed 4:2:0 planes, 8-bit or
// little-endian 16-bit) or the encoded frame back into the same channel
// and describes them in its reply. Frames that do not fit come with
// More; the browser fetches them with OpMore.
//
// # Trust
//
// The helper is assumed compromisable. The browser validates every reply
// field against its limits before use, computes every size itself,
// copies frames out of shared memory before returning them (a
// compromised helper can change pixel values, never a size), drops
// replies to tokens it did not issue, validates encoded output with the
// hw wrapper's H.264 validator, and charges decoded frames to the hw
// accountant. A malformed reply kills the helper.
//
// # Supervision
//
// Client starts the helper on first use (a backend probe or open), keeps
// one per browser, and stops it after IdleTimeout without sessions. Each
// call has a deadline (CallTimeout; OpenTimeout for start, probe and
// opens); a missed deadline, a dead socket or a protocol violation kills
// the helper. Open sessions then fail with ErrLost: the hw wrapper
// continues VP9/AV1 streams in the pure-Go decoders from the next key
// frame, and H.264/HEVC streams report the error and reopen a session on
// a restarted helper at the next key frame. Restarts back off (100 ms,
// doubling to 10 s); MaxCrashes losses within CrashWindow disable the
// helper, and with it hardware and OS codecs, for the session.
//
// The process launcher and sandbox are per platform
// (platform/mediahelper); this package is pure Go and OS-neutral.
package remote
