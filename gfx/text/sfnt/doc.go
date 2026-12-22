// Package sfnt is a hardened OpenType/TrueType font parser for untrusted
// fonts (web fonts and system fonts). It replaces golang.org/x/image/font/sfnt
// in gfx/text.
//
// # Coverage
//
//   - Containers: sfnt (0x00010000, 'true', 'OTTO') and TTC/OTC
//     collections; WOFF/WOFF2 are decoded to sfnt by gfx/text/woff first.
//     The table directory is validated: every table must lie inside the
//     data, distinct tables may not partially overlap (identical ranges
//     are allowed), the first record of a duplicated tag wins, and the
//     table count is capped. Checksums are ignored.
//   - Tables: head, hhea, maxp, hmtx, vhea/vmtx, OS/2, post (with format
//     1/2 glyph names), name, cmap (formats 0, 2, 4, 6, 10, 12, 13 and 14),
//     legacy kern (formats 0 and 2), loca/glyf, CFF and CFF2. Other tables
//     are exposed raw through Font.Table for gfx/text (layout, color,
//     variations).
//   - Outlines: glyf simple and composite glyphs (2x2/scale transforms,
//     x/y offsets with SCALED_COMPONENT_OFFSET, point matching); CFF Type 2
//     charstrings with global/local subroutines, hint mask skipping, flex
//     operators, the arithmetic operators, seac-style endchar accents and
//     CID-keyed fonts (FDArray/FDSelect with per-FD Private DICTs); CFF2
//     charstrings with vsindex/blend through gfx/text/otvar's
//     ItemVariationStore.
//
// # No hinting
//
// TrueType instructions (fpgm, prep, cvt, glyph programs) and CFF hints are
// intentionally ignored and never executed: hinting VMs are a classic
// attack surface and the renderer draws unhinted, anti-aliased outlines.
// Glyph instructions are skipped by length; CFF stem hints are only
// counted so hintmask bytes can be skipped.
//
// # Limits
//
// Every read goes through a bounds-checked view type; nothing slices font
// data with unchecked offsets. Parse validates headers and array bounds
// and allocates only the table directory (≤ MaxTables records), the
// FDArray (≤ MaxFDs entries) and the CFF2 ItemVariationStore index
// (proportional to its size); per-glyph data is located on demand.
// Private DICTs are capped at 64 KiB each and 1 MiB in total per font, so
// FDArray entries sharing one cannot multiply the parsing work.
// Glyph loading is bounded by MaxGlyphPoints, MaxCompositeDepth,
// MaxComponents, MaxCharstringOps (which also pays for CFF2 region scalar
// computation; vsindex may appear once, before any blend, and blend uses
// at most 511 regions) and MaxSubrDepth, with charstring stacks of 48
// (CFF2: 513) operands. All charstring and DICT numbers stay finite.
// Name strings are capped at MaxNameLen bytes, and name lookup decodes at
// most a few records per name ID.
// Malformed glyphs fail individually (ErrFormat/ErrBudget) without
// affecting the rest of the font.
//
// Not supported: CFF FontMatrix scaling (outlines are in font units, as
// with x/image), CFF Expert charsets for seac, cmap format 8, Apple 'kern'
// state tables, bitmap glyphs (see gfx/text/otcolor).
package sfnt
