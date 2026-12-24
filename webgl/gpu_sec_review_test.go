package webgl

import (
	"testing"

	"browser/platform/gpu/proto"
)

func buildSecProg(t *testing.T, c *Context, vs, fs string, tfVaryings []string) *Program {
	t.Helper()
	p := c.CreateProgram()
	vsh := c.CreateShader(VERTEX_SHADER)
	fsh := c.CreateShader(FRAGMENT_SHADER)
	c.ShaderSource(vsh, vs)
	c.CompileShader(vsh)
	c.ShaderSource(fsh, fs)
	c.CompileShader(fsh)
	c.AttachShader(p, vsh)
	c.AttachShader(p, fsh)
	if len(tfVaryings) > 0 {
		c.TransformFeedbackVaryings(p, tfVaryings, SEPARATE_ATTRIBS)
	}
	c.LinkProgram(p)
	if c.GetProgramParameter(p, LINK_STATUS) != true {
		log, _ := c.GetProgramInfoLog(p)
		t.Fatalf("link failed: %s", log)
	}
	return p
}

// TestGPUBindBufferRangeNoUint32Truncation verifies that a WebGL 2
// BindBufferRange with size = 1<<32 (valid in WebGL when clamped to buffer
// length) is clamped before encoding OpBindBufferRange instead of wrapping to 0.
func TestGPUBindBufferRangeNoUint32Truncation(t *testing.T) {
	fc := newFakeConn()
	c := newGPUCtx(t, WebGL2, ContextAttributes{Alpha: true}, fc)
	vs := `#version 300 es
layout(std140) uniform U { vec4 v; };
void main() { gl_Position = v; }`
	fs := `#version 300 es
precision mediump float;
out vec4 o;
void main() { o = vec4(1.0); }`
	p := buildSecProg(t, c, vs, fs, nil)
	c.UseProgram(p)
	c.UniformBlockBinding(p, 0, 0)

	buf := c.CreateBuffer()
	c.BindBuffer(UNIFORM_BUFFER, buf)
	c.BufferData(UNIFORM_BUFFER, &View{Bytes: make([]byte, 1024), Type: ViewUint8}, STATIC_DRAW, 0, 0)
	// size = 1<<32 wraps uint32(size) to 0 if unclamped!
	c.BindBufferRange(UNIFORM_BUFFER, 0, buf, 0, 1<<32)
	if err := c.GetError(); err != NO_ERROR {
		t.Fatalf("BindBufferRange error %#x", err)
	}
	c.DrawArrays(TRIANGLES, 0, 3)
	if err := c.GetError(); err != NO_ERROR {
		t.Fatalf("DrawArrays error %#x", err)
	}
	if err := fc.Flush(); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, cmd := range fc.cmds {
		if cmd.op == proto.OpBindBufferRange {
			found = true
			if cmd.args[4] == 0 {
				t.Fatalf("OpBindBufferRange encoded size=0 (uint32 truncation of 1<<32); want clamped 1024")
			}
			if cmd.args[4] != 1024 {
				t.Fatalf("OpBindBufferRange encoded size=%d, want 1024", cmd.args[4])
			}
		}
	}
	if !found {
		t.Fatal("no OpBindBufferRange command emitted")
	}
}

// TestGPUPollResultsBatchesOverMaxResults verifies that >1024 pending
// FenceSync objects do not overflow proto.MaxResults in a single Sync
// (which would trigger StatusBadValue and GPU context loss).
func TestGPUPollResultsBatchesOverMaxResults(t *testing.T) {
	fc := newFakeConn()
	c := newGPUCtx(t, WebGL2, ContextAttributes{Alpha: true}, fc)
	const n = proto.MaxResults + 10
	for i := 0; i < n; i++ {
		if s := c.FenceSync(SYNC_GPU_COMMANDS_COMPLETE, 0); s == nil {
			t.Fatalf("FenceSync %d returned nil", i)
		}
	}
	fc.cmds = nil
	fc.syncs = 0
	c.TaskBoundary()
	if c.gpu == nil {
		t.Fatal("GPU context lost during TaskBoundary")
	}
	inBatch := 0
	for _, cmd := range fc.cmds {
		if cmd.op == proto.OpFenceStatus {
			inBatch++
		}
	}
	if fc.syncs < 2 && inBatch > proto.MaxResults {
		t.Fatalf("emitted %d OpFenceStatus ops in only %d sync(s); exceeds proto.MaxResults (%d)", inBatch, fc.syncs, proto.MaxResults)
	}
}

// TestGPUTFOpRebindsCurrentTransformFeedback verifies that tfOp (Resume / End)
// synchronizes the currently bound transform feedback object before emitting
// the op, preventing GL_INVALID_OPERATION after switching bound TF objects.
func TestGPUTFOpRebindsCurrentTransformFeedback(t *testing.T) {
	fc := newFakeConn()
	c := newGPUCtx(t, WebGL2, ContextAttributes{Alpha: true}, fc)
	vs := `#version 300 es
out vec4 v;
void main() { v = vec4(1.0); gl_Position = vec4(0.0, 0.0, 0.0, 1.0); }`
	fs := `#version 300 es
precision mediump float;
out vec4 o;
void main() { o = vec4(1.0); }`
	p := buildSecProg(t, c, vs, fs, []string{"v"})
	c.UseProgram(p)

	tf1 := c.CreateTransformFeedback()
	tf2 := c.CreateTransformFeedback()
	buf := c.CreateBuffer()
	c.BindTransformFeedback(TRANSFORM_FEEDBACK, tf1)
	c.BindBufferBase(TRANSFORM_FEEDBACK_BUFFER, 0, buf)
	c.BufferData(TRANSFORM_FEEDBACK_BUFFER, &View{Bytes: make([]byte, 256), Type: ViewUint8}, DYNAMIC_COPY, 0, 0)

	c.BeginTransformFeedback(POINTS)
	c.PauseTransformFeedback()
	// Switch to tf2 and draw so the GPU helper binds tf2.
	c.BindTransformFeedback(TRANSFORM_FEEDBACK, tf2)
	c.DrawArrays(POINTS, 0, 1)
	fc.Flush()
	fc.cmds = nil

	// Switch back to tf1 (CPU shadow state) and resume/end TF.
	c.BindTransformFeedback(TRANSFORM_FEEDBACK, tf1)
	c.ResumeTransformFeedback()
	c.EndTransformFeedback()
	fc.Flush()

	var sawBindBeforeResume bool
	for _, cmd := range fc.cmds {
		if cmd.op == proto.OpBindTransformFeedback {
			sawBindBeforeResume = true
		}
		if cmd.op == proto.OpResumeTransformFeedback {
			break
		}
	}
	if !sawBindBeforeResume {
		t.Fatal("OpResumeTransformFeedback emitted without rebinding tf1 via OpBindTransformFeedback")
	}
}
