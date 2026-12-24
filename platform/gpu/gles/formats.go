package gles

// Pixel transfer sizes (GL ES 3.0 tables 3.2-3.5) and the client
// format/type used to zero-fill each sized internal format.

const (
	fmtRed          = 0x1903
	fmtRG           = 0x8227
	fmtRGB          = 0x1907
	fmtRGBA         = 0x1908
	fmtRedInt       = 0x8D94
	fmtRGInt        = 0x8228
	fmtRGBInt       = 0x8D98
	fmtRGBAInt      = 0x8D99
	fmtDepth        = 0x1902
	fmtDepthStenc   = 0x84F9
	fmtAlpha        = 0x1906
	fmtLuminance    = 0x1909
	fmtLumAlpha     = 0x190A
	fmtStencilIdx   = 0x1901 // STENCIL_INDEX (readPixels only via extensions)
	tByte           = 0x1400
	tUByte          = 0x1401
	tShort          = 0x1402
	tUShort         = 0x1403
	tInt            = 0x1404
	tUInt           = 0x1405
	tFloat          = 0x1406
	tHalf           = 0x140B
	tHalfOES        = 0x8D61
	tUShort4444     = 0x8033
	tUShort5551     = 0x8034
	tUShort565      = 0x8363
	tUInt2101010    = 0x8368
	tUInt10F11F11F  = 0x8C3B
	tUInt5999       = 0x8C3E
	tUInt248        = 0x84FA
	tFloat32UInt248 = 0x8DAD
)

// bytesPerPixel returns the size in bytes of one pixel of client data in
// format/type, or 0 for a combination the helper does not know (the
// command is then refused before GL sees it).
func bytesPerPixel(format, typ uint32) uint64 {
	switch typ {
	case tUShort4444, tUShort5551, tUShort565:
		return 2
	case tUInt2101010, tUInt10F11F11F, tUInt5999, tUInt248:
		return 4
	case tFloat32UInt248:
		return 8
	}
	var comp uint64
	switch format {
	case fmtRGBA, fmtRGBAInt:
		comp = 4
	case fmtRGB, fmtRGBInt:
		comp = 3
	case fmtRG, fmtRGInt, fmtLumAlpha:
		comp = 2
	case fmtRed, fmtRedInt, fmtAlpha, fmtLuminance, fmtDepth, fmtStencilIdx:
		comp = 1
	default:
		return 0
	}
	switch typ {
	case tByte, tUByte:
		return comp
	case tShort, tUShort, tHalf, tHalfOES:
		return 2 * comp
	case tInt, tUInt, tFloat:
		return 4 * comp
	}
	return 0
}

// storageFormat is the client format/type used to fill a sized internal
// format with zeros (TexStorage contents must read as zero in WebGL).
type storageFormat struct {
	format, typ uint32
	bpp         uint64
}

// sizedFormat returns the zero-fill transfer format of a GL ES 3.0 sized
// internal format (ok false for unknown or compressed formats).
func sizedFormat(internal uint32) (storageFormat, bool) {
	f := func(format, typ uint32) (storageFormat, bool) {
		return storageFormat{format, typ, bytesPerPixel(format, typ)}, true
	}
	switch internal {
	case 0x8229: // R8
		return f(fmtRed, tUByte)
	case 0x8F94: // R8_SNORM
		return f(fmtRed, tByte)
	case 0x822D: // R16F
		return f(fmtRed, tHalf)
	case 0x822E: // R32F
		return f(fmtRed, tFloat)
	case 0x8232: // R8UI
		return f(fmtRedInt, tUByte)
	case 0x8231: // R8I
		return f(fmtRedInt, tByte)
	case 0x8234: // R16UI
		return f(fmtRedInt, tUShort)
	case 0x8233: // R16I
		return f(fmtRedInt, tShort)
	case 0x8236: // R32UI
		return f(fmtRedInt, tUInt)
	case 0x8235: // R32I
		return f(fmtRedInt, tInt)
	case 0x822B: // RG8
		return f(fmtRG, tUByte)
	case 0x8F95: // RG8_SNORM
		return f(fmtRG, tByte)
	case 0x822F: // RG16F
		return f(fmtRG, tHalf)
	case 0x8230: // RG32F
		return f(fmtRG, tFloat)
	case 0x8238: // RG8UI
		return f(fmtRGInt, tUByte)
	case 0x8237: // RG8I
		return f(fmtRGInt, tByte)
	case 0x823A: // RG16UI
		return f(fmtRGInt, tUShort)
	case 0x8239: // RG16I
		return f(fmtRGInt, tShort)
	case 0x823C: // RG32UI
		return f(fmtRGInt, tUInt)
	case 0x823B: // RG32I
		return f(fmtRGInt, tInt)
	case 0x8051, 0x8C41, 0x8D62: // RGB8, SRGB8, RGB565
		return f(fmtRGB, tUByte)
	case 0x8F96: // RGB8_SNORM
		return f(fmtRGB, tByte)
	case 0x8C3A: // R11F_G11F_B10F
		return f(fmtRGB, tUInt10F11F11F)
	case 0x8C3D: // RGB9_E5
		return f(fmtRGB, tUInt5999)
	case 0x881B: // RGB16F
		return f(fmtRGB, tHalf)
	case 0x8815: // RGB32F
		return f(fmtRGB, tFloat)
	case 0x8D7D: // RGB8UI
		return f(fmtRGBInt, tUByte)
	case 0x8D8F: // RGB8I
		return f(fmtRGBInt, tByte)
	case 0x8D77: // RGB16UI
		return f(fmtRGBInt, tUShort)
	case 0x8D89: // RGB16I
		return f(fmtRGBInt, tShort)
	case 0x8D71: // RGB32UI
		return f(fmtRGBInt, tUInt)
	case 0x8D83: // RGB32I
		return f(fmtRGBInt, tInt)
	case 0x8058, 0x8C43, 0x8057, 0x8056: // RGBA8, SRGB8_ALPHA8, RGB5_A1, RGBA4
		return f(fmtRGBA, tUByte)
	case 0x8F97: // RGBA8_SNORM
		return f(fmtRGBA, tByte)
	case 0x8059: // RGB10_A2
		return f(fmtRGBA, tUInt2101010)
	case 0x881A: // RGBA16F
		return f(fmtRGBA, tHalf)
	case 0x8814: // RGBA32F
		return f(fmtRGBA, tFloat)
	case 0x8D7C: // RGBA8UI
		return f(fmtRGBAInt, tUByte)
	case 0x8D8E: // RGBA8I
		return f(fmtRGBAInt, tByte)
	case 0x906F: // RGB10_A2UI
		return f(fmtRGBAInt, tUInt2101010)
	case 0x8D76: // RGBA16UI
		return f(fmtRGBAInt, tUShort)
	case 0x8D88: // RGBA16I
		return f(fmtRGBAInt, tShort)
	case 0x8D70: // RGBA32UI
		return f(fmtRGBAInt, tUInt)
	case 0x8D82: // RGBA32I
		return f(fmtRGBAInt, tInt)
	case 0x81A5: // DEPTH_COMPONENT16
		return f(fmtDepth, tUShort)
	case 0x81A6: // DEPTH_COMPONENT24
		return f(fmtDepth, tUInt)
	case 0x8CAC: // DEPTH_COMPONENT32F
		return f(fmtDepth, tFloat)
	case 0x88F0: // DEPTH24_STENCIL8
		return f(fmtDepthStenc, tUInt248)
	case 0x8CAD: // DEPTH32F_STENCIL8
		return f(fmtDepthStenc, tFloat32UInt248)
	}
	return storageFormat{}, false
}

// isCubeFace reports whether t is one of the six cube map face targets.
func isCubeFace(t uint32) bool { return t >= glCubePosX && t <= glCubeNegZ }
