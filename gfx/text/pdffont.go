package text

import "browser/gfx/text/sfnt"

// FontProgram describes the font program behind a face, for writers that
// embed fonts (the PDF writer, gfx/pdf).
type FontProgram struct {
	// Font is the parsed font (nil when the face has no sfnt program,
	// e.g. test faces): glyph IDs of the face index it.
	Font *sfnt.Font
	// Key identifies the font program (with Instance): faces with equal
	// keys share glyph IDs and outlines.
	Key uint64
	// Instance is true for a variable-font instance at non-default
	// coordinates: the program's outlines are not the face's (draw the
	// face's GlyphPath instead).
	Instance bool
	// Bold and Oblique request synthetic emboldening / slanting.
	Bold, Oblique bool
	// Invisible faces draw nothing (web font block period).
	Invisible bool
	// Color is true for color (emoji) fonts.
	Color bool
}

// FontProgramOf returns the font program of face, unwrapping fallback and
// synthetic wrappers. ok is false for faces without one; their glyphs can
// still be drawn from GlyphPath.
func FontProgramOf(face Face) (fp FontProgram, ok bool) {
	if face == nil {
		return fp, false
	}
	fp.Bold, fp.Oblique = syntheticFlags(face)
	fp.Invisible = isInvisible(face)
	sf, isSfnt := baseFace(face).(*sfntFace)
	if !isSfnt || sf.f == nil {
		return fp, false
	}
	fp.Font = sf.f
	root := sf.varRoot()
	fp.Key = root.id
	fp.Instance = sf.vi != nil
	if fp.Instance {
		fp.Key = sf.id
	}
	fp.Color = sf.otState().color
	return fp, true
}

// BaseFace returns the face that actually provides the glyphs of face
// (fallback, synthetic and invisible wrappers removed).
func BaseFace(face Face) Face { return baseFace(face) }
