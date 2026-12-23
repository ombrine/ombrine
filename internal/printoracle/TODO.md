# internal/printoracle TODO

- Run: `go run ./cmd/printoracle` (ours vs Chromium; linux, needs chromium; poppler
  optional for -validate and failure PNGs), `-chrome=false` (ours vs testdata/print/expect),
  `-update -ours=false` (re-record expectations after changing a case or the reader).
  `go test ./internal/printoracle` checks ours against the recorded expectations
  (known_failure cases are logged as XFAIL/XPASS, not failed).
- Known failures (see the known_failure field of each case): Chromium fragments flex/grid
  items and table rows, starts monolithic content taller than a page on a fresh page,
  moves too-tall break-inside: avoid blocks to a fresh page, prints no blank pages for
  break-before: left/right; a few one-line-off breaks and line-wrapping drift.
- Chromium's printToPDF quirks the spec mapping mimics: margins truncated to whole points;
  @page margins win over the printToPDF margins (cases set css_margins). @page sizes are
  rounded to whole points by Chromium (not mimicked: our side uses exact sizes).
- Not compared: headers/footers (displayHeaderFooter=false), backgrounds/images
  (text only), links, page ranges beyond page selection. Possible additions: image
  XObject placement (to check monolithic images without text), y-position comparison by
  default (-ytol), RTL/vertical writing modes, @page margin boxes once supported.
- The reader ignores non-rectangular clip shapes (uses the clip path's bounding box),
  form XObject /BBox clipping, vertical writing (Identity-V) and Type 3 glyph procedures.
