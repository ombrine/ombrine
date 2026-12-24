package webgl

import "math"

// Vertex attributes and vertex array objects.

type vertexAttrib struct {
	enabled    bool
	size       int32
	typ        uint32
	normalized bool
	integer    bool
	stride     int32 // as specified (0 = tightly packed)
	offset     int64
	divisor    uint32
	buf        *Buffer
}

// effStride is the distance between consecutive elements.
func (a *vertexAttrib) effStride() int64 {
	if a.stride != 0 {
		return int64(a.stride)
	}
	return a.elemBytes()
}

// elemBytes is the size of one element.
func (a *vertexAttrib) elemBytes() int64 {
	switch a.typ {
	case INT_2_10_10_10_REV, UNSIGNED_INT_2_10_10_10_REV:
		return 4
	}
	return int64(a.size) * int64(attribTypeSize(a.typ))
}

func initAttribs(v *VertexArray) {
	for i := range v.attribs {
		v.attribs[i] = vertexAttrib{size: 4, typ: FLOAT}
	}
}

func attribTypeSize(t uint32) int {
	switch t {
	case BYTE, UNSIGNED_BYTE:
		return 1
	case SHORT, UNSIGNED_SHORT, HALF_FLOAT:
		return 2
	case INT, UNSIGNED_INT, FLOAT, INT_2_10_10_10_REV, UNSIGNED_INT_2_10_10_10_REV:
		return 4
	}
	return 0
}

func (c *Context) attribIndex(i uint32) bool {
	if i >= maxVertexAttribs {
		c.setError(INVALID_VALUE)
		return false
	}
	return true
}

// EnableVertexAttribArray enables a vertex attribute array.
func (c *Context) EnableVertexAttribArray(i uint32) {
	if !c.lost && c.attribIndex(i) {
		c.st.vao.attribs[i].enabled = true
	}
}

// DisableVertexAttribArray disables a vertex attribute array.
func (c *Context) DisableVertexAttribArray(i uint32) {
	if !c.lost && c.attribIndex(i) {
		c.st.vao.attribs[i].enabled = false
	}
}

// VertexAttribPointer specifies a float vertex attribute array.
func (c *Context) VertexAttribPointer(i uint32, size int32, typ uint32, normalized bool, stride int32, offset int64) {
	c.attribPointer(i, size, typ, normalized, false, stride, offset)
}

// VertexAttribIPointer specifies an integer vertex attribute array
// (WebGL 2).
func (c *Context) VertexAttribIPointer(i uint32, size int32, typ uint32, stride int32, offset int64) {
	if c.lost || !c.need2() {
		return
	}
	c.attribPointer(i, size, typ, false, true, stride, offset)
}

func (c *Context) attribPointer(i uint32, size int32, typ uint32, normalized, integer bool, stride int32, offset int64) {
	if c.lost || !c.attribIndex(i) {
		return
	}
	gl2 := c.version == WebGL2
	switch typ {
	case BYTE, UNSIGNED_BYTE, SHORT, UNSIGNED_SHORT:
	case FLOAT:
		if integer {
			c.setError(INVALID_ENUM)
			return
		}
	case INT, UNSIGNED_INT:
		if !gl2 {
			c.setError(INVALID_ENUM)
			return
		}
	case HALF_FLOAT, INT_2_10_10_10_REV, UNSIGNED_INT_2_10_10_10_REV:
		if !gl2 || integer {
			c.setError(INVALID_ENUM)
			return
		}
	default:
		c.setError(INVALID_ENUM)
		return
	}
	if size < 1 || size > 4 {
		c.setError(INVALID_VALUE)
		return
	}
	if (typ == INT_2_10_10_10_REV || typ == UNSIGNED_INT_2_10_10_10_REV) && size != 4 {
		c.setError(INVALID_OPERATION)
		return
	}
	if stride < 0 || stride > 255 || offset < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	ts := int64(attribTypeSize(typ))
	if offset%ts != 0 || int64(stride)%ts != 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.st.arrayBuf == nil && offset != 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	a := &c.st.vao.attribs[i]
	if a.buf != c.st.arrayBuf {
		addRef(c.st.arrayBuf)
		c.dropRef(a.buf)
	}
	a.buf = c.st.arrayBuf
	a.size, a.typ, a.normalized, a.integer, a.stride, a.offset = size, typ, normalized, integer, stride, offset
}

// VertexAttribDivisor sets an attribute's instance divisor (WebGL 2 or
// ANGLE_instanced_arrays).
func (c *Context) VertexAttribDivisor(i, divisor uint32) {
	if c.lost {
		return
	}
	if c.version != WebGL2 && !c.ext["ANGLE_instanced_arrays"] {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.attribIndex(i) {
		c.st.vao.attribs[i].divisor = divisor
	}
}

// VertexAttribf sets a constant float attribute from up to 4 components
// (missing ones default to 0, 0, 0, 1): vertexAttrib[1234]f[v]. For the
// v forms the bindings check the array length (INVALID_VALUE when short).
func (c *Context) VertexAttribf(i uint32, v []float32) {
	if c.lost || !c.attribIndex(i) {
		return
	}
	val := [4]float32{0, 0, 0, 1}
	copy(val[:], v)
	var a attribValue
	for k := range val {
		a.v[k] = math.Float32bits(val[k])
	}
	c.st.attribs[i] = a
}

// VertexAttribI4i sets a constant int attribute (WebGL 2).
func (c *Context) VertexAttribI4i(i uint32, v [4]int32) {
	if c.lost || !c.need2() || !c.attribIndex(i) {
		return
	}
	a := attribValue{kind: 1}
	for k := range v {
		a.v[k] = uint32(v[k])
	}
	c.st.attribs[i] = a
}

// VertexAttribI4ui sets a constant uint attribute (WebGL 2).
func (c *Context) VertexAttribI4ui(i uint32, v [4]uint32) {
	if c.lost || !c.need2() || !c.attribIndex(i) {
		return
	}
	c.st.attribs[i] = attribValue{kind: 2, v: v}
}

// GetVertexAttrib returns a vertex attribute parameter: bool, int32,
// uint32, *Buffer, or for CURRENT_VERTEX_ATTRIB a []float32, []int32 or
// []uint32 of 4 elements (nil on error).
func (c *Context) GetVertexAttrib(i uint32, pname uint32) any {
	if c.lost || !c.attribIndex(i) {
		return nil
	}
	a := &c.st.vao.attribs[i]
	switch pname {
	case VERTEX_ATTRIB_ARRAY_BUFFER_BINDING:
		return a.buf
	case VERTEX_ATTRIB_ARRAY_ENABLED:
		return a.enabled
	case VERTEX_ATTRIB_ARRAY_SIZE:
		return a.size
	case VERTEX_ATTRIB_ARRAY_STRIDE:
		return a.stride
	case VERTEX_ATTRIB_ARRAY_TYPE:
		return a.typ
	case VERTEX_ATTRIB_ARRAY_NORMALIZED:
		return a.normalized
	case CURRENT_VERTEX_ATTRIB:
		v := c.st.attribs[i]
		switch v.kind {
		case 1:
			out := make([]int32, 4)
			for k := range out {
				out[k] = int32(v.v[k])
			}
			return out
		case 2:
			out := make([]uint32, 4)
			copy(out, v.v[:])
			return out
		}
		out := make([]float32, 4)
		for k := range out {
			out[k] = math.Float32frombits(v.v[k])
		}
		return out
	case VERTEX_ATTRIB_ARRAY_DIVISOR:
		if c.version == WebGL2 || c.ext["ANGLE_instanced_arrays"] {
			return int32(a.divisor)
		}
	case VERTEX_ATTRIB_ARRAY_INTEGER:
		if c.version == WebGL2 {
			return a.integer
		}
	}
	c.setError(INVALID_ENUM)
	return nil
}

// GetVertexAttribOffset returns VERTEX_ATTRIB_ARRAY_POINTER.
func (c *Context) GetVertexAttribOffset(i uint32, pname uint32) int64 {
	if c.lost || !c.attribIndex(i) {
		return 0
	}
	if pname != VERTEX_ATTRIB_ARRAY_POINTER {
		c.setError(INVALID_ENUM)
		return 0
	}
	return c.st.vao.attribs[i].offset
}

// BindVertexArray binds a VAO (nil: the default one).
func (c *Context) BindVertexArray(v *VertexArray) {
	if c.lost || !c.needVAO() {
		return
	}
	if v == nil {
		c.st.vao = c.st.defaultVAO
		return
	}
	if !c.checkObj(&v.object, INVALID_OPERATION) {
		return
	}
	v.bound = true
	c.st.vao = v
}
