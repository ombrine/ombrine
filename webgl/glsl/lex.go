package glsl

import (
	"math"
	"strconv"
	"strings"
)

type lkind uint8

const (
	lEOF lkind = iota
	lIdent
	lKeyword
	lPunct
	lInt
	lUint
	lFloat
	lBool
)

// ltok is a language token.
type ltok struct {
	kind lkind
	text string
	p    pos
	ival uint32
	fval float32
}

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

var keywords100 = wordSet(`attribute const uniform varying break continue do for while if else in out inout
float int void bool true false lowp mediump highp precision invariant discard return
mat2 mat3 mat4 vec2 vec3 vec4 ivec2 ivec3 ivec4 bvec2 bvec3 bvec4 sampler2D samplerCube struct`)

var reserved100 = wordSet(`asm class union enum typedef template this packed goto switch default inline noinline
volatile public static extern external interface flat long short double half fixed unsigned superp input output
hvec2 hvec3 hvec4 dvec2 dvec3 dvec4 fvec2 fvec3 fvec4 sampler1D sampler3D sampler1DShadow sampler2DShadow
sampler2DRect sampler3DRect sampler2DRectShadow sizeof cast namespace using`)

var keywords300 = wordSet(`const uniform layout centroid flat smooth break continue do for while switch case default
if else in out inout float int void bool true false invariant discard return
mat2 mat3 mat4 mat2x2 mat2x3 mat2x4 mat3x2 mat3x3 mat3x4 mat4x2 mat4x3 mat4x4
vec2 vec3 vec4 ivec2 ivec3 ivec4 bvec2 bvec3 bvec4 uint uvec2 uvec3 uvec4 lowp mediump highp precision
sampler2D sampler3D samplerCube sampler2DShadow samplerCubeShadow sampler2DArray sampler2DArrayShadow
isampler2D isampler3D isamplerCube isampler2DArray usampler2D usampler3D usamplerCube usampler2DArray struct`)

var reserved300 = wordSet(`attribute varying coherent volatile restrict readonly writeonly resource atomic_uint
noperspective patch sample subroutine common partition active asm class union enum typedef template this goto
inline noinline public static extern external interface long short double half fixed unsigned superp
input output hvec2 hvec3 hvec4 dvec2 dvec3 dvec4 fvec2 fvec3 fvec4 sampler3DRect filter
image1D image2D image3D imageCube iimage1D iimage2D iimage3D iimageCube uimage1D uimage2D uimage3D uimageCube
image1DArray image2DArray iimage1DArray iimage2DArray uimage1DArray uimage2DArray imageBuffer iimageBuffer uimageBuffer
sampler1D sampler1DShadow sampler1DArray sampler1DArrayShadow isampler1D isampler1DArray usampler1D usampler1DArray
sampler2DRect sampler2DRectShadow isampler2DRect usampler2DRect samplerBuffer isamplerBuffer usamplerBuffer
sampler2DMS isampler2DMS usampler2DMS sampler2DMSArray isampler2DMSArray usampler2DMSArray sizeof cast namespace using`)

// convertTokens turns preprocessing tokens into language tokens.
func convertTokens(ts []token, version int, maxIdent int, log *logger) []ltok {
	kw, res := keywords100, reserved100
	if version == 300 {
		kw, res = keywords300, reserved300
	}
	out := make([]ltok, 0, len(ts)+1)
	for _, t := range ts {
		lt := ltok{text: t.text, p: t.p}
		switch t.kind {
		case pIdent:
			switch {
			case t.text == "true" || t.text == "false":
				lt.kind = lBool
				if t.text == "true" {
					lt.ival = 1
				}
			case kw[t.text]:
				lt.kind = lKeyword
			case res[t.text]:
				log.fatalf(t.p, t.text, "Illegal use of reserved word")
			default:
				if len(t.text) > maxIdent {
					log.fatalf(t.p, t.text, "identifier name is too long")
				}
				lt.kind = lIdent
			}
		case pNumber:
			parseNumber(&lt, version, log)
		case pPunct:
			if t.text == "#" || t.text == "##" {
				log.fatalf(t.p, t.text, "syntax error")
			}
			lt.kind = lPunct
		}
		out = append(out, lt)
	}
	p := pos{}
	if len(ts) > 0 {
		p = ts[len(ts)-1].p
	}
	out = append(out, ltok{kind: lEOF, p: p})
	return out
}

func parseNumber(lt *ltok, version int, log *logger) {
	s := lt.text
	isFloat := false
	if !isHexStart(s) && (strings.ContainsAny(s, ".eE") || ((s[len(s)-1] == 'f' || s[len(s)-1] == 'F') && version == 300)) {
		isFloat = true
	}
	if isFloat {
		body := s
		if version == 300 && (strings.HasSuffix(body, "f") || strings.HasSuffix(body, "F")) {
			body = body[:len(body)-1]
		}
		if !validFloatLiteral(body) {
			log.fatalf(lt.p, s, "invalid floating-point constant")
		}
		f, err := strconv.ParseFloat(body, 64)
		if err != nil && !strings.Contains(err.Error(), "range") {
			log.fatalf(lt.p, s, "invalid floating-point constant")
		}
		f32 := float32(f)
		if math.IsInf(float64(f32), 0) {
			// ESSL 3.00 section 4.1.4: too large values become infinity.
			// ESSL 1.00 leaves it open; clamp as ANGLE does.
			log.warnf(lt.p, s, "Float overflow")
			if version != 300 {
				f32 = math.MaxFloat32
			}
		}
		lt.kind = lFloat
		lt.fval = f32
		return
	}
	unsigned := false
	body := s
	if strings.HasSuffix(body, "u") || strings.HasSuffix(body, "U") {
		if version != 300 {
			log.fatalf(lt.p, s, "invalid integer constant")
		}
		unsigned = true
		body = body[:len(body)-1]
	}
	base := 10
	digits := body
	switch {
	case isHexStart(body):
		base = 16
		digits = body[2:]
	case len(body) > 1 && body[0] == '0':
		base = 8
		digits = body[1:]
	}
	if digits == "" {
		log.fatalf(lt.p, s, "invalid integer constant")
	}
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		ok := false
		switch base {
		case 16:
			ok = isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		case 10:
			ok = isDigit(c)
		case 8:
			ok = c >= '0' && c <= '7'
		}
		if !ok {
			log.fatalf(lt.p, s, "invalid integer constant")
		}
	}
	v, err := strconv.ParseUint(digits, base, 64)
	if err != nil || v > 0xFFFFFFFF {
		if version == 300 {
			log.fatalf(lt.p, s, "Integer overflow")
		}
		log.warnf(lt.p, s, "Integer overflow")
		v = 0x7FFFFFFF
	} else if !unsigned && base == 10 && v > 0x80000000 && version == 100 {
		log.warnf(lt.p, s, "Integer overflow")
		v = 0x7FFFFFFF
	}
	lt.ival = uint32(v)
	if unsigned {
		lt.kind = lUint
	} else {
		lt.kind = lInt
	}
}

// validFloatLiteral checks digit-sequence . digit-sequence exponent syntax.
func validFloatLiteral(s string) bool {
	i := 0
	nd := 0
	for i < len(s) && isDigit(s[i]) {
		i++
		nd++
	}
	dot := false
	if i < len(s) && s[i] == '.' {
		dot = true
		i++
		for i < len(s) && isDigit(s[i]) {
			i++
			nd++
		}
	}
	if nd == 0 {
		return false
	}
	exp := false
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		exp = true
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		ne := 0
		for i < len(s) && isDigit(s[i]) {
			i++
			ne++
		}
		if ne == 0 {
			return false
		}
	}
	return i == len(s) && (dot || exp)
}
