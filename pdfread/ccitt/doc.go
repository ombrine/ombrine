// Package ccitt decodes CCITT Group 3 and Group 4 fax data (ITU-T T.4 and
// T.6) as used by PDF's CCITTFaxDecode filter and by JBIG2's MMR-coded
// bitmaps. It is written from scratch for untrusted input.
//
// # Coverage
//
//   - One-dimensional Modified Huffman rows (K = 0), mixed 1D/2D rows with
//     a tag bit per row (K > 0) and pure two-dimensional rows (K < 0):
//     pass, horizontal and all seven vertical modes, terminating and
//     makeup codes including the extended makeup codes 1792-2560, and the
//     uncompressed-mode extension (entered from 1D or 2D, exit with tag).
//   - EOL codes with or without fill bits, EncodedByteAlign (both the
//     "EOL ends on a byte boundary" and "row starts on a byte boundary"
//     layouts), RTC and EOFB terminators (recognised whether or not
//     EndOfBlock is set), any row width up to the limit.
//   - Output rows are packed MSB-first, one bit per pixel, padded to a
//     byte, with 1 = black; PDF's BlackIs1 is the caller's business.
//
// # Damaged data
//
// Behaviour follows what pdf.js and poppler tolerate. With Rows known,
// exactly Rows rows are decoded and anything after them (missing EOFB,
// trailing garbage) is ignored; a short last row is completed with white
// without error. Invalid codes end the decode with ErrDamaged unless the
// stream has EOLs, in which case the damaged row is kept (completed with
// white) and decoding resumes at the next EOL; ErrDamaged is then only
// reported once more than DamagedRowsBeforeError rows were damaged.
// Out-of-order changing elements are clamped and count as damage. Except
// for ErrTooLarge, the rows returned with an error are valid partial
// output.
//
// # Limits
//
// Decode accepts up to 1<<20 columns and caps the output at maxOut bytes
// (256 MiB when maxOut <= 0). DecodeMMR accepts widths up to 1<<24; its
// caller bounds width*height. Working memory is proportional to the
// colour changes actually decoded per row, and every loop consumes input
// bits or output pixels, so time is linear in input plus output. Exported
// functions recover from panics as a last line of defence.
package ccitt
