# pdfread/jbig2 notes

Notes for the pdfread owner:

- Output is 1 = black (native JBIG2). PDF readers invert it for an image in
  DeviceGray with the default Decode array (done: inverted in pdfread/filter_bilevel.go).
- Display the returned page even when `err != nil`. If err is ErrTooLarge, the
  page may be blank. The page can be shorter than the image /Height (striped
  pages that end early), so pad or crop it to the image dimensions (done:
  handled by pdfread/filter_bilevel.go and pdfrender/image.go).
- Consider deriving `Options.MaxPixels` from the image dictionary,
  e.g. `max(Width*Height, 1<<24)` capped at the default (done in
  pdfread/filter_bilevel.go).
- When several pages (images) share one JBIG2Globals stream, decode it once
  with `DecodeGlobals` and call `DecodeWithGlobals` per page (done: cached
  in pdfread/filter_bilevel.go jbig2GlobalsCache).
- `zz_dbg_test.go` in this directory (done: already removed).

Known divergences from other decoders, checked with oracle_test.go:

- jbig2dec (Ghostscript): no intermediate generic regions; ignores HDEFPIXEL
  in halftone regions; garbles page refinement away from the origin.
- poppler: TPGRON typical prediction; the AND operator at byte edges; text
  region clipping at the left edge; rotated halftone grids.

In each case the other decoder agrees with this one, the spec does, or both.

Real-world check: 14 scanned multi-page JBIG2 files (the apache/pdfbox-jbig2
test images: symbol dictionaries, text regions, generic regions) render
bit-identically with poppler and Ghostscript.
