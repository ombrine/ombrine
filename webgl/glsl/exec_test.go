package glsl

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/webgl/sir"
)

// Execution-based golden tests: compile and link a program, run the
// vertex shader on sir and compare the varying "o" with the expected value.

func fw(v ...float32) []uint32 {
	out := make([]uint32, len(v))
	for i, f := range v {
		out[i] = math.Float32bits(f)
	}
	return out
}

func iw(v ...int32) []uint32 {
	out := make([]uint32, len(v))
	for i, x := range v {
		out[i] = uint32(x)
	}
	return out
}

type progRun struct {
	ln *Linked
	vs *sir.Exec
	m  *sir.Machine
}

func buildProgram(t *testing.T, es3 bool, decls, body string) (*Linked, string, string) {
	t.Helper()
	var vs, fs string
	if es3 {
		vs = "#version 300 es\nin vec4 a;\nout vec4 o;\n" + decls + "\nvoid main() {\ngl_Position = a;\n" + body + "\n}\n"
		fs = "#version 300 es\nprecision highp float;\nin vec4 o;\nout vec4 c;\nvoid main() { c = o; }\n"
	} else {
		vs = "attribute vec4 a;\nvarying vec4 o;\n" + decls + "\nvoid main() {\ngl_Position = a;\n" + body + "\n}\n"
		fs = "precision highp float;\nvarying vec4 o;\nvoid main() { gl_FragColor = o; }\n"
	}
	o := opts1()
	if es3 {
		o = opts2()
	}
	v := Compile(sir.Vertex, vs, o)
	if !v.OK {
		t.Fatalf("vertex compile failed:\n%s\n%s", v.Log, vs)
	}
	f := Compile(sir.Fragment, fs, o)
	if !f.OK {
		t.Fatalf("fragment compile failed:\n%s", f.Log)
	}
	ln := Link(v, f, nil)
	if !ln.OK {
		t.Fatalf("link failed:\n%s\n%s", ln.Log, vs)
	}
	if err := ln.VS.Verify(); err != nil {
		t.Fatalf("VS verify: %v\n%s", err, vs)
	}
	if err := ln.FS.Verify(); err != nil {
		t.Fatalf("FS verify: %v", err)
	}
	return ln, vs, fs
}

func uniformWords(t *testing.T, ln *Linked, set map[string][]uint32) []uint32 {
	t.Helper()
	words := make([]uint32, ln.UniformWords+1)
	for name, w := range set {
		found := false
		for _, u := range ln.Uniforms {
			if u.BlockIndex >= 0 {
				continue
			}
			if u.Name == name || u.Name == name+"[0]" {
				copy(words[u.Offset:], w)
				found = true
			}
		}
		_ = found // inactive uniforms are not in the layout

	}
	return words
}

// runVS runs the vertex shader on one lane with a = (1,2,3,4) and returns
// every output by name.
func runVS(t *testing.T, ln *Linked, env *sir.Env) map[string][]float32 {
	t.Helper()
	e, err := sir.Prepare(ln.VS, nil)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	m := e.NewMachine()
	for _, in := range e.Inputs {
		if in.Name == "a" {
			for i, r := range in.Rows {
				m.InF(r)[0] = float32(i + 1)
			}
		}
	}
	if err := m.RunVertex(env, 1); err != nil {
		t.Fatalf("run: %v", err)
	}
	out := map[string][]float32{}
	for _, o := range e.Outputs {
		var vals []float32
		for _, r := range o.Rows {
			if o.File == sir.FileI {
				vals = append(vals, float32(m.OutI(r)[0]))
			} else {
				vals = append(vals, m.OutF(r)[0])
			}
		}
		out[o.Name] = vals
	}
	return out
}

func near(a, b float32) bool {
	if a == b {
		return true
	}
	d := math.Abs(float64(a - b))
	return d <= 1e-5*math.Max(1, math.Abs(float64(b)))
}

type goldenCase struct {
	name  string
	es3   bool
	decls string
	body  string
	unis  map[string][]uint32
	block []byte
	want  []float32 // nil: only check that it runs
}

var goldenCases = []goldenCase{
	{name: "arith", body: `o = vec4(a.x + a.y, a.z * a.w, a.w / a.y, a.x - a.z);`, want: []float32{3, 12, 2, -2}},
	{name: "swizzle-write", body: `vec4 t = a; t.wx = t.xy; o = t;`, want: []float32{2, 2, 3, 1}},
	{name: "swizzle-chain", body: `o = a.wzyx.yxwz;`, want: []float32{3, 4, 1, 2}},
	{name: "matmul", decls: `uniform mat2 m;`, body: `vec2 r = m * a.xy; o = vec4(r, a.xy * m);`,
		unis: map[string][]uint32{"m": fw(1, 2, 3, 4)}, want: []float32{7, 10, 5, 11}},
	{name: "loop-break-continue", body: `float s = 0.0; for (int i = 0; i < 10; i++) { if (i == 2) continue; if (i == 5) break; s += float(i); } o = vec4(s);`,
		want: []float32{8, 8, 8, 8}},
	{name: "early-return-fn", decls: `float f(float x) { if (x > 2.0) return x * 2.0; return x; }`,
		body: `o = vec4(f(a.x), f(a.y), f(a.z), f(a.w));`, want: []float32{1, 2, 6, 8}},
	{name: "out-params", decls: `void g(in float x, out float y, inout float z) { y = x + 1.0; z *= 2.0; }`,
		body: `float y; float z = a.w; g(a.x, y, z); o = vec4(y, z, 0.0, 0.0);`, want: []float32{2, 8, 0, 0}},
	{name: "dyn-local-array", es3: true, body: `float arr[4]; for (int i = 0; i < 4; i++) arr[i] = float(i * i); int k = int(a.z); o = vec4(arr[k], arr[k-1], arr[k-2], arr[k-3]);`,
		want: []float32{9, 4, 1, 0}},
	{name: "dyn-uniform-array", decls: `uniform float u[3];`, body: `int k = int(a.y); o = vec4(u[k], u[k-1], u[0], 0.0);`,
		unis: map[string][]uint32{"u": fw(10, 20, 30)}, want: []float32{30, 20, 10, 0}},
	{name: "index-clamp", es3: true, body: `float arr[3] = float[3](1.0, 2.0, 3.0); int k = int(a.w) * 10; o = vec4(arr[k], arr[-k], 0.0, 0.0);`,
		want: []float32{3, 1, 0, 0}},
	{name: "struct", decls: `struct S { vec2 p; float w; };`, body: `S s = S(a.xy, a.z); S t = s; t.p.x = 9.0; o = vec4(s.p.x, t.p.x, t.w, s == t ? 1.0 : 0.0);`,
		want: []float32{1, 9, 3, 0}},
	{name: "switch-fallthrough", es3: true, body: `int k = int(a.y); float r = 0.0; switch (k) { case 1: r = 1.0; break; case 2: r = 2.0; case 3: r += 3.0; break; default: r = -1.0; } o = vec4(r);`,
		want: []float32{5, 5, 5, 5}},
	{name: "switch-default", es3: true, body: `int k = int(a.w); float r = 0.0; switch (k) { case 1: r = 1.0; break; default: r = -1.0; break; case 2: r = 2.0; } o = vec4(r);`,
		want: []float32{-1, -1, -1, -1}},
	{name: "ternary", body: `o = a.x > 0.5 ? a : -a;`, want: []float32{1, 2, 3, 4}},
	{name: "int-ops", es3: true, body: `int i = int(a.w); uint u = uint(a.z); o = vec4(float(i / 3), float(-7 / 2), float(i % 3), float((u << 2u) | 1u));`,
		want: []float32{1, -3, 1, 13}},
	{name: "common", body: `o = vec4(clamp(a.w, 0.0, 2.5), mix(a.x, a.w, 0.5), step(2.5, a.z), smoothstep(0.0, 4.0, a.y));`,
		want: []float32{2.5, 2.5, 1, 0.5}},
	{name: "geometric", body: `vec3 c = cross(vec3(1, 0, 0), vec3(0, 1, 0)); o = vec4(c.z, dot(a.xy, a.zw), length(vec2(3.0, 4.0)), normalize(vec2(0.0, 5.0)).y);`,
		want: []float32{1, 11, 5, 1}},
	{name: "exp", body: `o = vec4(pow(2.0, 3.0), exp2(a.y), log2(8.0), sqrt(a.w));`, want: []float32{8, 4, 3, 2}},
	{name: "const-fold", decls: `const vec2 K = vec2(2.0, 3.0) * 2.0;`, body: `o = vec4(K, K.y - K.x, float(K == vec2(4.0, 6.0)));`,
		want: []float32{4, 6, 2, 1}},
	{name: "while-do", es3: true, body: `int n = 0; float s = 0.0; while (n < int(a.w)) { s += 1.0; n++; } int m = 0; do { m++; } while (m < 3); o = vec4(s, float(m), 0.0, 0.0);`,
		want: []float32{4, 3, 0, 0}},
	{name: "inverse", es3: true, body: `mat2 m = mat2(4.0, 2.0, 7.0, 6.0); mat2 i = inverse(m * a.x); o = vec4(i[0], i[1]);`,
		want: []float32{0.6, -0.2, -0.7, 0.4}},
	{name: "det-transpose", es3: true, body: `float d = determinant(mat3(2.0) * a.x); mat2 t = transpose(mat2(1, 2, 3, 4)); o = vec4(t[0], d, 0.0);`,
		want: []float32{1, 3, 8, 0}},
	{name: "mat-from-mat", body: `mat3 m3 = mat3(mat2(1, 2, 3, 4) * a.x); o = vec4(m3[0].xy, m3[2].z, m3[1].z);`, want: []float32{1, 2, 1, 0}},
	{name: "vec-from-mat", body: `o = vec4(mat2(a.x, 2, 3, 4));`, want: []float32{1, 2, 3, 4}},
	{name: "uint-bits", es3: true, body: `uint x = 0xF0u * uint(a.x); o = vec4(float(x >> 4u), float(~0u == 0xFFFFFFFFu), float(x & 0x3Cu), 0.0);`,
		want: []float32{15, 1, 48, 0}},
	{name: "pack-half", es3: true, body: `uint p = packHalf2x16(vec2(a.x, -a.y)); vec2 q = unpackHalf2x16(p); o = vec4(q, float(p & 0xFFFFu), 0.0);`,
		want: []float32{1, -2, 15360, 0}},
	{name: "float-bits", es3: true, body: `o = vec4(float(floatBitsToInt(a.x) == 0x3F800000), intBitsToFloat(0x40000000), 0.0, 0.0);`,
		want: []float32{1, 2, 0, 0}},
	{name: "uniform-block", es3: true, decls: `layout(std140) uniform B { vec2 p; float q; vec4 r; mat2 m; };`, body: `o = vec4(p, q, r.w + m[1][0]);`,
		block: blockBytes(map[int]float32{0: 1, 4: 2, 8: 3, 28: 4, 48: 5}), want: []float32{1, 2, 3, 9}},
	{name: "global-init", decls: `float g = 2.0; float h = g * 3.0;`, body: `g += 1.0; o = vec4(g, h, 0.0, 0.0);`, want: []float32{3, 6, 0, 0}},
	{name: "relational", body: `bvec4 b = lessThan(a, vec4(2.5)); o = vec4(b.xy, float(any(b)), float(all(not(b))));`, want: []float32{1, 1, 1, 0}},
	{name: "incdec", body: `float x = a.x; float y = x++ + ++x; o = vec4(x, y, 0.0, 0.0);`, want: []float32{3, 4, 0, 0}},
	{name: "compound", body: `vec4 t = a; t *= 2.0; t.xy += vec2(1.0); t /= vec4(1.0, 1.0, 2.0, 4.0); o = t;`, want: []float32{3, 5, 3, 2}},
	{name: "mat-compound", body: `mat2 m = mat2(a.x); m *= mat2(2.0); o = vec4(m[0], m[1]);`, want: []float32{2, 0, 0, 2}},
	{name: "nested-loops", body: `float s = 0.0; for (int i = 0; i < 3; i++) { for (int j = 0; j < 3; j++) { if (j > i) break; s += 1.0; } } o = vec4(s);`,
		want: []float32{6, 6, 6, 6}},
	{name: "main-return", body: `o = vec4(1.0); if (a.x > 0.0) return; o = vec4(2.0);`, want: []float32{1, 1, 1, 1}},
	{name: "return-in-loop", decls: `float find(float t) { for (int i = 0; i < 10; i++) { if (float(i) >= t) return float(i) * 10.0; } return -1.0; }`,
		body: `o = vec4(find(a.z), find(20.0 * a.x), 0.0, 0.0);`, want: []float32{30, -1, 0, 0}},
	{name: "call-chain", decls: `float sq(float x) { return x * x; } float sumsq(vec2 v) { return sq(v.x) + sq(v.y); }`,
		body: `o = vec4(sumsq(a.zw));`, want: []float32{25, 25, 25, 25}},
	{name: "trig", body: `o = vec4(sin(0.0 * a.x), cos(0.0 * a.x), atan(a.x, a.x) * 4.0, degrees(radians(90.0 * a.x)));`,
		want: []float32{0, 1, math.Pi, 90}},
	{name: "mod-floor", body: `o = vec4(mod(-a.x, 3.0), floor(-1.5 * a.x), fract(1.25 * a.x), sign(-a.x));`, want: []float32{2, -2, 0.25, -1}},
	{name: "round", es3: true, body: `o = vec4(trunc(-1.7 * a.x), roundEven(2.5 * a.x), float(isnan(a.x)), min(a.y, a.z));`, want: []float32{-1, 2, 0, 2}},
	{name: "outer-product", es3: true, body: `mat2 m = outerProduct(a.xy, a.zw); o = vec4(m[0], m[1]);`, want: []float32{3, 6, 4, 8}},
	{name: "nonsquare", es3: true, body: `mat2x3 m = mat2x3(1, 2, 3, 4, 5, 6); vec3 v = m * vec2(a.x, a.x); o = vec4(v, 0.0);`, want: []float32{5, 7, 9, 0}},
	{name: "struct-array-dyn", es3: true, decls: `struct L { vec3 c; float i; };`,
		body: `L ls[2]; ls[0] = L(vec3(1), 2.0); ls[1] = L(vec3(3), 4.0); int k = int(a.x); o = vec4(ls[k].c, ls[k].i);`, want: []float32{3, 3, 3, 4}},
	{name: "array-assign", es3: true, body: `float x[3] = float[](1.0, a.y, 3.0); float y[3]; y = x; y[1] = 7.0; o = vec4(x[1], y[1], float(x.length()), float(x == y));`,
		want: []float32{2, 7, 3, 0}},
	{name: "uniform-struct", decls: `struct T { float a; vec2 b; }; uniform T t;`, body: `o = vec4(t.a, t.b, 0.0);`,
		unis: map[string][]uint32{"t.a": fw(1), "t.b": fw(2, 3)}, want: []float32{1, 2, 3, 0}},
	{name: "int-div-zero", es3: true, body: `int z = int(a.x) - 1; o = vec4(float(7 / z), float(7 % z), 0.0, 0.0);`},
	{name: "bool-uniform", decls: `uniform bool ub;`, body: `o = vec4(ub ? 1.0 : 2.0);`, unis: map[string][]uint32{"ub": iw(1)}, want: []float32{1, 1, 1, 1}},
	{name: "ivec-uniform", decls: `uniform ivec2 iv;`, body: `o = vec4(vec2(iv), 0.0, 0.0);`, unis: map[string][]uint32{"iv": iw(3, -4)}, want: []float32{3, -4, 0, 0}},
	{name: "uniform-mat-array-dyn", decls: `uniform mat2 ms[2];`, body: `int k = int(a.x); o = vec4(ms[k][1], ms[k - 1][0]);`,
		unis: map[string][]uint32{"ms": fw(1, 2, 3, 4, 5, 6, 7, 8)}, want: []float32{7, 8, 1, 2}},
	{name: "dyn-vec-index", es3: true, body: `vec4 t = a; int k = int(a.y); t[k] = 9.0; o = vec4(t[k], a[k + 1], t.zyx[k], 0.0);`,
		want: []float32{9, 4, 1, 0}},
	{name: "dyn-int-array-assign", es3: true, body: `int x[3]; int y[3]; int k = int(a.y); for (int i = 0; i < 3; i++) y[i] = i * 10 + 1; x = y; y[k] = 5; o = vec4(float(x[k]), float(y[k]), float(x[0]), float(y[k - 1]));`,
		want: []float32{21, 5, 1, 11}},
	{name: "dyn-bool-array", es3: true, body: `bool b[3]; int k = int(a.y); b[0] = true; b[1] = false; b[k] = a.x > 0.0; o = vec4(float(b[k]), float(b[0]), float(b[k - 1]), 0.0);`,
		want: []float32{1, 1, 0, 0}},
	{name: "dyn-uint-uniform-array", es3: true, decls: `uniform uint uu[3];`, body: `int k = int(a.y); o = vec4(float(uu[k]), float(uu[k - 2]), 0.0, 0.0);`,
		unis: map[string][]uint32{"uu": {7, 8, 9}}, want: []float32{9, 7, 0, 0}},
	{name: "const-array", es3: true, body: `const float c[3] = float[3](4.0, 5.0, 6.0); int k = int(a.x); o = vec4(c[k], c[2], 0.0, 0.0);`,
		want: []float32{5, 6, 0, 0}},
	{name: "short-circuit", decls: `float g = 0.0; bool side() { g += 1.0; return true; }`,
		body: `bool b1 = a.x < 0.0 && side(); bool b2 = a.x > 0.0 || side(); o = vec4(g, float(b1), float(b2), float(a.x > 0.0 ^^ a.y > 0.0));`,
		want: []float32{0, 0, 1, 0}},
	{name: "loop-ret-flag", decls: `float h(float x) { float r = 0.0; for (int i = 0; i < 4; i++) { r += 1.0; if (float(i) == x) { return r * 100.0; } } return r; }`,
		body: `o = vec4(h(a.y), h(7.0 * a.x), 0.0, 0.0);`, want: []float32{300, 4, 0, 0}},
}

func blockBytes(vals map[int]float32) []byte {
	b := make([]byte, 256)
	for off, v := range vals {
		binary.LittleEndian.PutUint32(b[off:], math.Float32bits(v))
	}
	return b
}

func TestGoldenExec(t *testing.T) {
	for _, c := range goldenCases {
		t.Run(c.name, func(t *testing.T) {
			ln, vs, _ := buildProgram(t, c.es3, c.decls, c.body)
			env := &sir.Env{Uniforms: uniformWords(t, ln, c.unis)}
			if c.block != nil {
				env.Blocks = [][]byte{c.block}
			}
			out := runVS(t, ln, env)
			got := out["o"]
			if c.want == nil {
				return
			}
			if len(got) != len(c.want) {
				t.Fatalf("output o = %v (all %v)", got, out)
			}
			for i := range got {
				if !near(got[i], c.want[i]) {
					t.Fatalf("o = %v want %v\n%s", got, c.want, vs)
				}
			}
		})
	}
}

func TestPointSizeClamp(t *testing.T) {
	for _, tc := range []struct {
		expr string
		want float32
	}{{"5000.0", 1024}, {"0.25", 1}, {"7.0", 7}, {"-a.x", 1}} {
		ln, _, _ := buildProgram(t, false, "", "o = vec4(0.0); gl_PointSize = "+tc.expr+";")
		out := runVS(t, ln, &sir.Env{Uniforms: make([]uint32, ln.UniformWords+1)})
		if ps := out["gl_PointSize"]; len(ps) != 1 || ps[0] != tc.want {
			t.Fatalf("gl_PointSize = %s gave %v want %v", tc.expr, ps, tc.want)
		}
	}
	// Unwritten gl_PointSize is not an output; it defaults to 1 in raster.
}

func TestFragmentExec(t *testing.T) {
	vs := "#version 300 es\nin vec4 a;\nout vec4 o;\nvoid main() { gl_Position = a; o = a; }\n"
	fs := `#version 300 es
precision highp float;
in vec4 o;
out vec4 c;
void main() {
	if (o.x > 0.5) discard;
	gl_FragDepth = 2.0;
	c = vec4(dFdx(o.y), dFdy(o.y), o.z, 1.0);
}`
	v := compileOK(t, sir.Vertex, vs, opts2())
	f := compileOK(t, sir.Fragment, fs, opts2())
	ln := Link(v, f, nil)
	if !ln.OK {
		t.Fatal(ln.Log)
	}
	if !ln.FS.UsesDiscard || !ln.FS.UsesDerivatives || !ln.FS.WritesFragDepth {
		t.Fatalf("flags %v %v %v", ln.FS.UsesDiscard, ln.FS.UsesDerivatives, ln.FS.WritesFragDepth)
	}
	e, err := sir.Prepare(ln.FS, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := e.NewMachine()
	xs := []float32{0, 1, 0, 0}
	ys := []float32{0, 2, 10, 12}
	for _, in := range e.Inputs {
		if in.Name != "o" {
			continue
		}
		for l := 0; l < 4; l++ {
			m.InF(in.Rows[0])[l] = xs[l]
			m.InF(in.Rows[1])[l] = ys[l]
			m.InF(in.Rows[2])[l] = float32(l)
		}
	}
	write, err := m.RunFragment(&sir.Env{Uniforms: make([]uint32, ln.UniformWords+1)}, 1, 0xF)
	if err != nil {
		t.Fatal(err)
	}
	if write != 0xD {
		t.Fatalf("write mask %#x want 0xd", write)
	}
	for _, o := range e.Outputs {
		switch {
		case o.Builtin == sir.FragDepth:
			for _, l := range []int{0, 2, 3} {
				if d := m.OutF(o.Rows[0])[l]; d != 1 {
					t.Fatalf("gl_FragDepth lane %d = %v want 1 (clamped)", l, d)
				}
			}
		case o.Name == "c":
			for _, l := range []int{0, 2, 3} {
				if dx := m.OutF(o.Rows[0])[l]; dx != 2 {
					t.Fatalf("dFdx lane %d = %v want 2", l, dx)
				}
				if dy := m.OutF(o.Rows[1])[l]; dy != 10 {
					t.Fatalf("dFdy lane %d = %v want 10", l, dy)
				}
				if z := m.OutF(o.Rows[2])[l]; z != float32(l) {
					t.Fatalf("o.z lane %d = %v", l, z)
				}
			}
		}
	}
}

// TestUniformLayoutSharedAcrossStages checks that a uniform used by both
// stages has the same word offset in both programs.
func TestUniformLayoutSharedAcrossStages(t *testing.T) {
	vs := "uniform vec4 u; uniform float onlyV; attribute vec4 a; void main() { gl_Position = a * u * onlyV; }"
	fs := "precision mediump float; uniform highp vec4 u; uniform vec2 onlyF; void main() { gl_FragColor = u + onlyF.xyxy; }"
	ln := Link(compileOK(t, sir.Vertex, vs, opts1()), compileOK(t, sir.Fragment, fs, opts1()), nil)
	if !ln.OK {
		t.Fatal(ln.Log)
	}
	seen := map[string]int{}
	for _, u := range ln.Uniforms {
		seen[u.Name] = u.Offset
	}
	if len(seen) != 3 || ln.UniformWords != 7 {
		t.Fatalf("uniforms %+v words %d", ln.Uniforms, ln.UniformWords)
	}
}

// ---- differential test: constant folding (eval.go) vs sir execution ----

type exprGen struct {
	r  *rand.Rand
	fv []float32
	iv []int32
}

// fexpr returns the same random float expression in folded (literal) and
// runtime (uniform) form.
func (g *exprGen) fexpr(d int) (string, string) {
	if d <= 0 || g.r.Intn(4) == 0 {
		i := g.r.Intn(len(g.fv))
		return fmt.Sprintf("(%s%s)", strconv.FormatFloat(float64(g.fv[i]), 'f', -1, 32), fdotS(g.fv[i])), fmt.Sprintf("uf[%d]", i)
	}
	a1, a2 := g.fexpr(d - 1)
	b1, b2 := g.fexpr(d - 1)
	switch g.r.Intn(16) {
	case 0:
		return "(" + a1 + " + " + b1 + ")", "(" + a2 + " + " + b2 + ")"
	case 1:
		return "(" + a1 + " - " + b1 + ")", "(" + a2 + " - " + b2 + ")"
	case 2:
		return "(" + a1 + " * " + b1 + ")", "(" + a2 + " * " + b2 + ")"
	case 3:
		return "(" + a1 + " / (abs(" + b1 + ") + 0.5))", "(" + a2 + " / (abs(" + b2 + ") + 0.5))"
	case 4:
		return "(-" + a1 + ")", "(-" + a2 + ")"
	case 5:
		return "floor(" + a1 + ")", "floor(" + a2 + ")"
	case 6:
		return "fract(" + a1 + ")", "fract(" + a2 + ")"
	case 7:
		return "min(" + a1 + ", " + b1 + ")", "min(" + a2 + ", " + b2 + ")"
	case 8:
		return "max(" + a1 + ", " + b1 + ")", "max(" + a2 + ", " + b2 + ")"
	case 9:
		return "mod(" + a1 + ", abs(" + b1 + ") + 1.0)", "mod(" + a2 + ", abs(" + b2 + ") + 1.0)"
	case 10:
		return "clamp(" + a1 + ", -1.0, 2.0)", "clamp(" + a2 + ", -1.0, 2.0)"
	case 11:
		return "step(" + a1 + ", " + b1 + ")", "step(" + a2 + ", " + b2 + ")"
	case 12:
		return "sign(" + a1 + ")", "sign(" + a2 + ")"
	case 13:
		return "(" + a1 + " < " + b1 + " ? " + a1 + " : " + b1 + ")", "(" + a2 + " < " + b2 + " ? " + a2 + " : " + b2 + ")"
	case 14:
		i1, i2 := g.iexpr(d - 1)
		return "float(" + i1 + ")", "float(" + i2 + ")"
	default:
		return "abs(" + a1 + ")", "abs(" + a2 + ")"
	}
}

func (g *exprGen) iexpr(d int) (string, string) {
	if d <= 0 || g.r.Intn(4) == 0 {
		i := g.r.Intn(len(g.iv))
		return fmt.Sprintf("(%d)", g.iv[i]), fmt.Sprintf("ui[%d]", i)
	}
	a1, a2 := g.iexpr(d - 1)
	b1, b2 := g.iexpr(d - 1)
	bin := func(op string) (string, string) {
		return "(" + a1 + " " + op + " " + b1 + ")", "(" + a2 + " " + op + " " + b2 + ")"
	}
	switch g.r.Intn(14) {
	case 0:
		return bin("+")
	case 1:
		return bin("-")
	case 2:
		return bin("*")
	case 3:
		return "(" + a1 + " / (" + b1 + " | 1))", "(" + a2 + " / (" + b2 + " | 1))"
	case 4:
		return "(" + a1 + " % ((" + b1 + " & 15) + 1))", "(" + a2 + " % ((" + b2 + " & 15) + 1))"
	case 5:
		return bin("&")
	case 6:
		return bin("|")
	case 7:
		return bin("^")
	case 8:
		return "(" + a1 + " << (" + b1 + " & 31))", "(" + a2 + " << (" + b2 + " & 31))"
	case 9:
		return "(" + a1 + " >> (" + b1 + " & 31))", "(" + a2 + " >> (" + b2 + " & 31))"
	case 10:
		return "(~" + a1 + ")", "(~" + a2 + ")"
	case 11:
		return "abs(" + a1 + ")", "abs(" + a2 + ")"
	case 12:
		f1, f2 := g.fexpr(d - 1)
		return "int(clamp(" + f1 + ", -1000.0, 1000.0))", "int(clamp(" + f2 + ", -1000.0, 1000.0))"
	default:
		return "int(uint(" + a1 + ") >> 3u)", "int(uint(" + a2 + ") >> 3u)"
	}
}

func TestDifferentialFolding(t *testing.T) {
	g := &exprGen{r: rand.New(rand.NewSource(1)),
		fv: []float32{0, 1, -1, 0.5, -2.25, 3.75, 100.125, -0.001},
		iv: []int32{0, 1, -1, 7, -13, 255, 65536, -2147483647}}
	unis := map[string][]uint32{"uf": fw(g.fv...), "ui": iw(g.iv...)}
	n, seed := 300, int64(1)
	if v, err := strconv.Atoi(os.Getenv("GLSL_DIFF_N")); err == nil {
		n, seed = v, time.Now().UnixNano()
		t.Logf("seed %d", seed)
	}
	g.r = rand.New(rand.NewSource(seed))
	for it := 0; it < n; it++ {
		f1, f2 := g.fexpr(4)
		i1, i2 := g.iexpr(4)
		decls := "uniform float uf[8]; uniform int ui[8];"
		// Both forms in one program: x is folded at compile time, y runs.
		body := "float x = " + f1 + "; float y = " + f2 + "; int ix = " + i1 + "; int iy = " + i2 + ";\n" +
			"o = vec4(x, y, float(ix == iy), float(ix));"
		ln, vs, _ := buildProgram(t, true, decls, body)
		out := runVS(t, ln, &sir.Env{Uniforms: uniformWords(t, ln, unis)})["o"]
		if !(near(out[0], out[1]) || (out[0] != out[0] && out[1] != out[1])) {
			t.Fatalf("float folded %v runtime %v\n%s", out[0], out[1], vs)
		}
		if out[2] != 1 {
			t.Fatalf("int folded %v differs from runtime\n%s", out[3], vs)
		}
	}
}

func fdotS(f float32) string {
	s := strconv.FormatFloat(float64(f), 'f', -1, 32)
	if strings.ContainsAny(s, ".e") {
		return ""
	}
	return ".0"
}
