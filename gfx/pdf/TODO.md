# gfx/pdf TODO

- Repeating/reflecting nested radial gradients (including distinct centers
  and shrinking circles) emit vector type 3 shadings (done 2026-12-25);
  non-nested cone radial gradients, conic gradients, blurred shadows, and
  masks with non-solid paints use raster fallback (RasterDPI). Conic could
  become a type 6 mesh shading.
- Porter-Duff operators other than source-over (destination-*, clear,
  xor, copy, lighter) cannot be expressed: destination-* and clear are
  dropped, the others paint as source-over.
- Pixel readback in vector mode (CSS filters reading Target) sees nothing
  drawn; layout should rasterize filtered subtrees itself when printing.
- seac accented glyphs of non-CID CFF fonts are drawn as outlines (plus
  invisible text); they could be decomposed into their components.
- CFF2 (variable OpenType CFF) and variable instances at non-default
  coordinates use Type 3 fonts from outlines; a glyf instancer would keep
  them as TrueType.
- A glyph used for several texts (contextual alternates, .notdef) gets one
  ToUnicode entry; ActualText marked content would fix extraction.
- Vertical writing (Identity-V, vmtx) is not used: vertical text is drawn
  with horizontal glyph runs as layout paints it.
- Tagged PDF (structure tree, accessibility) and PDF/A (XMP) metadata are
  not written. The document outline is (SetOutline, outline.go).
- Cross-reference streams and object streams would make files smaller.
- Validation was done with poppler (pdfinfo/pdffonts/pdftotext/pdftoppm);
  qpdf is not installed on the lab hosts.
