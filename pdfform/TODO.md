# pdfform — TODO and known gaps

- No JavaScript, by design: keystroke, format (AFNumber_Format, dates),
  calculate and validate scripts are ignored, so computed fields (tax
  form totals) are not updated and values are not formatted.
- Editable combo boxes (/Ff Edit) are shown as a plain select in the
  viewer (the engine has no input+datalist UI): a typed value that is in
  the document is kept, new free text cannot be entered.
- Rich text fields (/RV, /DS) are filled as plain text; /RV is dropped
  on save.
- Appearance layout approximates Acrobat/PDFium: auto size (0 Tf) for
  single-line fields is the height / 1.15 shrunk to fit the width;
  multi-line auto size is at most 12 pt; the vertical position uses
  fixed ascent/descent ratios rather than the font's own metrics.
- Text that the field's /DA font cannot encode switches the whole value
  to Helvetica (WinAnsi), else to glyph outlines of a system face (no
  font embedding): the value is drawn and saved in /V, but the
  appearance's text is not extractable and other viewers redraw it from
  /V only when they regenerate appearances.
- Field locking by signatures (/Lock, DocMDP /P 1) is not enforced:
  locked fields stay editable (the update keeps the signature verifiable
  over its byte range; a validator will report the later changes).
- Saving rewrites changed fields only; fields that are direct objects
  (or have direct widgets) are reported by Save with ErrNotSavable and
  left out. Hybrid forms lose /XFA (Acrobat would otherwise show the
  stale XFA data).
- No "leave page with unsaved changes?" prompt in the viewer.
- Fuzz targets: FuzzForm (load, appearances, edit, save, reopen) and
  FuzzAppearance (hostile /DA, values, geometry, flags).
- Dev-only TestCorpusFill (PDFFORM_CORPUS, PDFFORM_OUT): fills every
  field of real forms, saves, re-opens and compares.
