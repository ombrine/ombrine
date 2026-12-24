// Package proto is the wire protocol between the browser and the GPU
// helper process: a stream of GLES-level commands (encoded by the webgl GPU
// mirror after full WebGL validation), bulk data in a shared memory region,
// and replies.
//
// # Transport
//
// One SOCK_SEQPACKET socketpair per helper, plus one memfd mapped by both
// sides. A message from the browser is a sequence of commands for one GL
// context; the client prefixes each message with OpContext. A command is
// one header word, op<<16 | nargs, followed by nargs little-endian uint32
// arguments. Floats are float32 bits (F). Messages are at most MaxMessage
// bytes; the encoder side flushes before that.
//
// The shared memory region holds an upload ring ([0, UploadSize)) written
// by the browser and read by the helper, and a download area ([UploadSize,
// UploadSize+DownloadSize)) written by the helper (readPixels, presented
// frames, getBufferSubData). A Ref names a byte range in it. Every Ref is
// validated by the helper against the region (Valid) before use, and the
// browser copies download bytes out before it looks at them: the helper is
// assumed compromisable and may rewrite shared memory at any time.
//
// # Object names
//
// GL objects are named by the browser: per context and per Kind, any
// non-zero uint32 chosen by the browser (OpGen); the helper maps them to
// driver names and rejects unknown or duplicate names. Name 0 means "none"
// (or the context's default framebuffer / VAO / transform feedback, as in
// GL).
//
// # Replies
//
// The helper answers only OpReply (and, once, the ready handshake). A reply
// carries the token of the OpReply, the first failure seen since the last
// reply (status, the failing op, a GL error), the robustness reset status,
// the helper's processing time and result words (query results, fence
// states) that the commands before it asked for, in order. The browser
// drops replies whose token it did not ask for (IPC-01).
//
// # Conventions shared with webgl/glslgen
//
// Programs are GLSL ES 3.00 text emitted by webgl/glslgen from validated IR,
// never page text. Attributes and fragment outputs carry layout(location).
// Default-block uniforms are one array "uniform highp uvec4 _u[N]" set with
// OpUniformWords (float bits reinterpreted in the shader). Samplers are
// named _s0.._sN; the helper sets _sI to texture unit I after linking.
// Uniform blocks are named _B0.._BN; the helper binds block I to binding
// point I after linking. The encoder therefore binds, for every draw, the
// page's texture for sampler slot I to unit I and the page's buffer range
// for block I to binding I.
package proto

import (
	"encoding/binary"
	"errors"
	"math"
	"time"
)

// Limits. The browser enforces the WebGL limits (much lower) before
// anything is encoded; these are the helper's own defensive bounds.
const (
	MaxMessage           = 64 << 10 // bytes per socket message
	MaxReply             = 64 << 10 // bytes per reply message
	MaxContexts          = 64       // live GL contexts per helper
	MaxObjectsPerKind    = 1 << 20  // live names per context and Kind
	MaxDim               = 16384    // any width/height/depth argument
	MaxShaderSource      = 1 << 20  // bytes per shader stage
	MaxUniformVec4       = 4096     // _u[] length
	MaxResults           = 1024     // result words per reply
	DefaultUploadSize    = 64 << 20
	DefaultDownloadSize  = 64 << 20
	MaxSharedMemory      = 1 << 30
	maxArgsPerCommand    = 1<<16 - 1
	DefaultReadyTimeout  = 10 * time.Second
	DefaultFlushDeadline = 4 * time.Second // per synchronous wait; then the helper is killed
)

// Op is a command opcode. The comment of each op lists its arguments in
// order; "ref" is two words (offset, length) naming shared memory.
// Numbers are part of the protocol: append new ops, never renumber.
type Op uint16

const (
	OpNop Op = iota // ()

	// Connection and context management (emitted by the client).
	OpPing           // ()
	OpContext        // (ctx): following commands apply to GL context ctx
	OpCreateContext  // (ctx, version 1|2, flags ContextFlag, width, height)
	OpDestroyContext // (ctx)
	OpResize         // (width, height): reallocates the default framebuffer (cleared)
	OpReply          // (token): the helper answers with a Reply

	// Objects.
	OpGen    // (kind Kind, name)
	OpDelete // (kind Kind, name)

	// Buffers.
	OpBindBuffer        // (target, name)
	OpBufferData        // (target, size, usage, ref): ref.Len <= size; the rest is zero-filled
	OpBufferSubData     // (target, dstOffset, ref)
	OpCopyBufferSubData // (readTarget, writeTarget, readOffset, writeOffset, size)
	OpGetBufferSubData  // (target, srcOffset, dstRef): into the download area
	OpBindBufferBase    // (target, index, name)
	OpBindBufferRange   // (target, index, name, offset, size)

	// Textures and samplers. Uploads are tightly packed (unpack alignment
	// 1, no row length or skips, no flip or premultiply: the browser has
	// already converted the pixels). ref.Len 0 means zero-filled storage.
	OpActiveTexture     // (unit index 0..N, not GL_TEXTURE0+i)
	OpBindTexture       // (target, name)
	OpTexImage2D        // (target, level, internalformat, width, height, format, type, ref)
	OpTexImage3D        // (target, level, internalformat, width, height, depth, format, type, ref)
	OpTexSubImage2D     // (target, level, x, y, width, height, format, type, ref)
	OpTexSubImage3D     // (target, level, x, y, z, width, height, depth, format, type, ref)
	OpTexStorage2D      // (target, levels, internalformat, width, height)
	OpTexStorage3D      // (target, levels, internalformat, width, height, depth)
	OpCopyTexImage2D    // (target, level, internalformat, x, y, width, height)
	OpCopyTexSubImage2D // (target, level, xoffset, yoffset, x, y, width, height)
	OpCopyTexSubImage3D // (target, level, xoffset, yoffset, zoffset, x, y, width, height)
	OpGenerateMipmap    // (target)
	OpTexParameteri     // (target, pname, value)
	OpTexParameterf     // (target, pname, F(value))
	OpBindSampler       // (unit, name)
	OpSamplerParameteri // (name, pname, value)
	OpSamplerParameterf // (name, pname, F(value))

	// Renderbuffers and framebuffers. Framebuffer name 0 is the context's
	// default framebuffer (an FBO inside the helper).
	OpBindRenderbuffer        // (name)
	OpRenderbufferStorage     // (internalformat, width, height, samples)
	OpBindFramebuffer         // (target, name)
	OpFramebufferTexture2D    // (target, attachment, textarget, texture, level)
	OpFramebufferTextureLayer // (target, attachment, texture, level, layer)
	OpFramebufferRenderbuffer // (target, attachment, renderbuffer)
	OpDrawBuffers             // (n, buf0, ..., bufN-1)
	OpReadBuffer              // (src)
	OpBlitFramebuffer         // (srcX0, srcY0, srcX1, srcY1, dstX0, dstY0, dstX1, dstY1, mask, filter)
	OpInvalidateFramebuffer   // (target, n, att0, ..., attN-1)

	// Fixed-function state.
	OpEnable                // (cap)
	OpDisable               // (cap)
	OpBlendColor            // (F r, F g, F b, F a)
	OpBlendEquationSeparate // (modeRGB, modeAlpha)
	OpBlendFuncSeparate     // (srcRGB, dstRGB, srcAlpha, dstAlpha)
	OpColorMask             // (r, g, b, a) as 0/1
	OpDepthMask             // (flag)
	OpDepthFunc             // (func)
	OpDepthRange            // (F near, F far)
	OpCullFace              // (mode)
	OpFrontFace             // (mode)
	OpLineWidth             // (F width)
	OpPolygonOffset         // (F factor, F units)
	OpSampleCoverage        // (F value, invert)
	OpScissor               // (x, y, width, height)
	OpViewport              // (x, y, width, height)
	OpStencilFuncSeparate   // (face, func, ref, mask)
	OpStencilOpSeparate     // (face, fail, zfail, zpass)
	OpStencilMaskSeparate   // (face, mask)
	OpHint                  // (target, mode)

	// Clears.
	OpClearColor     // (F r, F g, F b, F a)
	OpClearDepth     // (F depth)
	OpClearStencil   // (s)
	OpClear          // (mask)
	OpClearBufferfv  // (buffer, drawbuffer, v0, v1, v2, v3) float bits
	OpClearBufferiv  // (buffer, drawbuffer, v0, v1, v2, v3)
	OpClearBufferuiv // (buffer, drawbuffer, v0, v1, v2, v3)
	OpClearBufferfi  // (buffer, drawbuffer, F depth, stencil)

	// Programs (see the glslgen conventions in the package comment).
	OpProgram      // (name, vsRef, fsRef, tfRef, tfBufferMode, nSamplers, nBlocks): tfRef holds the transform feedback varying names separated by '\n' (Len 0: none)
	OpUseProgram   // (name)
	OpUniformWords // (firstVec4, nVec4, words...): inline, 4*nVec4 words, into the current program's _u
	OpUniformRef   // (firstVec4, nVec4, ref): the same from shared memory

	// Vertex input.
	OpBindVertexArray          // (name); 0: the context's default VAO
	OpVertexAttribPointer      // (index, size, type, normalized, stride, offset): from the bound ARRAY_BUFFER
	OpVertexAttribIPointer     // (index, size, type, stride, offset)
	OpEnableVertexAttribArray  // (index)
	OpDisableVertexAttribArray // (index)
	OpVertexAttribDivisor      // (index, divisor)
	OpVertexAttrib4            // (index, kind 0 float|1 int|2 uint, v0, v1, v2, v3)

	// Draws. WebGL 2 contexts run with PRIMITIVE_RESTART_FIXED_INDEX on.
	OpDrawArrays   // (mode, first, count, instances)
	OpDrawElements // (mode, count, type, offset, instances)

	// Transform feedback, queries, syncs.
	OpBindTransformFeedback   // (name)
	OpBeginTransformFeedback  // (primitiveMode)
	OpEndTransformFeedback    // ()
	OpPauseTransformFeedback  // ()
	OpResumeTransformFeedback // ()
	OpBeginQuery              // (target, name)
	OpEndQuery                // (target)
	OpQueryResult             // (name): appends 2 result words (available, value) to the next reply; never blocks
	OpFenceSync               // (name): a GL fence; name is of KindSync
	OpFenceStatus             // (name): appends 1 result word (1 signaled, 0 not) to the next reply

	// Readback.
	OpReadPixels // (x, y, width, height, format, type, dstRef): from the read framebuffer, tightly packed (pack alignment 1), bottom-up rows as GL returns them
	OpPresent    // (dstRef, flags PresentFlag): the default framebuffer's color, RGBA8, bottom-up, premultiplied as rendered; then cleared unless PresentPreserve
	OpFinish     // ()
	OpFlush      // ()

	// Test-only ops, honoured only by a helper started in test mode.
	OpTestHang  // (mode 0 sleep forever | 1 crash | 2 infinite GPU loop draw)
	OpTestProbe // (): run the sandbox escape probes, results as reply words

	NumOps
)

// Kind is an object namespace.
type Kind uint32

const (
	KindBuffer Kind = iota + 1
	KindTexture
	KindSampler
	KindRenderbuffer
	KindFramebuffer
	KindProgram
	KindVertexArray
	KindQuery
	KindTransformFeedback
	KindSync
	NumKinds = KindSync
)

// ContextFlag are the OpCreateContext flags (WebGL context attributes).
type ContextFlag uint32

const (
	FlagAlpha ContextFlag = 1 << iota
	FlagDepth
	FlagStencil
	FlagAntialias
	FlagPremultipliedAlpha
	FlagPreserveDrawingBuffer
)

// PresentFlag are the OpPresent flags.
type PresentFlag uint32

const (
	PresentPreserve PresentFlag = 1 << iota // keep the drawing buffer (preserveDrawingBuffer or a snapshot read)
)

// Status is the result code of a reply.
type Status uint32

const (
	StatusOK            Status = iota
	StatusBadCommand           // malformed command, unknown op, wrong argument count
	StatusBadRef               // shared memory range outside the region
	StatusBadObject            // unknown, duplicate or wrong-kind name
	StatusBadValue             // argument outside the helper's defensive bounds
	StatusCompileFailed        // the driver rejected emitted GLSL (an internal error)
	StatusLinkFailed           // likewise for linking
	StatusGLError              // glGetError reported GLError
	StatusOutOfMemory          // allocation failed in the driver
	StatusContextLost          // GPU reset (see Reply.Reset) or the context is gone
	StatusNoContext            // no current context (missing OpContext / OpCreateContext)
	StatusUnsupported          // op not available in this helper or mode
)

var statusNames = [...]string{"ok", "bad command", "bad shared-memory reference", "bad object name", "bad value",
	"shader compile failed", "program link failed", "GL error", "out of memory", "context lost", "no context", "unsupported"}

func (s Status) String() string {
	if int(s) < len(statusNames) {
		return statusNames[s]
	}
	return "unknown status"
}

// Reset values (glGetGraphicsResetStatus).
const (
	ResetNone     = 0
	ResetGuilty   = 0x8253
	ResetInnocent = 0x8254
	ResetUnknown  = 0x8255
)

// F returns the bits of a float32 argument.
func F(f float32) uint32 { return math.Float32bits(f) }

// AsF reads a float32 argument.
func AsF(w uint32) float32 { return math.Float32frombits(w) }

// Ref is a byte range of the shared memory region.
type Ref struct{ Off, Len uint32 }

// Valid reports whether r lies inside [base, base+size).
func (r Ref) Valid(base, size uint32) bool {
	return r.Off >= base && uint64(r.Off)+uint64(r.Len) <= uint64(base)+uint64(size)
}

// Spec describes the argument count of an op.
type Spec struct {
	Name     string
	Min, Max int // argument words
}

// Specs is indexed by Op. Max -1: variable, checked by the decoder of the
// op itself against Min and the header count.
var Specs = [NumOps]Spec{
	OpNop: {"Nop", 0, 0}, OpPing: {"Ping", 0, 0}, OpContext: {"Context", 1, 1},
	OpCreateContext: {"CreateContext", 5, 5}, OpDestroyContext: {"DestroyContext", 1, 1},
	OpResize: {"Resize", 2, 2}, OpReply: {"Reply", 1, 1},
	OpGen: {"Gen", 2, 2}, OpDelete: {"Delete", 2, 2},
	OpBindBuffer: {"BindBuffer", 2, 2}, OpBufferData: {"BufferData", 5, 5},
	OpBufferSubData: {"BufferSubData", 4, 4}, OpCopyBufferSubData: {"CopyBufferSubData", 5, 5},
	OpGetBufferSubData: {"GetBufferSubData", 4, 4}, OpBindBufferBase: {"BindBufferBase", 3, 3},
	OpBindBufferRange: {"BindBufferRange", 5, 5},
	OpActiveTexture:   {"ActiveTexture", 1, 1}, OpBindTexture: {"BindTexture", 2, 2},
	OpTexImage2D: {"TexImage2D", 9, 9}, OpTexImage3D: {"TexImage3D", 10, 10},
	OpTexSubImage2D: {"TexSubImage2D", 10, 10}, OpTexSubImage3D: {"TexSubImage3D", 12, 12},
	OpTexStorage2D: {"TexStorage2D", 5, 5}, OpTexStorage3D: {"TexStorage3D", 6, 6},
	OpCopyTexImage2D: {"CopyTexImage2D", 7, 7}, OpCopyTexSubImage2D: {"CopyTexSubImage2D", 8, 8},
	OpCopyTexSubImage3D: {"CopyTexSubImage3D", 9, 9}, OpGenerateMipmap: {"GenerateMipmap", 1, 1},
	OpTexParameteri: {"TexParameteri", 3, 3}, OpTexParameterf: {"TexParameterf", 3, 3},
	OpBindSampler: {"BindSampler", 2, 2}, OpSamplerParameteri: {"SamplerParameteri", 3, 3},
	OpSamplerParameterf: {"SamplerParameterf", 3, 3},
	OpBindRenderbuffer:  {"BindRenderbuffer", 1, 1}, OpRenderbufferStorage: {"RenderbufferStorage", 4, 4},
	OpBindFramebuffer: {"BindFramebuffer", 2, 2}, OpFramebufferTexture2D: {"FramebufferTexture2D", 5, 5},
	OpFramebufferTextureLayer: {"FramebufferTextureLayer", 5, 5},
	OpFramebufferRenderbuffer: {"FramebufferRenderbuffer", 3, 3},
	OpDrawBuffers:             {"DrawBuffers", 1, 1 + 16}, OpReadBuffer: {"ReadBuffer", 1, 1},
	OpBlitFramebuffer: {"BlitFramebuffer", 10, 10}, OpInvalidateFramebuffer: {"InvalidateFramebuffer", 2, 2 + 16},
	OpEnable: {"Enable", 1, 1}, OpDisable: {"Disable", 1, 1}, OpBlendColor: {"BlendColor", 4, 4},
	OpBlendEquationSeparate: {"BlendEquationSeparate", 2, 2}, OpBlendFuncSeparate: {"BlendFuncSeparate", 4, 4},
	OpColorMask: {"ColorMask", 4, 4}, OpDepthMask: {"DepthMask", 1, 1}, OpDepthFunc: {"DepthFunc", 1, 1},
	OpDepthRange: {"DepthRange", 2, 2}, OpCullFace: {"CullFace", 1, 1}, OpFrontFace: {"FrontFace", 1, 1},
	OpLineWidth: {"LineWidth", 1, 1}, OpPolygonOffset: {"PolygonOffset", 2, 2},
	OpSampleCoverage: {"SampleCoverage", 2, 2}, OpScissor: {"Scissor", 4, 4}, OpViewport: {"Viewport", 4, 4},
	OpStencilFuncSeparate: {"StencilFuncSeparate", 4, 4}, OpStencilOpSeparate: {"StencilOpSeparate", 4, 4},
	OpStencilMaskSeparate: {"StencilMaskSeparate", 2, 2}, OpHint: {"Hint", 2, 2},
	OpClearColor: {"ClearColor", 4, 4}, OpClearDepth: {"ClearDepth", 1, 1}, OpClearStencil: {"ClearStencil", 1, 1},
	OpClear: {"Clear", 1, 1}, OpClearBufferfv: {"ClearBufferfv", 6, 6}, OpClearBufferiv: {"ClearBufferiv", 6, 6},
	OpClearBufferuiv: {"ClearBufferuiv", 6, 6}, OpClearBufferfi: {"ClearBufferfi", 4, 4},
	OpProgram: {"Program", 10, 10}, OpUseProgram: {"UseProgram", 1, 1},
	OpUniformWords: {"UniformWords", 2, maxArgsPerCommand}, OpUniformRef: {"UniformRef", 4, 4},
	OpBindVertexArray: {"BindVertexArray", 1, 1}, OpVertexAttribPointer: {"VertexAttribPointer", 6, 6},
	OpVertexAttribIPointer:     {"VertexAttribIPointer", 5, 5},
	OpEnableVertexAttribArray:  {"EnableVertexAttribArray", 1, 1},
	OpDisableVertexAttribArray: {"DisableVertexAttribArray", 1, 1},
	OpVertexAttribDivisor:      {"VertexAttribDivisor", 2, 2}, OpVertexAttrib4: {"VertexAttrib4", 6, 6},
	OpDrawArrays: {"DrawArrays", 4, 4}, OpDrawElements: {"DrawElements", 5, 5},
	OpBindTransformFeedback:  {"BindTransformFeedback", 1, 1},
	OpBeginTransformFeedback: {"BeginTransformFeedback", 1, 1},
	OpEndTransformFeedback:   {"EndTransformFeedback", 0, 0}, OpPauseTransformFeedback: {"PauseTransformFeedback", 0, 0},
	OpResumeTransformFeedback: {"ResumeTransformFeedback", 0, 0},
	OpBeginQuery:              {"BeginQuery", 2, 2}, OpEndQuery: {"EndQuery", 1, 1}, OpQueryResult: {"QueryResult", 1, 1},
	OpFenceSync: {"FenceSync", 1, 1}, OpFenceStatus: {"FenceStatus", 1, 1},
	OpReadPixels: {"ReadPixels", 8, 8}, OpPresent: {"Present", 3, 3}, OpFinish: {"Finish", 0, 0},
	OpFlush: {"Flush", 0, 0}, OpTestHang: {"TestHang", 1, 1}, OpTestProbe: {"TestProbe", 0, 0},
}

func (o Op) String() string {
	if o < NumOps && Specs[o].Name != "" {
		return Specs[o].Name
	}
	return "Op?"
}

// ---------------------------------------------------------------------------
// Encoder

// Encoder accumulates commands. The zero value is ready to use.
type Encoder struct {
	w []uint32
}

// Op appends one command. It panics on an op or argument count outside
// Specs: that is a programming error in the browser, never input-driven.
func (e *Encoder) Op(op Op, args ...uint32) {
	if op >= NumOps || len(args) < Specs[op].Min || len(args) > Specs[op].Max {
		panic("gpu/proto: bad command " + op.String())
	}
	e.w = append(e.w, uint32(op)<<16|uint32(len(args)))
	e.w = append(e.w, args...)
}

// Words returns the encoded commands (aliasing the encoder).
func (e *Encoder) Words() []uint32 { return e.w }

// Len returns the encoded size in bytes.
func (e *Encoder) Len() int { return 4 * len(e.w) }

// Reset empties the encoder, keeping its storage.
func (e *Encoder) Reset() { e.w = e.w[:0] }

// AppendBytes appends the little-endian encoding of the commands to dst.
func (e *Encoder) AppendBytes(dst []byte) []byte {
	for _, w := range e.w {
		dst = binary.LittleEndian.AppendUint32(dst, w)
	}
	return dst
}

// ---------------------------------------------------------------------------
// Decoder

// ErrMalformed reports a command stream that does not parse.
var ErrMalformed = errors.New("gpu/proto: malformed command stream")

// Decoder iterates over the commands of one message. It never panics and
// never allocates per command.
type Decoder struct {
	w []uint32
	i int
}

// Reset prepares d for msg (len(msg) must be a multiple of 4 and at most
// MaxMessage). It reuses d's word buffer.
func (d *Decoder) Reset(msg []byte) error {
	if len(msg)%4 != 0 || len(msg) > MaxMessage {
		return ErrMalformed
	}
	n := len(msg) / 4
	if cap(d.w) < n {
		d.w = make([]uint32, n, MaxMessage/4)
	}
	d.w = d.w[:n]
	for i := range d.w {
		d.w[i] = binary.LittleEndian.Uint32(msg[4*i:])
	}
	d.i = 0
	return nil
}

// Next returns the next command. ok is false at the end of the message;
// err is ErrMalformed for an unknown op, a truncated command or an argument
// count outside Specs (the rest of the message must then be dropped). args
// aliases the decoder until the next Reset.
func (d *Decoder) Next() (op Op, args []uint32, ok bool, err error) {
	if d.i >= len(d.w) {
		return 0, nil, false, nil
	}
	h := d.w[d.i]
	op, n := Op(h>>16), int(h&0xFFFF)
	if op >= NumOps || n < Specs[op].Min || n > Specs[op].Max || d.i+1+n > len(d.w) {
		d.i = len(d.w)
		return op, nil, false, ErrMalformed
	}
	args = d.w[d.i+1 : d.i+1+n]
	d.i += 1 + n
	return op, args, true, nil
}

// ---------------------------------------------------------------------------
// Replies

// Reply kinds (first word of a helper message).
const (
	ReplyReady = 0x52454459 // "REDY": followed by the JSON-encoded Ready (bounded by MaxReply)
	ReplyDone  = 0x444F4E45 // "DONE": a Reply
)

// Reply is the helper's answer to OpReply.
type Reply struct {
	Token    uint32
	Status   Status
	FailedOp Op     // the first failing command since the last reply (Status != OK)
	GLError  uint32 // with StatusGLError
	Reset    uint32 // glGetGraphicsResetStatus (ResetNone, ResetGuilty, ...)
	HelperNS uint64 // helper processing time of the message
	Results  []uint32
}

const replyFixedWords = 8 // kind, token, status, failedOp, glError, reset, ns lo, ns hi; then nresults, results

// AppendReply encodes r (kind ReplyDone). Results beyond MaxResults are
// dropped.
func AppendReply(dst []byte, r *Reply) []byte {
	res := r.Results
	if len(res) > MaxResults {
		res = res[:MaxResults]
	}
	for _, w := range [...]uint32{ReplyDone, r.Token, uint32(r.Status), uint32(r.FailedOp), r.GLError, r.Reset,
		uint32(r.HelperNS), uint32(r.HelperNS >> 32), uint32(len(res))} {
		dst = binary.LittleEndian.AppendUint32(dst, w)
	}
	for _, w := range res {
		dst = binary.LittleEndian.AppendUint32(dst, w)
	}
	return dst
}

// ParseReply decodes a ReplyDone message. Results reuse r.Results' storage.
func ParseReply(msg []byte, r *Reply) error {
	if len(msg) < 4*(replyFixedWords+1) || len(msg)%4 != 0 || len(msg) > MaxReply {
		return ErrMalformed
	}
	w := func(i int) uint32 { return binary.LittleEndian.Uint32(msg[4*i:]) }
	if w(0) != ReplyDone {
		return ErrMalformed
	}
	n := int(w(8))
	if n > MaxResults || len(msg) != 4*(replyFixedWords+1+n) {
		return ErrMalformed
	}
	r.Token, r.Status, r.FailedOp, r.GLError, r.Reset = w(1), Status(w(2)), Op(w(3)), w(4), w(5)
	r.HelperNS = uint64(w(6)) | uint64(w(7))<<32
	r.Results = r.Results[:0]
	for i := 0; i < n; i++ {
		r.Results = append(r.Results, w(replyFixedWords+1+i))
	}
	return nil
}

// Ready is the helper's handshake after start-up. The strings come from
// the driver and are only logged and checked for required features:
// they never reach pages.
type Ready struct {
	PID        int               `json:"pid"`
	Sandbox    string            `json:"sandbox"` // e.g. "userns+mountns+landlock6+nnp+nocaps+seccomp"
	GLVendor   string            `json:"gl_vendor"`
	GLRenderer string            `json:"gl_renderer"`
	GLVersion  string            `json:"gl_version"`
	EGLVendor  string            `json:"egl_vendor"`
	Robust     bool              `json:"robust"`     // robust context with lose-on-reset
	Extensions []string          `json:"extensions"` // GL extensions (bounded list)
	Limits     map[string]int64  `json:"limits"`     // real driver limits (the browser clamps WebGL limits under them)
	Timing     map[string]int64  `json:"timing"`     // start-up phases, ns since the spawn
	Info       map[string]string `json:"info,omitempty"`
	Err        string            `json:"err,omitempty"` // start-up failed: the helper exits after sending this
}

// ---------------------------------------------------------------------------
// Conn: the interface between the webgl GPU mirror and the client.

// Conn is one WebGL context's channel to the GPU helper, implemented by
// platform/gpu/client. It is used from one goroutine (the context's event
// loop); the client serialises contexts that share a helper.
type Conn interface {
	// Enc returns the command encoder of this context. The mirror appends
	// commands and calls Flush when Enc().Len() exceeds FlushThreshold or
	// at sync points.
	Enc() *Encoder
	// Upload reserves n bytes in the upload ring and returns the Ref and a
	// writable view; the caller fills it before the next Flush or Sync.
	// It may flush and wait for ring space. n larger than the ring is an
	// error (the caller splits uploads).
	Upload(n int) (Ref, []byte, error)
	// Download reserves n bytes in the download area for a command that
	// the next Sync completes. n larger than the area is an error.
	Download(n int) (Ref, error)
	// Flush sends the pending commands without waiting.
	Flush() error
	// Sync flushes with an OpReply and waits for the reply, at most
	// timeout (then the helper is considered hung: it is killed and every
	// context on it is lost). Results and downloads of the commands
	// before it are then available.
	Sync(timeout time.Duration) (*Reply, error)
	// Downloaded returns a read-only view of a Ref completed by the last
	// Sync. Copy it out at once: the helper can rewrite it.
	Downloaded(r Ref) []byte
	// Lost reports whether the context is lost (helper crash, hang, reset,
	// or an error status). Once lost, every method fails fast.
	Lost() bool
	// LossCause describes the loss for the console ("" while not lost)
	// and whether this context was found guilty of a GPU reset or hang.
	LossCause() (detail string, guilty bool)
	// SetOnLost registers fn, called once from any goroutine when the
	// context is lost asynchronously; it must only schedule work.
	SetOnLost(fn func())
	// Close destroys the GL context in the helper and frees the Conn.
	Close()
}

// FlushThreshold is the encoder size at which the mirror flushes.
const FlushThreshold = MaxMessage - 4096
