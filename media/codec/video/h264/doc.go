// Package h264 is the access-unit gate in front of OS and hardware H.264
// decoders (media/codec/video/hw). All bitstream syntax parsing (NAL
// headers, SPS/PPS/VUI, slice headers, avcC, emulation prevention) is done
// by media/codec/video/h264syntax; this package adds the policy on top:
//
//   - Validator: splits one access unit with size and count caps, checks
//     the parameter sets against capability Limits (picture size, level,
//     known profile, reference frames, bit depth, chroma format,
//     interlacing, FMO), requires the slices of an access unit to belong
//     to one picture (or the two fields of one frame), detects non-key
//     starts and sequence changes, drops NAL types no backend should see
//     (SEI, SVC/MVC extensions, reserved) and re-emits the unit in the
//     framing a backend wants (Annex B with parameter sets inserted before
//     IDR pictures, or AVCC).
//   - SplitAccessUnits: access unit boundaries in raw Annex B streams.
//   - Level limits, output reorder depth, Constrained Baseline checks.
//   - PCMWriter/DecodePCM: a lossless I_PCM-only stream writer for tests
//     and fakes.
//
// Owner: HWCODEC-API (videoconferencing design, seat 10).
//
// Contract: no function panics or loops without consuming input on any
// byte sequence; every count read from the stream is bounded before use.
package h264
