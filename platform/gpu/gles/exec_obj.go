package gles

import (
	"unsafe"

	"browser/platform/gpu/proto"
)

// Contexts, object names, bindings, buffers and textures.

func (e *executor) makeCurrent(h uintptr) bool {
	if e.current == h {
		return true
	}
	if !e.g.makeCurrent(h) {
		return false
	}
	e.current = h
	return true
}

func (e *executor) opContext(id uint32) proto.Status {
	c, ok := e.ctxs[id]
	if !ok {
		e.cur = nil
		return proto.StatusNoContext
	}
	if !e.makeCurrent(c.egl) {
		e.cur = nil
		e.logf("eglMakeCurrent failed (%#x)", e.g.eglError())
		return proto.StatusContextLost
	}
	e.cur = c
	return proto.StatusOK
}

func (e *executor) opCreateContext(id, version uint32, flags proto.ContextFlag, w, h uint32) proto.Status {
	if id == 0 {
		return proto.StatusBadValue
	}
	if _, dup := e.ctxs[id]; dup {
		return proto.StatusBadObject
	}
	if len(e.ctxs) >= proto.MaxContexts {
		return proto.StatusOutOfMemory
	}
	if version != 1 && version != 2 || w > uint32(e.lim.maxRB) || h > uint32(e.lim.maxRB) {
		return proto.StatusBadValue
	}
	egl, err := e.g.newContext()
	if err != nil {
		e.logf("create context: %v", err)
		return proto.StatusOutOfMemory
	}
	if !e.makeCurrent(egl) {
		e.logf("eglMakeCurrent new context failed (%#x)", e.g.eglError())
		e.g.destroyContext(egl)
		return proto.StatusContextLost
	}
	c := &glctx{id: id, egl: egl, version: version, flags: flags, w: int32(w), h: int32(h),
		progs: make(map[uint32]*program), vaos: make(map[uint32]*vaoState),
		results: make([]uint32, 0, proto.MaxResults)}
	c.c.tex = make([][nTexTargets]uint32, e.lim.maxUnits)
	c.c.samplers = make([]uint32, e.lim.maxUnits)
	e.cur = c
	if st := e.setupContext(c); st != proto.StatusOK {
		e.cur = nil
		e.g.makeCurrent(0)
		e.current = 0
		e.g.destroyContext(egl)
		return st
	}
	e.ctxs[id] = c
	return proto.StatusOK
}

func (e *executor) opDestroyContext(id uint32) proto.Status {
	c, ok := e.ctxs[id]
	if !ok {
		return proto.StatusBadObject
	}
	if e.current == c.egl {
		e.g.makeCurrent(0)
		e.current = 0
	}
	e.g.destroyContext(c.egl)
	delete(e.ctxs, id)
	if e.cur == c {
		e.cur = nil
	}
	return proto.StatusOK
}

// destroyAll releases every context (end of Serve).
func (e *executor) destroyAll() {
	for id := range e.ctxs {
		e.opDestroyContext(id)
	}
	if e.current != 0 {
		e.g.makeCurrent(0)
		e.current = 0
	}
}

func (e *executor) opGen(k proto.Kind, name uint32) proto.Status {
	c := e.cur
	if k < proto.KindBuffer || k > proto.NumKinds {
		return proto.StatusBadValue
	}
	t := &c.names[k]
	if name == 0 || t.has(name) {
		return proto.StatusBadObject
	}
	if t.n >= proto.MaxObjectsPerKind {
		return proto.StatusOutOfMemory
	}
	var obj uintptr
	switch k {
	case proto.KindProgram:
		c.progs[name] = &program{uLoc: -1}
	case proto.KindSync:
		// the fence is created by OpFenceSync
	default:
		obj = e.g.gen(k)
		if obj == 0 {
			return proto.StatusOutOfMemory
		}
		if k == proto.KindVertexArray {
			c.vaos[name] = &vaoState{gl: uint32(obj)}
		}
	}
	t.put(name, obj)
	return proto.StatusOK
}

func (e *executor) opDelete(k proto.Kind, name uint32) proto.Status {
	c := e.cur
	if k < proto.KindBuffer || k > proto.NumKinds {
		return proto.StatusBadValue
	}
	if name == 0 {
		return proto.StatusBadObject
	}
	obj, ok := c.names[k].remove(name)
	if !ok {
		return proto.StatusBadObject
	}
	g := e.g
	cc := &c.c
	switch k {
	case proto.KindBuffer:
		g.del(k, obj)
		for i := range cc.buf {
			if cc.buf[i] == name {
				cc.buf[i], cc.bufGL[i] = 0, 0
			}
		}
		// GL detaches a deleted buffer from the current VAO only.
		v := cc.vao
		if v.elem == uint32(obj) {
			v.elem = 0
		}
		for i := 0; i < e.lim.maxAttribs; i++ {
			if v.buf[i] == uint32(obj) {
				v.buf[i] = 0
				v.setHasBuf(uint32(i))
			}
		}
	case proto.KindTexture:
		g.del(k, obj)
		for u := range cc.tex {
			for t := range cc.tex[u] {
				if cc.tex[u][t] == name {
					cc.tex[u][t] = 0
				}
			}
		}
	case proto.KindSampler:
		g.del(k, obj)
		for u := range cc.samplers {
			if cc.samplers[u] == name {
				cc.samplers[u] = 0
			}
		}
	case proto.KindRenderbuffer:
		g.del(k, obj)
		if cc.rb == name {
			cc.rb = 0
		}
	case proto.KindFramebuffer:
		g.del(k, obj)
		// GL reverts to framebuffer 0; WebGL to the default framebuffer.
		if cc.drawFB == name {
			g.BindFramebuffer(glDrawFramebuffer, c.fbo)
			cc.drawFB = 0
		}
		if cc.readFB == name {
			g.BindFramebuffer(glReadFramebuffer, c.fbo)
			cc.readFB = 0
		}
	case proto.KindProgram:
		p := c.progs[name]
		delete(c.progs, name)
		if p != nil && p.gl != 0 {
			if cc.prog == p {
				p.deleted = true // deleted when it stops being current
			} else {
				g.DeleteProgram(p.gl)
			}
		}
		if cc.progName == name {
			cc.progStale = true // the name is free again; the program stays current
		}
	case proto.KindVertexArray:
		g.del(k, obj)
		delete(c.vaos, name)
		if cc.vaoName == name {
			g.BindVertexArray(c.defVAO.gl)
			cc.vaoName, cc.vao = 0, c.defVAO
		}
	case proto.KindSync:
		if obj != 0 {
			g.DeleteSync(obj)
		}
	default:
		g.del(k, obj)
	}
	return proto.StatusOK
}

func (e *executor) bindBuffer(target, name uint32) proto.Status {
	c := e.cur
	ti := bufTargetIndex(target)
	if ti >= 0 && c.c.buf[ti] == name && name != 0 {
		return proto.StatusOK
	}
	b, ok := c.names[proto.KindBuffer].get(name)
	if name != 0 && !ok {
		return proto.StatusBadObject
	}
	switch {
	case ti >= 0:
		if c.c.buf[ti] == name && c.c.bufGL[ti] == uint32(b) {
			return proto.StatusOK
		}
		c.c.buf[ti], c.c.bufGL[ti] = name, uint32(b)
	case target == glElementArrayBuffer:
		c.c.vao.elem = uint32(b)
	case target == glTransformFeedbackBf:
	default:
		return proto.StatusBadValue
	}
	e.g.BindBuffer(target, uint32(b))
	return proto.StatusOK
}

func (e *executor) bindBufferIndexed(op proto.Op, a []uint32) proto.Status {
	c := e.cur
	target, index, name := a[0], a[1], a[2]
	switch target {
	case glUniformBuffer:
		if index >= uint32(e.lim.maxUBOBindings) {
			return proto.StatusBadValue
		}
	case glTransformFeedbackBf:
		if index >= uint32(e.lim.maxTFSeparate) {
			return proto.StatusBadValue
		}
	default:
		return proto.StatusBadValue
	}
	b, ok := c.names[proto.KindBuffer].get(name)
	if name != 0 && !ok {
		return proto.StatusBadObject
	}
	if op == proto.OpBindBufferBase {
		e.g.BindBufferBase(target, index, uint32(b))
	} else {
		e.g.BindBufferRange(target, index, uint32(b), uintptr(a[3]), uintptr(a[4]))
	}
	if target == glUniformBuffer { // also binds the generic binding point
		c.c.buf[btUniform], c.c.bufGL[btUniform] = name, uint32(b)
	}
	return proto.StatusOK
}

func (e *executor) opBufferData(target, size, usage, off, n uint32) proto.Status {
	if size > maxBufferBytes {
		return proto.StatusBadValue
	}
	if n > size {
		return proto.StatusBadRef
	}
	p, ok := e.upRef(off, n)
	if !ok {
		return proto.StatusBadRef
	}
	g := e.g
	switch {
	case n == size && n > 0:
		g.BufferData(target, uintptr(size), p, usage)
	case size <= zeroCap:
		g.BufferData(target, uintptr(size), e.zeroPtr, usage)
		if n > 0 {
			g.BufferSubData(target, 0, uintptr(n), p)
		}
	default:
		g.BufferData(target, uintptr(size), 0, usage)
		if n > 0 {
			g.BufferSubData(target, 0, uintptr(n), p)
		}
		for o := uint64(n); o < uint64(size); o += zeroCap {
			k := min(uint64(size)-o, zeroCap)
			g.BufferSubData(target, uintptr(o), uintptr(k), e.zeroPtr)
		}
	}
	return proto.StatusOK
}

func (e *executor) opGetBufferSubData(target, src, off, n uint32) proto.Status {
	dst, ok := e.downRef(off, n)
	if !ok {
		return proto.StatusBadRef
	}
	if n == 0 {
		return proto.StatusOK
	}
	m := e.g.MapBufferRange(target, uintptr(src), uintptr(n), glMapReadBit)
	if m == 0 {
		return proto.StatusOK // GL error, reported at the next reply
	}
	copy(unsafe.Slice((*byte)(ptr(dst)), n), unsafe.Slice((*byte)(ptr(m)), n))
	e.g.UnmapBuffer(target)
	return proto.StatusOK
}

// ptr converts an address returned by C (or into the shared mapping) to a
// pointer.
func ptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func (e *executor) bindTexture(target, name uint32) proto.Status {
	c := e.cur
	ti := texTargetIndex(target)
	if ti < 0 {
		return proto.StatusBadValue
	}
	slot := &c.c.tex[c.c.activeUnit][ti]
	if *slot == name {
		return proto.StatusOK
	}
	t, ok := c.names[proto.KindTexture].get(name)
	if name != 0 && !ok {
		return proto.StatusBadObject
	}
	e.g.BindTexture(target, uint32(t))
	*slot = name
	return proto.StatusOK
}

func (e *executor) bindSampler(unit, name uint32) proto.Status {
	c := e.cur
	if unit >= uint32(e.lim.maxUnits) {
		return proto.StatusBadValue
	}
	if c.c.samplers[unit] == name {
		return proto.StatusOK
	}
	s, ok := c.names[proto.KindSampler].get(name)
	if name != 0 && !ok {
		return proto.StatusBadObject
	}
	e.g.BindSampler(unit, uint32(s))
	c.c.samplers[unit] = name
	return proto.StatusOK
}

func (e *executor) bindRenderbuffer(name uint32) proto.Status {
	c := e.cur
	if c.c.rb == name {
		return proto.StatusOK
	}
	rb, ok := c.names[proto.KindRenderbuffer].get(name)
	if name != 0 && !ok {
		return proto.StatusBadObject
	}
	e.g.BindRenderbuffer(uint32(rb))
	c.c.rb = name
	return proto.StatusOK
}

// rbGL returns the driver name of the bound renderbuffer.
func (e *executor) rbGL() uint32 {
	c := e.cur
	rb, _ := c.names[proto.KindRenderbuffer].get(c.c.rb)
	return uint32(rb)
}

func (e *executor) bindFramebuffer(target, name uint32) proto.Status {
	c := e.cur
	var draw, read bool
	switch target {
	case glFramebuffer:
		draw, read = true, true
	case glDrawFramebuffer:
		draw = true
	case glReadFramebuffer:
		read = true
	default:
		return proto.StatusBadValue
	}
	if (!draw || c.c.drawFB == name) && (!read || c.c.readFB == name) {
		return proto.StatusOK
	}
	fb := c.fbo
	if name != 0 {
		f, ok := c.names[proto.KindFramebuffer].get(name)
		if !ok {
			return proto.StatusBadObject
		}
		fb = uint32(f)
	}
	e.g.BindFramebuffer(target, fb)
	if draw {
		c.c.drawFB = name
	}
	if read {
		c.c.readFB = name
	}
	return proto.StatusOK
}

// fbGL returns the driver framebuffer for a browser framebuffer name.
func (e *executor) fbGL(name uint32) uint32 {
	c := e.cur
	if name == 0 {
		return c.fbo
	}
	f, _ := c.names[proto.KindFramebuffer].get(name)
	return uint32(f)
}

// targetIsDefault reports whether the framebuffer bound to target is the
// context's default framebuffer (its attachments belong to the helper).
func (e *executor) targetIsDefault(target uint32) bool {
	c := e.cur
	switch target {
	case glFramebuffer, glDrawFramebuffer:
		return c.c.drawFB == 0
	case glReadFramebuffer:
		return c.c.readFB == 0
	}
	return false
}

func (e *executor) opDrawBuffers(a []uint32) proto.Status {
	c := e.cur
	n := a[0]
	if uint64(n) != uint64(len(a)-1) || n > uint32(e.lim.maxDrawBuffers) {
		return proto.StatusBadCommand
	}
	v := &e.s.u32
	copy(v[:n], a[1:])
	if c.c.drawFB == 0 {
		// The default framebuffer is an FBO here: BACK is its attachment 0.
		if n != 1 || (v[0] != glBack && v[0] != glNone) {
			return proto.StatusBadValue
		}
		if v[0] == glBack {
			v[0] = glColorAttachment0
		}
		c.defDraw = v[0]
	}
	e.g.DrawBuffers(int32(n), uintptr(unsafe.Pointer(&v[0])))
	return proto.StatusOK
}

func (e *executor) opInvalidate(a []uint32) proto.Status {
	n := a[1]
	if uint64(n) != uint64(len(a)-2) {
		return proto.StatusBadCommand
	}
	v := &e.s.u32
	copy(v[:n], a[2:])
	if e.targetIsDefault(a[0]) {
		for i := uint32(0); i < n; i++ {
			switch v[i] {
			case glColor:
				v[i] = glColorAttachment0
			case glDepth:
				v[i] = glDepthAttachment
			case glStencil:
				v[i] = glStencilAttachment
			default:
				return proto.StatusBadValue
			}
		}
	}
	if n == 0 {
		return proto.StatusOK
	}
	e.g.InvalidateFramebuffer(a[0], int32(n), uintptr(unsafe.Pointer(&v[0])))
	return proto.StatusOK
}

func (e *executor) bindVertexArray(name uint32) proto.Status {
	c := e.cur
	if c.c.vaoName == name {
		return proto.StatusOK
	}
	v := c.defVAO
	if name != 0 {
		var ok bool
		if v, ok = c.vaos[name]; !ok {
			return proto.StatusBadObject
		}
	}
	e.g.BindVertexArray(v.gl)
	c.c.vaoName, c.c.vao = name, v
	return proto.StatusOK
}

func (e *executor) useProgram(name uint32) proto.Status {
	c := e.cur
	if c.c.progName == name && !c.c.progStale {
		return proto.StatusOK
	}
	var p *program
	var gl uint32
	if name != 0 {
		p = c.progs[name]
		if p == nil || !p.linked {
			return proto.StatusBadObject
		}
		gl = p.gl
	}
	e.g.UseProgram(gl)
	e.setProg(name, p)
	return proto.StatusOK
}

// setProg records the current program, deleting a program whose deletion
// was deferred while it was current.
func (e *executor) setProg(name uint32, p *program) {
	c := e.cur
	if old := c.c.prog; old != nil && old != p && old.deleted {
		e.g.DeleteProgram(old.gl)
		old.gl = 0
	}
	c.c.progName, c.c.prog, c.c.progStale = name, p, false
}

// uniforms loads n vec4s at first into the current program's _u array.
func (e *executor) uniforms(first, n uint32, data uintptr) proto.Status {
	p := e.cur.c.prog
	if p == nil || !p.linked {
		return proto.StatusBadObject
	}
	if n > proto.MaxUniformVec4 || first >= proto.MaxUniformVec4 {
		return proto.StatusBadValue
	}
	if p.uLoc < 0 || first >= uint32(p.uSize) {
		return proto.StatusOK // inactive elements: GL ignores them too
	}
	n = min(n, uint32(p.uSize)-first)
	if p.uLocs == nil {
		e.g.Uniform4uiv(p.uLoc+int32(first), int32(n), data)
		return proto.StatusOK
	}
	for i := uint32(0); i < n; i++ {
		if l := p.uLocs[first+i]; l >= 0 {
			e.g.Uniform4uiv(l, 1, data+uintptr(16*i))
		}
	}
	return proto.StatusOK
}

// ---------------------------------------------------------------------------
// Textures

// texDims validates a texture image size and returns its byte count.
func texBytes(w, h, d uint32, bpp uint64) (uint64, bool) {
	if w > proto.MaxDim || h > proto.MaxDim || d > proto.MaxDim || bpp == 0 {
		return 0, false
	}
	n := uint64(w) * uint64(h) * uint64(d) * bpp
	return n, n <= maxTexBytes
}

// unbindUnpack makes client pointers mean client memory for a transfer
// (the protocol has no pixel-buffer uploads) and returns what to rebind.
func (e *executor) unbindUnpack() uint32 {
	c := &e.cur.c
	b := c.bufGL[btUnpack]
	if b != 0 {
		e.g.BindBuffer(glPixelUnpackBuffer, 0)
	}
	return b
}

func (e *executor) rebindUnpack(b uint32) {
	if b != 0 {
		e.g.BindBuffer(glPixelUnpackBuffer, b)
	}
}

func (e *executor) opTexImage(target, level, ifmt, w, h, d, format, typ, off, n uint32, is3D bool) proto.Status {
	if level >= maxTexLevels {
		return proto.StatusBadValue
	}
	if !is3D && target != glTexture2D && !isCubeFace(target) || is3D && target != glTexture3D && target != glTexture2DArray {
		return proto.StatusBadValue
	}
	bpp := bytesPerPixel(format, typ)
	need, ok := texBytes(w, h, d, bpp)
	if !ok {
		return proto.StatusBadValue
	}
	p, ok := e.upRef(off, n)
	if !ok || n != 0 && uint64(n) < need {
		return proto.StatusBadRef
	}
	g := e.g
	pb := e.unbindUnpack()
	defer e.rebindUnpack(pb)
	data := p
	fill := false
	if n == 0 {
		data = e.zeroPtr
		if need > zeroCap {
			data, fill = 0, true
		}
	}
	if is3D {
		g.TexImage3D(target, i32(level), i32(ifmt), i32(w), i32(h), i32(d), format, typ, data)
	} else {
		g.TexImage2D(target, i32(level), i32(ifmt), i32(w), i32(h), format, typ, data)
	}
	if fill {
		e.zeroFill(target, i32(level), w, h, d, format, typ, bpp, is3D)
	}
	return proto.StatusOK
}

func (e *executor) opTexSubImage(target, level, x, y, z, w, h, d, format, typ, off, n uint32, is3D bool) proto.Status {
	if level >= maxTexLevels || i32(x) < 0 || i32(y) < 0 || i32(z) < 0 {
		return proto.StatusBadValue
	}
	if !is3D && target != glTexture2D && !isCubeFace(target) || is3D && target != glTexture3D && target != glTexture2DArray {
		return proto.StatusBadValue
	}
	bpp := bytesPerPixel(format, typ)
	need, ok := texBytes(w, h, d, bpp)
	if !ok {
		return proto.StatusBadValue
	}
	p, ok := e.upRef(off, n)
	if !ok || n != 0 && uint64(n) < need {
		return proto.StatusBadRef
	}
	if need == 0 {
		return proto.StatusOK
	}
	pb := e.unbindUnpack()
	defer e.rebindUnpack(pb)
	if n == 0 {
		e.zeroFillAt(target, i32(level), i32(x), i32(y), i32(z), w, h, d, format, typ, bpp, is3D)
		return proto.StatusOK
	}
	if is3D {
		e.g.TexSubImage3D(target, i32(level), i32(x), i32(y), i32(z), i32(w), i32(h), i32(d), format, typ, p)
	} else {
		e.g.TexSubImage2D(target, i32(level), i32(x), i32(y), i32(w), i32(h), format, typ, p)
	}
	return proto.StatusOK
}

func (e *executor) opTexStorage(target, levels, ifmt, w, h, d uint32, is3D bool) proto.Status {
	if levels == 0 || levels > maxTexLevels {
		return proto.StatusBadValue
	}
	sf, ok := sizedFormat(ifmt)
	if !ok {
		return proto.StatusBadValue
	}
	if !is3D && target != glTexture2D && target != glTextureCubeMap || is3D && target != glTexture3D && target != glTexture2DArray {
		return proto.StatusBadValue
	}
	faces := uint64(1)
	if target == glTextureCubeMap {
		faces = 6
	}
	base, ok := texBytes(w, h, d, sf.bpp)
	if !ok || base*faces*2 > maxTexBytes { // the mip chain is < 2x the base level
		return proto.StatusBadValue
	}
	g := e.g
	if is3D {
		g.TexStorage3D(target, i32(levels), ifmt, i32(w), i32(h), i32(d))
	} else {
		g.TexStorage2D(target, i32(levels), ifmt, i32(w), i32(h))
	}
	pb := e.unbindUnpack()
	defer e.rebindUnpack(pb)
	for l := uint32(0); l < levels; l++ {
		lw, lh, ld := max(w>>l, 1), max(h>>l, 1), d
		if target == glTexture3D {
			ld = max(d>>l, 1)
		}
		if target == glTextureCubeMap {
			for f := uint32(0); f < 6; f++ {
				e.zeroFillAt(glCubePosX+f, i32(l), 0, 0, 0, lw, lh, 1, sf.format, sf.typ, sf.bpp, false)
			}
			continue
		}
		e.zeroFillAt(target, i32(l), 0, 0, 0, lw, lh, ld, sf.format, sf.typ, sf.bpp, is3D)
	}
	return proto.StatusOK
}

func (e *executor) zeroFill(target uint32, level int32, w, h, d, format, typ uint32, bpp uint64, is3D bool) {
	e.zeroFillAt(target, level, 0, 0, 0, w, h, d, format, typ, bpp, is3D)
}

// zeroFillAt writes zeros into a texture region in bands of at most
// zeroCap bytes (a row of MaxDim pixels of 16 bytes is 256 KiB).
func (e *executor) zeroFillAt(target uint32, level, x, y, z int32, w, h, d, format, typ uint32, bpp uint64, is3D bool) {
	row := uint64(w) * bpp
	if row == 0 || h == 0 || d == 0 {
		return
	}
	g := e.g
	slice := row * uint64(h)
	if !is3D {
		rows := uint32(min(zeroCap/row, uint64(h)))
		for yy := uint32(0); yy < h; yy += rows {
			k := min(rows, h-yy)
			g.TexSubImage2D(target, level, x, y+int32(yy), int32(w), int32(k), format, typ, e.zeroPtr)
		}
		return
	}
	if slice <= zeroCap {
		ns := uint32(min(zeroCap/slice, uint64(d)))
		for zz := uint32(0); zz < d; zz += ns {
			k := min(ns, d-zz)
			g.TexSubImage3D(target, level, x, y, z+int32(zz), int32(w), int32(h), int32(k), format, typ, e.zeroPtr)
		}
		return
	}
	rows := uint32(min(zeroCap/row, uint64(h)))
	for zz := uint32(0); zz < d; zz++ {
		for yy := uint32(0); yy < h; yy += rows {
			k := min(rows, h-yy)
			g.TexSubImage3D(target, level, x, y+int32(yy), z+int32(zz), int32(w), int32(k), 1, format, typ, e.zeroPtr)
		}
	}
}
