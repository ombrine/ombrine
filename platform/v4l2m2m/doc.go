// Package v4l2m2m drives V4L2 memory-to-memory video codec devices (the
// hardware decoders and encoders of ARM Linux boards: Raspberry Pi
// bcm2835-codec, Rockchip/Hantro, Qualcomm venus/iris, i.MX amphion/coda,
// Amlogic meson, MediaTek vcodec) through the kernel's stateful codec API
// (Documentation/userspace-api/media/v4l/dev-decoder.rst and
// dev-encoder.rst), in pure Go: ioctl through syscall.Syscall, buffers
// through syscall.Mmap, waits through ppoll. No cgo, no golang.org/x/sys.
//
// Owner: LINUX-HWCODEC (seat 9). The backend-neutral registry in
// media/codec/video/hw (seat 10) adapts this package; see the API below.
//
// Scope:
//
//   - Stateful decoders (the device parses the bitstream: H.264 and HEVC
//     Annex B byte streams with parameter sets in band, VP8, VP9, AV1
//     'AV01' frames) and stateful encoders (H.264, HEVC, VP8, VP9).
//   - Stateless (Request API) devices are out of scope for now: they
//     expose H264_SLICE / HEVC_SLICE / VP8_FRAME / VP9_FRAME / AV1_FRAME
//     formats that need parsed headers in controls, so Probe never lists
//     them (none of their formats map to a stateful codec).
//   - MMAP buffers only (no DMABUF import/export, no USERPTR); decoded
//     frames are copied out into I420 video.Frames.
//
// API:
//
//	Probe() []Device
//	OpenDecoder(path, codec, DecoderOptions) (*Decoder, error)
//	  (*Decoder).Decode(sample, pts, key) ([]*video.Frame, error)
//	  (*Decoder).Flush() []*video.Frame   // drain (DEC_CMD_STOP until LAST), state kept
//	  (*Decoder).Reset()                  // seek: STREAMOFF/STREAMON both queues
//	  (*Decoder).Close()
//	OpenEncoder(path, codec, video.EncoderConfig) (*Encoder, error)
//	  *Encoder implements video.Encoder; (*Encoder).Drain() for ENC_CMD_STOP
//
// Contract summary:
//
//   - Nothing the device reports is trusted: buffer counts (<= 32), plane
//     counts, mmap lengths and totals, bytesused <= length, data offsets,
//     buffer indexes and queue ownership, formats and sizes (against
//     media.MaxVideoWidth/Height/Pixels and DecoderOptions limits),
//     selection rectangles, events and timestamps are validated before
//     use; a violation returns an error wrapping ErrDevice and never
//     panics.
//   - Every wait has a deadline (DecoderOptions.Timeout, default 2 s):
//     poll waits use ppoll timeouts, and every ioctl runs under a
//     watchdog. A device that does not answer in time makes the call
//     return ErrTimeout; the handle is then dead (later calls fail at
//     once, its fd is deliberately leaked so a stuck kernel call can never
//     touch a reused descriptor).
//   - Coded samples are bounded by MaxSampleSize. Decoder and Encoder are
//     driven by one goroutine at a time (methods are serialised by a
//     mutex; Close may come from another goroutine).
//   - Frame timestamps: each queued sample gets a unique synthetic V4L2
//     timestamp; frames are mapped back to the sample PTS through a
//     bounded table (drivers may reorder, duplicate or garble
//     timestamps; unknown ones fall back to the last PTS seen).
//   - 32-bit ports use the classic 32-bit timeval layout of struct
//     v4l2_buffer (the kernel's VIDIOC_*_TIME32 ioctls, present whenever
//     COMPAT_32BIT_TIME is enabled, the default).
//
// Other GOOS/GOARCH values build a stub: Probe returns nothing and the
// constructors return ErrUnavailable.
package v4l2m2m
