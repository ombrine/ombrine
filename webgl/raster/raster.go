// Package raster is the rasteriser and per-fragment back end of the
// software WebGL implementation: primitive assembly of post-vertex-shading
// data, clipping, culling, perspective-correct interpolation, tile-binned
// multithreaded rasterisation in 2x2 quads, fragment shading through a
// callback, depth/stencil/blend/mask operations writing into webgl/tex
// images, plus Clear, ClearBuffer* and BlitFramebuffer.
//
// Conventions: window coordinates have y up and pixel (x, y) is row y of a
// tex.Image (row 0 = bottom), as in GL; the caller flips when presenting.
// All state values are GL enums. Nothing here validates GL rules (that is
// the webgl package's job), but every input is handled robustly: NaN/Inf or
// huge coordinates, bad indices and odd state never panic or hang.
package raster

import (
	"errors"
	"fmt"
	"sync/atomic"

	"browser/webgl/tex"
)

// GL enums used by the state.
const (
	// Primitive modes.
	POINTS         = 0x0000
	LINES          = 0x0001
	LINE_LOOP      = 0x0002
	LINE_STRIP     = 0x0003
	TRIANGLES      = 0x0004
	TRIANGLE_STRIP = 0x0005
	TRIANGLE_FAN   = 0x0006

	// Faces.
	FRONT          = 0x0404
	BACK           = 0x0405
	FRONT_AND_BACK = 0x0408
	CW             = 0x0900
	CCW            = 0x0901

	// Comparison functions (depth, stencil).
	NEVER    = 0x0200
	LESS     = 0x0201
	EQUAL    = 0x0202
	LEQUAL   = 0x0203
	GREATER  = 0x0204
	NOTEQUAL = 0x0205
	GEQUAL   = 0x0206
	ALWAYS   = 0x0207

	// Stencil operations.
	KEEP      = 0x1E00
	REPLACE   = 0x1E01
	INCR      = 0x1E02
	DECR      = 0x1E03
	INVERT    = 0x150A
	INCR_WRAP = 0x8507
	DECR_WRAP = 0x8508

	// Blend factors.
	ZERO                     = 0
	ONE                      = 1
	SRC_COLOR                = 0x0300
	ONE_MINUS_SRC_COLOR      = 0x0301
	SRC_ALPHA                = 0x0302
	ONE_MINUS_SRC_ALPHA      = 0x0303
	DST_ALPHA                = 0x0304
	ONE_MINUS_DST_ALPHA      = 0x0305
	DST_COLOR                = 0x0306
	ONE_MINUS_DST_COLOR      = 0x0307
	SRC_ALPHA_SATURATE       = 0x0308
	CONSTANT_COLOR           = 0x8001
	ONE_MINUS_CONSTANT_COLOR = 0x8002
	CONSTANT_ALPHA           = 0x8003
	ONE_MINUS_CONSTANT_ALPHA = 0x8004

	// Blend equations.
	FUNC_ADD              = 0x8006
	MIN                   = 0x8007
	MAX                   = 0x8008
	FUNC_SUBTRACT         = 0x800A
	FUNC_REVERSE_SUBTRACT = 0x800B

	// Clear / blit masks and blit filters.
	DEPTH_BUFFER_BIT   = 0x0100
	STENCIL_BUFFER_BIT = 0x0400
	COLOR_BUFFER_BIT   = 0x4000
	NEAREST            = 0x2600
	LINEAR             = 0x2601
)

// Limits.
const (
	MaxDrawBuffers = 4   // MAX_DRAW_BUFFERS / MAX_COLOR_ATTACHMENTS
	MaxVaryings    = 128 // varying scalar components per vertex
	MaxLanes       = 64  // lanes of a FragBatch
	MaxQuads       = 16  // 2x2 quads of a FragBatch
	TileSize       = 64  // binning tile edge in pixels
	MaxPointSize   = 1024
)

// Attachment is a framebuffer attachment: an image (texture level/face or
// renderbuffer) and the slice of 3D/2D-array images. Img nil means none.
type Attachment struct {
	Img   *tex.Image
	Layer int
}

// Framebuffer is the set of attachments a draw, clear or blit uses.
type Framebuffer struct {
	Color [MaxDrawBuffers]Attachment // COLOR_ATTACHMENT0..3
	// DrawBuffers maps fragment output / draw buffer i to a colour
	// attachment index (glDrawBuffers); -1 is NONE. Set it explicitly
	// (DefaultDrawBuffers is the initial GL state); the zero value maps
	// every draw buffer to attachment 0.
	DrawBuffers [MaxDrawBuffers]int
	Depth       Attachment // image with a depth component
	Stencil     Attachment // image with a stencil component (may be the same image as Depth)
}

// DefaultDrawBuffers is the initial glDrawBuffers state: buffer 0 writes
// attachment 0, the others NONE.
var DefaultDrawBuffers = [MaxDrawBuffers]int{0, -1, -1, -1}

// Size returns the framebuffer size: the minimum over the attachments
// (0, 0 without attachments).
func (fb *Framebuffer) Size() (w, h int) {
	first := true
	add := func(a Attachment) {
		if a.Img == nil {
			return
		}
		if first || a.Img.W < w {
			w = a.Img.W
		}
		if first || a.Img.H < h {
			h = a.Img.H
		}
		first = false
	}
	for _, a := range fb.Color {
		add(a)
	}
	add(fb.Depth)
	add(fb.Stencil)
	return
}

// StencilFace is the stencil state of one face.
type StencilFace struct {
	Func      uint32
	Ref       int32
	ValueMask uint32
	WriteMask uint32
	Fail      uint32 // stencil test fails
	ZFail     uint32 // stencil passes, depth fails
	ZPass     uint32 // both pass
}

// BlendState is the blend state of one draw buffer.
type BlendState struct {
	Enable                             bool
	SrcRGB, DstRGB, SrcAlpha, DstAlpha uint32
	EqRGB, EqAlpha                     uint32
}

// State is the fixed-function state of a draw (and the parts of it clear
// and blit use: scissor and masks).
type State struct {
	Viewport            [4]int // x, y, width, height
	DepthNear, DepthFar float32
	ScissorTest         bool
	Scissor             [4]int // x, y, width, height
	CullFace            bool
	CullMode            uint32 // FRONT, BACK, FRONT_AND_BACK
	FrontFace           uint32 // CW, CCW
	PolygonOffsetFill   bool
	OffsetFactor        float32
	OffsetUnits         float32
	DepthTest           bool
	DepthFunc           uint32
	DepthMask           bool
	StencilTest         bool
	StencilFront        StencilFace
	StencilBack         StencilFace
	Blend               [MaxDrawBuffers]BlendState
	BlendColor          [4]float32
	ColorMask           [MaxDrawBuffers][4]bool
	// Multisample says the framebuffer is (logically) multisampled; only
	// then do alpha-to-coverage and sample coverage apply (approximated
	// with a 2x2 ordered dither since storage is single-sample).
	Multisample           bool
	SampleAlphaToCoverage bool
	SampleCoverage        bool
	SampleCoverageValue   float32
	SampleCoverageInvert  bool
}

// DefaultState returns the initial GL state for a w x h drawing buffer.
func DefaultState(w, h int) State {
	sf := StencilFace{Func: ALWAYS, ValueMask: 0xFFFFFFFF, WriteMask: 0xFFFFFFFF, Fail: KEEP, ZFail: KEEP, ZPass: KEEP}
	s := State{Viewport: [4]int{0, 0, w, h}, DepthNear: 0, DepthFar: 1, Scissor: [4]int{0, 0, w, h},
		CullMode: BACK, FrontFace: CCW, DepthFunc: LESS, DepthMask: true, StencilFront: sf, StencilBack: sf,
		SampleCoverageValue: 1}
	for i := range s.Blend {
		s.Blend[i] = BlendState{SrcRGB: ONE, DstRGB: ZERO, SrcAlpha: ONE, DstAlpha: ZERO, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD}
		s.ColorMask[i] = [4]bool{true, true, true, true}
	}
	return s
}

// Vertices is post-vertex-shading data.
type Vertices struct {
	Pos       []float32 // clip coordinates, 4 per vertex (x, y, z, w)
	Var       []float32 // varyings, NVar per vertex (row-major)
	NVar      int       // varying components per vertex (<= MaxVaryings)
	Flat      []bool    // per component: flat (taken bit-exact from the provoking vertex, the last one); nil = all smooth
	PointSize []float32 // per vertex gl_PointSize (POINTS); nil = 1
}

// FragBatch is up to 16 2x2 quads of fragments handed to the fragment
// shader. Lanes 4k..4k+3 are a quad ordered (x,y), (x+1,y), (x,y+1),
// (x+1,y+1). Quads of different primitives may share a batch (never
// overlapping pixels). Lanes not in Covered are helper lanes: they carry
// interpolated (extrapolated) inputs for derivatives, but their outputs
// are ignored.
type FragBatch struct {
	N       int    // lanes in use (a multiple of 4)
	Covered uint64 // bit i: lane i is a real fragment
	Front   uint64 // bit i: lane i's primitive is front facing (gl_FrontFacing)

	X, Y       [MaxLanes]int32   // window pixel (gl_FragCoord.xy = X+0.5, Y+0.5)
	Z          [MaxLanes]float32 // window depth after polygon offset (gl_FragCoord.z)
	InvW       [MaxLanes]float32 // 1/w_clip (gl_FragCoord.w)
	PointCoord [2][MaxLanes]float32
	NVar       int
	Var        [MaxVaryings][MaxLanes]float32 // interpolated varyings (rows = Vertices components)

	// Outputs written by Shade. Out holds float outputs per draw buffer;
	// OutI integer outputs (int/uint bits) for integer attachments; Depth
	// gl_FragDepth when Draw.WritesDepth; Kill the discarded lanes.
	Out   [MaxDrawBuffers][4][MaxLanes]float32
	OutI  [MaxDrawBuffers][4][MaxLanes]int32
	Depth [MaxLanes]float32
	Kill  uint64
}

// Shader shades fragment batches; one object per worker goroutine (never
// called concurrently).
type Shader interface {
	Shade(b *FragBatch)
}

// Draw is one draw call.
type Draw struct {
	Mode    uint32
	Verts   *Vertices
	Indices []uint32 // vertex indices in primitive order; nil = 0..len(Pos)/4-1. Out-of-range indices drop their primitive.
	State   *State
	FB      *Framebuffer
	// NewShader returns the shading object of worker i (0 <= i <
	// Rasterizer.Workers()); called at most once per worker per draw.
	NewShader   func(worker int) Shader
	Discards    bool // the shader may discard (disables early depth/stencil)
	WritesDepth bool // the shader writes gl_FragDepth
	Broadcast   bool // gl_FragColor: Out[0] is written to every draw buffer
	Abort       *atomic.Bool
	// Samples, when non-nil, is incremented by the number of fragments
	// that passed every test (occlusion queries).
	Samples *atomic.Int64
}

// ErrAborted is returned when the abort flag stopped a draw (partial
// output is kept).
var ErrAborted = errors.New("raster: draw aborted")

// PanicError reports a panic recovered in a worker (a bug, or a panicking
// shader callback); the webgl package turns it into context loss.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string { return fmt.Sprintf("raster: panic in worker: %v", e.Value) }
