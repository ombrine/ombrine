// Package fake provides stand-ins so every WebRTC seat can test alone:
//
//   - VideoEncoder / VideoDecoder (video.Encoder / video.Decoder): an
//     encoded frame is a header (magic, size, counter, key flag, temporal
//     layer, PTS) padded to the size rate control would produce, so
//     congestion control and packetization see realistic sizes and the
//     receiver can check order and loss.
//   - AudioEncoder / AudioDecoder: the same for 20 ms audio frames.
//   - VideoSource / AudioSource (mstream.Source): synthetic camera and
//     microphone driven by a vnet.Clock; video frames carry a 16-bit block
//     code of the frame counter in the top-left corner (ReadMarker survives
//     lossy coding), audio is a 440 Hz tone with a 1 kHz burst at the start
//     of every second.
//
// Platform-level synthetic devices (platform.VideoCapture and
// platform.AudioCapture) are platform/headless's (CAPTURE seat).
//
// Owner: LEAD-PC (videoconferencing design, seat 1). Test-only.
package fake
