package webgl

import "math"

// Fixed implementation limits (bucketed WebGL 2 minimums, M1 brief).
const (
	maxVertexAttribs     = 16
	maxTextureUnits      = 32 // MAX_COMBINED_TEXTURE_IMAGE_UNITS
	maxFragTextureUnits  = 16
	maxVertTextureUnits  = 16
	maxDrawBuffers       = 4
	maxColorAttachments  = 4
	maxTFBuffers         = 4
	maxUBOBindings       = 24
	maxTextureSize       = 4096
	maxCubeSize          = 4096
	max3DSize            = 2048
	maxArrayLayers       = 2048
	maxRenderbufferSize  = 4096
	maxViewportDim       = 4096
	maxVertexUniformVecs = 256
	maxFragUniformVecs   = 224
	maxVaryingVecs       = 15
	maxUniformBlockSize  = 16384
	uboOffsetAlign       = 256
	maxClientWaitTimeout = 0
	maxSamples           = 4

	attDepth   = maxColorAttachments
	attStencil = maxColorAttachments + 1
	numAttach  = maxColorAttachments + 3 // color, depth, stencil, depth-stencil
)

type stencilFace struct {
	fn                   uint32
	ref                  int32
	valueMask, writeMask uint32
	fail, zfail, zpass   uint32
}

type pixelStore struct {
	alignment, rowLength, imageHeight, skipPixels, skipRows, skipImages int32
}

type texUnit struct {
	tex2D, cube, tex3D, tex2DArray *Texture
}

type indexedBinding struct {
	buf          *Buffer
	offset, size int64 // size 0: whole buffer (bindBufferBase)
}

// attribValue is a current (constant) vertex attribute value.
type attribValue struct {
	kind uint8 // 0 float, 1 int, 2 uint
	v    [4]uint32
}

type glState struct {
	blend, cullFace, depthTest, dither, polyOffsetFill  bool
	sampleA2C, sampleCoverage, scissorTest, stencilTest bool
	rasterDiscard                                       bool

	blendColor                                     [4]float32
	blendEqRGB, blendEqA                           uint32
	blendSrcRGB, blendDstRGB, blendSrcA, blendDstA uint32
	colorMask                                      [4]bool
	depthMask                                      bool
	depthFunc                                      uint32
	depthRange                                     [2]float32
	clearColor                                     [4]float32
	clearDepth                                     float32
	clearStencil                                   int32
	cullFaceMode, frontFace                        uint32
	lineWidth                                      float32
	polyFactor, polyUnits                          float32
	sampleCovValue                                 float32
	sampleCovInvert                                bool
	scissor, viewport                              [4]int32
	stencil                                        [2]stencilFace
	hintMipmap, hintDeriv                          uint32

	pack, unpack  pixelStore
	flipY, premul bool
	colorspace    uint32

	activeTex   int
	units       [maxTextureUnits]texUnit
	samplers    [maxTextureUnits]*Sampler
	arrayBuf    *Buffer
	copyRead    *Buffer
	copyWrite   *Buffer
	pixelPack   *Buffer
	pixelUnpack *Buffer
	uboGeneric  *Buffer
	tfGeneric   *Buffer
	ubo         [maxUBOBindings]indexedBinding
	vao         *VertexArray
	defaultVAO  *VertexArray
	program     *Program
	drawFB      *Framebuffer
	readFB      *Framebuffer
	rb          *Renderbuffer
	tf          *TransformFeedback
	defaultTF   *TransformFeedback
	queryAny    *Query // ANY_SAMPLES_PASSED(_CONSERVATIVE)
	queryTF     *Query // TRANSFORM_FEEDBACK_PRIMITIVES_WRITTEN

	attribs [maxVertexAttribs]attribValue

	// default framebuffer draw/read buffer selection (WebGL 2)
	defDrawBuf uint32
	defReadBuf uint32
}

// resetState sets every piece of GL state to its initial value.
func (c *Context) resetState(width, height int32) {
	s := &c.st
	*s = glState{}
	s.dither = true
	s.blendEqRGB, s.blendEqA = FUNC_ADD, FUNC_ADD
	s.blendSrcRGB, s.blendSrcA = ONE, ONE
	s.blendDstRGB, s.blendDstA = ZERO, ZERO
	s.colorMask = [4]bool{true, true, true, true}
	s.depthMask = true
	s.depthFunc = LESS
	s.depthRange = [2]float32{0, 1}
	s.clearDepth = 1
	s.cullFaceMode = BACK
	s.frontFace = CCW
	s.lineWidth = 1
	s.sampleCovValue = 1
	s.scissor = [4]int32{0, 0, width, height}
	s.viewport = [4]int32{0, 0, width, height}
	for i := range s.stencil {
		s.stencil[i] = stencilFace{fn: ALWAYS, valueMask: 0xFFFFFFFF, writeMask: 0xFFFFFFFF, fail: KEEP, zfail: KEEP, zpass: KEEP}
	}
	s.hintMipmap, s.hintDeriv = DONT_CARE, DONT_CARE
	s.pack.alignment, s.unpack.alignment = 4, 4
	s.colorspace = BROWSER_DEFAULT_WEBGL
	s.defaultVAO = &VertexArray{object: object{ctx: c, gen: c.gen}}
	initAttribs(s.defaultVAO)
	s.vao = s.defaultVAO
	s.defaultTF = &TransformFeedback{object: object{ctx: c, gen: c.gen}}
	s.tf = s.defaultTF
	for i := range s.attribs {
		s.attribs[i] = attribValue{v: [4]uint32{0, 0, 0, math.Float32bits(1)}}
	}
	s.defDrawBuf, s.defReadBuf = BACK, BACK
}

// ---------------------------------------------------------------------------
// Errors

// setError records a GL error flag (each code is kept once until read).
func (c *Context) setError(code uint32) {
	if code == 0 || c.lost {
		return
	}
	for _, e := range c.errs {
		if e == code {
			return
		}
	}
	c.errs = append(c.errs, code)
}

// GetError returns and clears one pending error flag (NO_ERROR if none).
// After a context loss it returns CONTEXT_LOST_WEBGL once.
func (c *Context) GetError() uint32 {
	if c.lostErr {
		c.lostErr = false
		return CONTEXT_LOST_WEBGL
	}
	if c.lostErrPending != 0 {
		e := c.lostErrPending
		c.lostErrPending = 0
		return e
	}
	if c.lost || len(c.errs) == 0 {
		return NO_ERROR
	}
	e := c.errs[0]
	c.errs = append(c.errs[:0], c.errs[1:]...)
	return e
}

// IsContextLost reports whether the context is lost.
func (c *Context) IsContextLost() bool { return c.lost }

// Flush sends pending GPU commands (a no-op in software mode, where
// rendering is synchronous).
func (c *Context) Flush() {
	if c.gpu != nil && !c.lost {
		c.gpu.flushGL()
	}
}

// Finish waits for the GPU (a no-op in software mode).
func (c *Context) Finish() {
	if c.gpu != nil && !c.lost {
		c.gpu.finishGL()
	}
}

// ---------------------------------------------------------------------------
// Capabilities

func (c *Context) capPtr(cap uint32) *bool {
	s := &c.st
	switch cap {
	case BLEND:
		return &s.blend
	case CULL_FACE:
		return &s.cullFace
	case DEPTH_TEST:
		return &s.depthTest
	case DITHER:
		return &s.dither
	case POLYGON_OFFSET_FILL:
		return &s.polyOffsetFill
	case SAMPLE_ALPHA_TO_COVERAGE:
		return &s.sampleA2C
	case SAMPLE_COVERAGE:
		return &s.sampleCoverage
	case SCISSOR_TEST:
		return &s.scissorTest
	case STENCIL_TEST:
		return &s.stencilTest
	case RASTERIZER_DISCARD:
		if c.version == WebGL2 {
			return &s.rasterDiscard
		}
	}
	return nil
}

// Enable enables a capability.
func (c *Context) Enable(cap uint32) { c.setCap(cap, true) }

// Disable disables a capability.
func (c *Context) Disable(cap uint32) { c.setCap(cap, false) }

func (c *Context) setCap(cap uint32, on bool) {
	if c.lost {
		return
	}
	p := c.capPtr(cap)
	if p == nil {
		c.setError(INVALID_ENUM)
		return
	}
	*p = on
}

// IsEnabled reports a capability.
func (c *Context) IsEnabled(cap uint32) bool {
	if c.lost {
		return false
	}
	p := c.capPtr(cap)
	if p == nil {
		c.setError(INVALID_ENUM)
		return false
	}
	return *p
}

// ---------------------------------------------------------------------------
// Blending

func clamp01(f float32) float32 {
	if !(f > 0) { // NaN too
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

// BlendColor sets the constant blend color (clamped to [0, 1] at use for
// fixed-point targets; stored as given, as WebGL 2 requires).
func (c *Context) BlendColor(r, g, b, a float32) {
	if c.lost {
		return
	}
	c.st.blendColor = c.clampColor([4]float32{r, g, b, a})
}

func (c *Context) validBlendEq(m uint32) bool {
	switch m {
	case FUNC_ADD, FUNC_SUBTRACT, FUNC_REVERSE_SUBTRACT:
		return true
	case MIN, MAX:
		return c.version == WebGL2 || c.ext["EXT_blend_minmax"]
	}
	return false
}

// BlendEquation sets both blend equations.
func (c *Context) BlendEquation(mode uint32) { c.BlendEquationSeparate(mode, mode) }

// BlendEquationSeparate sets the RGB and alpha blend equations.
func (c *Context) BlendEquationSeparate(rgb, alpha uint32) {
	if c.lost {
		return
	}
	if !c.validBlendEq(rgb) || !c.validBlendEq(alpha) {
		c.setError(INVALID_ENUM)
		return
	}
	c.st.blendEqRGB, c.st.blendEqA = rgb, alpha
}

func validBlendFactor(f uint32, dst bool, gl2 bool) bool {
	switch f {
	case ZERO, ONE, SRC_COLOR, ONE_MINUS_SRC_COLOR, DST_COLOR, ONE_MINUS_DST_COLOR, SRC_ALPHA, ONE_MINUS_SRC_ALPHA,
		DST_ALPHA, ONE_MINUS_DST_ALPHA, CONSTANT_COLOR, ONE_MINUS_CONSTANT_COLOR, CONSTANT_ALPHA, ONE_MINUS_CONSTANT_ALPHA:
		return true
	case SRC_ALPHA_SATURATE:
		return !dst || gl2
	}
	return false
}

func isConstColor(f uint32) bool { return f == CONSTANT_COLOR || f == ONE_MINUS_CONSTANT_COLOR }
func isConstAlpha(f uint32) bool { return f == CONSTANT_ALPHA || f == ONE_MINUS_CONSTANT_ALPHA }

// BlendFunc sets both blend factor pairs.
func (c *Context) BlendFunc(src, dst uint32) { c.BlendFuncSeparate(src, dst, src, dst) }

// BlendFuncSeparate sets the blend factors.
func (c *Context) BlendFuncSeparate(srcRGB, dstRGB, srcA, dstA uint32) {
	if c.lost {
		return
	}
	gl2 := c.version == WebGL2
	if !validBlendFactor(srcRGB, false, gl2) || !validBlendFactor(dstRGB, true, gl2) ||
		!validBlendFactor(srcA, false, gl2) || !validBlendFactor(dstA, true, gl2) {
		c.setError(INVALID_ENUM)
		return
	}
	// WebGL 6.13: constant color and constant alpha may not be combined.
	if (isConstColor(srcRGB) && isConstAlpha(dstRGB)) || (isConstAlpha(srcRGB) && isConstColor(dstRGB)) {
		c.setError(INVALID_OPERATION)
		return
	}
	s := &c.st
	s.blendSrcRGB, s.blendDstRGB, s.blendSrcA, s.blendDstA = srcRGB, dstRGB, srcA, dstA
}

// ---------------------------------------------------------------------------
// Masks, clear values, depth

// ColorMask sets the color write mask.
func (c *Context) ColorMask(r, g, b, a bool) {
	if !c.lost {
		c.st.colorMask = [4]bool{r, g, b, a}
	}
}

// DepthMask sets the depth write mask.
func (c *Context) DepthMask(flag bool) {
	if !c.lost {
		c.st.depthMask = flag
	}
}

func validFunc(f uint32) bool { return f >= NEVER && f <= ALWAYS }

// DepthFunc sets the depth comparison.
func (c *Context) DepthFunc(f uint32) {
	if c.lost {
		return
	}
	if !validFunc(f) {
		c.setError(INVALID_ENUM)
		return
	}
	c.st.depthFunc = f
}

// DepthRange sets the depth range (clamped to [0, 1]; WebGL requires
// zNear <= zFar).
func (c *Context) DepthRange(zNear, zFar float32) {
	if c.lost {
		return
	}
	if zNear > zFar {
		c.setError(INVALID_OPERATION)
		return
	}
	c.st.depthRange = [2]float32{clamp01(zNear), clamp01(zFar)}
}

// ClearColor sets the clear color.
func (c *Context) ClearColor(r, g, b, a float32) {
	if !c.lost {
		c.st.clearColor = c.clampColor([4]float32{r, g, b, a})
	}
}

// clampColor clamps a blend/clear color to [0, 1] in WebGL 1 unless a
// float color buffer extension is enabled (ES 2.0 clamps on entry).
func (c *Context) clampColor(v [4]float32) [4]float32 {
	if c.version == WebGL2 || c.ext["WEBGL_color_buffer_float"] || c.ext["EXT_color_buffer_half_float"] {
		return v
	}
	for i := range v {
		v[i] = clamp01f(v[i])
	}
	return v
}

// ClearDepth sets the depth clear value (clamped to [0, 1]).
func (c *Context) ClearDepth(d float32) {
	if !c.lost {
		c.st.clearDepth = clamp01(d)
	}
}

// ClearStencil sets the stencil clear value.
func (c *Context) ClearStencil(s int32) {
	if !c.lost {
		c.st.clearStencil = s
	}
}

// CullFace selects the culled faces.
func (c *Context) CullFace(mode uint32) {
	if c.lost {
		return
	}
	if mode != FRONT && mode != BACK && mode != FRONT_AND_BACK {
		c.setError(INVALID_ENUM)
		return
	}
	c.st.cullFaceMode = mode
}

// FrontFace sets the front face winding.
func (c *Context) FrontFace(mode uint32) {
	if c.lost {
		return
	}
	if mode != CW && mode != CCW {
		c.setError(INVALID_ENUM)
		return
	}
	c.st.frontFace = mode
}

// LineWidth sets the line width (only 1 is supported; other positive
// values are stored and reported but draw as 1).
func (c *Context) LineWidth(w float32) {
	if c.lost {
		return
	}
	if !(w > 0) {
		c.setError(INVALID_VALUE)
		return
	}
	c.st.lineWidth = w
}

// PolygonOffset sets the polygon offset factor and units.
func (c *Context) PolygonOffset(factor, units float32) {
	if !c.lost {
		c.st.polyFactor, c.st.polyUnits = factor, units
	}
}

// SampleCoverage sets the sample coverage value and inversion.
func (c *Context) SampleCoverage(value float32, invert bool) {
	if !c.lost {
		c.st.sampleCovValue, c.st.sampleCovInvert = clamp01(value), invert
	}
}

// Scissor sets the scissor box.
func (c *Context) Scissor(x, y, w, h int32) {
	if c.lost {
		return
	}
	if w < 0 || h < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	c.st.scissor = [4]int32{x, y, w, h}
}

// Viewport sets the viewport (width and height clamped to
// MAX_VIEWPORT_DIMS).
func (c *Context) Viewport(x, y, w, h int32) {
	if c.lost {
		return
	}
	if w < 0 || h < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	w, h = min(w, maxViewportDim), min(h, maxViewportDim)
	c.st.viewport = [4]int32{x, y, w, h}
}

// ---------------------------------------------------------------------------
// Stencil

func (c *Context) faces(face uint32) (front, back bool, ok bool) {
	switch face {
	case FRONT:
		return true, false, true
	case BACK:
		return false, true, true
	case FRONT_AND_BACK:
		return true, true, true
	}
	c.setError(INVALID_ENUM)
	return false, false, false
}

// StencilFunc sets the stencil function of both faces.
func (c *Context) StencilFunc(fn uint32, ref int32, mask uint32) {
	c.StencilFuncSeparate(FRONT_AND_BACK, fn, ref, mask)
}

// StencilFuncSeparate sets the stencil function.
func (c *Context) StencilFuncSeparate(face, fn uint32, ref int32, mask uint32) {
	if c.lost {
		return
	}
	f, b, ok := c.faces(face)
	if !ok {
		return
	}
	if !validFunc(fn) {
		c.setError(INVALID_ENUM)
		return
	}
	for i, on := range [2]bool{f, b} {
		if on {
			s := &c.st.stencil[i]
			s.fn, s.ref, s.valueMask = fn, ref, mask
		}
	}
}

// StencilMask sets the stencil write mask of both faces.
func (c *Context) StencilMask(mask uint32) { c.StencilMaskSeparate(FRONT_AND_BACK, mask) }

// StencilMaskSeparate sets the stencil write mask.
func (c *Context) StencilMaskSeparate(face uint32, mask uint32) {
	if c.lost {
		return
	}
	f, b, ok := c.faces(face)
	if !ok {
		return
	}
	if f {
		c.st.stencil[0].writeMask = mask
	}
	if b {
		c.st.stencil[1].writeMask = mask
	}
}

func validStencilOp(op uint32) bool {
	switch op {
	case ZERO, KEEP, REPLACE, INCR, DECR, INVERT, INCR_WRAP, DECR_WRAP:
		return true
	}
	return false
}

// StencilOp sets the stencil operations of both faces.
func (c *Context) StencilOp(fail, zfail, zpass uint32) {
	c.StencilOpSeparate(FRONT_AND_BACK, fail, zfail, zpass)
}

// StencilOpSeparate sets the stencil operations.
func (c *Context) StencilOpSeparate(face, fail, zfail, zpass uint32) {
	if c.lost {
		return
	}
	f, b, ok := c.faces(face)
	if !ok {
		return
	}
	if !validStencilOp(fail) || !validStencilOp(zfail) || !validStencilOp(zpass) {
		c.setError(INVALID_ENUM)
		return
	}
	for i, on := range [2]bool{f, b} {
		if on {
			s := &c.st.stencil[i]
			s.fail, s.zfail, s.zpass = fail, zfail, zpass
		}
	}
}

// ---------------------------------------------------------------------------
// Hints and pixel store

// Hint sets an implementation hint.
func (c *Context) Hint(target, mode uint32) {
	if c.lost {
		return
	}
	if mode != DONT_CARE && mode != FASTEST && mode != NICEST {
		c.setError(INVALID_ENUM)
		return
	}
	switch {
	case target == GENERATE_MIPMAP_HINT:
		c.st.hintMipmap = mode
	case target == FRAGMENT_SHADER_DERIVATIVE_HINT && (c.version == WebGL2 || c.ext["OES_standard_derivatives"]):
		c.st.hintDeriv = mode
	default:
		c.setError(INVALID_ENUM)
	}
}

// PixelStorei sets a pixel storage parameter.
func (c *Context) PixelStorei(pname uint32, param int32) {
	if c.lost {
		return
	}
	s := &c.st
	switch pname {
	case PACK_ALIGNMENT, UNPACK_ALIGNMENT:
		if param != 1 && param != 2 && param != 4 && param != 8 {
			c.setError(INVALID_VALUE)
			return
		}
		if pname == PACK_ALIGNMENT {
			s.pack.alignment = param
		} else {
			s.unpack.alignment = param
		}
		return
	case UNPACK_FLIP_Y_WEBGL:
		s.flipY = param != 0
		return
	case UNPACK_PREMULTIPLY_ALPHA_WEBGL:
		s.premul = param != 0
		return
	case UNPACK_COLORSPACE_CONVERSION_WEBGL:
		if uint32(param) != NONE && uint32(param) != BROWSER_DEFAULT_WEBGL {
			c.setError(INVALID_VALUE)
			return
		}
		s.colorspace = uint32(param)
		return
	}
	if c.version != WebGL2 {
		c.setError(INVALID_ENUM)
		return
	}
	var p *int32
	switch pname {
	case PACK_ROW_LENGTH:
		p = &s.pack.rowLength
	case PACK_SKIP_PIXELS:
		p = &s.pack.skipPixels
	case PACK_SKIP_ROWS:
		p = &s.pack.skipRows
	case UNPACK_ROW_LENGTH:
		p = &s.unpack.rowLength
	case UNPACK_IMAGE_HEIGHT:
		p = &s.unpack.imageHeight
	case UNPACK_SKIP_PIXELS:
		p = &s.unpack.skipPixels
	case UNPACK_SKIP_ROWS:
		p = &s.unpack.skipRows
	case UNPACK_SKIP_IMAGES:
		p = &s.unpack.skipImages
	default:
		c.setError(INVALID_ENUM)
		return
	}
	if param < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	*p = param
}
