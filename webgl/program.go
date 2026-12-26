package webgl

import (
	"math"
	"strconv"
	"strings"
	"sync"

	"browser/webgl/glsl"
	"browser/webgl/sir"
)

// Shaders, programs, linking, attribute/uniform reflection, uniform
// storage, uniform blocks, transform feedback varyings.

type compiledShader struct {
	s *glsl.Shader
}

// uniformInfo is one active uniform (getActiveUniform order).
type uniformInfo struct {
	name   string // as reported ("a[0]" for arrays)
	base   string // name without a trailing "[0]"
	array  bool
	glType uint32
	st     sir.Type
	size   int
	offset int // first storage word (-1: block member)
	stride int // words per element
	block  int // uniform block index or -1
	au     glsl.ActiveUniform
}

type linkedProgram struct {
	l         *glsl.Linked
	vs, fs    *sir.Exec
	uniforms  []uniformInfo
	words     []uint32 // default-block uniform storage
	blockBind []uint32 // per Linked.Blocks
	attribs   map[string]int
	gpu       *gpuObj // GPU program (gpu*.go)
	// depthRange holds the storage words of gl_DepthRange.near, .far and
	// .diff (-1: unused), refreshed before every draw.
	depthRange [3]int

	// per-worker machines (created by the draw pipeline, charged to the
	// context budget as machBytes; see ensureMachines)
	machBytes int64
	vsM       []*sir.Machine
	fsMu      sync.Mutex
	fsM       []*sir.Machine
}

// ---------------------------------------------------------------------------
// Type mapping

type typeInfo struct {
	gl         uint32
	kind       uint8 // 0 float, 1 int, 2 uint, 3 bool, 4 sampler
	comps      int   // components per element (cols*rows for matrices)
	cols, rows int   // matrices
}

var sirTypes = map[sir.Type]typeInfo{
	sir.TFloat: {FLOAT, 0, 1, 0, 0}, sir.TVec2: {FLOAT_VEC2, 0, 2, 0, 0}, sir.TVec3: {FLOAT_VEC3, 0, 3, 0, 0}, sir.TVec4: {FLOAT_VEC4, 0, 4, 0, 0},
	sir.TInt: {INT, 1, 1, 0, 0}, sir.TIVec2: {INT_VEC2, 1, 2, 0, 0}, sir.TIVec3: {INT_VEC3, 1, 3, 0, 0}, sir.TIVec4: {INT_VEC4, 1, 4, 0, 0},
	sir.TUint: {UNSIGNED_INT, 2, 1, 0, 0}, sir.TUVec2: {UNSIGNED_INT_VEC2, 2, 2, 0, 0}, sir.TUVec3: {UNSIGNED_INT_VEC3, 2, 3, 0, 0}, sir.TUVec4: {UNSIGNED_INT_VEC4, 2, 4, 0, 0},
	sir.TBool: {BOOL, 3, 1, 0, 0}, sir.TBVec2: {BOOL_VEC2, 3, 2, 0, 0}, sir.TBVec3: {BOOL_VEC3, 3, 3, 0, 0}, sir.TBVec4: {BOOL_VEC4, 3, 4, 0, 0},
	sir.TMat2: {FLOAT_MAT2, 0, 4, 2, 2}, sir.TMat3: {FLOAT_MAT3, 0, 9, 3, 3}, sir.TMat4: {FLOAT_MAT4, 0, 16, 4, 4},
	sir.TMat2x3: {FLOAT_MAT2x3, 0, 6, 2, 3}, sir.TMat2x4: {FLOAT_MAT2x4, 0, 8, 2, 4},
	sir.TMat3x2: {FLOAT_MAT3x2, 0, 6, 3, 2}, sir.TMat3x4: {FLOAT_MAT3x4, 0, 12, 3, 4},
	sir.TMat4x2: {FLOAT_MAT4x2, 0, 8, 4, 2}, sir.TMat4x3: {FLOAT_MAT4x3, 0, 12, 4, 3},
	sir.TSampler2D: {SAMPLER_2D, 4, 1, 0, 0}, sir.TSampler3D: {SAMPLER_3D, 4, 1, 0, 0}, sir.TSamplerCube: {SAMPLER_CUBE, 4, 1, 0, 0},
	sir.TSampler2DShadow: {SAMPLER_2D_SHADOW, 4, 1, 0, 0}, sir.TSamplerCubeShadow: {SAMPLER_CUBE_SHADOW, 4, 1, 0, 0},
	sir.TSampler2DArray: {SAMPLER_2D_ARRAY, 4, 1, 0, 0}, sir.TSampler2DArrayShadow: {SAMPLER_2D_ARRAY_SHADOW, 4, 1, 0, 0},
	sir.TISampler2D: {INT_SAMPLER_2D, 4, 1, 0, 0}, sir.TISampler3D: {INT_SAMPLER_3D, 4, 1, 0, 0}, sir.TISamplerCube: {INT_SAMPLER_CUBE, 4, 1, 0, 0},
	sir.TISampler2DArray: {INT_SAMPLER_2D_ARRAY, 4, 1, 0, 0},
	sir.TUSampler2D:      {UNSIGNED_INT_SAMPLER_2D, 4, 1, 0, 0}, sir.TUSampler3D: {UNSIGNED_INT_SAMPLER_3D, 4, 1, 0, 0},
	sir.TUSamplerCube: {UNSIGNED_INT_SAMPLER_CUBE, 4, 1, 0, 0}, sir.TUSampler2DArray: {UNSIGNED_INT_SAMPLER_2D_ARRAY, 4, 1, 0, 0},
}

func glTypeOf(t sir.Type) uint32 { return sirTypes[t].gl }

// samplerTarget returns the texture binding target a sampler type reads.
func samplerTarget(t sir.Type) uint32 {
	switch t {
	case sir.TSamplerCube, sir.TSamplerCubeShadow, sir.TISamplerCube, sir.TUSamplerCube:
		return TEXTURE_CUBE_MAP
	case sir.TSampler3D, sir.TISampler3D, sir.TUSampler3D:
		return TEXTURE_3D
	case sir.TSampler2DArray, sir.TSampler2DArrayShadow, sir.TISampler2DArray, sir.TUSampler2DArray:
		return TEXTURE_2D_ARRAY
	}
	return TEXTURE_2D
}

// ---------------------------------------------------------------------------
// Shaders

// ShaderSource sets a shader's source.
func (c *Context) ShaderSource(s *Shader, src string) {
	if c.lost || s == nil || !c.shaderOK(s) {
		return
	}
	s.source = src
}

// GetShaderSource returns a shader's source ("" and nil-ness via ok).
func (c *Context) GetShaderSource(s *Shader) (string, bool) {
	if c.lost || s == nil || !c.shaderOK(s) {
		return "", false
	}
	return s.source, true
}

// glslExtensions lists the enabled extensions that affect GLSL.
func (c *Context) glslOptions() *glsl.Options {
	o := &glsl.Options{WebGL2: c.version == WebGL2, Limits: glsl.DefaultLimits(), Extensions: map[string]bool{}}
	for _, e := range []string{"OES_standard_derivatives", "EXT_frag_depth", "EXT_shader_texture_lod", "WEBGL_draw_buffers"} {
		if c.ext[e] {
			o.Extensions[e] = true
		}
	}
	return o
}

// CompileShader compiles a shader with the WebGL validator.
func (c *Context) CompileShader(s *Shader) {
	defer c.guardOp("CompileShader")
	if c.lost || s == nil || !c.shaderOK(s) {
		return
	}
	stage := sir.Vertex
	if s.typ == FRAGMENT_SHADER {
		stage = sir.Fragment
	}
	var sh *glsl.Shader
	func() {
		defer func() {
			if r := recover(); r != nil {
				sh = &glsl.Shader{OK: false, Log: "ERROR: internal compiler error\n"}
			}
		}()
		sh = glsl.Compile(stage, s.source, c.glslOptions())
	}()
	s.compiled = &compiledShader{s: sh}
}

// GetShaderParameter returns SHADER_TYPE (uint32), DELETE_STATUS or
// COMPILE_STATUS (bool); nil on error.
func (c *Context) GetShaderParameter(s *Shader, pname uint32) any {
	if c.lost || s == nil || !c.shaderOK(s) {
		return nil
	}
	switch pname {
	case SHADER_TYPE:
		return s.typ
	case DELETE_STATUS:
		return s.deleted
	case COMPILE_STATUS:
		return s.compiled != nil && s.compiled.s.OK
	case COMPLETION_STATUS_KHR:
		if c.ext["KHR_parallel_shader_compile"] {
			return true
		}
	}
	c.setError(INVALID_ENUM)
	return nil
}

// GetShaderInfoLog returns the compile log.
func (c *Context) GetShaderInfoLog(s *Shader) (string, bool) {
	if c.lost || s == nil || !c.shaderOK(s) {
		return "", false
	}
	if s.compiled == nil {
		return "", true
	}
	return s.compiled.s.Log, true
}

// GetShaderPrecisionFormat returns the precision of a shader type (the
// software path computes everything in 32-bit float/int).
func (c *Context) GetShaderPrecisionFormat(shaderType, precisionType uint32) *ShaderPrecisionFormat {
	if c.lost {
		return nil
	}
	if shaderType != VERTEX_SHADER && shaderType != FRAGMENT_SHADER {
		c.setError(INVALID_ENUM)
		return nil
	}
	switch precisionType {
	case LOW_FLOAT, MEDIUM_FLOAT, HIGH_FLOAT:
		return &ShaderPrecisionFormat{127, 127, 23}
	case LOW_INT, MEDIUM_INT, HIGH_INT:
		return &ShaderPrecisionFormat{31, 30, 0}
	}
	c.setError(INVALID_ENUM)
	return nil
}

// ---------------------------------------------------------------------------
// Programs

func (c *Context) progOK(p *Program) bool {
	if c.lost || p == nil {
		return false
	}
	if !c.owns(&p.object) {
		c.setError(INVALID_OPERATION)
		return false
	}
	if c.progGone(p) {
		c.setError(INVALID_VALUE)
		return false
	}
	return true
}

// progGone reports whether a program flagged for deletion is really gone
// (it stays usable while current).
func (c *Context) progGone(p *Program) bool { return p.deleted && c.st.program != p }

// shaderGone reports whether a shader flagged for deletion is really gone
// (it lives on while attached to a program).
func shaderGone(s *Shader) bool { return s.deleted && s.attached <= 0 }

// shaderOK validates a shader argument.
func (c *Context) shaderOK(s *Shader) bool {
	if !c.owns(&s.object) {
		c.setError(INVALID_OPERATION)
		return false
	}
	if shaderGone(s) {
		c.setError(INVALID_VALUE)
		return false
	}
	return true
}

// AttachShader attaches a shader (one per type).
func (c *Context) AttachShader(p *Program, s *Shader) {
	if !c.progOK(p) || s == nil || !c.shaderOK(s) {
		return
	}
	slot := &p.vs
	if s.typ == FRAGMENT_SHADER {
		slot = &p.fs
	}
	if *slot != nil {
		c.setError(INVALID_OPERATION)
		return
	}
	*slot = s
	s.attached++
}

// DetachShader detaches a shader.
func (c *Context) DetachShader(p *Program, s *Shader) {
	if !c.progOK(p) || s == nil || !c.shaderOK(s) {
		return
	}
	switch {
	case p.vs == s:
		p.vs = nil
	case p.fs == s:
		p.fs = nil
	default:
		c.setError(INVALID_OPERATION)
		return
	}
	s.attached--
}

// GetAttachedShaders returns the attached shaders (ok false on error).
func (c *Context) GetAttachedShaders(p *Program) ([]*Shader, bool) {
	if !c.progOK(p) {
		return nil, false
	}
	var out []*Shader
	if p.vs != nil {
		out = append(out, p.vs)
	}
	if p.fs != nil {
		out = append(out, p.fs)
	}
	return out, true
}

// validName applies WebGL's name rules (character set and length) and
// reports the error to generate (0: fine).
func (c *Context) validName(name string) uint32 {
	lim := 256
	if c.version == WebGL2 {
		lim = 1024
	}
	if len(name) > lim {
		return INVALID_VALUE
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if ch >= 0x80 || (ch < 0x20 && ch != '\t' && ch != '\n' && ch != '\v' && ch != '\f' && ch != '\r') ||
			ch == '"' || ch == '$' || ch == '`' || ch == '@' || ch == '\\' || ch == '\'' {
			return INVALID_VALUE
		}
	}
	return 0
}

func reservedName(name string) bool {
	return strings.HasPrefix(name, "gl_") || strings.HasPrefix(name, "webgl_") || strings.HasPrefix(name, "_webgl_")
}

// BindAttribLocation records an attribute binding for the next link.
func (c *Context) BindAttribLocation(p *Program, index uint32, name string) {
	if !c.progOK(p) {
		return
	}
	if e := c.validName(name); e != 0 {
		c.setError(e)
		return
	}
	if index >= maxVertexAttribs {
		c.setError(INVALID_VALUE)
		return
	}
	if reservedName(name) {
		c.setError(INVALID_OPERATION)
		return
	}
	if len(p.binds) < 4096 {
		p.binds[name] = int(index)
	}
}

// TransformFeedbackVaryings records the varyings captured by the next
// link (WebGL 2).
func (c *Context) TransformFeedbackVaryings(p *Program, varyings []string, mode uint32) {
	if c.lost || !c.need2() || !c.progOK(p) {
		return
	}
	if mode != INTERLEAVED_ATTRIBS && mode != SEPARATE_ATTRIBS {
		c.setError(INVALID_ENUM)
		return
	}
	if mode == SEPARATE_ATTRIBS && len(varyings) > maxTFBuffers {
		c.setError(INVALID_VALUE)
		return
	}
	if len(varyings) > 64 {
		c.setError(INVALID_VALUE)
		return
	}
	p.tfVaryings = append([]string(nil), varyings...)
	p.tfMode = mode
}

// LinkProgram links a program.
func (c *Context) LinkProgram(p *Program) {
	defer c.guardOp("LinkProgram")
	if !c.progOK(p) {
		return
	}
	if c.st.tf.active && (c.st.program == p || c.st.tf.prog == p) {
		c.setError(INVALID_OPERATION)
		return
	}
	p.linkStatus = false
	p.validate = false
	c.releaseMachines(p.linked)
	p.linked = nil
	p.linkCount++
	fail := func(msg string) { p.log = msg }
	if p.vs == nil || p.fs == nil {
		fail("ERROR: a vertex and a fragment shader must be attached\n")
		return
	}
	if p.vs.compiled == nil || !p.vs.compiled.s.OK || p.fs.compiled == nil || !p.fs.compiled.s.OK {
		fail("ERROR: attached shaders are not compiled successfully\n")
		return
	}
	var l *glsl.Linked
	func() {
		defer func() {
			if r := recover(); r != nil {
				l = &glsl.Linked{Log: "ERROR: internal linker error\n"}
			}
		}()
		l = glsl.Link(p.vs.compiled.s, p.fs.compiled.s, &glsl.LinkOptions{
			AttribBindings: p.binds, TFVaryings: p.tfVaryings, TFInterleaved: p.tfMode == INTERLEAVED_ATTRIBS,
		})
	}()
	if l == nil || !l.OK || l.VS == nil || l.FS == nil {
		if l != nil {
			fail(l.Log)
		} else {
			fail("ERROR: link failed\n")
		}
		return
	}
	lp, err := c.prepare(l)
	if err != "" {
		fail(err)
		return
	}
	p.linked = lp
	p.linkStatus = true
	p.log = l.Log
	if c.gpu != nil {
		c.gpu.linkProgram(lp, p.tfMode)
	}
	if p.tfVaryings != nil && c.st.tf.prog == p {
		c.st.tf.prog = nil
	}
}

// prepare builds the executable form of a linked program.
func (c *Context) prepare(l *glsl.Linked) (lp *linkedProgram, msg string) {
	defer func() {
		if r := recover(); r != nil {
			lp, msg = nil, "ERROR: internal error preparing the program\n"
		}
	}()
	lim := sir.DefaultLimits()
	vs, err := sir.Prepare(l.VS, &lim)
	if err != nil {
		return nil, "ERROR: vertex shader: " + err.Error() + "\n"
	}
	fs, err := sir.Prepare(l.FS, &lim)
	if err != nil {
		return nil, "ERROR: fragment shader: " + err.Error() + "\n"
	}
	words := l.UniformWords
	if words < vs.UniformWords {
		words = vs.UniformWords
	}
	if words < fs.UniformWords {
		words = fs.UniformWords
	}
	if words > 1<<20 {
		return nil, "ERROR: too many uniforms\n"
	}
	lp = &linkedProgram{l: l, vs: vs, fs: fs, words: make([]uint32, words), blockBind: make([]uint32, len(l.Blocks)), attribs: map[string]int{}}
	for i, b := range l.Blocks {
		lp.blockBind[i] = uint32(b.Binding)
	}
	for _, a := range l.Attribs {
		lp.attribs[a.Name] = a.Location
	}
	lp.depthRange = [3]int{-1, -1, -1}
	for _, u := range l.Uniforms {
		switch u.Name {
		case "gl_DepthRange.near":
			lp.depthRange[0] = u.Offset
		case "gl_DepthRange.far":
			lp.depthRange[1] = u.Offset
		case "gl_DepthRange.diff":
			lp.depthRange[2] = u.Offset
		}
		ui := uniformInfo{name: u.Name, base: u.Name, glType: glTypeOf(u.Type), st: u.Type, size: max(u.Size, 1),
			offset: u.Offset, stride: u.Stride, block: u.BlockIndex, au: u}
		if strings.HasSuffix(u.Name, "[0]") {
			ui.base = strings.TrimSuffix(u.Name, "[0]")
			ui.array = true
		}
		if ui.stride <= 0 {
			ui.stride = max(sirTypes[u.Type].comps, 1)
		}
		lp.uniforms = append(lp.uniforms, ui)
	}
	return lp, ""
}

// machineBytes bounds the memory of one machine of e (registers and
// arrays, 64 lanes each, capped by the sir per-machine limit).
func machineBytes(e *sir.Exec) int64 {
	p := e.Program()
	n := int64(p.NumF) + int64(p.NumI) + 4
	for _, a := range p.Arrays {
		n += int64(a.Len)
	}
	return min(n*sir.MaxLanes*4, 8<<20) + 4096
}

// ensureMachines creates n vertex and fragment machines for lp, charging
// them to the budget (false: out of memory).
func (c *Context) ensureMachines(lp *linkedProgram, n int) bool {
	lp.fsMu.Lock()
	defer lp.fsMu.Unlock()
	for len(lp.vsM) < n || len(lp.fsM) < n {
		var e *sir.Exec
		if len(lp.vsM) < n {
			e = lp.vs
		} else {
			e = lp.fs
		}
		b := machineBytes(e)
		if !c.charge(b) {
			return false
		}
		lp.machBytes += b
		if c.machProgs == nil {
			c.machProgs = map[*linkedProgram]struct{}{}
		}
		c.machProgs[lp] = struct{}{}
		if e == lp.vs {
			lp.vsM = append(lp.vsM, e.NewMachine())
		} else {
			lp.fsM = append(lp.fsM, e.NewMachine())
		}
	}
	return true
}

// releaseMachines frees lp's machines and their charge.
func (c *Context) releaseMachines(lp *linkedProgram) {
	if lp == nil {
		return
	}
	if c.gpu != nil {
		c.gpu.dropProgram(lp)
	}
	lp.fsMu.Lock()
	lp.vsM, lp.fsM = nil, nil
	c.uncharge(lp.machBytes)
	lp.machBytes = 0
	lp.fsMu.Unlock()
	delete(c.machProgs, lp)
}

// UseProgram makes p current (nil: none).
func (c *Context) UseProgram(p *Program) {
	if c.lost {
		return
	}
	if p != nil && (!c.owns(&p.object) || c.progGone(p)) {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.st.tf.active && !c.st.tf.paused {
		c.setError(INVALID_OPERATION)
		return
	}
	if p != nil && !p.linkStatus {
		c.setError(INVALID_OPERATION)
		return
	}
	old := c.st.program
	c.st.program = p
	if old != nil && old != p && old.deleted {
		old.detachAll()
		c.releaseMachines(old.linked)
	}
}

// ValidateProgram computes VALIDATE_STATUS.
func (c *Context) ValidateProgram(p *Program) {
	if !c.progOK(p) {
		return
	}
	p.validate = p.linked != nil && c.samplerConflict(p.linked) == ""
	if !p.validate && p.linked != nil {
		p.log = "ERROR: samplers of different types use the same texture unit\n"
	}
}

// GetProgramParameter returns a program parameter (bool, int32 or
// uint32; nil on error).
func (c *Context) GetProgramParameter(p *Program, pname uint32) any {
	if !c.progOK(p) {
		return nil
	}
	lp := p.linked
	n := func(f func(*linkedProgram) int) int32 {
		if lp == nil {
			return 0
		}
		return int32(f(lp))
	}
	switch pname {
	case DELETE_STATUS:
		return p.deleted
	case LINK_STATUS:
		return p.linkStatus
	case VALIDATE_STATUS:
		return p.validate
	case ATTACHED_SHADERS:
		k := int32(0)
		if p.vs != nil {
			k++
		}
		if p.fs != nil {
			k++
		}
		return k
	case ACTIVE_ATTRIBUTES:
		return n(func(l *linkedProgram) int { return len(l.l.Attribs) })
	case ACTIVE_UNIFORMS:
		return n(func(l *linkedProgram) int { return len(l.uniforms) })
	case COMPLETION_STATUS_KHR:
		if c.ext["KHR_parallel_shader_compile"] {
			return true
		}
	}
	if c.version == WebGL2 {
		switch pname {
		case TRANSFORM_FEEDBACK_BUFFER_MODE:
			return p.tfMode
		case TRANSFORM_FEEDBACK_VARYINGS:
			return n(func(l *linkedProgram) int { return len(l.l.TF) })
		case ACTIVE_UNIFORM_BLOCKS:
			return n(func(l *linkedProgram) int { return len(l.l.Blocks) })
		}
	}
	c.setError(INVALID_ENUM)
	return nil
}

// GetProgramInfoLog returns the link/validate log.
func (c *Context) GetProgramInfoLog(p *Program) (string, bool) {
	if !c.progOK(p) {
		return "", false
	}
	return p.log, true
}

// GetActiveAttrib returns active attribute index (nil on error).
func (c *Context) GetActiveAttrib(p *Program, index uint32) *ActiveInfo {
	if !c.progOK(p) {
		return nil
	}
	if p.linked == nil || int64(index) >= int64(len(p.linked.l.Attribs)) {
		c.setError(INVALID_VALUE)
		return nil
	}
	a := p.linked.l.Attribs[index]
	return &ActiveInfo{Name: a.Name, Type: glTypeOf(a.Type), Size: int32(max(a.Size, 1))}
}

// GetActiveUniform returns active uniform index (nil on error).
func (c *Context) GetActiveUniform(p *Program, index uint32) *ActiveInfo {
	if !c.progOK(p) {
		return nil
	}
	if p.linked == nil || int64(index) >= int64(len(p.linked.uniforms)) {
		c.setError(INVALID_VALUE)
		return nil
	}
	u := p.linked.uniforms[index]
	return &ActiveInfo{Name: u.name, Type: u.glType, Size: int32(u.size)}
}

// GetAttribLocation returns an attribute's location (-1 if none).
func (c *Context) GetAttribLocation(p *Program, name string) int32 {
	if !c.progOK(p) {
		return -1
	}
	if e := c.validName(name); e != 0 {
		c.setError(e)
		return -1
	}
	if p.linked == nil {
		c.setError(INVALID_OPERATION)
		return -1
	}
	if reservedName(name) {
		return -1
	}
	if l, ok := p.linked.attribs[name]; ok {
		return int32(l)
	}
	return -1
}

// GetFragDataLocation returns a fragment output's location (WebGL 2).
func (c *Context) GetFragDataLocation(p *Program, name string) int32 {
	if c.lost || !c.need2() || !c.progOK(p) {
		return -1
	}
	if e := c.validName(name); e != 0 {
		c.setError(e)
		return -1
	}
	if p.linked == nil {
		c.setError(INVALID_OPERATION)
		return -1
	}
	if reservedName(name) {
		return -1
	}
	base, idx, hasIdx := splitIndex(name)
	for _, o := range p.linked.l.FragOutputs {
		if o.Name == name || (o.Name == base && hasIdx && idx < max(o.Size, 1)) || (o.Name == base+"[0]" && hasIdx && idx < o.Size) {
			if hasIdx {
				return int32(o.Location + idx)
			}
			return int32(o.Location)
		}
		if strings.HasSuffix(o.Name, "[0]") && strings.TrimSuffix(o.Name, "[0]") == name {
			return int32(o.Location)
		}
	}
	return -1
}

// splitIndex splits "a[3]" into ("a", 3, true).
func splitIndex(name string) (string, int, bool) {
	if !strings.HasSuffix(name, "]") {
		return name, 0, false
	}
	i := strings.LastIndexByte(name, '[')
	if i <= 0 {
		return name, 0, false
	}
	num := name[i+1 : len(name)-1]
	if num == "" || len(num) > 9 || (len(num) > 1 && num[0] == '0') {
		return name, 0, false
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 {
		return name, 0, false
	}
	return name[:i], n, true
}

// GetUniformLocation returns a location naming a default-block uniform
// (array element), or nil.
func (c *Context) GetUniformLocation(p *Program, name string) *UniformLocation {
	if !c.progOK(p) {
		return nil
	}
	if e := c.validName(name); e != 0 {
		c.setError(e)
		return nil
	}
	lp := p.linked
	if lp == nil {
		c.setError(INVALID_OPERATION)
		return nil
	}
	if reservedName(name) {
		return nil
	}
	base, idx, hasIdx := splitIndex(name)
	for i := range lp.uniforms {
		u := &lp.uniforms[i]
		if u.block >= 0 {
			continue
		}
		switch {
		case u.name == name:
			return &UniformLocation{prog: p, link: p.linkCount, index: i}
		case u.array && u.base == name:
			return &UniformLocation{prog: p, link: p.linkCount, index: i}
		case u.array && hasIdx && u.base == base && idx < u.size:
			return &UniformLocation{prog: p, link: p.linkCount, index: i, elem: idx}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Uniform setters

// locUniform validates a location for a setter: nil locations are
// silently ignored (ok false, no error).
func (c *Context) locUniform(loc *UniformLocation) (*linkedProgram, *uniformInfo, bool) {
	if c.lost || loc == nil {
		return nil, nil, false
	}
	p := c.st.program
	if p == nil || p.linked == nil {
		c.setError(INVALID_OPERATION)
		return nil, nil, false
	}
	if loc.prog != p || loc.link != p.linkCount || !c.owns(&loc.prog.object) {
		c.setError(INVALID_OPERATION)
		return nil, nil, false
	}
	return p.linked, &p.linked.uniforms[loc.index], true
}

// setterKind: 0 float, 1 int, 2 uint
func (c *Context) uniformCompatible(u *uniformInfo, kind uint8, comps int) bool {
	ti := sirTypes[u.st]
	if ti.cols != 0 || ti.comps != comps {
		return false
	}
	switch ti.kind {
	case 0:
		return kind == 0
	case 1:
		return kind == 1
	case 2:
		return kind == 2
	case 3:
		return true // bools accept every setter kind
	case 4:
		return kind == 1 && comps == 1
	}
	return false
}

// uniformCount validates the element count of a setter's data and returns
// how many elements to write.
func (c *Context) uniformCount(u *uniformInfo, loc *UniformLocation, n, per int, vec bool) (int, bool) {
	if per <= 0 || n == 0 || n%per != 0 {
		c.setError(INVALID_VALUE)
		return 0, false
	}
	count := n / per
	if count > 1 && !u.array {
		c.setError(INVALID_OPERATION)
		return 0, false
	}
	if room := u.size - loc.elem; count > room {
		count = room
	}
	return count, true
}

// Uniformf implements uniform{1234}f[v]: comps components per element;
// vec says v may hold several elements (the fv forms).
func (c *Context) Uniformf(loc *UniformLocation, comps int, v []float32, vec bool) {
	defer c.guardOp("Uniformf")
	lp, u, ok := c.locUniform(loc)
	if !ok {
		return
	}
	if !c.uniformCompatible(u, 0, comps) {
		c.setError(INVALID_OPERATION)
		return
	}
	count, ok := c.uniformCount(u, loc, len(v), comps, vec)
	if !ok {
		return
	}
	isBool := sirTypes[u.st].kind == 3
	for e := 0; e < count; e++ {
		base := u.offset + (loc.elem+e)*u.stride
		for k := 0; k < comps; k++ {
			w := base + k
			if w < 0 || w >= len(lp.words) {
				continue
			}
			f := v[e*comps+k]
			if isBool {
				lp.words[w] = b2u(f != 0)
			} else {
				lp.words[w] = math.Float32bits(f)
			}
		}
	}
}

func b2u(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// Uniformi implements uniform{1234}i[v] (also sampler units).
func (c *Context) Uniformi(loc *UniformLocation, comps int, v []int32, vec bool) {
	defer c.guardOp("Uniformi")
	lp, u, ok := c.locUniform(loc)
	if !ok {
		return
	}
	if !c.uniformCompatible(u, 1, comps) {
		c.setError(INVALID_OPERATION)
		return
	}
	count, ok := c.uniformCount(u, loc, len(v), comps, vec)
	if !ok {
		return
	}
	kind := sirTypes[u.st].kind
	if kind == 4 {
		for e := 0; e < count; e++ {
			if v[e] < 0 || v[e] >= maxTextureUnits {
				c.setError(INVALID_VALUE)
				return
			}
		}
	}
	for e := 0; e < count; e++ {
		base := u.offset + (loc.elem+e)*u.stride
		for k := 0; k < comps; k++ {
			w := base + k
			if w < 0 || w >= len(lp.words) {
				continue
			}
			x := v[e*comps+k]
			if kind == 3 {
				lp.words[w] = b2u(x != 0)
			} else {
				lp.words[w] = uint32(x)
			}
		}
	}
}

// Uniformui implements uniform{1234}ui[v] (WebGL 2).
func (c *Context) Uniformui(loc *UniformLocation, comps int, v []uint32, vec bool) {
	defer c.guardOp("Uniformui")
	if c.lost || !c.need2() {
		return
	}
	lp, u, ok := c.locUniform(loc)
	if !ok {
		return
	}
	if !c.uniformCompatible(u, 2, comps) {
		c.setError(INVALID_OPERATION)
		return
	}
	count, ok := c.uniformCount(u, loc, len(v), comps, vec)
	if !ok {
		return
	}
	isBool := sirTypes[u.st].kind == 3
	for e := 0; e < count; e++ {
		base := u.offset + (loc.elem+e)*u.stride
		for k := 0; k < comps; k++ {
			w := base + k
			if w < 0 || w >= len(lp.words) {
				continue
			}
			x := v[e*comps+k]
			if isBool {
				x = b2u(x != 0)
			}
			lp.words[w] = x
		}
	}
}

// UniformMatrixf implements uniformMatrix{2,3,4,2x3,...}fv: cols x rows
// matrices in column-major order (transposed input when transpose is set,
// WebGL 2 only).
func (c *Context) UniformMatrixf(loc *UniformLocation, cols, rows int, transpose bool, v []float32) {
	defer c.guardOp("UniformMatrixf")
	if c.lost {
		return
	}
	if transpose && c.version == WebGL1 {
		c.setError(INVALID_VALUE)
		return
	}
	lp, u, ok := c.locUniform(loc)
	if !ok {
		return
	}
	ti := sirTypes[u.st]
	if ti.cols != cols || ti.rows != rows {
		c.setError(INVALID_OPERATION)
		return
	}
	per := cols * rows
	count, ok := c.uniformCount(u, loc, len(v), per, true)
	if !ok {
		return
	}
	for e := 0; e < count; e++ {
		base := u.offset + (loc.elem+e)*u.stride
		src := v[e*per : (e+1)*per]
		for col := 0; col < cols; col++ {
			for row := 0; row < rows; row++ {
				var f float32
				if transpose {
					f = src[row*cols+col]
				} else {
					f = src[col*rows+row]
				}
				w := base + col*rows + row
				if w >= 0 && w < len(lp.words) {
					lp.words[w] = math.Float32bits(f)
				}
			}
		}
	}
}

// GetUniform returns a uniform's value: float32, int32, uint32, bool, or
// []float32 / []int32 / []uint32 / []bool for vectors and matrices.
func (c *Context) GetUniform(p *Program, loc *UniformLocation) any {
	if !c.progOK(p) || loc == nil {
		return nil
	}
	if p.linked == nil || loc.prog != p || loc.link != p.linkCount {
		c.setError(INVALID_OPERATION)
		return nil
	}
	lp := p.linked
	u := &lp.uniforms[loc.index]
	ti := sirTypes[u.st]
	base := u.offset + loc.elem*u.stride
	word := func(k int) uint32 {
		if w := base + k; w >= 0 && w < len(lp.words) {
			return lp.words[w]
		}
		return 0
	}
	n := ti.comps
	switch ti.kind {
	case 0:
		if n == 1 {
			return math.Float32frombits(word(0))
		}
		out := make([]float32, n)
		for k := range out {
			out[k] = math.Float32frombits(word(k))
		}
		return out
	case 1, 4:
		if n == 1 {
			return int32(word(0))
		}
		out := make([]int32, n)
		for k := range out {
			out[k] = int32(word(k))
		}
		return out
	case 2:
		if n == 1 {
			return word(0)
		}
		out := make([]uint32, n)
		for k := range out {
			out[k] = word(k)
		}
		return out
	case 3:
		if n == 1 {
			return word(0) != 0
		}
		out := make([]bool, n)
		for k := range out {
			out[k] = word(k) != 0
		}
		return out
	}
	return nil
}

// ---------------------------------------------------------------------------
// Uniform blocks and reflection (WebGL 2)

func (c *Context) linked2(p *Program) *linkedProgram {
	if c.lost || !c.need2() || !c.progOK(p) {
		return nil
	}
	if p.linked == nil {
		c.setError(INVALID_OPERATION)
		return nil
	}
	return p.linked
}

// GetUniformBlockIndex returns a block's index or INVALID_INDEX.
func (c *Context) GetUniformBlockIndex(p *Program, name string) uint32 {
	if c.lost || !c.need2() || !c.progOK(p) {
		return INVALID_INDEX
	}
	if p.linked == nil {
		return INVALID_INDEX
	}
	for i, b := range p.linked.l.Blocks {
		if b.Name == name {
			return uint32(i)
		}
	}
	return INVALID_INDEX
}

// GetActiveUniformBlockName returns a block's name.
func (c *Context) GetActiveUniformBlockName(p *Program, index uint32) (string, bool) {
	lp := c.linked2(p)
	if lp == nil {
		return "", false
	}
	if int64(index) >= int64(len(lp.l.Blocks)) {
		c.setError(INVALID_VALUE)
		return "", false
	}
	return lp.l.Blocks[index].Name, true
}

// GetActiveUniformBlockParameter returns a block parameter (uint32,
// bool, or []uint32 for UNIFORM_BLOCK_ACTIVE_UNIFORM_INDICES).
func (c *Context) GetActiveUniformBlockParameter(p *Program, index, pname uint32) any {
	lp := c.linked2(p)
	if lp == nil {
		return nil
	}
	if int64(index) >= int64(len(lp.l.Blocks)) {
		c.setError(INVALID_VALUE)
		return nil
	}
	b := lp.l.Blocks[index]
	switch pname {
	case UNIFORM_BLOCK_BINDING:
		return lp.blockBind[index]
	case UNIFORM_BLOCK_DATA_SIZE:
		return uint32(b.DataSize)
	case UNIFORM_BLOCK_ACTIVE_UNIFORMS:
		return uint32(len(b.Uniforms))
	case UNIFORM_BLOCK_ACTIVE_UNIFORM_INDICES:
		out := make([]uint32, len(b.Uniforms))
		for i, u := range b.Uniforms {
			out[i] = uint32(u)
		}
		return out
	case UNIFORM_BLOCK_REFERENCED_BY_VERTEX_SHADER:
		return b.VS
	case UNIFORM_BLOCK_REFERENCED_BY_FRAGMENT_SHADER:
		return b.FS
	}
	c.setError(INVALID_ENUM)
	return nil
}

// UniformBlockBinding assigns a block to a uniform buffer binding.
func (c *Context) UniformBlockBinding(p *Program, index, binding uint32) {
	lp := c.linked2(p)
	if lp == nil {
		return
	}
	if int64(index) >= int64(len(lp.l.Blocks)) || binding >= maxUBOBindings {
		c.setError(INVALID_VALUE)
		return
	}
	lp.blockBind[index] = binding
}

// GetUniformIndices maps names to active uniform indices.
func (c *Context) GetUniformIndices(p *Program, names []string) []uint32 {
	lp := c.linked2(p)
	if lp == nil {
		return nil
	}
	out := make([]uint32, len(names))
	for i, n := range names {
		out[i] = INVALID_INDEX
		for k := range lp.uniforms {
			u := &lp.uniforms[k]
			if u.name == n || (u.array && u.base == n) {
				out[i] = uint32(k)
				break
			}
		}
	}
	return out
}

// GetActiveUniforms returns one parameter for several uniforms: []uint32
// for TYPE/SIZE, []int32 for BLOCK_INDEX/OFFSET/strides, []bool for
// IS_ROW_MAJOR.
func (c *Context) GetActiveUniforms(p *Program, indices []uint32, pname uint32) any {
	lp := c.linked2(p)
	if lp == nil {
		return nil
	}
	for _, i := range indices {
		if int64(i) >= int64(len(lp.uniforms)) {
			c.setError(INVALID_VALUE)
			return nil
		}
	}
	switch pname {
	case UNIFORM_TYPE, UNIFORM_SIZE:
		out := make([]uint32, len(indices))
		for k, i := range indices {
			u := &lp.uniforms[i]
			if pname == UNIFORM_TYPE {
				out[k] = u.glType
			} else {
				out[k] = uint32(u.size)
			}
		}
		return out
	case UNIFORM_BLOCK_INDEX, UNIFORM_OFFSET, UNIFORM_ARRAY_STRIDE, UNIFORM_MATRIX_STRIDE:
		out := make([]int32, len(indices))
		for k, i := range indices {
			u := &lp.uniforms[i]
			if u.block < 0 {
				out[k] = -1
				continue
			}
			switch pname {
			case UNIFORM_BLOCK_INDEX:
				out[k] = int32(u.block)
			case UNIFORM_OFFSET:
				out[k] = int32(u.au.BlockOffset)
			case UNIFORM_ARRAY_STRIDE:
				out[k] = int32(u.au.ArrayStride)
			case UNIFORM_MATRIX_STRIDE:
				out[k] = int32(u.au.MatrixStride)
			}
		}
		return out
	case UNIFORM_IS_ROW_MAJOR:
		out := make([]bool, len(indices))
		for k, i := range indices {
			out[k] = lp.uniforms[i].au.RowMajor
		}
		return out
	}
	c.setError(INVALID_ENUM)
	return nil
}

// GetTransformFeedbackVarying returns captured varying index.
func (c *Context) GetTransformFeedbackVarying(p *Program, index uint32) *ActiveInfo {
	lp := c.linked2(p)
	if lp == nil {
		return nil
	}
	if int64(index) >= int64(len(lp.l.TF)) {
		c.setError(INVALID_VALUE)
		return nil
	}
	v := lp.l.TF[index]
	return &ActiveInfo{Name: v.Name, Type: glTypeOf(v.Type), Size: int32(max(v.Size, 1))}
}

// samplerConflict reports samplers of different types on one unit.
func (c *Context) samplerConflict(lp *linkedProgram) string {
	var seen [maxTextureUnits]sir.Type
	var used [maxTextureUnits]bool
	for _, e := range []*sir.Exec{lp.vs, lp.fs} {
		for _, s := range e.Samplers {
			if s.Word < 0 || s.Word >= len(lp.words) {
				continue
			}
			u := lp.words[s.Word]
			if u >= maxTextureUnits {
				continue
			}
			if used[u] && seen[u] != s.Type {
				return "conflict"
			}
			used[u], seen[u] = true, s.Type
		}
	}
	return ""
}
