// Package h264 parses H.264 (ITU-T H.264 / ISO/IEC 14496-10) bitstream
// syntax without decoding pictures: NAL unit framing (Annex B byte streams
// and length-prefixed AVCC samples), sequence and picture parameter sets
// (with VUI), slice headers, the avcC configuration record, picture order
// count and output-reorder depth.
//
// Owner: HWCODEC-API (videoconferencing design, seat 10).
//
// Purpose. Video decoding goes through hardware or OS codecs (package
// media/codec/video/hw and its backends), which are C code. Everything a
// page or a network peer sends is validated here first: a Validator splits
// an access unit, checks every NAL unit size, parameter set and slice
// header against Limits (dimensions, levels, reference counts, list
// lengths, quantiser and offset ranges), drops NAL types no backend should
// see (SVC/MVC extensions, reserved types) and re-emits the access unit in
// the framing a backend wants (Annex B with parameter sets in band, or
// AVCC). Stateless hardware APIs (VA-API, V4L2 stateless) also need the
// parsed headers themselves; the structures here keep every syntax element
// they ask for.
//
// Contract: no function panics or loops without consuming input on any
// byte sequence; every count read from the stream is bounded before use;
// nothing allocates from an unchecked length. Parsed values point into the
// caller's buffers only where documented (NAL.Data).
package h264
