// Package glsl is the GLSL ES 1.00 / 3.00 front end of the software WebGL
// implementation: preprocessor, parser, type checker, WebGL validator
// (the job of ANGLE's translator: Appendix A rules, resource budgets),
// linker and lowering of linked programs to webgl/sir.
//
// It is the security core of WebGL: every input is hostile. Compile and
// Link never panic, run in time and memory bounded by the source size and
// the budgets in Limits, and reject instead of guessing.
//
// Usage: Compile each shader (Compile does not depend on the other stage),
// then Link a vertex and a fragment shader. Lowering happens at link time
// because both stages share one uniform storage layout.
package glsl

import "browser/webgl/sir"

// Limits are the implementation limits a shader is checked against. Zero
// fields take the defaults of DefaultLimits.
type Limits struct {
	// GL limits (getParameter values).
	MaxVertexAttribs                          int
	MaxVertexUniformVectors                   int
	MaxFragmentUniformVectors                 int
	MaxVaryingVectors                         int
	MaxVertexOutputComponents                 int
	MaxFragmentInputComponents                int
	MaxDrawBuffers                            int
	MaxTextureImageUnits                      int
	MaxVertexTextureImageUnits                int
	MaxCombinedTextureImageUnits              int
	MaxVertexUniformBlocks                    int
	MaxFragmentUniformBlocks                  int
	MaxCombinedUniformBlocks                  int
	MaxUniformBlockSize                       int // bytes
	MaxUniformBufferBindings                  int
	MinProgramTexelOffset                     int // negative; 0 means the default -8
	MaxProgramTexelOffset                     int
	MaxTransformFeedbackInterleavedComponents int
	MaxTransformFeedbackSeparateAttribs       int
	MaxTransformFeedbackSeparateComponents    int

	// Validator budgets (ANGLE-like).
	MaxSourceBytes          int // shader source size
	MaxIdentifierLength     int // 0: 256 in WebGL 1, 1024 in WebGL 2
	MaxExpressionComplexity int // depth of an expression tree
	MaxCallStackDepth       int // longest static call chain from main
	MaxStatementDepth       int // nesting of statements/blocks
	MaxFunctionParameters   int
	MaxStructNesting        int // WebGL: 4
	MaxMacroTokens          int // tokens produced by macro expansion, whole shader
	MaxMacroDepth           int // nested macro expansions
	MaxTokens               int // tokens after preprocessing
	MaxPrivateScalars       int // scalars of dynamically indexed local/global arrays, per stage
	MaxVariableScalars      int // scalars of any single variable
	MaxInlinedInstructions  int // sir instructions per stage after inlining (link error)
}

// DefaultLimits returns the limits of the M1 brief (bucketed WebGL 2
// minimums) and the validator budgets.
func DefaultLimits() Limits {
	return Limits{
		MaxVertexAttribs:                          16,
		MaxVertexUniformVectors:                   256,
		MaxFragmentUniformVectors:                 224,
		MaxVaryingVectors:                         15,
		MaxVertexOutputComponents:                 64,
		MaxFragmentInputComponents:                60,
		MaxDrawBuffers:                            4,
		MaxTextureImageUnits:                      16,
		MaxVertexTextureImageUnits:                16,
		MaxCombinedTextureImageUnits:              32,
		MaxVertexUniformBlocks:                    12,
		MaxFragmentUniformBlocks:                  12,
		MaxCombinedUniformBlocks:                  24,
		MaxUniformBlockSize:                       16384,
		MaxUniformBufferBindings:                  24,
		MinProgramTexelOffset:                     -8,
		MaxProgramTexelOffset:                     7,
		MaxTransformFeedbackInterleavedComponents: 64,
		MaxTransformFeedbackSeparateAttribs:       4,
		MaxTransformFeedbackSeparateComponents:    4,

		MaxSourceBytes:          1 << 20,
		MaxIdentifierLength:     0,
		MaxExpressionComplexity: 256,
		MaxCallStackDepth:       64,
		MaxStatementDepth:       128,
		MaxFunctionParameters:   64,
		MaxStructNesting:        4,
		MaxMacroTokens:          1 << 20,
		MaxMacroDepth:           64,
		MaxTokens:               1 << 20,
		MaxPrivateScalars:       16384,
		MaxVariableScalars:      16384,
		MaxInlinedInstructions:  65536,
	}
}

// fill replaces zero fields by defaults.
func (l *Limits) fill() {
	d := DefaultLimits()
	f := func(p *int, v int) {
		if *p == 0 {
			*p = v
		}
	}
	f(&l.MaxVertexAttribs, d.MaxVertexAttribs)
	f(&l.MaxVertexUniformVectors, d.MaxVertexUniformVectors)
	f(&l.MaxFragmentUniformVectors, d.MaxFragmentUniformVectors)
	f(&l.MaxVaryingVectors, d.MaxVaryingVectors)
	f(&l.MaxVertexOutputComponents, d.MaxVertexOutputComponents)
	f(&l.MaxFragmentInputComponents, d.MaxFragmentInputComponents)
	f(&l.MaxDrawBuffers, d.MaxDrawBuffers)
	f(&l.MaxTextureImageUnits, d.MaxTextureImageUnits)
	f(&l.MaxVertexTextureImageUnits, d.MaxVertexTextureImageUnits)
	f(&l.MaxCombinedTextureImageUnits, d.MaxCombinedTextureImageUnits)
	f(&l.MaxVertexUniformBlocks, d.MaxVertexUniformBlocks)
	f(&l.MaxFragmentUniformBlocks, d.MaxFragmentUniformBlocks)
	f(&l.MaxCombinedUniformBlocks, d.MaxCombinedUniformBlocks)
	f(&l.MaxUniformBlockSize, d.MaxUniformBlockSize)
	f(&l.MaxUniformBufferBindings, d.MaxUniformBufferBindings)
	f(&l.MinProgramTexelOffset, d.MinProgramTexelOffset)
	f(&l.MaxProgramTexelOffset, d.MaxProgramTexelOffset)
	f(&l.MaxTransformFeedbackInterleavedComponents, d.MaxTransformFeedbackInterleavedComponents)
	f(&l.MaxTransformFeedbackSeparateAttribs, d.MaxTransformFeedbackSeparateAttribs)
	f(&l.MaxTransformFeedbackSeparateComponents, d.MaxTransformFeedbackSeparateComponents)
	f(&l.MaxSourceBytes, d.MaxSourceBytes)
	f(&l.MaxExpressionComplexity, d.MaxExpressionComplexity)
	f(&l.MaxCallStackDepth, d.MaxCallStackDepth)
	f(&l.MaxStatementDepth, d.MaxStatementDepth)
	f(&l.MaxFunctionParameters, d.MaxFunctionParameters)
	f(&l.MaxStructNesting, d.MaxStructNesting)
	f(&l.MaxMacroTokens, d.MaxMacroTokens)
	f(&l.MaxMacroDepth, d.MaxMacroDepth)
	f(&l.MaxTokens, d.MaxTokens)
	f(&l.MaxPrivateScalars, d.MaxPrivateScalars)
	f(&l.MaxVariableScalars, d.MaxVariableScalars)
	f(&l.MaxInlinedInstructions, d.MaxInlinedInstructions)
}

// Options configure Compile.
type Options struct {
	// WebGL2: the context is WebGL 2. ES 3.00 shaders are accepted only
	// then; ES 1.00 shaders are accepted in both.
	WebGL2 bool
	// Extensions lists the enabled WebGL extensions that affect GLSL:
	// OES_standard_derivatives, EXT_frag_depth, EXT_shader_texture_lod,
	// WEBGL_draw_buffers (all ES 1.00 only). Others are ignored.
	Extensions map[string]bool
	Limits     Limits
}

// Shader is a compiled shader. Only OK, Log, Stage and Version are for
// callers; the rest is the checked program kept for Link.
type Shader struct {
	OK      bool
	Log     string // info log (ANGLE-like "ERROR: 0:12: 'foo' : undeclared identifier")
	Stage   sir.Stage
	Version int // 100 or 300

	opts Options
	unit *unit // checked translation unit (nil unless OK)
}

// LinkOptions are the program state that affects linking.
type LinkOptions struct {
	AttribBindings map[string]int // bindAttribLocation
	TFVaryings     []string       // transformFeedbackVaryings
	TFInterleaved  bool           // INTERLEAVED_ATTRIBS (else SEPARATE_ATTRIBS)
}

// Linked is a linked program.
type Linked struct {
	OK  bool
	Log string

	// VS and FS share one uniform storage layout (same Uniforms, Samplers
	// order may differ per stage, UniformWords is equal).
	VS, FS *sir.Program

	Attribs     []ActiveAttrib  // getActiveAttrib order
	Uniforms    []ActiveUniform // getActiveUniform order
	Blocks      []ActiveBlock   // getActiveUniformBlockName order
	TF          []ActiveVarying // transform feedback varyings in TFVaryings order
	FragOutputs []FragOutput    // fragment outputs (ES 3.00 user outputs; gl_FragColor/gl_FragData builtins excluded)

	UniformWords int // size of the default-block uniform storage in 32-bit words
}

// ActiveAttrib is one active vertex attribute.
type ActiveAttrib struct {
	Name     string
	Type     sir.Type
	Size     int // array size (attributes are never arrays in ES: always 1)
	Location int // first location; a matrix uses consecutive locations (one per column)
}

// ActiveUniform is one active uniform in getActiveUniform order. Arrays
// of basic types are one entry named "a[0]" with Size = element count.
type ActiveUniform struct {
	Name      string
	Type      sir.Type
	Size      int
	Precision int // 0 none, 1 lowp, 2 mediump, 3 highp

	// Default-block uniforms: storage offset and per-element stride in
	// 32-bit words. Matrices are column-major, one word per component;
	// bools are 0/1 words; samplers hold the texture unit. Offset is -1
	// for block members.
	Offset int
	Stride int

	// Uniform block members (BlockIndex >= 0): std140 layout in bytes.
	BlockIndex   int
	BlockOffset  int
	ArrayStride  int
	MatrixStride int
	RowMajor     bool
}

// ActiveBlock is one active uniform block. Block arrays have one entry per
// element ("B[0]", "B[1]", ...).
type ActiveBlock struct {
	Name     string
	DataSize int   // bytes (std140)
	Uniforms []int // indices into Linked.Uniforms
	VS, FS   bool  // referenced by the stage
	Binding  int   // initial binding (always 0 in ES 3.00)
}

// ActiveVarying is a transform feedback varying.
type ActiveVarying struct {
	Name string
	Type sir.Type
	Size int // array size (1 for non-arrays; also 1 for "v[2]" selections)
	// Output is the index into VS.Outputs; First and Count select the
	// scalar components (Regs[First:First+Count]) to capture.
	Output int
	First  int
	Count  int
}

// FragOutput is a fragment output variable (getFragDataLocation).
type FragOutput struct {
	Name     string
	Type     sir.Type
	Size     int
	Location int
}

// Compile checks one shader. It never panics; a nil Options means a WebGL 1
// context with no extensions and default limits.
func Compile(stage sir.Stage, src string, o *Options) *Shader {
	var opts Options
	if o != nil {
		opts = *o
	}
	opts.Limits.fill()
	sh := &Shader{Stage: stage, opts: opts}
	compileShader(sh, src)
	return sh
}

// Link links a vertex and a fragment shader. It never panics.
func Link(vs, fs *Shader, o *LinkOptions) *Linked {
	var lo LinkOptions
	if o != nil {
		lo = *o
	}
	return linkProgram(vs, fs, &lo)
}
