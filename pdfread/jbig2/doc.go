// Package jbig2 decodes JBIG2 bilevel images (ITU-T T.88) as embedded in
// PDF by the JBIG2Decode filter: the stream holds the segments of one page
// without a file header, and the optional JBIG2Globals stream holds shared
// segments that are processed first. The decoder is written from scratch
// in pure Go for untrusted input.
//
// # Coverage
//
//   - Segment headers with every referred-to segment and page association
//     encoding, unknown data lengths (0xFFFFFFFF) for immediate generic
//     regions, and (although PDF does not use them) stand-alone file
//     headers in sequential or random-access organisation.
//   - Page information, including striped pages of unknown height that
//     grow with end-of-stripe segments and regions, the default pixel
//     value and the OR/AND/XOR/XNOR/REPLACE combination operators; end of
//     page/stripe/file segments.
//   - Generic regions: MQ arithmetic coding with templates 0-3, adaptive
//     template pixels and typical prediction (TPGDON), and MMR coding
//     (T.6, decoded by package browser/pdfread/ccitt).
//   - Symbol dictionaries and text regions, arithmetic and Huffman coded:
//     standard tables B.1-B.15, user tables (code table segments),
//     symbol ID Huffman tables, height class collective bitmaps (MMR or
//     uncompressed), refinement/aggregate symbols, symbol instance
//     refinement, all reference corners, transposition and strips, export
//     flags and retained/reused decoding contexts.
//   - Generic refinement regions (templates 0 and 1, TPGRON), referring
//     to an intermediate region or refining the page in place.
//   - Pattern dictionaries and halftone regions (MMR or arithmetic gray
//     scale planes, skip bitmap, grid vectors).
//
// Unsupported: generic regions with 12 adaptive template pixels
// (EXTTEMPLATE) and colour extensions; such segments are skipped and
// reported. Profiles, extension and unknown segments are skipped.
//
// # API
//
// Decode decodes a page stream together with its globals. Callers that
// render several pages sharing one JBIG2Globals stream (common in scanned
// documents, where it holds a large symbol dictionary) should decode the
// globals once with DecodeGlobals and pass the immutable result to
// DecodeWithGlobals for each page, possibly concurrently.
//
// # Output
//
// Decode returns the first page as packed rows, MSB first, each row
// padded to a whole byte (padding bits are zero), with 1 = black, the
// native JBIG2 convention. PDF's Decode array is applied by the caller.
//
// # Limits
//
// Every count and size read from the stream is checked before
// allocation. Each bitmap (page, region, symbol, pattern, gray-scale
// plane) is limited to Options.MaxPixels pixels and all of them together
// to 4*MaxPixels; composition work (symbol and pattern placement) is
// limited to about MaxPixels byte operations, so arithmetic decoding,
// whose input never runs out (it is padded with 1 bits as the standard
// requires), is bounded by region sizes. Symbol, instance, pattern and
// table line counts have fixed caps, aggregate symbols cannot nest (they
// only refer to existing symbols), and every exported entry point
// recovers panics as a last line of defence. Damaged input yields the
// page decoded so far together with an error; a failing segment does not
// stop the decoding of independent later segments.
package jbig2
