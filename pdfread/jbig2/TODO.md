# pdfread/jbig2 notes

Notes for the pdfread owner:

- Output is 1 = black (native JBIG2). PDF readers invert it for an image in
  DeviceGray with the default Decode array (pdf.js does `data[i] ^= 0xFF`).
- Display the returned page even when `err != nil`. If err is ErrTooLarge, the
  page may be blank. The page can be shorter than the image /Height (striped
  pages that end early), so pad or crop it to the image dimensions.
- Consider deriving `Options.MaxPixels` from the image dictionary,
  e.g. `max(Width*Height, 1<<24)` capped at the default. That caps the CPU a
  hostile stream can cost: decoding costs about 10-35 ns per pixel, and the
  total budget is 4*MaxPixels pixels. At the default (64M) the worst case is
  several seconds per image; with 1<<24 it is about 2 s.
- When several pages (images) share one JBIG2Globals stream, decode it once
  with `DecodeGlobals` and call `DecodeWithGlobals` per page. The result is
  immutable and safe to share across goroutines. Scanned books often keep a
  large symbol dictionary there: in one 185 KB sample the globals cost ~150 ms
  and each page ~25 ms.
- `zz_dbg_test.go` in this directory is a leftover one-line file (just
  `package jbig2`). The no-delete rule stopped me removing it, so please
  delete it. `zz*` is gitignored, so it won't be committed by accident.

Known divergences from other decoders, checked with oracle_test.go:

- jbig2dec (Ghostscript): no intermediate generic regions; ignores HDEFPIXEL
  in halftone regions; garbles page refinement away from the origin.
- poppler: TPGRON typical prediction; the AND operator at byte edges; text
  region clipping at the left edge; rotated halftone grids.

In each case the other decoder agrees with this one, the spec does, or both.

Real-world check: 14 scanned multi-page JBIG2 files (the apache/pdfbox-jbig2
test images: symbol dictionaries, text regions, generic regions) render
bit-identically with poppler and Ghostscript.
