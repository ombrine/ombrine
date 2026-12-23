package text

import "browser/internal/geom"

// glyphBounds is the cached bounding box of a glyph outline (ok=false: no
// outline).
type glyphBounds struct {
	r  geom.Rect
	ok bool
}

// maxBoundsCache bounds the glyph boxes cached per face.
const maxBoundsCache = 1 << 14

// pathBounds returns the bounds of GlyphPath(g), ok=false when the glyph
// has no outline. The shaper's fallback mark positioning asks for the
// extents of the base and mark glyphs of every mark cluster: computing
// them from the outline each time made it the costliest part of shaping
// text with combining marks.
func (f *sfntFace) pathBounds(g GlyphID) (geom.Rect, bool) {
	f.mu.Lock()
	b, hit := f.bounds[g]
	f.mu.Unlock()
	if hit {
		return b.r, b.ok
	}
	p := f.GlyphPath(g)
	if !p.Empty() {
		b = glyphBounds{r: p.Bounds(), ok: true}
	}
	f.mu.Lock()
	if f.bounds == nil || len(f.bounds) >= maxBoundsCache {
		f.bounds = map[GlyphID]glyphBounds{}
	}
	f.bounds[g] = b
	f.mu.Unlock()
	return b.r, b.ok
}
