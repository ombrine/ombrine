package sir

import (
	"encoding/binary"
	"math"
)

// A straightforward per-lane reference interpreter of the IR (no
// optimisation, no masks), used to check the Machine differentially. It
// shares the scalar helpers of scalar.go, so it checks the optimiser,
// allocator, masks and kernels, not the scalar semantics (ops_test.go
// does that).

type refEnv struct {
	uniforms []uint32
	blocks   [][]byte
	tex      []Texture // fakeTex or nil
}

// fakeTex is a deterministic Texture depending only on coordinates, LOD
// and reference (not derivatives). It writes garbage into inactive lanes.
type fakeTex struct{ salt float32 }

func (f *fakeTex) value(kind TexKind, typ Type, k int, c [3]float32, ic [3]int32, lod, ref float32, ilod int32) (float32, int32) {
	sh := shapeOf(typ)
	switch kind {
	case TexSize:
		return 0, ilod + int32(k)*3 + 1
	case TexFetch:
		v := ic[0]*7 + ic[1]*3 + ic[2] + ilod*11 + int32(k)
		return float32(v) * 0.5, v
	}
	v := float32(c[0]*float32(k+1)) + float32(c[1]*0.5)
	v = v + float32(c[2]*0.25) + f.salt
	if kind == TexSampleLod || kind == TexSampleBias {
		v = v + lod
	}
	if sh.shadow {
		v = v - ref
	}
	if sh.integer {
		return 0, ftoiG(v)
	}
	return v, 0
}

func (f *fakeTex) Sample(q *TexQuery) {
	for i := 0; i < q.N; i++ {
		if q.Active&(1<<uint(i)) == 0 {
			for k := 0; k < 4; k++ {
				q.Out[k][i] = -999
				q.OutI[k][i] = -999
			}
			continue
		}
		c := [3]float32{q.Coord[0][i], q.Coord[1][i], q.Coord[2][i]}
		ic := [3]int32{q.ICoord[0][i], q.ICoord[1][i], q.ICoord[2][i]}
		for k := 0; k < 4; k++ {
			fv, iv := f.value(q.Kind, q.Type, k, c, ic, q.Lod[i], q.Ref[i], q.ILod[i])
			q.Out[k][i] = fv
			q.OutI[k][i] = iv
		}
	}
}

type refResult struct {
	regs      []uint32 // F regs then I regs (raw bits)
	discarded bool
	ok        bool // finished within the step cap
}

// refLane runs lane-independent programs (no derivatives) for one lane.
// in maps unified register ids (F r -> r, I r -> NumF+r) to raw values.
func refLane(p *Program, st *structure, env *refEnv, in map[int]uint32, maxSteps int) refResult {
	nf := p.NumF
	regs := make([]uint32, p.NumF+p.NumI)
	for k, v := range in {
		regs[k] = v
	}
	arrs := make([][]uint32, len(p.Arrays))
	for i, a := range p.Arrays {
		arrs[i] = make([]uint32, a.Len)
	}
	fid := func(r Reg) int { return int(r) }
	iid := func(r Reg) int { return nf + int(r) }
	rd := func(o opnd, r Reg) uint32 {
		switch o {
		case oF:
			return regs[fid(r)]
		case oI, oIopt:
			if r == NoReg {
				return 0
			}
			return regs[iid(r)]
		}
		return 0
	}
	wr := func(o opnd, r Reg, v uint32) {
		if o == oF {
			regs[fid(r)] = v
		} else {
			regs[iid(r)] = v
		}
	}
	blockWord := func(blk uint32, off int64) uint32 {
		if int(blk) >= len(env.blocks) {
			return 0
		}
		b := env.blocks[blk]
		if off < 0 || off+4 > int64(len(b)) {
			return 0
		}
		return binary.LittleEndian.Uint32(b[off:])
	}
	steps := 0
	for pc := 0; pc < len(p.Code); pc++ {
		steps++
		if steps > maxSteps {
			return refResult{ok: false}
		}
		x := &p.Code[pc]
		s := &opSigs[x.Op]
		switch x.Op {
		case Nop, EndIf, Loop:
		case If:
			if regs[iid(x.A)] == 0 {
				pc = int(st.match[pc]) // Else or EndIf; continue after it
			}
		case Else:
			pc = int(st.match[pc])
		case EndLoop:
			pc = int(st.match[pc]) // Loop; next is body start
		case Break:
			pc = int(st.match[st.match[pc]])
		case Continue:
			pc = int(st.match[pc])
		case Ret:
			return refResult{regs: regs, ok: true}
		case Discard:
			return refResult{regs: regs, ok: true, discarded: true}
		case FLoadU, ILoadU:
			wr(s.dst, x.Dst, env.uniforms[x.Imm])
		case FLoadUX, ILoadUX:
			wr(s.dst, x.Dst, env.uniforms[x.Imm+clampIdx(int32(rd(oI, x.A)), x.Imm2)])
		case FLoadB, ILoadB:
			off := int64(x.Imm2) + int64(int32(rd(oIopt, x.A)))
			wr(s.dst, x.Dst, blockWord(x.Imm, off))
		case FLoadA, ILoadA:
			a := arrs[x.Imm]
			wr(s.dst, x.Dst, a[clampIdx(int32(rd(oI, x.A)), uint32(len(a)))])
		case FStoreA, IStoreA:
			a := arrs[x.Imm]
			a[clampIdx(int32(rd(oI, x.A)), uint32(len(a)))] = rd(s.b, x.B)
		case Tex:
			refTex(p, &p.TexOps[x.Imm], env, regs)
		default:
			wr(s.dst, x.Dst, evalPure(x.Op, rd(s.a, x.A), rd(s.b, x.B), rd(s.c, x.C), x.Imm))
		}
	}
	return refResult{regs: regs, ok: true}
}

func refTex(p *Program, t *TexOp, env *refEnv, regs []uint32) {
	nf := p.NumF
	f := func(r Reg) float32 { return math.Float32frombits(regs[int(r)]) }
	ii := func(r Reg) int32 { return int32(regs[nf+int(r)]) }
	slot := t.Sampler
	if t.SampIdx != NoReg {
		slot += int(clampIdx(ii(t.SampIdx), uint32(t.SampCnt)))
	}
	typ := p.Samplers[t.Sampler].Type
	sh := shapeOf(typ)
	integer := sh.integer || t.Kind == TexSize
	var tx Texture
	if slot < len(env.tex) {
		tx = env.tex[slot]
	}
	var out [4]uint32
	if tx == nil {
		def := [4]int32{0, 0, 0, 1}
		if t.Kind == TexSize || t.Kind == TexFetch {
			def[3] = 0
		}
		for k := range out {
			if integer {
				out[k] = uint32(def[k])
			} else {
				out[k] = math.Float32bits(float32(def[k]))
			}
		}
	} else {
		ft := tx.(*fakeTex)
		var c [3]float32
		var ic [3]int32
		var lod, ref float32
		var ilod int32
		switch t.Kind {
		case TexSize:
			ilod = ii(t.Lod)
		case TexFetch:
			for k := 0; k < sh.dims; k++ {
				ic[k] = ii(t.Coord[k])
			}
			ilod = ii(t.Lod)
		default:
			w := float32(1)
			if t.Proj {
				w = f(t.Coord[len(t.Coord)-1])
			}
			for k := 0; k < sh.dims; k++ {
				c[k] = f(t.Coord[k])
				if t.Proj {
					c[k] = c[k] / w
				}
			}
			if sh.shadow {
				ref = f(t.Ref)
				if t.Proj {
					ref = ref / w
				}
			}
			if t.Kind == TexSampleLod || t.Kind == TexSampleBias {
				lod = f(t.Lod)
			}
		}
		for k := 0; k < 4; k++ {
			fv, iv := ft.value(t.Kind, typ, k, c, ic, lod, ref, ilod)
			if integer {
				out[k] = uint32(iv)
			} else {
				out[k] = math.Float32bits(fv)
			}
		}
	}
	for k := 0; k < 4; k++ {
		if t.Dst[k] == NoReg {
			continue
		}
		if t.DstF == FileF {
			regs[int(t.Dst[k])] = out[k]
		} else {
			regs[nf+int(t.Dst[k])] = out[k]
		}
	}
}
