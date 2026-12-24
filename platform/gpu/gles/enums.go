package gles

// GL ES 3.0 and EGL enumerants used by the executor and the bindings.
const (
	glNoError         = 0
	glInvalidEnum     = 0x0500
	glInvalidValue    = 0x0501
	glInvalidOp       = 0x0502
	glOutOfMemory     = 0x0505
	glInvalidFBOp     = 0x0506
	glContextLost     = 0x0507
	glNone            = 0
	glFalse           = 0
	glTrue            = 1
	glInvalidIndex    = 0xFFFFFFFF
	glVendor          = 0x1F00
	glRenderer        = 0x1F01
	glVersion         = 0x1F02
	glExtensions      = 0x1F03
	glShadingLangVer  = 0x8B8C
	glNumExtensions   = 0x821D
	glUnpackAlignment = 0x0CF5
	glPackAlignment   = 0x0D05

	// Buffer targets.
	glArrayBuffer         = 0x8892
	glElementArrayBuffer  = 0x8893
	glPixelPackBuffer     = 0x88EB
	glPixelUnpackBuffer   = 0x88EC
	glUniformBuffer       = 0x8A11
	glTransformFeedbackBf = 0x8C8E
	glCopyReadBuffer      = 0x8F36
	glCopyWriteBuffer     = 0x8F37
	glMapReadBit          = 0x0001
	glStaticDraw          = 0x88E4

	// Textures.
	glTexture2D         = 0x0DE1
	glTexture3D         = 0x806F
	glTexture2DArray    = 0x8C1A
	glTextureCubeMap    = 0x8513
	glCubePosX          = 0x8515
	glCubeNegZ          = 0x851A
	glTexture0          = 0x84C0
	glTextureMinFilter  = 0x2801
	glTextureMagFilter  = 0x2800
	glNearest           = 0x2600
	glLinear            = 0x2601
	glTextureWrapS      = 0x2802
	glTextureWrapT      = 0x2803
	glClampToEdge       = 0x812F
	glUnpackRowLength   = 0x0CF2
	glUnpackImageHeight = 0x806E

	// Framebuffers.
	glFramebuffer          = 0x8D40
	glReadFramebuffer      = 0x8CA8
	glDrawFramebuffer      = 0x8CA9
	glRenderbuffer         = 0x8D41
	glColorAttachment0     = 0x8CE0
	glDepthAttachment      = 0x8D00
	glStencilAttachment    = 0x8D20
	glDepthStencilAttach   = 0x821A
	glFramebufferComplete  = 0x8CD5
	glBack                 = 0x0405
	glColor                = 0x1800
	glDepth                = 0x1801
	glStencil              = 0x1802
	glColorBufferBit       = 0x4000
	glDepthBufferBit       = 0x0100
	glStencilBufferBit     = 0x0400
	glDepthStencilFmt      = 0x84F9 // also the DEPTH_STENCIL clear buffer
	glDepthComponentFmt    = 0x1902
	glMaxColorAttachments  = 0x8CDF
	glMaxDrawBuffers       = 0x8824
	glFramebufferUndefined = 0x8219

	// Capabilities.
	glBlend                 = 0x0BE2
	glCullFace              = 0x0B44
	glDepthTest             = 0x0B71
	glDither                = 0x0BD0
	glPolygonOffsetFill     = 0x8037
	glSampleAlphaToCoverage = 0x809E
	glSampleCoverage        = 0x80A0
	glScissorTest           = 0x0C11
	glStencilTest           = 0x0B90
	glRasterizerDiscard     = 0x8C89
	glPrimitiveRestartFixed = 0x8D69

	glFront        = 0x0404
	glFrontAndBack = 0x0408
	glAlways       = 0x0207
	glLess         = 0x0201
	glKeep         = 0x1E00
	glCCW          = 0x0901
	glFuncAdd      = 0x8006
	glOne          = 1
	glZero         = 0

	// Shaders and programs.
	glVertexShader        = 0x8B31
	glFragmentShader      = 0x8B30
	glCompileStatus       = 0x8B81
	glLinkStatus          = 0x8B82
	glInfoLogLength       = 0x8B84
	glActiveUniforms      = 0x8B86
	glInterleavedAttribs  = 0x8C8C
	glSeparateAttribs     = 0x8C8D
	glTransformFeedback   = 0x8E22
	glPoints              = 0x0000
	glTriangles           = 0x0004
	glTriangleFan         = 0x0006
	glUnsignedByte        = 0x1401
	glUnsignedShort       = 0x1403
	glUnsignedInt         = 0x1405
	glFloat               = 0x1406
	glMaxTFSeparateAttrib = 0x8C8B

	// Queries and syncs.
	glAnySamplesPassed      = 0x8C2F
	glAnySamplesPassedCons  = 0x8D6A
	glTFPrimitivesWritten   = 0x8C88
	glQueryResult           = 0x8866
	glQueryResultAvailable  = 0x8867
	glSyncGPUCommands       = 0x9117
	glSyncFlushCommandsBit  = 0x0001
	glAlreadySignaled       = 0x911A
	glTimeoutExpired        = 0x911B
	glConditionSatisfied    = 0x911C
	glWaitFailed            = 0x911D
	glGuiltyContextReset    = 0x8253
	glInnocentContextReset  = 0x8254
	glUnknownContextReset   = 0x8255
	glResetNotificationStra = 0x8256
	glLoseContextOnReset    = 0x8252
	glContextFlags          = 0x821E
	glContextFlagRobust     = 0x00000004

	// Limits (glGet).
	glMaxTextureSize          = 0x0D33
	glMax3DTextureSize        = 0x8073
	glMaxArrayTextureLayers   = 0x88FF
	glMaxCubeMapTextureSize   = 0x851C
	glMaxRenderbufferSize     = 0x84E8
	glMaxViewportDims         = 0x0D3A
	glMaxSamples              = 0x8D57
	glMaxVertexAttribs        = 0x8869
	glMaxVertexUniformVectors = 0x8DFB
	glMaxFragUniformVectors   = 0x8DFD
	glMaxVaryingVectors       = 0x8DFC
	glMaxCombinedTexUnits     = 0x8B4D
	glMaxUniformBufferBinds   = 0x8A2F
)

// EGL.
const (
	eglSuccess             = 0x3000
	eglBadAccess           = 0x3002
	eglContextLost         = 0x300E
	eglNone                = 0x3038
	eglTrue                = 1
	eglVendor              = 0x3053
	eglVersion             = 0x3054
	eglExtensions          = 0x3055
	eglClientAPIs          = 0x308D
	eglHeight              = 0x3056
	eglWidth               = 0x3057
	eglSurfaceType         = 0x3033
	eglPbufferBit          = 0x0001
	eglRenderableType      = 0x3040
	eglOpenGLES3Bit        = 0x0040
	eglRedSize             = 0x3024
	eglGreenSize           = 0x3023
	eglBlueSize            = 0x3022
	eglAlphaSize           = 0x3021
	eglOpenGLESAPI         = 0x30A0
	eglContextMajorVersion = 0x3098
	eglContextMinorVersion = 0x30FB
	eglRobustAccessEXT     = 0x30BF
	eglResetStrategyEXT    = 0x3138
	eglLoseOnResetEXT      = 0x31BF
	eglPlatformDeviceEXT   = 0x313F
	eglDRMDeviceFileEXT    = 0x3233
	eglDRMRenderNodeEXT    = 0x3377
)
