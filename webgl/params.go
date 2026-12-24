package webgl

import (
	"browser/webgl/tex"
)

// Constant strings (privacy: identical for every user of a build). They
// are what Chromium reports with its software renderer (SwiftShader) and
// never name the product (internal/brand), so pages cannot single it out.
const (
	Vendor           = "WebKit"
	Renderer         = "WebKit WebGL"
	UnmaskedVendor   = "Google Inc. (Google)"
	UnmaskedRenderer = "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
	version1         = "WebGL 1.0 (OpenGL ES 2.0 Chromium)"
	version2         = "WebGL 2.0 (OpenGL ES 3.0 Chromium)"
	glsl1            = "WebGL GLSL ES 1.0 (OpenGL ES GLSL ES 1.0 Chromium)"
	glsl3            = "WebGL GLSL ES 3.00 (OpenGL ES GLSL ES 3.0 Chromium)"
	maxElementsVerts = 1 << 20
)

func objOrNil[T any](p *T) any {
	if p == nil {
		return nil
	}
	return p
}

// GetParameter returns the value of a state variable or limit. Result
// types: bool, int32 (GLint), uint32 (GLenum/GLuint), int64 (GLint64),
// float32, string, []int32 (Int32Array), []uint32 (Uint32Array),
// []float32 (Float32Array), []bool (sequence<boolean>), a GL object
// pointer, or nil (null; also after an error).
func (c *Context) GetParameter(pname uint32) any {
	if c.lost {
		return nil
	}
	s := &c.st
	gl2 := c.version == WebGL2
	switch pname {
	case ACTIVE_TEXTURE:
		return uint32(TEXTURE0 + s.activeTex)
	case ALIASED_LINE_WIDTH_RANGE:
		return []float32{1, 1}
	case ALIASED_POINT_SIZE_RANGE:
		return []float32{1, 1024}
	case RED_BITS, GREEN_BITS, BLUE_BITS, ALPHA_BITS, DEPTH_BITS, STENCIL_BITS:
		return c.fbBits(pname)
	case ARRAY_BUFFER_BINDING:
		return objOrNil(s.arrayBuf)
	case ELEMENT_ARRAY_BUFFER_BINDING:
		return objOrNil(s.vao.elem)
	case BLEND:
		return s.blend
	case BLEND_COLOR:
		return []float32{s.blendColor[0], s.blendColor[1], s.blendColor[2], s.blendColor[3]}
	case BLEND_DST_ALPHA:
		return s.blendDstA
	case BLEND_DST_RGB:
		return s.blendDstRGB
	case BLEND_SRC_ALPHA:
		return s.blendSrcA
	case BLEND_SRC_RGB:
		return s.blendSrcRGB
	case BLEND_EQUATION_RGB:
		return s.blendEqRGB
	case BLEND_EQUATION_ALPHA:
		return s.blendEqA
	case COLOR_CLEAR_VALUE:
		return []float32{s.clearColor[0], s.clearColor[1], s.clearColor[2], s.clearColor[3]}
	case COLOR_WRITEMASK:
		return []bool{s.colorMask[0], s.colorMask[1], s.colorMask[2], s.colorMask[3]}
	case COMPRESSED_TEXTURE_FORMATS:
		return []uint32{}
	case CULL_FACE:
		return s.cullFace
	case CULL_FACE_MODE:
		return s.cullFaceMode
	case CURRENT_PROGRAM:
		return objOrNil(s.program)
	case DEPTH_CLEAR_VALUE:
		return s.clearDepth
	case DEPTH_FUNC:
		return s.depthFunc
	case DEPTH_RANGE:
		return []float32{s.depthRange[0], s.depthRange[1]}
	case DEPTH_TEST:
		return s.depthTest
	case DEPTH_WRITEMASK:
		return s.depthMask
	case DITHER:
		return s.dither
	case FRAMEBUFFER_BINDING: // == DRAW_FRAMEBUFFER_BINDING
		return objOrNil(s.drawFB)
	case FRONT_FACE:
		return s.frontFace
	case GENERATE_MIPMAP_HINT:
		return s.hintMipmap
	case IMPLEMENTATION_COLOR_READ_FORMAT, IMPLEMENTATION_COLOR_READ_TYPE:
		img := c.readImage()
		if img == nil {
			c.setError(INVALID_OPERATION)
			return nil
		}
		f, t := tex.ReadFormat(img.Fmt)
		if pname == IMPLEMENTATION_COLOR_READ_FORMAT {
			return f
		}
		return t
	case LINE_WIDTH:
		return s.lineWidth
	case MAX_COMBINED_TEXTURE_IMAGE_UNITS:
		return int32(maxTextureUnits)
	case MAX_CUBE_MAP_TEXTURE_SIZE:
		return int32(maxCubeSize)
	case MAX_FRAGMENT_UNIFORM_VECTORS:
		return int32(maxFragUniformVecs)
	case MAX_RENDERBUFFER_SIZE:
		return int32(maxRenderbufferSize)
	case MAX_TEXTURE_IMAGE_UNITS:
		return int32(maxFragTextureUnits)
	case MAX_TEXTURE_SIZE:
		return int32(maxTextureSize)
	case MAX_VARYING_VECTORS:
		return int32(maxVaryingVecs)
	case MAX_VERTEX_ATTRIBS:
		return int32(maxVertexAttribs)
	case MAX_VERTEX_TEXTURE_IMAGE_UNITS:
		return int32(maxVertTextureUnits)
	case MAX_VERTEX_UNIFORM_VECTORS:
		return int32(maxVertexUniformVecs)
	case MAX_VIEWPORT_DIMS:
		return []int32{maxViewportDim, maxViewportDim}
	case PACK_ALIGNMENT:
		return s.pack.alignment
	case POLYGON_OFFSET_FACTOR:
		return s.polyFactor
	case POLYGON_OFFSET_FILL:
		return s.polyOffsetFill
	case POLYGON_OFFSET_UNITS:
		return s.polyUnits
	case RENDERBUFFER_BINDING:
		return objOrNil(s.rb)
	case RENDERER:
		return Renderer
	case VENDOR:
		return Vendor
	case VERSION:
		if gl2 {
			return version2
		}
		return version1
	case SHADING_LANGUAGE_VERSION:
		if gl2 {
			return glsl3
		}
		return glsl1
	case SAMPLE_ALPHA_TO_COVERAGE:
		return s.sampleA2C
	case SAMPLE_BUFFERS:
		return int32(0)
	case SAMPLES:
		return int32(0)
	case SAMPLE_COVERAGE:
		return s.sampleCoverage
	case SAMPLE_COVERAGE_INVERT:
		return s.sampleCovInvert
	case SAMPLE_COVERAGE_VALUE:
		return s.sampleCovValue
	case SCISSOR_BOX:
		return []int32{s.scissor[0], s.scissor[1], s.scissor[2], s.scissor[3]}
	case SCISSOR_TEST:
		return s.scissorTest
	case STENCIL_BACK_FAIL:
		return s.stencil[1].fail
	case STENCIL_BACK_FUNC:
		return s.stencil[1].fn
	case STENCIL_BACK_PASS_DEPTH_FAIL:
		return s.stencil[1].zfail
	case STENCIL_BACK_PASS_DEPTH_PASS:
		return s.stencil[1].zpass
	case STENCIL_BACK_REF:
		return s.stencil[1].ref
	case STENCIL_BACK_VALUE_MASK:
		return s.stencil[1].valueMask
	case STENCIL_BACK_WRITEMASK:
		return s.stencil[1].writeMask
	case STENCIL_FAIL:
		return s.stencil[0].fail
	case STENCIL_FUNC:
		return s.stencil[0].fn
	case STENCIL_PASS_DEPTH_FAIL:
		return s.stencil[0].zfail
	case STENCIL_PASS_DEPTH_PASS:
		return s.stencil[0].zpass
	case STENCIL_REF:
		return s.stencil[0].ref
	case STENCIL_VALUE_MASK:
		return s.stencil[0].valueMask
	case STENCIL_WRITEMASK:
		return s.stencil[0].writeMask
	case STENCIL_CLEAR_VALUE:
		return s.clearStencil
	case STENCIL_TEST:
		return s.stencilTest
	case SUBPIXEL_BITS:
		return int32(4)
	case TEXTURE_BINDING_2D:
		return objOrNil(s.units[s.activeTex].tex2D)
	case TEXTURE_BINDING_CUBE_MAP:
		return objOrNil(s.units[s.activeTex].cube)
	case UNPACK_ALIGNMENT:
		return s.unpack.alignment
	case UNPACK_COLORSPACE_CONVERSION_WEBGL:
		return s.colorspace
	case UNPACK_FLIP_Y_WEBGL:
		return s.flipY
	case UNPACK_PREMULTIPLY_ALPHA_WEBGL:
		return s.premul
	case VIEWPORT:
		return []int32{s.viewport[0], s.viewport[1], s.viewport[2], s.viewport[3]}
	}
	// Extension parameters (WebGL 1).
	switch pname {
	case VERTEX_ARRAY_BINDING: // == VERTEX_ARRAY_BINDING_OES
		if gl2 || c.ext["OES_vertex_array_object"] {
			if s.vao == s.defaultVAO {
				return nil
			}
			return s.vao
		}
	case FRAGMENT_SHADER_DERIVATIVE_HINT:
		if gl2 || c.ext["OES_standard_derivatives"] {
			return s.hintDeriv
		}
	case MAX_COLOR_ATTACHMENTS, MAX_DRAW_BUFFERS:
		if gl2 || c.ext["WEBGL_draw_buffers"] {
			return int32(maxDrawBuffers)
		}
	case MAX_TEXTURE_MAX_ANISOTROPY_EXT:
		if c.ext["EXT_texture_filter_anisotropic"] {
			return float32(16)
		}
	case UNMASKED_VENDOR_WEBGL:
		if c.ext["WEBGL_debug_renderer_info"] {
			return UnmaskedVendor
		}
	case UNMASKED_RENDERER_WEBGL:
		if c.ext["WEBGL_debug_renderer_info"] {
			return UnmaskedRenderer
		}
	}
	if pname >= DRAW_BUFFER0 && pname < DRAW_BUFFER0+16 && (gl2 || c.ext["WEBGL_draw_buffers"]) {
		i := int(pname - DRAW_BUFFER0)
		if i >= maxDrawBuffers {
			c.setError(INVALID_ENUM)
			return nil
		}
		if s.drawFB == nil {
			if i == 0 {
				return s.defDrawBuf
			}
			return uint32(NONE)
		}
		return s.drawFB.drawBuffers[i]
	}
	if !gl2 {
		c.setError(INVALID_ENUM)
		return nil
	}
	switch pname {
	case COPY_READ_BUFFER_BINDING:
		return objOrNil(s.copyRead)
	case COPY_WRITE_BUFFER_BINDING:
		return objOrNil(s.copyWrite)
	case MAX_3D_TEXTURE_SIZE:
		return int32(max3DSize)
	case MAX_ARRAY_TEXTURE_LAYERS:
		return int32(maxArrayLayers)
	case MAX_CLIENT_WAIT_TIMEOUT_WEBGL:
		return int64(maxClientWaitTimeout)
	case MAX_COMBINED_FRAGMENT_UNIFORM_COMPONENTS:
		return int64(12*maxUniformBlockSize/4 + maxFragUniformVecs*4)
	case MAX_COMBINED_UNIFORM_BLOCKS:
		return int32(24)
	case MAX_COMBINED_VERTEX_UNIFORM_COMPONENTS:
		return int64(12*maxUniformBlockSize/4 + maxVertexUniformVecs*4)
	case MAX_ELEMENT_INDEX:
		return int64(0xFFFFFFFF)
	case MAX_ELEMENTS_INDICES, MAX_ELEMENTS_VERTICES:
		return int32(maxElementsVerts)
	case MAX_FRAGMENT_INPUT_COMPONENTS:
		return int32(60)
	case MAX_FRAGMENT_UNIFORM_BLOCKS, MAX_VERTEX_UNIFORM_BLOCKS:
		return int32(12)
	case MAX_FRAGMENT_UNIFORM_COMPONENTS:
		return int32(maxFragUniformVecs * 4)
	case MAX_VERTEX_UNIFORM_COMPONENTS:
		return int32(maxVertexUniformVecs * 4)
	case MAX_PROGRAM_TEXEL_OFFSET:
		return int32(7)
	case MIN_PROGRAM_TEXEL_OFFSET:
		return int32(-8)
	case MAX_SAMPLES:
		return int32(maxSamples)
	case MAX_SERVER_WAIT_TIMEOUT:
		return int64(0)
	case MAX_TEXTURE_LOD_BIAS:
		return float32(tex.MaxLodBias)
	case MAX_TRANSFORM_FEEDBACK_INTERLEAVED_COMPONENTS:
		return int32(64)
	case MAX_TRANSFORM_FEEDBACK_SEPARATE_ATTRIBS:
		return int32(maxTFBuffers)
	case MAX_TRANSFORM_FEEDBACK_SEPARATE_COMPONENTS:
		return int32(4)
	case MAX_UNIFORM_BLOCK_SIZE:
		return int64(maxUniformBlockSize)
	case MAX_UNIFORM_BUFFER_BINDINGS:
		return int32(maxUBOBindings)
	case MAX_VARYING_COMPONENTS:
		return int32(maxVaryingVecs * 4)
	case MAX_VERTEX_OUTPUT_COMPONENTS:
		return int32(64)
	case PACK_ROW_LENGTH:
		return s.pack.rowLength
	case PACK_SKIP_PIXELS:
		return s.pack.skipPixels
	case PACK_SKIP_ROWS:
		return s.pack.skipRows
	case PIXEL_PACK_BUFFER_BINDING:
		return objOrNil(s.pixelPack)
	case PIXEL_UNPACK_BUFFER_BINDING:
		return objOrNil(s.pixelUnpack)
	case RASTERIZER_DISCARD:
		return s.rasterDiscard
	case READ_BUFFER:
		if s.readFB == nil {
			return s.defReadBuf
		}
		return s.readFB.readBuffer
	case READ_FRAMEBUFFER_BINDING:
		return objOrNil(s.readFB)
	case SAMPLER_BINDING:
		return objOrNil(s.samplers[s.activeTex])
	case TEXTURE_BINDING_2D_ARRAY:
		return objOrNil(s.units[s.activeTex].tex2DArray)
	case TEXTURE_BINDING_3D:
		return objOrNil(s.units[s.activeTex].tex3D)
	case TRANSFORM_FEEDBACK_ACTIVE:
		return s.tf.active
	case TRANSFORM_FEEDBACK_PAUSED:
		return s.tf.paused
	case TRANSFORM_FEEDBACK_BINDING:
		if s.tf == s.defaultTF {
			return nil
		}
		return s.tf
	case TRANSFORM_FEEDBACK_BUFFER_BINDING:
		return objOrNil(s.tfGeneric)
	case UNIFORM_BUFFER_BINDING:
		return objOrNil(s.uboGeneric)
	case UNIFORM_BUFFER_OFFSET_ALIGNMENT:
		return int32(uboOffsetAlign)
	case UNPACK_IMAGE_HEIGHT:
		return s.unpack.imageHeight
	case UNPACK_ROW_LENGTH:
		return s.unpack.rowLength
	case UNPACK_SKIP_IMAGES:
		return s.unpack.skipImages
	case UNPACK_SKIP_PIXELS:
		return s.unpack.skipPixels
	case UNPACK_SKIP_ROWS:
		return s.unpack.skipRows
	}
	c.setError(INVALID_ENUM)
	return nil
}

// fbBits answers RED_BITS ... STENCIL_BITS for the draw framebuffer.
func (c *Context) fbBits(pname uint32) int32 {
	fb := c.st.drawFB
	if fb == nil {
		a := c.attrs
		switch pname {
		case RED_BITS, GREEN_BITS, BLUE_BITS:
			return 8
		case ALPHA_BITS:
			if a.Alpha {
				return 8
			}
		case DEPTH_BITS:
			if a.Depth {
				return 24
			}
		case STENCIL_BITS:
			if a.Stencil {
				return 8
			}
		}
		return 0
	}
	if c.fbStatus(fb) != FRAMEBUFFER_COMPLETE {
		return 0
	}
	switch pname {
	case DEPTH_BITS:
		for _, i := range []int{attDepth, attDS} {
			if img := fb.att[i].image(); img != nil {
				return int32(img.Fmt.DepthBits)
			}
		}
		return 0
	case STENCIL_BITS:
		for _, i := range []int{attStencil, attDS} {
			if img := fb.att[i].image(); img != nil {
				return int32(img.Fmt.StencilBits)
			}
		}
		return 0
	}
	img := fb.att[0].image()
	if img == nil {
		return 0
	}
	return int32(img.Fmt.Bits[pname-RED_BITS])
}

// GetIndexedParameter answers getIndexedParameter (WebGL 2):
// *Buffer for *_BINDING, int64 for *_START / *_SIZE.
func (c *Context) GetIndexedParameter(target, index uint32) any {
	if c.lost || !c.need2() {
		return nil
	}
	var b *indexedBinding
	switch target {
	case TRANSFORM_FEEDBACK_BUFFER_BINDING, TRANSFORM_FEEDBACK_BUFFER_START, TRANSFORM_FEEDBACK_BUFFER_SIZE:
		if index >= maxTFBuffers {
			c.setError(INVALID_VALUE)
			return nil
		}
		b = &c.st.tf.buffers[index]
	case UNIFORM_BUFFER_BINDING, UNIFORM_BUFFER_START, UNIFORM_BUFFER_SIZE:
		if index >= maxUBOBindings {
			c.setError(INVALID_VALUE)
			return nil
		}
		b = &c.st.ubo[index]
	default:
		c.setError(INVALID_ENUM)
		return nil
	}
	switch target {
	case TRANSFORM_FEEDBACK_BUFFER_BINDING, UNIFORM_BUFFER_BINDING:
		return objOrNil(b.buf)
	case TRANSFORM_FEEDBACK_BUFFER_START, UNIFORM_BUFFER_START:
		return b.offset
	}
	return b.size
}

// readImage returns the color image read by readPixels/copyTex* (nil
// when the read framebuffer is incomplete or has no read buffer).
func (c *Context) readImage() *tex.Image {
	fb := c.st.readFB
	if fb == nil {
		if c.st.defReadBuf == NONE {
			return nil
		}
		return c.db.color
	}
	if c.fbStatus(fb) != FRAMEBUFFER_COMPLETE || fb.readBuffer == NONE {
		return nil
	}
	i := int(fb.readBuffer - COLOR_ATTACHMENT0)
	if i < 0 || i >= maxColorAttachments {
		return nil
	}
	return fb.att[i].image()
}

// ReportError lets the bindings record GL errors they detect while
// converting arguments (e.g. a WebGL 2 srcOffset beyond the view).
func (c *Context) ReportError(code uint32) { c.setError(code) }

// ReportLostError records an error that getError reports even while the
// context is lost (WEBGL_lose_context misuse).
func (c *Context) ReportLostError(code uint32) {
	if c.lost {
		c.lostErrPending = code
		return
	}
	c.setError(code)
}
