package gles

import (
	"bytes"
	"strconv"
	"time"
	"unsafe"

	"browser/platform/gpu/proto"
)

// Programs: compile and link the GLSL ES 3.00 text emitted by
// webgl/glslgen, then apply its naming conventions (_u, _sI, _BI).

// cname writes a NUL-terminated name into the scratch text buffer and
// returns its address: prefix, then the decimal i when i >= 0, then suffix.
func (e *executor) cname(prefix string, i int, suffix string) uintptr {
	b := e.s.text[:0]
	b = append(b, prefix...)
	if i >= 0 {
		b = strconv.AppendInt(b, int64(i), 10)
	}
	b = append(b, suffix...)
	b = append(b, 0)
	return uintptr(unsafe.Pointer(&e.s.text[0]))
}

func (e *executor) opProgram(a []uint32) proto.Status {
	c := e.cur
	name := a[0]
	p := c.progs[name]
	if p == nil || name == 0 {
		return proto.StatusBadObject
	}
	vsOff, vsLen, fsOff, fsLen, tfOff, tfLen := a[1], a[2], a[3], a[4], a[5], a[6]
	tfMode, nSamplers, nBlocks := a[7], a[8], a[9]
	if vsLen == 0 || fsLen == 0 || vsLen > proto.MaxShaderSource || fsLen > proto.MaxShaderSource || tfLen > maxTFText {
		return proto.StatusBadValue
	}
	if nSamplers > maxSamplerSlot || nSamplers > uint32(e.lim.maxUnits) || nBlocks > maxBlockSlot {
		return proto.StatusBadValue
	}
	vs, ok1 := e.upRef(vsOff, vsLen)
	fs, ok2 := e.upRef(fsOff, fsLen)
	tf, ok3 := e.upRef(tfOff, tfLen)
	if !ok1 || !ok2 || !ok3 {
		return proto.StatusBadRef
	}
	// Transform feedback varyings: names separated by '\n', copied out of
	// shared memory as C strings.
	s := e.s
	nTF := 0
	if tfLen > 0 {
		if tfMode != glInterleavedAttribs && tfMode != glSeparateAttribs {
			return proto.StatusBadValue
		}
		src := unsafe.Slice((*byte)(ptr(tf)), tfLen)
		buf := s.tf[:0]
		for len(src) > 0 {
			var nm []byte
			if i := bytes.IndexByte(src, '\n'); i >= 0 {
				nm, src = src[:i], src[i+1:]
			} else {
				nm, src = src, nil
			}
			if len(nm) == 0 {
				continue
			}
			if nTF >= maxTFVaryings || bytes.IndexByte(nm, 0) >= 0 {
				return proto.StatusBadValue
			}
			start := len(buf)
			buf = append(buf, nm...)
			buf = append(buf, 0)
			s.lens[nTF] = int32(start) // offsets for now
			nTF++
		}
		for i := 0; i < nTF; i++ {
			s.ptrs[i] = uintptr(unsafe.Pointer(&s.tf[s.lens[i]]))
		}
	}
	g := e.g
	vsh, ok := e.compile(glVertexShader, vs, vsLen)
	if !ok {
		p.linked = false
		return proto.StatusCompileFailed
	}
	fsh, ok := e.compile(glFragmentShader, fs, fsLen)
	if !ok {
		g.DeleteShader(vsh)
		p.linked = false
		return proto.StatusCompileFailed
	}
	prog := g.CreateProgram()
	if prog == 0 {
		g.DeleteShader(vsh)
		g.DeleteShader(fsh)
		return proto.StatusOutOfMemory
	}
	g.AttachShader(prog, vsh)
	g.AttachShader(prog, fsh)
	if nTF > 0 {
		g.TransformFeedbackVaryings(prog, int32(nTF), uintptr(unsafe.Pointer(&s.ptrs[0])), tfMode)
	}
	g.LinkProgram(prog)
	linked := g.GetProgramiv(prog, glLinkStatus) != 0
	g.DetachShader(prog, vsh)
	g.DetachShader(prog, fsh)
	g.DeleteShader(vsh)
	g.DeleteShader(fsh)
	if !linked {
		e.logf("program link failed: %s", e.infoLog(prog, true))
		g.DeleteProgram(prog)
		p.linked = false
		return proto.StatusLinkFailed
	}
	old := p.gl
	p.gl, p.linked = prog, true
	p.samplers, p.blocks = int(nSamplers), int(nBlocks)
	p.uLoc, p.uSize, p.uLocs = -1, 0, nil

	// Sampler and block bindings (glUniform needs the program current).
	g.UseProgram(prog)
	for i := 0; i < int(nSamplers); i++ {
		if l := g.GetUniformLocation(prog, e.cname("_s", i, "")); l >= 0 {
			g.Uniform1i(l, int32(i))
		}
	}
	for i := 0; i < int(nBlocks); i++ {
		if idx := g.GetUniformBlockIndex(prog, e.cname("_B", i, "")); idx != glInvalidIndex {
			g.UniformBlockBinding(prog, idx, uint32(i))
		}
	}
	e.findU(p)
	cur := uint32(0)
	if cp := c.c.prog; cp != nil && cp.linked {
		cur = cp.gl // p.gl when p itself is current: relinking makes the new executable current
	}
	g.UseProgram(cur)
	if old != 0 {
		g.DeleteProgram(old)
	}
	return proto.StatusOK
}

// findU locates the _u array: its active size and element locations.
func (e *executor) findU(p *program) {
	g := e.g
	n := g.GetProgramiv(p.gl, glActiveUniforms)
	if n > maxActiveUnif {
		n = maxActiveUnif
	}
	nameBuf := uintptr(unsafe.Pointer(&e.s.log[0]))
	for i := int32(0); i < n; i++ {
		size, _, l := g.GetActiveUniform(p.gl, uint32(i), 64, nameBuf)
		if l < 0 || l > 63 {
			continue
		}
		nm := e.s.log[:l]
		if string(nm) == "_u" || string(nm) == "_u[0]" {
			p.uSize = min(size, proto.MaxUniformVec4)
			break
		}
	}
	if p.uSize <= 0 {
		p.uSize = 0
		return
	}
	p.uLoc = g.GetUniformLocation(p.gl, e.cname("_u", -1, ""))
	if p.uLoc < 0 {
		p.uSize = 0
		return
	}
	if p.uSize == 1 {
		return
	}
	last := int(p.uSize - 1)
	if g.GetUniformLocation(p.gl, e.cname("_u[", 1, "]")) == p.uLoc+1 &&
		g.GetUniformLocation(p.gl, e.cname("_u[", last, "]")) == p.uLoc+int32(last) {
		return // consecutive element locations (every driver we know)
	}
	p.uLocs = make([]int32, p.uSize)
	for i := range p.uLocs {
		p.uLocs[i] = g.GetUniformLocation(p.gl, e.cname("_u[", i, "]"))
	}
}

// compile compiles one shader stage from shared memory.
func (e *executor) compile(typ uint32, src uintptr, n uint32) (uint32, bool) {
	g := e.g
	sh := g.CreateShader(typ)
	if sh == 0 {
		return 0, false
	}
	s := e.s
	s.ptrs[maxTFVaryings] = src
	s.lens[maxTFVaryings] = int32(n)
	g.ShaderSource(sh, 1, uintptr(unsafe.Pointer(&s.ptrs[maxTFVaryings])), uintptr(unsafe.Pointer(&s.lens[maxTFVaryings])))
	g.CompileShader(sh)
	if g.GetShaderiv(sh, glCompileStatus) == 0 {
		stage := "vertex"
		if typ == glFragmentShader {
			stage = "fragment"
		}
		e.logf("%s shader compile failed: %s", stage, e.infoLog(sh, false))
		g.DeleteShader(sh)
		return 0, false
	}
	return sh, true
}

// infoLog returns a bounded, printable copy of a shader or program log.
func (e *executor) infoLog(obj uint32, isProgram bool) string {
	buf := uintptr(unsafe.Pointer(&e.s.log[0]))
	var n int32
	if isProgram {
		n = e.g.GetProgramInfoLog(obj, maxInfoLog, buf)
	} else {
		n = e.g.GetShaderInfoLog(obj, maxInfoLog, buf)
	}
	if n < 0 || n > maxInfoLog {
		n = 0
	}
	b := make([]byte, 0, n)
	for _, ch := range e.s.log[:n] {
		if ch == '\n' || ch >= 0x20 && ch < 0x7f {
			b = append(b, ch)
		}
	}
	return string(b)
}

// Test-mode GPU hang: a fragment shader that loops while a uniform is
// positive, so the compiler cannot drop the loop.
const (
	hangVS = "#version 300 es\nvoid main(){vec2 p=vec2(float((gl_VertexID<<1)&2),float(gl_VertexID&2));gl_Position=vec4(p*2.0-1.0,0.0,1.0);}\n"
	hangFS = "#version 300 es\nprecision highp float;uniform int u;out vec4 o;void main(){float x=0.0;while(u>0){x+=1.0;if(x<-1.0)break;}o=vec4(x);}\n"
)

func (e *executor) testHang(mode uint32) {
	switch mode {
	case 1:
		var p *int
		*p = 1 //nolint: crash on purpose (test mode only)
	case 2:
		if e.cur != nil {
			e.hangDraw()
		}
	}
	for {
		time.Sleep(time.Hour)
	}
}

func (e *executor) hangDraw() {
	g := e.g
	c := e.cur
	vs, fs := []byte(hangVS), []byte(hangFS)
	vsh, ok1 := e.compile(glVertexShader, uintptr(unsafe.Pointer(&vs[0])), uint32(len(vs)))
	fsh, ok2 := e.compile(glFragmentShader, uintptr(unsafe.Pointer(&fs[0])), uint32(len(fs)))
	if !ok1 || !ok2 {
		return
	}
	prog := g.CreateProgram()
	g.AttachShader(prog, vsh)
	g.AttachShader(prog, fsh)
	g.LinkProgram(prog)
	g.UseProgram(prog)
	if l := g.GetUniformLocation(prog, e.cname("u", -1, "")); l >= 0 {
		g.Uniform1i(l, 1)
	}
	g.BindFramebuffer(glDrawFramebuffer, c.fbo)
	g.BindVertexArray(c.defVAO.gl)
	g.Viewport(0, 0, max(c.w, 1), max(c.h, 1))
	g.DrawArrays(glTriangles, 0, 3)
	g.Finish()
}
