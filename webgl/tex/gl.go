package tex

// GL enum values used by this package (the numbers of the GL headers, so
// the webgl package can pass script arguments through unchanged).
const (
	// Pixel formats (client data "format" and base internal formats).
	DEPTH_COMPONENT = 0x1902
	RED             = 0x1903
	ALPHA           = 0x1906
	RGB             = 0x1907
	RGBA            = 0x1908
	LUMINANCE       = 0x1909
	LUMINANCE_ALPHA = 0x190A
	RG              = 0x8227
	RG_INTEGER      = 0x8228
	RED_INTEGER     = 0x8D94
	RGB_INTEGER     = 0x8D98
	RGBA_INTEGER    = 0x8D99
	DEPTH_STENCIL   = 0x84F9
	STENCIL_INDEX   = 0x1901
	SRGB_EXT        = 0x8C40
	SRGB_ALPHA_EXT  = 0x8C42

	// Pixel types.
	BYTE                           = 0x1400
	UNSIGNED_BYTE                  = 0x1401
	SHORT                          = 0x1402
	UNSIGNED_SHORT                 = 0x1403
	INT                            = 0x1404
	UNSIGNED_INT                   = 0x1405
	FLOAT                          = 0x1406
	HALF_FLOAT                     = 0x140B
	HALF_FLOAT_OES                 = 0x8D61
	UNSIGNED_SHORT_4_4_4_4         = 0x8033
	UNSIGNED_SHORT_5_5_5_1         = 0x8034
	UNSIGNED_SHORT_5_6_5           = 0x8363
	UNSIGNED_INT_2_10_10_10_REV    = 0x8368
	UNSIGNED_INT_24_8              = 0x84FA
	UNSIGNED_INT_10F_11F_11F_REV   = 0x8C3B
	UNSIGNED_INT_5_9_9_9_REV       = 0x8C3E
	FLOAT_32_UNSIGNED_INT_24_8_REV = 0x8DAD

	// Sized internal formats.
	R8                 = 0x8229
	R8_SNORM           = 0x8F94
	R16F               = 0x822D
	R32F               = 0x822E
	R8I                = 0x8231
	R8UI               = 0x8232
	R16I               = 0x8233
	R16UI              = 0x8234
	R32I               = 0x8235
	R32UI              = 0x8236
	RG8                = 0x822B
	RG8_SNORM          = 0x8F95
	RG16F              = 0x822F
	RG32F              = 0x8230
	RG8I               = 0x8237
	RG8UI              = 0x8238
	RG16I              = 0x8239
	RG16UI             = 0x823A
	RG32I              = 0x823B
	RG32UI             = 0x823C
	RGB8               = 0x8051
	SRGB8              = 0x8C41
	RGB565             = 0x8D62
	RGB8_SNORM         = 0x8F96
	R11F_G11F_B10F     = 0x8C3A
	RGB9_E5            = 0x8C3D
	RGB16F             = 0x881B
	RGB32F             = 0x8815
	RGB8UI             = 0x8D7D
	RGB8I              = 0x8D8F
	RGB16UI            = 0x8D77
	RGB16I             = 0x8D89
	RGB32UI            = 0x8D71
	RGB32I             = 0x8D83
	RGBA8              = 0x8058
	SRGB8_ALPHA8       = 0x8C43
	RGBA8_SNORM        = 0x8F97
	RGB5_A1            = 0x8057
	RGBA4              = 0x8056
	RGB10_A2           = 0x8059
	RGBA16F            = 0x881A
	RGBA32F            = 0x8814
	RGBA8UI            = 0x8D7C
	RGBA8I             = 0x8D8E
	RGB10_A2UI         = 0x906F
	RGBA16UI           = 0x8D76
	RGBA16I            = 0x8D88
	RGBA32I            = 0x8D82
	RGBA32UI           = 0x8D70
	DEPTH_COMPONENT16  = 0x81A5
	DEPTH_COMPONENT24  = 0x81A6
	DEPTH_COMPONENT32F = 0x8CAC
	DEPTH24_STENCIL8   = 0x88F0
	DEPTH32F_STENCIL8  = 0x8CAD
	STENCIL_INDEX8     = 0x8D48

	// Pseudo sized formats for the WebGL 1 unsized luminance/alpha formats
	// (no GL enum exists; the same numbers as the webgl package uses).
	L8    = 0x10001
	A8    = 0x10002
	LA8   = 0x10003
	L16F  = 0x10004
	A16F  = 0x10005
	LA16F = 0x10006
	L32F  = 0x10007
	A32F  = 0x10008
	LA32F = 0x10009

	// Texture parameters.
	NEAREST                = 0x2600
	LINEAR                 = 0x2601
	NEAREST_MIPMAP_NEAREST = 0x2700
	LINEAR_MIPMAP_NEAREST  = 0x2701
	NEAREST_MIPMAP_LINEAR  = 0x2702
	LINEAR_MIPMAP_LINEAR   = 0x2703
	REPEAT                 = 0x2901
	CLAMP_TO_EDGE          = 0x812F
	MIRRORED_REPEAT        = 0x8370
	NONE                   = 0
	COMPARE_REF_TO_TEXTURE = 0x884E

	// Comparison functions.
	NEVER    = 0x0200
	LESS     = 0x0201
	EQUAL    = 0x0202
	LEQUAL   = 0x0203
	GREATER  = 0x0204
	NOTEQUAL = 0x0205
	GEQUAL   = 0x0206
	ALWAYS   = 0x0207
)

// Error is a GL error code returned by functions of this package; the
// webgl package reports it through getError.
type Error uint32

const (
	InvalidEnum      Error = 0x0500
	InvalidValue     Error = 0x0501
	InvalidOperation Error = 0x0502
	OutOfMemory      Error = 0x0505
)

func (e Error) Error() string {
	switch e {
	case InvalidEnum:
		return "INVALID_ENUM"
	case InvalidValue:
		return "INVALID_VALUE"
	case InvalidOperation:
		return "INVALID_OPERATION"
	case OutOfMemory:
		return "OUT_OF_MEMORY"
	}
	return "GL error"
}
