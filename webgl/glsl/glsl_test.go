package glsl

import (
	"os"
	"strings"
	"testing"

	"browser/webgl/sir"
)

func init() { debugPanics = true }

func opts1() *Options { return &Options{} }
func opts2() *Options { return &Options{WebGL2: true} }

func compileOK(t *testing.T, stage sir.Stage, src string, o *Options) *Shader {
	t.Helper()
	sh := Compile(stage, src, o)
	if !sh.OK {
		t.Fatalf("compile failed:\n%s\nsource:\n%s", sh.Log, src)
	}
	return sh
}

func compileFail(t *testing.T, stage sir.Stage, src string, o *Options, want string) {
	t.Helper()
	sh := Compile(stage, src, o)
	if sh.OK {
		t.Fatalf("compile unexpectedly succeeded:\n%s", src)
	}
	if !strings.Contains(sh.Log, "ERROR: ") {
		t.Fatalf("log without ERROR: %q", sh.Log)
	}
	if want != "" && !strings.Contains(sh.Log, want) {
		t.Fatalf("log %q does not contain %q\nsource:\n%s", sh.Log, want, src)
	}
}

const vs1 = `attribute vec4 pos;
varying vec2 uv;
uniform mat4 mvp;
void main() { uv = pos.xy * 0.5 + 0.5; gl_Position = mvp * pos; }`

const fs1 = `precision mediump float;
varying vec2 uv;
uniform sampler2D tex;
uniform vec4 tint;
void main() { gl_FragColor = texture2D(tex, uv) * tint; }`

func TestBasicLink(t *testing.T) {
	v := compileOK(t, sir.Vertex, vs1, opts1())
	f := compileOK(t, sir.Fragment, fs1, opts1())
	ln := Link(v, f, nil)
	if !ln.OK {
		t.Fatalf("link failed: %s", ln.Log)
	}
	if len(ln.Attribs) != 1 || ln.Attribs[0].Name != "pos" || ln.Attribs[0].Location != 0 {
		t.Fatalf("attribs %+v", ln.Attribs)
	}
	names := map[string]bool{}
	for _, u := range ln.Uniforms {
		names[u.Name] = true
	}
	for _, n := range []string{"mvp", "tex", "tint"} {
		if !names[n] {
			t.Fatalf("missing uniform %s in %+v", n, ln.Uniforms)
		}
	}
	if len(ln.FS.Samplers) != 1 || len(ln.FS.TexOps) != 1 {
		t.Fatalf("samplers %+v texops %+v", ln.FS.Samplers, ln.FS.TexOps)
	}
	if ln.VS.UniformWords != ln.FS.UniformWords || ln.UniformWords != 16+1+4 {
		t.Fatalf("uniform words %d %d %d", ln.VS.UniformWords, ln.FS.UniformWords, ln.UniformWords)
	}
	if err := ln.VS.Verify(); err != nil {
		t.Fatal(err)
	}
	if err := ln.FS.Verify(); err != nil {
		t.Fatal(err)
	}
}

// TestDump prints the lowered programs of a vertex (GLSL_DUMP_VS) and
// fragment (GLSL_DUMP_FS) shader file pair; a debugging aid.
func TestDump(t *testing.T) {
	vp, fp := os.Getenv("GLSL_DUMP_VS"), os.Getenv("GLSL_DUMP_FS")
	if vp == "" && fp == "" {
		t.Skip("set GLSL_DUMP_VS / GLSL_DUMP_FS")
	}
	o := &Options{WebGL2: os.Getenv("GLSL_DUMP_ES3") != ""}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var vs, fs *Shader
	if vp != "" {
		vs = Compile(sir.Vertex, read(vp), o)
	}
	if fp != "" {
		fs = Compile(sir.Fragment, read(fp), o)
	}
	if vs == nil {
		vs = Compile(sir.Vertex, partnerVS(fs), o)
	}
	if fs == nil {
		fs = Compile(sir.Fragment, partnerFS(vs), o)
	}
	t.Logf("VS log: %s\nFS log: %s", vs.Log, fs.Log)
	ln := Link(vs, fs, nil)
	t.Logf("link: %v %s", ln.OK, ln.Log)
	for _, p := range []*sir.Program{ln.VS, ln.FS} {
		if p == nil {
			continue
		}
		t.Logf("stage %v NumF %d NumI %d inputs %+v outputs %+v arrays %+v", p.Stage, p.NumF, p.NumI, p.Inputs, p.Outputs, p.Arrays)
		for i, in := range p.Code {
			t.Logf("%4d %v D=%d A=%d B=%d C=%d Imm=%d Imm2=%d", i, in.Op, in.Dst, in.A, in.B, in.C, in.Imm, in.Imm2)
		}
		t.Logf("verify: %v", p.Verify())
	}
}
