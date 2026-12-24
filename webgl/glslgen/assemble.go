package glslgen

import (
	"fmt"
	"sort"
	"strings"

	"browser/platform/gpu/proto"
	"browser/webgl/sir"
)

// builtinVar describes a built-in interface variable.
type builtinVar struct {
	name  string
	comps int
	file  sir.File
	typ   string // GLSL type for outputs
}

var builtins = map[sir.Builtin]builtinVar{
	sir.Position:    {"gl_Position", 4, sir.FileF, "vec4"},
	sir.PointSize:   {"gl_PointSize", 1, sir.FileF, "float"},
	sir.VertexID:    {"gl_VertexID", 1, sir.FileI, "int"},
	sir.InstanceID:  {"gl_InstanceID", 1, sir.FileI, "int"},
	sir.FragCoord:   {"gl_FragCoord", 4, sir.FileF, "vec4"},
	sir.FrontFacing: {"gl_FrontFacing", 1, sir.FileI, "bool"},
	sir.PointCoord:  {"gl_PointCoord", 2, sir.FileF, "vec2"},
	sir.FragDepth:   {"gl_FragDepth", 1, sir.FileF, "float"},
}

var helperOrder = []string{"_round", "_smooth", "_idiv", "_udiv", "_imod", "_umod", "_ftoi", "_ftou"}

var helperText = map[string]string{
	"_round": "float _round(float x) {\n float t = trunc(x);\n return abs(x - t) >= 0.5 ? t + sign(x) : t;\n}\n",
	"_smooth": "float _smooth(float e0, float e1, float x) {\n float t = min(max((x - e0) / (e1 - e0), 0.0), 1.0);\n" +
		" return t * t * (3.0 - 2.0 * t);\n}\n",
	"_idiv": "int _idiv(int a, int b) {\n if (b == 0) return a == 0 ? 0 : (a > 0 ? 2147483647 : int(0x80000000u));\n" +
		" uint ua = a < 0 ? 0u - uint(a) : uint(a);\n uint ub = b < 0 ? 0u - uint(b) : uint(b);\n uint q = ua / ub;\n" +
		" return (a < 0) != (b < 0) ? int(0u - q) : int(q);\n}\n",
	"_udiv": "int _udiv(int a, int b) {\n if (b == 0) return -1;\n return int(uint(a) / uint(b));\n}\n",
	"_imod": "int _imod(int a, int b) {\n if (b == 0) return 0;\n uint ua = a < 0 ? 0u - uint(a) : uint(a);\n" +
		" uint ub = b < 0 ? 0u - uint(b) : uint(b);\n uint r = ua % ub;\n return a < 0 ? int(0u - r) : int(r);\n}\n",
	"_umod": "int _umod(int a, int b) {\n if (b == 0) return 0;\n return int(uint(a) % uint(b));\n}\n",
	"_ftoi": "int _ftoi(float x) {\n if ((floatBitsToUint(x) & 0x7fffffffu) > 0x7f800000u) return 0;\n" +
		" if (x >= 2147483648.0) return 2147483647;\n if (x <= -2147483648.0) return int(0x80000000u);\n return int(x);\n}\n",
	"_ftou": "int _ftou(float x) {\n if ((floatBitsToUint(x) & 0x7fffffffu) > 0x7f800000u || x <= 0.0) return 0;\n" +
		" if (x >= 4294967296.0) return -1;\n return int(uint(x));\n}\n",
}

// assemble builds the stage text around the printed body.
func (s *stageGen) assemble() (string, error) {
	g, p := s.g, s.p
	var decl, pre, post strings.Builder
	var used [maxLocations]bool
	claim := func(loc, n int, what string) error {
		if loc < 0 || n < 1 || loc+n > maxLocations {
			return fmt.Errorf("%w: %s location %d", ErrInvalid, what, loc)
		}
		for k := loc; k < loc+n; k++ {
			if used[k] {
				return fmt.Errorf("%w: %s location %d used twice", ErrInvalid, what, k)
			}
			used[k] = true
		}
		return nil
	}
	arr := func(n int) string {
		if n > 0 {
			return "[" + itoa(n) + "]"
		}
		return ""
	}
	// ctor builds a value of type ti from registers (uint from int bits).
	ctor := func(ti tinfo, regs []sir.Reg) string {
		parts := make([]string, len(regs))
		for k, r := range regs {
			switch ti.base {
			case 'f':
				parts[k] = s.f(r)
			case 'u':
				parts[k] = "uint(" + s.i(r) + ")"
			default:
				parts[k] = s.i(r)
			}
		}
		if len(parts) == 1 {
			return parts[0]
		}
		return ti.name + "(" + strings.Join(parts, ", ") + ")"
	}
	// store writes the registers of v into the variable name.
	store := func(name string, ti tinfo, array int, regs []sir.Reg) {
		n := ti.comps()
		if array == 0 {
			fmt.Fprintf(&post, " %s = %s;\n", name, ctor(ti, regs))
			return
		}
		for e := 0; e < array; e++ {
			fmt.Fprintf(&post, " %s[%d] = %s;\n", name, e, ctor(ti, regs[e*n:(e+1)*n]))
		}
	}
	builtin := func(v *sir.Var) (builtinVar, error) {
		b, ok := builtins[v.Builtin]
		if !ok || len(v.Regs) != b.comps || v.File != b.file {
			return b, fmt.Errorf("%w: builtin %q", ErrInvalid, v.Name)
		}
		return b, nil
	}

	// Inputs.
	for i := range p.Inputs {
		v := &p.Inputs[i]
		var name string
		var ti tinfo
		if v.Builtin != sir.NotBuiltin {
			b, err := builtin(v)
			if err != nil {
				return "", err
			}
			if b.name == "gl_PointSize" || b.name == "gl_Position" || b.name == "gl_FragDepth" {
				return "", fmt.Errorf("%w: output builtin as input", ErrInvalid)
			}
			name, ti = b.name, tinfo{b.typ, 'f', 1, b.comps}
			switch b.typ {
			case "int":
				ti.base = 'i'
			case "bool":
				ti.base = 'b'
			}
		} else {
			var err error
			if ti, err = checkVar(v); err != nil {
				return "", err
			}
			if !s.frag {
				if v.Array != 0 || ti.base == 'b' {
					return "", fmt.Errorf("%w: attribute %q type", ErrInvalid, v.Name)
				}
				if err := claim(v.Location, ti.cols, "attribute"); err != nil {
					return "", err
				}
				name = "_in" + itoa(v.Location)
				fmt.Fprintf(&decl, "layout(location=%d) in highp %s %s;\n", v.Location, ti.name, name)
			} else {
				if v.Location < 0 {
					continue // not written by the vertex stage: registers stay 0
				}
				vy := g.vary[v.Location]
				if vy == nil {
					return "", fmt.Errorf("%w: varying slot %d", ErrInvalid, v.Location)
				}
				name = "_v" + itoa(v.Location)
				fmt.Fprintf(&decl, "%sin highp %s %s%s;\n", vy.qual, ti.name, name, arr(v.Array))
			}
		}
		for k, r := range v.Regs {
			e := access(name, ti, v.Array > 0, k)
			switch ti.base {
			case 'f':
				fmt.Fprintf(&pre, " %s = %s;\n", s.f(r), e)
			case 'i':
				fmt.Fprintf(&pre, " %s = %s;\n", s.i(r), e)
			default:
				fmt.Fprintf(&pre, " %s = int(%s);\n", s.i(r), e)
			}
		}
	}

	// Outputs.
	hasPos, hasPS := false, false
	for i := range p.Outputs {
		v := &p.Outputs[i]
		switch v.Builtin {
		case sir.NotBuiltin:
			ti, err := checkVar(v)
			if err != nil {
				return "", err
			}
			if !s.frag {
				if v.Location < 0 {
					continue // not read by the fragment stage (TF uses _tK)
				}
				vy := g.vary[v.Location]
				if vy == nil {
					return "", fmt.Errorf("%w: varying slot %d", ErrInvalid, v.Location)
				}
				name := "_v" + itoa(v.Location)
				fmt.Fprintf(&decl, "%sout highp %s %s%s;\n", vy.qual, ti.name, name, arr(v.Array))
				store(name, ti, v.Array, v.Regs)
				continue
			}
			if ti.cols > 1 || ti.base == 'b' {
				return "", fmt.Errorf("%w: fragment output %q type", ErrInvalid, v.Name)
			}
			loc := max(v.Location, 0)
			if err := claim(loc, max(v.Array, 1), "fragment output"); err != nil {
				return "", err
			}
			name := "_o" + itoa(loc)
			fmt.Fprintf(&decl, "layout(location=%d) out highp %s %s%s;\n", loc, ti.name, name, arr(v.Array))
			store(name, ti, v.Array, v.Regs)
		case sir.FragColor, sir.FragData:
			if !s.frag || len(v.Regs) == 0 || len(v.Regs)%4 != 0 || v.File != sir.FileF {
				return "", fmt.Errorf("%w: %q", ErrInvalid, v.Name)
			}
			n := len(v.Regs) / 4
			if v.Builtin == sir.FragColor {
				if n != 1 {
					return "", fmt.Errorf("%w: gl_FragColor size", ErrInvalid)
				}
				n = g.opts.DrawBuffers
			}
			if err := claim(0, n, "fragment output"); err != nil {
				return "", err
			}
			vec4 := typeInfo[sir.TVec4]
			for e := 0; e < n; e++ {
				regs := v.Regs[:4]
				if v.Builtin == sir.FragData {
					regs = v.Regs[e*4 : e*4+4]
				}
				name := "_o" + itoa(e)
				fmt.Fprintf(&decl, "layout(location=%d) out highp vec4 %s;\n", e, name)
				store(name, vec4, 0, regs)
			}
		default:
			b, err := builtin(v)
			if err != nil {
				return "", err
			}
			switch v.Builtin {
			case sir.Position:
				hasPos = !s.frag
			case sir.PointSize:
				hasPS = !s.frag
			case sir.FragDepth:
				if !s.frag {
					return "", fmt.Errorf("%w: gl_FragDepth in the vertex stage", ErrInvalid)
				}
			default:
				return "", fmt.Errorf("%w: input builtin %q as output", ErrInvalid, v.Name)
			}
			if (v.Builtin == sir.FragDepth) != s.frag {
				return "", fmt.Errorf("%w: builtin %q in the wrong stage", ErrInvalid, v.Name)
			}
			store(b.name, tinfo{b.typ, 'f', 1, b.comps}, 0, v.Regs)
		}
	}
	if !s.frag {
		if !hasPos {
			post.WriteString(" gl_Position = vec4(0.0);\n")
		}
		if !hasPS {
			post.WriteString(" gl_PointSize = 1.0;\n")
		}
		for _, tv := range g.tfVars {
			ti := typeInfo[tv.typ]
			q := ""
			if ti.base != 'f' {
				q = "flat "
			}
			name := "_t" + itoa(tv.k)
			fmt.Fprintf(&decl, "%sout highp %s %s%s;\n", q, ti.name, name, arr(tv.array))
			store(name, ti, tv.array, tv.regs)
		}
	}
	if s.err != nil {
		return "", s.err
	}

	// Uniform storage.
	if g.uvec4 > 0 {
		fmt.Fprintf(&decl, "uniform highp uvec4 _u[%d];\n", g.uvec4)
	}
	for _, k := range sortedKeys(s.usedS) {
		fmt.Fprintf(&decl, "uniform highp %s _s%d;\n", samplerInfo[g.samplers[k].Type].name, k)
	}
	bks := make([]int, 0, len(s.usedB))
	for k := range s.usedB {
		bks = append(bks, k)
	}
	sort.Ints(bks)
	for _, k := range bks {
		fmt.Fprintf(&decl, "layout(std140) uniform _B%d { highp uvec4 _d[%d]; } _b%d;\n", k, max(1, (s.usedB[k]+15)/16), k)
	}

	// Helpers.
	var help strings.Builder
	for _, h := range helperOrder {
		if s.help[h] {
			help.WriteString(helperText[h])
		}
	}
	if s.help["_uw"] {
		if g.uvec4 == 0 {
			return "", fmt.Errorf("%w: dynamic uniform read without storage", ErrInvalid)
		}
		fmt.Fprintf(&help, "uint _uw(int k) {\n return _u[clamp(k >> 2, 0, %d)][k & 3];\n}\n", g.uvec4-1)
	}
	for _, k := range bks {
		if !s.help["_rb"+itoa(k)] {
			continue
		}
		size := s.usedB[k]
		if size < 4 {
			fmt.Fprintf(&help, "uint _rb%d(int a, int s) {\n return 0u;\n}\n", k)
			continue
		}
		fmt.Fprintf(&help, "uint _rb%d(int a, int s) {\n if (a < -s || a > %d - s) return 0u;\n int o = a + s;\n"+
			" return _b%d._d[clamp(o >> 4, 0, %d)][(o >> 2) & 3];\n}\n", k, size-4, k, max(1, (size+15)/16)-1)
	}

	// Registers and arrays.
	var regs strings.Builder
	declRegs := func(used []bool, prefix, typ, zero string) {
		n := 0
		for r, u := range used {
			if !u {
				continue
			}
			if n%16 == 0 {
				if n > 0 {
					regs.WriteString(";\n")
				}
				regs.WriteString(typ)
				regs.WriteByte(' ')
			} else {
				regs.WriteString(", ")
			}
			fmt.Fprintf(&regs, "%s%d = %s", prefix, r, zero)
			n++
		}
		if n > 0 {
			regs.WriteString(";\n")
		}
	}
	declRegs(s.usedF, "f", "float", "0.0")
	declRegs(s.usedI, "i", "int", "0")
	var zeroArrays strings.Builder
	for k, a := range p.Arrays {
		if a.Len < 1 || a.Len > 1<<16 {
			return "", fmt.Errorf("%w: array length %d", ErrInvalid, a.Len)
		}
		typ, zero := "float", "0.0"
		if a.File == sir.FileI {
			typ, zero = "int", "0"
		}
		fmt.Fprintf(&regs, "%s _a%d[%d];\n", typ, k, a.Len)
		fmt.Fprintf(&zeroArrays, " for (int _z = 0; _z < %d; _z++) _a%d[_z] = %s;\n", a.Len, k, zero)
	}
	if s.loops > 0 {
		regs.WriteString("int _it = 0;\n")
	}

	var out strings.Builder
	out.Grow(decl.Len() + help.Len() + regs.Len() + s.body.Len() + pre.Len() + post.Len() + 256)
	out.WriteString("#version 300 es\nprecision highp float;\nprecision highp int;\n")
	out.WriteString(decl.String())
	out.WriteString(help.String())
	out.WriteString(regs.String())
	out.WriteString("void _main() {\n")
	out.WriteString(s.body.String())
	out.WriteString("}\nvoid main() {\n")
	out.WriteString(pre.String())
	out.WriteString(zeroArrays.String())
	out.WriteString(" _main();\n")
	out.WriteString(post.String())
	out.WriteString("}\n")
	if out.Len() > proto.MaxShaderSource {
		return "", fmt.Errorf("%w: shader text of %d bytes (limit %d)", ErrTooLarge, out.Len(), proto.MaxShaderSource)
	}
	return out.String(), nil
}

func sortedKeys(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}
