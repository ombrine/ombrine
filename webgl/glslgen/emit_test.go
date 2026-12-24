package glslgen

import (
	"errors"
	"math"
	"os"
	"strings"
	"testing"

	"browser/platform/gpu/proto"
	"browser/webgl/glsl"
	"browser/webgl/sir"
)

const fsPass3 = "#version 300 es\nprecision highp float;\nin vec4 o;\nout vec4 c;\nvoid main() { c = o; }\n"

// handCases exercise every op family, texture kind, interface feature,
// control flow construct, MRT, TF, UBOs, dynamic arrays and sampler
// arrays.
var handCases = []corpusCase{
	{name: "es1-basic", vs: `attribute vec4 pos;
attribute vec3 nrm;
uniform mat4 mvp;
uniform mat3 nm;
varying vec2 uv;
varying vec3 n;
void main() { uv = pos.xy * 0.5 + 0.5; n = normalize(nm * nrm); gl_Position = mvp * pos; gl_PointSize = 3.0; }`,
		fs: `precision mediump float;
varying vec2 uv;
varying vec3 n;
uniform sampler2D tex;
uniform vec4 tint;
uniform bool flip;
void main() {
	vec4 t = texture2D(tex, flip ? uv.yx : uv);
	t += texture2D(tex, uv, 1.5);
	t += texture2DProj(tex, vec3(uv, 2.0));
	t += texture2DProj(tex, vec4(uv, 0.0, 4.0));
	gl_FragColor = t * tint * max(dot(n, vec3(0.0, 0.0, 1.0)), 0.1);
}`},
	{name: "es1-ext", ext: true, vs: `attribute vec4 a;
varying vec2 v;
varying vec4 w;
void main() { v = a.xy; w = a.wzyx * 2.0; gl_Position = a; }`,
		fs: `#extension GL_OES_standard_derivatives : enable
#extension GL_EXT_frag_depth : enable
#extension GL_EXT_shader_texture_lod : enable
#extension GL_EXT_draw_buffers : require
precision highp float;
varying vec2 v;
varying vec4 w;
uniform sampler2D s;
uniform samplerCube sc;
void main() {
	vec2 d = fwidth(v) + dFdx(v) * 2.0 + dFdy(w.xy);
	vec4 a = texture2DLodEXT(s, v, 1.0) + texture2DProjLodEXT(s, vec3(v, 2.0), 0.5);
	a += texture2DGradEXT(s, v, dFdx(v), dFdy(v)) + textureCubeLodEXT(sc, w.xyz, 2.0) + textureCube(sc, w.xyz);
	a += textureCubeGradEXT(sc, w.xyz, vec3(0.1), vec3(0.2));
	gl_FragData[0] = a + vec4(d, 0.0, 1.0);
	gl_FragData[1] = w;
	gl_FragData[2] = vec4(gl_FragCoord.xy, gl_FrontFacing ? 1.0 : 0.0, gl_PointCoord.x);
	gl_FragDepthEXT = clamp(w.x, 0.0, 1.0);
}`},
	{name: "es1-loop-sampler-array", vs: `attribute vec4 a;
varying vec2 v;
varying float k;
void main() { v = a.xy; k = a.z; gl_Position = a; }`,
		fs: `precision highp float;
varying vec2 v;
varying float k;
uniform sampler2D ss[3];
uniform vec4 col[4];
void main() {
	vec4 s = vec4(0.0);
	for (int i = 0; i < 3; i++) {
		s += texture2D(ss[i], v * float(i + 1)) * col[i];
		if (s.x > k) break;
	}
	int j = int(clamp(k, 0.0, 3.0));
	for (int i = 0; i < 4; i++) { if (i == j) s += col[i]; }
	if (s.w < -100.0) discard;
	gl_FragColor = s;
}`},
	{name: "es3-float-ops", webgl2: true, vs: `#version 300 es
in vec4 a;
in vec4 b;
uniform vec4 u;
out vec4 o;
void main() {
	vec4 r = a + b * u - a / (b + 0.5);
	r += min(a, b) + max(a, u) + clamp(a, b, u) + mix(a, b, 0.3) + mix(a, b, u) + step(a, b) + smoothstep(a, b, u);
	r += mod(a, b) + pow(abs(a), b) + atan(a, b) + atan(a) + sign(a) + floor(a) + ceil(b) + fract(a) + trunc(b);
	r += round(a) + roundEven(b) + sqrt(abs(a)) + inversesqrt(abs(b) + 1.0) + exp(a * 0.1) + exp2(b) + log(abs(a) + 1.0) + log2(abs(b) + 2.0);
	r += sin(a) + cos(b) + tan(a * 0.1) + asin(clamp(a, -1.0, 1.0)) + acos(clamp(b, -1.0, 1.0));
	r += sinh(a * 0.1) + cosh(b * 0.1) + tanh(a) + asinh(b) + acosh(abs(a) + 1.0) + atanh(clamp(b, -0.9, 0.9));
	r += vec4(length(a), distance(a, b), dot(a, b), 0.0) + normalize(b + 0.1) + reflect(a, normalize(b + 0.1)) + refract(a, normalize(b + 0.1), 0.5);
	r += faceforward(a, b, u) + radians(a) + degrees(b) + abs(-a) - (-b);
	r.xyz += cross(a.xyz, b.xyz);
	bvec4 n = isnan(a / b);
	bvec4 i = isinf(a / b);
	r += vec4(n) + vec4(i) * 2.0 + vec4(lessThan(a, b)) + vec4(equal(a, u)) + vec4(notEqual(b, u)) + vec4(greaterThanEqual(a, b));
	r += vec4(any(n) ? 1.0 : 0.0, all(i) ? 1.0 : 0.0, a.x == b.x ? 1.0 : 0.0, a.y >= b.y ? 1.0 : 0.0);
	gl_Position = a;
	o = r;
}`, fs: fsPass3},
	{name: "es3-int-ops", webgl2: true, vs: `#version 300 es
in vec4 a;
in ivec4 ia;
in uvec4 ua;
uniform int k;
uniform uint uk;
flat out ivec4 oi;
flat out uvec4 ou;
out vec4 of;
void main() {
	ivec4 x = ia * 3 + ivec4(a) - ia / (ia - 1) + ia % ivec4(k, 3, -3, 0);
	x += ia / k + (ia << ivec4(1, 33, -1, k)) + (ia >> 2) + (ia & 0xff) + (ia | k) + (ia ^ -1) + ~ia + abs(ia) + sign(ia) - (-ia);
	x += min(ia, k) + max(ia, ivec4(2)) + clamp(ia, -5, 5) + clamp(ia, ivec4(k), ivec4(3));
	uvec4 y = ua * 7u + ua / (ua - 1u) + ua % uvec4(uk, 3u, 0u, 5u) + (ua << 3u) + (ua >> uvec4(1u, 31u, 32u, uk));
	y += min(ua, uk) + max(ua, uvec4(9u)) + clamp(ua, 2u, 100u) + (ua & uk) + (ua | 1u) + (ua ^ 0xffffffffu) + ~ua;
	x += ivec4(lessThan(ia, ivec4(k))) + ivec4(lessThan(ua, uvec4(uk))) + ivec4(ua) + ivec4(a * 1e10) + ivec4(-a * 3e9);
	y += uvec4(a * 1e10) + uvec4(abs(a)) + uvec4(ia) + uvec4(greaterThan(ua, uvec4(5u)));
	of = vec4(x) + vec4(y) + vec4(floatBitsToInt(a)) + vec4(floatBitsToUint(a)) + intBitsToFloat(ia) + uintBitsToFloat(ua);
	uint p = packSnorm2x16(a.xy) ^ packUnorm2x16(a.zw) ^ packHalf2x16(a.xz);
	of += vec4(unpackSnorm2x16(p), unpackUnorm2x16(p)) + vec4(unpackHalf2x16(p), 0.0, 0.0);
	oi = x;
	ou = y;
	gl_Position = a;
}`, fs: `#version 300 es
precision highp float;
precision highp int;
flat in ivec4 oi;
flat in uvec4 ou;
in vec4 of;
layout(location = 0) out vec4 c;
layout(location = 1) out ivec4 ci;
layout(location = 2) out uvec4 cu;
void main() { c = of; ci = oi * 2; cu = ou + 1u; }`},
	{name: "es3-control", webgl2: true, vs: `#version 300 es
in vec4 a;
in int n;
out vec4 o;
float f(float x) { if (x > 2.0) return x * 2.0; for (int i = 0; i < 3; i++) { if (float(i) > x) return float(i); } return x; }
void main() {
	vec4 r = vec4(0.0);
	for (int i = 0; i < 10; i++) { if (i == 2) continue; if (i == n) break; r.x += float(i); }
	int j = 0;
	while (j < n && j < 20) { j++; r.y += 1.0; if (r.y > 5.0) { r.z += 1.0; continue; } }
	do { r.w += 1.0; j--; } while (j > 0);
	switch (n & 3) { case 0: r += 1.0; break; case 1: r -= 1.0; case 2: r *= 2.0; break; default: r = -r; }
	r += vec4(f(a.x), f(a.y), f(a.z), f(a.w));
	gl_Position = a;
	if (a.x > 100.0) { o = vec4(7.0); return; }
	o = r;
}`, fs: `#version 300 es
precision highp float;
in vec4 o;
out vec4 c;
void main() {
	if (o.x < -1000.0) discard;
	vec4 r = o;
	for (int i = 0; i < 4; i++) { for (int k = 0; k < 4; k++) { if (k > i) break; r[i] += r[k]; } }
	if (o.y > 1000.0) { c = vec4(1.0); return; }
	c = r;
}`},
	{name: "es3-mrt-arrays", webgl2: true, vs: `#version 300 es
in vec4 a;
out vec4 v[2];
out mat3 m;
centroid out vec2 cv;
flat out int fi[2];
struct S { vec3 p; float q; };
out S s;
void main() {
	v[0] = a; v[1] = a * 2.0; m = mat3(a.x, a.y, a.z, a.w, 1.0, 2.0, 3.0, 4.0, 5.0); cv = a.zw; fi[0] = int(a.x); fi[1] = 7;
	s.p = a.xyz; s.q = a.w;
	gl_Position = a;
}`, fs: `#version 300 es
precision highp float;
precision highp int;
in vec4 v[2];
in mat3 m;
centroid in vec2 cv;
flat in int fi[2];
struct S { vec3 p; float q; };
in S s;
layout(location = 0) out vec4 o[2];
layout(location = 2) out ivec2 oi;
layout(location = 3) out float of;
void main() {
	o[0] = v[0] + vec4(m[1], 0.0) + vec4(s.p, s.q);
	o[1] = v[1] * vec4(cv, 1.0, 1.0) + vec4(m * vec3(1.0, 2.0, 3.0), 0.0);
	oi = ivec2(fi[0], fi[1]);
	of = gl_FragCoord.x + float(gl_FrontFacing) + gl_PointCoord.y;
	gl_FragDepth = v[0].x * 0.5;
}`},
	{name: "es3-attribs", webgl2: true, vs: `#version 300 es
layout(location = 0) in vec3 position;
layout(location = 1) in vec4 instanceColor;
layout(location = 2) in mat4 instanceMatrix;
layout(location = 6) in ivec2 ids;
layout(location = 7) in uint flags;
in mat2x3 m23;
out vec4 vColor;
flat out int vId;
void main() {
	vColor = instanceColor + vec4(m23 * vec2(1.0, 2.0), float(flags & 3u));
	vId = gl_InstanceID * 1000 + gl_VertexID + ids.x - ids.y;
	gl_Position = instanceMatrix * vec4(position, 1.0);
	gl_PointSize = 2.0;
}`, fs: `#version 300 es
precision highp float;
in vec4 vColor;
flat in int vId;
out vec4 c;
void main() { c = vColor + float(vId); }`},
	{name: "es3-ubo", webgl2: true, vs: `#version 300 es
in vec4 a;
in int idx;
layout(std140) uniform Camera { mat4 view; mat4 proj; vec4 eye; float scale[4]; ivec2 iv; };
layout(std140) uniform Lights { vec4 pos[8]; layout(row_major) mat3 rm; uvec3 bits; } lights;
out vec4 o;
void main() {
	int k = idx & 7;
	o = lights.pos[k] + lights.pos[idx] + vec4(lights.rm * a.xyz, scale[idx & 3]) + vec4(lights.bits, 1.0) + vec4(iv, 0.0, 0.0);
	gl_Position = proj * view * a + eye;
}`, fs: `#version 300 es
precision highp float;
precision highp int;
in vec4 o;
layout(std140) uniform Lights { vec4 pos[8]; layout(row_major) mat3 rm; uvec3 bits; } lights;
uniform F { vec4 tint; } blocks[2];
out vec4 c;
void main() { c = o * lights.pos[2] + blocks[0].tint - blocks[1].tint; }`},
	{name: "es3-dyn-arrays", webgl2: true, vs: `#version 300 es
in vec4 a;
in ivec2 ix;
uniform vec4 uarr[6];
uniform ivec3 iarr[3];
uniform mat2 marr[2];
out vec4 o;
struct L { vec3 c; int n; };
void main() {
	float f[5];
	int g[4];
	L ls[3];
	for (int i = 0; i < 5; i++) f[i] = a[i & 3] * float(i);
	for (int i = 0; i < 4; i++) g[i] = ix.x * i;
	for (int i = 0; i < 3; i++) { ls[i].c = a.xyz * float(i); ls[i].n = i - ix.y; }
	int k = ix.x;
	f[k] = 42.0;
	g[ix.y] += 3;
	o = vec4(f[k + 1], float(g[k]), ls[k].c.y + float(ls[ix.y].n), f[4]) + uarr[k] + vec4(iarr[ix.y], 1.0) + vec4(marr[k][1], marr[1][k]);
	gl_Position = a;
}`, fs: fsPass3},
	{name: "es3-textures-fs", webgl2: true, vs: `#version 300 es
in vec4 a;
out vec4 t;
void main() { t = a; gl_Position = a; }`,
		fs: `#version 300 es
precision highp float;
precision highp int;
precision highp sampler3D;
precision highp sampler2DArray;
precision highp sampler2DShadow;
precision highp samplerCubeShadow;
precision highp sampler2DArrayShadow;
precision highp isampler2D;
precision highp usampler3D;
precision highp isampler2DArray;
precision highp usamplerCube;
in vec4 t;
uniform sampler2D s2;
uniform sampler3D s3;
uniform samplerCube sc;
uniform sampler2DArray sa;
uniform sampler2DShadow ss;
uniform samplerCubeShadow scs;
uniform sampler2DArrayShadow sas;
uniform isampler2D is2;
uniform usampler3D us3;
uniform isampler2DArray isa;
uniform usamplerCube usc;
layout(location = 0) out vec4 c;
layout(location = 1) out ivec4 ci;
void main() {
	vec4 r = texture(s2, t.xy) + texture(s2, t.xy, 0.5) + textureOffset(s2, t.xy, ivec2(1, -2)) + textureOffset(s2, t.xy, ivec2(-8, 7), 1.0);
	r += textureLod(s2, t.xy, 2.0) + textureLodOffset(s2, t.xy, 1.0, ivec2(3, 0)) + textureGrad(s2, t.xy, dFdx(t.xy), dFdy(t.xy));
	r += textureGradOffset(s2, t.xy, vec2(0.1), vec2(0.2), ivec2(0, 1)) + textureProj(s2, t.xyz) + textureProj(s2, t) + textureProjLod(s2, t.xyz, 1.0);
	r += textureProjOffset(s2, t.xyz, ivec2(1, 1)) + textureProjGrad(s2, t, vec2(0.1), vec2(0.3)) + textureProjLodOffset(s2, t, 0.5, ivec2(2, 2));
	r += texture(s3, t.xyz) + textureLod(s3, t.xyz, 1.0) + textureOffset(s3, t.xyz, ivec3(1, 2, 3)) + textureGrad(s3, t.xyz, vec3(0.1), vec3(0.2)) + textureProj(s3, t);
	r += texture(sc, t.xyz) + textureLod(sc, t.xyz, 1.5) + textureGrad(sc, t.xyz, vec3(0.1), vec3(0.2)) + texture(sc, t.xyz, -1.0);
	r += texture(sa, t.xyz) + textureLod(sa, t.xyz, 2.0) + textureOffset(sa, t.xyz, ivec2(-1, 1)) + textureGrad(sa, t.xyz, vec2(0.1), vec2(0.1));
	float sh = texture(ss, t.xyz) + texture(ss, t.xyz, 1.0) + textureLod(ss, t.xyz, 0.0) + textureOffset(ss, t.xyz, ivec2(1, 0)) + textureProj(ss, t);
	sh += texture(scs, t) + texture(scs, t, 0.5) + textureGrad(scs, t, vec3(0.1), vec3(0.2)) + texture(sas, t) + textureGrad(sas, t, vec2(0.1), vec2(0.2));
	sh += textureGradOffset(sas, t, vec2(0.1), vec2(0.2), ivec2(1, 2)) + textureGradOffset(ss, t.xyz, vec2(0.1), vec2(0.2), ivec2(1, 2));
	sh += textureProjLod(ss, t, 1.0) + textureLodOffset(ss, t.xyz, 1.0, ivec2(0, 1));
	ivec2 p = ivec2(t.xy * 10.0);
	int l = int(t.z * 3.0);
	ivec4 i = texelFetch(is2, p, l) + texelFetchOffset(is2, p, l, ivec2(1, -1)) + texture(is2, t.xy) + ivec4(texture(us3, t.xyz));
	i += texelFetch(isa, ivec3(p, 2), 0) + texelFetchOffset(isa, ivec3(p, 1), 1, ivec2(-1, 2)) + ivec4(texelFetch(us3, ivec3(p, 1), l));
	i += ivec4(texture(usc, t.xyz)) + ivec4(textureLod(usc, t.xyz, 1.0)) + textureOffset(isa, t.xyz, ivec2(1, 1));
	i.xy += textureSize(s2, l) + textureSize(sc, 0) + textureSize(ss, 1) + textureSize(scs, l) + textureSize(is2, 2) + textureSize(usc, -1);
	i.xyz += textureSize(s3, l) + textureSize(sa, 1) + textureSize(sas, 0) + textureSize(us3, 5) + textureSize(isa, l);
	c = r + vec4(sh);
	ci = i;
}`},
	{name: "es3-textures-vs", webgl2: true, vs: `#version 300 es
precision highp sampler2DShadow;
in vec4 a;
uniform sampler2D s2;
uniform samplerCube sc;
uniform sampler2DShadow ss;
uniform highp isampler2D is2;
out vec4 o;
void main() {
	o = texture(s2, a.xy) + textureLod(s2, a.xy, 1.0) + texture(sc, a.xyz) + vec4(texture(ss, a.xyz)) + vec4(texelFetch(is2, ivec2(a.zw), 0));
	o += textureGrad(s2, a.xy, vec2(0.5), vec2(0.25)) + vec4(vec2(textureSize(s2, 0)), 0.0, 0.0);
	gl_Position = a;
}`, fs: `#version 300 es
precision highp float;
in vec4 o;
uniform sampler2D s2;
out vec4 c;
void main() { c = o + texture(s2, o.xy); }`},
	{name: "es3-tf-interleaved", webgl2: true, tf: []string{"v", "gl_Position", "w[1]", "k", "w"}, tfInt: true, vs: `#version 300 es
in vec4 a;
out vec3 v;
out float w[3];
flat out ivec2 k;
void main() { v = a.xyz * 2.0; w[0] = a.x; w[1] = a.y; w[2] = a.z; k = ivec2(a.zw); gl_Position = a.wzyx; }`,
		fs: `#version 300 es
precision highp float;
in vec3 v;
out vec4 c;
void main() { c = vec4(v, 1.0); }`},
	{name: "es3-tf-separate", webgl2: true, tf: []string{"m", "gl_Position", "u"}, vs: `#version 300 es
in vec4 a;
out mat2 m;
flat out uint u;
void main() { m = mat2(a); u = uint(abs(a.x)); gl_Position = a; }`,
		fs: `#version 300 es
precision highp float;
out vec4 c;
void main() { c = vec4(1.0); }`},
	{name: "es3-dyn-sampler-index", webgl2: true, vs: `#version 300 es
in vec4 a;
out vec2 uv;
void main() { uv = a.xy; gl_Position = a; }`,
		fs: `#version 300 es
precision highp float;
in vec2 uv;
uniform sampler2D tx[4];
uniform samplerCube cubes[2];
out vec4 c;
void main() {
	vec4 s = vec4(0.0);
	s += texture(tx[0], uv) + texture(tx[1], uv + 1.0) + texture(tx[3], uv * 2.0);
	s += textureLod(cubes[0], vec3(uv, 1.0), 0.0) + textureLod(cubes[1], vec3(uv, 1.0), 1.0);
	c = s + texture(tx[2], uv);
}`},
	{name: "es1-many-uniforms", vs: `attribute vec4 a;
uniform mat4 boneMatrices[16];
uniform mat4 mvp;
attribute vec4 skinIndex;
attribute vec4 skinWeight;
void main() {
	mat4 skin = boneMatrices[int(skinIndex.x)] * skinWeight.x + boneMatrices[int(skinIndex.y)] * skinWeight.y
		+ boneMatrices[int(skinIndex.z)] * skinWeight.z + boneMatrices[int(skinIndex.w)] * skinWeight.w;
	gl_Position = mvp * skin * a;
}`, fs: "precision mediump float;\nuniform vec4 c;\nvoid main() { gl_FragColor = c; }\n"},
	{name: "es1-struct-uniforms", vs: `attribute vec4 a;
struct PointLight { vec3 position; vec3 color; float distance; float decay; };
uniform PointLight pointLights[2];
varying vec3 col;
void main() {
	col = vec3(0.0);
	for (int i = 0; i < 2; i++) col += pointLights[i].color * pointLights[i].distance / (1.0 + pointLights[i].decay) + pointLights[i].position;
	gl_Position = a;
}`, fs: "precision mediump float;\nvarying vec3 col;\nvoid main() { gl_FragColor = vec4(col, 1.0); }\n"},
}

func TestHandCorpus(t *testing.T) {
	for _, c := range handCases {
		t.Run(c.name, func(t *testing.T) {
			l := c.link()
			if l == nil {
				o := compileOpts(c.webgl2, c.ext)
				vs := glsl.Compile(sir.Vertex, c.vs, o)
				fs := glsl.Compile(sir.Fragment, c.fs, o)
				msg := vs.Log + fs.Log
				if vs.OK && fs.OK {
					var lo *glsl.LinkOptions
					if len(c.tf) > 0 {
						lo = &glsl.LinkOptions{TFVaryings: c.tf, TFInterleaved: c.tfInt}
					}
					msg = glsl.Link(vs, fs, lo).Log
				}
				t.Fatalf("case does not link:\n%s", msg)
			}
			p, err := diffProgram(l, nil, c.tfInt, 1, 6)
			if err != nil {
				dump := ""
				if p != nil {
					dump = "\n--- VS ---\n" + numbered(p.VS) + "\n--- FS ---\n" + numbered(p.FS)
				}
				t.Fatalf("%v%s", err, dump)
			}
		})
	}
}

// runCorpus runs the differential check over cases and reports counts.
func runCorpus(t *testing.T, cases []corpusCase, rounds int) {
	t.Helper()
	var ok, unsupported, tooLarge, failed int
	for i, c := range cases {
		l := c.link()
		if l == nil {
			continue
		}
		p, err := diffProgram(l, nil, c.tfInt, int64(i)+1, rounds)
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrUnsupported):
			unsupported++
		case errors.Is(err, ErrTooLarge):
			tooLarge++
		default:
			failed++
			if failed <= 10 {
				dump := ""
				if p != nil && failed <= 3 {
					dump = "\n--- VS ---\n" + numbered(p.VS) + "\n--- FS ---\n" + numbered(p.FS)
				}
				t.Errorf("%s: %v\n--- original VS ---\n%s\n--- original FS ---\n%s%s", c.name, err, c.vs, c.fs, dump)
			}
		}
	}
	t.Logf("%d cases: %d ok, %d unsupported, %d too large, %d failed", len(cases), ok, unsupported, tooLarge, failed)
}

func TestGLSLTestCorpus(t *testing.T) {
	cases := glslTestCorpus(t)
	if len(cases) < 100 {
		t.Fatalf("only %d corpus cases extracted from webgl/glsl tests", len(cases))
	}
	runCorpus(t, cases, 2)
}

func TestFuzzCorpus(t *testing.T) {
	var cases []corpusCase
	for _, d := range []string{"../glsl/testdata/fuzz", "testdata/fuzz/FuzzEmitGLSL"} {
		cases = append(cases, fuzzCorpusDir(d, 1<<20)...)
	}
	if dir := os.Getenv("GLSLGEN_CORPUS"); dir != "" {
		ext := fuzzCorpusDir(dir, 1<<20)
		t.Logf("%d cases from %s", len(ext), dir)
		cases = append(cases, ext...)
	}
	runCorpus(t, cases, 2)
}

// TestTextHygiene checks that no page identifier, comment or preprocessor
// directive reaches the emitted text.
func TestTextHygiene(t *testing.T) {
	c := corpusCase{name: "hygiene", webgl2: true, vs: `#version 300 es
// comment_in_vs
#define SECRET_MACRO 1.0
in vec4 secretAttribute;
uniform vec4 secretUniform;
layout(std140) uniform SecretBlock { vec4 secretMember; };
out vec4 secretVarying;
void secretFunction(inout vec4 x) { x *= SECRET_MACRO; }
void main() { vec4 secretLocal = secretAttribute * secretUniform + secretMember; secretFunction(secretLocal); secretVarying = secretLocal; gl_Position = secretLocal; }`,
		fs: `#version 300 es
/* comment_in_fs */
precision highp float;
in vec4 secretVarying;
uniform sampler2D secretSampler;
out vec4 secretOutput;
void main() { secretOutput = texture(secretSampler, secretVarying.xy); }`}
	l := c.link()
	if l == nil {
		t.Fatal("hygiene case does not link")
	}
	p, err := Emit(l, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{p.VS, p.FS} {
		low := strings.ToLower(src)
		for _, bad := range []string{"secret", "comment", "//", "/*", "#define", "#extension", "#pragma", "#line"} {
			if strings.Contains(low, bad) {
				t.Fatalf("emitted text contains %q:\n%s", bad, src)
			}
		}
		if strings.Count(src, "#") != 1 || !strings.HasPrefix(src, "#version 300 es\n") {
			t.Fatalf("emitted text has preprocessor directives besides #version:\n%s", src)
		}
		for _, r := range src {
			if r > 0x7e || (r < 0x20 && r != '\n') {
				t.Fatalf("emitted text has character %U", r)
			}
		}
	}
	if len(p.Samplers) != 1 || p.Samplers[0].Type != sir.TSampler2D || p.Blocks != 1 {
		t.Fatalf("reflection: %+v", p)
	}
}

// TestLoopCap: an endless loop terminates in the emitted program.
func TestLoopCap(t *testing.T) {
	c := corpusCase{name: "endless", webgl2: true, vs: `#version 300 es
in vec4 a;
out vec4 o;
void main() { float s = 0.0; while (a.x < 1e30) { s += 1.0; for (;;) { s += 0.5; } } o = vec4(s); gl_Position = a; }`, fs: fsPass3}
	l := c.link()
	if l == nil {
		t.Fatal("endless case does not link")
	}
	p, err := Emit(l, &Options{MaxLoopIterations: 100, MaxTotalIterations: 1000})
	if err != nil {
		t.Fatal(err)
	}
	l2, err := recompile(p, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, numbered(p.VS))
	}
	d := newDiffEnv(l2, 1, false)
	env := &sir.Env{Uniforms: make([]uint32, l2.UniformWords)}
	r, err := d.run(l2.VS, env, true)
	if err != nil {
		t.Fatalf("capped program did not finish: %v", err)
	}
	// inner loop: 100 iterations of 0.5 per outer iteration until the
	// total of 1000 is reached
	var o *sir.IOVar
	for i := range r.e.Outputs {
		if r.e.Outputs[i].Name == "_v0" {
			o = &r.e.Outputs[i]
		}
	}
	if o == nil {
		t.Fatal("no output")
	}
	got := r.m.OutF(o.Rows[0])[0]
	if got <= 0 || got > 1000 {
		t.Fatalf("capped sum %v", got)
	}
}

func TestEmitErrors(t *testing.T) {
	if _, err := Emit(nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil: %v", err)
	}
	if _, err := Emit(&glsl.Linked{}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("not linked: %v", err)
	}
	vs := sir.NewBuilder(sir.Vertex)
	vs.Uniform("big", sir.TVec4, 4*(proto.MaxUniformVec4+1))
	fs := sir.NewBuilder(sir.Fragment)
	fs.P.UniformWords = vs.P.UniformWords
	l := &glsl.Linked{OK: true, VS: vs.Program(), FS: fs.Program(), UniformWords: vs.P.UniformWords}
	if _, err := Emit(l, nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too many uniforms: %v", err)
	}
	// textureLod on a samplerCubeShadow is not expressible.
	vs = sir.NewBuilder(sir.Vertex)
	slot := vs.Sampler("s", sir.TSamplerCubeShadow)
	op := sir.NewTexOp(sir.TexSampleLod, slot)
	op.Coord = []sir.Reg{vs.FConst(1), vs.FConst(2), vs.FConst(3)}
	op.Ref, op.Lod = vs.FConst(0.5), vs.FConst(1)
	vs.Tex(op)
	fs = sir.NewBuilder(sir.Fragment)
	fs.P.UniformWords = vs.P.UniformWords
	l = &glsl.Linked{OK: true, VS: vs.Program(), FS: fs.Program(), UniformWords: vs.P.UniformWords}
	if _, err := Emit(l, nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("textureLod(samplerCubeShadow): %v", err)
	}
}

func TestFconst(t *testing.T) {
	cases := map[float32]string{1: "1.0", 0: "0.0", 1.5: "1.5", 1e10: "1.0e+10", -2.5: "-2.5", 0.1: "1.0e-01"}
	for f, want := range cases {
		if got := fconst(math.Float32bits(f)); got != want {
			t.Errorf("fconst(%v) = %q want %q", f, got, want)
		}
	}
}

// TestDump prints the emitted text of the hand case named by
// GLSLGEN_DUMP (debugging aid).
func TestDump(t *testing.T) {
	name := os.Getenv("GLSLGEN_DUMP")
	if name == "" {
		t.Skip("GLSLGEN_DUMP not set")
	}
	for _, c := range handCases {
		if c.name != name {
			continue
		}
		l := c.link()
		if l == nil {
			t.Fatal("does not link")
		}
		p, err := Emit(l, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("--- VS ---\n%s\n--- FS ---\n%s\n%+v %+v", p.VS, p.FS, p.Samplers, p.TFVaryings)
	}
}
