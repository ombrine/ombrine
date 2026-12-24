package sir

// Machine executes one Exec over batches of lanes. It belongs to one
// goroutine; create one per worker with Exec.NewMachine and reuse it for
// every batch (and every draw) of that Exec. Runs never allocate.
type Machine struct {
	e *Exec
	x *xcode

	vf []float32 // vector F rows: row r is vf[r*MaxLanes : (r+1)*MaxLanes]
	vi []int32   // vector I rows
	sf []float32 // scalar (lane-invariant) F slots
	si []int32   // scalar I slots

	stack []frame

	tq    TexQuery
	texF  [4][]float32 // scratch rows for texture results
	texI  [4][]int32
	tcrd  [3][]float32 // scratch rows for projected coordinates
	tdx   [3][]float32 // implicit derivatives
	tdy   [3][]float32
	tlod  []float32
	tref  []float32
	tzero []float32 // a zero row
	tzi   []int32

	// budget accounting
	env      *Env
	clockDebt int64 // lane-instructions since the last deadline check
	proOK     bool     // prologue slots and splat rows hold the values for proWords
	proWords  []uint32 // uniform words the cached prologue was computed from
	nl       int   // lanes processed per instruction in this batch
	exec     uint64
	retired  uint64
	discards uint64
	init     uint64
	stage    Stage
}

// NewMachine returns a Machine for e (one per worker goroutine).
func (e *Exec) NewMachine() *Machine {
	return newMachine(e)
}

// Exec returns the Exec the machine runs.
func (m *Machine) Exec() *Exec { return m.e }

func (m *Machine) row(off []int32, i int, ofs int) []float32 {
	if i < 0 || i >= len(off) {
		return m.tzero[:MaxLanes:MaxLanes]
	}
	o := int(off[i])
	return m.vf[o : o+MaxLanes : o+MaxLanes]
}

func (m *Machine) rowI(off []int32, i int) []int32 {
	if i < 0 || i >= len(off) {
		return m.tzi[:MaxLanes:MaxLanes]
	}
	o := int(off[i])
	return m.vi[o : o+MaxLanes : o+MaxLanes]
}

// InF returns input row 'row' of file F (MaxLanes lanes) for the caller
// to fill before a run. An out-of-range row returns a scratch row.
func (m *Machine) InF(row int) []float32 { return m.row(m.x.inF, row, 0) }

// InI returns input row 'row' of file I.
func (m *Machine) InI(row int) []int32 { return m.rowI(m.x.inI, row) }

// OutF returns output row 'row' of file F, valid after a run. Output rows
// are read-only for callers: an output with the same value in every lane
// may share a row the Machine keeps across runs.
func (m *Machine) OutF(row int) []float32 { return m.row(m.x.outF, row, 0) }

// OutI returns output row 'row' of file I, valid after a run (read-only,
// as for OutF).
func (m *Machine) OutI(row int) []int32 { return m.rowI(m.x.outI, row) }

// RunVertex runs the vertex shader over n vertices (1..MaxLanes), lanes
// [0, n) of the input rows. Errors: ErrBudget (stop the draw), ErrEnv.
func (m *Machine) RunVertex(env *Env, n int) error {
	if m.e.Stage != Vertex || n <= 0 || n > MaxLanes {
		return ErrEnv
	}
	var init uint64 = ^uint64(0)
	if n < 64 {
		init = uint64(1)<<uint(n) - 1
	}
	_, err := m.runBatch(env, n, init)
	return err
}

// RunFragment runs the fragment shader over nq quads (1..MaxQuads), lanes
// [0, 4*nq). cover has bit i set for lanes inside the primitive (the
// others are helper lanes). It returns the lanes whose outputs must be
// written: cover minus the lanes that executed Discard. Errors: ErrBudget
// (stop the draw), ErrEnv.
func (m *Machine) RunFragment(env *Env, nq int, cover uint64) (write uint64, err error) {
	if m.e.Stage != Fragment || nq <= 0 || nq > MaxQuads {
		return 0, ErrEnv
	}
	n := 4 * nq
	var init uint64 = ^uint64(0)
	if n < 64 {
		init = uint64(1)<<uint(n) - 1
	}
	disc, err := m.runBatch(env, n, init)
	return cover & init &^ disc, err
}
