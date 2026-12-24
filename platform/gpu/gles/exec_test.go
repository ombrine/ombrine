package gles

import (
	"encoding/binary"
	"strings"
	"testing"

	"browser/platform/gpu/proto"
)

const (
	tUp   = 1 << 19
	tDown = 1 << 19
)

type harness struct {
	t       *testing.T
	f       *fakeGL
	e       *executor
	replies []proto.Reply
	exits   []int
}

func newHarness(t testing.TB) *harness {
	h := &harness{f: newFake()}
	if tt, ok := t.(*testing.T); ok {
		h.t = tt
	}
	shm := make([]byte, tUp+tDown)
	h.e = newExecutor(h.f, shm, tUp, tDown, limits{})
	h.e.logw = nil
	h.f.e = h.e
	h.e.send = func(b []byte) error {
		var r proto.Reply
		if err := proto.ParseReply(b, &r); err != nil {
			panic("bad reply: " + err.Error())
		}
		r.Results = append([]uint32(nil), r.Results...)
		h.replies = append(h.replies, r)
		return nil
	}
	h.e.exit = func(code int) { h.exits = append(h.exits, code) }
	return h
}

// run sends one message and returns the last reply it produced.
func (h *harness) run(build func(e *proto.Encoder)) proto.Reply {
	var enc proto.Encoder
	build(&enc)
	enc.Op(proto.OpReply, 99)
	n := len(h.replies)
	if err := h.e.handle(enc.AppendBytes(nil)); err != nil {
		h.t.Fatalf("handle: %v", err)
	}
	if len(h.replies) == n {
		h.t.Fatal("no reply")
	}
	return h.replies[len(h.replies)-1]
}

func (h *harness) ok(build func(e *proto.Encoder)) proto.Reply {
	h.t.Helper()
	r := h.run(build)
	if r.Status != proto.StatusOK {
		h.t.Fatalf("status %v at %v (gl %#x)", r.Status, r.FailedOp, r.GLError)
	}
	return r
}

func (h *harness) want(st proto.Status, op proto.Op, build func(e *proto.Encoder)) {
	h.t.Helper()
	r := h.run(build)
	if r.Status != st || r.FailedOp != op {
		h.t.Fatalf("got %v at %v, want %v at %v", r.Status, r.FailedOp, st, op)
	}
}

func create(e *proto.Encoder) {
	e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha|proto.FlagDepth|proto.FlagStencil), 64, 32)
}

func TestCreateClearPresent(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpClearColor, proto.F(1), 0, 0, proto.F(1))
		e.Op(proto.OpClear, glColorBufferBit)
		e.Op(proto.OpPresent, tUp, 64*32*4, 0)
	})
	if got := h.e.shm[tUp]; got != 0xAB {
		t.Fatalf("present did not write the download area: %#x", got)
	}
	// too small a destination
	h.want(proto.StatusBadRef, proto.OpPresent, func(e *proto.Encoder) {
		e.Op(proto.OpPresent, tUp, 64*32*4-1, 0)
	})
	// destination in the upload area
	h.want(proto.StatusBadRef, proto.OpPresent, func(e *proto.Encoder) {
		e.Op(proto.OpPresent, 0, 64*32*4, 0)
	})
}

func TestNoContext(t *testing.T) {
	h := newHarness(t)
	h.want(proto.StatusNoContext, proto.OpClear, func(e *proto.Encoder) { e.Op(proto.OpClear, glColorBufferBit) })
	h.want(proto.StatusNoContext, proto.OpContext, func(e *proto.Encoder) { e.Op(proto.OpContext, 5) })
	h.ok(create)
	h.want(proto.StatusBadObject, proto.OpCreateContext, create)
}

func TestNames(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.want(proto.StatusBadObject, proto.OpBindTexture, func(e *proto.Encoder) { e.Op(proto.OpBindTexture, glTexture2D, 7) })
	h.ok(func(e *proto.Encoder) { e.Op(proto.OpGen, uint32(proto.KindTexture), 7) })
	h.want(proto.StatusBadObject, proto.OpGen, func(e *proto.Encoder) { e.Op(proto.OpGen, uint32(proto.KindTexture), 7) })
	h.want(proto.StatusBadObject, proto.OpGen, func(e *proto.Encoder) { e.Op(proto.OpGen, uint32(proto.KindTexture), 0) })
	h.want(proto.StatusBadValue, proto.OpGen, func(e *proto.Encoder) { e.Op(proto.OpGen, 99, 1) })
	h.ok(func(e *proto.Encoder) { e.Op(proto.OpBindTexture, glTexture2D, 7) })
	// a large (sparse) name
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindTexture), 0xFFFFFFF0)
		e.Op(proto.OpBindTexture, glTexture2D, 0xFFFFFFF0)
		e.Op(proto.OpDelete, uint32(proto.KindTexture), 0xFFFFFFF0)
	})
	h.want(proto.StatusBadObject, proto.OpDelete, func(e *proto.Encoder) { e.Op(proto.OpDelete, uint32(proto.KindTexture), 0xFFFFFFF0) })
	h.ok(func(e *proto.Encoder) { e.Op(proto.OpDelete, uint32(proto.KindTexture), 7) })
	h.want(proto.StatusBadObject, proto.OpBindTexture, func(e *proto.Encoder) { e.Op(proto.OpBindTexture, glTexture2D, 7) })
}

func TestRefsAndSizes(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindTexture), 1)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 16, 16, fmtRGBA, tUByte, 0, 16*16*4)
	})
	h.want(proto.StatusBadRef, proto.OpTexImage2D, func(e *proto.Encoder) {
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 16, 16, fmtRGBA, tUByte, 0, 16*16*4-1)
	})
	h.want(proto.StatusBadRef, proto.OpTexImage2D, func(e *proto.Encoder) {
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 16, 16, fmtRGBA, tUByte, tUp-100, 16*16*4)
	})
	h.want(proto.StatusBadRef, proto.OpTexImage2D, func(e *proto.Encoder) {
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 1, 1, fmtRGBA, tUByte, 0xFFFFFFF0, 0x20)
	})
	h.want(proto.StatusBadValue, proto.OpTexImage2D, func(e *proto.Encoder) {
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 20000, 1, fmtRGBA, tUByte, 0, 0)
	})
	h.want(proto.StatusBadValue, proto.OpTexImage2D, func(e *proto.Encoder) {
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 1, 1, 0x1234, tUByte, 0, 0)
	})
	h.want(proto.StatusBadRef, proto.OpBufferData, func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 1)
		e.Op(proto.OpBindBuffer, glArrayBuffer, 1)
		e.Op(proto.OpBufferData, glArrayBuffer, 16, glStaticDraw, 0, 17)
	})
	h.want(proto.StatusBadRef, proto.OpReadPixels, func(e *proto.Encoder) {
		e.Op(proto.OpReadPixels, 0, 0, 4, 4, fmtRGBA, tUByte, tUp, 63)
	})
	h.ok(func(e *proto.Encoder) { e.Op(proto.OpReadPixels, 0, 0, 4, 4, fmtRGBA, tUByte, tUp, 64) })
	h.want(proto.StatusBadRef, proto.OpGetBufferSubData, func(e *proto.Encoder) {
		e.Op(proto.OpGetBufferSubData, glArrayBuffer, 0, 0, 16)
	})
	h.ok(func(e *proto.Encoder) { e.Op(proto.OpGetBufferSubData, glArrayBuffer, 0, tUp+16, 16) })
}

func TestZeroFillBands(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.f.record = true
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindTexture), 1)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpTexImage2D, glTexture2D, 0, 0x8814, 2048, 2048, fmtRGBA, tFloat, 0, 0) // 64 MiB
	})
	var img, sub int
	for _, c := range h.f.calls {
		if strings.HasPrefix(c, "TexImage2D 2048x2048 data=false") {
			img++
		}
		if strings.HasPrefix(c, "TexSubImage2D") {
			sub++
		}
	}
	if img != 1 || sub != 16 {
		t.Fatalf("zero fill: %d TexImage2D(NULL), %d bands; calls %q", img, sub, h.f.calls)
	}
	h.f.calls = nil
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpTexStorage2D, glTextureCubeMap, 3, glRGBA8, 64, 64)
	})
	sub = 0
	for _, c := range h.f.calls {
		if strings.HasPrefix(c, "TexSubImage2D") {
			sub++
		}
	}
	if sub != 18 {
		t.Fatalf("cube storage zero fill: %d calls, want 18", sub)
	}
}

func TestRedundantBindsSkipped(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.f.record = true
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindTexture), 1)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpActiveTexture, 0)
		e.Op(proto.OpEnable, glBlend)
		e.Op(proto.OpEnable, glBlend)
		e.Op(proto.OpViewport, 0, 0, 64, 32) // equals the initial viewport
		e.Op(proto.OpBindFramebuffer, glFramebuffer, 0)
		e.Op(proto.OpBindVertexArray, 0)
	})
	n := 0
	for _, c := range h.f.calls {
		switch {
		case strings.HasPrefix(c, "BindTexture"), strings.HasPrefix(c, "Enable"), strings.HasPrefix(c, "Viewport"),
			strings.HasPrefix(c, "BindFramebuffer"), strings.HasPrefix(c, "BindVertexArray"), strings.HasPrefix(c, "ActiveTexture"):
			n++
		}
	}
	if n != 2 {
		t.Fatalf("got calls %q, want one BindTexture and one Enable", h.f.calls)
	}
}

func TestDefaultFramebufferMapping(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.f.record = true
	h.ok(func(e *proto.Encoder) { e.Op(proto.OpDrawBuffers, 1, glBack) })
	if got := h.f.calls[len(h.f.calls)-1]; got != "DrawBuffers 0x8ce0" {
		t.Fatalf("got %q", got)
	}
	h.want(proto.StatusBadValue, proto.OpDrawBuffers, func(e *proto.Encoder) { e.Op(proto.OpDrawBuffers, 1, glColorAttachment0) })
	h.want(proto.StatusBadValue, proto.OpFramebufferRenderbuffer, func(e *proto.Encoder) {
		e.Op(proto.OpFramebufferRenderbuffer, glFramebuffer, glColorAttachment0, 0)
	})
	// Present with a non-default state set must restore it.
	h.f.calls = nil
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpDrawBuffers, 1, glNone)
		e.Op(proto.OpColorMask, 1, 0, 1, 0)
		e.Op(proto.OpEnable, glScissorTest)
		e.Op(proto.OpPresent, tUp, 64*32*4, 0)
	})
	j := strings.Join(h.f.calls, "\n")
	for _, want := range []string{"Disable 0xc11", "ColorMask true true true true", "DrawBuffers 0x8ce0", "ClearBufferfv 0x1800",
		"ClearBufferfi 0x84f9", "DrawBuffers 0x0", "ColorMask true false true false", "Enable 0xc11"} {
		if !strings.Contains(j, want) {
			t.Errorf("present: missing %q in\n%s", want, j)
		}
	}
}

func TestDrawValidation(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.want(proto.StatusBadValue, proto.OpDrawArrays, func(e *proto.Encoder) {
		e.Op(proto.OpEnableVertexAttribArray, 0)
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
	})
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 1)
		e.Op(proto.OpBindBuffer, glArrayBuffer, 1)
		e.Op(proto.OpVertexAttribPointer, 0, 2, glFloat, 0, 8, 0)
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
	})
	h.want(proto.StatusBadValue, proto.OpDrawElements, func(e *proto.Encoder) {
		e.Op(proto.OpDrawElements, glTriangles, 3, glUnsignedShort, 0, 1)
	})
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 2)
		e.Op(proto.OpBindBuffer, glElementArrayBuffer, 2)
		e.Op(proto.OpDrawElements, glTriangles, 3, glUnsignedShort, 0, 1)
	})
	// deleting the attribute's buffer detaches it from the current VAO
	h.want(proto.StatusBadValue, proto.OpDrawArrays, func(e *proto.Encoder) {
		e.Op(proto.OpDelete, uint32(proto.KindBuffer), 1)
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
	})
	h.want(proto.StatusBadValue, proto.OpBeginQuery, func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindQuery), 1)
		e.Op(proto.OpBeginQuery, 0x88BF, 1) // TIME_ELAPSED_EXT: never
	})
}

func TestProgramAndUniforms(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	vs, fs := "void main(){}", "void main(){}"
	copy(h.e.shm, vs+fs+"a\nb\n")
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindProgram), 3)
		e.Op(proto.OpProgram, 3, 0, uint32(len(vs)), uint32(len(vs)), uint32(len(fs)), uint32(len(vs)+len(fs)), 4, glInterleavedAttribs, 2, 1)
		e.Op(proto.OpUseProgram, 3)
	})
	h.f.record = true
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpUniformWords, append([]uint32{6, 4}, make([]uint32, 16)...)...) // fake _u has 8 elements: clamped to 2
		e.Op(proto.OpUniformRef, 9, 1, 0, 16)                                        // beyond the array: ignored
	})
	if len(h.f.calls) != 1 || h.f.calls[0] != "Uniform4uiv 6 2" {
		t.Fatalf("got %q", h.f.calls)
	}
	h.want(proto.StatusBadCommand, proto.OpUniformWords, func(e *proto.Encoder) {
		e.Op(proto.OpUniformWords, 0, 2, 1, 2, 3, 4)
	})
	h.f.compileOK = false
	h.want(proto.StatusCompileFailed, proto.OpProgram, func(e *proto.Encoder) {
		e.Op(proto.OpProgram, 3, 0, uint32(len(vs)), uint32(len(vs)), uint32(len(fs)), 0, 0, 0, 0, 0)
	})
	h.want(proto.StatusBadObject, proto.OpUseProgram, func(e *proto.Encoder) {
		e.Op(proto.OpUseProgram, 0)
		e.Op(proto.OpUseProgram, 3)
	})
	h.f.compileOK, h.f.linkOK = true, false
	h.want(proto.StatusLinkFailed, proto.OpProgram, func(e *proto.Encoder) {
		e.Op(proto.OpProgram, 3, 0, uint32(len(vs)), uint32(len(vs)), uint32(len(fs)), 0, 0, 0, 0, 0)
	})
	h.want(proto.StatusBadObject, proto.OpProgram, func(e *proto.Encoder) {
		e.Op(proto.OpProgram, 4, 0, uint32(len(vs)), uint32(len(vs)), uint32(len(fs)), 0, 0, 0, 0, 0)
	})
}

func TestResultsAndReset(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	r := h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpGen, uint32(proto.KindQuery), 1)
		e.Op(proto.OpQueryResult, 1)
		e.Op(proto.OpGen, uint32(proto.KindSync), 2)
		e.Op(proto.OpFenceSync, 2)
		e.Op(proto.OpFenceStatus, 2)
	})
	if len(r.Results) != 3 || r.Results[0] != 1 || r.Results[2] != 1 {
		t.Fatalf("results %v", r.Results)
	}
	h.f.errQueue = []uint32{glInvalidOp, glOutOfMemory}
	r = h.run(func(e *proto.Encoder) {})
	if r.Status != proto.StatusGLError || r.GLError != glInvalidOp {
		t.Fatalf("GL error reply: %+v", r)
	}
	h.f.reset = proto.ResetGuilty
	var enc proto.Encoder
	enc.Op(proto.OpReply, 5)
	if err := h.e.handle(enc.AppendBytes(nil)); err != errReset {
		t.Fatalf("handle after reset: %v", err)
	}
	last := h.replies[len(h.replies)-1]
	if last.Reset != proto.ResetGuilty || last.Status != proto.StatusContextLost || len(h.exits) != 1 {
		t.Fatalf("reset reply %+v exits %v", last, h.exits)
	}
}

func TestMalformed(t *testing.T) {
	h := newHarness(t)
	// truncated command followed by a reply: the reply is still answered
	msg := []byte{}
	for _, w := range []uint32{uint32(proto.OpViewport)<<16 | 9, 1, 2, uint32(proto.OpReply)<<16 | 1, 77} {
		msg = binary.LittleEndian.AppendUint32(msg, w)
	}
	if err := h.e.handle(msg); err != nil {
		t.Fatal(err)
	}
	if len(h.replies) != 1 || h.replies[0].Status != proto.StatusBadCommand || h.replies[0].Token != 77 {
		t.Fatalf("replies %+v", h.replies)
	}
	if err := h.e.handle([]byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	h.want(proto.StatusBadCommand, proto.OpNop, func(e *proto.Encoder) {}) // reported at the next reply
	h.ok(create)
	h.want(proto.StatusUnsupported, proto.OpTestHang, func(e *proto.Encoder) { e.Op(proto.OpTestHang, 0) })
}

func TestMultipleContexts(t *testing.T) {
	h := newHarness(t)
	h.ok(create)
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 2, 1, 0, 8, 8)
		e.Op(proto.OpGen, uint32(proto.KindTexture), 1)
	})
	// names are per context: 1 exists in context 2 only
	h.want(proto.StatusBadObject, proto.OpBindTexture, func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
	})
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpContext, 2)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpResize, 300, 200)
		e.Op(proto.OpPresent, tUp, 300*200*4, uint32(proto.PresentPreserve))
		e.Op(proto.OpDestroyContext, 2)
	})
	h.want(proto.StatusNoContext, proto.OpClear, func(e *proto.Encoder) { e.Op(proto.OpClear, glColorBufferBit) })
	h.ok(func(e *proto.Encoder) { e.Op(proto.OpContext, 1) })
}

func TestAntialiasResolve(t *testing.T) {
	h := newHarness(t)
	h.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha|proto.FlagAntialias), 16, 16)
	})
	h.f.record = true
	h.ok(func(e *proto.Encoder) { e.Op(proto.OpReadPixels, 0, 0, 2, 2, fmtRGBA, tUByte, tUp, 16) })
	j := strings.Join(h.f.calls, "\n")
	if !strings.Contains(j, "Blit") || !strings.Contains(j, "ReadPixels 2x2") {
		t.Fatalf("no resolve before readPixels:\n%s", j)
	}
}

// seedMessages returns valid command streams for the fuzzer's corpus.
func seedMessages() [][]byte {
	var out [][]byte
	add := func(build func(e *proto.Encoder)) {
		var e proto.Encoder
		build(&e)
		e.Op(proto.OpReply, 1)
		out = append(out, e.AppendBytes(nil))
	}
	add(create)
	add(func(e *proto.Encoder) {
		create(e)
		e.Op(proto.OpGen, uint32(proto.KindTexture), 1)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 16, 16, fmtRGBA, tUByte, 0, 0)
		e.Op(proto.OpTexStorage3D, glTexture2DArray, 2, glRGBA8, 8, 8, 4)
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 2)
		e.Op(proto.OpBindBuffer, glArrayBuffer, 2)
		e.Op(proto.OpBufferData, glArrayBuffer, 64, glStaticDraw, 0, 32)
		e.Op(proto.OpVertexAttribPointer, 0, 2, glFloat, 0, 8, 0)
		e.Op(proto.OpEnableVertexAttribArray, 0)
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
		e.Op(proto.OpGen, uint32(proto.KindRenderbuffer), 3)
		e.Op(proto.OpBindRenderbuffer, 3)
		e.Op(proto.OpRenderbufferStorage, 0x8D7C, 4, 4, 0)
		e.Op(proto.OpGen, uint32(proto.KindFramebuffer), 4)
		e.Op(proto.OpBindFramebuffer, glFramebuffer, 4)
		e.Op(proto.OpFramebufferRenderbuffer, glFramebuffer, glColorAttachment0, 3)
		e.Op(proto.OpInvalidateFramebuffer, glFramebuffer, 1, glColorAttachment0)
		e.Op(proto.OpDelete, uint32(proto.KindFramebuffer), 4)
		e.Op(proto.OpReadPixels, 0, 0, 4, 4, fmtRGBA, tUByte, tUp, 64)
		e.Op(proto.OpPresent, tUp, 64*32*4, 0)
	})
	add(func(e *proto.Encoder) {
		create(e)
		e.Op(proto.OpGen, uint32(proto.KindProgram), 1)
		e.Op(proto.OpProgram, 1, 0, 8, 8, 8, 16, 4, glSeparateAttribs, 1, 1)
		e.Op(proto.OpUseProgram, 1)
		e.Op(proto.OpUniformWords, 0, 1, 1, 2, 3, 4)
		e.Op(proto.OpGen, uint32(proto.KindQuery), 2)
		e.Op(proto.OpBeginQuery, glAnySamplesPassed, 2)
		e.Op(proto.OpEndQuery, glAnySamplesPassed)
		e.Op(proto.OpQueryResult, 2)
		e.Op(proto.OpDelete, uint32(proto.KindProgram), 1)
		e.Op(proto.OpUseProgram, 0)
	})
	return out
}

func FuzzExecutor(f *testing.F) {
	for _, m := range seedMessages() {
		f.Add(m)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		h := newHarness(t)
		copy(h.e.shm, "abcdefgh\nijklmnop\nqrst")
		// Split into messages at "MSG!" markers so state carries over.
		for len(data) > 0 {
			i := strings.Index(string(data), "MSG!")
			msg := data
			if i >= 0 {
				msg, data = data[:i], data[i+4:]
			} else {
				data = nil
			}
			if err := h.e.handle(msg); err != nil && err != errReset {
				t.Fatal(err)
			}
		}
		h.e.destroyAll()
	})
}

func BenchmarkExecutorDraw(b *testing.B) {
	h := newHarness(b)
	h.t = &testing.T{}
	var enc proto.Encoder
	create(&enc)
	enc.Op(proto.OpGen, uint32(proto.KindProgram), 1)
	enc.Op(proto.OpProgram, 1, 0, 8, 8, 8, 0, 0, 0, 1, 0)
	enc.Op(proto.OpUseProgram, 1)
	enc.Op(proto.OpGen, uint32(proto.KindBuffer), 1)
	enc.Op(proto.OpBindBuffer, glArrayBuffer, 1)
	enc.Op(proto.OpVertexAttribPointer, 0, 2, glFloat, 0, 8, 0)
	enc.Op(proto.OpEnableVertexAttribArray, 0)
	if err := h.e.handle(enc.AppendBytes(nil)); err != nil {
		b.Fatal(err)
	}
	enc.Reset()
	enc.Op(proto.OpContext, 1)
	for enc.Len() < proto.MaxMessage-200 {
		enc.Op(proto.OpUniformWords, 0, 1, 1, 2, 3, 4)
		enc.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
	}
	msg := enc.AppendBytes(nil)
	draws := (len(enc.Words()) - 2) / 13
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := h.e.handle(msg); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*draws), "ns/draw")
}
