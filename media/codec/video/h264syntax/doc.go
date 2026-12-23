// Package h264syntax is a driver-agnostic H.264 (ITU-T H.264 | ISO/IEC
// 14496-10) syntax layer for hardware and OS decoders and encoders. It
// does not decode pixels.
//
// Owner: seat 9, LINUX-HWCODEC.
//
// Purpose. Video is decoded and encoded by hardware or OS codecs. Stateless
// decode APIs (VA-API, V4L2 stateless, D3D11 video/DXVA) make the
// application parse the bitstream and hand the driver
// the parameter sets, slice headers, reference lists and decoded-picture
// bookkeeping. This package provides all of that, written from the
// specification:
//
//   - NAL layer: Annex B and AVCC (length-prefixed) splitting, the avcC
//     configuration record, AVCC to Annex B conversion, emulation
//     prevention removal and insertion (nal.go).
//   - BitReader/BitWriter: u(n), ue(v), se(v) with sticky errors (bits.go).
//   - SPS (with VUI and HRD), PPS (with FMO syntax), slice header, with
//     every value range-checked (sps.go, pps.go, slice.go).
//   - Picture order count, all three types (poc.go).
//   - Session: picture boundary detection, frame_num gap handling,
//     reference marking (sliding window, MMCO 1-6), reference list
//     construction and modification for frames and fields, and output
//     order (C.4.5.3 bumping), producing a stream of events that a
//     hardware back end turns into driver calls (session.go, dpb.go).
//   - Writer: SPS, PPS, slice header, AUD and Annex B packaging for the
//     encoder side (writer.go).
//
// Nothing here is specific to one driver API. Pictures are identified by
// an opaque caller-chosen ID (a VA surface, a D3D texture index, ...).
//
// Limits. The package rejects (ErrUnsupported) data partitioning (NAL
// types 2-4), and skips SVC/MVC/3D extension NAL units (types 14, 15, 20,
// 21) after reading their header. FMO/ASO (Baseline slice groups,
// arbitrary slice order), redundant pictures and 4:4:4 are parsed and
// reported through Session.Features, because hardware decoders generally
// do not support them; redundant slices are not passed on as Slice events.
// Bit depths up to 14 are accepted by the parser. The DPB holds at most 16
// frames plus the current picture.
//
// Notes for hardware back ends (verified with VA-API on Mesa/AMD VCN
// against the JVT conformance suite):
//
//   - Picture IDs: set Picture.ID while handling EventPictureStart, or set
//     Session.AllocID (required with PushAccessUnit).
//   - Use Picture.RefTopPOC/RefBottomPOC for the current picture's POC:
//     they differ from TopPOC/BottomPOC only for an MMCO5 picture, and
//     later pictures reference it with them.
//   - Scaling lists are stored in scan (bitstream) order; VA-API wants
//     raster order (ScanToRaster4x4, ScanToRaster8x8).
//   - Non-existing frames (frame_num gaps) carry the ID of the last real
//     reference picture decoded before the gap and report POC 0. Deduplicate
//     Picture.RefFrames by ID for APIs that index references by surface.
//   - SliceHeader.HeaderBits is VA's slice_data_bit_offset (RBSP bits,
//     NAL header included); HeaderEPB counts emulation prevention bytes
//     inside the header.
//   - RefPic with ID -1 marks "no reference picture" list entries.
//
// Robustness contract: no function panics or loops without bound on any
// input; every count read from the stream is bounded before use; errors
// wrap ErrCorrupt or ErrUnsupported. Exported entry points also recover
// from panics as defence in depth, converting them to ErrCorrupt.
//
// Concurrency: a Session is driven by one goroutine. Parsing functions are
// safe for concurrent use on distinct inputs.
package h264syntax
