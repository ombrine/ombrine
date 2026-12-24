package glsl

import (
	"strconv"
	"strings"

	"browser/webgl/sir"
)

type baseType uint8

const (
	tVoid baseType = iota
	tFloat
	tInt
	tUint
	tBool
	tSampler2D
	tSampler3D
	tSamplerCube
	tSampler2DShadow
	tSamplerCubeShadow
	tSampler2DArray
	tSampler2DArrayShadow
	tISampler2D
	tISampler3D
	tISamplerCube
	tISampler2DArray
	tUSampler2D
	tUSampler3D
	tUSamplerCube
	tUSampler2DArray
	tStruct
	tBlock // uniform block instance (interface block)
)

func (b baseType) isSampler() bool { return b >= tSampler2D && b <= tUSampler2DArray }

var samplerTypeNames = map[baseType]string{
	tSampler2D: "sampler2D", tSampler3D: "sampler3D", tSamplerCube: "samplerCube",
	tSampler2DShadow: "sampler2DShadow", tSamplerCubeShadow: "samplerCubeShadow",
	tSampler2DArray: "sampler2DArray", tSampler2DArrayShadow: "sampler2DArrayShadow",
	tISampler2D: "isampler2D", tISampler3D: "isampler3D", tISamplerCube: "isamplerCube", tISampler2DArray: "isampler2DArray",
	tUSampler2D: "usampler2D", tUSampler3D: "usampler3D", tUSamplerCube: "usamplerCube", tUSampler2DArray: "usampler2DArray",
}

// samplerInfo returns the texture dimension class and result kind of a
// sampler: dim 2 (2D), 3 (3D), 6 (cube), 7 (2D array); res tFloat/tInt/tUint;
// shadow.
func samplerInfo(b baseType) (dim int, res baseType, shadow bool) {
	switch b {
	case tSampler2D:
		return 2, tFloat, false
	case tSampler3D:
		return 3, tFloat, false
	case tSamplerCube:
		return 6, tFloat, false
	case tSampler2DShadow:
		return 2, tFloat, true
	case tSamplerCubeShadow:
		return 6, tFloat, true
	case tSampler2DArray:
		return 7, tFloat, false
	case tSampler2DArrayShadow:
		return 7, tFloat, true
	case tISampler2D:
		return 2, tInt, false
	case tISampler3D:
		return 3, tInt, false
	case tISamplerCube:
		return 6, tInt, false
	case tISampler2DArray:
		return 7, tInt, false
	case tUSampler2D:
		return 2, tUint, false
	case tUSampler3D:
		return 3, tUint, false
	case tUSamplerCube:
		return 6, tUint, false
	case tUSampler2DArray:
		return 7, tUint, false
	}
	return 0, tVoid, false
}

type precision uint8

const (
	precNone precision = iota
	precLow
	precMedium
	precHigh
)

func (p precision) String() string {
	return [...]string{"", "lowp", "mediump", "highp"}[p]
}

// structType is a user-defined structure.
type structType struct {
	name   string
	fields []field
	id     int
	depth  int // nesting level: 1 for a struct without struct members
	pos    pos
}

type field struct {
	name string
	t    Type
	prec precision
	// block members only
	rowMajor  bool
	layoutSet bool
}

// Type is a GLSL type.
type Type struct {
	base baseType
	rows uint8 // vector size, or matrix rows; 1 for scalars
	cols uint8 // matrix columns; 1 for non-matrices
	arr  int   // array size; 0 not an array; -1 unsized (transient)
	st   *structType
	blk  *ifaceBlock
}

var (
	tyVoid  = Type{base: tVoid, rows: 1, cols: 1}
	tyFloat = Type{base: tFloat, rows: 1, cols: 1}
	tyInt   = Type{base: tInt, rows: 1, cols: 1}
	tyUint  = Type{base: tUint, rows: 1, cols: 1}
	tyBool  = Type{base: tBool, rows: 1, cols: 1}
)

func vecType(b baseType, n int) Type { return Type{base: b, rows: uint8(n), cols: 1} }
func matType(c, r int) Type          { return Type{base: tFloat, rows: uint8(r), cols: uint8(c)} }
func scalarOf(b baseType) Type       { return Type{base: b, rows: 1, cols: 1} }
func (t Type) isArray() bool         { return t.arr != 0 }
func (t Type) elem() Type            { t.arr = 0; return t }
func (t Type) isScalar() bool {
	return t.arr == 0 && t.st == nil && t.base <= tBool && t.base != tVoid && t.rows == 1 && t.cols == 1
}
func (t Type) isVector() bool {
	return t.arr == 0 && t.base <= tBool && t.base != tVoid && t.rows > 1 && t.cols == 1
}
func (t Type) isMatrix() bool   { return t.arr == 0 && t.cols > 1 }
func (t Type) isNumeric() bool  { return t.base == tFloat || t.base == tInt || t.base == tUint }
func (t Type) isBasic() bool    { return t.base >= tFloat && t.base <= tBool } // scalar, vector or matrix (maybe array)
func (t Type) isSampler() bool  { return t.base.isSampler() }
func (t Type) isStruct() bool   { return t.base == tStruct }
func (t Type) components() int  { return int(t.rows) * int(t.cols) } // of one element
func (t Type) scalarType() Type { return scalarOf(t.base) }
func (t Type) column() Type     { return vecType(t.base, int(t.rows)) }
func (t Type) isIntegral() bool { return t.base == tInt || t.base == tUint }
func (t Type) isVoid() bool     { return t.base == tVoid && t.arr == 0 }

func (t Type) equal(u Type) bool {
	return t.base == u.base && t.rows == u.rows && t.cols == u.cols && t.arr == u.arr && t.st == u.st && t.blk == u.blk
}

// containsSampler reports whether the type is or contains a sampler.
func (t Type) containsSampler() bool {
	if t.base.isSampler() {
		return true
	}
	if t.st != nil {
		for _, f := range t.st.fields {
			if f.t.containsSampler() {
				return true
			}
		}
	}
	return false
}

func (t Type) containsArray() bool {
	if t.arr != 0 {
		return true
	}
	if t.st != nil {
		for _, f := range t.st.fields {
			if f.t.containsArray() {
				return true
			}
		}
	}
	return false
}

func (t Type) containsStruct() bool {
	if t.st != nil {
		return true
	}
	return false
}

func (t Type) containsBool() bool {
	if t.base == tBool {
		return true
	}
	if t.st != nil {
		for _, f := range t.st.fields {
			if f.t.containsBool() {
				return true
			}
		}
	}
	return false
}

func (t Type) containsIntegral() bool {
	if t.base == tInt || t.base == tUint {
		return true
	}
	if t.st != nil {
		for _, f := range t.st.fields {
			if f.t.containsIntegral() {
				return true
			}
		}
	}
	return false
}

func (t Type) containsFloat() bool {
	if t.base == tFloat {
		return true
	}
	if t.st != nil {
		for _, f := range t.st.fields {
			if f.t.containsFloat() {
				return true
			}
		}
	}
	return false
}

// scalars returns the number of scalar leaves (struct depth is bounded by
// MaxStructNesting, array sizes by MaxVariableScalars checks).
func (t Type) scalars() int {
	n := 0
	if t.st != nil {
		for _, f := range t.st.fields {
			n += f.t.scalars()
			if n > 1<<30 {
				return 1 << 30
			}
		}
	} else if t.base != tVoid {
		n = t.components()
	}
	if t.arr > 0 {
		if n > 0 && t.arr > (1<<30)/n {
			return 1 << 30
		}
		n *= t.arr
	}
	return n
}

func (t Type) String() string {
	var s string
	switch {
	case t.st != nil:
		s = t.st.name
		if s == "" {
			s = "<anonymous struct>"
		}
	case t.blk != nil:
		s = t.blk.name
	case t.base == tVoid:
		s = "void"
	case t.base.isSampler():
		s = samplerTypeNames[t.base]
	case t.cols > 1:
		if t.cols == t.rows {
			s = "mat" + strconv.Itoa(int(t.cols))
		} else {
			s = "mat" + strconv.Itoa(int(t.cols)) + "x" + strconv.Itoa(int(t.rows))
		}
	case t.rows > 1:
		s = [...]string{"", "vec", "ivec", "uvec", "bvec"}[t.base] + strconv.Itoa(int(t.rows))
	default:
		s = [...]string{"", "float", "int", "uint", "bool"}[t.base]
	}
	if t.arr > 0 {
		s += "[" + strconv.Itoa(t.arr) + "]"
	} else if t.arr < 0 {
		s += "[]"
	}
	return s
}

// mangle returns a type's signature string for overload resolution.
func (t Type) mangle() string {
	var b strings.Builder
	if t.st != nil {
		b.WriteString("S" + strconv.Itoa(t.st.id))
	} else {
		b.WriteString(t.elem().String())
	}
	if t.arr > 0 {
		b.WriteString("[" + strconv.Itoa(t.arr) + "]")
	}
	return b.String()
}

// sirType maps a non-struct, non-array type to the reflection type.
func (t Type) sirType() sir.Type {
	switch t.base {
	case tFloat:
		if t.cols > 1 {
			switch {
			case t.cols == 2 && t.rows == 2:
				return sir.TMat2
			case t.cols == 3 && t.rows == 3:
				return sir.TMat3
			case t.cols == 4 && t.rows == 4:
				return sir.TMat4
			case t.cols == 2 && t.rows == 3:
				return sir.TMat2x3
			case t.cols == 2 && t.rows == 4:
				return sir.TMat2x4
			case t.cols == 3 && t.rows == 2:
				return sir.TMat3x2
			case t.cols == 3 && t.rows == 4:
				return sir.TMat3x4
			case t.cols == 4 && t.rows == 2:
				return sir.TMat4x2
			case t.cols == 4 && t.rows == 3:
				return sir.TMat4x3
			}
		}
		return sir.TFloat + sir.Type(t.rows-1)
	case tInt:
		return sir.TInt + sir.Type(t.rows-1)
	case tUint:
		return sir.TUint + sir.Type(t.rows-1)
	case tBool:
		return sir.TBool + sir.Type(t.rows-1)
	case tSampler2D:
		return sir.TSampler2D
	case tSampler3D:
		return sir.TSampler3D
	case tSamplerCube:
		return sir.TSamplerCube
	case tSampler2DShadow:
		return sir.TSampler2DShadow
	case tSamplerCubeShadow:
		return sir.TSamplerCubeShadow
	case tSampler2DArray:
		return sir.TSampler2DArray
	case tSampler2DArrayShadow:
		return sir.TSampler2DArrayShadow
	case tISampler2D:
		return sir.TISampler2D
	case tISampler3D:
		return sir.TISampler3D
	case tISamplerCube:
		return sir.TISamplerCube
	case tISampler2DArray:
		return sir.TISampler2DArray
	case tUSampler2D:
		return sir.TUSampler2D
	case tUSampler3D:
		return sir.TUSampler3D
	case tUSamplerCube:
		return sir.TUSamplerCube
	case tUSampler2DArray:
		return sir.TUSampler2DArray
	}
	return sir.TVoid
}

// fileOf returns the sir register file of a basic type.
func fileOf(b baseType) sir.File {
	if b == tFloat {
		return sir.FileF
	}
	return sir.FileI
}

// typeKeywords maps type keywords to types; the version gate is in the
// lexer's keyword tables.
var typeKeywords = map[string]Type{
	"void": tyVoid, "float": tyFloat, "int": tyInt, "uint": tyUint, "bool": tyBool,
	"vec2": vecType(tFloat, 2), "vec3": vecType(tFloat, 3), "vec4": vecType(tFloat, 4),
	"ivec2": vecType(tInt, 2), "ivec3": vecType(tInt, 3), "ivec4": vecType(tInt, 4),
	"uvec2": vecType(tUint, 2), "uvec3": vecType(tUint, 3), "uvec4": vecType(tUint, 4),
	"bvec2": vecType(tBool, 2), "bvec3": vecType(tBool, 3), "bvec4": vecType(tBool, 4),
	"mat2": matType(2, 2), "mat3": matType(3, 3), "mat4": matType(4, 4),
	"mat2x2": matType(2, 2), "mat3x3": matType(3, 3), "mat4x4": matType(4, 4),
	"mat2x3": matType(2, 3), "mat2x4": matType(2, 4), "mat3x2": matType(3, 2),
	"mat3x4": matType(3, 4), "mat4x2": matType(4, 2), "mat4x3": matType(4, 3),
	"sampler2D": scalarOf(tSampler2D), "sampler3D": scalarOf(tSampler3D), "samplerCube": scalarOf(tSamplerCube),
	"sampler2DShadow": scalarOf(tSampler2DShadow), "samplerCubeShadow": scalarOf(tSamplerCubeShadow),
	"sampler2DArray": scalarOf(tSampler2DArray), "sampler2DArrayShadow": scalarOf(tSampler2DArrayShadow),
	"isampler2D": scalarOf(tISampler2D), "isampler3D": scalarOf(tISampler3D), "isamplerCube": scalarOf(tISamplerCube),
	"isampler2DArray": scalarOf(tISampler2DArray),
	"usampler2D":      scalarOf(tUSampler2D), "usampler3D": scalarOf(tUSampler3D), "usamplerCube": scalarOf(tUSamplerCube),
	"usampler2DArray": scalarOf(tUSampler2DArray),
}
