package glsl

import (
	"runtime"
	"strings"
	"testing"

	"browser/webgl/sir"
)

// Regression tests for the security review findings on webgl/glsl.

const trivialFS3 = "#version 300 es\nprecision mediump float;\nout vec4 o;\nvoid main() { o = vec4(1.0); }"

// allocDuring returns the bytes allocated by f.
func allocDuring(f func()) uint64 {
	runtime.GC()
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// Finding 4: block instance arrays must be checked before expansion.
func TestSecUniformBlockArrayExpansion(t *testing.T) {
	for _, n := range []string{"1024", "16384"} {
		vs := "#version 300 es\nstruct S { float a; };\nlayout(std140) uniform U { S x[" + n + "]; } u[" + n + "];\nvoid main() { gl_Position = vec4(u[0].x[0].a); }"
		var sh *Shader
		var ln *Linked
		d := allocDuring(func() {
			sh = Compile(sir.Vertex, vs, opts2())
			if sh.OK {
				ln = Link(sh, Compile(sir.Fragment, trivialFS3, opts2()), nil)
			}
		})
		if sh.OK && ln.OK {
			t.Fatalf("%s: oversized block array accepted", n)
		}
		if d > 32<<20 {
			t.Fatalf("%s: allocated %d MiB", n, d>>20)
		}
	}
	// Large but valid: 12 instances of a 1 KiB block link and reflect.
	vs := "#version 300 es\nlayout(std140) uniform U { vec4 x[64]; } u[12];\nvoid main() { gl_Position = u[0].x[1] + u[11].x[63]; }"
	ln := Link(compileOK(t, sir.Vertex, vs, opts2()), compileOK(t, sir.Fragment, trivialFS3, opts2()), nil)
	if !ln.OK || len(ln.Blocks) != 12 {
		t.Fatalf("valid block array: %v %d %s", ln.OK, len(ln.Blocks), ln.Log)
	}
}

// Finding 4: array constructors are bounded by MaxVariableScalars.
func TestSecArrayConstructorSize(t *testing.T) {
	var b strings.Builder
	b.WriteString("#version 300 es\nstruct S { vec4 a[4096]; };\nvoid main() {\n  S s;\n  S[256](")
	for i := 0; i < 256; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("s")
	}
	b.WriteString(")[0];\n  gl_Position = vec4(0.0);\n}\n")
	var sh *Shader
	d := allocDuring(func() { sh = Compile(sir.Vertex, b.String(), opts2()) })
	if sh.OK {
		t.Fatal("4M-scalar array constructor accepted")
	}
	if !strings.Contains(sh.Log, "too large") {
		t.Fatalf("log %q", sh.Log)
	}
	if d > 32<<20 {
		t.Fatalf("allocated %d MiB", d>>20)
	}
	// Function return types are bounded too.
	compileFail(t, sir.Vertex, "#version 300 es\nstruct S { vec4 a[4096]; };\nS[8] f() { S s[8]; return s; }\nvoid main() { gl_Position = vec4(0.0); }", opts2(), "too large")
}

// The lowering budget stops huge unused expressions that emit no code.
func TestSecLoweringBudget(t *testing.T) {
	var b strings.Builder
	b.WriteString("#version 300 es\nuniform vec4 u[4];\nvoid main() {\n  vec4 big[4096];\n  for (int i = 0; i < 4; i++) big[i] = u[i];\n")
	for i := 0; i < 400; i++ {
		b.WriteString("  float[4096](big[0].x")
		b.WriteString(strings.Repeat(",big[1].y", 4095))
		b.WriteString(");\n")
		if b.Len() > 900000 {
			break
		}
	}
	b.WriteString("  gl_Position = big[3];\n}\n")
	var ln *Linked
	d := allocDuring(func() {
		sh := Compile(sir.Vertex, b.String(), opts2())
		if sh.OK {
			ln = Link(sh, Compile(sir.Fragment, trivialFS3, opts2()), nil)
		}
	})
	if d > 512<<20 {
		t.Fatalf("allocated %d MiB", d>>20)
	}
	_ = ln // either outcome is fine, as long as it is bounded
}

// Finding 8: dynamically indexed varying arrays (valid ES 1.00 loops).
func TestSecDynIndexedVaryingArray(t *testing.T) {
	vs := `attribute vec4 a;
varying vec4 v[4];
void main() {
	for (int i = 0; i < 4; i++) {
		v[i] = vec4(float(i) * a.x);
	}
	gl_Position = vec4(0.0);
}`
	fs := `precision mediump float;
varying vec4 v[4];
void main() {
	vec4 s = vec4(0.0);
	for (int i = 0; i < 4; i++) {
		s += v[i];
	}
	gl_FragColor = s;
}`
	ln := Link(compileOK(t, sir.Vertex, vs, opts1()), compileOK(t, sir.Fragment, fs, opts1()), nil)
	if !ln.OK {
		t.Fatal(ln.Log)
	}
	for _, p := range []*sir.Program{ln.VS, ln.FS} {
		if err := p.Verify(); err != nil {
			t.Fatal(err)
		}
	}
	out := runVS(t, ln, &sir.Env{Uniforms: make([]uint32, ln.UniformWords+1)})
	got := out["v"]
	if len(got) != 16 || got[0] != 0 || got[4] != 1 || got[8] != 2 || got[15] != 3 {
		t.Fatalf("v = %v", got)
	}
	// ES 3.00: dynamic indexing of fragment outputs is a compile error.
	compileFail(t, sir.Fragment, "#version 300 es\nprecision mediump float;\nuniform int k;\nlayout(location = 0) out vec4 c[2];\nvoid main() { c[k] = vec4(1.0); }", opts2(), "fragment outputs")
	// ES 3.00: dynamically indexed varying arrays link.
	vs3 := "#version 300 es\nin vec4 a;\nuniform int k;\nout vec4 w[3];\nvoid main() { w[k] = a; gl_Position = a; }"
	fs3 := "#version 300 es\nprecision mediump float;\nuniform int j;\nin vec4 w[3];\nout vec4 o;\nvoid main() { o = w[j]; }"
	ln = Link(compileOK(t, sir.Vertex, vs3, opts2()), compileOK(t, sir.Fragment, fs3, opts2()), nil)
	if !ln.OK {
		t.Fatal(ln.Log)
	}
	// Samplers inside struct arrays need constant indices in ES 3.00.
	compileFail(t, sir.Fragment, "#version 300 es\nprecision mediump float;\nstruct S { sampler2D t; };\nuniform S arr[2];\nuniform int k;\nout vec4 o;\nvoid main() { o = texture(arr[k].t, vec2(0.5)); }", opts2(), "constant")
}

// Finding 9: Appendix A covers global initializers and unused functions;
// NUL is rejected everywhere.
func TestSecAppendixACoverage(t *testing.T) {
	compileFail(t, sir.Fragment, "precision mediump float;\nuniform float u[4];\nuniform int k;\nfloat g = u[k];\nvoid main() { gl_FragColor = vec4(g); }", opts1(), "constant")
	compileFail(t, sir.Fragment, "precision mediump float;\nvoid dead() { for (int i = 0; i < 10; i = i + 2) {} }\nvoid main() { gl_FragColor = vec4(1.0); }", opts1(), "")
	compileFail(t, sir.Fragment, "precision mediump float;\n/* \x00 */\nvoid main() { gl_FragColor = vec4(1.0); }\n", opts1(), "0:2: '\\0' : invalid character")
	compileFail(t, sir.Fragment, "precision mediump float;\nvoid main() { gl_FragColor = vec4(1.0); }\n\x00", opts1(), "invalid character")
	// Non-ASCII stays legal in comments (WebGL conformance requirement).
	compileOK(t, sir.Fragment, "precision mediump float;\n/* \u65e5\u672c\u8a9e */ // caf\u00e9\nvoid main() { gl_FragColor = vec4(1.0); }\n", opts1())
}

// Finding 10: row_major reaches matrix arrays and struct members.
func TestSecRowMajorLayout(t *testing.T) {
	vs := `#version 300 es
struct S { mat2x3 m; };
layout(std140, row_major) uniform U {
	mat2x3 a[2];
	S s;
	float tail;
};
void main() { gl_Position = vec4(a[1][0][0] + s.m[0][0] + tail); }`
	ln := Link(compileOK(t, sir.Vertex, vs, opts2()), compileOK(t, sir.Fragment, trivialFS3, opts2()), nil)
	if !ln.OK {
		t.Fatal(ln.Log)
	}
	want := map[string][4]int{ // offset, array stride, matrix stride, row major
		"a[0]":   {0, 48, 16, 1},
		"U.s.m":  {96, 0, 16, 1},
		"s.m":    {96, 0, 16, 1},
		"U.tail": {144, 0, 0, 0},
		"tail":   {144, 0, 0, 0},
	}
	seen := 0
	for _, u := range ln.Uniforms {
		w, ok := want[u.Name]
		if !ok {
			continue
		}
		seen++
		rm := 0
		if u.RowMajor {
			rm = 1
		}
		if got := [4]int{u.BlockOffset, u.ArrayStride, u.MatrixStride, rm}; got != w {
			t.Fatalf("%s: got %v want %v", u.Name, got, w)
		}
	}
	if seen != 3 || ln.Blocks[0].DataSize < 148 {
		t.Fatalf("uniforms %+v blocks %+v", ln.Uniforms, ln.Blocks)
	}
	// The lowered loads read the row-major element positions.
	words := blockBytes(map[int]float32{48: 1, 96: 2, 144: 4}) // a[1][0][0], s.m[0][0], tail
	e, err := sir.Prepare(ln.VS, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := e.NewMachine()
	if err := m.RunVertex(&sir.Env{Uniforms: make([]uint32, ln.UniformWords+1), Blocks: [][]byte{words}}, 1); err != nil {
		t.Fatal(err)
	}
	for _, o := range e.Outputs {
		if o.Builtin == sir.Position {
			if x := m.OutF(o.Rows[0])[0]; x != 7 {
				t.Fatalf("a[1][0][0] + s.m[0][0] + tail = %v want 7", x)
			}
		}
	}
}
