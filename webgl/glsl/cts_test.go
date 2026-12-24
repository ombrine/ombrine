package glsl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"testing"

	"browser/js"
	"browser/webgl/sir"
)

// TestKhronosCTS runs the GLSL compile/link expectations of the Khronos
// WebGL conformance suite (a local checkout; never vendored). Set
// GLSL_CTS_DIR to the sdk/tests directory of a KhronosGroup/WebGL clone.
// The page scripts run in our JS engine with a stub GLSLConformanceTester
// that records the shader infos.

var lastHTML string

func writeCorpus(dir string, r ctsRecord, o *Options) {
	var fl uint8
	if o.WebGL2 {
		fl |= 2
	}
	if len(o.Extensions) > 0 {
		fl |= 4
	}
	put := func(target, body string) {
		d := filepath.Join(dir, target)
		os.MkdirAll(d, 0o755)
		h := sha256.Sum256([]byte(body))
		os.WriteFile(filepath.Join(d, hex.EncodeToString(h[:8])), []byte("go test fuzz v1\n"+body), 0o644)
	}
	if r.VS != "" {
		put("FuzzCompile", fmt.Sprintf("string(%s)\nbyte(%q)\n", strconv.Quote(r.VS), fl))
		put("FuzzPreprocess", fmt.Sprintf("string(%s)\nbyte(%q)\n", strconv.Quote(r.VS), fl))
	}
	if r.FS != "" {
		put("FuzzCompile", fmt.Sprintf("string(%s)\nbyte(%q)\n", strconv.Quote(r.FS), fl|1))
	}
	if r.VS != "" && r.FS != "" {
		put("FuzzLink", fmt.Sprintf("string(%s)\nstring(%s)\nbyte(%q)\n", strconv.Quote(r.VS), strconv.Quote(r.FS), fl))
	}
}

// ctsSkip lists pages whose expectations cannot be met by a conforming
// compiler or that the CTS itself no longer runs.
var ctsSkip = map[string]bool{
	// Commented out of functions/00_test_list.txt; its emulation source
	// is a template fragment, not a shader.
	"glsl-function-lessThan.html": true,
	// The fragment shader declares an attribute, which every ES 1.00
	// compiler (including ANGLE) rejects, and it wants "foo__bar"
	// accepted while shader-with-reserved-words.html wants it rejected.
	"shader-with-double-underscore.html": true,
}

var srcRe = regexp.MustCompile(`src\s*=\s*["']([^"']+)["']`)
var typeRe = regexp.MustCompile(`type\s*=\s*["']([^"']+)["']`)

func isJSType(attrs string) bool {
	m := typeRe.FindStringSubmatch(attrs)
	if m == nil {
		return true
	}
	switch m[1] {
	case "text/javascript", "application/javascript", "module":
		return true
	}
	return false
}

var scriptRe = regexp.MustCompile(`(?s)<script([^>]*)>(.*?)</script>`)
var idRe = regexp.MustCompile(`id\s*=\s*["']([^"']+)["']`)

const ctsPrelude = `
var __records = [];
var __errors = [];
var __elems = {};
function __el(id) {
  if (!Object.prototype.hasOwnProperty.call(__scripts, id)) return null;
  if (__elems[id]) return __elems[id];
  var o = {id: id};
  ["text", "textContent", "innerHTML", "innerText"].forEach(function(k) {
    Object.defineProperty(o, k, {get: function(){ return __scripts[id]; }, set: function(v){ __scripts[id] = String(v); }});
  });
  __elems[id] = o;
  return o;
}
for (var __id in __scripts) { if (/^[A-Za-z_$][\w$]*$/.test(__id)) this[__id] = __el(__id); }
var quietMode = function(){ return true; };
function expectTrue(){}
var console = {log: function(){}, error: function(){}};
var window = this;
var document = {getElementsByTagName: function(){ return []; }, querySelector: function(){ return null; }, querySelectorAll: function(){ return []; },
  getElementById: function(id){ var e = __el(id); if (e) return e; return {appendChild: __noop, innerHTML: "", style: {}, getContext: function(){ return __gl; }}; },
  createElement: function(){ return __fakeCanvas; }, createTextNode: function(){ return {}; },
  body: {appendChild: function(){}}, location: {search: "", href: ""}, querySelector: function(){return null;}};
function description(){} function debug(){} function testPassed(){} function testFailed(m){ __errors.push(String(m)); }
function finishTest(){} function bufferedLogToConsole(){} function shouldBe(){} function shouldBeTrue(){} function shouldBeFalse(){}
function shouldBeNull(){} function shouldBeNonNull(){} function shouldBeUndefined(){} function shouldNotBe(){} function shouldThrow(){}
function escapeHTML(s){ return s; }
var successfullyParsed = true;
var __defV = "attribute vec4 vPosition;\nvoid main()\n{\n    gl_Position = vPosition;\n}";
var __defF = "precision mediump float;\nvoid main()\n{\n    gl_FragColor = vec4(1.0,0.0,0.0,1.0);\n}";
var __defV3 = "#version 300 es\nin vec4 vPosition;\nvoid main()\n{\n    gl_Position = vPosition;\n}";
var __defF3 = "#version 300 es\nprecision mediump float;\nout vec4 my_FragColor;\nvoid main()\n{\n    my_FragColor = vec4(1.0,0.0,0.0,1.0);\n}";
function __record(info, ver) {
  var r = {};
  var vDef = false, fDef = false;
  var vs = info.vShaderSource, fs = info.fShaderSource;
  if (vs === undefined) { if (info.vShaderId) { var e = __el(info.vShaderId); vs = e ? e.text : ""; } else vDef = true; }
  if (fs === undefined) { if (info.fShaderId) { var e2 = __el(info.fShaderId); fs = e2 ? e2.text : ""; } else fDef = true; }
  var vok = info.vShaderSuccess, fok = info.fShaderSuccess;
  if (vDef) { vs = __defV; vok = true; }
  if (fDef) { fs = __defF; fok = true; }
  if (vDef != fDef) {
    if (fDef) { if (vs.split('\n')[0] == '#version 300 es') fs = __defF3; }
    else { if (fs.split('\n')[0] == '#version 300 es') vs = __defV3; }
  }
  if (info.vShaderPrep) vs = info.vShaderPrep(vs);
  if (info.fShaderPrep) fs = info.fShaderPrep(fs);
  r.vs = String(vs); r.fs = String(fs);
  r.vok = vok === undefined ? null : !!vok;
  r.fok = fok === undefined ? null : !!fok;
  r.link = info.linkSuccess === undefined ? null : !!info.linkSuccess;
  r.msg = String(info.passMsg || "");
  r.ver = ver || 0;
  r.ignore = !!info.ignoreResults;
  __records.push(r);
}
function __getSource(elem) { return elem.text.replace(/^\s*/, '').replace(/\s*$/, ''); }
function __getSuccess(msg) { if (msg.indexOf("fail") >= 0) return false; if (msg.indexOf("succeed") >= 0) return true; return undefined; }
function __setup() {
  var info = {};
  var v = __el('vertexShader');
  if (v) { info.vShaderSource = __getSource(v); info.passMsg = info.vShaderSource.split('\n')[0].substring(3); info.vShaderSuccess = __getSuccess(info.passMsg); }
  var f = __el('fragmentShader');
  if (f) { info.fShaderSource = __getSource(f); info.passMsg = info.fShaderSource.split('\n')[0].substring(3); info.fShaderSuccess = __getSuccess(info.passMsg); }
  info.linkSuccess = info.vShaderSuccess !== false && info.fShaderSuccess !== false;
  return info;
}
var GLSLConformanceTester = {
  runTests: function(list, ver) { for (var i = 0; i < list.length; i++) __record(list[i], ver); },
  runTest: function() { __record(__setup(), 0); },
  runRenderTests: function(list, ver) { for (var i = 0; i < list.length; i++) __record(list[i], ver); },
  runRenderTest: function() { __record(__setup(), 0); }
};
var __glConsts = {VERTEX_SHADER: 0x8B31, FRAGMENT_SHADER: 0x8B30, COMPILE_STATUS: 0x8B81, LINK_STATUS: 0x8B82, NO_ERROR: 0,
  TEXTURE_2D: 0x0DE1, RGBA: 0x1908, UNSIGNED_BYTE: 0x1401, FLOAT: 0x1406, TRIANGLES: 4, ARRAY_BUFFER: 0x8892, STATIC_DRAW: 0x88E4,
  COLOR_BUFFER_BIT: 0x4000, DEPTH_BUFFER_BIT: 0x100,
  MAX_VERTEX_UNIFORM_VECTORS: 0x8DFB, MAX_FRAGMENT_UNIFORM_VECTORS: 0x8DFD, MAX_VARYING_VECTORS: 0x8DFC,
  MAX_VERTEX_ATTRIBS: 0x8869, MAX_TEXTURE_IMAGE_UNITS: 0x8872, MAX_VERTEX_TEXTURE_IMAGE_UNITS: 0x8B4C,
  MAX_COMBINED_TEXTURE_IMAGE_UNITS: 0x8B4D, MAX_DRAW_BUFFERS: 0x8824, MIN_PROGRAM_TEXEL_OFFSET: 0x8904, MAX_PROGRAM_TEXEL_OFFSET: 0x8905};
var __params = {0x8904: -8, 0x8905: 7, 0x8DFB: 256, 0x8DFD: 224, 0x8DFC: 15, 0x8869: 16, 0x8872: 16, 0x8B4C: 16, 0x8B4D: 32, 0x8824: 4};
function __noop() { return null; }
var __fakeCanvas = {width: 32, height: 32, style: {}, getContext: function(){ return __gl; }, addEventListener: __noop};
var __gl = new Proxy({canvas: __fakeCanvas, drawingBufferWidth: 32, drawingBufferHeight: 32}, {get: function(t, k) {
  if (k in t) return t[k];
  if (k in __glConsts) return __glConsts[k];
  if (k === "getError") return function(){ return 0; };
  if (k === "getAttribLocation") return function(){ return 0; };
  if (k === "getShaderParameter" || k === "getProgramParameter") return function(){ return true; };
  if (k === "getExtension") return function(){ return {}; };
  if (k === "getShaderPrecisionFormat") return function(){ return {precision: 23, rangeMin: 127, rangeMax: 127}; };
  if (k === "getParameter") return function(p){ return p in __params ? __params[p] : 16; };
  return __noop; }});
function __src(x) { var e = __el(x); return e ? e.text : String(x); }
function __shaderObj(src, type) { return {__src: String(src), __type: type}; }
var __wtuImpl = {
  getUrlOptions: function(){ return {}; },
  create3DContext: function(){ return __gl; },
  create3DContextWithWrapperThatThrowsOnGLError: function(){ return __gl; },
  loggingOff: __noop,
  getSupportedExtensionWithKnownPrefixes: function(){ return undefined; },
  replaceParams: function(s, p, p2) { return s.replace(/\$\(\s*(\w+)\s*\)/g, function(m, n){ if (p && p[n] !== undefined) return p[n]; if (p2 && p2[n] !== undefined) return p2[n]; return m; }); },
  glEnumToString: function(gl, v){ return String(v); },
  getScript: function(id) { var e = __el(id); return e ? e.text : ""; },
  loadShader: function(gl, src, type) { return __shaderObj(src, type); },
  loadShaderFromScript: function(gl, id, type) { return __shaderObj(__src(id), type); },
  createProgram: function(gl, vs, fs) { if (vs && fs && vs.__src !== undefined && fs.__src !== undefined) __recordPair(vs.__src, fs.__src); return {}; },
  setupProgram: function(gl, shaders) { if (shaders && shaders.length >= 2) { var a = shaders[0], b = shaders[1];
    __recordPair(a.__src !== undefined ? a.__src : __src(a), b.__src !== undefined ? b.__src : __src(b)); } return {}; },
  loadProgramFromScript: function(gl, v, f) { __recordPair(__src(v), __src(f)); return {}; },
  loadProgram: function(gl, v, f) { __recordPair(String(v), String(f)); return {}; },
  setupSimpleTextureProgram: function(){ return {}; },
  error: function(m){ throw new Error(String(m)); }
};
function __recordPair(vs, fs) { __records.push({vs: String(vs), fs: String(fs), vok: true, fok: true, link: true, msg: "wtu program", ver: 0, ignore: false, gen: true}); }
var WebGLTestUtils = new Proxy(__wtuImpl, {get: function(t, k) { return k in t ? t[k] : __noop; }});
`

type ctsRecord struct {
	VS, FS   string
	VOK, FOK *bool
	Link     *bool
	Msg      string
	Ver      int
	Ignore   bool
	Gen      bool
	Neg      bool
}

func extractCTS(t *testing.T, path string) ([]ctsRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lastHTML = string(data)
	scripts := map[string]string{}
	var code []string
	for _, m := range scriptRe.FindAllStringSubmatch(string(data), -1) {
		attrs, body := m[1], m[2]
		if m := srcRe.FindStringSubmatch(attrs); m != nil {
			base := filepath.Base(m[1])
			switch base {
			case "js-test-pre.js", "webgl-test-utils.js", "glsl-conformance-test.js", "js-test-post.js":
				continue
			}
			lib, err := os.ReadFile(filepath.Join(filepath.Dir(path), m[1]))
			if err == nil {
				code = append(code, string(lib))
			}
			continue
		}
		if id := idRe.FindStringSubmatch(attrs); id != nil {
			scripts[id[1]] = body
			if !isJSType(attrs) {
				continue
			}
		}
		if !isJSType(attrs) {
			continue
		}
		code = append(code, body)
	}
	sj, _ := json.Marshal(scripts)
	rt := js.New()
	if _, err := rt.RunScript("prelude", "var __scripts = "+string(sj)+";\n"+ctsPrelude); err != nil {
		return nil, fmt.Errorf("prelude: %v", err)
	}
	for i, c := range code {
		if _, err := rt.RunScript(fmt.Sprintf("%s#%d", filepath.Base(path), i), c); err != nil {
			// Render tests and helpers we do not stub: keep what was recorded.
			if os.Getenv("GLSL_CTS_JSERR") != "" {
				fmt.Printf("JSERR %s: %v\n", path, err)
			}
		}
	}
	v, err := rt.RunScript("out", "JSON.stringify(__records)")
	if err != nil {
		return nil, err
	}
	var recs []ctsRecord
	if err := json.Unmarshal([]byte(rt.ToGoString(v)), &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

func TestKhronosCTS(t *testing.T) {
	dir := os.Getenv("GLSL_CTS_DIR")
	if dir == "" {
		t.Skip("GLSL_CTS_DIR not set")
	}
	var files []string
	for _, sub := range []string{"conformance/glsl", "conformance2/glsl3"} {
		filepath.Walk(filepath.Join(dir, sub), func(p string, info os.FileInfo, err error) error {
			if err == nil && strings.HasSuffix(p, ".html") {
				files = append(files, p)
			}
			return nil
		})
	}
	sort.Strings(files)
	filter := os.Getenv("GLSL_CTS_FILTER")
	// GLSL_CTS_CORPUS writes the extracted shaders as fuzz corpus entries
	// (for the lab fuzz cache only: CTS sources are not vendored).
	corpus := os.Getenv("GLSL_CTS_CORPUS")
	extAll := map[string]bool{"OES_standard_derivatives": true, "EXT_frag_depth": true, "EXT_shader_texture_lod": true, "WEBGL_draw_buffers": true}
	total, fails := 0, 0
	var report strings.Builder
	for _, f := range files {
		if filter != "" && !strings.Contains(f, filter) {
			continue
		}
		if ctsSkip[filepath.Base(f)] {
			continue
		}
		recs, err := extractCTS(t, f)
		if err != nil {
			fmt.Fprintf(&report, "EXTRACT %s: %v\n", f, err)
			continue
		}
		webgl2 := strings.Contains(f, "conformance2")
		rel, _ := filepath.Rel(dir, f)
		if len(recs) == 0 {
			fmt.Fprintf(&report, "NONE %s\n", rel)
		}
		for i, r := range recs {
			if r.Ignore {
				continue
			}
			o := &Options{WebGL2: webgl2 || r.Ver == 2}
			if !o.WebGL2 {
				o.Extensions = map[string]bool{}
				for e := range extAll {
					if strings.Contains(lastHTML, `"`+e+`"`) || strings.Contains(lastHTML, `'`+e+`'`) {
						o.Extensions[e] = true
					}
				}
			}
			if r.Gen && (strings.Contains(r.VS+r.FS, "$(") || strings.HasPrefix(strings.TrimSpace(r.VS), "function") || strings.Contains(r.VS+r.FS, "$replaceMe")) {
				continue
			}
			if r.Gen && strings.Contains(f, "shader-with-reserved-words") {
				// The page expects every generated program to fail.
				r.Neg = true
			}
			if corpus != "" {
				writeCorpus(corpus, r, o)
			}
			total++
			bad := runCTSCase(r, o)
			if bad != "" {
				fails++
				fmt.Fprintf(&report, "FAIL %s #%d (%s): %s\n", rel, i, r.Msg, bad)
				if os.Getenv("GLSL_CTS_SRC") != "" {
					fmt.Fprintf(&report, "--- VS ---\n%s\n--- FS ---\n%s\n", r.VS, r.FS)
				}
			}
		}
	}
	t.Logf("CTS: %d cases, %d failures", total, fails)
	fmt.Fprintf(&report, "TOTAL %d cases, %d failures\n", total, fails)
	out := os.Getenv("GLSL_CTS_REPORT")
	if out != "" {
		os.WriteFile(out, []byte(report.String()), 0o644)
	}
	if fails > 0 && out == "" {
		t.Errorf("%s", report.String())
	}
}

func runCTSCase(r ctsRecord, o *Options) (bad string) {
	defer func() {
		if x := recover(); x != nil {
			st := string(debug.Stack())
			if len(st) > 3000 {
				st = st[:3000]
			}
			bad = fmt.Sprintf("PANIC %v\n%s", x, st)
		}
	}()
	v := Compile(sir.Vertex, r.VS, o)
	fs := Compile(sir.Fragment, r.FS, o)
	if r.Neg {
		if v.OK && fs.OK && Link(v, fs, nil).OK {
			return "program compiled and linked, want failure"
		}
		return ""
	}
	if r.VOK != nil && v.OK != *r.VOK {
		bad = fmt.Sprintf("vertex compile %v want %v\n%s", v.OK, *r.VOK, v.Log)
	} else if r.FOK != nil && fs.OK != *r.FOK {
		bad = fmt.Sprintf("fragment compile %v want %v\n%s", fs.OK, *r.FOK, fs.Log)
	} else if v.OK && fs.OK && r.Link != nil {
		ln := Link(v, fs, nil)
		if ln.OK != *r.Link {
			bad = fmt.Sprintf("link %v want %v\n%s", ln.OK, *r.Link, ln.Log)
		} else if ln.OK {
			if err := ln.VS.Verify(); err != nil {
				bad = "VS verify: " + err.Error()
			} else if err := ln.FS.Verify(); err != nil {
				bad = "FS verify: " + err.Error()
			}
		}
	}
	return bad
}
