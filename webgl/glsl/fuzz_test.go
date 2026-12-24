package glsl

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/webgl/sir"
)

// Fuzz properties: no panic (debugPanics is on in tests, so internal
// errors panic too), bounded time, every failure has an ERROR log line, and
// every accepted program lowers to sir Programs that pass Verify and
// Prepare and run one batch under a budget without crashing.

const fuzzTimeLimit = 10 * time.Second

func fuzzOptions(flags uint8) *Options {
	o := &Options{WebGL2: flags&2 != 0}
	if flags&4 != 0 {
		o.Extensions = map[string]bool{"OES_standard_derivatives": true, "EXT_frag_depth": true,
			"EXT_shader_texture_lod": true, "WEBGL_draw_buffers": true}
	}
	if flags&8 != 0 {
		// Small limits reach the limit paths quickly.
		o.Limits = Limits{MaxVertexUniformVectors: 8, MaxFragmentUniformVectors: 8, MaxVaryingVectors: 4,
			MaxExpressionComplexity: 16, MaxCallStackDepth: 4, MaxStatementDepth: 8, MaxFunctionParameters: 4,
			MaxMacroTokens: 1000, MaxMacroDepth: 8, MaxTokens: 4000, MaxPrivateScalars: 256,
			MaxVariableScalars: 256, MaxInlinedInstructions: 2000}
	}
	return o
}

func fuzzStage(flags uint8) sir.Stage {
	if flags&1 != 0 {
		return sir.Fragment
	}
	return sir.Vertex
}

func FuzzPreprocess(f *testing.F) {
	for _, s := range fuzzSeeds() {
		f.Add(s, uint8(0))
		f.Add(s, uint8(2))
	}
	f.Add("#define A(x) x x\n#define B A(A(A(A(1))))\nB B B", uint8(0))
	f.Add("#if defined(X) || (1 << 31) / -1\n#endif", uint8(0))
	f.Add("#define m(a)\n#define a m((a)\na)", uint8(1))
	f.Fuzz(func(t *testing.T, src string, flags uint8) {
		o := fuzzOptions(flags)
		o.Limits.fill()
		log := &logger{}
		start := time.Now()
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(bailout); !ok {
						panic(r)
					}
				}
			}()
			stage := stVertex
			if flags&1 != 0 {
				stage = stFragment
			}
			p := newPP(src, o, stage, log)
			toks := p.run()
			if len(toks) > o.Limits.MaxTokens+1 {
				t.Fatalf("%d tokens past the cap %d", len(toks), o.Limits.MaxTokens)
			}
		}()
		if d := time.Since(start); d > fuzzTimeLimit {
			t.Fatalf("preprocessing took %v", d)
		}
	})
}

func FuzzCompile(f *testing.F) {
	for _, s := range fuzzSeeds() {
		for _, fl := range []uint8{0, 1, 2, 3, 5} {
			f.Add(s, fl)
		}
	}
	f.Fuzz(func(t *testing.T, src string, flags uint8) {
		o := fuzzOptions(flags)
		start := time.Now()
		sh := Compile(fuzzStage(flags), src, o)
		if d := time.Since(start); d > fuzzTimeLimit {
			t.Fatalf("compile took %v", d)
		}
		if !sh.OK {
			if !strings.Contains(sh.Log, "ERROR: ") {
				t.Fatalf("failed compile without ERROR line: %q", sh.Log)
			}
			return
		}
		var vs, fs *Shader
		if sh.Stage == sir.Vertex {
			vs = sh
			fs = Compile(sir.Fragment, partnerFS(sh), o)
		} else {
			fs = sh
			vs = Compile(sir.Vertex, partnerVS(sh), o)
		}
		if !vs.OK || !fs.OK {
			t.Fatalf("partner shader failed:\n%s%s\npartner source:\n%s", vs.Log, fs.Log, partnerSrc(sh))
		}
		checkLink(t, vs, fs, nil)
	})
}

func FuzzLink(f *testing.F) {
	pairs := fuzzPairs()
	for _, p := range pairs {
		f.Add(p[0], p[1], uint8(0))
		f.Add(p[0], p[1], uint8(2))
	}
	f.Fuzz(func(t *testing.T, vsrc, fsrc string, flags uint8) {
		o := fuzzOptions(flags &^ 1)
		vs := Compile(sir.Vertex, vsrc, o)
		fs := Compile(sir.Fragment, fsrc, o)
		if !vs.OK || !fs.OK {
			return
		}
		var lo *LinkOptions
		if flags&16 != 0 {
			lo = &LinkOptions{TFVaryings: tfNames(vs), TFInterleaved: flags&32 != 0}
		}
		checkLink(t, vs, fs, lo)
	})
}

func tfNames(vs *Shader) []string {
	var names []string
	for _, v := range vs.unit.vars {
		if v.storage == sqVaryingOut {
			names = append(names, v.name)
		}
	}
	return append(names, "gl_Position")
}

func checkLink(t *testing.T, vs, fs *Shader, lo *LinkOptions) {
	t.Helper()
	start := time.Now()
	ln := Link(vs, fs, lo)
	if d := time.Since(start); d > fuzzTimeLimit {
		t.Fatalf("link took %v", d)
	}
	if !ln.OK {
		if !strings.Contains(ln.Log, "ERROR: ") {
			t.Fatalf("failed link without ERROR line: %q", ln.Log)
		}
		return
	}
	for _, p := range []*sir.Program{ln.VS, ln.FS} {
		if err := p.Verify(); err != nil {
			t.Fatalf("accepted program fails Verify: %v", err)
		}
		e, err := sir.Prepare(p, nil)
		if err != nil {
			t.Fatalf("accepted program fails Prepare: %v", err)
		}
		env := &sir.Env{Uniforms: make([]uint32, ln.UniformWords), Blocks: make([][]byte, len(p.Blocks)),
			Budget: sir.NewBudget(1<<20, time.Second)}
		m := e.NewMachine()
		if p.Stage == sir.Vertex {
			err = m.RunVertex(env, 4)
		} else {
			_, err = m.RunFragment(env, 1, 0xF)
		}
		if err != nil && err != sir.ErrBudget {
			t.Fatalf("run: %v", err)
		}
	}
}

func partnerSrc(sh *Shader) string {
	if sh.Stage == sir.Vertex {
		return partnerFS(sh)
	}
	return partnerVS(sh)
}

// partnerFS returns a fragment shader that links with any vertex shader of
// the same version (it reads no varyings).
func partnerFS(vs *Shader) string {
	if vs.Version == 300 {
		return "#version 300 es\nprecision mediump float;\nout vec4 c;\nvoid main() { c = vec4(1.0); }\n"
	}
	return "precision mediump float;\nvoid main() { gl_FragColor = vec4(1.0); }\n"
}

// partnerVS returns a vertex shader declaring every varying the fragment
// shader reads.
func partnerVS(fs *Shader) string {
	var sb, defs strings.Builder
	done := map[*structType]bool{}
	var defStruct func(st *structType)
	defStruct = func(st *structType) {
		if st == nil || done[st] {
			return
		}
		done[st] = true
		for _, f := range st.fields {
			defStruct(f.t.st)
		}
		if st.name == "" {
			return // defined inline in the declaration
		}
		fmt.Fprintf(&defs, "%s;\n", structSrc(st))
	}
	es3 := fs.Version == 300
	if es3 {
		sb.WriteString("#version 300 es\n")
	}
	var body strings.Builder
	for _, v := range fs.unit.vars {
		if v.storage != sqVaryingIn {
			continue
		}
		defStruct(v.t.st)
		q := "varying "
		if es3 {
			q = "out "
			if v.interp == interpFlat {
				q = "flat out "
			} else if v.centroid {
				q = "centroid out "
			}
		}
		if v.invariant {
			q = "invariant " + q
		}
		fmt.Fprintf(&body, "%s%s;\n", q, declSrc(v.t, v.name))
	}
	sb.WriteString(defs.String())
	sb.WriteString(body.String())
	if !es3 {
		sb.WriteString("invariant gl_Position;\ninvariant gl_PointSize;\n")
	}
	sb.WriteString("void main() { gl_Position = vec4(0.0); }\n")
	return sb.String()
}

func structSrc(st *structType) string {
	s := "struct " + st.name + " {"
	for _, f := range st.fields {
		s += " " + declSrc(f.t, f.name) + ";"
	}
	return s + " }"
}

func declSrc(t Type, name string) string {
	e := t
	e.arr = 0
	s := e.String() + " " + name
	if e.st != nil && e.st.name == "" {
		s = structSrc(e.st) + " " + name
	}
	if t.arr > 0 {
		s += fmt.Sprintf("[%d]", t.arr)
	}
	return s
}

// fuzzSeeds are shaders in the style of real WebGL content (scene graphs,
// map renderers, post-processing) plus the rule and golden test sources.
func fuzzSeeds() []string {
	seeds := []string{
		vs1, fs1,
		// Phong vertex shader (scene-graph style).
		`precision highp float;
attribute vec3 position;
attribute vec3 normal;
attribute vec2 uv;
uniform mat4 modelViewMatrix;
uniform mat4 projectionMatrix;
uniform mat3 normalMatrix;
varying vec3 vNormal;
varying vec3 vViewPosition;
varying vec2 vUv;
#define USE_UV
void main() {
#ifdef USE_UV
	vUv = uv;
#endif
	vec4 mvPosition = modelViewMatrix * vec4(position, 1.0);
	vViewPosition = -mvPosition.xyz;
	vNormal = normalize(normalMatrix * normal);
	gl_Position = projectionMatrix * mvPosition;
}`,
		`precision mediump float;
#define NUM_POINT_LIGHTS 2
struct PointLight { vec3 position; vec3 color; float distance; float decay; };
uniform PointLight pointLights[NUM_POINT_LIGHTS];
uniform vec3 diffuse;
uniform float shininess;
uniform sampler2D map;
varying vec3 vNormal;
varying vec3 vViewPosition;
varying vec2 vUv;
float punctualLightIntensityToIrradianceFactor(float lightDistance, float cutoffDistance, float decayExponent) {
	if (decayExponent > 0.0) {
		return pow(clamp(-lightDistance / cutoffDistance + 1.0, 0.0, 1.0), decayExponent);
	}
	return 1.0;
}
void main() {
	vec3 normal = normalize(vNormal);
	vec3 viewDir = normalize(vViewPosition);
	vec3 outgoing = vec3(0.0);
	for (int i = 0; i < NUM_POINT_LIGHTS; i++) {
		vec3 lVector = pointLights[i].position + vViewPosition;
		vec3 lightDir = normalize(lVector);
		float att = punctualLightIntensityToIrradianceFactor(length(lVector), pointLights[i].distance, pointLights[i].decay);
		float dotNL = max(dot(normal, lightDir), 0.0);
		vec3 h = normalize(lightDir + viewDir);
		float spec = pow(max(dot(normal, h), 0.0), shininess);
		outgoing += (diffuse * dotNL + spec) * pointLights[i].color * att;
	}
	vec4 texel = texture2D(map, vUv);
	gl_FragColor = vec4(outgoing * texel.rgb, texel.a);
}`,
		// Map renderer line shader.
		`#define scale 0.015873016
attribute vec2 a_pos_normal;
attribute vec4 a_data;
uniform mat4 u_matrix;
uniform mediump float u_ratio;
uniform vec2 u_units_to_pixels;
uniform lowp float u_device_pixel_ratio;
varying vec2 v_normal;
varying vec2 v_width2;
varying float v_gamma_scale;
uniform lowp float u_opacity;
uniform mediump float u_width;
void main() {
	vec2 a_extrude = a_data.xy - 128.0;
	float a_direction = mod(a_data.z, 4.0) - 1.0;
	vec2 pos = floor(a_pos_normal * 0.5);
	mediump vec2 normal = a_pos_normal - 2.0 * pos;
	normal.y = normal.y * 2.0 - 1.0;
	v_normal = normal;
	float halfwidth = u_width / 2.0;
	float outset = halfwidth + (halfwidth == 0.0 ? 0.0 : 1.0 / u_device_pixel_ratio);
	mediump vec2 dist = outset * a_extrude * scale;
	vec4 projected_extrude = u_matrix * vec4(dist / u_ratio, 0.0, 0.0);
	gl_Position = u_matrix * vec4(pos, 0.0, 1.0) + projected_extrude;
	float extrude_length_without_perspective = length(dist);
	float extrude_length_with_perspective = length(projected_extrude.xy / gl_Position.w * u_units_to_pixels);
	v_gamma_scale = extrude_length_without_perspective / extrude_length_with_perspective;
	v_width2 = vec2(outset, 0.0);
}`,
		`precision mediump float;
uniform lowp float u_device_pixel_ratio;
uniform highp vec4 u_color;
uniform lowp float u_blur;
varying vec2 v_width2;
varying vec2 v_normal;
varying float v_gamma_scale;
void main() {
	float dist = length(v_normal) * v_width2.s;
	float blur2 = (u_blur + 1.0 / u_device_pixel_ratio) * v_gamma_scale;
	float alpha = clamp(min(dist - (v_width2.t - blur2), v_width2.s - dist) / blur2, 0.0, 1.0);
	gl_FragColor = u_color * alpha;
#ifdef OVERDRAW_INSPECTOR
	gl_FragColor = vec4(1.0);
#endif
}`,
		// Gaussian blur post-processing.
		`precision mediump float;
uniform sampler2D tDiffuse;
uniform vec2 delta;
varying vec2 vUv;
void main() {
	vec4 sum = vec4(0.0);
	float weights[5];
	weights[0] = 0.227; weights[1] = 0.194; weights[2] = 0.121; weights[3] = 0.054; weights[4] = 0.016;
	sum += texture2D(tDiffuse, vUv) * weights[0];
	for (int i = 1; i < 5; i++) {
		vec2 off = delta * float(i);
		sum += texture2D(tDiffuse, vUv + off) * weights[i];
		sum += texture2D(tDiffuse, vUv - off) * weights[i];
	}
	gl_FragColor = sum;
}`,
		// ES3 instanced rendering with a uniform block.
		`#version 300 es
layout(location = 0) in vec3 position;
layout(location = 1) in vec4 instanceColor;
layout(location = 2) in mat4 instanceMatrix;
layout(std140) uniform Camera { mat4 view; mat4 proj; vec4 eye; };
out vec4 vColor;
flat out int vId;
void main() {
	vColor = instanceColor;
	vId = gl_InstanceID;
	gl_Position = proj * view * instanceMatrix * vec4(position, 1.0);
}`,
		`#version 300 es
precision highp float;
precision highp int;
in vec4 vColor;
flat in int vId;
uniform highp sampler2DArray layers;
uniform lowp usampler2D ids;
layout(location = 0) out vec4 outColor;
layout(location = 1) out uvec4 outId;
void main() {
	vec4 t = texture(layers, vec3(gl_FragCoord.xy / 512.0, float(vId % 4)));
	uvec4 id = texelFetch(ids, ivec2(gl_FragCoord.xy), 0);
	switch (vId & 3) {
	case 0: outColor = vColor; break;
	case 1: outColor = t; break;
	default: outColor = mix(vColor, t, 0.5);
	}
	outId = id + uvec4(uint(vId));
	if (outColor.a < 0.01) discard;
}`,
		// ES1 derivative-based antialiasing with extensions.
		`#extension GL_OES_standard_derivatives : enable
#extension GL_EXT_frag_depth : enable
precision mediump float;
varying vec2 vBary;
void main() {
	vec2 d = fwidth(vBary);
	vec2 a = smoothstep(vec2(0.0), d * 1.5, vBary);
	gl_FragColor = vec4(vec3(min(a.x, a.y)), 1.0);
	gl_FragDepthEXT = 0.5;
}`,
		// Skinning.
		`attribute vec3 position;
attribute vec4 skinIndex;
attribute vec4 skinWeight;
uniform mat4 boneMatrices[16];
uniform mat4 mvp;
void main() {
	mat4 skin = boneMatrices[int(skinIndex.x)] * skinWeight.x + boneMatrices[int(skinIndex.y)] * skinWeight.y
		+ boneMatrices[int(skinIndex.z)] * skinWeight.z + boneMatrices[int(skinIndex.w)] * skinWeight.w;
	gl_Position = mvp * skin * vec4(position, 1.0);
	gl_PointSize = 4.0;
}`,
	}
	for _, c := range ruleCases {
		seeds = append(seeds, c.src)
	}
	for _, c := range goldenCases {
		if c.es3 {
			seeds = append(seeds, "#version 300 es\nin vec4 a;\nout vec4 o;\n"+c.decls+"\nvoid main() {\ngl_Position = a;\n"+c.body+"\n}\n")
		} else {
			seeds = append(seeds, "attribute vec4 a;\nvarying vec4 o;\n"+c.decls+"\nvoid main() {\ngl_Position = a;\n"+c.body+"\n}\n")
		}
	}
	return seeds
}

func fuzzPairs() [][2]string {
	s := fuzzSeeds()
	pairs := [][2]string{{s[0], s[1]}, {s[2], s[3]}, {s[4], s[5]}, {s[7], s[8]}}
	for _, c := range linkCases {
		pairs = append(pairs, [2]string{c.vs, c.fs})
	}
	return pairs
}

// TestFuzzSeeds runs the fuzz properties over the seeds in normal test runs.
func TestFuzzSeeds(t *testing.T) {
	for i, s := range fuzzSeeds() {
		for _, fl := range []uint8{0, 1, 2, 3, 5, 8, 9} {
			o := fuzzOptions(fl)
			sh := Compile(fuzzStage(fl), s, o)
			if !sh.OK {
				continue
			}
			var vs, fs *Shader
			if sh.Stage == sir.Vertex {
				vs, fs = sh, Compile(sir.Fragment, partnerFS(sh), o)
			} else {
				fs, vs = sh, Compile(sir.Vertex, partnerVS(sh), o)
			}
			if !vs.OK || !fs.OK {
				t.Fatalf("seed %d flags %d: partner failed:\n%s%s\n%s", i, fl, vs.Log, fs.Log, partnerSrc(sh))
			}
			checkLink(t, vs, fs, nil)
		}
	}
}
