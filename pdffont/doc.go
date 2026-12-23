// Package pdffont is the font-program layer of the PDF renderer: it parses
// the font programs embedded in PDF files (and their stand-alone forms),
// and provides the predefined encodings and glyph-name data the renderer
// needs to map character codes to glyphs and to Unicode.
//
// # Coverage
//
//   - Type 1 (FontFile, PFA, PFB): cleartext part and eexec-encrypted
//     private part, binary or hex, located by content (PDF
//     Length1/Length2 values are often wrong and are not needed); lenIV,
//     Subrs, CharStrings, /Encoding (StandardEncoding, "dup code /name
//     put" sequences or literal arrays), FontName, FontMatrix, FontBBox.
//     The charstring interpreter handles hsbw/sbw, all path operators,
//     closepath, callsubr/return, callothersubr/pop (flex, hint
//     replacement, Multiple Master blends with the default master),
//     div, setcurrentpoint and seac; stem hints, dotsection, hstem3 and
//     vstem3 are ignored.
//   - Bare CFF (FontFile3 /Type1C and /CIDFontType0C), first font of the
//     FontSet: name, Top DICT FontMatrix (and per-FD matrices of
//     CID-keyed fonts, see CFF.GlyphFontMatrix), charsets (predefined and
//     formats 0-2), encodings (Standard, Expert, formats 0-1 with
//     supplements), FDSelect formats 0 and 3, charstring widths
//     (defaultWidthX/nominalWidthX). Type 2 charstrings are executed by
//     gfx/text/sfnt on a synthetic 'OTTO' wrapper.
//   - TrueType (FontFile2) and OpenType (FontFile3 /OpenType, glyf or CFF
//     outlines): a tolerant table directory reader; raw cmap subtable
//     lookups by platform/encoding (formats 0, 2, 4, 6, 10, 12, 13), post
//     glyph names (formats 1, 2, 2.5; CFF charset names for OpenType
//     CFF), hmtx advances. Glyphs are loaded by gfx/text/sfnt; when it
//     rejects a damaged PDF subset (missing hhea/hmtx/cmap/post, invalid
//     head, wrong indexToLocFormat, maxp glyph count beyond loca), a
//     minimal sfnt is rebuilt around glyf/loca with a fixed-up head and
//     maxp.
//   - Data: StandardEncoding, WinAnsiEncoding, MacRomanEncoding,
//     MacExpertEncoding, SymbolEncoding, ZapfDingbatsEncoding and
//     PDFDocEncoding as glyph names; the full Adobe Glyph List with the
//     ZapfDingbats list and TeX names (GlyphToUnicode, UnicodeToGlyphName).
//   - Sniff detects the actual format of a font program, since PDF files
//     often embed fonts under the wrong FontFile key.
//
// # Coordinates
//
// Outlines are []sfnt.Segment in glyph space: font units, y up, NOT
// transformed by the FontMatrix (the renderer applies FontMatrix, or
// 1/UnitsPerEm for TrueType). Every contour starts with sfnt.SegMoveTo
// and ends at its start point. Hinting is never applied.
//
// # Concurrency and ownership
//
// Parsed fonts are immutable (lazily built lookup maps are guarded by
// sync.Once) and every exported method is safe for concurrent use by
// several goroutines. Returned slices are owned by the caller.
// ParseType1 and ParseCFF keep no reference to their input;
// ParseTrueType may keep one (the data must not be modified afterwards).
//
// # Limits
//
// Font programs are capped at MaxFontSize. Type 1: ≤ MaxGlyphs
// CharStrings and ≤ MaxSubrs Subrs (also capped by the input size before
// allocating), names ≤ MaxNameLen bytes, MaxCharstringOps executed tokens
// per glyph, subroutine depth ≤ MaxSubrDepth, 48-entry operand and
// OtherSubr stacks, ≤ MaxSegments segments per glyph, finite coordinates
// only. The parsers are linear in the input size and allocate at most
// about twice the input (decrypted private part, glyph tables, synthetic
// sfnt copies); every exported entry point recovers from panics as a last
// line of defence. Damaged input yields partial results where natural
// (Type 1 glyphs decoded before the damage, glyph-level errors that do
// not affect other glyphs).
//
// Not supported: CFF charstring type 1 (Type 1 charstrings inside CFF),
// CFF2 as bare data, cmap format 8, Type 1 ISOLatin1Encoding as a named
// encoding (StandardEncoding is used), OtherSubrs beyond the ones above
// (they return their arguments), seac in CID-keyed CFF fonts, and the
// hint-based rendering adjustments of flex (flex is always drawn as
// curves).
package pdffont
