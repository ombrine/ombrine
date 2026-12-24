package webgl

import "encoding/binary"

// Buffer objects: bindings, data specification, copies, readback and the
// element index range cache.

// maxBufferBytes bounds one buffer (the budgets usually bind first).
const maxBufferBytes = 1 << 30

// bufferSlot returns the binding point of a generic buffer target (nil
// and INVALID_ENUM for unknown targets).
func (c *Context) bufferSlot(target uint32) **Buffer {
	s := &c.st
	switch target {
	case ARRAY_BUFFER:
		return &s.arrayBuf
	case ELEMENT_ARRAY_BUFFER:
		return &s.vao.elem
	}
	if c.version == WebGL2 {
		switch target {
		case COPY_READ_BUFFER:
			return &s.copyRead
		case COPY_WRITE_BUFFER:
			return &s.copyWrite
		case PIXEL_PACK_BUFFER:
			return &s.pixelPack
		case PIXEL_UNPACK_BUFFER:
			return &s.pixelUnpack
		case TRANSFORM_FEEDBACK_BUFFER:
			return &s.tfGeneric
		case UNIFORM_BUFFER:
			return &s.uboGeneric
		}
	}
	c.setError(INVALID_ENUM)
	return nil
}

// checkBufferTarget applies WebGL's element-array binding restriction
// and fixes the buffer's kind on its first typed bind.
func (c *Context) checkBufferTarget(b *Buffer, target uint32) bool {
	if target == COPY_READ_BUFFER || target == COPY_WRITE_BUFFER {
		// any buffer may be bound there; an untyped one becomes "other
		// data" (WebGL 2 5.1)
		if b.elemTyp == 0 {
			b.elemTyp = 2
		}
		return true
	}
	kind := int8(2)
	if target == ELEMENT_ARRAY_BUFFER {
		kind = 1
	}
	if b.elemTyp != 0 && b.elemTyp != kind {
		c.setError(INVALID_OPERATION)
		return false
	}
	b.elemTyp = kind
	return true
}

// BindBuffer binds b (nil unbinds) to a target.
func (c *Context) BindBuffer(target uint32, b *Buffer) {
	if c.lost {
		return
	}
	if b != nil && !c.checkObj(&b.object, INVALID_OPERATION) {
		return
	}
	slot := c.bufferSlot(target)
	if slot == nil {
		return
	}
	if b != nil {
		if !c.checkBufferTarget(b, target) {
			return
		}
		b.bound = true
	}
	if target == ELEMENT_ARRAY_BUFFER {
		if *slot != b {
			addRef(b)
			old := *slot
			*slot = b
			c.dropRef(old)
		}
		return
	}
	*slot = b
}

// indexedSlot returns the indexed binding array for a target.
func (c *Context) indexedSlot(target uint32, index uint32) *indexedBinding {
	switch target {
	case TRANSFORM_FEEDBACK_BUFFER:
		if index >= maxTFBuffers {
			c.setError(INVALID_VALUE)
			return nil
		}
		return &c.st.tf.buffers[index]
	case UNIFORM_BUFFER:
		if index >= maxUBOBindings {
			c.setError(INVALID_VALUE)
			return nil
		}
		return &c.st.ubo[index]
	}
	c.setError(INVALID_ENUM)
	return nil
}

// BindBufferBase binds the whole of b to an indexed target (and the
// generic binding).
func (c *Context) BindBufferBase(target, index uint32, b *Buffer) {
	c.bindBufferIndexed(target, index, b, 0, 0, false)
}

// BindBufferRange binds a range of b to an indexed target.
func (c *Context) BindBufferRange(target, index uint32, b *Buffer, offset, size int64) {
	c.bindBufferIndexed(target, index, b, offset, size, true)
}

func (c *Context) bindBufferIndexed(target, index uint32, b *Buffer, offset, size int64, ranged bool) {
	if c.lost || !c.need2() {
		return
	}
	if b != nil && !c.checkObj(&b.object, INVALID_OPERATION) {
		return
	}
	if target == TRANSFORM_FEEDBACK_BUFFER && c.st.tf.active {
		c.setError(INVALID_OPERATION)
		return
	}
	slot := c.indexedSlot(target, index)
	if slot == nil {
		return
	}
	if ranged && b != nil {
		if offset < 0 || size <= 0 {
			c.setError(INVALID_VALUE)
			return
		}
		if target == TRANSFORM_FEEDBACK_BUFFER && (offset%4 != 0 || size%4 != 0) {
			c.setError(INVALID_VALUE)
			return
		}
		if target == UNIFORM_BUFFER && offset%uboOffsetAlign != 0 {
			c.setError(INVALID_VALUE)
			return
		}
	}
	if b != nil {
		if !c.checkBufferTarget(b, target) {
			return
		}
		b.bound = true
	}
	if !ranged {
		offset, size = 0, 0
	}
	if b == nil {
		offset, size = 0, 0
	}
	addRef(b)
	old := slot.buf
	*slot = indexedBinding{buf: b, offset: offset, size: size}
	c.dropRef(old)
	if target == UNIFORM_BUFFER {
		c.st.uboGeneric = b
	} else {
		c.st.tfGeneric = b
	}
}

// boundBuffer returns the buffer bound to target, recording
// INVALID_OPERATION when none is (and INVALID_ENUM for bad targets).
func (c *Context) boundBuffer(target uint32) *Buffer {
	slot := c.bufferSlot(target)
	if slot == nil {
		return nil
	}
	if *slot == nil {
		c.setError(INVALID_OPERATION)
		return nil
	}
	return *slot
}

func (c *Context) validUsage(u uint32) bool {
	switch u {
	case STREAM_DRAW, STATIC_DRAW, DYNAMIC_DRAW:
		return true
	case STREAM_READ, STREAM_COPY, STATIC_READ, STATIC_COPY, DYNAMIC_READ, DYNAMIC_COPY:
		return c.version == WebGL2
	}
	return false
}

// viewRange applies a WebGL 2 (srcOffset, length) pair counted in
// elements of the view to its bytes; ok is false (INVALID_VALUE recorded)
// when out of range. length 0 means "to the end".
func (c *Context) viewRange(v *View, srcOffset, length uint64) ([]byte, bool) {
	es := uint64(v.Type.ElementSize())
	n := uint64(len(v.Bytes)) / es
	if srcOffset > n {
		c.setError(INVALID_VALUE)
		return nil, false
	}
	if length == 0 {
		length = n - srcOffset
	}
	if length > n-srcOffset {
		c.setError(INVALID_VALUE)
		return nil, false
	}
	return v.Bytes[srcOffset*es : (srcOffset+length)*es], true
}

// setBufferData replaces a buffer's store (charging the budgets).
func (c *Context) setBufferData(b *Buffer, size int64, src []byte, usage uint32) {
	if c.tfConflict(b) {
		c.setError(INVALID_OPERATION)
		return
	}
	if size > maxBufferBytes {
		c.setError(OUT_OF_MEMORY)
		return
	}
	delta := size - b.charged
	if !c.charge(delta) {
		c.setError(OUT_OF_MEMORY)
		return
	}
	b.charged = size
	if int64(cap(b.data)) >= size && size > 0 && int64(cap(b.data)) <= 2*size {
		b.data = b.data[:size]
		clear(b.data)
	} else {
		b.data = make([]byte, size)
	}
	copy(b.data, src)
	b.usage = usage
	b.maxIdx.reset()
	if c.gpu != nil {
		c.gpu.bufferData(b, src == nil)
	}
}

// BufferDataSize implements bufferData(target, size, usage): a
// zero-filled store of size bytes.
func (c *Context) BufferDataSize(target uint32, size int64, usage uint32) {
	if c.lost {
		return
	}
	b := c.boundBuffer(target)
	if b == nil {
		return
	}
	if !c.validUsage(usage) {
		c.setError(INVALID_ENUM)
		return
	}
	if size < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	c.setBufferData(b, size, nil, usage)
}

// BufferData implements bufferData(target, srcData, usage[, srcOffset[,
// length]]). A nil data is null (INVALID_VALUE).
func (c *Context) BufferData(target uint32, data *View, usage uint32, srcOffset, length uint64) {
	defer c.guardOp("BufferData")
	if c.lost {
		return
	}
	if data == nil {
		c.setError(INVALID_VALUE)
		return
	}
	b := c.boundBuffer(target)
	if b == nil {
		return
	}
	if !c.validUsage(usage) {
		c.setError(INVALID_ENUM)
		return
	}
	src, ok := c.viewRange(data, srcOffset, length)
	if !ok {
		return
	}
	c.setBufferData(b, int64(len(src)), src, usage)
}

// BufferSubData implements bufferSubData(target, dstByteOffset, srcData[,
// srcOffset[, length]]).
func (c *Context) BufferSubData(target uint32, dstOffset int64, data *View, srcOffset, length uint64) {
	defer c.guardOp("BufferSubData")
	if c.lost {
		return
	}
	if data == nil {
		c.setError(INVALID_VALUE)
		return
	}
	b := c.boundBuffer(target)
	if b == nil {
		return
	}
	if dstOffset < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	src, ok := c.viewRange(data, srcOffset, length)
	if !ok {
		return
	}
	if dstOffset > int64(len(b.data)) || int64(len(src)) > int64(len(b.data))-dstOffset {
		c.setError(INVALID_VALUE)
		return
	}
	if c.tfConflict(b) {
		c.setError(INVALID_OPERATION)
		return
	}
	copy(b.data[dstOffset:], src)
	b.maxIdx.reset()
	if c.gpu != nil {
		c.gpu.bufferSub(b, dstOffset, int64(len(src)))
	}
}

// CopyBufferSubData copies between two bound buffers (WebGL 2).
func (c *Context) CopyBufferSubData(readTarget, writeTarget uint32, readOffset, writeOffset, size int64) {
	defer c.guardOp("CopyBufferSubData")
	if c.lost || !c.need2() {
		return
	}
	src := c.boundBuffer(readTarget)
	if src == nil {
		return
	}
	dst := c.boundBuffer(writeTarget)
	if dst == nil {
		return
	}
	if readOffset < 0 || writeOffset < 0 || size < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	if readOffset > int64(len(src.data)) || size > int64(len(src.data))-readOffset ||
		writeOffset > int64(len(dst.data)) || size > int64(len(dst.data))-writeOffset {
		c.setError(INVALID_VALUE)
		return
	}
	if src.elemTyp != 0 && dst.elemTyp != 0 && src.elemTyp != dst.elemTyp {
		c.setError(INVALID_OPERATION)
		return
	}
	if src == dst {
		lo, hi := readOffset, writeOffset
		if lo > hi {
			lo, hi = hi, lo
		}
		if lo+size > hi {
			c.setError(INVALID_VALUE)
			return
		}
	}
	if c.tfConflict(src) || c.tfConflict(dst) {
		c.setError(INVALID_OPERATION)
		return
	}
	copy(dst.data[writeOffset:writeOffset+size], src.data[readOffset:readOffset+size])
	dst.maxIdx.reset()
	if c.gpu != nil {
		c.gpu.copyBuffer(src, dst, readOffset, writeOffset, size)
	}
}

// GetBufferSubData reads buffer bytes into dst (WebGL 2).
func (c *Context) GetBufferSubData(target uint32, srcOffset int64, dst *View, dstOffset, length uint64) {
	defer c.guardOp("GetBufferSubData")
	if c.lost || !c.need2() {
		return
	}
	if dst == nil {
		c.setError(INVALID_VALUE)
		return
	}
	if srcOffset < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	b := c.boundBuffer(target)
	if b == nil {
		return
	}
	if c.tfConflict(b) || (target == TRANSFORM_FEEDBACK_BUFFER && c.st.tf.active) {
		c.setError(INVALID_OPERATION)
		return
	}
	out, ok := c.viewRange(dst, dstOffset, length)
	if !ok {
		return
	}
	if srcOffset > int64(len(b.data)) || int64(len(out)) > int64(len(b.data))-srcOffset {
		c.setError(INVALID_VALUE)
		return
	}
	if c.gpu != nil {
		c.gpu.fresh(b)
	}
	copy(out, b.data[srcOffset:])
}

// tfConflict reports whether b is bound to the active transform
// feedback (WebGL 2: such a buffer may not be used elsewhere).
func (c *Context) tfConflict(b *Buffer) bool {
	if b == nil {
		return false
	}
	for tf := range c.tfActive {
		if tf.uses(b) {
			return true
		}
	}
	return c.doubleBound(b)
}

// tfBound reports whether b is on an indexed binding of the bound
// transform feedback object.
func (c *Context) tfBound(b *Buffer) bool {
	return b != nil && c.st.tf != nil && c.st.tf.uses(b)
}

// nonTFBound reports whether b is bound to a binding point other than
// the transform feedback ones (the generic TRANSFORM_FEEDBACK_BUFFER
// binding does not count).
func (c *Context) nonTFBound(b *Buffer) bool {
	s := &c.st
	if b == s.arrayBuf || b == s.vao.elem || b == s.copyRead || b == s.copyWrite ||
		b == s.pixelPack || b == s.pixelUnpack || b == s.uboGeneric {
		return true
	}
	for i := range s.ubo {
		if s.ubo[i].buf == b {
			return true
		}
	}
	return false
}

// doubleBound applies the WebGL 2 rule (5.1) against a buffer bound for
// transform feedback and to another binding point at the same time.
func (c *Context) doubleBound(b *Buffer) bool {
	return c.version == WebGL2 && c.tfBound(b) && c.nonTFBound(b)
}

// tfDrawConflict checks a draw against the bound transform feedback
// object's buffers: they must not be read by the draw, and while
// feedback is active they must not be bound anywhere else.
func (c *Context) tfDrawConflict() bool {
	tf := c.st.tf
	if tf == nil || !tf.active || tf.paused {
		return false
	}
	for i := range tf.buffers {
		b := tf.buffers[i].buf
		if b == nil {
			continue
		}
		if c.nonTFBound(b) {
			return true
		}
		for j := i + 1; j < len(tf.buffers); j++ {
			if tf.buffers[j].buf == b {
				return true // one buffer on two TF binding points
			}
		}
	}
	return false
}

func (t *TransformFeedback) uses(b *Buffer) bool {
	for i := range t.buffers {
		if t.buffers[i].buf == b {
			return true
		}
	}
	return false
}

// GetBufferParameter returns BUFFER_SIZE or BUFFER_USAGE of the buffer
// bound to target (nil on error).
func (c *Context) GetBufferParameter(target, pname uint32) any {
	if c.lost {
		return nil
	}
	slot := c.bufferSlot(target)
	if slot == nil {
		return nil
	}
	b := *slot
	if pname != BUFFER_SIZE && pname != BUFFER_USAGE {
		c.setError(INVALID_ENUM)
		return nil
	}
	if b == nil {
		c.setError(INVALID_OPERATION)
		return nil
	}
	if pname == BUFFER_SIZE {
		return int64(len(b.data))
	}
	return uint32(b.usage)
}

// ---------------------------------------------------------------------------
// Element index range cache

type idxKey struct {
	typ           uint32
	offset, count int64
}

// idxCache caches the maximum index of element buffer ranges (cleared
// whenever the buffer's data changes).
type idxCache struct {
	m map[idxKey]uint32
}

func (ic *idxCache) reset() { ic.m = nil }

// maxIndex returns the largest index among count indices of typ at
// offset (the caller checked the range is in bounds).
func (b *Buffer) maxIndex(typ uint32, offset, count int64) uint32 {
	k := idxKey{typ, offset, count}
	if v, ok := b.maxIdx.m[k]; ok {
		return v
	}
	var mx uint32
	d := b.data[offset:]
	switch typ {
	case UNSIGNED_BYTE:
		for _, x := range d[:count] {
			if uint32(x) > mx {
				mx = uint32(x)
			}
		}
	case UNSIGNED_SHORT:
		for i := int64(0); i < count; i++ {
			if x := uint32(binary.LittleEndian.Uint16(d[2*i:])); x > mx {
				mx = x
			}
		}
	case UNSIGNED_INT:
		for i := int64(0); i < count; i++ {
			if x := binary.LittleEndian.Uint32(d[4*i:]); x > mx {
				mx = x
			}
		}
	}
	if b.maxIdx.m == nil || len(b.maxIdx.m) >= 64 {
		b.maxIdx.m = map[idxKey]uint32{}
	}
	b.maxIdx.m[k] = mx
	return mx
}
