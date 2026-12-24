package gles

import (
	"testing"

	"browser/platform/gpu/proto"
)

// TestVertexAttribPointerValidation verifies that the GPU helper rejects
// OpVertexAttribPointer / OpVertexAttribIPointer when no ARRAY_BUFFER is bound
// or when size/type/stride are invalid, so a subsequent draw cannot bypass
// hasBuf and read client memory.
func TestVertexAttribPointerValidation(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 1)
		e.Op(proto.OpEnableVertexAttribArray, 0)
	})

	// 1. No ARRAY_BUFFER bound: must be rejected (never allow client-memory pointers).
	h.want(proto.StatusBadValue, proto.OpVertexAttribPointer, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpVertexAttribPointer, 0, 4, glFloat, 0, 0, 0)
	})

	// 2. Valid buffer bound, but invalid size (99) or negative stride: must be
	// rejected and must NOT mark attribute 0 as having a valid buffer.
	h.want(proto.StatusBadValue, proto.OpVertexAttribPointer, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpBindBuffer, glArrayBuffer, 1)
		e.Op(proto.OpVertexAttribPointer, 0, 99, glFloat, 0, 0, 0)
	})
	h.want(proto.StatusBadValue, proto.OpVertexAttribPointer, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpVertexAttribPointer, 0, 4, glFloat, 0, 0xFFFFFFFF, 0)
	})
	h.want(proto.StatusBadValue, proto.OpVertexAttribIPointer, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpVertexAttribIPointer, 0, 4, glFloat, 0, 0) // GL_FLOAT invalid for IPointer
	})
	// Draw must still fail because attribute 0 never got a valid buffer binding.
	h.want(proto.StatusBadValue, proto.OpDrawArrays, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
	})
}

// TestTexSubImageValidation verifies that OpTexSubImage2D/3D validates target
// and rejects negative x/y/z offsets.
func TestTexSubImageValidation(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	// Invalid target for 2D sub-image.
	h.want(proto.StatusBadValue, proto.OpTexSubImage2D, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpTexSubImage2D, glTexture3D, 0, 0, 0, 4, 4, fmtRGBA, tUByte, 0, 0)
	})
	// Negative x offset.
	h.want(proto.StatusBadValue, proto.OpTexSubImage2D, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpTexSubImage2D, glTexture2D, 0, 0xFFFFFFFF, 0, 4, 4, fmtRGBA, tUByte, 0, 0)
	})
	// Invalid target for 3D sub-image.
	h.want(proto.StatusBadValue, proto.OpTexSubImage3D, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpTexSubImage3D, glTexture2D, 0, 0, 0, 0, 4, 4, 1, fmtRGBA, tUByte, 0, 0)
	})
}
