package sir

import (
	"errors"
)

// Execution API (used by the webgl draw pipeline).
//
// A linked Program is turned into an Exec once (Prepare, at link time). An
// Exec is immutable and shared by all workers. Each worker goroutine owns a
// Machine (Exec.NewMachine), which holds register and array memory for one
// batch of lanes and never allocates while running.
//
// Batches are structure-of-arrays: every input and output scalar component
// is a row of MaxLanes lanes. Before a run the caller fills the input rows
// (Machine.InF / Machine.InI, lanes [0, n)); after the run it reads the
// output rows (Machine.OutF / Machine.OutI). Row numbers come from
// Exec.Inputs[i].Rows / Exec.Outputs[i].Rows (one row per scalar component,
// in the order of the Var's Regs, numbered per direction and register
// file). The slices returned by InF/InI/OutF/OutI alias machine memory: they
// stay valid for the Machine's lifetime, inputs must be refilled before
// every run (the program may overwrite them), and outputs are valid until
// the next run.
//
// Fragment batches are up to MaxQuads 2x2 quads: lanes 4k..4k+3 are quad k
// in the order (x,y), (x+1,y), (x,y+1), (x+1,y+1). Lanes not covered by the
// primitive (helper lanes) must still get interpolated inputs: they execute
// for derivatives, but their outputs and discards are meaningless (the
// returned write mask excludes them).

// MaxLanes is the largest batch (vertices, or fragment lanes).
const MaxLanes = 64

// MaxQuads is the largest fragment batch in quads.
const MaxQuads = MaxLanes / 4

// Errors returned by Prepare and the Run methods.
var (
	// ErrBudget: the draw's Budget expired (instructions, deadline or
	// Abort). The batch's outputs are garbage; the draw must stop.
	ErrBudget = errors.New("sir: draw budget exceeded")
	// ErrEnv: the Env does not match the Exec (uniform storage shorter
	// than Exec.UniformWords, bad batch size). A pipeline bug.
	ErrEnv = errors.New("sir: bad execution environment")
	// ErrInternal: a recovered internal failure (should never happen).
	ErrInternal = errors.New("sir: internal error")
)

// Limits bounds the back end's work and memory for one Program. Zero
// fields take the defaults of DefaultLimits. Exceeding a limit makes
// Prepare fail (a link error).
type Limits struct {
	MaxCode         int // instructions in Program.Code (default 65536)
	MaxRegs         int // virtual registers per file, NumF and NumI (default 65536)
	MaxNesting      int // If/Loop nesting depth (default 256)
	MaxArrayScalars int // sum of Program.Arrays[i].Len (default 16384)
	MaxUniformWords int // Program.UniformWords (default 65536)
	MaxTexOps       int // len(Program.TexOps) (default 4096)
	MaxMachineBytes int // register + array memory of one Machine (default 8 MiB)
}

// DefaultLimits returns the default back-end limits.
func DefaultLimits() Limits {
	return Limits{
		MaxCode:         1 << 16,
		MaxRegs:         1 << 16,
		MaxNesting:      256,
		MaxArrayScalars: 16384,
		MaxUniformWords: 1 << 16,
		MaxTexOps:       4096,
		MaxMachineBytes: 8 << 20,
	}
}

func (l *Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l == nil {
		return d
	}
	r := *l
	if r.MaxCode <= 0 {
		r.MaxCode = d.MaxCode
	}
	if r.MaxRegs <= 0 {
		r.MaxRegs = d.MaxRegs
	}
	if r.MaxNesting <= 0 {
		r.MaxNesting = d.MaxNesting
	}
	if r.MaxArrayScalars <= 0 {
		r.MaxArrayScalars = d.MaxArrayScalars
	}
	if r.MaxUniformWords <= 0 {
		r.MaxUniformWords = d.MaxUniformWords
	}
	if r.MaxTexOps <= 0 {
		r.MaxTexOps = d.MaxTexOps
	}
	if r.MaxMachineBytes <= 0 {
		r.MaxMachineBytes = d.MaxMachineBytes
	}
	return r
}

// IOVar is one interface variable of an Exec: Program.Inputs or Outputs
// with the batch row of each scalar component.
type IOVar struct {
	Name     string
	Type     Type
	Array    int
	Location int
	Builtin  Builtin
	Interp   Interp
	File     File
	// Rows has one entry per scalar component (same order as Var.Regs):
	// the row for Machine.InF/InI (inputs) or OutF/OutI (outputs), by File.
	Rows []int
}

// Env is what a run reads besides the input rows. It is read-only during a
// draw and may be shared by all workers of the draw.
type Env struct {
	// Uniforms is the default-block uniform storage; it must have at least
	// Exec.UniformWords words (ErrEnv otherwise).
	Uniforms []uint32
	// Blocks holds, per Program.Blocks index, the bytes of the buffer
	// range bound to that block (nil or short: reads outside return 0).
	Blocks [][]byte
	// Textures holds, per Program.Samplers index (sampler slot), the
	// texture resolved for the draw (nil or missing: samples (0,0,0,1),
	// texelFetch/textureSize return 0).
	Textures []Texture
	// Budget is the draw's budget; nil means unlimited (tests only).
	Budget *Budget
}

// ExecStats describes the prepared code (for tests, benchmarks, debugging).
type ExecStats struct {
	InCode      int // instructions in the Program
	BodyCode    int // per-lane (vector) instructions after optimisation
	ScalarCode  int // scalar instructions in the body (uniform control flow)
	Prologue    int // scalar instructions run once per batch
	VecRegsF    int // physical vector registers (F)
	VecRegsI    int // physical vector registers (I)
	ScalarSlots int
	MachineSize int // bytes of one Machine
}

// Exec is a prepared, immutable Program, shared by all workers.
type Exec struct {
	Stage   Stage
	Inputs  []IOVar
	Outputs []IOVar
	// Row counts per direction and file (rows are numbered from 0).
	NumInF, NumInI, NumOutF, NumOutI int

	UniformWords    int
	Samplers        []Sampler
	Blocks          []Block
	UsesDiscard     bool
	UsesDerivatives bool
	WritesFragDepth bool
	Stats           ExecStats

	prog *Program
	code *xcode
	// maps from Program interface registers to rows
	inRow  [2]map[Reg]int
	outRow [2]map[Reg]int
}

// Program returns the Program the Exec was prepared from.
func (e *Exec) Program() *Program { return e.prog }

// InputRow maps an interface register (one of Program.Inputs[i].Regs, in
// file f) to its input row.
func (e *Exec) InputRow(f File, r Reg) (row int, ok bool) {
	if f > FileI {
		return 0, false
	}
	row, ok = e.inRow[f][r]
	return
}

// OutputRow maps an interface register (one of Program.Outputs[i].Regs, in
// file f) to its output row (e.g. for transform feedback).
func (e *Exec) OutputRow(f File, r Reg) (row int, ok bool) {
	if f > FileI {
		return 0, false
	}
	row, ok = e.outRow[f][r]
	return
}

// Prepare verifies, optimises and register-allocates p. The returned Exec
// is independent of p's later changes. An error means the program cannot
// run (a producer bug or a limit; report it as a link failure).
func Prepare(p *Program, lim *Limits) (*Exec, error) {
	l := lim.withDefaults()
	return prepare(p, &l)
}
