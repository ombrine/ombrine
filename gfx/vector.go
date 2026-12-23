package gfx

import (
	"image"

	"browser/internal/geom"
)

// Vector mode.
//
// SetVectorSink puts a canvas in vector mode: drawing operations are
// forwarded, with the drawing state at the time of the call, to a
// VectorSink (the PDF writer, for printing) instead of being rasterized.
// The canvas keeps its state exactly as in direct mode (transform, alpha,
// operator, shadow, raster clip bounds for culling), so painters need no
// changes. Layers push and pop no pixels; Target and Image return the
// untouched target, so pixel readback (filters) sees nothing drawn.
//
// The clip is passed as a chain (VectorState.Clip) rather than as
// separate clip/save/restore calls: it is part of the saved state, so
// sinks see exactly the clip that applies to each operation, whatever the
// balance of Save/Restore and layers.

// VectorClip is one clip in the chain of clips that apply to an
// operation, innermost first. Path is in user space, CTM maps it to device
// space. Rect is set (and Path is the same rectangle) for ClipRect.
type VectorClip struct {
	Parent *VectorClip
	Path   *Path
	Rule   FillRule
	CTM    geom.Matrix
	Rect   bool
	depth  int
}

// Depth returns the number of clips in the chain (0 for nil).
func (vc *VectorClip) Depth() int {
	if vc == nil {
		return 0
	}
	return vc.depth
}

// maxVectorClipDepth bounds the clip chain; deeper clips are dropped
// (hostile nesting must not make every operation walk a huge chain).
const maxVectorClipDepth = 256

// VectorState is the drawing state of a vector operation.
type VectorState struct {
	CTM    geom.Matrix // user → device (canvas pixels)
	Alpha  float64     // global alpha in [0,1]
	Op     CompositeOp
	Shadow Shadow
	Clip   *VectorClip // nil: no clip
	// image smoothing
	Smoothing bool
	Quality   Filter
}

// VectorSink receives the drawing operations of a canvas in vector mode.
// Paths, masks and images are only valid during the call (sinks copy
// what they keep). Calls come from the canvas' goroutine.
type VectorSink interface {
	// Fill fills p (user space) with paint.
	Fill(p *Path, rule FillRule, paint Paint, st *VectorState)
	// Stroke strokes p (user space) with s and paint.
	Stroke(p *Path, s StrokeStyle, paint Paint, st *VectorState)
	// Image draws the srcRect part of src (src pixels) into dstRect
	// (user space) with filter f.
	Image(src image.Image, srcRect, dstRect geom.Rect, f Filter, st *VectorState)
	// Mask paints paint through mask, positioned in device space at its
	// Rect offset by (dx, dy).
	Mask(mask *image.Alpha, dx, dy int, paint Paint, st *VectorState)
	// PushLayer starts a group composited with o at PopLayer (st is the
	// state at the push: its clip applies to the group as a whole).
	// Calls are balanced: every PushLayer gets a PopLayer.
	PushLayer(o LayerOptions, st *VectorState)
	PopLayer()
}

// SetVectorSink puts the canvas in vector mode with sink s (nil returns
// to direct mode). Call it on a fresh canvas, before drawing.
func (c *Canvas) SetVectorSink(s VectorSink) {
	c.materialize()
	c.vec = s
}

// VectorSink returns the canvas' sink (nil in direct mode).
func (c *Canvas) VectorSink() VectorSink { return c.vec }

// VectorState returns the current drawing state as passed to the sink.
func (c *Canvas) VectorState() VectorState {
	return VectorState{CTM: c.st.ctm, Alpha: c.st.alpha, Op: c.st.op, Shadow: c.st.shadow, Clip: c.st.vclip,
		Smoothing: !c.st.noSmoothing, Quality: c.st.smoothQ}
}

// vecClip adds a clip to the vector clip chain.
func (c *Canvas) vecClip(p *Path, rule FillRule, rect bool) {
	if c.vec == nil {
		return
	}
	d := c.st.vclip.Depth()
	if d >= maxVectorClipDepth {
		return
	}
	c.st.vclip = &VectorClip{Parent: c.st.vclip, Path: p.Clone(), Rule: rule, CTM: c.st.ctm, Rect: rect, depth: d + 1}
}

func (c *Canvas) vecFillRect(r geom.Rect, paint Paint) {
	p := &Path{}
	p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	st := c.VectorState()
	c.vec.Fill(p, NonZero, paint, &st)
}

func (c *Canvas) vecRing(outer geom.Rect, ro CornerRadii, inner geom.Rect, ri CornerRadii, paint Paint) {
	if outer.Empty() {
		return
	}
	st := c.VectorState()
	c.vec.Fill(ringPath(outer, ro, inner, ri), EvenOdd, paint, &st)
}
