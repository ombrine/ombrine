package webgl

// Internal format tables: GLES 3.0 tables 3.2/3.3/3.13/3.14 plus the
// WebGL 1 unsized formats and extension formats. All GL-level format
// validation lives here; webgl/tex converts and stores the pixels.

// Component types of a format.
const (
	ctUnorm = iota + 1
	ctSnorm
	ctFloat
	ctInt
	ctUint
)

// Internal pseudo sized formats for the WebGL 1 unsized luminance/alpha
// formats (no GL enum exists). They never reach script.
const (
	fmtL8    = 0x10001
	fmtA8    = 0x10002
	fmtLA8   = 0x10003
	fmtL16F  = 0x10004
	fmtA16F  = 0x10005
	fmtLA16F = 0x10006
	fmtL32F  = 0x10007
	fmtA32F  = 0x10008
	fmtLA32F = 0x10009
)

// formatInfo describes one sized internal format.
type formatInfo struct {
	sized       uint32 // the sized format (or an fmt* pseudo format)
	base        uint32 // RGBA, RGB, RG, RED, LUMINANCE, ALPHA, LUMINANCE_ALPHA, DEPTH_COMPONENT, DEPTH_STENCIL, STENCIL_INDEX8
	ctype       int    // component type of color formats (depth: ctUnorm or ctFloat)
	r, g, b, a  int    // bits
	depth, sten int    // bits
	bpp         int    // storage bytes per pixel (budget)
	srgb        bool
	// renderable says whether the format is color-/depth-/stencil-
	// renderable in core WebGL 2; renderExt names an extension making it
	// renderable (""), filterExt one making it filterable.
	renderable bool
	renderExt  string
	filterable bool
	filterExt  string
	webgl1     bool // usable as a texture format in WebGL 1 (possibly via an extension)
}

func (f *formatInfo) isDepth() bool   { return f.depth > 0 }
func (f *formatInfo) isStencil() bool { return f.sten > 0 }
func (f *formatInfo) isInteger() bool { return f.ctype == ctInt || f.ctype == ctUint }
func (f *formatInfo) isColor() bool   { return f.depth == 0 && f.sten == 0 }

var formats = map[uint32]*formatInfo{}

func addFormat(f formatInfo) {
	ff := f
	formats[f.sized] = &ff
}

func init() {
	u := ctUnorm
	addFormat(formatInfo{sized: R8, base: RED, ctype: u, r: 8, bpp: 1, renderable: true, filterable: true})
	addFormat(formatInfo{sized: R8_SNORM, base: RED, ctype: ctSnorm, r: 8, bpp: 1, filterable: true})
	addFormat(formatInfo{sized: RG8, base: RG, ctype: u, r: 8, g: 8, bpp: 2, renderable: true, filterable: true})
	addFormat(formatInfo{sized: RG8_SNORM, base: RG, ctype: ctSnorm, r: 8, g: 8, bpp: 2, filterable: true})
	addFormat(formatInfo{sized: RGB8, base: RGB, ctype: u, r: 8, g: 8, b: 8, bpp: 4, renderable: true, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: RGB8_SNORM, base: RGB, ctype: ctSnorm, r: 8, g: 8, b: 8, bpp: 4, filterable: true})
	addFormat(formatInfo{sized: RGB565, base: RGB, ctype: u, r: 5, g: 6, b: 5, bpp: 2, renderable: true, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: RGBA4, base: RGBA, ctype: u, r: 4, g: 4, b: 4, a: 4, bpp: 2, renderable: true, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: RGB5_A1, base: RGBA, ctype: u, r: 5, g: 5, b: 5, a: 1, bpp: 2, renderable: true, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: RGBA8, base: RGBA, ctype: u, r: 8, g: 8, b: 8, a: 8, bpp: 4, renderable: true, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: RGBA8_SNORM, base: RGBA, ctype: ctSnorm, r: 8, g: 8, b: 8, a: 8, bpp: 4, filterable: true})
	addFormat(formatInfo{sized: RGB10_A2, base: RGBA, ctype: u, r: 10, g: 10, b: 10, a: 2, bpp: 4, renderable: true, filterable: true})
	addFormat(formatInfo{sized: RGB10_A2UI, base: RGBA, ctype: ctUint, r: 10, g: 10, b: 10, a: 2, bpp: 4, renderable: true})
	addFormat(formatInfo{sized: SRGB8, base: RGB, ctype: u, r: 8, g: 8, b: 8, bpp: 4, srgb: true, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: SRGB8_ALPHA8, base: RGBA, ctype: u, r: 8, g: 8, b: 8, a: 8, bpp: 4, srgb: true, renderable: true, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: R16F, base: RED, ctype: ctFloat, r: 16, bpp: 2, renderExt: "EXT_color_buffer_float|EXT_color_buffer_half_float", filterable: true})
	addFormat(formatInfo{sized: RG16F, base: RG, ctype: ctFloat, r: 16, g: 16, bpp: 4, renderExt: "EXT_color_buffer_float|EXT_color_buffer_half_float", filterable: true})
	addFormat(formatInfo{sized: RGB16F, base: RGB, ctype: ctFloat, r: 16, g: 16, b: 16, bpp: 8, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: RGBA16F, base: RGBA, ctype: ctFloat, r: 16, g: 16, b: 16, a: 16, bpp: 8, renderExt: "EXT_color_buffer_float|EXT_color_buffer_half_float", filterable: true, webgl1: true})
	addFormat(formatInfo{sized: R32F, base: RED, ctype: ctFloat, r: 32, bpp: 4, renderExt: "EXT_color_buffer_float", filterExt: "OES_texture_float_linear"})
	addFormat(formatInfo{sized: RG32F, base: RG, ctype: ctFloat, r: 32, g: 32, bpp: 8, renderExt: "EXT_color_buffer_float", filterExt: "OES_texture_float_linear"})
	addFormat(formatInfo{sized: RGB32F, base: RGB, ctype: ctFloat, r: 32, g: 32, b: 32, bpp: 12, filterExt: "OES_texture_float_linear", renderExt: "WEBGL_color_buffer_float", webgl1: true})
	addFormat(formatInfo{sized: RGBA32F, base: RGBA, ctype: ctFloat, r: 32, g: 32, b: 32, a: 32, bpp: 16, renderExt: "EXT_color_buffer_float|WEBGL_color_buffer_float", filterExt: "OES_texture_float_linear", webgl1: true})
	addFormat(formatInfo{sized: R11F_G11F_B10F, base: RGB, ctype: ctFloat, r: 11, g: 11, b: 10, bpp: 4, renderExt: "EXT_color_buffer_float", filterable: true})
	addFormat(formatInfo{sized: RGB9_E5, base: RGB, ctype: ctFloat, r: 9, g: 9, b: 9, bpp: 4, filterable: true})
	for _, x := range []struct {
		f     uint32
		base  uint32
		ct    int
		bits  int
		comps int
	}{
		{R8I, RED, ctInt, 8, 1}, {R8UI, RED, ctUint, 8, 1}, {R16I, RED, ctInt, 16, 1}, {R16UI, RED, ctUint, 16, 1},
		{R32I, RED, ctInt, 32, 1}, {R32UI, RED, ctUint, 32, 1},
		{RG8I, RG, ctInt, 8, 2}, {RG8UI, RG, ctUint, 8, 2}, {RG16I, RG, ctInt, 16, 2}, {RG16UI, RG, ctUint, 16, 2},
		{RG32I, RG, ctInt, 32, 2}, {RG32UI, RG, ctUint, 32, 2},
		{RGB8I, RGB, ctInt, 8, 3}, {RGB8UI, RGB, ctUint, 8, 3}, {RGB16I, RGB, ctInt, 16, 3}, {RGB16UI, RGB, ctUint, 16, 3},
		{RGB32I, RGB, ctInt, 32, 3}, {RGB32UI, RGB, ctUint, 32, 3},
		{RGBA8I, RGBA, ctInt, 8, 4}, {RGBA8UI, RGBA, ctUint, 8, 4}, {RGBA16I, RGBA, ctInt, 16, 4}, {RGBA16UI, RGBA, ctUint, 16, 4},
		{RGBA32I, RGBA, ctInt, 32, 4}, {RGBA32UI, RGBA, ctUint, 32, 4},
	} {
		f := formatInfo{sized: x.f, base: x.base, ctype: x.ct, r: x.bits, bpp: x.bits / 8 * x.comps, renderable: x.base != RGB}
		if x.comps > 1 {
			f.g = x.bits
		}
		if x.comps > 2 {
			f.b = x.bits
		}
		if x.comps > 3 {
			f.a = x.bits
		}
		if x.comps == 3 {
			f.bpp = x.bits / 8 * 4
		}
		addFormat(f)
	}
	addFormat(formatInfo{sized: DEPTH_COMPONENT16, base: DEPTH_COMPONENT, ctype: u, depth: 16, bpp: 2, renderable: true, webgl1: true})
	addFormat(formatInfo{sized: DEPTH_COMPONENT24, base: DEPTH_COMPONENT, ctype: u, depth: 24, bpp: 4, renderable: true, webgl1: true})
	addFormat(formatInfo{sized: DEPTH_COMPONENT32F, base: DEPTH_COMPONENT, ctype: ctFloat, depth: 32, bpp: 4, renderable: true})
	addFormat(formatInfo{sized: DEPTH24_STENCIL8, base: DEPTH_STENCIL, ctype: u, depth: 24, sten: 8, bpp: 4, renderable: true, webgl1: true})
	addFormat(formatInfo{sized: DEPTH32F_STENCIL8, base: DEPTH_STENCIL, ctype: ctFloat, depth: 32, sten: 8, bpp: 8, renderable: true})
	addFormat(formatInfo{sized: STENCIL_INDEX8, base: STENCIL_INDEX8, sten: 8, bpp: 1, renderable: true, webgl1: true})
	// WebGL 1 luminance/alpha formats (also unsized formats of WebGL 2).
	addFormat(formatInfo{sized: fmtL8, base: LUMINANCE, ctype: u, r: 8, bpp: 1, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: fmtA8, base: ALPHA, ctype: u, a: 8, bpp: 1, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: fmtLA8, base: LUMINANCE_ALPHA, ctype: u, r: 8, a: 8, bpp: 2, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: fmtL16F, base: LUMINANCE, ctype: ctFloat, r: 16, bpp: 2, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: fmtA16F, base: ALPHA, ctype: ctFloat, a: 16, bpp: 2, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: fmtLA16F, base: LUMINANCE_ALPHA, ctype: ctFloat, r: 16, a: 16, bpp: 4, filterable: true, webgl1: true})
	addFormat(formatInfo{sized: fmtL32F, base: LUMINANCE, ctype: ctFloat, r: 32, bpp: 4, filterExt: "OES_texture_float_linear", webgl1: true})
	addFormat(formatInfo{sized: fmtA32F, base: ALPHA, ctype: ctFloat, a: 32, bpp: 4, filterExt: "OES_texture_float_linear", webgl1: true})
	addFormat(formatInfo{sized: fmtLA32F, base: LUMINANCE_ALPHA, ctype: ctFloat, r: 32, a: 32, bpp: 8, filterExt: "OES_texture_float_linear", webgl1: true})
}

// combo is one valid (internalformat, format, type) upload combination.
type combo struct{ ifmt, format, typ uint32 }

// sizedCombos is GLES 3.0 table 3.2 (sized internal formats).
var sizedCombos = map[combo]bool{}

// unsizedCombos maps unsized (format, type) pairs to effective sized
// formats (GLES 3.0 table 3.3 and the WebGL 1 extension formats); ext
// names the WebGL 1 extension that enables the pair ("" = core), and
// gl2 says whether WebGL 2 accepts it.
type unsizedEntry struct {
	sized  uint32
	ext    string // WebGL 1 extension needed ("" core)
	gl2    bool   // valid in WebGL 2
	gl2ext string // WebGL 2 extension needed ("" core)
}

var unsizedCombos = map[[2]uint32]unsizedEntry{}

func init() {
	add := func(format, typ uint32, ifmts ...uint32) {
		for _, f := range ifmts {
			sizedCombos[combo{f, format, typ}] = true
		}
	}
	add(RGBA, UNSIGNED_BYTE, RGBA8, RGB5_A1, RGBA4, SRGB8_ALPHA8)
	add(RGBA, BYTE, RGBA8_SNORM)
	add(RGBA, UNSIGNED_SHORT_4_4_4_4, RGBA4)
	add(RGBA, UNSIGNED_SHORT_5_5_5_1, RGB5_A1)
	add(RGBA, UNSIGNED_INT_2_10_10_10_REV, RGB10_A2, RGB5_A1)
	add(RGBA, HALF_FLOAT, RGBA16F)
	add(RGBA, FLOAT, RGBA32F, RGBA16F)
	add(RGBA_INTEGER, UNSIGNED_BYTE, RGBA8UI)
	add(RGBA_INTEGER, BYTE, RGBA8I)
	add(RGBA_INTEGER, UNSIGNED_SHORT, RGBA16UI)
	add(RGBA_INTEGER, SHORT, RGBA16I)
	add(RGBA_INTEGER, UNSIGNED_INT, RGBA32UI)
	add(RGBA_INTEGER, INT, RGBA32I)
	add(RGBA_INTEGER, UNSIGNED_INT_2_10_10_10_REV, RGB10_A2UI)
	add(RGB, UNSIGNED_BYTE, RGB8, RGB565, SRGB8)
	add(RGB, BYTE, RGB8_SNORM)
	add(RGB, UNSIGNED_SHORT_5_6_5, RGB565)
	add(RGB, UNSIGNED_INT_10F_11F_11F_REV, R11F_G11F_B10F)
	add(RGB, UNSIGNED_INT_5_9_9_9_REV, RGB9_E5)
	add(RGB, HALF_FLOAT, RGB16F, R11F_G11F_B10F, RGB9_E5)
	add(RGB, FLOAT, RGB32F, RGB16F, R11F_G11F_B10F, RGB9_E5)
	add(RGB_INTEGER, UNSIGNED_BYTE, RGB8UI)
	add(RGB_INTEGER, BYTE, RGB8I)
	add(RGB_INTEGER, UNSIGNED_SHORT, RGB16UI)
	add(RGB_INTEGER, SHORT, RGB16I)
	add(RGB_INTEGER, UNSIGNED_INT, RGB32UI)
	add(RGB_INTEGER, INT, RGB32I)
	add(RG, UNSIGNED_BYTE, RG8)
	add(RG, BYTE, RG8_SNORM)
	add(RG, HALF_FLOAT, RG16F)
	add(RG, FLOAT, RG32F, RG16F)
	add(RG_INTEGER, UNSIGNED_BYTE, RG8UI)
	add(RG_INTEGER, BYTE, RG8I)
	add(RG_INTEGER, UNSIGNED_SHORT, RG16UI)
	add(RG_INTEGER, SHORT, RG16I)
	add(RG_INTEGER, UNSIGNED_INT, RG32UI)
	add(RG_INTEGER, INT, RG32I)
	add(RED, UNSIGNED_BYTE, R8)
	add(RED, BYTE, R8_SNORM)
	add(RED, HALF_FLOAT, R16F)
	add(RED, FLOAT, R32F, R16F)
	add(RED_INTEGER, UNSIGNED_BYTE, R8UI)
	add(RED_INTEGER, BYTE, R8I)
	add(RED_INTEGER, UNSIGNED_SHORT, R16UI)
	add(RED_INTEGER, SHORT, R16I)
	add(RED_INTEGER, UNSIGNED_INT, R32UI)
	add(RED_INTEGER, INT, R32I)
	add(DEPTH_COMPONENT, UNSIGNED_SHORT, DEPTH_COMPONENT16)
	add(DEPTH_COMPONENT, UNSIGNED_INT, DEPTH_COMPONENT24, DEPTH_COMPONENT16)
	add(DEPTH_COMPONENT, FLOAT, DEPTH_COMPONENT32F)
	add(DEPTH_STENCIL, UNSIGNED_INT_24_8, DEPTH24_STENCIL8)
	add(DEPTH_STENCIL, FLOAT_32_UNSIGNED_INT_24_8_REV, DEPTH32F_STENCIL8)

	un := func(format, typ, sized uint32, ext string, gl2 bool) {
		unsizedCombos[[2]uint32{format, typ}] = unsizedEntry{sized: sized, ext: ext, gl2: gl2}
	}
	un(RGBA, UNSIGNED_BYTE, RGBA8, "", true)
	un(RGBA, UNSIGNED_SHORT_4_4_4_4, RGBA4, "", true)
	un(RGBA, UNSIGNED_SHORT_5_5_5_1, RGB5_A1, "", true)
	un(RGB, UNSIGNED_BYTE, RGB8, "", true)
	un(RGB, UNSIGNED_SHORT_5_6_5, RGB565, "", true)
	un(LUMINANCE_ALPHA, UNSIGNED_BYTE, fmtLA8, "", true)
	un(LUMINANCE, UNSIGNED_BYTE, fmtL8, "", true)
	un(ALPHA, UNSIGNED_BYTE, fmtA8, "", true)
	// OES_texture_float / OES_texture_half_float (WebGL 1 only: ES 3.0
	// table 3.3 has no unsized float forms).
	un(RGBA, FLOAT, RGBA32F, "OES_texture_float", false)
	un(RGB, FLOAT, RGB32F, "OES_texture_float", false)
	un(LUMINANCE_ALPHA, FLOAT, fmtLA32F, "OES_texture_float", false)
	un(LUMINANCE, FLOAT, fmtL32F, "OES_texture_float", false)
	un(ALPHA, FLOAT, fmtA32F, "OES_texture_float", false)
	un(RGBA, HALF_FLOAT_OES, RGBA16F, "OES_texture_half_float", false)
	un(RGB, HALF_FLOAT_OES, RGB16F, "OES_texture_half_float", false)
	un(LUMINANCE_ALPHA, HALF_FLOAT_OES, fmtLA16F, "OES_texture_half_float", false)
	un(LUMINANCE, HALF_FLOAT_OES, fmtL16F, "OES_texture_half_float", false)
	un(ALPHA, HALF_FLOAT_OES, fmtA16F, "OES_texture_half_float", false)
	un(RGBA, HALF_FLOAT, RGBA16F, "-", false)
	un(RGB, HALF_FLOAT, RGB16F, "-", false)
	un(LUMINANCE_ALPHA, HALF_FLOAT, fmtLA16F, "-", false)
	un(LUMINANCE, HALF_FLOAT, fmtL16F, "-", false)
	un(ALPHA, HALF_FLOAT, fmtA16F, "-", false)
	// WEBGL_depth_texture (WebGL 1 only: WebGL 2 needs sized formats).
	un(DEPTH_COMPONENT, UNSIGNED_SHORT, DEPTH_COMPONENT16, "WEBGL_depth_texture", false)
	un(DEPTH_COMPONENT, UNSIGNED_INT, DEPTH_COMPONENT24, "WEBGL_depth_texture", false)
	un(DEPTH_STENCIL, UNSIGNED_INT_24_8, DEPTH24_STENCIL8, "WEBGL_depth_texture", false)
	// EXT_sRGB (WebGL 1).
	un(SRGB_EXT, UNSIGNED_BYTE, SRGB8, "EXT_sRGB", false)
	un(SRGB_ALPHA_EXT, UNSIGNED_BYTE, SRGB8_ALPHA8, "EXT_sRGB", false)
}

// clientType describes a pixel transfer type.
type clientType struct {
	size   int  // bytes per component, or per pixel when packed
	packed bool // one element holds the whole pixel
	view   ViewType
	gl2    bool
}

var clientTypes = map[uint32]clientType{
	UNSIGNED_BYTE:                  {1, false, ViewUint8, false},
	BYTE:                           {1, false, ViewInt8, true},
	UNSIGNED_SHORT:                 {2, false, ViewUint16, false}, // WebGL 1: depth textures only
	SHORT:                          {2, false, ViewInt16, true},
	UNSIGNED_INT:                   {4, false, ViewUint32, false},
	INT:                            {4, false, ViewInt32, true},
	HALF_FLOAT:                     {2, false, ViewUint16, true},
	HALF_FLOAT_OES:                 {2, false, ViewUint16, false},
	FLOAT:                          {4, false, ViewFloat32, false},
	UNSIGNED_SHORT_5_6_5:           {2, true, ViewUint16, false},
	UNSIGNED_SHORT_4_4_4_4:         {2, true, ViewUint16, false},
	UNSIGNED_SHORT_5_5_5_1:         {2, true, ViewUint16, false},
	UNSIGNED_INT_2_10_10_10_REV:    {4, true, ViewUint32, true},
	UNSIGNED_INT_10F_11F_11F_REV:   {4, true, ViewUint32, true},
	UNSIGNED_INT_5_9_9_9_REV:       {4, true, ViewUint32, true},
	UNSIGNED_INT_24_8:              {4, true, ViewUint32, false},
	FLOAT_32_UNSIGNED_INT_24_8_REV: {8, true, ViewUint32, true}, // no client view allowed (null only)
}

// formatComponents is the number of components of a client format.
func formatComponents(format uint32) int {
	switch format {
	case RED, RED_INTEGER, LUMINANCE, ALPHA, DEPTH_COMPONENT:
		return 1
	case RG, RG_INTEGER, LUMINANCE_ALPHA, DEPTH_STENCIL:
		return 2
	case RGB, RGB_INTEGER, SRGB_EXT:
		return 3
	case RGBA, RGBA_INTEGER, SRGB_ALPHA_EXT:
		return 4
	}
	return 0
}

// pixelSize is the client bytes per pixel of (format, type) (0 if unknown).
func pixelSize(format, typ uint32) int {
	ct, ok := clientTypes[typ]
	if !ok {
		return 0
	}
	if ct.packed {
		return ct.size
	}
	return ct.size * formatComponents(format)
}

// viewMatches reports whether an ArrayBufferView of type v may carry
// pixels of the given client type (WebGL 1 5.14.8 / WebGL 2 3.7.6).
func viewMatches(v ViewType, typ uint32) bool {
	ct, ok := clientTypes[typ]
	if !ok {
		return false
	}
	if typ == FLOAT_32_UNSIGNED_INT_24_8_REV {
		return false
	}
	if ct.view == ViewUint8 && v == ViewUint8Clamped {
		return true
	}
	return v == ct.view
}

// texFormat resolves the (internalformat, format, type) triple of a
// texImage call to the effective sized format. err is the GL error to
// generate (0 when valid).
func (c *Context) texFormat(internalformat int32, format, typ uint32) (*formatInfo, uint32) {
	if _, ok := clientTypes[typ]; !ok {
		return nil, INVALID_ENUM
	}
	if formatComponents(format) == 0 {
		return nil, INVALID_ENUM
	}
	ifmt := uint32(internalformat)
	if c.version == WebGL2 {
		if typ == HALF_FLOAT_OES {
			return nil, INVALID_ENUM
		}
		if format == SRGB_EXT || format == SRGB_ALPHA_EXT {
			return nil, INVALID_ENUM
		}
		if sizedCombos[combo{ifmt, format, typ}] {
			fi := formats[ifmt]
			return fi, 0
		}
		if ifmt == format {
			if e, ok := unsizedCombos[[2]uint32{format, typ}]; ok && e.gl2 {
				return formats[e.sized], 0
			}
		}
		if _, ok := formats[ifmt]; ok || isUnsizedFormat(ifmt) {
			return nil, INVALID_OPERATION
		}
		return nil, INVALID_VALUE
	}
	// WebGL 1: internalformat must equal format.
	if !isUnsizedFormat(ifmt) && ifmt != SRGB_EXT && ifmt != SRGB_ALPHA_EXT {
		return nil, INVALID_VALUE
	}
	if ct := clientTypes[typ]; ct.gl2 {
		return nil, INVALID_ENUM
	}
	if format == SRGB_EXT || format == SRGB_ALPHA_EXT || ifmt == SRGB_EXT || ifmt == SRGB_ALPHA_EXT {
		if !c.ext["EXT_sRGB"] {
			return nil, INVALID_VALUE
		}
	}
	if (format == DEPTH_COMPONENT || format == DEPTH_STENCIL) && !c.ext["WEBGL_depth_texture"] {
		return nil, INVALID_ENUM
	}
	if ifmt != format {
		return nil, INVALID_OPERATION
	}
	e, ok := unsizedCombos[[2]uint32{format, typ}]
	if !ok || e.ext == "-" {
		return nil, INVALID_OPERATION
	}
	if e.ext != "" && !c.ext[e.ext] {
		if typ == FLOAT || typ == HALF_FLOAT_OES || typ == UNSIGNED_INT_24_8 || typ == UNSIGNED_SHORT || typ == UNSIGNED_INT {
			return nil, INVALID_ENUM
		}
		return nil, INVALID_OPERATION
	}
	return formats[e.sized], 0
}

func isUnsizedFormat(f uint32) bool {
	switch f {
	case RGBA, RGB, LUMINANCE_ALPHA, LUMINANCE, ALPHA, DEPTH_COMPONENT, DEPTH_STENCIL:
		return true
	}
	return false
}

// sizedFormat looks up a sized internal format usable by texStorage /
// renderbufferStorage in this context (nil if unknown).
func (c *Context) sizedFormat(ifmt uint32) *formatInfo {
	if ifmt >= 0x10000 {
		return nil
	}
	f := formats[ifmt]
	if f == nil {
		return nil
	}
	if c.version == WebGL1 && !f.webgl1 {
		return nil
	}
	return f
}

// extEnabled reports whether any of the '|'-separated extensions is on.
func (c *Context) extEnabled(list string) bool {
	if list == "" {
		return false
	}
	start := 0
	for i := 0; i <= len(list); i++ {
		if i == len(list) || list[i] == '|' {
			if c.ext[list[start:i]] {
				return true
			}
			start = i + 1
		}
	}
	return false
}

// colorRenderable reports whether f can be a color attachment here.
func (c *Context) colorRenderable(f *formatInfo) bool {
	if f == nil || !f.isColor() {
		return false
	}
	switch f.base {
	case LUMINANCE, ALPHA, LUMINANCE_ALPHA:
		return false
	}
	if c.version == WebGL1 {
		switch f.sized {
		case RGBA8, RGB8, RGBA4, RGB5_A1, RGB565:
			return true
		case SRGB8_ALPHA8:
			return c.ext["EXT_sRGB"]
		case RGBA32F, RGB32F:
			return c.ext["WEBGL_color_buffer_float"] || (f.sized == RGBA32F && c.ext["OES_texture_float"])
		case RGBA16F, RGB16F:
			return c.ext["EXT_color_buffer_half_float"] || c.ext["OES_texture_half_float"]
		}
		return false
	}
	if f.renderable {
		return true
	}
	return c.extEnabled(f.renderExt)
}

// filterable reports whether f is texture-filterable here.
func (c *Context) filterable(f *formatInfo) bool {
	if f == nil || f.isInteger() {
		return false
	}
	if f.filterable {
		return true
	}
	return c.extEnabled(f.filterExt)
}

// imageBytes is the storage size of a w x h x d image of f.
func imageBytes(f *formatInfo, w, h, d int32) int64 {
	if f == nil || w <= 0 || h <= 0 || d <= 0 {
		return 0
	}
	return int64(w) * int64(h) * int64(d) * int64(f.bpp)
}

// formatType returns the (format, type) a sized format reads back with
// by default (IMPLEMENTATION_COLOR_READ_FORMAT/TYPE and readPixels
// validation): RGBA/UNSIGNED_BYTE for normalized fixed point,
// RGBA/FLOAT for float, RGBA_INTEGER/INT or UNSIGNED_INT for integer.
func readFormatFor(f *formatInfo) (uint32, uint32) {
	switch {
	case f == nil:
		return RGBA, UNSIGNED_BYTE
	case f.ctype == ctInt:
		return RGBA_INTEGER, INT
	case f.ctype == ctUint:
		return RGBA_INTEGER, UNSIGNED_INT
	case f.ctype == ctFloat:
		return RGBA, FLOAT
	}
	return RGBA, UNSIGNED_BYTE
}
