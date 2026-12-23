package text

import (
	"browser/gfx"
	"browser/internal/geom"
)

// GlyphSink is implemented by vector sinks (gfx.VectorSink, see
// gfx/vector.go) that draw text natively, such as the PDF writer, which
// embeds the fonts and keeps the text selectable.
type GlyphSink interface {
	// DrawGlyphs fills (stroke nil) or strokes the glyphs of run, its
	// baseline origin at origin (user space). src, when not empty, is the
	// text the run was shaped from (Glyph.Cluster are byte offsets in
	// it). It returns false to have the caller draw the outlines instead.
	DrawGlyphs(run ShapedRun, src string, origin geom.Point, paint gfx.Paint, stroke *gfx.StrokeStyle, st *gfx.VectorState) bool
}

// DrawTextSource is DrawText with the source text of the run, which
// vector sinks use to make the text extractable (ToUnicode).
func DrawTextSource(c *gfx.Canvas, run ShapedRun, src string, origin geom.Point, paint gfx.Paint) {
	if len(run) == 0 {
		return
	}
	if c.VectorSink() == nil {
		DrawText(c, run, origin, paint)
		return
	}
	if drawColorRun(c, run, origin, paint) {
		return
	}
	vectorText(c, run, src, origin, paint, nil)
}

// vectorText draws run on a canvas in vector mode: natively when the
// sink can, else as outlines (never as device-resolution masks).
func vectorText(c *gfx.Canvas, run ShapedRun, src string, origin geom.Point, paint gfx.Paint, stroke *gfx.StrokeStyle) {
	if gs, ok := c.VectorSink().(GlyphSink); ok {
		st := c.VectorState()
		if gs.DrawGlyphs(run, src, origin, paint, stroke, &st) {
			return
		}
	}
	if stroke != nil {
		c.Stroke(run.Path(origin), *stroke, paint)
		return
	}
	c.Fill(run.Path(origin), gfx.NonZero, paint)
}
