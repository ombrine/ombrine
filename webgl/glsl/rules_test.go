package glsl

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"browser/webgl/sir"
)

const (
	vsHead1 = "attribute vec4 a;\n"
	fsHead1 = "precision mediump float;\n"
	vsHead3 = "#version 300 es\nin vec4 a;\n"
	fsHead3 = "#version 300 es\nprecision mediump float;\nout vec4 c;\n"
)

type ruleCase struct {
	name string
	frag bool
	es3  bool
	src  string
	ok   bool
	want string // substring of the log (errors) when !ok, or warning when ok
	raw  bool   // no stage header
}

var ruleCases = []ruleCase{
	// ---- preprocessor ----
	{name: "pp-object-macro", src: "#define X a.x\nvoid main() { gl_Position = vec4(X); }", ok: true},
	{name: "pp-func-macro", src: "#define F(p, q) ((p) * (q))\nvoid main() { gl_Position = vec4(F(a.x, 2.0)); }", ok: true},
	// GLSL ES has no number-sign operators (section 3.4).
	{name: "pp-paste", src: "#define CAT(x, y) x ## y\nvoid main() { float CAT(fo, o) = 1.0; gl_Position = vec4(foo); }", want: "pasting"},
	{name: "pp-if-arith", src: "#if (1 + 2) * 3 == 9 && defined(GL_ES) && !defined(NOPE)\nvoid main() { gl_Position = a; }\n#else\n#error bad\n#endif", ok: true},
	{name: "pp-elif", src: "#define V 2\n#if V == 1\n#error one\n#elif V == 2\nvoid main() { gl_Position = a; }\n#else\n#error other\n#endif", ok: true},
	{name: "pp-error", src: "#error custom message\nvoid main() {}", want: "custom message"},
	{name: "pp-div-zero", src: "#if 1 / 0\n#endif\nvoid main() {}", want: "division by zero"},
	{name: "pp-unterminated-if", src: "#if 1\nvoid main() { gl_Position = a; }", want: "unexpected end of file"},
	{name: "pp-else-without-if", src: "#else\nvoid main() {}", want: ""},
	{name: "pp-redefine-same", src: "#define A 1\n#define A 1\nvoid main() { gl_Position = a; }", ok: true},
	{name: "pp-redefine-diff", src: "#define A 1\n#define A 2\nvoid main() {}", want: "redefined"},
	{name: "pp-define-GL", src: "#define GL_FOO 1\nvoid main() {}", want: "GL_"},
	{name: "pp-undef-builtin", src: "#undef GL_ES\nvoid main() {}", want: ""},
	{name: "pp-define-dunder-warn", src: "#define A__B 1\nvoid main() { gl_Position = a; }", ok: true, want: "WARNING"},
	{name: "pp-line", src: "#line 100\nvoid main() { undefinedThing = 1.0; }", want: "0:100:"},
	{name: "pp-line-source", src: "#line 7 3\nvoid main() { undefinedThing = 1.0; }", want: "3:7:"},
	{name: "pp-__LINE__", src: "\n\nvoid main() { gl_Position = vec4(float(__LINE__)); }", ok: true},
	{name: "pp-version-late", src: "void main() { gl_Position = a; }\n#version 100", want: "version"},
	{name: "pp-version-100", src: "#version 100\nattribute vec4 b;\nvoid main() { gl_Position = b; }", ok: true},
	{name: "pp-version-300-webgl1", src: "#version 300 es\nvoid main() {}", want: ""},
	{name: "pp-continuation", src: "#define LONG a + \\\n a\nvoid main() { gl_Position = LONG; }", ok: true},
	{name: "pp-unterminated-comment", src: "void main() { gl_Position = a; } /* never closed", want: "comment"},
	{name: "pp-nonascii-comment", src: "// caf\u00e9 \u4e00\nvoid main() { gl_Position = a; }", ok: true},
	{name: "pp-nonascii-code", src: "void main() { float caf\u00e9 = 1.0; gl_Position = a; }", want: "invalid character"},
	{name: "pp-invalid-skipped", src: "#if 0\n$ \"x\" @\n#endif\nvoid main() { gl_Position = a; }", ok: true},
	{name: "pp-invalid-char", src: "void main() { gl_Position = a; } $", want: "invalid character"},
	{name: "pp-extension-unknown-require", src: "#extension GL_FOO_bar : require\nvoid main() {}", want: ""},
	{name: "pp-extension-unknown-warn", src: "#extension GL_FOO_bar : warn\nvoid main() { gl_Position = a; }", ok: true, want: "WARNING"},
	{name: "pp-extension-all-enable", src: "#extension all : enable\nvoid main() {}", want: ""},
	{name: "pp-pragma", src: "#pragma optimize(off)\n#pragma debug(on)\nvoid main() { gl_Position = a; }", ok: true},
	{name: "pp-invariant-all", src: "#pragma STDGL invariant(all)\nvoid main() { gl_Position = a; }", ok: true},
	{name: "pp-recursive-macro", src: "#define A A + 1.0\nvoid main() { float A = 0.0; gl_Position = vec4(A); }", want: ""},
	{name: "pp-tricky-recursion", frag: true, src: "#define m(a)\n#define a m((a)\na)\nvoid main() { gl_FragColor = vec4(0.0); }", ok: true},
	{name: "pp-exponential", src: expMacroSource(), want: "macro"},
	{name: "pp-long-token", src: "#define " + strings.Repeat("x", 257) + " 1\nvoid main() {}", want: "too long"},
	{name: "pp-ext-macro", frag: true, src: "#extension GL_OES_standard_derivatives : enable\n#ifndef GL_OES_standard_derivatives\n#error no\n#endif\nvoid main() { gl_FragColor = vec4(dFdx(1.0)); }", ok: true},

	// ---- lexer ----
	{name: "lex-reserved", src: "void main() { float goto = 1.0; }", want: "reserved"},
	{name: "lex-es3-word-in-es1", src: "void main() { float mat2x2 = 1.0; float uint = 2.0; gl_Position = vec4(mat2x2 + uint); }", ok: true},
	{name: "lex-ident-256", src: "void main() { float " + strings.Repeat("a", 256) + " = 1.0; gl_Position = a; }", ok: true},
	{name: "lex-ident-257", src: "void main() { float " + strings.Repeat("a", 257) + " = 1.0; }", want: "too long"},
	{name: "lex-ident-1024-es3", es3: true, src: "void main() { float " + strings.Repeat("a", 1024) + " = 1.0; gl_Position = a; }", ok: true},
	{name: "lex-ident-1025-es3", es3: true, src: "void main() { float " + strings.Repeat("a", 1025) + " = 1.0; }", want: "too long"},
	{name: "lex-int-overflow", src: "void main() { int i = 4294967296; gl_Position = a; }", ok: true, want: "WARNING"},
	{name: "lex-int-overflow-es3", es3: true, src: "void main() { int i = 4294967296; }", want: ""},
	{name: "lex-float-overflow-es3", es3: true, src: "void main() { gl_Position = a * float(isinf(1.0e40) && isinf(-1.0e2147483649)); }", ok: true, want: "WARNING"},
	{name: "lex-uint-es3", es3: true, src: "void main() { uint u = 4294967295u; gl_Position = a * float(u); }", ok: true},
	{name: "lex-uint-suffix-es1", src: "void main() { int i = 1u; }", want: ""},
	{name: "lex-float-suffix-es1", src: "void main() { float f = 1.0f; }", want: ""},
	{name: "lex-float-suffix-es3", es3: true, src: "void main() { float f = 1.0f; gl_Position = a * f; }", ok: true},
	{name: "lex-octal", src: "void main() { int i = 017; gl_Position = vec4(float(i)); }", ok: true},
	{name: "lex-bad-octal", src: "void main() { int i = 09; }", want: ""},

	// ---- names ----
	{name: "name-gl", src: "void main() { float gl_x = 1.0; }", want: "gl_"},
	{name: "name-webgl", src: "void main() { float webgl_x = 1.0; }", want: "webgl_"},
	{name: "name-_webgl", src: "void main() { float _webgl_x = 1.0; }", want: "_webgl_"},
	{name: "name-dunder", src: "void main() { float a__b = 1.0; gl_Position = a * a__b; }", want: "two consecutive underscores"},
	{name: "name-dunder-leading", src: "struct __foo { float x; }; void main() { gl_Position = a; }", want: "two consecutive underscores"},
	{name: "name-redefinition", src: "void main() { float x; float x; }", want: "redefinition"},
	{name: "name-undeclared", src: "void main() {\n  gl_Position = foo;\n}", want: "ERROR: 0:3: 'foo' : undeclared identifier"},
	{name: "name-shadow-ok", src: "float x; void main() { float x = 1.0; { float x = 2.0; } gl_Position = vec4(x); }", ok: true},

	// ---- types and expressions ----
	{name: "type-int-float-mix", src: "void main() { float f = 1; }", want: ""},
	{name: "type-implicit-es3", es3: true, src: "void main() { float f = 1; }", want: ""},
	{name: "type-vec-mismatch", src: "void main() { vec3 v = vec4(1.0); }", want: ""},
	{name: "type-swizzle-dup-write", src: "void main() { vec4 v; v.xx = vec2(1.0); }", want: ""},
	{name: "type-swizzle-mix-sets", src: "void main() { vec4 v; float f = v.xg; }", want: ""},
	{name: "type-swizzle-range", src: "void main() { vec2 v; float f = v.z; }", want: ""},
	{name: "type-const-index-range", src: "void main() { vec4 v; float f = v[4]; }", want: ""},
	{name: "type-const-array-range", src: "void main() { float x[2]; x[2] = 1.0; }", want: ""},
	{name: "type-negative-array-size", src: "void main() { float x[-1]; }", want: ""},
	{name: "type-array-size-nonconst", src: "void main() { int n = 2; float x[n]; }", want: ""},
	{name: "type-huge-array", src: "void main() { float x[1000000]; x[0] = 1.0; gl_Position = vec4(x[0]); }", want: ""},
	{name: "type-const-no-init", src: "void main() { const float c; }", want: ""},
	{name: "type-const-nonconst-init", src: "void main() { float f = 1.0; const float c = f; }", want: ""},
	{name: "type-const-assign", src: "const float c = 1.0; void main() { c = 2.0; }", want: ""},
	{name: "type-uniform-assign", src: "uniform float u; void main() { u = 1.0; }", want: ""},
	{name: "type-attribute-assign", src: "void main() { a = vec4(1.0); }", want: ""},
	{name: "type-varying-read-vs", src: "varying float v; void main() { v = 1.0; gl_Position = vec4(v); }", ok: true},
	{name: "type-bool-arith", src: "void main() { bool b = true + false; }", want: ""},
	{name: "type-if-nonbool", src: "void main() { if (1.0) {} }", want: ""},
	{name: "type-modulus-es1", src: "void main() { int i = 5 % 2; }", want: ""},
	{name: "type-bitops-es1", src: "void main() { int i = 5 & 2; }", want: ""},
	{name: "type-ternary-array", es3: true, src: "void main() { float x[2]; float y[2]; float z[2] = true ? x : y; }", want: ""},
	{name: "type-ternary-void", es3: true, src: "void f() {} void main() { true ? f() : f(); }", want: ""},
	{name: "type-comma-void-es3", es3: true, src: "void f() {} void main() { float x = (f(), 1.0); }", want: ""},
	{name: "type-array-assign-es1", src: "void main() { float x[2]; float y[2]; x = y; }", want: ""},
	{name: "type-array-equal-es1", src: "void main() { float x[2]; float y[2]; bool b = x == y; }", want: ""},
	{name: "type-struct-with-array-assign-es1", src: "struct S { float x[2]; }; void main() { S s; S t; s = t; }", want: ""},
	{name: "type-sampler-local", src: "void main() { sampler2D s; }", want: ""},
	{name: "type-sampler-arith", frag: true, src: "uniform sampler2D s; void main() { sampler2D t = s; }", want: ""},
	{name: "type-struct-nesting", src: "struct A { float x; }; struct B { A a; }; struct C { B b; }; struct D { C c; }; struct E { D d; }; void main() {}", want: ""},
	{name: "type-struct-inline-def", src: "struct A { struct B { float x; } b; }; void main() {}", want: ""},
	{name: "type-struct-ctor", src: "struct S { float x; vec2 y; }; void main() { S s = S(1.0, vec2(2.0)); gl_Position = vec4(s.x, s.y, 0.0); }", ok: true},
	{name: "type-struct-ctor-bad", src: "struct S { float x; vec2 y; }; void main() { S s = S(1.0); }", want: ""},
	{name: "type-ctor-too-many", src: "void main() { vec2 v = vec2(1.0, 2.0, 3.0); }", want: ""},
	{name: "type-ctor-unused-arg", src: "void main() { vec2 v = vec2(vec2(1.0), 3.0); }", want: ""},
	{name: "type-ctor-too-few", src: "void main() { vec3 v = vec3(1.0, 2.0); }", want: ""},
	{name: "type-length-es1", src: "void main() { float x[2]; int n = x.length(); }", want: ""},
	{name: "type-empty-decl", src: "void main() { float; float, b = 1.0; gl_Position = vec4(b); }", ok: true},
	{name: "type-precision-bool", src: "void main() { lowp bool b; }", want: "precision"},
	{name: "type-fs-no-default-precision", raw: true, frag: true, src: "void main() { float f; }", want: "precision"},
	{name: "type-fs-no-default-precision-uniform", raw: true, frag: true, src: "uniform vec4 u; void main() { gl_FragColor = vec4(1.0); }", want: "precision"},
	{name: "type-fs-explicit-precision", raw: true, frag: true, src: "uniform lowp vec4 u; void main() { gl_FragColor = u; }", ok: true},

	// ---- qualifiers / interface ----
	{name: "q-attribute-fs", frag: true, src: "attribute vec4 b; void main() {}", want: "vertex"},
	{name: "q-attribute-int", src: "attribute int i; void main() {}", want: ""},
	{name: "q-varying-bool", src: "varying bool v; void main() {}", want: ""},
	{name: "q-in-es1", src: "in vec4 b; void main() {}", want: ""},
	{name: "q-int-varying-flat-es3", es3: true, src: "out int i; void main() {}", want: "flat"},
	{name: "q-flat-ok-es3", es3: true, src: "flat out int i; void main() { i = 1; gl_Position = a; }", ok: true},
	{name: "q-layout-location-es3", es3: true, frag: true, src: "layout(location = 1) out vec4 d; void main() { c = vec4(0.0); d = vec4(1.0); }", want: ""},
	{name: "q-frag-outputs-es3", es3: true, frag: true, src: "layout(location = 1) out vec4 d; void main() { d = vec4(1.0); }", want: ""},
	{name: "q-fragcolor-es3", es3: true, frag: true, src: "void main() { gl_FragColor = vec4(1.0); }", want: ""},
	{name: "q-fragcolor-fragdata", frag: true, src: "void main() { gl_FragColor = vec4(1.0); gl_FragData[0] = vec4(1.0); }", want: ""},
	{name: "q-fragdata-dynamic", frag: true, src: "uniform int i; void main() { gl_FragData[i] = vec4(1.0); }", want: ""},
	{name: "q-invariant-varying", src: "invariant varying vec4 v; void main() { v = a; gl_Position = a; }", ok: true},
	{name: "q-invariant-local", src: "void main() { invariant float f; }", want: ""},
	{name: "q-block-packed", es3: true, src: "layout(packed) uniform B { float x; }; void main() { gl_Position = a * x; }", want: "packed"},
	{name: "q-block-std140", es3: true, src: "layout(std140, row_major) uniform B { mat4 m; float x; } b; void main() { gl_Position = b.m * a * b.x; }", ok: true},
	{name: "q-block-sampler", es3: true, src: "uniform B { sampler2D s; }; void main() {}", want: ""},
	{name: "q-es3-order", es3: true, src: "out flat int i; void main() {}", want: ""},

	// uniform-block-idents-as-expr.html
	{name: "block-ident-0", es3: true, src: "uniform BlockName { vec4 member; };\nvoid f() { member; }\nvoid main() { f(); gl_Position = a; }", ok: true},
	{name: "block-ident-1", es3: true, src: "uniform BlockName { vec4 member; };\nvoid f() { BlockName; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-2", es3: true, src: "uniform BlockName { vec4 member; };\nvoid f() { BlockName.member; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-3", es3: true, src: "uniform BlockName { vec4 member; };\nvoid f() { BlockName[0]; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-4", es3: true, src: "uniform BlockName { vec4 member; };\nvoid f() { BlockName[0].member; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-5", es3: true, src: "uniform BlockName { vec4 member; } InstanceName;\nvoid f() { member; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-6", es3: true, src: "uniform BlockName { vec4 member; } InstanceName;\nvoid f() { InstanceName; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-7", es3: true, src: "uniform BlockName { vec4 member; } InstanceName;\nvoid f() { InstanceName.member; }\nvoid main() { f(); gl_Position = a; }", ok: true},
	{name: "block-ident-8", es3: true, src: "uniform BlockName { vec4 member; } InstanceName;\nvoid f() { InstanceName[0]; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-9", es3: true, src: "uniform BlockName { vec4 member; } InstanceName;\nvoid f() { InstanceName[0].member; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-10", es3: true, src: "uniform BlockName { vec4 member; } InstanceName[1];\nvoid f() { member; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-11", es3: true, src: "uniform BlockName { vec4 member; } InstanceName[1];\nvoid f() { InstanceName; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-12", es3: true, src: "uniform BlockName { vec4 member; } InstanceName[1];\nvoid f() { InstanceName.member; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-13", es3: true, src: "uniform BlockName { vec4 member; } InstanceName[1];\nvoid f() { InstanceName[0]; }\nvoid main() { f(); gl_Position = a; }", ok: false},
	{name: "block-ident-14", es3: true, src: "uniform BlockName { vec4 member; } InstanceName[1];\nvoid f() { InstanceName[0].member; }\nvoid main() { f(); gl_Position = a; }", ok: true},

	// ---- functions ----
	{name: "fn-proto-then-def", src: "float f(float); void main() { gl_Position = vec4(f(1.0)); } float f(float x) { return x; }", ok: true},
	{name: "fn-undefined", src: "float f(float); void main() { gl_Position = vec4(f(1.0)); }", want: ""},
	{name: "fn-redefinition", src: "float f() { return 1.0; } float f() { return 2.0; } void main() {}", want: ""},
	{name: "fn-overload", src: "float f(float x) { return x; } float f(vec2 x) { return x.y; } void main() { gl_Position = vec4(f(1.0), f(vec2(2.0)), 0.0, 1.0); }", ok: true},
	{name: "fn-return-mismatch", src: "float f() { return 1; } void main() {}", want: ""},
	{name: "fn-missing-return-value", src: "float f() { return; } void main() {}", want: ""},
	{name: "fn-void-return-value", src: "void f() { return 1.0; } void main() {}", want: ""},
	{name: "fn-main-args", src: "void main(int x) {}", want: ""},
	{name: "fn-main-return", src: "int main() { return 0; }", want: ""},
	{name: "fn-no-main", src: "void f() {}", want: "main"},
	{name: "fn-recursion", src: "float f(float x) { return f(x); } void main() { gl_Position = vec4(f(1.0)); }", want: "recursion"},
	{name: "fn-mutual-recursion", src: "float g(float x); float f(float x) { return g(x); } float g(float x) { return f(x); } void main() { gl_Position = vec4(f(1.0)); }", want: "recursion"},
	{name: "fn-unused-recursion", src: "float f(float x) { return f(x); } void main() { gl_Position = a; }", want: "recursion"},
	{name: "fn-call-depth", src: callChain(70), want: ""},
	{name: "fn-call-depth-ok", src: callChain(30), ok: true},
	{name: "fn-too-many-params", src: manyParams(65), want: ""},
	{name: "fn-builtin-redefine-es3", es3: true, src: "float sin(float x) { return x; } void main() {}", want: ""},
	{name: "fn-builtin-overload-es1", src: "float sin(vec2 x) { return x.x; } void main() { gl_Position = vec4(sin(vec2(1.0))); }", want: ""},
	{name: "fn-out-arg-const", src: "void f(out float x) { x = 1.0; } void main() { f(1.0); }", want: ""},
	{name: "fn-local-def", src: "void main() { void f() {} }", want: ""},
	{name: "fn-dfdx-no-ext", frag: true, src: "void main() { gl_FragColor = vec4(dFdx(1.0)); }", want: ""},
	{name: "fn-texture-vs", src: "uniform sampler2D s; void main() { gl_Position = texture2D(s, a.xy); }", ok: true},
	{name: "fn-texture-bias-vs", src: "uniform sampler2D s; void main() { gl_Position = texture2D(s, a.xy, 1.0); }", want: ""},
	{name: "fn-texture-lod-fs-es1", frag: true, src: "uniform sampler2D s; void main() { gl_FragColor = texture2DLod(s, vec2(0.0), 0.0); }", want: ""},
	{name: "fn-texel-offset-range", es3: true, frag: true, src: "uniform sampler2D s; void main() { c = textureOffset(s, vec2(0.0), ivec2(8, 0)); }", want: "offset"},
	{name: "fn-texel-offset-nonconst", es3: true, frag: true, src: "uniform sampler2D s; uniform int i; void main() { c = textureOffset(s, vec2(0.0), ivec2(i, 0)); }", want: ""},

	// ---- statements and Appendix A ----
	{name: "a-for-ok", src: "void main() { float s = 0.0; for (int i = 0; i < 4; i++) s += 1.0; gl_Position = vec4(s); }", ok: true},
	{name: "a-for-float-ok", src: "void main() { float s = 0.0; for (float f = 0.0; f <= 1.0; f += 0.25) s += f; gl_Position = vec4(s); }", ok: true},
	{name: "a-for-nonconst-bound", src: "uniform int n; void main() { for (int i = 0; i < n; i++) {} }", want: ""},
	{name: "a-for-no-init", src: "void main() { int i = 0; for (; i < 4; i++) {} }", want: ""},
	{name: "a-for-bad-cond", src: "void main() { for (int i = 0; true; i++) {} }", want: ""},
	{name: "a-for-bad-step", src: "void main() { for (int i = 0; i < 4; i *= 2) {} }", want: ""},
	{name: "a-for-write-index", src: "void main() { for (int i = 0; i < 4; i++) { i = 2; } }", want: ""},
	{name: "a-for-index-out-arg", src: "void f(out int x) { x = 1; } void main() { for (int i = 0; i < 4; i++) { f(i); } }", want: ""},
	{name: "a-for-index-inout-arg", src: "void f(inout int x) { } void main() { for (int i = 0; i < 4; i++) { f(i); } }", want: ""},
	{name: "a-for-index-in-arg", src: "float f(int x) { return float(x); } void main() { float s = 0.0; for (int i = 0; i < 4; i++) { s += f(i); } gl_Position = vec4(s); }", ok: true},
	{name: "a-while-es1", src: "void main() { int i = 0; while (i < 4) { i++; } }", want: ""},
	{name: "a-do-es1", src: "void main() { int i = 0; do { i++; } while (i < 4); }", want: ""},
	{name: "a-while-es3", es3: true, src: "uniform int n; void main() { int i = 0; while (i < n) { i++; } gl_Position = a * float(i); }", ok: true},
	{name: "a-index-local-dynamic", src: "uniform int k; void main() { float x[4]; x[k] = 1.0; }", want: ""},
	{name: "a-index-local-loop", src: "void main() { float x[4]; for (int i = 0; i < 4; i++) x[i] = 1.0; gl_Position = vec4(x[2]); }", ok: true},
	{name: "a-index-uniform-vs", src: "uniform vec4 u[4]; uniform int k; void main() { gl_Position = u[k]; }", ok: true},
	{name: "a-index-uniform-fs", frag: true, src: "uniform vec4 u[4]; uniform int k; void main() { gl_FragColor = u[k]; }", want: ""},
	{name: "a-index-sampler-loop-fs", frag: true, src: "uniform sampler2D s[2]; void main() { vec4 c = vec4(0.0); for (int i = 0; i < 2; i++) c += texture2D(s[i], vec2(0.0)); gl_FragColor = c; }", ok: true},
	{name: "a-index-sampler-dyn-es3", es3: true, frag: true, src: "uniform sampler2D s[2]; uniform int k; void main() { c = texture(s[k], vec2(0.0)); }", want: ""},
	{name: "a-index-local-es3", es3: true, src: "uniform int k; void main() { float x[4]; x[k] = 1.0; gl_Position = a * x[1]; }", ok: true},
	{name: "s-switch-no-default-ok", es3: true, src: "uniform int k; void main() { switch (k) { case 0: break; } gl_Position = a; }", ok: true},
	{name: "s-switch-dup-case", es3: true, src: "uniform int k; void main() { switch (k) { case 0: break; case 0: break; } }", want: ""},
	{name: "s-switch-float", es3: true, src: "void main() { switch (1.0) { case 0: break; } }", want: ""},
	{name: "s-switch-stmt-before-case", es3: true, src: "uniform int k; void main() { switch (k) { k; case 0: break; } }", want: ""},
	{name: "s-switch-empty-tail", es3: true, src: "uniform int k; void main() { switch (k) { case 0: } }", want: ""},
	{name: "s-break-outside", src: "void main() { break; }", want: ""},
	{name: "s-continue-outside", src: "void main() { continue; }", want: ""},
	{name: "s-discard-vs", src: "void main() { discard; }", want: ""},
	{name: "s-discard-fs", frag: true, src: "void main() { discard; }", ok: true},
	{name: "s-deep-blocks", src: "void main() {" + strings.Repeat("{", 200) + strings.Repeat("}", 200) + "}", want: ""},
	{name: "s-deep-ifs-ok", src: "void main() {" + strings.Repeat("if (a.x > 0.0) {", 40) + "gl_Position = a;" + strings.Repeat("}", 40) + "}", ok: true},
	{name: "e-deep-parens", src: "void main() { float f = " + strings.Repeat("(", 300) + "1.0" + strings.Repeat(")", 300) + "; gl_Position = a; }", ok: true},
	{name: "e-deep-tree", src: "void main() { float f = " + strings.Repeat("(a.x + ", 300) + "1.0" + strings.Repeat(")", 300) + "; }", want: ""},
	{name: "e-deep-parens-huge", src: "void main() { float f = " + strings.Repeat("(", 200000) + "1.0" + strings.Repeat(")", 200000) + "; }", want: ""},
	{name: "e-long-sum-ok", src: "void main() { float f = 0.0" + strings.Repeat(" + a.x", 200) + "; gl_Position = vec4(f); }", ok: true},
	{name: "e-deep-unary", src: "void main() { float f = " + strings.Repeat("-", 100000) + "1.0; }", want: ""},

	// ---- globals ----
	{name: "g-init-uniform-es1", src: "uniform float u; float g = u * 2.0; void main() { gl_Position = vec4(g); }", ok: true},
	{name: "g-init-attribute-es1", src: "float g = a.x; void main() { gl_Position = vec4(g); }", want: ""},
	{name: "g-init-call-es1", src: "float f() { return 1.0; } float g = f(); void main() { gl_Position = vec4(g); }", want: ""},
	{name: "g-init-builtin-es1", src: "float g = sin(1.0); void main() { gl_Position = vec4(g); }", ok: true},
	{name: "g-init-texture", frag: true, src: "uniform sampler2D s; vec4 g = texture2D(s, vec2(0.0)); void main() { gl_FragColor = g; }", want: ""},
	{name: "g-statement-global", src: "float g; g = 1.0; void main() {}", want: ""},

	// ---- ES3 specifics ----
	{name: "es3-version-not-first", es3: true, src: "", ok: true},
	{name: "es3-precision-int", es3: true, frag: true, src: "precision highp int; void main() { int i = 1; c = vec4(float(i)); }", ok: true},
	{name: "es3-no-out-fs", es3: true, frag: true, src: "void main() { c = vec4(1.0); }", ok: true},
	{name: "es3-texture-shadow", es3: true, frag: true, src: "uniform mediump sampler2DShadow s; void main() { c = vec4(texture(s, vec3(0.5))); }", ok: true},
	{name: "es3-isampler", es3: true, frag: true, src: "uniform mediump isampler2D s; void main() { c = vec4(texelFetch(s, ivec2(0), 0)); }", ok: true},
	{name: "es3-texture-size", es3: true, frag: true, src: "uniform sampler2D s; void main() { c = vec4(vec2(textureSize(s, 0)), 0.0, 1.0); }", ok: true},
	{name: "es3-sampler-no-precision", es3: true, frag: true, src: "uniform sampler3D s; void main() { c = texture(s, vec3(0.0)); }", want: "precision"},
	{name: "es3-invariant-in-fs", es3: true, frag: true, src: "invariant in vec4 v; void main() { c = v; }", want: ""},
	{name: "es3-pragma-invariant-fs", es3: true, frag: true, src: "#pragma STDGL invariant(all)\nvoid main() { c = vec4(1.0); }", want: ""},
	{name: "es3-attribute-keyword", es3: true, src: "attribute vec4 b; void main() {}", want: ""},
	{name: "es3-texture2D-removed", es3: true, frag: true, src: "uniform sampler2D s; void main() { c = texture2D(s, vec2(0.0)); }", want: ""},
	{name: "es3-array-ctor", es3: true, src: "void main() { float x[] = float[](1.0, 2.0); gl_Position = a * x[1]; }", ok: true},
	{name: "es3-array-of-array", es3: true, src: "void main() { float x[2][2]; }", want: ""},
	{name: "es3-vertex-id", es3: true, src: "void main() { gl_Position = vec4(float(gl_VertexID + gl_InstanceID)); }", ok: true},
	{name: "es3-uint-uniform", es3: true, src: "uniform uvec2 u; void main() { gl_Position = vec4(vec2(u), 0.0, 1.0); }", ok: true},
}

func expMacroSource() string {
	var sb strings.Builder
	sb.WriteString("#define M0 x\n")
	for i := 1; i < 40; i++ {
		fmt.Fprintf(&sb, "#define M%d M%d M%d\n", i, i-1, i-1)
	}
	sb.WriteString("void main() { M39; }\n")
	return sb.String()
}

func callChain(n int) string {
	var sb strings.Builder
	sb.WriteString("float f0(float x) { return x; }\n")
	for i := 1; i < n; i++ {
		fmt.Fprintf(&sb, "float f%d(float x) { return f%d(x) + 1.0; }\n", i, i-1)
	}
	fmt.Fprintf(&sb, "void main() { gl_Position = vec4(f%d(a.x)); }\n", n-1)
	return sb.String()
}

func manyParams(n int) string {
	var ps, as []string
	for i := 0; i < n; i++ {
		ps = append(ps, fmt.Sprintf("float p%d", i))
		as = append(as, "1.0")
	}
	return "float f(" + strings.Join(ps, ", ") + ") { return p0; }\nvoid main() { gl_Position = vec4(f(" + strings.Join(as, ", ") + ")); }"
}

func TestRules(t *testing.T) {
	for _, c := range ruleCases {
		t.Run(c.name, func(t *testing.T) {
			src := c.src
			head := vsHead1
			switch {
			case c.es3 && c.frag:
				head = fsHead3
			case c.es3:
				head = vsHead3
			case c.frag:
				head = fsHead1
			}
			want := c.ok
			switch {
			case c.raw:
			case c.name == "es3-version-not-first":
				src = "\n" + head + "void main() { gl_Position = a; }"
				want = false
			case c.es3:
				src = head + src
			case strings.HasPrefix(src, "#version"):
				lines := strings.SplitAfterN(src, "\n", 2)
				src = lines[0] + head + lines[1]
			case strings.HasPrefix(src, "#") || strings.HasPrefix(src, "\n"):
				// Keep the case's line numbers: put the head on the line
				// of main.
				if strings.Contains(src, "void main()") {
					src = strings.Replace(src, "void main()", strings.TrimSuffix(head, "\n")+" void main()", 1)
				} else {
					src = head + src
				}
			default:
				src = head + src
			}
			stage := sir.Vertex
			if c.frag {
				stage = sir.Fragment
			}
			o := opts1()
			if c.es3 {
				o = opts2()
			}
			if strings.Contains(src, "#extension GL_OES_standard_derivatives") {
				o.Extensions = map[string]bool{"OES_standard_derivatives": true}
			}
			start := time.Now()
			sh := Compile(stage, src, o)
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("compile took %v", d)
			}
			if sh.OK != want {
				t.Fatalf("OK = %v want %v\nlog:\n%s\nsource:\n%.2000s", sh.OK, want, sh.Log, src)
			}
			if !sh.OK && !strings.Contains(sh.Log, "ERROR: ") {
				t.Fatalf("failing compile without ERROR in log: %q", sh.Log)
			}
			if c.want != "" && !strings.Contains(sh.Log, c.want) {
				t.Fatalf("log does not contain %q:\n%s", c.want, sh.Log)
			}
		})
	}
}

func TestSourceSizeLimit(t *testing.T) {
	o := opts1()
	o.Limits.MaxSourceBytes = 100
	sh := Compile(sir.Vertex, vsHead1+"void main() { gl_Position = a; }"+strings.Repeat(" ", 100), o)
	if sh.OK {
		t.Fatal("oversized source accepted")
	}
}

func TestLogFormat(t *testing.T) {
	sh := Compile(sir.Vertex, "attribute vec4 a;\nvoid main() {\n  gl_Position = foo;\n}\n", opts1())
	want := "ERROR: 0:3: 'foo' : undeclared identifier\nERROR: 1 compilation errors.  No code generated.\n"
	if sh.Log != want {
		t.Fatalf("log %q want %q", sh.Log, want)
	}
}

type linkCase struct {
	name   string
	es3    bool
	vs, fs string
	opts   *LinkOptions
	ok     bool
	want   string
}

var linkCases = []linkCase{
	{name: "varying-missing", vs: "attribute vec4 a; void main() { gl_Position = a; }",
		fs: "precision mediump float; varying vec4 v; void main() { gl_FragColor = v; }", want: "not declared"},
	{name: "varying-unused-missing", vs: "attribute vec4 a; void main() { gl_Position = a; }",
		fs: "precision mediump float; varying vec4 v; void main() { gl_FragColor = vec4(1.0); }", ok: true},
	{name: "varying-type", vs: "attribute vec4 a; varying vec3 v; void main() { v = a.xyz; gl_Position = a; }",
		fs: "precision mediump float; varying vec4 v; void main() { gl_FragColor = v; }", want: "differ"},
	{name: "varying-precision-ok", vs: "attribute vec4 a; varying highp vec4 v; void main() { v = a; gl_Position = a; }",
		fs: "precision mediump float; varying vec4 v; void main() { gl_FragColor = v; }", ok: true},
	{name: "varying-invariance", vs: "attribute vec4 a; invariant varying vec4 v; void main() { v = a; gl_Position = a; }",
		fs: "precision mediump float; varying vec4 v; void main() { gl_FragColor = v; }", want: ""},
	{name: "uniform-type", vs: "attribute vec4 a; uniform vec4 u; void main() { gl_Position = a * u; }",
		fs: "precision mediump float; uniform vec3 u; void main() { gl_FragColor = u.xyzx; }", want: ""},
	{name: "uniform-precision", vs: "attribute vec4 a; uniform vec4 u; void main() { gl_Position = a * u; }",
		fs: "precision mediump float; uniform vec4 u; void main() { gl_FragColor = u; }", want: "Precisions"},
	{name: "version-mismatch", es3: true, vs: "attribute vec4 a; void main() { gl_Position = a; }",
		fs: "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(1.0); }", want: ""},
	{name: "attrib-binding", vs: "attribute vec4 a; attribute vec4 b; void main() { gl_Position = a + b; }",
		fs: "precision mediump float; void main() { gl_FragColor = vec4(1.0); }", opts: &LinkOptions{AttribBindings: map[string]int{"b": 0, "a": 3}}, ok: true},
	{name: "attrib-alias", vs: "attribute vec4 a; attribute vec4 b; void main() { gl_Position = a + b; }",
		fs: "precision mediump float; void main() { gl_FragColor = vec4(1.0); }", opts: &LinkOptions{AttribBindings: map[string]int{"b": 1, "a": 1}}, want: ""},
	{name: "attrib-too-many", vs: manyAttribs(17), fs: "precision mediump float; void main() { gl_FragColor = vec4(1.0); }", want: ""},
	{name: "attrib-mat4-locations", vs: "attribute mat4 m; attribute vec4 a; void main() { gl_Position = m * a; }",
		fs: "precision mediump float; void main() { gl_FragColor = vec4(1.0); }", ok: true},
	{name: "es3-layout-location-alias", es3: true, vs: "#version 300 es\nlayout(location = 0) in vec4 a; layout(location = 0) in vec4 b; void main() { gl_Position = a + b; }",
		fs: "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(1.0); }", want: ""},
	{name: "es3-flat-mismatch", es3: true, vs: "#version 300 es\nin vec4 a; flat out vec4 v; void main() { v = a; gl_Position = a; }",
		fs: "#version 300 es\nprecision mediump float; in vec4 v; out vec4 c; void main() { c = v; }", want: ""},
	{name: "es3-block-match", es3: true, vs: "#version 300 es\nin vec4 a; uniform B { vec4 x; }; void main() { gl_Position = a * x; }",
		fs: "#version 300 es\nprecision mediump float; uniform B { highp vec4 x; }; out vec4 c; void main() { c = x; }", ok: true},
	{name: "es3-block-mismatch", es3: true, vs: "#version 300 es\nin vec4 a; uniform B { vec4 x; }; void main() { gl_Position = a * x; }",
		fs: "#version 300 es\nprecision mediump float; uniform B { vec3 x; }; out vec4 c; void main() { c = x.xyzx; }", want: ""},
	{name: "es3-tf", es3: true, vs: "#version 300 es\nin vec4 a; out vec4 v; out float w; void main() { v = a; w = a.x; gl_Position = a; }",
		fs:   "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(1.0); }",
		opts: &LinkOptions{TFVaryings: []string{"v", "w", "gl_Position"}, TFInterleaved: true}, ok: true},
	{name: "es3-tf-unknown", es3: true, vs: "#version 300 es\nin vec4 a; void main() { gl_Position = a; }",
		fs:   "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(1.0); }",
		opts: &LinkOptions{TFVaryings: []string{"nope"}}, want: ""},
	{name: "es3-tf-separate-too-many", es3: true, vs: "#version 300 es\nin vec4 a; out vec4 v0; out vec4 v1; out vec4 v2; out vec4 v3; out vec4 v4; void main() { v0 = v1 = v2 = v3 = v4 = a; gl_Position = a; }",
		fs:   "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(1.0); }",
		opts: &LinkOptions{TFVaryings: []string{"v0", "v1", "v2", "v3", "v4"}}, want: ""},
	{name: "es3-fs-input-flat-int", es3: true, vs: "#version 300 es\nin vec4 a; flat out int i; void main() { i = 1; gl_Position = a; }",
		fs: "#version 300 es\nprecision mediump float; flat in int i; out vec4 c; void main() { c = vec4(float(i)); }", ok: true},
	{name: "es1-fragcoord-invariance", vs: "attribute vec4 a; void main() { gl_Position = a; }",
		fs: "precision mediump float; invariant gl_FragCoord; void main() { gl_FragColor = gl_FragCoord; }", want: ""},
	{name: "varying-too-many", vs: manyVaryings(16, true), fs: manyVaryings(16, false), want: ""},
	{name: "varying-max-ok", vs: manyVaryings(15, true), fs: manyVaryings(15, false), ok: true},
	{name: "es3-alias-inactive", es3: true, vs: "#version 300 es\nin vec4 a; in vec4 b; void main() { gl_Position = vec4(0.0); }",
		fs: "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(1.0); }", opts: &LinkOptions{AttribBindings: map[string]int{"a": 2, "b": 2}}, want: "alias"},
	{name: "es1-alias-inactive-ok", vs: "attribute vec4 a; attribute vec4 b; void main() { gl_Position = vec4(0.0); }",
		fs: "precision mediump float; void main() { gl_FragColor = vec4(1.0); }", opts: &LinkOptions{AttribBindings: map[string]int{"a": 2, "b": 2}}, ok: true},
	{name: "struct-varying-es3", es3: true, vs: "#version 300 es\nin vec4 a; struct S { vec4 p; float q; }; out S s; void main() { s.p = a; s.q = 1.0; gl_Position = a; }",
		fs: "#version 300 es\nprecision mediump float; struct S { vec4 p; float q; }; in S s; out vec4 c; void main() { c = s.p * s.q; }", ok: true},
}

func manyAttribs(n int) string {
	var sb strings.Builder
	var sum []string
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, "attribute vec4 a%d;\n", i)
		sum = append(sum, fmt.Sprintf("a%d", i))
	}
	sb.WriteString("void main() { gl_Position = " + strings.Join(sum, " + ") + "; }")
	return sb.String()
}

func manyVaryings(n int, vs bool) string {
	var sb strings.Builder
	if !vs {
		sb.WriteString("precision mediump float;\n")
	} else {
		sb.WriteString("attribute vec4 a;\n")
	}
	var sum []string
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, "varying vec4 v%d;\n", i)
		sum = append(sum, fmt.Sprintf("v%d", i))
	}
	if vs {
		sb.WriteString("void main() { gl_Position = a;")
		for _, s := range sum {
			sb.WriteString(" " + s + " = a;")
		}
		sb.WriteString(" }")
	} else {
		sb.WriteString("void main() { gl_FragColor = " + strings.Join(sum, " + ") + "; }")
	}
	return sb.String()
}

func TestLinkRules(t *testing.T) {
	for _, c := range linkCases {
		t.Run(c.name, func(t *testing.T) {
			o := opts1()
			if c.es3 {
				o = opts2()
			}
			v := Compile(sir.Vertex, c.vs, o)
			f := Compile(sir.Fragment, c.fs, o)
			if !v.OK || !f.OK {
				if c.ok {
					t.Fatalf("compile failed:\n%s\n%s", v.Log, f.Log)
				}
				return
			}
			ln := Link(v, f, c.opts)
			if ln.OK != c.ok {
				t.Fatalf("link OK = %v want %v\n%s", ln.OK, c.ok, ln.Log)
			}
			if !ln.OK {
				if !strings.Contains(ln.Log, "ERROR: ") {
					t.Fatalf("link log without ERROR: %q", ln.Log)
				}
				if c.want != "" && !strings.Contains(ln.Log, c.want) {
					t.Fatalf("link log does not contain %q:\n%s", c.want, ln.Log)
				}
				return
			}
			if err := ln.VS.Verify(); err != nil {
				t.Fatal(err)
			}
			if err := ln.FS.Verify(); err != nil {
				t.Fatal(err)
			}
			if c.opts != nil && c.opts.AttribBindings != nil {
				for _, at := range ln.Attribs {
					if want, ok := c.opts.AttribBindings[at.Name]; ok && at.Location != want {
						t.Fatalf("attrib %s at %d want %d", at.Name, at.Location, want)
					}
				}
			}
		})
	}
}

func TestReflection(t *testing.T) {
	vs := `#version 300 es
layout(location = 2) in vec4 a;
in mat3 m;
uniform Light { vec3 dir; float k; mat4 xf; } light[2];
layout(std140) uniform Params { vec2 sz; int n[3]; };
uniform mat3 nm;
uniform float w[4];
out vec3 v;
void main() { v = m * a.xyz * nm[0] * w[3] + light[1].dir * light[0].k; gl_Position = light[0].xf * a * sz.x * float(n[2]); }`
	fs := `#version 300 es
precision mediump float;
in vec3 v;
uniform mediump sampler2DArray tex;
layout(location = 0) out vec4 c0;
layout(location = 1) out vec4 c1;
void main() { c0 = texture(tex, v); c1 = vec4(v, 1.0); }`
	v := compileOK(t, sir.Vertex, vs, opts2())
	f := compileOK(t, sir.Fragment, fs, opts2())
	ln := Link(v, f, nil)
	if !ln.OK {
		t.Fatal(ln.Log)
	}
	attr := map[string]ActiveAttrib{}
	for _, at := range ln.Attribs {
		attr[at.Name] = at
	}
	if attr["a"].Location != 2 || attr["m"].Location < 0 || (attr["m"].Location <= 2 && attr["m"].Location+3 > 2) {
		t.Fatalf("attribs %+v", ln.Attribs)
	}
	if len(ln.Blocks) != 3 {
		t.Fatalf("blocks %+v", ln.Blocks)
	}
	names := map[string]ActiveBlock{}
	for _, b := range ln.Blocks {
		names[b.Name] = b
	}
	// Light: vec3 dir @0, float k @12, mat4 xf @16 -> 80 bytes.
	if names["Light[0]"].DataSize != 80 || names["Light[1]"].DataSize != 80 {
		t.Fatalf("Light blocks %+v", ln.Blocks)
	}
	// Params: vec2 sz @0, int n[3] @16 stride 16 -> 64 bytes.
	if names["Params"].DataSize != 64 {
		t.Fatalf("Params block %+v", names["Params"])
	}
	uni := map[string]ActiveUniform{}
	for _, u := range ln.Uniforms {
		uni[u.Name] = u
	}
	if u := uni["Light.xf"]; u.BlockOffset != 16 || u.MatrixStride != 16 || u.BlockIndex < 0 {
		t.Fatalf("Light.xf %+v (all %+v)", u, ln.Uniforms)
	}
	if u := uni["n[0]"]; u.BlockOffset != 16 || u.ArrayStride != 16 || u.Size != 3 {
		t.Fatalf("n %+v", u)
	}
	if u := uni["w[0]"]; u.Size != 4 || u.BlockIndex != -1 {
		t.Fatalf("w %+v", u)
	}
	if u := uni["tex"]; u.Type != sir.TSampler2DArray {
		t.Fatalf("tex %+v", u)
	}
	if len(ln.FragOutputs) != 2 {
		t.Fatalf("frag outputs %+v", ln.FragOutputs)
	}
}

func TestBuiltinReflection(t *testing.T) {
	vs := "#version 300 es\nvoid main() { gl_Position = vec4(float(gl_VertexID), gl_DepthRange.near, gl_DepthRange.diff, 1.0); }"
	fs := "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(gl_DepthRange.far); }"
	ln := Link(compileOK(t, sir.Vertex, vs, opts2()), compileOK(t, sir.Fragment, fs, opts2()), nil)
	if !ln.OK {
		t.Fatal(ln.Log)
	}
	if len(ln.Attribs) != 1 || ln.Attribs[0].Name != "gl_VertexID" || ln.Attribs[0].Location != -1 {
		t.Fatalf("attribs %+v", ln.Attribs)
	}
	got := map[string]int{}
	for _, u := range ln.Uniforms {
		got[u.Name] = u.Offset
	}
	for _, n := range []string{"gl_DepthRange.near", "gl_DepthRange.far", "gl_DepthRange.diff"} {
		if _, ok := got[n]; !ok {
			t.Fatalf("missing %s in %+v", n, ln.Uniforms)
		}
	}
	// The values reach the program through the uniform words.
	words := make([]uint32, ln.UniformWords)
	words[got["gl_DepthRange.near"]] = math.Float32bits(0.25)
	words[got["gl_DepthRange.diff"]] = math.Float32bits(0.5)
	e, err := sir.Prepare(ln.VS, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := e.NewMachine()
	if err := m.RunVertex(&sir.Env{Uniforms: words}, 1); err != nil {
		t.Fatal(err)
	}
	for _, o := range e.Outputs {
		if o.Builtin == sir.Position {
			if y, z := m.OutF(o.Rows[1])[0], m.OutF(o.Rows[2])[0]; y != 0.25 || z != 0.5 {
				t.Fatalf("position y,z = %v,%v", y, z)
			}
		}
	}
}
