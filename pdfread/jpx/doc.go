// Package jpx is a JPEG 2000 (ISO/IEC 15444-1, Part 1) decoder for the PDF
// JPXDecode filter, written in pure Go for untrusted input.
//
// # Coverage
//
//   - Containers: JP2/JPX box files (signature variants tolerated; the
//     jp2h/jpch/jplh superboxes with ihdr, colr, pclr, cmap and cdef are
//     read, others skipped; a damaged box structure falls back to a scan
//     for the codestream) and raw J2K codestreams.
//   - Markers: SIZ, COD, COC, QCD, QCC, RGN (ROI maxshift), POC, PPM, PPT;
//     TLM, PLM, PLT, CRG, COM and unknown segments are skipped. Coding
//     parameters follow the standard precedence (tile COC > tile COD >
//     main COC > main COD, likewise for quantisation).
//   - Tiles and tile-parts (including Psot = 0 and a resynchronisation on
//     damaged Psot values), all five progression orders and POC
//     progression changes, user-defined precincts, SOP/EPH markers.
//   - Tier-2 packet header decoding with tag trees, Lblock and the
//     codeword-segment rules of every code-block style.
//   - Tier-1 EBCOT (significance propagation, magnitude refinement and
//     cleanup passes, MQ decoder) with all Part 1 code-block style flags:
//     selective arithmetic bypass, context reset, termination on each
//     pass, vertically causal contexts, predictable termination (decoded
//     like normal termination) and segmentation symbols.
//   - Dequantisation (none, scalar derived, scalar expounded; guard bits;
//     mid-point reconstruction of partially decoded coefficients).
//   - Inverse 5/3 (int32) and 9/7 (float32) DWT with arbitrary tile and
//     image offsets and odd sizes; inverse RCT/ICT; DC level shift; signed
//     components; component subsampling; Options.Reduce.
//   - Output: 8-bit interleaved samples; JP2 palettes applied; subsampled
//     components upsampled; sYCC/YCbCr converted to RGB and YCCK to CMYK;
//     channels reordered by cdef, with the opacity channel reported.
//
// Not supported: Part 2 extensions (arbitrary wavelets, multi-component
// transform extensions, non-linear point transforms), HTJ2K (Part 15)
// code-blocks, more than MaxComponents components, more than MaxPrecision
// bits per sample, and code-blocks with more than 30 magnitude bit-planes
// (decoded as zero).
//
// # Robustness and limits
//
// Truncated codestreams are common in PDFs; Decode returns what could be
// decoded (missing code-block data reads as zero coefficients) with a nil
// error as long as the headers are usable. Every exported entry point
// recovers panics and reports them as ErrFormat.
//
// The image size is checked against Options.MaxPixels before any
// image-sized allocation (also the sum of the component sizes, and the
// full-resolution size against MaxPixels·4^Reduce); tiles are decoded one
// at a time. Per-precinct and per-code-block bookkeeping is allocated
// only when a packet actually references it and is charged against a
// budget proportional to MaxPixels; packet-header code-block visits and
// tier-1 work (samples × coding passes) are budgeted proportionally to
// the image size, and the number of packets iterated is budgeted
// proportionally to the input size. When a budget runs out decoding stops
// and the partial image is returned. Tier-1 stops decoding a code-block
// once its data is exhausted.
package jpx
