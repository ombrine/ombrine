// Package glslgen turns a linked, validated WebGL program (a webgl/glsl
// Linked with its webgl/sir vertex and fragment Programs) into GLSL ES 3.00
// source for the GPU helper's driver.
//
// # Security
//
// Page shader text never reaches the driver's compiler. The driver only
// sees text printed here from our own validated IR: every identifier is
// generated (registers f0.., i0.., arrays a0.., interface _in<loc>,
// _v<slot>, _o<loc>, _t<k>, uniforms _u, _s<k>, _B<k>), there are no
// comments, no preprocessor directives besides #version, and no page
// strings at all. Every loop gets an injected iteration cap, every dynamic
// index is clamped, uniform-block reads outside the block return 0, and
// operations whose GLSL result is undefined (integer division by zero,
// float-to-int overflow, clamp with lo > hi, smoothstep with edge0 >=
// edge1, texelFetch out of range) are emitted as small helpers with the
// webgl/sir semantics. Emit is pure (no I/O, no globals) and never panics.
//
// # Mapping
//
// Both WebGL 1 (GLSL ES 1.00) and WebGL 2 programs become "#version 300
// es" shaders with highp defaults. Virtual registers become global
// variables (float fN for the F file, int iN for the I file: int, uint and
// bool all live in an int, uint operations go through uint() casts, which
// preserve the bit pattern), zero-initialised so no stale GPU register
// contents can leak into a page. The IR body is printed as a function
// _main() so that Ret becomes return; main() copies the inputs into
// registers, calls _main() and copies the registers into the outputs (so
// gl_Position is written on every path).
//
// Interface conventions (shared with the webgl GPU mirror and
// platform/gpu/proto): attributes are "layout(location=L) in ... _inL";
// varyings are named _vK by webgl/glsl varying slot K (flat for Flat and
// for every integer varying); fragment outputs are
// "layout(location=L) out ... _oL" (gl_FragColor is broadcast to
// locations 0..DrawBuffers-1, gl_FragData[i] is _oi); default-block
// uniforms are "uniform highp uvec4 _u[N]" holding Linked.UniformWords
// (float uniforms are float bits); samplers _sI (Program.Samplers[I]) are
// deduplicated across stages by uniform word; uniform block I of
// Linked.Blocks is "layout(std140) uniform _BI { highp uvec4 _d[M]; } _bI".
//
// # Differences from webgl/sir (documented, accepted)
//
//   - Float results are not bit-exact: the driver may fuse a*b+c (FMad)
//     into an FMA, flush denormals, use approximate transcendentals and
//     canonicalise NaN payloads. WebGL allows all of this.
//   - Loops are capped at Options.MaxLoopIterations iterations per entry
//     and Options.MaxTotalIterations iterations of all loops together per
//     shader invocation; on reaching a cap the loop exits (webgl/sir would
//     instead run until the draw budget aborts the draw). The total cap
//     bounds nested loops: an invocation never runs more than
//     MaxTotalIterations loop bodies, whatever the nesting.
//   - Uniform-block reads are bounded by the block's std140 size
//     (sir.Block.Size), not by the length of the bound buffer range (WebGL
//     2 requires the range to cover the block anyway).
//   - Dynamically indexed sampler arrays become a clamped if-chain over the
//     slots; implicit-LOD sampling inside it relies on the index being
//     dynamically uniform, which GLSL guarantees for valid sources.
//   - textureSize and texelFetch with a LOD beyond the texture's levels
//     give driver-defined values (sir returns 0); a texelFetch coordinate
//     outside the level's size returns 0 as in sir.
package glslgen

import (
	"errors"
	"fmt"
	"runtime/debug"

	"browser/platform/gpu/proto"
	"browser/webgl/glsl"
	"browser/webgl/sir"
)

// Program is the GLSL ES 3.00 text of a linked program and the reflection
// the GPU mirror needs to bind it.
type Program struct {
	VS, FS      string
	UniformVec4 int           // length of "uniform highp uvec4 _u[N]" (ceil(Linked.UniformWords/4)); 0: none
	Samplers    []SamplerSlot // _s0.._sN-1, deduplicated across stages by uniform Word
	Blocks      int           // _B0.._BN-1, block I = Linked.Blocks[I]
	TFVaryings  []string      // emitted names in Linked.TF order (for OpProgram's tfRef)
}

// SamplerSlot is one emitted sampler uniform _sI.
type SamplerSlot struct {
	Word int      // uniform word holding the page's texture unit
	Type sir.Type // sampler type
}

// Options configure Emit. Zero fields take the defaults.
type Options struct {
	// MaxLoopIterations caps the iterations of one loop per entry into
	// the loop (default DefaultMaxLoopIterations).
	MaxLoopIterations int
	// MaxTotalIterations caps the iterations of all loops together per
	// shader invocation (default DefaultMaxTotalIterations).
	MaxTotalIterations int
	// DrawBuffers is the number of fragment output locations gl_FragColor
	// is broadcast to (default 4, the GLES 3.0 minimum of
	// MAX_DRAW_BUFFERS and the webgl limit).
	DrawBuffers int
}

// Defaults of Options.
const (
	DefaultMaxLoopIterations  = 1 << 16
	DefaultMaxTotalIterations = 1 << 20
	DefaultDrawBuffers        = 4
)

// Errors. Emit wraps them with details; test with errors.Is.
var (
	// ErrInvalid: the program is malformed (fails sir.Verify or the
	// interface or reflection is inconsistent). A producer bug.
	ErrInvalid = errors.New("glslgen: invalid program")
	// ErrUnsupported: the program uses something GLSL ES 3.00 cannot
	// express (e.g. textureLod on a samplerCubeShadow). The caller falls
	// back to software WebGL.
	ErrUnsupported = errors.New("glslgen: unsupported program")
	// ErrTooLarge: the emitted text or uniform storage would exceed the
	// GPU protocol limits (proto.MaxShaderSource, proto.MaxUniformVec4).
	ErrTooLarge = errors.New("glslgen: program too large")
)

// Interface limits checked by Emit (far above the WebGL limits).
const (
	maxLocations = 32   // attribute / fragment output locations
	maxArray     = 4096 // interface array elements
	maxSlots     = 1024 // varying slots
	maxOffset    = 7    // texel offsets: GLES 3.0 minimum range [-8, 7]
	minOffset    = -8
	maxBlockOff  = 1 << 30
)

// Emit turns a linked program into GLSL ES 3.00 text. It never panics; an
// error means the program must run in software (see ErrInvalid,
// ErrUnsupported, ErrTooLarge).
func Emit(l *glsl.Linked, o *Options) (p *Program, err error) {
	defer func() {
		if r := recover(); r != nil {
			p, err = nil, fmt.Errorf("%w: internal error: %v\n%s", ErrInvalid, r, debug.Stack())
		}
	}()
	if l == nil || !l.OK || l.VS == nil || l.FS == nil {
		return nil, fmt.Errorf("%w: program not linked", ErrInvalid)
	}
	if l.VS.Stage != sir.Vertex || l.FS.Stage != sir.Fragment {
		return nil, fmt.Errorf("%w: bad stages", ErrInvalid)
	}
	if err := l.VS.Verify(); err != nil {
		return nil, fmt.Errorf("%w: vertex: %v", ErrInvalid, err)
	}
	if err := l.FS.Verify(); err != nil {
		return nil, fmt.Errorf("%w: fragment: %v", ErrInvalid, err)
	}
	var opts Options
	if o != nil {
		opts = *o
	}
	if opts.MaxLoopIterations <= 0 {
		opts.MaxLoopIterations = DefaultMaxLoopIterations
	}
	if opts.MaxTotalIterations <= 0 {
		opts.MaxTotalIterations = DefaultMaxTotalIterations
	}
	if opts.DrawBuffers <= 0 {
		opts.DrawBuffers = DefaultDrawBuffers
	}
	opts.DrawBuffers = min(opts.DrawBuffers, 8)

	g := &gen{l: l, opts: opts, sampSlot: map[int]int{}}
	words := max(l.UniformWords, l.VS.UniformWords, l.FS.UniformWords)
	if words < 0 {
		return nil, fmt.Errorf("%w: negative uniform storage", ErrInvalid)
	}
	g.uvec4 = (words + 3) / 4
	if g.uvec4 > proto.MaxUniformVec4 {
		return nil, fmt.Errorf("%w: %d uniform vectors (limit %d)", ErrTooLarge, g.uvec4, proto.MaxUniformVec4)
	}
	if err := g.varyings(); err != nil {
		return nil, err
	}
	vs, err := g.stage(l.VS)
	if err != nil {
		return nil, err
	}
	fs, err := g.stage(l.FS)
	if err != nil {
		return nil, err
	}
	return &Program{VS: vs, FS: fs, UniformVec4: g.uvec4, Samplers: g.samplers, Blocks: len(l.Blocks), TFVaryings: g.tfNames}, nil
}

// gen is the program-level state shared by both stages.
type gen struct {
	l        *glsl.Linked
	opts     Options
	uvec4    int
	samplers []SamplerSlot
	sampSlot map[int]int // uniform word -> emitted sampler slot

	// varyings by slot (from both stages)
	vary    map[int]*varying
	tfNames []string
	tfVars  []tfVar
}

type varying struct {
	typ   sir.Type
	array int
	qual  string // "flat ", "centroid " or ""
}

// tfVar is a dedicated transform feedback output _tK (a partial selection
// of a varying, or gl_PointSize).
type tfVar struct {
	k     int
	typ   sir.Type
	array int
	file  sir.File
	regs  []sir.Reg
}

func (g *gen) varyings() error {
	g.vary = map[int]*varying{}
	byFS := map[int]*sir.Var{}
	for i := range g.l.FS.Inputs {
		v := &g.l.FS.Inputs[i]
		if v.Builtin == sir.NotBuiltin && v.Location >= 0 {
			if byFS[v.Location] != nil {
				return fmt.Errorf("%w: varying slot %d used twice", ErrInvalid, v.Location)
			}
			byFS[v.Location] = v
		}
	}
	add := func(v *sir.Var, other *sir.Var) error {
		if v.Location >= maxSlots {
			return fmt.Errorf("%w: varying slot %d", ErrInvalid, v.Location)
		}
		ti, err := checkVar(v)
		if err != nil {
			return err
		}
		if ti.base == 'b' {
			return fmt.Errorf("%w: boolean varying", ErrInvalid)
		}
		flat := ti.base != 'f' || v.Interp == sir.Flat
		cent := v.Interp == sir.Centroid
		if other != nil {
			if other.Type != v.Type || other.Array != v.Array {
				return fmt.Errorf("%w: varying slot %d: types differ between stages", ErrInvalid, v.Location)
			}
			flat = flat || other.Interp == sir.Flat
			cent = cent || other.Interp == sir.Centroid
		}
		q := ""
		switch {
		case flat:
			q = "flat "
		case cent:
			q = "centroid "
		}
		g.vary[v.Location] = &varying{typ: v.Type, array: v.Array, qual: q}
		return nil
	}
	for i := range g.l.VS.Outputs {
		v := &g.l.VS.Outputs[i]
		if v.Builtin != sir.NotBuiltin || v.Location < 0 {
			continue
		}
		if g.vary[v.Location] != nil {
			return fmt.Errorf("%w: varying slot %d used twice", ErrInvalid, v.Location)
		}
		if err := add(v, byFS[v.Location]); err != nil {
			return err
		}
	}
	for k := range byFS {
		if g.vary[k] == nil {
			return fmt.Errorf("%w: fragment input slot %d has no vertex output", ErrInvalid, k)
		}
	}
	// Transform feedback names.
	for i, tf := range g.l.TF {
		if tf.Output < 0 || tf.Output >= len(g.l.VS.Outputs) {
			return fmt.Errorf("%w: transform feedback varying %d: bad output", ErrInvalid, i)
		}
		v := &g.l.VS.Outputs[tf.Output]
		if tf.First < 0 || tf.Count < 1 || tf.First > len(v.Regs) || tf.Count > len(v.Regs)-tf.First {
			return fmt.Errorf("%w: transform feedback varying %d: bad selection", ErrInvalid, i)
		}
		whole := tf.First == 0 && tf.Count == len(v.Regs)
		switch {
		case v.Builtin == sir.Position && whole:
			g.tfNames = append(g.tfNames, "gl_Position")
			continue
		case v.Builtin == sir.NotBuiltin && v.Location >= 0 && whole:
			g.tfNames = append(g.tfNames, "_v"+itoa(v.Location))
			continue
		case v.Builtin != sir.NotBuiltin && v.Builtin != sir.Position && v.Builtin != sir.PointSize:
			return fmt.Errorf("%w: transform feedback of builtin %d", ErrInvalid, v.Builtin)
		}
		ti, ok := typeInfo[tf.Type]
		if !ok || ti.base == 'b' {
			return fmt.Errorf("%w: transform feedback varying %d: bad type", ErrInvalid, i)
		}
		if (ti.base == 'f') != (v.File == sir.FileF) {
			return fmt.Errorf("%w: transform feedback varying %d: register file", ErrInvalid, i)
		}
		arr := 0
		if tf.Size > 1 {
			arr = tf.Size
		}
		if tf.Size > maxArray || ti.comps()*max(arr, 1) != tf.Count {
			return fmt.Errorf("%w: transform feedback varying %d: size", ErrInvalid, i)
		}
		k := len(g.tfVars)
		g.tfVars = append(g.tfVars, tfVar{k: k, typ: tf.Type, array: arr, file: v.File, regs: v.Regs[tf.First : tf.First+tf.Count]})
		g.tfNames = append(g.tfNames, "_t"+itoa(k))
	}
	return nil
}

// samplerSlot returns the emitted slot of a stage sampler.
func (g *gen) samplerSlot(s sir.Sampler) (int, error) {
	if k, ok := g.sampSlot[s.Word]; ok {
		if g.samplers[k].Type != s.Type {
			return 0, fmt.Errorf("%w: sampler word %d has two types", ErrInvalid, s.Word)
		}
		return k, nil
	}
	k := len(g.samplers)
	g.samplers = append(g.samplers, SamplerSlot{Word: s.Word, Type: s.Type})
	g.sampSlot[s.Word] = k
	return k, nil
}
