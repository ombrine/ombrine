# pdffont TODO / notes for the PDF renderer

## Notes for pdfrender (lead)

- Outlines are in glyph space (font units, y up). Apply `FontMatrix()` for Type 1 and CFF
  (`CFF.GlyphFontMatrix(gid)` for CID-keyed CFF: FD matrix, combined with a non-default Top DICT
  matrix), and `1/UnitsPerEm()` for TrueType/OpenType (for OpenType CFF the CFF FontMatrix is
  normally `1/unitsPerEm` too; `TrueType.CFF().FontMatrix()` is available).
- `Sniff(data)` tells the real format of a FontFile/FontFile2/FontFile3 stream: PDFs often embed
  CFF under FontFile3 /OpenType, OpenType under FontFile2, PFB under FontFile, etc.
- TrueType symbolic fonts: `CmapLookup` is a raw lookup; for (3,0) retry `0xF000|code` yourself,
  and for (1,0) map through MacRoman as ISO 32000 9.6.6.4 says.
- `Type1.Glyph` returns partial (closed) outlines with an error for damaged charstrings; CFF and
  TrueType return nil on error.
- CID-keyed CFF used as CIDFontType0: `GlyphByCID`. A name-keyed CFF (Type1C) under a
  CIDFontType0 uses CID = GID (`GlyphByCID` returns the identity).
- Text extraction fallback: `GlyphToUnicode(name)`; for name-keyed substitute fonts
  `UnicodeToGlyphName(r)` / `UnicodeToGlyphNames(r)` (then try "uniXXXX").

## Possible follow-ups

- Type 1 ISOLatin1Encoding as a named /Encoding (done 2026-12-25).
- CFF charstring type 1 (Type 1 charstrings inside CFF); bare CFF2 data.
- cmap format 8.
- Multiple Master Type 1 fonts: blended via /WeightVector in OtherSubrs 14-18 (done 2026-12-25).
- Flex is always drawn as curves (no small-size line replacement).
