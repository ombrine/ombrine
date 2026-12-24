package tex

// Kind is the component class of a storage format.
type Kind uint8

const (
	KindUnorm        Kind = iota + 1 // normalised unsigned fixed point (incl. sRGB and packed unorm)
	KindSnorm                        // normalised signed fixed point
	KindFloat                        // floating point (16F, 32F, 11F/10F, RGB9_E5)
	KindInt                          // signed integer (sampled with isampler*)
	KindUint                         // unsigned integer (usampler*)
	KindDepth                        // depth only
	KindDepthStencil                 // depth and stencil
	KindStencil                      // stencil only (renderbuffers)
)

// Format describes one storage format: every WebGL 2 sized internal format
// plus the WebGL 1 luminance/alpha pseudo formats (L8 ... LA32F). WebGL 1
// unsized formats map onto sized ones (RGBA/UNSIGNED_BYTE is RGBA8,
// RGBA/UNSIGNED_SHORT_4_4_4_4 is RGBA4, ...; see EffectiveFormat).
//
// Storage layout: texels are packed exactly like client data of the pair
// (Layout, LayoutType) in little-endian byte order, so uploading data of
// that pair is a plain copy. Depth formats: DEPTH_COMPONENT24 is stored
// like UNSIGNED_INT_24_8 with the stencil byte unused.
type Format struct {
	Internal    uint32   // sized internal format enum (or L8 ... LA32F)
	Name        string   // GL name, for messages
	Base        uint32   // base format: RGBA, RGB, RG, RED, LUMINANCE, ALPHA, LUMINANCE_ALPHA, DEPTH_COMPONENT, DEPTH_STENCIL, STENCIL_INDEX
	Kind        Kind     //
	Bytes       int      // storage bytes per texel
	SRGB        bool     // sRGB encoded colour (SRGB8, SRGB8_ALPHA8)
	Bits        [4]uint8 // red, green, blue, alpha bits (getParameter(RED_BITS) and friends); luminance counts as red
	DepthBits   uint8
	StencilBits uint8
	Layout      uint32 // client format whose bytes equal the storage layout
	LayoutType  uint32 // client type of that pair

	c codec // storage codec (Layout, LayoutType)
}

// IsInteger reports integer colour formats (KindInt, KindUint).
func (f *Format) IsInteger() bool { return f.Kind == KindInt || f.Kind == KindUint }

// HasDepth reports formats with a depth component.
func (f *Format) HasDepth() bool { return f.Kind == KindDepth || f.Kind == KindDepthStencil }

// HasStencil reports formats with a stencil component.
func (f *Format) HasStencil() bool { return f.Kind == KindStencil || f.Kind == KindDepthStencil }

// IsColor reports colour formats.
func (f *Format) IsColor() bool { return f.Kind <= KindUint }

// Is32F reports formats with 32-bit float colour components (filterable
// only with OES_texture_float_linear, blendable only with EXT_float_blend).
func (f *Format) Is32F() bool { return f.Kind == KindFloat && f.LayoutType == FLOAT }

// Is16F reports formats with 16-bit float components (WebGL 1 needs
// OES_texture_half_float_linear to filter them).
func (f *Format) Is16F() bool {
	return f.Kind == KindFloat && (f.LayoutType == HALF_FLOAT || f.LayoutType == HALF_FLOAT_OES)
}

var formatTable []*Format
var formatByEnum = map[uint32]*Format{}

func defFmt(internal uint32, name string, base uint32, k Kind, srgb bool, bits [4]uint8, db, sb uint8, lf, lt uint32) {
	c, ok := codecFor(lf, lt)
	if !ok {
		panic("tex: bad layout for " + name)
	}
	f := &Format{Internal: internal, Name: name, Base: base, Kind: k, Bytes: c.size, SRGB: srgb, Bits: bits,
		DepthBits: db, StencilBits: sb, Layout: lf, LayoutType: lt, c: c}
	formatTable = append(formatTable, f)
	formatByEnum[internal] = f
}

func init() {
	u, s, fl, si, ui := KindUnorm, KindSnorm, KindFloat, KindInt, KindUint
	b8 := func(n int) [4]uint8 {
		var b [4]uint8
		for i := 0; i < n; i++ {
			b[i] = 8
		}
		return b
	}
	bn := func(n int, v uint8) [4]uint8 {
		var b [4]uint8
		for i := 0; i < n; i++ {
			b[i] = v
		}
		return b
	}
	defFmt(R8, "R8", RED, u, false, b8(1), 0, 0, RED, UNSIGNED_BYTE)
	defFmt(RG8, "RG8", RG, u, false, b8(2), 0, 0, RG, UNSIGNED_BYTE)
	defFmt(RGB8, "RGB8", RGB, u, false, b8(3), 0, 0, RGB, UNSIGNED_BYTE)
	defFmt(RGBA8, "RGBA8", RGBA, u, false, b8(4), 0, 0, RGBA, UNSIGNED_BYTE)
	defFmt(R8_SNORM, "R8_SNORM", RED, s, false, b8(1), 0, 0, RED, BYTE)
	defFmt(RG8_SNORM, "RG8_SNORM", RG, s, false, b8(2), 0, 0, RG, BYTE)
	defFmt(RGB8_SNORM, "RGB8_SNORM", RGB, s, false, b8(3), 0, 0, RGB, BYTE)
	defFmt(RGBA8_SNORM, "RGBA8_SNORM", RGBA, s, false, b8(4), 0, 0, RGBA, BYTE)
	defFmt(SRGB8, "SRGB8", RGB, u, true, b8(3), 0, 0, RGB, UNSIGNED_BYTE)
	defFmt(SRGB8_ALPHA8, "SRGB8_ALPHA8", RGBA, u, true, b8(4), 0, 0, RGBA, UNSIGNED_BYTE)
	defFmt(RGBA4, "RGBA4", RGBA, u, false, [4]uint8{4, 4, 4, 4}, 0, 0, RGBA, UNSIGNED_SHORT_4_4_4_4)
	defFmt(RGB5_A1, "RGB5_A1", RGBA, u, false, [4]uint8{5, 5, 5, 1}, 0, 0, RGBA, UNSIGNED_SHORT_5_5_5_1)
	defFmt(RGB565, "RGB565", RGB, u, false, [4]uint8{5, 6, 5, 0}, 0, 0, RGB, UNSIGNED_SHORT_5_6_5)
	defFmt(RGB10_A2, "RGB10_A2", RGBA, u, false, [4]uint8{10, 10, 10, 2}, 0, 0, RGBA, UNSIGNED_INT_2_10_10_10_REV)
	defFmt(RGB10_A2UI, "RGB10_A2UI", RGBA, ui, false, [4]uint8{10, 10, 10, 2}, 0, 0, RGBA_INTEGER, UNSIGNED_INT_2_10_10_10_REV)
	defFmt(R11F_G11F_B10F, "R11F_G11F_B10F", RGB, fl, false, [4]uint8{11, 11, 10, 0}, 0, 0, RGB, UNSIGNED_INT_10F_11F_11F_REV)
	defFmt(RGB9_E5, "RGB9_E5", RGB, fl, false, [4]uint8{9, 9, 9, 0}, 0, 0, RGB, UNSIGNED_INT_5_9_9_9_REV)
	defFmt(R16F, "R16F", RED, fl, false, bn(1, 16), 0, 0, RED, HALF_FLOAT)
	defFmt(RG16F, "RG16F", RG, fl, false, bn(2, 16), 0, 0, RG, HALF_FLOAT)
	defFmt(RGB16F, "RGB16F", RGB, fl, false, bn(3, 16), 0, 0, RGB, HALF_FLOAT)
	defFmt(RGBA16F, "RGBA16F", RGBA, fl, false, bn(4, 16), 0, 0, RGBA, HALF_FLOAT)
	defFmt(R32F, "R32F", RED, fl, false, bn(1, 32), 0, 0, RED, FLOAT)
	defFmt(RG32F, "RG32F", RG, fl, false, bn(2, 32), 0, 0, RG, FLOAT)
	defFmt(RGB32F, "RGB32F", RGB, fl, false, bn(3, 32), 0, 0, RGB, FLOAT)
	defFmt(RGBA32F, "RGBA32F", RGBA, fl, false, bn(4, 32), 0, 0, RGBA, FLOAT)
	type ifmt struct {
		e    uint32
		name string
		k    Kind
		bits uint8
		t    uint32
	}
	ints := [4][]ifmt{
		{{R8I, "R8I", si, 8, BYTE}, {R8UI, "R8UI", ui, 8, UNSIGNED_BYTE}, {R16I, "R16I", si, 16, SHORT}, {R16UI, "R16UI", ui, 16, UNSIGNED_SHORT}, {R32I, "R32I", si, 32, INT}, {R32UI, "R32UI", ui, 32, UNSIGNED_INT}},
		{{RG8I, "RG8I", si, 8, BYTE}, {RG8UI, "RG8UI", ui, 8, UNSIGNED_BYTE}, {RG16I, "RG16I", si, 16, SHORT}, {RG16UI, "RG16UI", ui, 16, UNSIGNED_SHORT}, {RG32I, "RG32I", si, 32, INT}, {RG32UI, "RG32UI", ui, 32, UNSIGNED_INT}},
		{{RGB8I, "RGB8I", si, 8, BYTE}, {RGB8UI, "RGB8UI", ui, 8, UNSIGNED_BYTE}, {RGB16I, "RGB16I", si, 16, SHORT}, {RGB16UI, "RGB16UI", ui, 16, UNSIGNED_SHORT}, {RGB32I, "RGB32I", si, 32, INT}, {RGB32UI, "RGB32UI", ui, 32, UNSIGNED_INT}},
		{{RGBA8I, "RGBA8I", si, 8, BYTE}, {RGBA8UI, "RGBA8UI", ui, 8, UNSIGNED_BYTE}, {RGBA16I, "RGBA16I", si, 16, SHORT}, {RGBA16UI, "RGBA16UI", ui, 16, UNSIGNED_SHORT}, {RGBA32I, "RGBA32I", si, 32, INT}, {RGBA32UI, "RGBA32UI", ui, 32, UNSIGNED_INT}},
	}
	bases := [4]uint32{RED, RG, RGB, RGBA}
	ibases := [4]uint32{RED_INTEGER, RG_INTEGER, RGB_INTEGER, RGBA_INTEGER}
	for n, list := range ints {
		for _, x := range list {
			defFmt(x.e, x.name, bases[n], x.k, false, bn(n+1, x.bits), 0, 0, ibases[n], x.t)
		}
	}
	defFmt(DEPTH_COMPONENT16, "DEPTH_COMPONENT16", DEPTH_COMPONENT, KindDepth, false, [4]uint8{}, 16, 0, DEPTH_COMPONENT, UNSIGNED_SHORT)
	defFmt(DEPTH_COMPONENT24, "DEPTH_COMPONENT24", DEPTH_COMPONENT, KindDepth, false, [4]uint8{}, 24, 0, DEPTH_COMPONENT, UNSIGNED_INT_24_8)
	defFmt(DEPTH_COMPONENT32F, "DEPTH_COMPONENT32F", DEPTH_COMPONENT, KindDepth, false, [4]uint8{}, 32, 0, DEPTH_COMPONENT, FLOAT)
	defFmt(DEPTH24_STENCIL8, "DEPTH24_STENCIL8", DEPTH_STENCIL, KindDepthStencil, false, [4]uint8{}, 24, 8, DEPTH_STENCIL, UNSIGNED_INT_24_8)
	defFmt(DEPTH32F_STENCIL8, "DEPTH32F_STENCIL8", DEPTH_STENCIL, KindDepthStencil, false, [4]uint8{}, 32, 8, DEPTH_STENCIL, FLOAT_32_UNSIGNED_INT_24_8_REV)
	defFmt(STENCIL_INDEX8, "STENCIL_INDEX8", STENCIL_INDEX, KindStencil, false, [4]uint8{}, 0, 8, STENCIL_INDEX, UNSIGNED_BYTE)
	defFmt(L8, "LUMINANCE", LUMINANCE, u, false, [4]uint8{8}, 0, 0, LUMINANCE, UNSIGNED_BYTE)
	defFmt(A8, "ALPHA", ALPHA, u, false, [4]uint8{0, 0, 0, 8}, 0, 0, ALPHA, UNSIGNED_BYTE)
	defFmt(LA8, "LUMINANCE_ALPHA", LUMINANCE_ALPHA, u, false, [4]uint8{8, 0, 0, 8}, 0, 0, LUMINANCE_ALPHA, UNSIGNED_BYTE)
	defFmt(L16F, "LUMINANCE16F", LUMINANCE, fl, false, [4]uint8{16}, 0, 0, LUMINANCE, HALF_FLOAT)
	defFmt(A16F, "ALPHA16F", ALPHA, fl, false, [4]uint8{0, 0, 0, 16}, 0, 0, ALPHA, HALF_FLOAT)
	defFmt(LA16F, "LUMINANCE_ALPHA16F", LUMINANCE_ALPHA, fl, false, [4]uint8{16, 0, 0, 16}, 0, 0, LUMINANCE_ALPHA, HALF_FLOAT)
	defFmt(L32F, "LUMINANCE32F", LUMINANCE, fl, false, [4]uint8{32}, 0, 0, LUMINANCE, FLOAT)
	defFmt(A32F, "ALPHA32F", ALPHA, fl, false, [4]uint8{0, 0, 0, 32}, 0, 0, ALPHA, FLOAT)
	defFmt(LA32F, "LUMINANCE_ALPHA32F", LUMINANCE_ALPHA, fl, false, [4]uint8{32, 0, 0, 32}, 0, 0, LUMINANCE_ALPHA, FLOAT)
}

// Lookup returns the storage format of a sized internal format (or of the
// pseudo formats L8 ... LA32F), nil if unknown.
func Lookup(internal uint32) *Format { return formatByEnum[internal] }

// Formats returns every storage format (read-only).
func Formats() []*Format { return formatTable }

// Ext is a set of enabled WebGL extensions relevant to formats.
type Ext uint32

const (
	ExtTextureFloat           Ext = 1 << iota // OES_texture_float (WebGL 1)
	ExtTextureHalfFloat                       // OES_texture_half_float (WebGL 1)
	ExtTextureFloatLinear                     // OES_texture_float_linear
	ExtTextureHalfFloatLinear                 // OES_texture_half_float_linear (WebGL 1)
	ExtDepthTexture                           // WEBGL_depth_texture (WebGL 1)
	ExtSRGB                                   // EXT_sRGB (WebGL 1)
	ExtColorBufferFloat                       // EXT_color_buffer_float (WebGL 2) or WEBGL_color_buffer_float (WebGL 1)
	ExtColorBufferHalfFloat                   // EXT_color_buffer_half_float
	ExtFloatBlend                             // EXT_float_blend
)

// Caps is the context flavour the format rules depend on.
type Caps struct {
	WebGL2 bool
	Ext    Ext
}

// Filterable reports whether the format may be sampled with LINEAR
// filters (ES 3.0 table 3.13 plus the float-linear extensions).
func (f *Format) Filterable(c Caps) bool {
	switch {
	case f.IsInteger(), f.Kind == KindStencil:
		return false
	case f.Is32F():
		return c.Ext&ExtTextureFloatLinear != 0
	case f.Is16F() && !c.WebGL2:
		return c.Ext&ExtTextureHalfFloatLinear != 0
	}
	return true
}

// ColorRenderable reports whether the format may be a colour attachment.
func (f *Format) ColorRenderable(c Caps) bool {
	switch f.Internal {
	case R8, RG8, RGB8, RGB565, RGBA4, RGB5_A1, RGBA8, RGB10_A2, RGB10_A2UI, SRGB8_ALPHA8,
		R8I, R8UI, R16I, R16UI, R32I, R32UI, RG8I, RG8UI, RG16I, RG16UI, RG32I, RG32UI,
		RGBA8I, RGBA8UI, RGBA16I, RGBA16UI, RGBA32I, RGBA32UI:
		if !c.WebGL2 {
			switch f.Internal {
			case RGBA8, RGB8, RGB565, RGBA4, RGB5_A1:
				return true
			case SRGB8_ALPHA8:
				return c.Ext&ExtSRGB != 0
			}
			return false
		}
		return true
	case R16F, RG16F, RGBA16F:
		return c.Ext&(ExtColorBufferFloat|ExtColorBufferHalfFloat) != 0 && (c.WebGL2 || f.Internal == RGBA16F)
	case RGB16F:
		// WebGL 1 EXT_color_buffer_half_float only; never in WebGL 2
		// (conformance2 ext-color-buffer-half-float).
		return !c.WebGL2 && c.Ext&ExtColorBufferHalfFloat != 0
	case R32F, RG32F, R11F_G11F_B10F:
		return c.WebGL2 && c.Ext&ExtColorBufferFloat != 0
	case RGBA32F:
		return c.Ext&ExtColorBufferFloat != 0
	case RGB32F:
		return !c.WebGL2 && c.Ext&ExtColorBufferFloat != 0
	}
	return false
}

// DepthRenderable reports depth formats; StencilRenderable stencil ones.
func (f *Format) DepthRenderable() bool   { return f.HasDepth() }
func (f *Format) StencilRenderable() bool { return f.HasStencil() }

// EffectiveFormat maps an unsized internal format plus type to the storage
// format's enum (ES 3.0 table 3.3, WebGL 1 extension formats); sized
// formats are returned unchanged. 0 means no mapping.
func EffectiveFormat(internal, typ uint32) uint32 {
	if formatByEnum[internal] != nil {
		return internal
	}
	isF := typ == FLOAT
	isH := typ == HALF_FLOAT || typ == HALF_FLOAT_OES
	switch internal {
	case RGBA:
		switch {
		case typ == UNSIGNED_BYTE:
			return RGBA8
		case typ == UNSIGNED_SHORT_4_4_4_4:
			return RGBA4
		case typ == UNSIGNED_SHORT_5_5_5_1:
			return RGB5_A1
		case isF:
			return RGBA32F
		case isH:
			return RGBA16F
		}
	case RGB:
		switch {
		case typ == UNSIGNED_BYTE:
			return RGB8
		case typ == UNSIGNED_SHORT_5_6_5:
			return RGB565
		case isF:
			return RGB32F
		case isH:
			return RGB16F
		}
	case LUMINANCE:
		switch {
		case typ == UNSIGNED_BYTE:
			return L8
		case isF:
			return L32F
		case isH:
			return L16F
		}
	case ALPHA:
		switch {
		case typ == UNSIGNED_BYTE:
			return A8
		case isF:
			return A32F
		case isH:
			return A16F
		}
	case LUMINANCE_ALPHA:
		switch {
		case typ == UNSIGNED_BYTE:
			return LA8
		case isF:
			return LA32F
		case isH:
			return LA16F
		}
	case SRGB_EXT:
		if typ == UNSIGNED_BYTE {
			return SRGB8
		}
	case SRGB_ALPHA_EXT:
		if typ == UNSIGNED_BYTE {
			return SRGB8_ALPHA8
		}
	case DEPTH_COMPONENT:
		switch typ {
		case UNSIGNED_SHORT:
			return DEPTH_COMPONENT16
		case UNSIGNED_INT:
			return DEPTH_COMPONENT24
		}
	case DEPTH_STENCIL:
		if typ == UNSIGNED_INT_24_8 {
			return DEPTH24_STENCIL8
		}
	}
	return 0
}

// Combo is one valid (internalformat, format, type) combination of
// texImage2D/3D: ES 3.0 tables 3.2 and 3.3 plus the WebGL 1 rules.
type Combo struct {
	Internal, Format, Type uint32
	WebGL1, WebGL2         bool // allowed in the context version
	Need                   Ext  // extension required (any bit; 0 = core)
}

// Combos lists every valid combination (read-only).
func Combos() []Combo { return comboTable }

var comboTable []Combo
var comboSet = map[[3]uint32]int{}

func addCombo(c Combo) {
	comboSet[[3]uint32{c.Internal, c.Format, c.Type}] = len(comboTable)
	comboTable = append(comboTable, c)
}

func init() {
	w2 := func(in, f, t uint32) { addCombo(Combo{Internal: in, Format: f, Type: t, WebGL2: true}) }
	// ES 3.0 table 3.2 (sized).
	for _, c := range [][3]uint32{
		{RGBA8, RGBA, UNSIGNED_BYTE}, {RGB5_A1, RGBA, UNSIGNED_BYTE}, {RGBA4, RGBA, UNSIGNED_BYTE}, {SRGB8_ALPHA8, RGBA, UNSIGNED_BYTE},
		{RGBA8_SNORM, RGBA, BYTE}, {RGBA4, RGBA, UNSIGNED_SHORT_4_4_4_4}, {RGB5_A1, RGBA, UNSIGNED_SHORT_5_5_5_1},
		{RGB10_A2, RGBA, UNSIGNED_INT_2_10_10_10_REV}, {RGB5_A1, RGBA, UNSIGNED_INT_2_10_10_10_REV},
		{RGBA16F, RGBA, HALF_FLOAT}, {RGBA32F, RGBA, FLOAT}, {RGBA16F, RGBA, FLOAT},
		{RGBA8UI, RGBA_INTEGER, UNSIGNED_BYTE}, {RGBA8I, RGBA_INTEGER, BYTE}, {RGBA16UI, RGBA_INTEGER, UNSIGNED_SHORT},
		{RGBA16I, RGBA_INTEGER, SHORT}, {RGBA32UI, RGBA_INTEGER, UNSIGNED_INT}, {RGBA32I, RGBA_INTEGER, INT},
		{RGB10_A2UI, RGBA_INTEGER, UNSIGNED_INT_2_10_10_10_REV},
		{RGB8, RGB, UNSIGNED_BYTE}, {RGB565, RGB, UNSIGNED_BYTE}, {SRGB8, RGB, UNSIGNED_BYTE}, {RGB8_SNORM, RGB, BYTE},
		{RGB565, RGB, UNSIGNED_SHORT_5_6_5}, {R11F_G11F_B10F, RGB, UNSIGNED_INT_10F_11F_11F_REV}, {RGB9_E5, RGB, UNSIGNED_INT_5_9_9_9_REV},
		{RGB16F, RGB, HALF_FLOAT}, {R11F_G11F_B10F, RGB, HALF_FLOAT}, {RGB9_E5, RGB, HALF_FLOAT},
		{RGB32F, RGB, FLOAT}, {RGB16F, RGB, FLOAT}, {R11F_G11F_B10F, RGB, FLOAT}, {RGB9_E5, RGB, FLOAT},
		{RGB8UI, RGB_INTEGER, UNSIGNED_BYTE}, {RGB8I, RGB_INTEGER, BYTE}, {RGB16UI, RGB_INTEGER, UNSIGNED_SHORT},
		{RGB16I, RGB_INTEGER, SHORT}, {RGB32UI, RGB_INTEGER, UNSIGNED_INT}, {RGB32I, RGB_INTEGER, INT},
		{RG8, RG, UNSIGNED_BYTE}, {RG8_SNORM, RG, BYTE}, {RG16F, RG, HALF_FLOAT}, {RG32F, RG, FLOAT}, {RG16F, RG, FLOAT},
		{RG8UI, RG_INTEGER, UNSIGNED_BYTE}, {RG8I, RG_INTEGER, BYTE}, {RG16UI, RG_INTEGER, UNSIGNED_SHORT},
		{RG16I, RG_INTEGER, SHORT}, {RG32UI, RG_INTEGER, UNSIGNED_INT}, {RG32I, RG_INTEGER, INT},
		{R8, RED, UNSIGNED_BYTE}, {R8_SNORM, RED, BYTE}, {R16F, RED, HALF_FLOAT}, {R32F, RED, FLOAT}, {R16F, RED, FLOAT},
		{R8UI, RED_INTEGER, UNSIGNED_BYTE}, {R8I, RED_INTEGER, BYTE}, {R16UI, RED_INTEGER, UNSIGNED_SHORT},
		{R16I, RED_INTEGER, SHORT}, {R32UI, RED_INTEGER, UNSIGNED_INT}, {R32I, RED_INTEGER, INT},
		{DEPTH_COMPONENT16, DEPTH_COMPONENT, UNSIGNED_SHORT}, {DEPTH_COMPONENT24, DEPTH_COMPONENT, UNSIGNED_INT},
		{DEPTH_COMPONENT16, DEPTH_COMPONENT, UNSIGNED_INT}, {DEPTH_COMPONENT32F, DEPTH_COMPONENT, FLOAT},
		{DEPTH24_STENCIL8, DEPTH_STENCIL, UNSIGNED_INT_24_8}, {DEPTH32F_STENCIL8, DEPTH_STENCIL, FLOAT_32_UNSIGNED_INT_24_8_REV},
	} {
		w2(c[0], c[1], c[2])
	}
	// ES 3.0 table 3.3 (unsized) in both versions.
	both := func(in, t uint32) {
		addCombo(Combo{Internal: in, Format: in, Type: t, WebGL1: true, WebGL2: true})
	}
	both(RGBA, UNSIGNED_BYTE)
	both(RGBA, UNSIGNED_SHORT_4_4_4_4)
	both(RGBA, UNSIGNED_SHORT_5_5_5_1)
	both(RGB, UNSIGNED_BYTE)
	both(RGB, UNSIGNED_SHORT_5_6_5)
	both(LUMINANCE_ALPHA, UNSIGNED_BYTE)
	both(LUMINANCE, UNSIGNED_BYTE)
	both(ALPHA, UNSIGNED_BYTE)
	// WebGL 1 extensions.
	for _, in := range []uint32{RGBA, RGB, LUMINANCE, ALPHA, LUMINANCE_ALPHA} {
		addCombo(Combo{Internal: in, Format: in, Type: FLOAT, WebGL1: true, Need: ExtTextureFloat})
		addCombo(Combo{Internal: in, Format: in, Type: HALF_FLOAT_OES, WebGL1: true, Need: ExtTextureHalfFloat})
	}
	addCombo(Combo{Internal: SRGB_EXT, Format: SRGB_EXT, Type: UNSIGNED_BYTE, WebGL1: true, Need: ExtSRGB})
	addCombo(Combo{Internal: SRGB_ALPHA_EXT, Format: SRGB_ALPHA_EXT, Type: UNSIGNED_BYTE, WebGL1: true, Need: ExtSRGB})
	addCombo(Combo{Internal: DEPTH_COMPONENT, Format: DEPTH_COMPONENT, Type: UNSIGNED_SHORT, WebGL1: true, WebGL2: true, Need: ExtDepthTexture})
	addCombo(Combo{Internal: DEPTH_COMPONENT, Format: DEPTH_COMPONENT, Type: UNSIGNED_INT, WebGL1: true, WebGL2: true, Need: ExtDepthTexture})
	addCombo(Combo{Internal: DEPTH_STENCIL, Format: DEPTH_STENCIL, Type: UNSIGNED_INT_24_8, WebGL1: true, WebGL2: true, Need: ExtDepthTexture})
}

// CheckCombo validates a texImage (internalformat, format, type) triple for
// the context and returns the storage format. Errors: InvalidEnum for
// unknown enums, InvalidOperation for known but mismatched combinations
// or missing extensions (WebGL 2 needs no extension for the depth
// formats).
func CheckCombo(c Caps, internal, format, typ uint32) (*Format, error) {
	i, ok := comboSet[[3]uint32{internal, format, typ}]
	if !ok {
		if !knownFormat(format) || !knownType(typ) {
			return nil, InvalidEnum
		}
		return nil, InvalidOperation
	}
	cb := comboTable[i]
	if c.WebGL2 {
		if !cb.WebGL2 {
			return nil, InvalidOperation
		}
	} else {
		if !cb.WebGL1 || (cb.Need != 0 && c.Ext&cb.Need == 0) {
			return nil, InvalidOperation
		}
	}
	f := Lookup(EffectiveFormat(internal, typ))
	if f == nil {
		return nil, InvalidOperation
	}
	return f, nil
}

// CheckSubImage validates a texSubImage (format, type) against an image
// whose internalformat was given as internal: sized formats accept every
// table 3.2 pair, unsized ones only their own format (the type cannot be
// checked from the enum alone: use CheckImageSubImage).
func CheckSubImage(c Caps, internal, format, typ uint32) error {
	if formatByEnum[internal] != nil && internal < 0x10000 {
		_, err := CheckCombo(c, internal, format, typ)
		return err
	}
	if _, err := CheckCombo(c, format, format, typ); err != nil {
		return err
	}
	if format != unsizedOf(internal) {
		return InvalidOperation
	}
	return nil
}

// CheckImageSubImage validates a texSubImage (format, type) against an
// existing image: sized internal formats accept every table 3.2 pair,
// unsized ones (img.Internal as the script passed it) only their own
// format with a type mapping to the image's storage format (WebGL 1:
// changing UNSIGNED_BYTE to UNSIGNED_SHORT_4_4_4_4 is INVALID_OPERATION).
func CheckImageSubImage(c Caps, img *Image, format, typ uint32) error {
	if img == nil {
		return InvalidOperation
	}
	internal := img.Internal
	if formatByEnum[internal] != nil && internal < 0x10000 {
		_, err := CheckCombo(c, internal, format, typ)
		return err
	}
	f, err := CheckCombo(c, format, format, typ)
	if err != nil {
		return err
	}
	if format != unsizedOf(internal) || f != img.Fmt {
		return InvalidOperation
	}
	return nil
}

func unsizedOf(internal uint32) uint32 {
	switch internal {
	case L8, L16F, L32F:
		return LUMINANCE
	case A8, A16F, A32F:
		return ALPHA
	case LA8, LA16F, LA32F:
		return LUMINANCE_ALPHA
	}
	return internal
}

func knownFormat(f uint32) bool {
	switch f {
	case DEPTH_COMPONENT, RED, ALPHA, RGB, RGBA, LUMINANCE, LUMINANCE_ALPHA, RG, RG_INTEGER, RED_INTEGER,
		RGB_INTEGER, RGBA_INTEGER, DEPTH_STENCIL, SRGB_EXT, SRGB_ALPHA_EXT:
		return true
	}
	return false
}

func knownType(t uint32) bool {
	switch t {
	case BYTE, UNSIGNED_BYTE, SHORT, UNSIGNED_SHORT, INT, UNSIGNED_INT, FLOAT, HALF_FLOAT, HALF_FLOAT_OES,
		UNSIGNED_SHORT_4_4_4_4, UNSIGNED_SHORT_5_5_5_1, UNSIGNED_SHORT_5_6_5, UNSIGNED_INT_2_10_10_10_REV,
		UNSIGNED_INT_24_8, UNSIGNED_INT_10F_11F_11F_REV, UNSIGNED_INT_5_9_9_9_REV, FLOAT_32_UNSIGNED_INT_24_8_REV:
		return true
	}
	return false
}
