package webgl

import (
	"encoding/binary"
	"math"

	"browser/webgl/sir"
	"browser/webgl/tex"
)

// Draw calls: WebGL validation. Execution is in pipeline.go.

// drawCall describes one validated draw.
type drawCall struct {
	mode      uint32
	first     int64 // drawArrays
	count     int64
	instances int64
	indexed   bool
	idxType   uint32
	idxOffset int64
	maxVertex int64 // largest vertex index fetched (-1: none)
	lp        *linkedProgram
}

func validMode(m uint32) bool { return m <= TRIANGLE_FAN }

// DrawArrays draws count vertices from first.
func (c *Context) DrawArrays(mode uint32, first, count int32) {
	c.drawArrays(mode, first, count, 1, false)
}

// DrawArraysInstanced draws instances (WebGL 2 or ANGLE_instanced_arrays).
func (c *Context) DrawArraysInstanced(mode uint32, first, count, instances int32) {
	if c.lost {
		return
	}
	if c.version != WebGL2 && !c.ext["ANGLE_instanced_arrays"] {
		c.setError(INVALID_OPERATION)
		return
	}
	c.drawArrays(mode, first, count, instances, true)
}

// DrawElements draws count indices of typ at byte offset of the element
// array buffer.
func (c *Context) DrawElements(mode uint32, count int32, typ uint32, offset int64) {
	c.drawElements(mode, count, typ, offset, 1, false)
}

// DrawElementsInstanced draws indexed instances.
func (c *Context) DrawElementsInstanced(mode uint32, count int32, typ uint32, offset int64, instances int32) {
	if c.lost {
		return
	}
	if c.version != WebGL2 && !c.ext["ANGLE_instanced_arrays"] {
		c.setError(INVALID_OPERATION)
		return
	}
	c.drawElements(mode, count, typ, offset, instances, true)
}

// DrawRangeElements is drawElements with an index range hint (WebGL 2).
func (c *Context) DrawRangeElements(mode uint32, start, end uint32, count int32, typ uint32, offset int64) {
	if c.lost || !c.need2() {
		return
	}
	if end < start {
		c.setError(INVALID_VALUE)
		return
	}
	c.drawElements(mode, count, typ, offset, 1, false)
}

func (c *Context) drawArrays(mode uint32, first, count, instances int32, instanced bool) {
	defer c.guardOp("drawArrays")
	if c.lost {
		return
	}
	if !validMode(mode) {
		c.setError(INVALID_ENUM)
		return
	}
	if first < 0 || count < 0 || instances < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	d := drawCall{mode: mode, first: int64(first), count: int64(count), instances: int64(instances)}
	d.maxVertex = int64(first) + int64(count) - 1
	if !c.validateDraw(&d, instanced) {
		return
	}
	if count == 0 || instances == 0 {
		return
	}
	c.runDraw(&d)
}

func (c *Context) drawElements(mode uint32, count int32, typ uint32, offset int64, instances int32, instanced bool) {
	defer c.guardOp("drawElements")
	if c.lost {
		return
	}
	if !validMode(mode) {
		c.setError(INVALID_ENUM)
		return
	}
	var size int64
	switch typ {
	case UNSIGNED_BYTE:
		size = 1
	case UNSIGNED_SHORT:
		size = 2
	case UNSIGNED_INT:
		if c.version != WebGL2 && !c.ext["OES_element_index_uint"] {
			c.setError(INVALID_ENUM)
			return
		}
		size = 4
	default:
		c.setError(INVALID_ENUM)
		return
	}
	if count < 0 || offset < 0 || instances < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	if offset%size != 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.st.tf.active && !c.st.tf.paused {
		c.setError(INVALID_OPERATION)
		return
	}
	eb := c.st.vao.elem
	if eb == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	if count > 0 && instances > 0 && (offset > int64(len(eb.data)) || int64(count)*size > int64(len(eb.data))-offset) {
		c.setError(INVALID_OPERATION)
		return
	}
	d := drawCall{mode: mode, count: int64(count), instances: int64(instances), indexed: true, idxType: typ, idxOffset: offset, maxVertex: -1}
	if count > 0 && instances > 0 { // the range was checked only then
		if c.gpu != nil {
			c.gpu.fresh(eb)
		}
		d.maxVertex = int64(c.maxIndex(eb, typ, offset, int64(count)))
	}
	if !c.validateDraw(&d, instanced) {
		return
	}
	if count == 0 || instances == 0 {
		return
	}
	c.runDraw(&d)
}

// restartIndex is the primitive restart value of an index type (WebGL 2
// always enables PRIMITIVE_RESTART_FIXED_INDEX).
func restartIndex(typ uint32) uint32 {
	switch typ {
	case UNSIGNED_BYTE:
		return 0xFF
	case UNSIGNED_SHORT:
		return 0xFFFF
	}
	return 0xFFFFFFFF
}

// maxIndex returns the largest index used (excluding the restart index in
// WebGL 2); -1 as uint32 max is impossible since restart is excluded, so
// a range made only of restart indices yields 0.
func (c *Context) maxIndex(b *Buffer, typ uint32, offset, count int64) uint32 {
	size := int64(1)
	switch typ {
	case UNSIGNED_SHORT:
		size = 2
	case UNSIGNED_INT:
		size = 4
	}
	if offset < 0 || count < 0 || offset > int64(len(b.data)) || count > (int64(len(b.data))-offset)/size {
		return 0 // out of range: callers check first (defensive)
	}
	if c.version != WebGL2 {
		return b.maxIndex(typ, offset, count)
	}
	m := b.maxIndex(typ, offset, count)
	if m != restartIndex(typ) {
		return m
	}
	// slow path: the maximum is the restart index; scan for the largest
	// other value (cached under a distinct key)
	k := idxKey{typ | 0x80000000, offset, count}
	if v, ok := b.maxIdx.m[k]; ok {
		return v
	}
	var mx uint32
	r := restartIndex(typ)
	d := b.data[offset:]
	for i := int64(0); i < count; i++ {
		var x uint32
		switch typ {
		case UNSIGNED_BYTE:
			x = uint32(d[i])
		case UNSIGNED_SHORT:
			x = uint32(binary.LittleEndian.Uint16(d[2*i:]))
		default:
			x = binary.LittleEndian.Uint32(d[4*i:])
		}
		if x != r && x > mx {
			mx = x
		}
	}
	if b.maxIdx.m == nil || len(b.maxIdx.m) >= 64 {
		b.maxIdx.m = map[idxKey]uint32{}
	}
	b.maxIdx.m[k] = mx
	return mx
}

// attribKind is the input kind a shader attribute type needs: 0 float,
// 1 int, 2 uint.
func attribKind(t sir.Type) uint8 {
	switch sirTypes[t].kind {
	case 1:
		return 1
	case 2:
		return 2
	}
	return 0
}

// attribLocations returns the attribute locations a VS input occupies
// and the components per location.
func attribSlots(v *sir.IOVar) (n, comps int) {
	ti := sirTypes[v.Type]
	if ti.cols > 0 {
		n, comps = ti.cols, ti.rows
	} else {
		n, comps = 1, ti.comps
	}
	if v.Array > 0 {
		n *= v.Array
	}
	return n, comps
}

// validateDraw applies the WebGL draw-time checks; it records the error
// and returns false on failure.
func (c *Context) validateDraw(d *drawCall, instanced bool) bool {
	s := &c.st
	p := s.program
	if p == nil || p.linked == nil {
		c.setError(INVALID_OPERATION)
		return false
	}
	d.lp = p.linked
	if !c.drawComplete() {
		return false
	}
	tf := s.tf
	if tf.active && !tf.paused {
		if d.mode != tf.mode || tf.prog != p || tf.progLink != p.linkCount {
			c.setError(INVALID_OPERATION)
			return false
		}
	}
	if !c.checkStencilMasks() {
		return false
	}
	lp := d.lp
	// Vertex attributes.
	va := s.vao
	for i := range va.attribs {
		a := &va.attribs[i]
		if a.enabled && a.buf == nil {
			c.setError(INVALID_OPERATION)
			return false
		}
	}
	hasZeroDivisor := false
	for i := range lp.vs.Inputs {
		in := &lp.vs.Inputs[i]
		if in.Builtin != sir.NotBuiltin || in.Location < 0 {
			continue
		}
		n, _ := attribSlots(in)
		kind := attribKind(in.Type)
		for k := 0; k < n; k++ {
			loc := in.Location + k
			if loc >= maxVertexAttribs {
				break
			}
			a := &va.attribs[loc]
			if !a.enabled {
				if c.version == WebGL2 && s.attribs[loc].kind != kind {
					c.setError(INVALID_OPERATION)
					return false
				}
				continue
			}
			if c.version == WebGL2 {
				ak := uint8(0)
				if a.integer {
					ak = 1
					if a.typ == UNSIGNED_BYTE || a.typ == UNSIGNED_SHORT || a.typ == UNSIGNED_INT {
						ak = 2
					}
				}
				if ak != kind {
					c.setError(INVALID_OPERATION)
					return false
				}
			}
			if a.buf.deleted && !c.owns(&a.buf.object) {
				c.setError(INVALID_OPERATION)
				return false
			}
			if c.tfBound(a.buf) {
				c.setError(INVALID_OPERATION)
				return false
			}
			var last int64
			if a.divisor == 0 {
				hasZeroDivisor = true
				last = d.maxVertex
			} else {
				last = (d.instances - 1) / int64(a.divisor)
			}
			if last < 0 || d.count == 0 || d.instances == 0 {
				continue
			}
			need := a.offset + a.effStride()*last + a.elemBytes()
			if need > int64(len(a.buf.data)) || need < 0 {
				c.setError(INVALID_OPERATION)
				return false
			}
		}
	}
	if instanced && c.version == WebGL1 && !hasZeroDivisor && len(lp.vs.Inputs) > 0 {
		anyAttr := false
		for i := range lp.vs.Inputs {
			if lp.vs.Inputs[i].Builtin == sir.NotBuiltin {
				anyAttr = true
			}
		}
		if anyAttr {
			c.setError(INVALID_OPERATION)
			return false
		}
	}
	if (d.indexed && c.tfBound(va.elem)) || c.tfDrawConflict() {
		c.setError(INVALID_OPERATION)
		return false
	}
	// Uniform blocks.
	for i, b := range lp.l.Blocks {
		ib := &s.ubo[lp.blockBind[i]]
		if ib.buf == nil {
			c.setError(INVALID_OPERATION)
			return false
		}
		size := int64(len(ib.buf.data)) - ib.offset
		if ib.size > 0 && ib.size < size {
			size = ib.size
		}
		if size < int64(b.DataSize) {
			c.setError(INVALID_OPERATION)
			return false
		}
		if c.tfBound(ib.buf) {
			c.setError(INVALID_OPERATION)
			return false
		}
	}
	// Samplers: type conflicts, feedback loops, format/sampler mismatch.
	if c.samplerConflict(lp) != "" {
		c.setError(INVALID_OPERATION)
		return false
	}
	if !c.checkSamplers(lp) {
		return false
	}
	if !c.checkOutputs(lp) {
		return false
	}
	// Transform feedback space.
	if tf.active && !tf.paused {
		if !c.tfHasRoom(d) {
			c.setError(INVALID_OPERATION)
			return false
		}
	}
	return true
}

// checkStencilMasks applies WebGL's rule that front and back stencil
// reference, value mask and write mask agree (on the stencil bits).
func (c *Context) checkStencilMasks() bool {
	if !c.st.stencilTest {
		return true // stencil test and writes are off together
	}
	bits := c.fbBits(STENCIL_BITS)
	if bits == 0 {
		return true
	}
	m := uint32(1)<<uint(bits) - 1
	f, b := &c.st.stencil[0], &c.st.stencil[1]
	clampRef := func(r int32) uint32 {
		if r < 0 {
			return 0
		}
		if uint32(r) > m {
			return m
		}
		return uint32(r)
	}
	if clampRef(f.ref) != clampRef(b.ref) || f.valueMask&m != b.valueMask&m || f.writeMask&m != b.writeMask&m {
		c.setError(INVALID_OPERATION)
		return false
	}
	return true
}

// samplerTexture resolves the texture a sampler slot reads (nil: none).
func (c *Context) samplerTexture(lp *linkedProgram, s *sir.Sampler) (*Texture, int) {
	if s.Word < 0 || s.Word >= len(lp.words) {
		return nil, -1
	}
	unit := lp.words[s.Word]
	if unit >= maxTextureUnits {
		return nil, -1
	}
	u := &c.st.units[unit]
	var t *Texture
	switch samplerTarget(s.Type) {
	case TEXTURE_2D:
		t = u.tex2D
	case TEXTURE_CUBE_MAP:
		t = u.cube
	case TEXTURE_3D:
		t = u.tex3D
	case TEXTURE_2D_ARRAY:
		t = u.tex2DArray
	}
	return t, int(unit)
}

// samplerState returns the sampler parameters in effect on a unit for t.
func (c *Context) samplerState(t *Texture, unit int) *tex.Sampler {
	if so := c.st.samplers[unit]; so != nil {
		return &so.params
	}
	return &t.tx.Params
}

func (c *Context) checkSamplers(lp *linkedProgram) bool {
	cp := c.caps()
	for _, e := range []*sir.Exec{lp.vs, lp.fs} {
		for i := range e.Samplers {
			s := &e.Samplers[i]
			t, unit := c.samplerTexture(lp, s)
			if t == nil || t.tx == nil {
				continue
			}
			// incomplete textures sample constant black: no feedback loop
			// and no format checks
			ss := c.samplerState(t, unit)
			if !t.tx.Complete(cp, ss) {
				continue
			}
			// Feedback loop: the texture is attached to the draw framebuffer.
			if fb := c.st.drawFB; fb != nil {
				for k := range fb.att {
					if fb.att[k].tex == t && c.levelSampled(t, unit, fb.att[k].level) {
						c.setError(INVALID_OPERATION)
						return false
					}
				}
			}
			if c.version != WebGL2 {
				continue
			}
			img := t.tx.BaseImage()
			if img == nil {
				continue
			}
			f := img.Fmt
			kind := sirTypes[s.Type].gl
			wantInt := kind == INT_SAMPLER_2D || kind == INT_SAMPLER_3D || kind == INT_SAMPLER_CUBE || kind == INT_SAMPLER_2D_ARRAY
			wantUint := kind == UNSIGNED_INT_SAMPLER_2D || kind == UNSIGNED_INT_SAMPLER_3D || kind == UNSIGNED_INT_SAMPLER_CUBE || kind == UNSIGNED_INT_SAMPLER_2D_ARRAY
			shadow := kind == SAMPLER_2D_SHADOW || kind == SAMPLER_CUBE_SHADOW || kind == SAMPLER_2D_ARRAY_SHADOW
			switch {
			case wantInt != (f.Kind == tex.KindInt), wantUint != (f.Kind == tex.KindUint):
				c.setError(INVALID_OPERATION)
				return false
			case shadow && (!f.HasDepth() || ss.CompareMode == NONE):
				c.setError(INVALID_OPERATION)
				return false
			case !shadow && f.HasDepth() && ss.CompareMode != NONE:
				c.setError(INVALID_OPERATION)
				return false
			}
		}
	}
	return true
}

// levelSampled reports whether sampling t on unit may read level.
func (c *Context) levelSampled(t *Texture, unit int, level int32) bool {
	base, q := texBaseQ(t)
	ss := c.samplerState(t, unit)
	if ss.MinFilter == NEAREST || ss.MinFilter == LINEAR {
		return level == base
	}
	return level >= base && level <= q
}

// checkOutputs verifies that fragment outputs match the draw buffer
// component types and the float blending rules.
func (c *Context) checkOutputs(lp *linkedProgram) bool {
	fb := c.st.drawFB
	if fb == nil {
		return true
	}
	cp := c.caps()
	for i := 0; i < maxDrawBuffers; i++ {
		db := fb.drawBuffers[i]
		if db == NONE {
			continue
		}
		img := fb.att[db-COLOR_ATTACHMENT0].image()
		if img == nil {
			continue
		}
		f := img.Fmt
		if c.st.blend && f.Is32F() && cp.Ext&tex.ExtFloatBlend == 0 {
			c.setError(INVALID_OPERATION)
			return false
		}
		if c.version != WebGL2 {
			continue
		}
		found := false
		for _, o := range lp.fs.Outputs {
			loc, n := max(o.Location, 0), max(o.Array, 1)
			switch o.Builtin {
			case sir.NotBuiltin:
			case sir.FragColor:
				loc, n = 0, 1 // ESSL 1.00 in WebGL 2: color number zero only
			case sir.FragData:
				n = 1
			default:
				continue
			}
			if i < loc || i >= loc+n {
				continue
			}
			found = true
			k := attribKind(o.Type)
			ok := (k == 0 && !f.IsInteger()) || (k == 1 && f.Kind == tex.KindInt) || (k == 2 && f.Kind == tex.KindUint)
			if !ok {
				c.setError(INVALID_OPERATION)
				return false
			}
		}
		// WebGL 2: an active draw buffer needs a fragment output, unless
		// nothing can be written
		m := c.st.colorMask
		if !found && !c.st.rasterDiscard && (m[0] || m[1] || m[2] || m[3]) {
			c.setError(INVALID_OPERATION)
			return false
		}
	}
	return true
}

// verticesPerPrim returns the vertices of one captured primitive.
func verticesPerPrim(mode uint32) int64 {
	switch mode {
	case LINES:
		return 2
	case TRIANGLES:
		return 3
	}
	return 1
}

// tfHasRoom checks the transform feedback buffers can hold the draw.
func (c *Context) tfHasRoom(d *drawCall) bool {
	tf := c.st.tf
	lp := tf.prog.linked
	if lp == nil {
		return false
	}
	vpp := verticesPerPrim(tf.mode)
	per := d.count / vpp * vpp
	if d.instances > 0 && per > math.MaxInt64/d.instances {
		return false
	}
	verts := per * d.instances
	sizes := c.tfStrides(lp, tf.prog.tfMode)
	for i, stride := range sizes {
		b := &tf.buffers[i]
		if b.buf == nil {
			return false
		}
		avail := c.tfAvail(b) - tf.written[i]
		if avail < 0 || (stride > 0 && verts > avail/stride) {
			return false
		}
	}
	return true
}

// tfStrides returns the bytes per vertex written to each TF buffer.
func (c *Context) tfStrides(lp *linkedProgram, mode uint32) []int64 {
	if mode == SEPARATE_ATTRIBS {
		out := make([]int64, len(lp.l.TF))
		for i, v := range lp.l.TF {
			out[i] = int64(v.Count) * 4
		}
		return out
	}
	var n int64
	for _, v := range lp.l.TF {
		n += int64(v.Count) * 4
	}
	return []int64{n}
}

// tfAvail is the capacity in bytes of an indexed TF binding.
func (c *Context) tfAvail(b *indexedBinding) int64 {
	if b.buf == nil {
		return 0
	}
	size := int64(len(b.buf.data)) - b.offset
	if b.size > 0 && b.size < size {
		size = b.size
	}
	if size < 0 {
		return 0
	}
	return size
}
