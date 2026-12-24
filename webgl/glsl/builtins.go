package glsl

import (
	"strings"

	"browser/webgl/sir"
)

// builtinFn is one overload of a built-in function.
type builtinFn struct {
	name   string
	ret    Type
	params []Type
	out    []bool
	ver    int    // 0 both, 100 or 300 only
	stage  int    // -1 both, 0 vertex only, 1 fragment only
	ext    string // required GLSL extension (ES 1.00)
	tex    bool   // texture function (never constant, not allowed in global initializers)
	deriv  bool   // derivative (fragment, never constant)
	// texture details
	tk     sir.TexKind
	proj   bool
	offset bool
	bias   bool
	mang   string
}

func (b *builtinFn) mangled() string {
	if b.mang == "" {
		var s strings.Builder
		s.WriteString(b.name + "(")
		for _, p := range b.params {
			s.WriteString(p.mangle() + ";")
		}
		b.mang = s.String()
	}
	return b.mang
}

var builtinTable map[string][]*builtinFn
var builtinNames map[string]bool

type bctx struct {
	ver   int
	stage int
	ext   string
}

func init() {
	builtinTable = map[string][]*builtinFn{}
	builtinNames = map[string]bool{}
	all := bctx{0, -1, ""}
	es3 := bctx{300, -1, ""}
	add := func(c bctx, name string, ret Type, params ...Type) *builtinFn {
		b := &builtinFn{name: name, ret: ret, params: params, out: make([]bool, len(params)), ver: c.ver, stage: c.stage, ext: c.ext}
		builtinTable[name] = append(builtinTable[name], b)
		builtinNames[name] = true
		return b
	}
	gen := func(b baseType, n int) Type { return vecType(b, n) }
	F := tyFloat
	// Angle and trigonometry, exponential.
	for n := 1; n <= 4; n++ {
		g := gen(tFloat, n)
		for _, name := range []string{"radians", "degrees", "sin", "cos", "tan", "asin", "acos", "exp", "log", "exp2", "log2", "sqrt", "inversesqrt",
			"abs", "sign", "floor", "ceil", "fract", "normalize"} {
			add(all, name, g, g)
		}
		add(all, "atan", g, g, g)
		add(all, "atan", g, g)
		add(all, "pow", g, g, g)
		add(all, "mod", g, g, g)
		add(all, "min", g, g, g)
		add(all, "max", g, g, g)
		add(all, "clamp", g, g, g, g)
		add(all, "mix", g, g, g, g)
		add(all, "step", g, g, g)
		add(all, "smoothstep", g, g, g, g)
		add(all, "length", F, g)
		add(all, "distance", F, g, g)
		add(all, "dot", F, g, g)
		add(all, "faceforward", g, g, g, g)
		add(all, "reflect", g, g, g)
		add(all, "refract", g, g, g, F)
		if n > 1 {
			add(all, "mod", g, g, F)
			add(all, "min", g, g, F)
			add(all, "max", g, g, F)
			add(all, "clamp", g, g, F, F)
			add(all, "mix", g, g, g, F)
			add(all, "step", g, F, g)
			add(all, "smoothstep", g, F, F, g)
		}
		for _, name := range []string{"sinh", "cosh", "tanh", "asinh", "acosh", "atanh", "trunc", "round", "roundEven"} {
			add(es3, name, g, g)
		}
		m := add(es3, "modf", g, g, g)
		m.out[1] = true
		add(es3, "isnan", gen(tBool, n), g)
		add(es3, "isinf", gen(tBool, n), g)
		add(es3, "floatBitsToInt", gen(tInt, n), g)
		add(es3, "floatBitsToUint", gen(tUint, n), g)
		add(es3, "intBitsToFloat", g, gen(tInt, n))
		add(es3, "uintBitsToFloat", g, gen(tUint, n))
		add(es3, "mix", g, g, g, gen(tBool, n))
		for _, ib := range []baseType{tInt, tUint} {
			gi := gen(ib, n)
			si := scalarOf(ib)
			if ib == tInt {
				add(es3, "abs", gi, gi)
				add(es3, "sign", gi, gi)
			}
			add(es3, "min", gi, gi, gi)
			add(es3, "max", gi, gi, gi)
			add(es3, "clamp", gi, gi, gi, gi)
			if n > 1 {
				add(es3, "min", gi, gi, si)
				add(es3, "max", gi, gi, si)
				add(es3, "clamp", gi, gi, si, si)
			}
		}
		fs := bctx{0, 1, "GL_OES_standard_derivatives"}
		for _, name := range []string{"dFdx", "dFdy", "fwidth"} {
			b := add(fs, name, g, g)
			b.ver = 100
			b.deriv = true
			b = add(bctx{300, 1, ""}, name, g, g)
			b.deriv = true
		}
	}
	add(all, "cross", gen(tFloat, 3), gen(tFloat, 3), gen(tFloat, 3))
	// Packing.
	v2 := gen(tFloat, 2)
	for _, nm := range []string{"Snorm2x16", "Unorm2x16", "Half2x16"} {
		add(es3, "pack"+nm, tyUint, v2)
		add(es3, "unpack"+nm, v2, tyUint)
	}
	// Matrices.
	for c := 2; c <= 4; c++ {
		for r := 2; r <= 4; r++ {
			m := matType(c, r)
			if c == r {
				add(all, "matrixCompMult", m, m, m)
				add(es3, "determinant", F, m)
				add(es3, "inverse", m, m)
			} else {
				add(es3, "matrixCompMult", m, m, m)
			}
			add(es3, "outerProduct", m, gen(tFloat, r), gen(tFloat, c))
			add(es3, "transpose", matType(r, c), m)
		}
	}
	// Vector relational.
	for n := 2; n <= 4; n++ {
		bv := gen(tBool, n)
		for _, b := range []baseType{tFloat, tInt, tUint} {
			c := all
			if b == tUint {
				c = es3
			}
			v := gen(b, n)
			for _, name := range []string{"lessThan", "lessThanEqual", "greaterThan", "greaterThanEqual", "equal", "notEqual"} {
				add(c, name, bv, v, v)
			}
		}
		add(all, "equal", bv, bv, bv)
		add(all, "notEqual", bv, bv, bv)
		add(all, "any", tyBool, bv)
		add(all, "all", tyBool, bv)
		add(all, "not", bv, bv)
	}
	addTextureBuiltins(add)
}

func addTextureBuiltins(add func(c bctx, name string, ret Type, params ...Type) *builtinFn) {
	v2, v3, v4 := vecType(tFloat, 2), vecType(tFloat, 3), vecType(tFloat, 4)
	iv2, iv3 := vecType(tInt, 2), vecType(tInt, 3)
	F, I := tyFloat, tyInt
	s2, sc := scalarOf(tSampler2D), scalarOf(tSamplerCube)
	tex := func(c bctx, name string, kind sir.TexKind, proj bool, ret Type, params ...Type) *builtinFn {
		b := add(c, name, ret, params...)
		b.tex = true
		b.tk = kind
		b.proj = proj
		return b
	}
	// ES 1.00.
	e1 := bctx{100, -1, ""}
	e1f := bctx{100, 1, ""}
	e1v := bctx{100, 0, ""}
	tex(e1, "texture2D", sir.TexSample, false, v4, s2, v2)
	tex(e1f, "texture2D", sir.TexSampleBias, false, v4, s2, v2, F).bias = true
	tex(e1, "texture2DProj", sir.TexSample, true, v4, s2, v3)
	tex(e1, "texture2DProj", sir.TexSample, true, v4, s2, v4)
	tex(e1f, "texture2DProj", sir.TexSampleBias, true, v4, s2, v3, F).bias = true
	tex(e1f, "texture2DProj", sir.TexSampleBias, true, v4, s2, v4, F).bias = true
	tex(e1, "textureCube", sir.TexSample, false, v4, sc, v3)
	tex(e1f, "textureCube", sir.TexSampleBias, false, v4, sc, v3, F).bias = true
	tex(e1v, "texture2DLod", sir.TexSampleLod, false, v4, s2, v2, F)
	tex(e1v, "texture2DProjLod", sir.TexSampleLod, true, v4, s2, v3, F)
	tex(e1v, "texture2DProjLod", sir.TexSampleLod, true, v4, s2, v4, F)
	tex(e1v, "textureCubeLod", sir.TexSampleLod, false, v4, sc, v3, F)
	lod := bctx{100, 1, "GL_EXT_shader_texture_lod"}
	tex(lod, "texture2DLodEXT", sir.TexSampleLod, false, v4, s2, v2, F)
	tex(lod, "texture2DProjLodEXT", sir.TexSampleLod, true, v4, s2, v3, F)
	tex(lod, "texture2DProjLodEXT", sir.TexSampleLod, true, v4, s2, v4, F)
	tex(lod, "textureCubeLodEXT", sir.TexSampleLod, false, v4, sc, v3, F)
	tex(lod, "texture2DGradEXT", sir.TexSampleGrad, false, v4, s2, v2, v2, v2)
	tex(lod, "texture2DProjGradEXT", sir.TexSampleGrad, true, v4, s2, v3, v2, v2)
	tex(lod, "texture2DProjGradEXT", sir.TexSampleGrad, true, v4, s2, v4, v2, v2)
	tex(lod, "textureCubeGradEXT", sir.TexSampleGrad, false, v4, sc, v3, v3, v3)

	// ES 3.00.
	e3 := bctx{300, -1, ""}
	e3f := bctx{300, 1, ""}
	type gs struct {
		samp  baseType
		res   Type
		coord Type // texture() coordinate
		dim   int  // 2, 3, 6 cube, 7 array
	}
	var gsam []gs
	for _, r := range []baseType{tFloat, tInt, tUint} {
		v4r := vecType(r, 4)
		pick := func(f, i, u baseType) baseType {
			switch r {
			case tInt:
				return i
			case tUint:
				return u
			}
			return f
		}
		gsam = append(gsam,
			gs{pick(tSampler2D, tISampler2D, tUSampler2D), v4r, v2, 2},
			gs{pick(tSampler3D, tISampler3D, tUSampler3D), v4r, v3, 3},
			gs{pick(tSamplerCube, tISamplerCube, tUSamplerCube), v4r, v3, 6},
			gs{pick(tSampler2DArray, tISampler2DArray, tUSampler2DArray), v4r, v3, 7},
		)
	}
	for _, g := range gsam {
		S := scalarOf(g.samp)
		sizeT := iv2
		if g.dim == 3 || g.dim == 7 {
			sizeT = iv3
		}
		tex(e3, "textureSize", sir.TexSize, false, sizeT, S, I)
		tex(e3, "texture", sir.TexSample, false, g.res, S, g.coord)
		tex(e3f, "texture", sir.TexSampleBias, false, g.res, S, g.coord, F).bias = true
		tex(e3, "textureLod", sir.TexSampleLod, false, g.res, S, g.coord, F)
		var off Type
		var grad Type
		switch g.dim {
		case 2:
			off, grad = iv2, v2
		case 3:
			off, grad = iv3, v3
		case 6:
			grad = v3
		case 7:
			off, grad = iv2, v2
		}
		tex(e3, "textureGrad", sir.TexSampleGrad, false, g.res, S, g.coord, grad, grad)
		if g.dim != 6 {
			tex(e3, "textureOffset", sir.TexSample, false, g.res, S, g.coord, off).offset = true
			b := tex(e3f, "textureOffset", sir.TexSampleBias, false, g.res, S, g.coord, off, F)
			b.offset, b.bias = true, true
			tex(e3, "textureLodOffset", sir.TexSampleLod, false, g.res, S, g.coord, F, off).offset = true
			tex(e3, "textureGradOffset", sir.TexSampleGrad, false, g.res, S, g.coord, grad, grad, off).offset = true
			ic := iv2
			if g.dim != 2 {
				ic = iv3
			}
			tex(e3, "texelFetch", sir.TexFetch, false, g.res, S, ic, I)
			tex(e3, "texelFetchOffset", sir.TexFetch, false, g.res, S, ic, I, off).offset = true
		}
		if g.dim == 2 || g.dim == 3 {
			pcs := []Type{v4}
			if g.dim == 2 {
				pcs = []Type{v3, v4}
			}
			for _, pc := range pcs {
				tex(e3, "textureProj", sir.TexSample, true, g.res, S, pc)
				tex(e3f, "textureProj", sir.TexSampleBias, true, g.res, S, pc, F).bias = true
				tex(e3, "textureProjLod", sir.TexSampleLod, true, g.res, S, pc, F)
				tex(e3, "textureProjGrad", sir.TexSampleGrad, true, g.res, S, pc, grad, grad)
				tex(e3, "textureProjOffset", sir.TexSample, true, g.res, S, pc, off).offset = true
				b := tex(e3f, "textureProjOffset", sir.TexSampleBias, true, g.res, S, pc, off, F)
				b.offset, b.bias = true, true
				tex(e3, "textureProjLodOffset", sir.TexSampleLod, true, g.res, S, pc, F, off).offset = true
				tex(e3, "textureProjGradOffset", sir.TexSampleGrad, true, g.res, S, pc, grad, grad, off).offset = true
			}
		}
	}
	// Shadow samplers.
	s2s, scs, sas := scalarOf(tSampler2DShadow), scalarOf(tSamplerCubeShadow), scalarOf(tSampler2DArrayShadow)
	tex(e3, "textureSize", sir.TexSize, false, iv2, s2s, I)
	tex(e3, "textureSize", sir.TexSize, false, iv2, scs, I)
	tex(e3, "textureSize", sir.TexSize, false, iv3, sas, I)
	tex(e3, "texture", sir.TexSample, false, F, s2s, v3)
	tex(e3f, "texture", sir.TexSampleBias, false, F, s2s, v3, F).bias = true
	tex(e3, "texture", sir.TexSample, false, F, scs, v4)
	tex(e3f, "texture", sir.TexSampleBias, false, F, scs, v4, F).bias = true
	tex(e3, "texture", sir.TexSample, false, F, sas, v4)
	tex(e3, "textureProj", sir.TexSample, true, F, s2s, v4)
	tex(e3f, "textureProj", sir.TexSampleBias, true, F, s2s, v4, F).bias = true
	tex(e3, "textureLod", sir.TexSampleLod, false, F, s2s, v3, F)
	tex(e3, "textureOffset", sir.TexSample, false, F, s2s, v3, iv2).offset = true
	b := tex(e3f, "textureOffset", sir.TexSampleBias, false, F, s2s, v3, iv2, F)
	b.offset, b.bias = true, true
	tex(e3, "textureProjOffset", sir.TexSample, true, F, s2s, v4, iv2).offset = true
	b = tex(e3f, "textureProjOffset", sir.TexSampleBias, true, F, s2s, v4, iv2, F)
	b.offset, b.bias = true, true
	tex(e3, "textureLodOffset", sir.TexSampleLod, false, F, s2s, v3, F, iv2).offset = true
	tex(e3, "textureProjLod", sir.TexSampleLod, true, F, s2s, v4, F)
	tex(e3, "textureProjLodOffset", sir.TexSampleLod, true, F, s2s, v4, F, iv2).offset = true
	tex(e3, "textureGrad", sir.TexSampleGrad, false, F, s2s, v3, v2, v2)
	tex(e3, "textureGrad", sir.TexSampleGrad, false, F, scs, v4, v3, v3)
	tex(e3, "textureGrad", sir.TexSampleGrad, false, F, sas, v4, v2, v2)
	tex(e3, "textureGradOffset", sir.TexSampleGrad, false, F, s2s, v3, v2, v2, iv2).offset = true
	tex(e3, "textureGradOffset", sir.TexSampleGrad, false, F, sas, v4, v2, v2, iv2).offset = true
	tex(e3, "textureProjGrad", sir.TexSampleGrad, true, F, s2s, v4, v2, v2)
	tex(e3, "textureProjGradOffset", sir.TexSampleGrad, true, F, s2s, v4, v2, v2, iv2).offset = true
}

// lookupBuiltinFn returns the built-in overloads with this name available
// in the current version and stage (extension gating is checked at the
// call).
func (c *checker) lookupBuiltinFn(name string) []*builtinFn {
	var out []*builtinFn
	for _, b := range builtinTable[name] {
		if b.ver != 0 && b.ver != c.version {
			continue
		}
		if b.stage >= 0 && b.stage != int(c.stage) {
			continue
		}
		out = append(out, b)
	}
	return out
}

// ---- built-in variables ----

// builtin constant ids
const (
	bcNone = iota
	bcDepthRange
)

func (c *checker) addBuiltinVar(name string, t Type, prec precision, st storageQual, b sir.Builtin) *variable {
	v := &variable{name: name, t: t, prec: prec, storage: st, builtin: b, location: -1, global: true}
	c.nextID++
	v.id = c.nextID
	c.builtin.syms[name] = &symbol{v: v}
	c.u.builtinVars[name] = v
	return v
}

func (c *checker) addBuiltinConst(name string, val int) {
	v := c.addBuiltinVar(name, tyInt, precMedium, sqBuiltinConst, sir.NotBuiltin)
	v.cv = []uint32{uint32(int32(val))}
}

func (c *checker) setupBuiltins() {
	l := c.lim
	v4, v2 := vecType(tFloat, 4), vecType(tFloat, 2)
	// default precisions
	p := c.builtin.prec
	if c.stage == stVertex {
		p[tFloat] = precHigh
		p[tInt] = precHigh
	} else {
		p[tInt] = precMedium
	}
	p[tSampler2D] = precLow
	p[tSamplerCube] = precLow

	maxDB := 1
	if c.version == 300 || c.opts.Extensions["WEBGL_draw_buffers"] {
		maxDB = l.MaxDrawBuffers
	}
	c.addBuiltinConst("gl_MaxVertexAttribs", l.MaxVertexAttribs)
	c.addBuiltinConst("gl_MaxVertexUniformVectors", l.MaxVertexUniformVectors)
	c.addBuiltinConst("gl_MaxVertexTextureImageUnits", l.MaxVertexTextureImageUnits)
	c.addBuiltinConst("gl_MaxCombinedTextureImageUnits", l.MaxCombinedTextureImageUnits)
	c.addBuiltinConst("gl_MaxTextureImageUnits", l.MaxTextureImageUnits)
	c.addBuiltinConst("gl_MaxFragmentUniformVectors", l.MaxFragmentUniformVectors)
	c.addBuiltinConst("gl_MaxDrawBuffers", maxDB)
	if c.version == 100 {
		c.addBuiltinConst("gl_MaxVaryingVectors", l.MaxVaryingVectors)
	} else {
		c.addBuiltinConst("gl_MaxVertexOutputVectors", l.MaxVertexOutputComponents/4)
		c.addBuiltinConst("gl_MaxFragmentInputVectors", l.MaxFragmentInputComponents/4)
		c.addBuiltinConst("gl_MinProgramTexelOffset", l.MinProgramTexelOffset)
		c.addBuiltinConst("gl_MaxProgramTexelOffset", l.MaxProgramTexelOffset)
	}
	// gl_DepthRange
	dr := &structType{name: "gl_DepthRangeParameters", depth: 1, id: -1}
	for _, n := range []string{"near", "far", "diff"} {
		dr.fields = append(dr.fields, field{name: n, t: tyFloat, prec: precHigh})
	}
	c.builtin.syms["gl_DepthRangeParameters"] = &symbol{st: dr}
	c.addBuiltinVar("gl_DepthRange", Type{base: tStruct, rows: 1, cols: 1, st: dr}, precHigh, sqBuiltinUniform, sir.NotBuiltin)

	if c.stage == stVertex {
		c.addBuiltinVar("gl_Position", v4, precHigh, sqBuiltinOut, sir.Position)
		c.addBuiltinVar("gl_PointSize", tyFloat, precMedium, sqBuiltinOut, sir.PointSize)
		if c.version == 300 {
			c.addBuiltinVar("gl_VertexID", tyInt, precHigh, sqBuiltinIn, sir.VertexID)
			c.addBuiltinVar("gl_InstanceID", tyInt, precHigh, sqBuiltinIn, sir.InstanceID)
		}
		return
	}
	c.addBuiltinVar("gl_FragCoord", v4, precMedium, sqBuiltinIn, sir.FragCoord)
	c.addBuiltinVar("gl_FrontFacing", tyBool, precNone, sqBuiltinIn, sir.FrontFacing)
	c.addBuiltinVar("gl_PointCoord", v2, precMedium, sqBuiltinIn, sir.PointCoord)
	if c.version == 100 {
		c.addBuiltinVar("gl_FragColor", v4, precMedium, sqBuiltinOut, sir.FragColor)
		fd := v4
		fd.arr = maxDB
		c.addBuiltinVar("gl_FragData", fd, precMedium, sqBuiltinOut, sir.FragData)
		if c.opts.Extensions["EXT_frag_depth"] {
			c.addBuiltinVar("gl_FragDepthEXT", tyFloat, precHigh, sqBuiltinOut, sir.FragDepth)
		}
	} else {
		c.addBuiltinVar("gl_FragDepth", tyFloat, precHigh, sqBuiltinOut, sir.FragDepth)
	}
}
