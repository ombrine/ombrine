# pdfrender — TODO and known gaps

- Colour management: ICCBased spaces use their alternate / component
  count (no profile evaluation); CMYK uses a polynomial fit of a SWOP-like
  profile with black point compensation; DCT CMYK images are converted by
  imagecodec's simpler formula. Overprint is ignored.
- Knockout groups are approximated (each element composited normally);
  non-isolated groups are rendered isolated.
- Stroke adjustment is not implemented: hairline grids and barcodes look
  slightly heavier/blurrier than in poppler (oracle: example-grid,
  barracuda barcodes ~15% differing pixels at 100 dpi).
- Type 3 glyphs are re-interpreted at every use (no glyph cache);
  Type 1/CFF/TrueType glyph outlines are cached per font.
- Text render mode 7 (clip) works; modes 4–6 fill/stroke then clip.
- Annotations: appearance streams only (/N, /AS); form field
  appearances for changed values and for fields without one come from
  pdfform through RenderOptions.Appearance (the viewer); other
  annotation types without an appearance (and popups) are not drawn.
- Symbol substitutes: ZapfDingbats/Symbol codes go through Unicode, then
  the raw code and U+F000+code (URW D050000L maps the font's codes),
  so check-box marks show; no built-in dingbat outlines when no such
  face is installed.
- Optional content: the default configuration (/D BaseState, ON, OFF) hides
  marked content, XObjects and annotations; OCMD /VE visibility expressions
  and /AS /Event /View (/Usage /View /ViewState) auto-states are evaluated
  (done 2026-12-25). /Event /Print auto-states (for RenderOptions.Print)
  and /Zoom usage rules are not evaluated yet.
- Shading types 4–7 are tessellated (8x8 per patch) and Gouraud-filled;
  very large meshes stop at the budget.
- Dev-only oracle: TestCorpusRender (PDFRENDER_CORPUS, PDFRENDER_OUT)
  and TestCorpusOracle (PDFRENDER_REF: pdftoppm -r 100 -cropbox renders).
- Fuzz targets: FuzzRender, FuzzPSCalculator, FuzzCMap (fuzz_test.go).
- Dev-only TestJBIG2Corpus (PDFRENDER_JBIG2DIR): renders the PDFs that
  pdfread/jbig2's TestExportOracleCorpus writes (JBIG2_ORACLE_DIR) and
  compares them with the expected bitmaps (60 files, all identical).
- JPX images decode with jpx Options.Reduce when drawn at half size or
  less, capped at 32M pixels (decoder peaks at 5-7 bytes per sample).
  /Decode is not applied to JPX images (only /ImageMask ones would need
  it); Lab and ICC JPX colour spaces fall back to the PDF /ColorSpace or
  the component count.
- Text of CID-keyed CFF fonts without /ToUnicode is empty: mapping CIDs
  through the CIDSystemInfo ordering (Adobe-Japan1, -GB1, -CNS1, -Korea1
  CID-to-Unicode tables) would make such files searchable; the tables
  are large (tens of thousands of entries each).
- Non-embedded simple fonts without /Widths use the standard core font
  metrics (stdwidths.go: Helvetica, Times, Courier families and their
  Arial/Times New Roman/Courier New aliases; ASCII, accented letters and
  common punctuation); Symbol and ZapfDingbats keep the substitute's
  advances.
- Annotations: NoRotate is honoured (turned back about the top-left
  corner); NoZoom (fixed screen size) is not.
