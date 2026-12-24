package glslgen

import (
	"fmt"
	"math"
	"strconv"

	"browser/webgl/sir"
)

// tinfo describes a basic interface type.
type tinfo struct {
	name       string
	base       byte // 'f' float, 'i' int, 'u' uint, 'b' bool
	cols, rows int  // vectors and scalars: cols 1
}

func (t tinfo) comps() int { return t.cols * t.rows }

var typeInfo = map[sir.Type]tinfo{
	sir.TFloat: {"float", 'f', 1, 1}, sir.TVec2: {"vec2", 'f', 1, 2}, sir.TVec3: {"vec3", 'f', 1, 3}, sir.TVec4: {"vec4", 'f', 1, 4},
	sir.TInt: {"int", 'i', 1, 1}, sir.TIVec2: {"ivec2", 'i', 1, 2}, sir.TIVec3: {"ivec3", 'i', 1, 3}, sir.TIVec4: {"ivec4", 'i', 1, 4},
	sir.TUint: {"uint", 'u', 1, 1}, sir.TUVec2: {"uvec2", 'u', 1, 2}, sir.TUVec3: {"uvec3", 'u', 1, 3}, sir.TUVec4: {"uvec4", 'u', 1, 4},
	sir.TBool: {"bool", 'b', 1, 1}, sir.TBVec2: {"bvec2", 'b', 1, 2}, sir.TBVec3: {"bvec3", 'b', 1, 3}, sir.TBVec4: {"bvec4", 'b', 1, 4},
	sir.TMat2: {"mat2", 'f', 2, 2}, sir.TMat3: {"mat3", 'f', 3, 3}, sir.TMat4: {"mat4", 'f', 4, 4},
	sir.TMat2x3: {"mat2x3", 'f', 2, 3}, sir.TMat2x4: {"mat2x4", 'f', 2, 4},
	sir.TMat3x2: {"mat3x2", 'f', 3, 2}, sir.TMat3x4: {"mat3x4", 'f', 3, 4},
	sir.TMat4x2: {"mat4x2", 'f', 4, 2}, sir.TMat4x3: {"mat4x3", 'f', 4, 3},
}

// sinfo describes a sampler type.
type sinfo struct {
	name   string
	dims   int  // coordinates (without the shadow reference)
	grad   int  // gradient components
	size   int  // textureSize components
	offDim int  // texel offset components (0: offsets not allowed)
	kind   byte // result: 'f', 'i', 'u'
	shadow bool
	cube   bool
	array  bool
}

var samplerInfo = map[sir.Type]sinfo{
	sir.TSampler2D:            {name: "sampler2D", dims: 2, grad: 2, size: 2, offDim: 2, kind: 'f'},
	sir.TSampler3D:            {name: "sampler3D", dims: 3, grad: 3, size: 3, offDim: 3, kind: 'f'},
	sir.TSamplerCube:          {name: "samplerCube", dims: 3, grad: 3, size: 2, kind: 'f', cube: true},
	sir.TSampler2DShadow:      {name: "sampler2DShadow", dims: 2, grad: 2, size: 2, offDim: 2, kind: 'f', shadow: true},
	sir.TSamplerCubeShadow:    {name: "samplerCubeShadow", dims: 3, grad: 3, size: 2, kind: 'f', shadow: true, cube: true},
	sir.TSampler2DArray:       {name: "sampler2DArray", dims: 3, grad: 2, size: 3, offDim: 2, kind: 'f', array: true},
	sir.TSampler2DArrayShadow: {name: "sampler2DArrayShadow", dims: 3, grad: 2, size: 3, offDim: 2, kind: 'f', shadow: true, array: true},
	sir.TISampler2D:           {name: "isampler2D", dims: 2, grad: 2, size: 2, offDim: 2, kind: 'i'},
	sir.TISampler3D:           {name: "isampler3D", dims: 3, grad: 3, size: 3, offDim: 3, kind: 'i'},
	sir.TISamplerCube:         {name: "isamplerCube", dims: 3, grad: 3, size: 2, kind: 'i', cube: true},
	sir.TISampler2DArray:      {name: "isampler2DArray", dims: 3, grad: 2, size: 3, offDim: 2, kind: 'i', array: true},
	sir.TUSampler2D:           {name: "usampler2D", dims: 2, grad: 2, size: 2, offDim: 2, kind: 'u'},
	sir.TUSampler3D:           {name: "usampler3D", dims: 3, grad: 3, size: 3, offDim: 3, kind: 'u'},
	sir.TUSamplerCube:         {name: "usamplerCube", dims: 3, grad: 3, size: 2, kind: 'u', cube: true},
	sir.TUSampler2DArray:      {name: "usampler2DArray", dims: 3, grad: 2, size: 3, offDim: 2, kind: 'u', array: true},
}

// checkVar validates an interface variable: known type, register count,
// register file matching the base type.
func checkVar(v *sir.Var) (tinfo, error) {
	ti, ok := typeInfo[v.Type]
	if !ok {
		return ti, fmt.Errorf("%w: interface variable %q: type %d", ErrInvalid, v.Name, v.Type)
	}
	if v.Array < 0 || v.Array > maxArray {
		return ti, fmt.Errorf("%w: interface variable %q: array size %d", ErrInvalid, v.Name, v.Array)
	}
	if ti.comps()*max(v.Array, 1) != len(v.Regs) {
		return ti, fmt.Errorf("%w: interface variable %q: %d registers for %s[%d]", ErrInvalid, v.Name, len(v.Regs), ti.name, v.Array)
	}
	if (ti.base == 'f') != (v.File == sir.FileF) {
		return ti, fmt.Errorf("%w: interface variable %q: register file", ErrInvalid, v.Name)
	}
	return ti, nil
}

var swz = [4]string{".x", ".y", ".z", ".w"}

// access returns the GLSL expression of scalar component k of an
// interface variable name of type ti (array elements, then matrix
// columns, then components).
func access(name string, ti tinfo, array bool, k int) string {
	n := ti.comps()
	s := name
	if array {
		s += "[" + itoa(k/n) + "]"
	}
	c := k % n
	switch {
	case ti.cols > 1:
		s += "[" + itoa(c/ti.rows) + "]" + swz[c%ti.rows]
	case ti.rows > 1:
		s += swz[c]
	}
	return s
}

func itoa(i int) string { return strconv.Itoa(i) }

// fconst prints a float32 constant so that it parses back to the same
// bits; NaN, infinities and denormals go through uintBitsToFloat.
func fconst(bits uint32) string {
	exp := bits >> 23 & 0xFF
	man := bits & 0x7FFFFF
	if exp == 0xFF || (exp == 0 && man != 0) {
		return "uintBitsToFloat(" + uconst(bits) + ")"
	}
	f := math.Float32frombits(bits)
	s := strconv.FormatFloat(float64(f), 'e', -1, 32)
	// s is like "1.5e+00" or "-2e-07": make sure it has a fraction.
	mant, ex := s, ""
	for i := 0; i < len(s); i++ {
		if s[i] == 'e' {
			mant, ex = s[:i], s[i:]
			break
		}
	}
	hasDot := false
	for i := 0; i < len(mant); i++ {
		if mant[i] == '.' {
			hasDot = true
		}
	}
	if !hasDot {
		mant += ".0"
	}
	if ex == "e+00" {
		ex = ""
	}
	return mant + ex
}

// iconst prints an int32 constant.
func iconst(v int32) string {
	if v == math.MinInt32 {
		return "int(0x80000000u)"
	}
	return strconv.Itoa(int(v))
}

func uconst(v uint32) string { return "0x" + strconv.FormatUint(uint64(v), 16) + "u" }
