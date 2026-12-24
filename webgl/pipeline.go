package webgl

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"browser/webgl/raster"
	"browser/webgl/sir"
	"browser/webgl/tex"
)

// Draw execution: primitive streams in bounded chunks, vertex fetch with
// robust access, vertex shading in 64-lane batches across workers,
// transform feedback capture, rasterisation with a fragment shader
// adapter over sir, budgets and the abuse policy.

const (
	chunkIndices  = 3 * 16384 // primitive vertices per chunk
	maxGroupVerts = 1 << 16   // shaded vertices per raster draw
	// maxGroupIndices bounds the primitive indices of one instance group
	// (pipe.idx), so tiny index buffers cannot amplify into huge lists.
	maxGroupIndices = 1 << 17
	drawLaneInsts   = 1 << 34 // lane-instruction allowance per draw
	restartMarker   = 0xFFFFFFFF
)

type pipeline struct {
	rast   *raster.Rasterizer
	prims  []uint32 // chunk: vertex ids per primitive vertex
	uniq   []uint32 // chunk: unique vertex ids
	slotOf []uint32 // chunk: slot per prims entry
	dense  []int32
	sparse map[uint32]int32
	idx    []uint32 // raster indices
	pos    []float32
	vars   []float32
	psize  []float32
	tfOut  []uint32
	vsTex  []sir.Texture
	fsTex  []sir.Texture
	bounds []*tex.Bound
	nbound int
}

// drawRun is the per-draw execution state.
type drawRun struct {
	c       *Context
	d       *drawCall
	lp      *linkedProgram
	vsEnv   sir.Env
	fsEnv   sir.Env
	budget  *sir.Budget
	abort   atomic.Bool
	failed  atomic.Int32 // 1 budget, 2 internal
	failErr atomic.Value // error or panic value behind failed == 2
	workers int
	// varyings
	nvar    int
	vsVar   []varMap // VS outputs feeding raster Var
	fsVar   []varMap // FS inputs reading raster Var
	flat    []bool
	posRows []int
	psRow   int
	// transform feedback
	tf           bool
	tfComps      int
	tfSrc        []tfSrc
	samples      atomic.Int64
	countSamples bool
}

type varMap struct {
	rows []int
	file sir.File
	off  int
}

type tfSrc struct {
	rows []int
	file sir.File
}

// boundTex returns a reusable tex.Bound.
func (p *pipeline) boundTex() *tex.Bound {
	if p.nbound < len(p.bounds) {
		b := p.bounds[p.nbound]
		p.nbound++
		return b
	}
	b := &tex.Bound{}
	p.bounds = append(p.bounds, b)
	p.nbound++
	return b
}

// runDraw executes a validated draw.
func (c *Context) runDraw(d *drawCall) {
	defer func() {
		if r := recover(); r != nil {
			c.losePanic("draw", r)
		}
	}()
	if c.gpu != nil {
		c.gpu.draw(d)
		return
	}
	if c.pipe.rast == nil {
		c.pipe.rast = raster.NewWithWorkers(c.opts.Workers)
	}
	if c.st.drawFB == nil {
		c.useDefaultFB()
	}
	r := &drawRun{c: c, d: d, lp: d.lp}
	r.budget = sir.NewBudget(drawLaneInsts, c.opts.DrawDeadline)
	timer := time.AfterFunc(c.opts.DrawDeadline, func() {
		r.abort.Store(true)
		r.budget.Abort()
	})
	defer timer.Stop()
	r.workers = max(1, c.pipe.rast.Workers())
	if !c.ensureMachines(d.lp, r.workers) {
		c.setError(OUT_OF_MEMORY)
		return
	}
	r.setupEnv()
	r.setupVaryings()
	tf := c.st.tf
	r.tf = tf.active && !tf.paused
	if r.tf {
		r.setupTF()
	}
	r.countSamples = c.st.queryAny != nil

	err := r.execute()
	// drop the draw's texture references (a later loss must free them)
	for _, b := range c.pipe.bounds {
		*b = tex.Bound{}
	}
	if r.countSamples {
		c.countSamples(r.samples.Load())
	}
	if c.st.drawFB == nil && !c.st.rasterDiscard {
		c.markDrawn()
	}
	var pe *raster.PanicError
	switch {
	case errors.As(err, &pe):
		c.losePanic("rasterizer", pe.Value)
	case r.failed.Load() == 2:
		c.losePanic("shader execution", r.failErr.Load())
	case r.failed.Load() == 1 || errors.Is(err, raster.ErrAborted) || r.budget.Exceeded():
		why := r.budget.Reason().String()
		if r.budget.Reason() == sir.BudgetAborted || r.budget.Reason() == sir.BudgetDeadline {
			why = fmt.Sprintf("draw exceeded the time budget (%v)", c.opts.DrawDeadline)
		} else if r.budget.Reason() == sir.BudgetInstructions {
			why = "draw exceeded the instruction budget"
		}
		c.noteAbort(why)
	}
}

// setupEnv resolves uniforms, uniform blocks and textures.
func (r *drawRun) setupEnv() {
	c, lp := r.c, r.lp
	c.pipe.nbound = 0
	n, f := c.st.depthRange[0], c.st.depthRange[1]
	for k, v := range [3]float32{n, f, f - n} {
		if w := lp.depthRange[k]; w >= 0 && w < len(lp.words) {
			lp.words[w] = math.Float32bits(v)
		}
	}
	r.vsEnv = sir.Env{Uniforms: lp.words, Budget: r.budget}
	r.fsEnv = sir.Env{Uniforms: lp.words, Budget: r.budget}
	r.vsEnv.Blocks = r.blocksFor(lp.vs)
	r.fsEnv.Blocks = r.blocksFor(lp.fs)
	cp := c.caps()
	tx := func(e *sir.Exec, dst []sir.Texture) []sir.Texture {
		dst = dst[:0]
		for i := range e.Samplers {
			t, unit := c.samplerTexture(lp, &e.Samplers[i])
			var st sir.Texture
			if t != nil && t.tx != nil {
				b := c.pipe.boundTex()
				b.Set(t.tx, c.samplerState(t, unit), cp)
				st = b
			}
			dst = append(dst, st)
		}
		return dst
	}
	c.pipe.vsTex = tx(lp.vs, c.pipe.vsTex)
	c.pipe.fsTex = tx(lp.fs, c.pipe.fsTex)
	r.vsEnv.Textures = c.pipe.vsTex
	r.fsEnv.Textures = c.pipe.fsTex
}

// blocksFor returns the bound buffer bytes of each block of an Exec.
func (r *drawRun) blocksFor(e *sir.Exec) [][]byte {
	if len(e.Blocks) == 0 {
		return nil
	}
	out := make([][]byte, len(e.Blocks))
	for i, b := range e.Blocks {
		for k, lb := range r.lp.l.Blocks {
			if lb.Name != b.Name {
				continue
			}
			ib := &r.c.st.ubo[r.lp.blockBind[k]]
			if ib.buf == nil {
				break
			}
			data := ib.buf.data
			if ib.offset >= int64(len(data)) {
				break
			}
			data = data[ib.offset:]
			if ib.size > 0 && ib.size < int64(len(data)) {
				data = data[:ib.size]
			}
			out[i] = data
			break
		}
	}
	return out
}

// setupVaryings matches FS inputs to VS outputs.
func (r *drawRun) setupVaryings() {
	vs, fs := r.lp.vs, r.lp.fs
	r.psRow = -1
	for i := range vs.Outputs {
		o := &vs.Outputs[i]
		switch o.Builtin {
		case sir.Position:
			r.posRows = o.Rows
		case sir.PointSize:
			if len(o.Rows) > 0 {
				r.psRow = o.Rows[0]
			}
		}
	}
	for i := range fs.Inputs {
		in := &fs.Inputs[i]
		if in.Builtin != sir.NotBuiltin {
			continue
		}
		n := len(in.Rows)
		if r.nvar+n > raster.MaxVaryings {
			break
		}
		off := r.nvar
		r.nvar += n
		r.fsVar = append(r.fsVar, varMap{rows: in.Rows, file: in.File, off: off})
		flat := in.Interp == sir.Flat || in.File == sir.FileI
		for k := 0; k < n; k++ {
			r.flat = append(r.flat, flat)
		}
		for k := range vs.Outputs {
			o := &vs.Outputs[k]
			if o.Builtin != sir.NotBuiltin {
				continue
			}
			if (in.Location >= 0 && o.Location == in.Location) || (in.Location < 0 && o.Name == in.Name) {
				m := len(o.Rows)
				if m > n {
					m = n
				}
				r.vsVar = append(r.vsVar, varMap{rows: o.Rows[:m], file: o.File, off: off})
				break
			}
		}
	}
}

// setupTF resolves the captured VS output rows.
func (r *drawRun) setupTF() {
	lp := r.lp
	for _, v := range lp.l.TF {
		if v.Output < 0 || v.Output >= len(lp.vs.Outputs) {
			continue
		}
		o := &lp.vs.Outputs[v.Output]
		first, cnt := v.First, v.Count
		if first < 0 || first+cnt > len(o.Rows) {
			first, cnt = 0, min(len(o.Rows), cnt)
		}
		r.tfSrc = append(r.tfSrc, tfSrc{rows: o.Rows[first : first+cnt], file: o.File})
		r.tfComps += cnt
	}
}

// ---------------------------------------------------------------------------
// Primitive streams

// listMode is the list mode a draw mode assembles into.
func listMode(m uint32) uint32 {
	switch m {
	case LINE_STRIP, LINE_LOOP:
		return LINES
	case TRIANGLE_STRIP, TRIANGLE_FAN:
		return TRIANGLES
	}
	return m
}

// assembler converts a vertex id stream into list primitives.
type assembler struct {
	mode        uint32
	out         []uint32
	buf         [3]uint32
	n           int   // vertices in the current strip/fan/list primitive
	k           int64 // vertex number since the last restart
	first, prev uint32
}

func (a *assembler) restart() {
	if a.mode == LINE_LOOP && a.k >= 2 {
		a.out = append(a.out, a.prev, a.first)
	}
	a.n, a.k = 0, 0
}

func (a *assembler) push(v uint32) {
	switch a.mode {
	case POINTS:
		a.out = append(a.out, v)
	case LINES:
		a.buf[a.n] = v
		a.n++
		if a.n == 2 {
			a.out = append(a.out, a.buf[0], a.buf[1])
			a.n = 0
		}
	case TRIANGLES:
		a.buf[a.n] = v
		a.n++
		if a.n == 3 {
			a.out = append(a.out, a.buf[0], a.buf[1], a.buf[2])
			a.n = 0
		}
	case LINE_STRIP, LINE_LOOP:
		if a.k == 0 {
			a.first = v
		} else {
			a.out = append(a.out, a.prev, v)
		}
		a.prev = v
	case TRIANGLE_STRIP:
		if a.k >= 2 {
			if a.k%2 == 0 {
				a.out = append(a.out, a.buf[0], a.buf[1], v)
			} else {
				a.out = append(a.out, a.buf[1], a.buf[0], v)
			}
		}
		a.buf[0], a.buf[1] = a.buf[1], v
		if a.k == 0 {
			a.buf[1] = v
		}
	case TRIANGLE_FAN:
		if a.k == 0 {
			a.first = v
		} else if a.k >= 2 {
			a.out = append(a.out, a.first, a.prev, v)
		}
		a.prev = v
	}
	a.k++
}

// forEachChunk streams the draw's primitives in chunks of list-mode
// vertex ids; fn returns false to stop.
func (r *drawRun) forEachChunk(fn func(prims []uint32) bool) {
	d := r.d
	a := &assembler{mode: d.mode, out: r.c.pipe.prims[:0]}
	if a.mode == TRIANGLE_STRIP {
		// buf[0], buf[1] hold the two previous vertices
	}
	flush := func(final bool) bool {
		if len(a.out) == 0 {
			return true
		}
		ok := fn(a.out)
		a.out = a.out[:0]
		return ok
	}
	var eb []byte
	var restart uint32 = restartMarker
	hasRestart := false
	if d.indexed {
		eb = r.c.st.vao.elem.data[d.idxOffset:]
		if r.c.version == WebGL2 {
			restart = restartIndex(d.idxType)
			hasRestart = true
		}
	}
	for i := int64(0); i < d.count; i++ {
		if i&0xFFFF == 0xFFFF && r.abort.Load() {
			r.c.pipe.prims = a.out
			return
		}
		var v uint32
		if d.indexed {
			switch d.idxType {
			case UNSIGNED_BYTE:
				v = uint32(eb[i])
			case UNSIGNED_SHORT:
				v = uint32(binary.LittleEndian.Uint16(eb[2*i:]))
			default:
				v = binary.LittleEndian.Uint32(eb[4*i:])
			}
			if hasRestart && v == restart {
				a.restart()
				continue
			}
		} else {
			v = uint32(d.first + i)
		}
		a.push(v)
		if len(a.out) >= chunkIndices {
			if !flush(false) {
				r.c.pipe.prims = a.out
				return
			}
			if r.abort.Load() {
				r.c.pipe.prims = a.out
				return
			}
		}
	}
	a.restart()
	flush(true)
	r.c.pipe.prims = a.out
}

// execute runs the draw.
func (r *drawRun) execute() error {
	var err error
	d := r.d
	mode := listMode(d.mode)
	// Fast path: the whole stream fits one chunk → group instances.
	var single []uint32
	chunks := 0
	r.forEachChunk(func(prims []uint32) bool {
		chunks++
		if chunks == 1 {
			single = append(single[:0], prims...)
			return true
		}
		return false
	})
	if chunks <= 1 {
		if len(single) == 0 {
			return nil
		}
		nu := r.mapChunk(single)
		g := int64(max(1, min(maxGroupVerts/max(nu, 1), maxGroupIndices/max(len(single), 1))))
		if r.tf {
			g = 1
		}
		for inst := int64(0); inst < d.instances && err == nil && !r.abort.Load(); inst += g {
			n := min(g, d.instances-inst)
			err = r.drawGroup(mode, single, nu, inst, n)
		}
		return err
	}
	for inst := int64(0); inst < d.instances && err == nil && !r.abort.Load(); inst++ {
		r.forEachChunk(func(prims []uint32) bool {
			nu := r.mapChunk(prims)
			err = r.drawGroup(mode, prims, nu, inst, 1)
			return err == nil && !r.abort.Load()
		})
	}
	return err
}

// mapChunk assigns slots to the unique vertex ids of a chunk (filling
// pipe.uniq and pipe.slotOf) and returns the unique count.
func (r *drawRun) mapChunk(prims []uint32) int {
	p := &r.c.pipe
	p.uniq = p.uniq[:0]
	if cap(p.slotOf) < len(prims) {
		p.slotOf = make([]uint32, len(prims))
	}
	p.slotOf = p.slotOf[:len(prims)]
	lo, hi := uint32(math.MaxUint32), uint32(0)
	for _, v := range prims {
		lo, hi = min(lo, v), max(hi, v)
	}
	span := int64(hi) - int64(lo) + 1
	if span <= int64(4*len(prims)+64) {
		if int64(cap(p.dense)) < span {
			p.dense = make([]int32, span)
		}
		dense := p.dense[:span]
		for i := range dense {
			dense[i] = -1
		}
		for i, v := range prims {
			s := dense[v-lo]
			if s < 0 {
				s = int32(len(p.uniq))
				dense[v-lo] = s
				p.uniq = append(p.uniq, v)
			}
			p.slotOf[i] = uint32(s)
		}
		return len(p.uniq)
	}
	if p.sparse == nil {
		p.sparse = map[uint32]int32{}
	}
	clear(p.sparse)
	for i, v := range prims {
		s, ok := p.sparse[v]
		if !ok {
			s = int32(len(p.uniq))
			p.sparse[v] = s
			p.uniq = append(p.uniq, v)
		}
		p.slotOf[i] = uint32(s)
	}
	return len(p.uniq)
}

func grow[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	s = s[:n]
	clear(s)
	return s
}

// drawGroup shades nu unique vertices for n instances from inst and
// rasterises (and captures) the chunk's primitives.
func (r *drawRun) drawGroup(mode uint32, prims []uint32, nu int, inst, n int64) error {
	p := &r.c.pipe
	total := nu * int(n)
	p.pos = grow(p.pos, 4*total)
	p.vars = grow(p.vars, r.nvar*total)
	if r.psRow >= 0 && mode == POINTS {
		p.psize = grow(p.psize, total)
	} else {
		p.psize = p.psize[:0]
	}
	if r.tf {
		p.tfOut = grow(p.tfOut, r.tfComps*total)
	}
	if err := r.shadeVertices(nu, inst, total); err != nil {
		return err
	}
	if r.tf {
		r.captureTF(mode, prims, nu, int(n))
	}
	if r.c.st.rasterDiscard {
		return nil
	}
	p.idx = grow(p.idx, len(prims)*int(n))
	for g := 0; g < int(n); g++ {
		base := uint32(g * nu)
		dst := p.idx[g*len(prims):]
		for i := range prims {
			dst[i] = p.slotOf[i] + base
		}
	}
	verts := &raster.Vertices{Pos: p.pos, Var: p.vars, NVar: r.nvar, Flat: r.flat}
	if len(p.psize) > 0 {
		verts.PointSize = p.psize
	}
	rd := &raster.Draw{
		Mode: mode, Verts: verts, Indices: p.idx, State: r.c.rasterState(), FB: r.c.rasterFB(r.c.st.drawFB),
		Discards: r.lp.fs.UsesDiscard, WritesDepth: r.lp.fs.WritesFragDepth, Abort: &r.abort,
		NewShader: r.newFragShader,
	}
	for i := range r.lp.fs.Outputs {
		if r.lp.fs.Outputs[i].Builtin == sir.FragColor {
			rd.Broadcast = true
		}
	}
	if r.countSamples {
		rd.Samples = &r.samples
	}
	return r.c.pipe.rast.Draw(rd)
}

// ---------------------------------------------------------------------------
// Vertex shading

// shadeVertices runs the VS for total slots (slot s: vertex uniq[s%nu],
// instance inst + s/nu) in 64-lane batches across workers.
func (r *drawRun) shadeVertices(nu int, inst int64, total int) error {
	lp := r.lp
	batches := (total + sir.MaxLanes - 1) / sir.MaxLanes
	nw := min(r.workers, batches)
	for len(lp.vsM) < nw {
		lp.vsM = append(lp.vsM, lp.vs.NewMachine())
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	work := func(m *sir.Machine) {
		defer wg.Done()
		defer func() {
			if rec := recover(); rec != nil {
				r.failErr.CompareAndSwap(nil, fmt.Sprint(rec))
				r.failed.Store(2)
				r.abort.Store(true)
			}
		}()
		for {
			b := int(next.Add(1) - 1)
			if b >= batches || r.abort.Load() {
				return
			}
			s0 := b * sir.MaxLanes
			cnt := min(sir.MaxLanes, total-s0)
			r.fetch(m, s0, cnt, nu, inst)
			if err := m.RunVertex(&r.vsEnv, cnt); err != nil {
				if errors.Is(err, sir.ErrBudget) {
					r.failed.CompareAndSwap(0, 1)
				} else {
					r.failErr.CompareAndSwap(nil, fmt.Sprint(err))
					r.failed.Store(2)
				}
				r.abort.Store(true)
				return
			}
			r.storeOutputs(m, s0, cnt)
		}
	}
	if nw == 1 {
		wg.Add(1)
		work(lp.vsM[0])
	} else {
		wg.Add(nw)
		for i := 0; i < nw; i++ {
			go work(lp.vsM[i])
		}
	}
	wg.Wait()
	if r.failed.Load() != 0 {
		return raster.ErrAborted
	}
	return nil
}

// fetch fills the VS input rows of a batch.
func (r *drawRun) fetch(m *sir.Machine, s0, cnt, nu int, inst int64) {
	c := r.c
	uniq := c.pipe.uniq
	va := c.st.vao
	for i := range r.lp.vs.Inputs {
		in := &r.lp.vs.Inputs[i]
		switch in.Builtin {
		case sir.VertexID:
			if len(in.Rows) > 0 {
				row := m.InI(in.Rows[0])
				for l := 0; l < cnt; l++ {
					row[l] = int32(uniq[(s0+l)%nu])
				}
			}
			continue
		case sir.InstanceID:
			if len(in.Rows) > 0 {
				row := m.InI(in.Rows[0])
				for l := 0; l < cnt; l++ {
					row[l] = int32(inst + int64((s0+l)/nu))
				}
			}
			continue
		}
		if in.Builtin != sir.NotBuiltin || in.Location < 0 {
			continue
		}
		nloc, comps := attribSlots(in)
		for k := 0; k < nloc; k++ {
			loc := in.Location + k
			if loc >= maxVertexAttribs {
				break
			}
			rows := in.Rows[min(k*comps, len(in.Rows)):min((k+1)*comps, len(in.Rows))]
			a := &va.attribs[loc]
			if !a.enabled {
				cv := &c.st.attribs[loc]
				for ci, row := range rows {
					if in.File == sir.FileI {
						rr := m.InI(row)
						v := int32(cv.v[ci])
						if cv.kind == 0 {
							v = int32(math.Float32frombits(cv.v[ci]))
						}
						for l := 0; l < cnt; l++ {
							rr[l] = v
						}
					} else {
						rr := m.InF(row)
						v := math.Float32frombits(cv.v[ci])
						if cv.kind == 1 {
							v = float32(int32(cv.v[ci]))
						} else if cv.kind == 2 {
							v = float32(cv.v[ci])
						}
						for l := 0; l < cnt; l++ {
							rr[l] = v
						}
					}
				}
				continue
			}
			stride := a.effStride()
			data := a.buf.data
			for l := 0; l < cnt; l++ {
				s := s0 + l
				var e int64
				if a.divisor == 0 {
					e = int64(uniq[s%nu])
				} else {
					e = (inst + int64(s/nu)) / int64(a.divisor)
				}
				off := a.offset + e*stride
				var fv [4]float32
				var iv [4]int32
				ok := off >= 0 && off+a.elemBytes() <= int64(len(data))
				if ok {
					if in.File == sir.FileI {
						iv = fetchInt(data[off:], a)
					} else {
						fv = fetchFloat(data[off:], a)
					}
				} else {
					fv = [4]float32{0, 0, 0, 0}
				}
				for ci, row := range rows {
					if in.File == sir.FileI {
						m.InI(row)[l] = iv[ci]
					} else {
						m.InF(row)[l] = fv[ci]
					}
				}
			}
		}
	}
}

// fetchFloat converts one attribute element to floats (missing
// components are 0, 0, 0, 1).
func fetchFloat(b []byte, a *vertexAttrib) [4]float32 {
	v := [4]float32{0, 0, 0, 1}
	n := int(a.size)
	norm := a.normalized
	switch a.typ {
	case FLOAT:
		for i := 0; i < n; i++ {
			v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
		}
	case HALF_FLOAT:
		for i := 0; i < n; i++ {
			v[i] = tex.HalfToFloat(binary.LittleEndian.Uint16(b[2*i:]))
		}
	case BYTE:
		for i := 0; i < n; i++ {
			x := float32(int8(b[i]))
			if norm {
				x = max(float32(x/127), -1)
			}
			v[i] = x
		}
	case UNSIGNED_BYTE:
		for i := 0; i < n; i++ {
			x := float32(b[i])
			if norm {
				x = x / 255
			}
			v[i] = x
		}
	case SHORT:
		for i := 0; i < n; i++ {
			x := float32(int16(binary.LittleEndian.Uint16(b[2*i:])))
			if norm {
				x = max(float32(x/32767), -1)
			}
			v[i] = x
		}
	case UNSIGNED_SHORT:
		for i := 0; i < n; i++ {
			x := float32(binary.LittleEndian.Uint16(b[2*i:]))
			if norm {
				x = x / 65535
			}
			v[i] = x
		}
	case INT:
		for i := 0; i < n; i++ {
			x := float64(int32(binary.LittleEndian.Uint32(b[4*i:])))
			if norm {
				x = math.Max(x/2147483647, -1)
			}
			v[i] = float32(x)
		}
	case UNSIGNED_INT:
		for i := 0; i < n; i++ {
			x := float64(binary.LittleEndian.Uint32(b[4*i:]))
			if norm {
				x = x / 4294967295
			}
			v[i] = float32(x)
		}
	case INT_2_10_10_10_REV:
		p := binary.LittleEndian.Uint32(b)
		ext := func(x uint32, bits uint) float32 {
			s := int32(x<<(32-bits)) >> (32 - bits)
			f := float32(s)
			if norm {
				f = max(f/float32(int32(1)<<(bits-1)-1), -1)
			}
			return f
		}
		v = [4]float32{ext(p&0x3FF, 10), ext(p>>10&0x3FF, 10), ext(p>>20&0x3FF, 10), ext(p>>30, 2)}
	case UNSIGNED_INT_2_10_10_10_REV:
		p := binary.LittleEndian.Uint32(b)
		u := func(x uint32, max float32) float32 {
			if norm {
				return float32(x) / max
			}
			return float32(x)
		}
		v = [4]float32{u(p&0x3FF, 1023), u(p>>10&0x3FF, 1023), u(p>>20&0x3FF, 1023), u(p>>30, 3)}
	}
	return v
}

// fetchInt converts one integer attribute element (vertexAttribIPointer;
// float pointers feeding an int input only occur in WebGL 1, where they
// cannot: ES 1.00 has no int attributes).
func fetchInt(b []byte, a *vertexAttrib) [4]int32 {
	v := [4]int32{0, 0, 0, 1}
	n := int(a.size)
	for i := 0; i < n; i++ {
		switch a.typ {
		case BYTE:
			v[i] = int32(int8(b[i]))
		case UNSIGNED_BYTE:
			v[i] = int32(b[i])
		case SHORT:
			v[i] = int32(int16(binary.LittleEndian.Uint16(b[2*i:])))
		case UNSIGNED_SHORT:
			v[i] = int32(binary.LittleEndian.Uint16(b[2*i:]))
		case INT, UNSIGNED_INT:
			v[i] = int32(binary.LittleEndian.Uint32(b[4*i:]))
		case FLOAT:
			v[i] = int32(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
		}
	}
	return v
}

// storeOutputs copies a batch's VS outputs to the vertex arrays.
func (r *drawRun) storeOutputs(m *sir.Machine, s0, cnt int) {
	p := &r.c.pipe
	if len(r.posRows) >= 4 {
		for k := 0; k < 4; k++ {
			row := m.OutF(r.posRows[k])
			for l := 0; l < cnt; l++ {
				p.pos[4*(s0+l)+k] = row[l]
			}
		}
	}
	if r.psRow >= 0 && len(p.psize) > 0 {
		row := m.OutF(r.psRow)
		for l := 0; l < cnt; l++ {
			p.psize[s0+l] = row[l]
		}
	}
	nv := r.nvar
	for _, vm := range r.vsVar {
		for k, rw := range vm.rows {
			col := vm.off + k
			if vm.file == sir.FileI {
				row := m.OutI(rw)
				for l := 0; l < cnt; l++ {
					p.vars[nv*(s0+l)+col] = math.Float32frombits(uint32(row[l]))
				}
			} else {
				row := m.OutF(rw)
				for l := 0; l < cnt; l++ {
					p.vars[nv*(s0+l)+col] = row[l]
				}
			}
		}
	}
	if r.tf {
		col := 0
		tc := r.tfComps
		for _, src := range r.tfSrc {
			for _, rw := range src.rows {
				if src.file == sir.FileI {
					row := m.OutI(rw)
					for l := 0; l < cnt; l++ {
						p.tfOut[tc*(s0+l)+col] = uint32(row[l])
					}
				} else {
					row := m.OutF(rw)
					for l := 0; l < cnt; l++ {
						p.tfOut[tc*(s0+l)+col] = math.Float32bits(row[l])
					}
				}
				col++
			}
		}
	}
}

// captureTF writes the captured outputs of the chunk's primitives (in
// primitive order) to the transform feedback buffers.
func (r *drawRun) captureTF(mode uint32, prims []uint32, nu, n int) {
	c := r.c
	tf := c.st.tf
	p := &c.pipe
	vpp := int(verticesPerPrim(mode))
	sep := tf.prog.tfMode == SEPARATE_ATTRIBS
	for g := 0; g < n; g++ {
		nprim := len(prims) / vpp
		for pi := 0; pi < nprim; pi++ {
			for k := 0; k < vpp; k++ {
				s := int(p.slotOf[pi*vpp+k]) + g*nu
				src := p.tfOut[r.tfComps*s : r.tfComps*(s+1)]
				col := 0
				for vi, ts := range r.tfSrc {
					bi := 0
					if sep {
						bi = vi
					}
					b := &tf.buffers[bi]
					if b.buf == nil {
						col += len(ts.rows)
						continue
					}
					for range ts.rows {
						o := b.offset + tf.written[bi]
						if o >= 0 && o+4 <= int64(len(b.buf.data)) && tf.written[bi]+4 <= c.tfAvail(b) {
							binary.LittleEndian.PutUint32(b.buf.data[o:], src[col])
						}
						tf.written[bi] += 4
						col++
					}
				}
			}
			tf.primitives++
			if q := c.st.queryTF; q != nil {
				q.result++
			}
		}
	}
	for i := range tf.buffers {
		if b := tf.buffers[i].buf; b != nil {
			b.maxIdx.reset()
		}
	}
}

// ---------------------------------------------------------------------------
// Fragment shading

type fragShader struct {
	r *drawRun
	m *sir.Machine
}

func (r *drawRun) newFragShader(worker int) raster.Shader {
	lp := r.lp
	lp.fsMu.Lock()
	for len(lp.fsM) <= worker {
		lp.fsM = append(lp.fsM, lp.fs.NewMachine())
	}
	m := lp.fsM[worker]
	lp.fsMu.Unlock()
	return &fragShader{r: r, m: m}
}

// Shade runs the fragment shader on a raster batch.
func (f *fragShader) Shade(b *raster.FragBatch) {
	r, m := f.r, f.m
	if r.abort.Load() {
		b.Kill = b.Covered
		return
	}
	n := b.N
	nq := n / 4
	if nq <= 0 {
		return
	}
	for i := range r.lp.fs.Inputs {
		in := &r.lp.fs.Inputs[i]
		switch in.Builtin {
		case sir.FragCoord:
			if len(in.Rows) >= 4 {
				x, y, z, w := m.InF(in.Rows[0]), m.InF(in.Rows[1]), m.InF(in.Rows[2]), m.InF(in.Rows[3])
				for l := 0; l < n; l++ {
					x[l] = float32(b.X[l]) + 0.5
					y[l] = float32(b.Y[l]) + 0.5
					z[l] = b.Z[l]
					w[l] = b.InvW[l]
				}
			}
		case sir.FrontFacing:
			if len(in.Rows) >= 1 {
				row := m.InI(in.Rows[0])
				for l := 0; l < n; l++ {
					row[l] = int32(b.Front >> uint(l) & 1)
				}
			}
		case sir.PointCoord:
			for k := 0; k < len(in.Rows) && k < 2; k++ {
				copy(m.InF(in.Rows[k])[:n], b.PointCoord[k][:n])
			}
		}
	}
	for _, vm := range r.fsVar {
		for k, rw := range vm.rows {
			src := b.Var[vm.off+k][:n]
			if vm.file == sir.FileI {
				row := m.InI(rw)
				for l := 0; l < n; l++ {
					row[l] = int32(math.Float32bits(src[l]))
				}
			} else {
				copy(m.InF(rw)[:n], src)
			}
		}
	}
	write, err := m.RunFragment(&r.fsEnv, nq, b.Covered)
	if err != nil {
		if errors.Is(err, sir.ErrBudget) {
			r.failed.CompareAndSwap(0, 1)
		} else {
			r.failErr.CompareAndSwap(nil, fmt.Sprint(err))
			r.failed.Store(2)
		}
		r.abort.Store(true)
		b.Kill = b.Covered
		return
	}
	b.Kill = b.Covered &^ write
	for i := range r.lp.fs.Outputs {
		o := &r.lp.fs.Outputs[i]
		switch o.Builtin {
		case sir.FragDepth:
			if len(o.Rows) > 0 {
				copy(b.Depth[:n], m.OutF(o.Rows[0])[:n])
			}
			continue
		case sir.FragColor:
			f.copyOut(b, 0, o, 0, n)
			continue
		case sir.FragData:
			// gl_FragData[i]: 4 rows per element
			for e := 0; e*4 < len(o.Rows) && e < raster.MaxDrawBuffers; e++ {
				f.copyOut(b, e, o, e*4, n)
			}
			continue
		}
		if o.Location < 0 {
			continue
		}
		comps := sirTypes[o.Type].comps
		if comps == 0 {
			comps = 4
		}
		for e := 0; e < max(o.Array, 1); e++ {
			db := o.Location + e
			if db >= raster.MaxDrawBuffers {
				break
			}
			f.copyOutN(b, db, o, e*comps, comps, n)
		}
	}
}

func (f *fragShader) copyOut(b *raster.FragBatch, db int, o *sir.IOVar, first, n int) {
	f.copyOutN(b, db, o, first, 4, n)
}

func (f *fragShader) copyOutN(b *raster.FragBatch, db int, o *sir.IOVar, first, comps, n int) {
	m := f.m
	for k := 0; k < 4; k++ {
		ri := first + k
		if k >= comps || ri >= len(o.Rows) {
			def := float32(0)
			if k == 3 {
				def = 1
			}
			for l := 0; l < n; l++ {
				b.Out[db][k][l] = def
				b.OutI[db][k][l] = int32(def)
			}
			continue
		}
		if o.File == sir.FileI {
			copy(b.OutI[db][k][:n], m.OutI(o.Rows[ri])[:n])
		} else {
			copy(b.Out[db][k][:n], m.OutF(o.Rows[ri])[:n])
		}
	}
}

// ---------------------------------------------------------------------------
// Raster state and framebuffers

// rasterState converts the GL state.
func (c *Context) rasterState() *raster.State {
	s := &c.st
	w, h := c.DrawingBufferSize()
	rs := raster.DefaultState(w, h)
	rs.Viewport = [4]int{int(s.viewport[0]), int(s.viewport[1]), int(s.viewport[2]), int(s.viewport[3])}
	rs.DepthNear, rs.DepthFar = s.depthRange[0], s.depthRange[1]
	rs.ScissorTest = s.scissorTest
	rs.Scissor = [4]int{int(s.scissor[0]), int(s.scissor[1]), int(s.scissor[2]), int(s.scissor[3])}
	rs.CullFace, rs.CullMode, rs.FrontFace = s.cullFace, s.cullFaceMode, s.frontFace
	rs.PolygonOffsetFill, rs.OffsetFactor, rs.OffsetUnits = s.polyOffsetFill, s.polyFactor, s.polyUnits
	rs.DepthTest, rs.DepthFunc, rs.DepthMask = s.depthTest, s.depthFunc, s.depthMask
	rs.StencilTest = s.stencilTest
	sf := func(f *stencilFace) raster.StencilFace {
		return raster.StencilFace{Func: f.fn, Ref: f.ref, ValueMask: f.valueMask, WriteMask: f.writeMask, Fail: f.fail, ZFail: f.zfail, ZPass: f.zpass}
	}
	rs.StencilFront, rs.StencilBack = sf(&s.stencil[0]), sf(&s.stencil[1])
	for i := range rs.Blend {
		rs.Blend[i] = raster.BlendState{Enable: s.blend, SrcRGB: s.blendSrcRGB, DstRGB: s.blendDstRGB, SrcAlpha: s.blendSrcA,
			DstAlpha: s.blendDstA, EqRGB: s.blendEqRGB, EqAlpha: s.blendEqA}
		rs.ColorMask[i] = s.colorMask
	}
	rs.BlendColor = s.blendColor
	rs.SampleAlphaToCoverage = s.sampleA2C
	rs.SampleCoverage = s.sampleCoverage
	rs.SampleCoverageValue = s.sampleCovValue
	rs.SampleCoverageInvert = s.sampleCovInvert
	return &rs
}

// rasterFB converts a framebuffer (nil: the drawing buffer).
func (c *Context) rasterFB(fb *Framebuffer) *raster.Framebuffer {
	if fb == nil {
		return c.defaultFB()
	}
	out := &raster.Framebuffer{}
	att := func(a *attachment) raster.Attachment {
		img := a.image()
		if img == nil {
			return raster.Attachment{}
		}
		return raster.Attachment{Img: img, Layer: int(a.layer)}
	}
	for i := 0; i < maxColorAttachments; i++ {
		out.Color[i] = att(&fb.att[i])
	}
	for i := range out.DrawBuffers {
		out.DrawBuffers[i] = -1
		if db := fb.drawBuffers[i]; db >= COLOR_ATTACHMENT0 && db < COLOR_ATTACHMENT0+maxColorAttachments {
			out.DrawBuffers[i] = int(db - COLOR_ATTACHMENT0)
		}
	}
	out.Depth = att(&fb.att[attDepth])
	out.Stencil = att(&fb.att[attStencil])
	if ds := att(&fb.att[attDS]); ds.Img != nil {
		out.Depth, out.Stencil = ds, ds
	}
	return out
}
