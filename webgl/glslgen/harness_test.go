package glslgen

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"browser/webgl/glsl"
	"browser/webgl/sir"
)

// Differential harness: the original sir programs of a linked program and
// the sir programs of its emitted GLSL (compiled again by webgl/glsl) run
// on the sir interpreter with the same inputs, uniforms, blocks and
// textures; their outputs must agree bit for bit (NaNs of any payload are
// equal).

// recompileLimits are generous webgl/glsl limits: the emitted program
// declares the whole uniform storage in both stages, inlines helpers and
// adds loop counters, so it can exceed the page-facing limits that the
// original met.
func recompileLimits() glsl.Limits {
	return glsl.Limits{
		MaxVertexAttribs: 32, MaxVertexUniformVectors: 1 << 14, MaxFragmentUniformVectors: 1 << 14,
		MaxVaryingVectors: 64, MaxVertexOutputComponents: 512, MaxFragmentInputComponents: 512,
		MaxDrawBuffers: 8, MaxTextureImageUnits: 64, MaxVertexTextureImageUnits: 64, MaxCombinedTextureImageUnits: 128,
		MaxVertexUniformBlocks: 32, MaxFragmentUniformBlocks: 32, MaxCombinedUniformBlocks: 64, MaxUniformBufferBindings: 64,
		MaxUniformBlockSize:                       1 << 20,
		MaxTransformFeedbackInterleavedComponents: 512, MaxTransformFeedbackSeparateAttribs: 32,
		MaxTransformFeedbackSeparateComponents: 512,
		MaxSourceBytes:                         4 << 20, MaxIdentifierLength: 1024, MaxExpressionComplexity: 1024, MaxCallStackDepth: 64,
		MaxStatementDepth: 4096, MaxFunctionParameters: 64, MaxMacroTokens: 1 << 22, MaxMacroDepth: 64,
		MaxTokens: 1 << 22, MaxPrivateScalars: 1 << 17, MaxVariableScalars: 1 << 17, MaxInlinedInstructions: 1 << 20,
	}
}

var bigSir = &sir.Limits{MaxCode: 1 << 21, MaxRegs: 1 << 21, MaxNesting: 4096, MaxArrayScalars: 1 << 17, MaxMachineBytes: 1 << 30}

// recompile compiles and links the emitted text again (WebGL 2).
func recompile(p *Program, tfInterleaved bool) (*glsl.Linked, error) {
	o := &glsl.Options{WebGL2: true, Limits: recompileLimits()}
	vs := glsl.Compile(sir.Vertex, p.VS, o)
	if !vs.OK {
		return nil, fmt.Errorf("emitted vertex shader rejected:\n%s", vs.Log)
	}
	fs := glsl.Compile(sir.Fragment, p.FS, o)
	if !fs.OK {
		return nil, fmt.Errorf("emitted fragment shader rejected:\n%s", fs.Log)
	}
	var lo *glsl.LinkOptions
	if len(p.TFVaryings) > 0 {
		lo = &glsl.LinkOptions{TFVaryings: p.TFVaryings, TFInterleaved: tfInterleaved}
	}
	l := glsl.Link(vs, fs, lo)
	if !l.OK {
		return nil, fmt.Errorf("emitted program fails to link:\n%s", l.Log)
	}
	return l, nil
}

// fakeTex is a deterministic sir.Texture: every result is a function of
// the query (coordinates, LOD, gradients, offsets, kind), so any operand
// mix-up shows. Sizes: 16x8 (3D depth 4, 4 array layers), 4 levels.
type fakeTex struct{ salt float32 }

const fakeLevels = 4

func (f *fakeTex) dims(t sir.Type, lod int32) (w, h, d int32, ok bool) {
	if lod < 0 || lod >= fakeLevels {
		return 0, 0, 0, false
	}
	w, h = max(int32(1), int32(16)>>lod), max(int32(1), int32(8)>>lod)
	switch t {
	case sir.TSampler3D, sir.TISampler3D, sir.TUSampler3D:
		d = max(int32(1), int32(4)>>lod)
	case sir.TSampler2DArray, sir.TISampler2DArray, sir.TUSampler2DArray, sir.TSampler2DArrayShadow:
		d = 4
	case sir.TSamplerCube, sir.TISamplerCube, sir.TUSamplerCube, sir.TSamplerCubeShadow:
		h = w
	}
	return w, h, d, true
}

func isIntSampler(t sir.Type) bool {
	switch t {
	case sir.TISampler2D, sir.TISampler3D, sir.TISamplerCube, sir.TISampler2DArray,
		sir.TUSampler2D, sir.TUSampler3D, sir.TUSamplerCube, sir.TUSampler2DArray:
		return true
	}
	return false
}

func (f *fakeTex) Sample(q *sir.TexQuery) {
	intS := isIntSampler(q.Type)
	si := samplerInfo[q.Type]
	put := func(i int, v [4]float32) {
		if intS || q.Kind == sir.TexSize {
			for k := 0; k < 4; k++ {
				q.OutI[k][i] = int32(v[k])
			}
		} else {
			for k := 0; k < 4; k++ {
				q.Out[k][i] = v[k]
			}
		}
	}
	for i := 0; i < q.N; i++ {
		if q.Active&(1<<uint(i)) == 0 {
			continue
		}
		switch q.Kind {
		case sir.TexSize:
			w, h, d, ok := f.dims(q.Type, q.ILod[i])
			if !ok {
				put(i, [4]float32{})
				continue
			}
			put(i, [4]float32{float32(w), float32(h), float32(d), 0})
		case sir.TexFetch:
			lod := q.ILod[i]
			x, y, z := q.ICoord[0][i], q.ICoord[1][i], q.ICoord[2][i]
			if q.HasOff {
				x += q.Offset[0]
				y += q.Offset[1]
				if si.dims == 3 && !si.array {
					z += q.Offset[2]
				}
			}
			if si.dims == 2 {
				z = 0
			}
			w, h, d, ok := f.dims(q.Type, lod)
			if !ok || x < 0 || y < 0 || z < 0 || x >= w || y >= h || z >= max(d, 1) {
				put(i, [4]float32{})
				continue
			}
			b := float32(x*7+y*3+z*11+lod*13) + f.salt
			put(i, [4]float32{b, b + 1, -b, b * 2})
		default:
			var v [4]float32
			for k := 0; k < 3; k++ {
				c := q.Coord[k][i]
				v[k] = c*float32(k+1) + f.salt
				if k < si.grad && !q.Vertex && (q.Kind == sir.TexSample || q.Kind == sir.TexSampleBias || q.Kind == sir.TexSampleGrad) {
					v[3] += q.DPdx[k][i]*0.5 + q.DPdy[k][i]*0.25
				}
			}
			if q.Kind == sir.TexSampleLod || q.Kind == sir.TexSampleBias {
				v[3] += q.Lod[i] * 3
			}
			v[3] += float32(q.Kind) * 100
			if q.HasOff {
				for k := 0; k < si.offDim; k++ {
					v[k] += float32(q.Offset[k]) * 1000
				}
			}
			if si.shadow {
				r := float32(0)
				if q.Ref[i] <= v[0] {
					r = 1
				}
				v = [4]float32{r + v[3], 0, 0, 1}
			}
			if intS {
				for k := range v {
					if v[k] != v[k] || v[k] > 1e9 || v[k] < -1e9 {
						v[k] = 7
					}
				}
			}
			put(i, v)
		}
	}
}

var specialF = []float32{0, float32(math.Copysign(0, -1)), 1, -1, 0.5, 2, 3.75, -2.5, 1e30, -1e30,
	float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.NaN()), 100, 0.25, -0.75, 7, 1e-3, 0.49999997, 2.5, -0.5}
var specialI = []int32{0, 1, -1, 2, 3, 7, 31, 32, 33, -32, math.MaxInt32, math.MinInt32, 1000, -7, 65535, 16}

func randF(r *rand.Rand) float32 {
	if r.Intn(4) == 0 {
		return specialF[r.Intn(len(specialF))]
	}
	return float32(r.Intn(4001)-2000) / 256
}

func randI(r *rand.Rand) int32 {
	if r.Intn(3) == 0 {
		return specialI[r.Intn(len(specialI))]
	}
	return int32(r.Intn(41) - 20)
}

// diffEnv holds the shared inputs of one differential run.
type diffEnv struct {
	r      *rand.Rand
	words  []uint32          // original uniform storage
	blocks map[string][]byte // by Linked block name
	units  []sir.Texture
	inputs map[string][]uint32 // key -> per component * lanes
}

func newDiffEnv(l *glsl.Linked, seed int64, smallInts bool) *diffEnv {
	r := rand.New(rand.NewSource(seed))
	d := &diffEnv{r: r, words: make([]uint32, l.UniformWords), blocks: map[string][]byte{}, inputs: map[string][]uint32{}}
	for i := range d.words {
		if r.Intn(2) == 0 {
			d.words[i] = math.Float32bits(randF(r))
		} else if smallInts {
			d.words[i] = uint32(r.Intn(9) - 2)
		} else {
			d.words[i] = uint32(randI(r))
		}
	}
	// bool uniforms hold 0/1, int uniforms small values most of the time
	for _, u := range l.Uniforms {
		if u.Offset < 0 {
			continue
		}
		n := max(u.Size, 1)
		ti, ok := typeInfo[u.Type]
		for e := 0; e < n; e++ {
			if !ok {
				break
			}
			for c := 0; c < ti.comps(); c++ {
				w := u.Offset + e*u.Stride + c
				if w >= len(d.words) {
					continue
				}
				switch ti.base {
				case 'b':
					d.words[w] = uint32(r.Intn(2))
				case 'i', 'u':
					if r.Intn(4) != 0 {
						d.words[w] = uint32(r.Intn(7) - 1)
					}
				case 'f':
					d.words[w] = math.Float32bits(randF(r))
				}
			}
		}
	}
	for _, p := range []*sir.Program{l.VS, l.FS} {
		for _, s := range p.Samplers {
			if s.Word < len(d.words) {
				d.words[s.Word] = uint32(r.Intn(4))
			}
		}
	}
	for _, b := range l.Blocks {
		data := make([]byte, b.DataSize)
		for i := 0; i+4 <= len(data); i += 4 {
			var w uint32
			if r.Intn(2) == 0 {
				w = math.Float32bits(randF(r))
			} else {
				w = uint32(randI(r))
			}
			binary.LittleEndian.PutUint32(data[i:], w)
		}
		d.blocks[b.Name] = data
	}
	for k := 0; k < 4; k++ {
		d.units = append(d.units, &fakeTex{salt: float32(k)*0.125 + 0.5})
	}
	return d
}

// ioKey names an interface variable independently of the emitted names.
func ioKey(stage sir.Stage, input bool, v *sir.IOVar, emitted bool) string {
	if v.Builtin != sir.NotBuiltin {
		return "b" + strconv.Itoa(int(v.Builtin))
	}
	if emitted {
		for _, pre := range []string{"_in", "_v", "_o", "_t"} {
			if strings.HasPrefix(v.Name, pre) {
				return pre[1:] + ":" + v.Name[len(pre):]
			}
		}
		return "?" + v.Name
	}
	switch {
	case stage == sir.Vertex && input:
		return "in:" + strconv.Itoa(v.Location)
	case stage == sir.Fragment && !input:
		return "o:" + strconv.Itoa(max(v.Location, 0))
	}
	if v.Location < 0 {
		return "unlinked:" + v.Name
	}
	return "v:" + strconv.Itoa(v.Location)
}

func (d *diffEnv) inputRow(key string, comp int, file sir.File, n int, b sir.Builtin) []uint32 {
	k := key + "/" + strconv.Itoa(comp)
	if v, ok := d.inputs[k]; ok {
		return v
	}
	v := make([]uint32, n)
	for i := range v {
		switch {
		case strings.HasPrefix(key, "unlinked:"):
			v[i] = 0
		case b == sir.FrontFacing:
			v[i] = uint32(d.r.Intn(2))
		case b == sir.VertexID || b == sir.InstanceID:
			v[i] = uint32(d.r.Intn(100))
		case file == sir.FileF:
			v[i] = math.Float32bits(randF(d.r))
		default:
			v[i] = uint32(randI(d.r))
		}
	}
	d.inputs[k] = v
	return v
}

// stageRun is one stage's execution result.
type stageRun struct {
	e     *sir.Exec
	m     *sir.Machine
	write uint64
}

var errSkip = errors.New("skip")

func (d *diffEnv) run(p *sir.Program, env *sir.Env, emitted bool) (*stageRun, error) {
	e, err := sir.Prepare(p, bigSir)
	if err != nil {
		return nil, fmt.Errorf("prepare: %v", err)
	}
	m := e.NewMachine()
	n := 16
	for _, in := range e.Inputs {
		key := ioKey(p.Stage, true, &in, emitted)
		for c, row := range in.Rows {
			vals := d.inputRow(key, c, in.File, n, in.Builtin)
			if in.File == sir.FileF {
				dst := m.InF(row)
				for i := 0; i < n; i++ {
					dst[i] = math.Float32frombits(vals[i])
				}
			} else {
				dst := m.InI(row)
				for i := 0; i < n; i++ {
					dst[i] = int32(vals[i])
				}
			}
		}
	}
	env.Budget = sir.NewBudget(1<<26, 5*time.Second)
	sr := &stageRun{e: e, m: m}
	if p.Stage == sir.Vertex {
		err = m.RunVertex(env, n)
		sr.write = 1<<uint(n) - 1
	} else {
		sr.write, err = m.RunFragment(env, n/4, 1<<uint(n)-1)
	}
	if errors.Is(err, sir.ErrBudget) {
		return nil, errSkip
	}
	if err != nil {
		return nil, fmt.Errorf("run: %v", err)
	}
	return sr, nil
}

func (sr *stageRun) value(v *sir.IOVar, comp, lane int) uint32 {
	row := v.Rows[comp]
	if v.File == sir.FileF {
		return math.Float32bits(sr.m.OutF(row)[lane])
	}
	return uint32(sr.m.OutI(row)[lane])
}

// clampLike applies webgl/glsl's write clamp min(max(lo, x), hi) (GLSL
// min/max semantics) to float bits.
func clampLike(bits uint32, lo, hi float32) uint32 {
	x := math.Float32frombits(bits)
	if lo < x {
		lo = x
	}
	if hi < lo {
		lo = hi
	}
	return math.Float32bits(lo)
}

func sameBits(f sir.File, a, b uint32) bool {
	if a == b {
		return true
	}
	if f == sir.FileF {
		x, y := math.Float32frombits(a), math.Float32frombits(b)
		return x != x && y != y
	}
	return false
}

// diffStage runs one stage of the original and the emitted program and
// compares the outputs.
func diffStage(d *diffEnv, l1 *glsl.Linked, p *Program, l2 *glsl.Linked, stage sir.Stage) (*stageRun, *stageRun, error) {
	p1, p2 := l1.VS, l2.VS
	if stage == sir.Fragment {
		p1, p2 = l1.FS, l2.FS
	}
	env1 := &sir.Env{Uniforms: d.words}
	for _, b := range p1.Blocks {
		env1.Blocks = append(env1.Blocks, d.blocks[b.Name])
	}
	for _, s := range p1.Samplers {
		env1.Textures = append(env1.Textures, d.units[d.words[s.Word]%4])
	}
	words2 := make([]uint32, l2.UniformWords)
	for _, u := range l2.Uniforms {
		if u.Name == "_u[0]" || u.Name == "_u" {
			copy(words2[u.Offset:], d.words)
		}
	}
	env2 := &sir.Env{Uniforms: words2}
	for _, b := range p2.Blocks {
		k, err := strconv.Atoi(strings.TrimPrefix(b.Name, "_B"))
		if err != nil || k < 0 || k >= len(l1.Blocks) {
			return nil, nil, fmt.Errorf("emitted block %q", b.Name)
		}
		env2.Blocks = append(env2.Blocks, d.blocks[l1.Blocks[k].Name])
	}
	for _, s := range p2.Samplers {
		k, err := strconv.Atoi(strings.TrimPrefix(s.Name, "_s"))
		if err != nil || k < 0 || k >= len(p.Samplers) {
			return nil, nil, fmt.Errorf("emitted sampler %q", s.Name)
		}
		if p.Samplers[k].Type != s.Type {
			return nil, nil, fmt.Errorf("emitted sampler %q type %d want %d", s.Name, s.Type, p.Samplers[k].Type)
		}
		env2.Textures = append(env2.Textures, d.units[d.words[p.Samplers[k].Word]%4])
	}
	r1, err := d.run(p1, env1, false)
	if err != nil {
		return nil, nil, err
	}
	r2, err := d.run(p2, env2, true)
	if err != nil {
		return nil, nil, err
	}
	if stage == sir.Fragment && r1.write != r2.write {
		return nil, nil, fmt.Errorf("fragment write masks differ: %#x vs %#x", r1.write, r2.write)
	}
	// index the emitted outputs
	out2 := map[string]*sir.IOVar{}
	for i := range r2.e.Outputs {
		v := &r2.e.Outputs[i]
		out2[ioKey(stage, false, v, true)] = v
	}
	cmp := func(what string, v1, v2 *sir.IOVar, first int) error {
		for c := range v2.Rows {
			if first+c >= len(v1.Rows) {
				return fmt.Errorf("%s: emitted output has more components", what)
			}
			for lane := 0; lane < 16; lane++ {
				if r1.write&(1<<uint(lane)) == 0 {
					continue
				}
				a, b := r1.value(v1, first+c, lane), r2.value(v2, c, lane)
				switch v1.Builtin {
				case sir.PointSize:
					a = clampLike(a, 1, 1024) // webgl/glsl clamps writes of gl_PointSize
				case sir.FragDepth:
					a = clampLike(a, 0, 1)
				}
				if !sameBits(v1.File, a, b) {
					if v1.File == sir.FileF {
						return fmt.Errorf("%s component %d lane %d: original %v (%#x), emitted %v (%#x)", what, first+c, lane,
							math.Float32frombits(a), a, math.Float32frombits(b), b)
					}
					return fmt.Errorf("%s component %d lane %d: original %d, emitted %d", what, first+c, lane, int32(a), int32(b))
				}
			}
		}
		return nil
	}
	for i := range r1.e.Outputs {
		v1 := &r1.e.Outputs[i]
		switch {
		case v1.Builtin == sir.FragColor:
			for e := 0; e < DefaultDrawBuffers; e++ {
				v2 := out2["o:"+strconv.Itoa(e)]
				if v2 == nil {
					return nil, nil, fmt.Errorf("emitted program lacks output %d for gl_FragColor", e)
				}
				if err := cmp("gl_FragColor", v1, v2, 0); err != nil {
					return nil, nil, err
				}
			}
		case v1.Builtin == sir.FragData:
			for e := 0; e*4 < len(v1.Rows); e++ {
				v2 := out2["o:"+strconv.Itoa(e)]
				if v2 == nil {
					return nil, nil, fmt.Errorf("emitted program lacks output %d for gl_FragData", e)
				}
				if err := cmp("gl_FragData", v1, v2, e*4); err != nil {
					return nil, nil, err
				}
			}
		default:
			key := ioKey(stage, false, v1, false)
			if strings.HasPrefix(key, "unlinked:") {
				continue
			}
			v2 := out2[key]
			if v2 == nil {
				return nil, nil, fmt.Errorf("emitted program lacks output %s (%q)", key, v1.Name)
			}
			if len(v2.Rows) != len(v1.Rows) {
				return nil, nil, fmt.Errorf("output %q: %d vs %d components", v1.Name, len(v1.Rows), len(v2.Rows))
			}
			if err := cmp(v1.Name, v1, v2, 0); err != nil {
				return nil, nil, err
			}
		}
	}
	return r1, r2, nil
}

// diffProgram emits l1, recompiles and compares both stages and the
// transform feedback outputs over several input sets.
func diffProgram(l1 *glsl.Linked, opts *Options, tfInterleaved bool, seed int64, rounds int) (*Program, error) {
	p, err := Emit(l1, opts)
	if err != nil {
		return nil, fmt.Errorf("Emit: %w", err)
	}
	l2, err := recompile(p, tfInterleaved)
	if err != nil {
		return p, err
	}
	if len(l2.TF) != len(l1.TF) {
		return p, fmt.Errorf("transform feedback: %d varyings, want %d", len(l2.TF), len(l1.TF))
	}
	for round := 0; round < rounds; round++ {
		d := newDiffEnv(l1, seed+int64(round)*7919, round%2 == 1)
		for _, st := range []sir.Stage{sir.Vertex, sir.Fragment} {
			r1, r2, err := diffStage(d, l1, p, l2, st)
			if err == errSkip {
				continue
			}
			if err != nil {
				return p, fmt.Errorf("%s stage, round %d: %v", stageName(st), round, err)
			}
			if st != sir.Vertex {
				continue
			}
			for i := range l1.TF {
				t1, t2 := l1.TF[i], l2.TF[i]
				if t1.Count != t2.Count {
					return p, fmt.Errorf("TF %d: %d vs %d components", i, t1.Count, t2.Count)
				}
				o1, o2 := &l1.VS.Outputs[t1.Output], &l2.VS.Outputs[t2.Output]
				for c := 0; c < t1.Count; c++ {
					row1, ok1 := r1.e.OutputRow(o1.File, o1.Regs[t1.First+c])
					row2, ok2 := r2.e.OutputRow(o2.File, o2.Regs[t2.First+c])
					if !ok1 || !ok2 {
						return p, fmt.Errorf("TF %d: no output row", i)
					}
					for lane := 0; lane < 16; lane++ {
						var a, b uint32
						if o1.File == sir.FileF {
							a, b = math.Float32bits(r1.m.OutF(row1)[lane]), math.Float32bits(r2.m.OutF(row2)[lane])
						} else {
							a, b = uint32(r1.m.OutI(row1)[lane]), uint32(r2.m.OutI(row2)[lane])
						}
						if !sameBits(o1.File, a, b) {
							return p, fmt.Errorf("TF %d (%s) component %d lane %d: %#x vs %#x", i, t1.Name, c, lane, a, b)
						}
					}
				}
			}
		}
	}
	return p, nil
}

func stageName(s sir.Stage) string {
	if s == sir.Vertex {
		return "vertex"
	}
	return "fragment"
}

// numbered prefixes source lines with numbers (failure messages).
func numbered(src string) string {
	var b strings.Builder
	for i, l := range strings.Split(src, "\n") {
		fmt.Fprintf(&b, "%4d  %s\n", i+1, l)
	}
	return b.String()
}
