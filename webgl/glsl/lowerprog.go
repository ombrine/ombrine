package glsl

import (
	"strconv"

	"browser/webgl/sir"
)

// maxSirNesting is the back end's control nesting limit.
const maxSirNesting = 256

// lowerStage lowers one checked stage with the program layout.
func lowerStage(u *unit, lk *linkLayout) *sir.Program {
	lim := u.lim
	prog := &sir.Program{Version: u.version, Uniforms: lk.uniforms, UniformWords: lk.uwords, Blocks: lk.blocks}
	if u.stage == stFragment {
		prog.Stage = sir.Fragment
	}
	l := &lowerer{b: newBuilder(lim.MaxInlinedInstructions), u: u, prog: prog, lay: map[layoutKey]*tlayout{},
		stores: map[*variable]*varStore{}, link: lk}
	l.ctx = &inlineCtx{isMain: true}

	// Interface and uniform storage.
	vars := append([]*variable(nil), u.vars...)
	for _, name := range []string{"gl_Position", "gl_PointSize", "gl_VertexID", "gl_InstanceID", "gl_FragCoord",
		"gl_FrontFacing", "gl_PointCoord", "gl_FragColor", "gl_FragData", "gl_FragDepth", "gl_FragDepthEXT", "gl_DepthRange"} {
		if v := u.builtinVars[name]; v != nil {
			vars = append(vars, v)
		}
	}
	var fragCoord *varStore
	for _, v := range vars {
		switch v.storage {
		case sqUniform, sqBuiltinUniform:
			if v.active {
				l.uniformStore(v)
			}
		case sqVertexIn, sqVaryingIn:
			if !v.active && v.storage == sqVertexIn {
				continue
			}
			vs := l.localStore(v)
			interp := sir.Smooth
			if v.interp == interpFlat {
				interp = sir.Flat
			} else if v.centroid {
				interp = sir.Centroid
			}
			for _, f := range flattenIface(v) {
				loc := -1
				if v.storage == sqVertexIn {
					loc = lk.attribLoc[v.name]
				} else if s, ok := lk.varySlot[f.name]; ok {
					loc = s
				}
				prog.Inputs = append(prog.Inputs, l.ifaceVar(f, vs, loc, interp, sir.NotBuiltin))
			}
		case sqVaryingOut, sqFragOut:
			vs := l.localStore(v)
			interp := sir.Smooth
			if v.interp == interpFlat {
				interp = sir.Flat
			} else if v.centroid {
				interp = sir.Centroid
			}
			for _, f := range flattenIface(v) {
				loc := v.location
				if v.storage == sqVaryingOut {
					loc = -1
					if s, ok := lk.varySlot[f.name]; ok {
						loc = s
					}
				} else if loc < 0 {
					loc = 0
				}
				prog.Outputs = append(prog.Outputs, l.ifaceVar(f, vs, loc, interp, sir.NotBuiltin))
			}
		case sqBuiltinIn:
			need := v.active
			if v.builtin == sir.FragCoord && u.writesDepth {
				need = true
			}
			if !need {
				continue
			}
			vs := l.localStore(v)
			if v.builtin == sir.FragCoord {
				fragCoord = vs
			}
			prog.Inputs = append(prog.Inputs, l.ifaceVar(flatVar{name: v.name, t: v.t}, vs, -1, sir.Smooth, v.builtin))
		case sqBuiltinOut:
			need := v.active || v.builtin == sir.Position
			if !need {
				continue
			}
			vs := l.localStore(v)
			prog.Outputs = append(prog.Outputs, l.ifaceVar(flatVar{name: v.name, t: v.t}, vs, 0, sir.Smooth, v.builtin))
			if v.builtin == sir.FragDepth && v.written {
				prog.WritesFragDepth = true
			}
		}
	}

	// Prologue: outputs and globals.
	for _, v := range vars {
		switch v.storage {
		case sqVaryingOut, sqFragOut:
			l.zeroInit(v)
		case sqBuiltinOut:
			if l.stores[v] == nil {
				continue
			}
			switch v.builtin {
			case sir.PointSize:
				l.write(l.varRef(v), val{kF(1)})
			case sir.FragDepth:
				if fragCoord != nil {
					l.b.mov(sir.FileF, l.stores[v].regs[0].r, fragCoord.regs[2])
				}
			default:
				l.zeroInit(v)
			}
		}
	}
	for _, g := range u.globals {
		v := g.v
		if v.storage != sqGlobal && v.storage != sqConst {
			continue
		}
		if !v.active {
			continue
		}
		l.declare(g)
	}
	if u.main == nil || u.main.body == nil {
		panic(linkErr{"missing main"})
	}
	l.stmts(u.main.body.body, true)

	prog.Code = l.b.finish()
	prog.NumF, prog.NumI = l.b.nF, l.b.nI
	if l.b.maxNest > maxSirNesting {
		panic(linkErr{"control flow nested too deeply after inlining"})
	}
	if len(prog.Code) > lim.MaxInlinedInstructions {
		panic(tooBig{})
	}
	prog.UsesDiscard = u.usesDiscard && prog.Stage == sir.Fragment
	for _, in := range prog.Code {
		switch in.Op {
		case sir.FDdx, sir.FDdy, sir.FFwidth:
			prog.UsesDerivatives = true
		case sir.Discard:
			prog.UsesDiscard = true
		}
	}
	return prog
}

// ifaceVar builds a sir.Var for an interface leaf.
func (l *lowerer) ifaceVar(f flatVar, vs *varStore, loc int, interp sir.Interp, b sir.Builtin) sir.Var {
	lay := l.layout(f.t)
	sv := sir.Var{Name: f.name, Type: f.t.sirType(), Array: f.t.arr, Location: loc, Builtin: b, Interp: interp, File: fileOf(f.t.base)}
	for i := range lay.leaves {
		sv.Regs = append(sv.Regs, vs.regs[f.off+i].r)
	}
	return sv
}

// uniformStore sets up the storage of a default-block uniform or block.
func (l *lowerer) uniformStore(v *variable) *varStore {
	if vs := l.stores[v]; vs != nil {
		return vs
	}
	vs := &varStore{v: v, arr: [2]int{-1, -1}, sbase: -1}
	if v.block != nil {
		vs.kind = skBlock
		idx, ok := l.link.blockIdx[v.block.name]
		if !ok {
			panic(linkErr{"internal error: inactive uniform block referenced"})
		}
		vs.blk = idx
		if v.blockMem >= 0 {
			offs, _ := blockMemberOffsets(v.block)
			vs.member = true
			vs.boff = offs[v.blockMem]
			vs.rm = v.block.members[v.blockMem].rowMajor
		}
		l.stores[v] = vs
		return vs
	}
	vs.kind = skUniform
	off, ok := l.link.uoff[v.name]
	if !ok {
		panic(linkErr{"internal error: inactive uniform referenced: " + v.name})
	}
	lay := l.layout(v.t)
	vs.uoff = off
	vs.uwords = lay.nU
	if lay.nS > 0 {
		vs.sbase = len(l.prog.Samplers)
		vs.scnt = lay.nS
		names := samplerNames(v.name, v.t)
		for i, lf := range lay.leaves {
			if lf.s < 0 {
				continue
			}
			name := v.name
			if lf.s < len(names) {
				name = names[lf.s]
			}
			_ = i
			l.prog.Samplers = append(l.prog.Samplers, sir.Sampler{Name: name, Type: scalarOf(lf.base).sirType(), Word: off + lf.u})
		}
	}
	l.stores[v] = vs
	return vs
}

// samplerNames lists the GL names of the sampler leaves of a uniform.
func samplerNames(name string, t Type) []string {
	var out []string
	var walk func(name string, t Type)
	walk = func(name string, t Type) {
		n := 1
		if t.arr > 0 {
			n = t.arr
		}
		for i := 0; i < n; i++ {
			nm := name
			if t.arr > 0 {
				nm = name + "[" + strconv.Itoa(i) + "]"
			}
			if t.st != nil {
				for _, f := range t.st.fields {
					walk(nm+"."+f.name, f.t)
				}
			} else if t.base.isSampler() {
				out = append(out, nm)
			}
		}
	}
	walk(name, t)
	return out
}
