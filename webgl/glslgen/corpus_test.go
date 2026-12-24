package glslgen

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"browser/webgl/glsl"
	"browser/webgl/sir"
)

// Corpus: shader pairs from the hand-written cases (emit_test.go), the
// webgl/glsl tests (parsed from their Go source), the webgl/glsl fuzz
// corpus, and optionally a directory of extra fuzz corpus files
// (GLSLGEN_CORPUS: e.g. the Khronos CTS shaders written by webgl/glsl's
// TestKhronosCTS with GLSL_CTS_CORPUS; never vendored).

type corpusCase struct {
	name   string
	vs, fs string
	webgl2 bool
	ext    bool
	tf     []string
	tfInt  bool
}

var allExt = map[string]bool{"OES_standard_derivatives": true, "EXT_frag_depth": true, "EXT_shader_texture_lod": true, "WEBGL_draw_buffers": true}

func compileOpts(webgl2, ext bool) *glsl.Options {
	o := &glsl.Options{WebGL2: webgl2}
	if ext {
		o.Extensions = allExt
	}
	return o
}

// link compiles and links a case; nil when the case does not link.
func (c *corpusCase) link() *glsl.Linked {
	o := compileOpts(c.webgl2, c.ext)
	vs := glsl.Compile(sir.Vertex, c.vs, o)
	fs := glsl.Compile(sir.Fragment, c.fs, o)
	if !vs.OK || !fs.OK {
		return nil
	}
	var lo *glsl.LinkOptions
	if len(c.tf) > 0 {
		lo = &glsl.LinkOptions{TFVaryings: c.tf, TFInterleaved: c.tfInt}
	}
	l := glsl.Link(vs, fs, lo)
	if !l.OK {
		return nil
	}
	return l
}

func trivialFS(es3 bool) string {
	if es3 {
		return "#version 300 es\nprecision mediump float;\nout vec4 c;\nvoid main() { c = vec4(1.0); }\n"
	}
	return "precision mediump float;\nvoid main() { gl_FragColor = vec4(1.0); }\n"
}

func trivialVS(es3 bool) string {
	if es3 {
		return "#version 300 es\nin vec4 a;\nvoid main() { gl_Position = a; }\n"
	}
	return "attribute vec4 a;\nvoid main() { gl_Position = a; }\n"
}

// partnerFS builds a fragment shader reading every plain varying of a
// linked vertex shader.
func partnerFS(l *glsl.Linked, es3 bool) (string, []string) {
	var decl, body strings.Builder
	var tf []string
	n := 0
	for _, v := range l.VS.Outputs {
		if v.Builtin != sir.NotBuiltin || strings.ContainsAny(v.Name, ".[") || strings.HasPrefix(v.Name, "gl_") {
			continue
		}
		ti, ok := typeInfo[v.Type]
		if !ok {
			continue
		}
		q := "varying "
		if es3 {
			q = "in "
			if v.Interp == sir.Flat || ti.base != 'f' {
				q = "flat in "
			} else if v.Interp == sir.Centroid {
				q = "centroid in "
			}
		}
		a := ""
		if v.Array > 0 {
			a = "[" + itoa(v.Array) + "]"
		}
		fmt.Fprintf(&decl, "%shighp %s %s%s;\n", q, ti.name, v.Name, a)
		tf = append(tf, v.Name)
		for k := 0; k < len(v.Regs); k++ {
			fmt.Fprintf(&body, " s%s += float(%s) * %d.0;\n", swz[n%4], access(v.Name, ti, v.Array > 0, k), 1+n%7)
			n++
		}
	}
	var b strings.Builder
	if es3 {
		b.WriteString("#version 300 es\nprecision highp float;\nprecision highp int;\nout vec4 _c;\n")
	} else {
		b.WriteString("precision highp float;\n")
	}
	b.WriteString(decl.String())
	b.WriteString("void main() {\n vec4 s = vec4(0.0);\n")
	b.WriteString(body.String())
	if es3 {
		b.WriteString(" _c = s;\n}\n")
	} else {
		b.WriteString(" gl_FragColor = s;\n}\n")
	}
	return b.String(), tf
}

var varyingRe = regexp.MustCompile(`(?m)^[ \t]*((?:(?:invariant|flat|smooth|centroid)[ \t]+)*)(varying|in)[ \t]+(?:(?:highp|mediump|lowp)[ \t]+)?(\w+)[ \t]+(\w+)[ \t]*(?:\[[ \t]*(\d+)[ \t]*\])?[ \t]*;`)

// partnerVS builds a vertex shader declaring the varyings of a fragment
// shader source (simple declarations only).
func partnerVS(fs string, es3 bool) string {
	var decl, body strings.Builder
	tnames := map[string]sir.Type{}
	for t, ti := range typeInfo {
		tnames[ti.name] = t
	}
	for _, m := range varyingRe.FindAllStringSubmatch(fs, -1) {
		quals, typ, name, arr := m[1], m[3], m[4], m[5]
		t, ok := tnames[typ]
		if !ok {
			continue
		}
		ti := typeInfo[t]
		q := strings.TrimSpace(quals)
		if q != "" {
			q += " "
		}
		if es3 {
			q += "out "
		} else {
			q = strings.ReplaceAll(q, "flat ", "") + "varying "
		}
		a := ""
		n := 1
		if arr != "" {
			a = "[" + arr + "]"
			n, _ = strconv.Atoi(arr)
			n = max(1, min(n, 64))
		}
		fmt.Fprintf(&decl, "%shighp %s %s%s;\n", q, typ, name, a)
		for e := 0; e < n; e++ {
			lhs := name
			if arr != "" {
				lhs += "[" + itoa(e) + "]"
			}
			var val string
			switch ti.base {
			case 'f':
				val = fmt.Sprintf("%s(_pa.x + %d.0)", typ, e)
			case 'i':
				val = fmt.Sprintf("%s(int(_pa.y) + %d)", typ, e)
			case 'u':
				val = fmt.Sprintf("%s(uint(abs(_pa.z)) + %du)", typ, e)
			default:
				val = fmt.Sprintf("%s(_pa.w > 0.0)", typ)
			}
			fmt.Fprintf(&body, " %s = %s;\n", lhs, val)
		}
	}
	var b strings.Builder
	if es3 {
		b.WriteString("#version 300 es\nin vec4 _pa;\n")
	} else {
		b.WriteString("attribute vec4 _pa;\n")
	}
	b.WriteString(decl.String())
	b.WriteString("void main() {\n gl_Position = _pa;\n")
	b.WriteString(body.String())
	b.WriteString("}\n")
	return b.String()
}

// pairFor turns a single shader source into corpus cases: it is tried as
// both stages, WebGL 1 and 2, and gets a partner shader.
func pairFor(name, src string) []corpusCase {
	var out []corpusCase
	for _, webgl2 := range []bool{true, false} {
		o := compileOpts(webgl2, !webgl2)
		if sh := glsl.Compile(sir.Vertex, src, o); sh.OK {
			es3 := sh.Version == 300
			c := corpusCase{name: name + "/vs", vs: src, fs: trivialFS(es3), webgl2: webgl2, ext: !webgl2}
			if l := c.link(); l != nil {
				fs, tf := partnerFS(l, es3)
				c2 := c
				c2.fs = fs
				if c2.link() != nil {
					c = c2
					if webgl2 && len(tf) > 0 {
						c3 := c2
						c3.name += "+tf"
						c3.tf = append(tf, "gl_Position")
						c3.tfInt = true
						if c3.link() != nil {
							out = append(out, c3)
						}
					}
				}
				out = append(out, c)
			}
			break
		}
	}
	for _, webgl2 := range []bool{true, false} {
		o := compileOpts(webgl2, !webgl2)
		if sh := glsl.Compile(sir.Fragment, src, o); sh.OK {
			es3 := sh.Version == 300
			c := corpusCase{name: name + "/fs", vs: partnerVS(src, es3), fs: src, webgl2: webgl2, ext: !webgl2}
			if c.link() == nil {
				c.vs = trivialVS(es3)
			}
			if c.link() != nil {
				out = append(out, c)
			}
			break
		}
	}
	return out
}

// glslTestCorpus extracts shader sources from webgl/glsl's tests.
func glslTestCorpus(t testing.TB) []corpusCase {
	files, _ := filepath.Glob("../glsl/*_test.go")
	sort.Strings(files)
	fset := token.NewFileSet()
	consts := map[string]string{}
	var parsed []*ast.File
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Logf("parse %s: %v", f, err)
			continue
		}
		parsed = append(parsed, af)
	}
	var str func(e ast.Expr) (string, bool)
	str = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				s, err := strconv.Unquote(x.Value)
				return s, err == nil
			}
		case *ast.Ident:
			s, ok := consts[x.Name]
			return s, ok
		case *ast.BinaryExpr:
			if x.Op == token.ADD {
				a, ok1 := str(x.X)
				b, ok2 := str(x.Y)
				return a + b, ok1 && ok2
			}
		case *ast.ParenExpr:
			return str(x.X)
		}
		return "", false
	}
	for _, af := range parsed {
		for _, d := range af.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, sp := range gd.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, n := range vs.Names {
					if i < len(vs.Values) {
						if s, ok := str(vs.Values[i]); ok {
							consts[n.Name] = s
						}
					}
				}
			}
		}
	}
	var out []corpusCase
	seen := map[string]bool{}
	add := func(cs ...corpusCase) {
		for _, c := range cs {
			k := c.vs + "\x00" + c.fs + "\x00" + strings.Join(c.tf, ",")
			if !seen[k] {
				seen[k] = true
				out = append(out, c)
			}
		}
	}
	singles := map[string]bool{}
	for _, af := range parsed {
		ast.Inspect(af, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit:
				fields := map[string]ast.Expr{}
				for _, el := range x.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok {
							fields[id.Name] = kv.Value
						}
					}
				}
				boolf := func(k string) bool {
					id, ok := fields[k].(*ast.Ident)
					return ok && id.Name == "true"
				}
				name, _ := str(fields["name"])
				if _, ok := fields["body"]; ok {
					body, _ := str(fields["body"])
					decls, _ := str(fields["decls"])
					es3 := boolf("es3")
					var vs, fs string
					if es3 {
						vs = "#version 300 es\nin vec4 a;\nout vec4 o;\n" + decls + "\nvoid main() {\ngl_Position = a;\n" + body + "\n}\n"
						fs = "#version 300 es\nprecision highp float;\nin vec4 o;\nout vec4 c;\nvoid main() { c = o; }\n"
					} else {
						vs = "attribute vec4 a;\nvarying vec4 o;\n" + decls + "\nvoid main() {\ngl_Position = a;\n" + body + "\n}\n"
						fs = "precision highp float;\nvarying vec4 o;\nvoid main() { gl_FragColor = o; }\n"
					}
					c := corpusCase{name: "golden/" + name, vs: vs, fs: fs, webgl2: true}
					if c.link() != nil {
						add(c)
					}
					return false
				}
				vsrc, okv := str(fields["vs"])
				fsrc, okf := str(fields["fs"])
				if okv && okf {
					for _, w2 := range []bool{true, false} {
						c := corpusCase{name: "link/" + name, vs: vsrc, fs: fsrc, webgl2: w2, ext: !w2}
						if fields["opts"] == nil && c.link() != nil {
							add(c)
							break
						}
					}
					return false
				}
				if src, ok := str(fields["src"]); ok {
					heads := []string{"", consts["vsHead1"], consts["fsHead1"], consts["vsHead3"], consts["fsHead3"]}
					for _, h := range heads {
						cand := h + src
						if strings.HasPrefix(src, "#version") {
							lines := strings.SplitAfterN(src, "\n", 2)
							if len(lines) == 2 {
								cand = lines[0] + h + lines[1]
							}
						} else if strings.HasPrefix(src, "#") && strings.Contains(src, "void main()") {
							cand = strings.Replace(src, "void main()", strings.TrimSuffix(h, "\n")+" void main()", 1)
						}
						singles[cand] = true
					}
					return false
				}
			case *ast.BasicLit:
				if s, ok := str(x); ok && strings.Contains(s, "main") {
					singles[s] = true
				}
			}
			return true
		})
	}
	var keys []string
	for s := range singles {
		keys = append(keys, s)
	}
	sort.Strings(keys)
	for i, s := range keys {
		add(pairFor(fmt.Sprintf("glsltest/%d", i), s)...)
	}
	return out
}

// fuzzCorpusFile parses a Go fuzz corpus file of FuzzCompile (string,
// byte) or FuzzLink (string, string, byte).
func fuzzCorpusFile(name string, data []byte) []corpusCase {
	lines := strings.Split(string(data), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "go test fuzz v1") {
		return nil
	}
	var strs []string
	flags := -1
	for _, l := range lines[1:] {
		switch {
		case strings.HasPrefix(l, "string(") && strings.HasSuffix(l, ")"):
			s, err := strconv.Unquote(l[len("string(") : len(l)-1])
			if err != nil {
				return nil
			}
			strs = append(strs, s)
		case strings.HasPrefix(l, "byte(") && strings.HasSuffix(l, ")"):
			s, err := strconv.Unquote(l[len("byte(") : len(l)-1])
			if err != nil || len(s) != 1 {
				if v, err2 := strconv.ParseUint(l[len("byte("):len(l)-1], 0, 8); err2 == nil {
					flags = int(v)
				}
				continue
			}
			flags = int(s[0])
		}
	}
	if flags < 0 {
		return nil
	}
	webgl2, ext := flags&2 != 0, flags&4 != 0
	switch len(strs) {
	case 1:
		var out []corpusCase
		for _, c := range pairFor(name, strs[0]) {
			out = append(out, c)
		}
		return out
	case 2:
		c := corpusCase{name: name, vs: strs[0], fs: strs[1], webgl2: webgl2, ext: ext}
		if c.link() == nil {
			c.webgl2, c.ext = true, true
		}
		if c.link() != nil {
			return []corpusCase{c}
		}
	}
	return nil
}

func fuzzCorpusDir(dir string, limit int) []corpusCase {
	var out []corpusCase
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || len(out) >= limit {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || len(data) > 1<<20 {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		out = append(out, fuzzCorpusFile(rel, data)...)
		return nil
	})
	return out
}
