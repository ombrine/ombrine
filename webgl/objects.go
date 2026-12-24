package webgl

import "browser/webgl/tex"

// Object lifetime: creation, deletion, is*, validation and references.

// owns reports whether o belongs to this context generation.
func (c *Context) owns(o *object) bool { return o.ctx == c && o.gen == c.gen }

// checkObj validates a non-nil object argument: another context's (or an
// older generation's) object is INVALID_OPERATION, a deleted one
// deletedErr. It reports whether the object may be used.
func (c *Context) checkObj(o *object, deletedErr uint32) bool {
	if !c.owns(o) {
		c.setError(INVALID_OPERATION)
		return false
	}
	if o.deleted {
		c.setError(deletedErr)
		return false
	}
	return true
}

func (c *Context) newObject() object { return object{ctx: c, gen: c.gen} }

// track registers an object holding storage.
func (c *Context) track(o Object) {
	if !c.lost {
		c.objs[o] = struct{}{}
	}
}

// addRef/dropRef count references from container objects (framebuffer
// attachments, VAO bindings, indexed bindings); storage of a deleted
// object is released when the last reference goes.
func addRef(o Object) {
	if !nilObj(o) {
		o.base().refs++
	}
}

func (c *Context) dropRef(o Object) {
	if nilObj(o) {
		return
	}
	b := o.base()
	b.refs--
	if b.refs <= 0 {
		b.refs = 0
		if b.deleted && b.ctx == c && b.gen == c.gen {
			c.releaseStorage(o)
		}
	}
}

// nilObj reports a nil interface or a typed nil pointer.
func nilObj(o Object) bool {
	switch x := o.(type) {
	case nil:
		return true
	case *Buffer:
		return x == nil
	case *Texture:
		return x == nil
	case *Renderbuffer:
		return x == nil
	case *Framebuffer:
		return x == nil
	case *Sampler:
		return x == nil
	case *Shader:
		return x == nil
	case *Program:
		return x == nil
	case *VertexArray:
		return x == nil
	case *Query:
		return x == nil
	case *Sync:
		return x == nil
	case *TransformFeedback:
		return x == nil
	}
	return false
}

// releaseStorage frees an object's storage and its budget charge.
func (c *Context) releaseStorage(o Object) {
	if c.gpu != nil {
		c.gpu.release(o)
	}
	delete(c.objs, o)
	switch x := o.(type) {
	case *Buffer:
		c.uncharge(x.charged)
		x.charged = 0
	case *Texture:
		c.uncharge(x.charged)
		x.charged = 0
	case *Renderbuffer:
		c.uncharge(x.charged)
		x.charged = 0
	}
	freeStorage(o)
}

// freeStorage drops the pixel/byte storage of an object.
func freeStorage(o Object) {
	switch x := o.(type) {
	case *Buffer:
		x.data = nil
		x.maxIdx = idxCache{}
	case *Texture:
		if x.tx != nil {
			x.tx = tex.NewTexture(x.tx.Target)
		}
		x.version++
	case *Renderbuffer:
		x.rb = nil
	}
}

// ---------------------------------------------------------------------------
// Buffers

// Create* return an object even while the context is lost (as the WebGL
// spec now requires); it belongs to the lost generation, so it is invalid
// after a restore and holds no storage.

// CreateBuffer creates a buffer.
func (c *Context) CreateBuffer() *Buffer {
	b := &Buffer{object: c.newObject(), usage: STATIC_DRAW}
	c.track(b)
	return b
}

// IsBuffer reports whether b is a live buffer of this context that was
// bound at least once.
func (c *Context) IsBuffer(b *Buffer) bool {
	return !c.lost && b != nil && c.owns(&b.object) && !b.deleted && b.bound
}

// DeleteBuffer deletes a buffer, unbinding it from the context's (and
// the current VAO's and transform feedback's) binding points.
func (c *Context) DeleteBuffer(b *Buffer) {
	if c.lost || b == nil {
		return
	}
	if !c.owns(&b.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	if b.deleted {
		return
	}
	s := &c.st
	if s.tf.active && s.tf.uses(b) {
		// GLES 3: deleting a buffer bound to an active transform feedback
		// is allowed in GL, but WebGL 2 forbids it (INVALID_OPERATION).
		c.setError(INVALID_OPERATION)
		return
	}
	b.deleted = true
	unbind := func(p **Buffer) {
		if *p == b {
			*p = nil
		}
	}
	unbind(&s.arrayBuf)
	unbind(&s.copyRead)
	unbind(&s.copyWrite)
	unbind(&s.pixelPack)
	unbind(&s.pixelUnpack)
	unbind(&s.uboGeneric)
	for i := range s.ubo {
		if s.ubo[i].buf == b {
			c.dropRef(b)
			s.ubo[i] = indexedBinding{}
		}
	}
	vao := s.vao
	if vao.elem == b {
		vao.elem = nil
		c.dropRef(b)
	}
	for i := range vao.attribs {
		if vao.attribs[i].buf == b {
			vao.attribs[i].buf = nil
			c.dropRef(b)
		}
	}
	tf := s.tf
	unbind(&s.tfGeneric)
	for i := range tf.buffers {
		if tf.buffers[i].buf == b {
			tf.buffers[i] = indexedBinding{}
			c.dropRef(b)
		}
	}
	if b.refs == 0 {
		c.releaseStorage(b)
	}
}

// ---------------------------------------------------------------------------
// Textures, samplers, renderbuffers

// CreateTexture creates a texture.
func (c *Context) CreateTexture() *Texture {
	t := &Texture{object: c.newObject()}
	c.track(t)
	return t
}

// IsTexture reports whether t is a live, once-bound texture.
func (c *Context) IsTexture(t *Texture) bool {
	return !c.lost && t != nil && c.owns(&t.object) && !t.deleted && t.target != 0
}

// DeleteTexture deletes a texture, unbinding it from all texture units
// and detaching it from the bound framebuffers.
func (c *Context) DeleteTexture(t *Texture) {
	if c.lost || t == nil {
		return
	}
	if !c.owns(&t.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	if t.deleted {
		return
	}
	t.deleted = true
	s := &c.st
	for i := range s.units {
		u := &s.units[i]
		for _, p := range []**Texture{&u.tex2D, &u.cube, &u.tex3D, &u.tex2DArray} {
			if *p == t {
				*p = nil
			}
		}
	}
	for _, fb := range c.boundFBs() {
		for i := range fb.att {
			if fb.att[i].tex == t {
				c.detach(fb, i)
			}
		}
	}
	if t.refs == 0 {
		c.releaseStorage(t)
	}
}

// boundFBs returns the distinct bound user framebuffers.
func (c *Context) boundFBs() []*Framebuffer {
	var out []*Framebuffer
	if c.st.drawFB != nil {
		out = append(out, c.st.drawFB)
	}
	if c.st.readFB != nil && c.st.readFB != c.st.drawFB {
		out = append(out, c.st.readFB)
	}
	return out
}

// CreateSampler creates a sampler (WebGL 2).
func (c *Context) CreateSampler() *Sampler {
	if !c.need2() {
		return nil
	}
	return &Sampler{object: c.newObject(), params: tex.DefaultSampler()}
}

// IsSampler reports whether s is a live sampler.
func (c *Context) IsSampler(s *Sampler) bool {
	return !c.lost && c.version == WebGL2 && s != nil && c.owns(&s.object) && !s.deleted
}

// DeleteSampler deletes a sampler, unbinding it from all units.
func (c *Context) DeleteSampler(s *Sampler) {
	if c.lost || s == nil || !c.need2() {
		return
	}
	if !c.owns(&s.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	s.deleted = true
	if c.gpu != nil {
		c.gpu.deleteObj(&s.object)
	}
	for i := range c.st.samplers {
		if c.st.samplers[i] == s {
			c.st.samplers[i] = nil
		}
	}
}

// CreateRenderbuffer creates a renderbuffer.
func (c *Context) CreateRenderbuffer() *Renderbuffer {
	r := &Renderbuffer{object: c.newObject()}
	c.track(r)
	return r
}

// IsRenderbuffer reports whether r is a live, once-bound renderbuffer.
func (c *Context) IsRenderbuffer(r *Renderbuffer) bool {
	return !c.lost && r != nil && c.owns(&r.object) && !r.deleted && r.bound
}

// DeleteRenderbuffer deletes a renderbuffer (unbinding and detaching it
// from bound framebuffers).
func (c *Context) DeleteRenderbuffer(r *Renderbuffer) {
	if c.lost || r == nil {
		return
	}
	if !c.owns(&r.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	if r.deleted {
		return
	}
	r.deleted = true
	if c.st.rb == r {
		c.st.rb = nil
	}
	for _, fb := range c.boundFBs() {
		for i := range fb.att {
			if fb.att[i].rb == r {
				c.detach(fb, i)
			}
		}
	}
	if r.refs == 0 {
		c.releaseStorage(r)
	}
}

// ---------------------------------------------------------------------------
// Framebuffers

// CreateFramebuffer creates a framebuffer.
func (c *Context) CreateFramebuffer() *Framebuffer {
	fb := &Framebuffer{object: c.newObject(), readBuffer: COLOR_ATTACHMENT0}
	fb.drawBuffers[0] = COLOR_ATTACHMENT0
	return fb
}

// IsFramebuffer reports whether fb is a live, once-bound framebuffer.
func (c *Context) IsFramebuffer(fb *Framebuffer) bool {
	return !c.lost && fb != nil && c.owns(&fb.object) && !fb.deleted && fb.bound
}

// DeleteFramebuffer deletes a framebuffer (binding the default one where
// it was bound) and drops its attachment references.
func (c *Context) DeleteFramebuffer(fb *Framebuffer) {
	if c.lost || fb == nil {
		return
	}
	if !c.owns(&fb.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	if fb.deleted {
		return
	}
	fb.deleted = true
	if c.gpu != nil {
		c.gpu.deleteObj(&fb.object)
	}
	if c.st.drawFB == fb {
		c.st.drawFB = nil
	}
	if c.st.readFB == fb {
		c.st.readFB = nil
	}
	for i := range fb.att {
		c.detach(fb, i)
	}
}

// ---------------------------------------------------------------------------
// Shaders and programs

// CreateShader creates a shader of the given type.
func (c *Context) CreateShader(typ uint32) *Shader {
	if typ != VERTEX_SHADER && typ != FRAGMENT_SHADER {
		c.setError(INVALID_ENUM)
		return nil
	}
	return &Shader{object: c.newObject(), typ: typ}
}

// IsShader reports whether s is a live shader.
func (c *Context) IsShader(s *Shader) bool {
	return !c.lost && s != nil && c.owns(&s.object) && !shaderGone(s)
}

// DeleteShader flags a shader for deletion.
func (c *Context) DeleteShader(s *Shader) {
	if c.lost || s == nil {
		return
	}
	if !c.owns(&s.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	s.deleted = true
}

// CreateProgram creates a program.
func (c *Context) CreateProgram() *Program {
	return &Program{object: c.newObject(), binds: map[string]int{}, tfMode: INTERLEAVED_ATTRIBS}
}

// IsProgram reports whether p is a live program.
func (c *Context) IsProgram(p *Program) bool {
	return !c.lost && p != nil && c.owns(&p.object) && !c.progGone(p)
}

// DeleteProgram flags a program for deletion; its shaders are detached
// once it is no longer current.
func (c *Context) DeleteProgram(p *Program) {
	if c.lost || p == nil {
		return
	}
	if !c.owns(&p.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	if p.deleted {
		return
	}
	p.deleted = true
	if c.st.program != p {
		p.detachAll()
		c.releaseMachines(p.linked)
	}
}

func (p *Program) detachAll() {
	if p.vs != nil {
		p.vs.attached--
		p.vs = nil
	}
	if p.fs != nil {
		p.fs.attached--
		p.fs = nil
	}
}

// ---------------------------------------------------------------------------
// Vertex arrays

// CreateVertexArray creates a vertex array object (WebGL 2 or
// OES_vertex_array_object).
func (c *Context) CreateVertexArray() *VertexArray {
	if !c.needVAO() {
		return nil
	}
	v := &VertexArray{object: c.newObject()}
	initAttribs(v)
	return v
}

// LostVertexArray returns a vertex array object that is not valid in the
// context (createVertexArrayOES on an extension object lost by a restore).
func (c *Context) LostVertexArray() *VertexArray {
	v := &VertexArray{object: object{ctx: c, gen: c.gen - 1}}
	initAttribs(v)
	return v
}

func (c *Context) needVAO() bool {
	if c.version == WebGL2 || c.ext["OES_vertex_array_object"] {
		return true
	}
	c.setError(INVALID_OPERATION)
	return false
}

// IsVertexArray reports whether v is a live, once-bound VAO.
func (c *Context) IsVertexArray(v *VertexArray) bool {
	return !c.lost && v != nil && c.owns(&v.object) && !v.deleted && v.bound
}

// DeleteVertexArray deletes a VAO (binding the default one if current).
func (c *Context) DeleteVertexArray(v *VertexArray) {
	if c.lost || v == nil {
		return
	}
	if !c.owns(&v.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	if v.deleted {
		return
	}
	v.deleted = true
	if c.gpu != nil {
		c.gpu.deleteObj(&v.object)
	}
	if c.st.vao == v {
		c.st.vao = c.st.defaultVAO
	}
	if v.elem != nil {
		c.dropRef(v.elem)
		v.elem = nil
	}
	for i := range v.attribs {
		if v.attribs[i].buf != nil {
			c.dropRef(v.attribs[i].buf)
			v.attribs[i].buf = nil
		}
	}
}

// ---------------------------------------------------------------------------
// Queries, syncs, transform feedback

// CreateQuery creates a query (WebGL 2).
func (c *Context) CreateQuery() *Query {
	if !c.need2() {
		return nil
	}
	return &Query{object: c.newObject()}
}

// IsQuery reports whether q is a live query that has been begun once.
func (c *Context) IsQuery(q *Query) bool {
	return !c.lost && q != nil && c.owns(&q.object) && !q.deleted && q.target != 0
}

// DeleteQuery deletes a query (ending it if active).
func (c *Context) DeleteQuery(q *Query) {
	if c.lost || q == nil || !c.need2() {
		return
	}
	if !c.owns(&q.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	q.deleted = true
	if c.gpu != nil {
		c.gpu.deleteObj(&q.object)
	}
	if c.st.queryAny == q {
		c.st.queryAny = nil
		q.active = false
	}
	if c.st.queryTF == q {
		c.st.queryTF = nil
		q.active = false
	}
}

// FenceSync creates a fence; it becomes signaled after the next task
// boundary.
func (c *Context) FenceSync(condition, flags uint32) *Sync {
	if c.lost || !c.need2() {
		return nil
	}
	if condition != SYNC_GPU_COMMANDS_COMPLETE {
		c.setError(INVALID_ENUM)
		return nil
	}
	if flags != 0 {
		c.setError(INVALID_VALUE)
		return nil
	}
	s := &Sync{object: c.newObject()}
	if c.gpu != nil {
		c.gpu.fenceSync(s)
	}
	c.pendingS = append(c.pendingS, s)
	c.wantTask()
	return s
}

// IsSync reports whether s is a live sync.
func (c *Context) IsSync(s *Sync) bool {
	return !c.lost && s != nil && c.owns(&s.object) && !s.deleted
}

// DeleteSync deletes a sync.
func (c *Context) DeleteSync(s *Sync) {
	if c.lost || s == nil || !c.need2() {
		return
	}
	if !c.owns(&s.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	s.deleted = true
	if c.gpu != nil {
		c.gpu.deleteObj(&s.object)
	}
}

// CreateTransformFeedback creates a transform feedback object.
func (c *Context) CreateTransformFeedback() *TransformFeedback {
	if !c.need2() {
		return nil
	}
	return &TransformFeedback{object: c.newObject()}
}

// IsTransformFeedback reports whether t is live and was bound once.
func (c *Context) IsTransformFeedback(t *TransformFeedback) bool {
	return !c.lost && t != nil && c.owns(&t.object) && !t.deleted && t.bound
}

// DeleteTransformFeedback deletes a transform feedback object; deleting
// the active one is INVALID_OPERATION.
func (c *Context) DeleteTransformFeedback(t *TransformFeedback) {
	if c.lost || t == nil || !c.need2() {
		return
	}
	if !c.owns(&t.object) {
		c.setError(INVALID_OPERATION)
		return
	}
	if t.deleted {
		return
	}
	if t.active {
		c.setError(INVALID_OPERATION)
		return
	}
	t.deleted = true
	if c.gpu != nil {
		c.gpu.deleteObj(&t.object)
	}
	if c.st.tf == t {
		c.st.tf = c.st.defaultTF
	}
	for i := range t.buffers {
		if t.buffers[i].buf != nil {
			c.dropRef(t.buffers[i].buf)
			t.buffers[i] = indexedBinding{}
		}
	}
}

// need2 records INVALID_OPERATION for WebGL 2 functions called on a
// WebGL 1 context (the bindings never expose them there; this guards
// direct Go callers).
func (c *Context) need2() bool {
	if c.version == WebGL2 {
		return true
	}
	c.setError(INVALID_OPERATION)
	return false
}
