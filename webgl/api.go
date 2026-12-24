package webgl

// The exported surface of package webgl: the Context (one WebGL 1 or
// WebGL 2 rendering context), its options and attributes, the GL object
// types and the per-page Page budget shared by contexts.
//
// Calling conventions (the webapi bindings rely on them):
//   - A Context is used from one goroutine at a time (the event loop of
//     the page or worker that created it). Draw calls fan out to worker
//     goroutines internally and return when the work is done.
//   - Methods take GL enums as uint32 and integers as the GL types (int32
//     for GLint/GLsizei, int64 for GLintptr/GLsizeiptr). The bindings do
//     the WebIDL conversions; every GL-level error (INVALID_ENUM, ...) is
//     recorded here and read with GetError. Methods never panic on any
//     argument values.
//   - Object arguments: a nil pointer is WebGL's null. Objects of another
//     context (or of the same context before a restore) generate
//     INVALID_OPERATION; deleted objects INVALID_VALUE (bind* calls:
//     INVALID_OPERATION), as WebGL requires.
//   - Pixel data is passed as a View: the bytes of an ArrayBufferView and
//     its element type, so the typed-array type checks of the spec can be
//     done here (a mismatch is INVALID_OPERATION, not a TypeError).
//   - After context loss every call is a no-op returning zero values;
//     GetError reports CONTEXT_LOST_WEBGL once.

import (
	"errors"
	"image"
	"time"

	"browser/webgl/tex"
)

// Version is the WebGL version of a context.
type Version int

const (
	WebGL1 Version = 1
	WebGL2 Version = 2
)

// ContextAttributes is WebGLContextAttributes.
type ContextAttributes struct {
	Alpha                        bool
	Depth                        bool
	Stencil                      bool
	Antialias                    bool // accepted; M1 has no MSAA, getContextAttributes reports false
	PremultipliedAlpha           bool
	PreserveDrawingBuffer        bool
	PowerPreference              string // "default", "low-power", "high-performance"
	FailIfMajorPerformanceCaveat bool   // true: creation fails unless the context runs on the GPU
	Desynchronized               bool
	XRCompatible                 bool
}

// DefaultAttributes returns the WebGLContextAttributes defaults.
func DefaultAttributes() ContextAttributes {
	return ContextAttributes{Alpha: true, Depth: true, Antialias: true, PremultipliedAlpha: true, PowerPreference: "default"}
}

// Options configure New.
type Options struct {
	Version    Version
	Attributes ContextAttributes
	// Width, Height is the requested drawing buffer size (the canvas
	// size). It is clamped to MAX_VIEWPORT_DIMS and to the memory budget.
	Width, Height int
	// Page is the per-page state shared by the contexts of one page (and
	// its workers): memory budget, live context limit, loss history. nil
	// gives the context a private Page.
	Page *Page
	// DrawDeadline bounds the wall-clock time of one draw call (0: 2 s).
	DrawDeadline time.Duration
	// ContextBudget is the per-context memory budget in bytes (0:
	// DefaultContextBudget).
	ContextBudget int64
	// Workers bounds the goroutines a draw uses (0: GOMAXPROCS).
	Workers int
	// GPU, when set, runs the context on the GPU helper (the context
	// owns it and closes it; any failure falls back to software). nil:
	// software rendering.
	GPU GPUConn
}

// Errors returned by New.
var (
	ErrPerformanceCaveat = errors.New("webgl: failIfMajorPerformanceCaveat: software rendering only")
	ErrBlocked           = errors.New("webgl: context creation blocked after repeated context losses")
	ErrDisabled          = errors.New("webgl: disabled")
)

// LossReason says why a context was lost.
type LossReason int

const (
	LossNone      LossReason = iota
	LossExtension            // WEBGL_lose_context.loseContext()
	LossDrawAbuse            // repeated aborted draws (watchdog)
	LossPanic                // a recovered internal panic
	LossEvicted              // too many live contexts on the page (oldest lost)
	LossMemory               // the page released the context to free memory
	LossGPU                  // the GPU helper failed (restorable, in software)
)

// MaxDrawingBufferDim is the largest drawing buffer width or height (the
// MAX_VIEWPORT_DIMS); larger canvases get a clamped drawing buffer.
const MaxDrawingBufferDim = maxViewportDim

// String names the reason.
func (r LossReason) String() string {
	switch r {
	case LossNone:
		return "not lost"
	case LossExtension:
		return "WEBGL_lose_context.loseContext()"
	case LossDrawAbuse:
		return "repeated draws exceeding the execution budget"
	case LossPanic:
		return "internal error"
	case LossEvicted:
		return "too many active WebGL contexts (oldest context lost)"
	case LossMemory:
		return "context released"
	case LossGPU:
		return "GPU process failure"
	}
	return "unknown"
}

// View is the data of an ArrayBufferView argument (or of a whole
// ArrayBuffer for bufferData): its bytes (live, aliasing JS memory) and
// its element type. A nil View pointer is null.
type View struct {
	Bytes []byte
	Type  ViewType
}

// ViewType is the type of an ArrayBufferView.
type ViewType uint8

const (
	ViewInt8 ViewType = iota
	ViewUint8
	ViewUint8Clamped
	ViewInt16
	ViewUint16
	ViewInt32
	ViewUint32
	ViewFloat16
	ViewFloat32
	ViewFloat64
	ViewBigInt64
	ViewBigUint64
	ViewDataView
	ViewArrayBuffer // a plain ArrayBuffer (bufferData/bufferSubData only)
)

// ElementSize is the byte size of one element (1 for DataView/ArrayBuffer).
func (t ViewType) ElementSize() int {
	switch t {
	case ViewInt16, ViewUint16, ViewFloat16:
		return 2
	case ViewInt32, ViewUint32, ViewFloat32:
		return 4
	case ViewFloat64, ViewBigInt64, ViewBigUint64:
		return 8
	}
	return 1
}

// object is the common part of GL objects.
type object struct {
	ctx     *Context
	gen     uint32 // context generation at creation (restore invalidates)
	deleted bool
	refs    int // attachment/binding references from container objects
	label   string
	wrapper any     // the bindings' JS object
	gpu     *gpuObj // GPU mirror state (gpu*.go)
}

func (o *object) base() *object { return o }

// Wrapper returns the value stored with SetWrapper (nil if none).
func (o *object) Wrapper() any { return o.wrapper }

// SetWrapper stores the bindings' wrapper object for this GL object, so
// the same JS object is returned every time.
func (o *object) SetWrapper(v any) { o.wrapper = v }

// Object is any GL object (WebGLObject).
type Object interface {
	base() *object
	Wrapper() any
	SetWrapper(any)
}

// Buffer is a WebGLBuffer.
type Buffer struct {
	object
	data    []byte
	usage   uint32
	bound   bool  // ever bound (isBuffer)
	elemTyp int8  // 0 unknown, 1 element array, 2 other (WebGL binding restriction)
	charged int64 // bytes charged to the budgets
	maxIdx  idxCache
}

// Size is the buffer size in bytes.
func (b *Buffer) Size() int { return len(b.data) }

// Texture is a WebGLTexture.
type Texture struct {
	object
	target  uint32       // 0 until first bind
	tx      *tex.Texture // storage and sampling parameters (nil until first bind)
	charged int64
	version uint64 // bumped on every storage change
}

// Sampler is a WebGLSampler.
type Sampler struct {
	object
	params tex.Sampler
}

// Renderbuffer is a WebGLRenderbuffer.
type Renderbuffer struct {
	object
	bound   bool
	rb      *tex.Renderbuffer // nil until renderbufferStorage
	ifmt    uint32            // internal format as given
	charged int64
}

// Framebuffer is a WebGLFramebuffer.
type Framebuffer struct {
	object
	bound       bool
	att         [numAttach]attachment
	drawBuffers [maxDrawBuffers]uint32
	readBuffer  uint32
}

// Shader is a WebGLShader.
type Shader struct {
	object
	typ      uint32
	source   string
	compiled *compiledShader
	attached int
}

// Program is a WebGLProgram.
type Program struct {
	object
	vs, fs     *Shader
	binds      map[string]int
	tfVaryings []string
	tfMode     uint32
	linkStatus bool
	validate   bool
	log        string
	linked     *linkedProgram // nil until a successful link
	linkCount  uint32
	useCount   int // bound as current program (delete defers)
}

// UniformLocation is a WebGLUniformLocation: it names one uniform (array
// element) of one successful link of a program.
type UniformLocation struct {
	prog  *Program
	link  uint32 // Program.linkCount when created
	index int    // into linkedProgram.uniforms
	elem  int    // array element
}

// VertexArray is a WebGLVertexArrayObject (or OES_vertex_array_object's).
type VertexArray struct {
	object
	bound   bool
	attribs [maxVertexAttribs]vertexAttrib
	elem    *Buffer
}

// Query is a WebGLQuery.
type Query struct {
	object
	target    uint32
	active    bool
	result    uint32
	available bool
	pending   bool // ended; becomes available at the next task boundary
}

// Sync is a WebGLSync.
type Sync struct {
	object
	signaled bool
}

// TransformFeedback is a WebGLTransformFeedback.
type TransformFeedback struct {
	object
	bound      bool
	active     bool
	paused     bool
	mode       uint32
	prog       *Program
	progLink   uint32
	buffers    [maxTFBuffers]indexedBinding
	written    [maxTFBuffers]int64 // bytes written per buffer since begin
	primitives uint32
}

// ActiveInfo is WebGLActiveInfo.
type ActiveInfo struct {
	Name string
	Type uint32
	Size int32
}

// ShaderPrecisionFormat is WebGLShaderPrecisionFormat.
type ShaderPrecisionFormat struct {
	RangeMin, RangeMax, Precision int32
}

// Context is one WebGL rendering context.
type Context struct {
	version Version
	attrs   ContextAttributes
	page    *Page
	opts    Options
	gen     uint32
	created time.Time

	lost       bool
	lossReason LossReason
	machProgs  map[*linkedProgram]struct{}     // programs holding charged machines
	tfActive   map[*TransformFeedback]struct{} // active (possibly unbound) TF objects
	lossDetail string                          // human-readable cause (console warning)
	onWarn     func(string)
	lostErr    bool // CONTEXT_LOST_WEBGL pending in GetError
	// OnLost is called (synchronously, on the goroutine of the call that
	// caused it, or of Page eviction) when the implementation or the
	// extension loses the context; the bindings queue the event.
	OnLost func(reason LossReason)
	// OnTaskWork is called once when results (queries, syncs) are waiting
	// for the next task boundary: the bindings queue a task that calls
	// TaskBoundary.
	OnTaskWork func()
	taskQueued bool
	onDirty    func()

	errs           []uint32 // pending error flags, in order
	lostErrPending uint32   // error reported while lost (WEBGL_lose_context misuse)

	objs map[Object]struct{} // live objects holding storage (freed on loss)

	ext map[string]bool // enabled extensions

	st         glState
	bufCharged int64 // bytes charged by this context (objects + drawing buffer)
	budget     int64

	// drawing buffer and presentation
	db dbState

	// draw pipeline
	pipe   pipeline
	aborts []time.Time // aborted draws (watchdog)

	pendingQ []*Query
	pendingS []*Sync

	gpu *gpuMirror // GPU mode (gpu*.go); nil: software
}

// Version reports the context's WebGL version.
func (c *Context) Version() Version { return c.version }

// Attributes returns the attributes as getContextAttributes reports them
// (antialias false: no MSAA in M1).
func (c *Context) Attributes() ContextAttributes {
	a := c.attrs
	a.Antialias = false
	return a
}

// Snapshot returns a premultiplied copy-free view of what toDataURL,
// drawImage and texImage should read: the drawing buffer when it was
// drawn to since the last presentation, else the presented frame. The
// image must not be modified or kept beyond the current task.
func (c *Context) Snapshot() *image.RGBA { return c.snapshot() }
