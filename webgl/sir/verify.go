package sir

import "fmt"

// Verify checks that p is structurally valid for the back end, under the
// default Limits:
//   - every opcode is known and its operands use the register files of its
//     signature, with register numbers < NumF / NumI (unused operand fields
//     are ignored; value-producing ops need a valid Dst);
//   - If/Else/EndIf and Loop/EndLoop are properly nested, Break/Continue
//     appear only inside loops, nesting depth is bounded;
//   - Discard, derivatives and TexSampleBias appear only in fragment
//     programs;
//   - immediate indices (uniform words, arrays, blocks, TexOps, unpack
//     components) are in range, TexOps are well formed for their sampler
//     type, Samplers/Arrays/interface variables are consistent.
//
// Verify never panics, whatever p contains. Prepare runs the same checks
// (with the caller's Limits).
func (p *Program) Verify() error {
	l := DefaultLimits()
	_, err := verify(p, &l)
	return err
}

// structure is the control-flow skeleton of a verified code sequence.
type structure struct {
	// match: If -> its Else (or EndIf when there is none); Else -> EndIf;
	// EndIf -> If; Loop -> EndLoop; EndLoop -> Loop; Break/Continue ->
	// innermost enclosing Loop; others -1.
	match []int32
	// encl: innermost enclosing construct opener (If or Loop index) of
	// each instruction, -1 at top level. For If/Loop themselves it is the
	// construct around them; Else/EndIf/EndLoop belong to their own
	// construct.
	encl     []int32
	maxDepth int
}

type verr struct {
	pc  int
	msg string
}

func (e *verr) Error() string {
	if e.pc < 0 {
		return "sir: invalid program: " + e.msg
	}
	return fmt.Sprintf("sir: invalid program: instruction %d: %s", e.pc, e.msg)
}

func bad(pc int, format string, args ...any) error {
	return &verr{pc: pc, msg: fmt.Sprintf(format, args...)}
}

// samplerShape describes a sampler type.
type samplerShape struct {
	dims    int  // coordinate components (2 or 3)
	grad    int  // gradient components
	shadow  bool // needs a reference
	cube    bool
	array   bool
	integer bool // int or uint results
	ok      bool
}

func shapeOf(t Type) samplerShape {
	switch t {
	case TSampler2D:
		return samplerShape{dims: 2, grad: 2, ok: true}
	case TISampler2D, TUSampler2D:
		return samplerShape{dims: 2, grad: 2, integer: true, ok: true}
	case TSampler3D:
		return samplerShape{dims: 3, grad: 3, ok: true}
	case TISampler3D, TUSampler3D:
		return samplerShape{dims: 3, grad: 3, integer: true, ok: true}
	case TSamplerCube:
		return samplerShape{dims: 3, grad: 3, cube: true, ok: true}
	case TISamplerCube, TUSamplerCube:
		return samplerShape{dims: 3, grad: 3, cube: true, integer: true, ok: true}
	case TSampler2DShadow:
		return samplerShape{dims: 2, grad: 2, shadow: true, ok: true}
	case TSamplerCubeShadow:
		return samplerShape{dims: 3, grad: 3, cube: true, shadow: true, ok: true}
	case TSampler2DArray:
		return samplerShape{dims: 3, grad: 2, array: true, ok: true}
	case TISampler2DArray, TUSampler2DArray:
		return samplerShape{dims: 3, grad: 2, array: true, integer: true, ok: true}
	case TSampler2DArrayShadow:
		return samplerShape{dims: 3, grad: 2, array: true, shadow: true, ok: true}
	}
	return samplerShape{}
}

func verify(p *Program, l *Limits) (*structure, error) {
	if p == nil {
		return nil, bad(-1, "nil program")
	}
	if p.Stage != Vertex && p.Stage != Fragment {
		return nil, bad(-1, "bad stage %d", p.Stage)
	}
	if len(p.Code) > l.MaxCode {
		return nil, bad(-1, "%d instructions exceed the limit %d", len(p.Code), l.MaxCode)
	}
	if p.NumF < 0 || p.NumI < 0 || p.NumF > l.MaxRegs || p.NumI > l.MaxRegs {
		return nil, bad(-1, "register counts F=%d I=%d out of range (limit %d)", p.NumF, p.NumI, l.MaxRegs)
	}
	if p.UniformWords < 0 || p.UniformWords > l.MaxUniformWords {
		return nil, bad(-1, "UniformWords %d out of range (limit %d)", p.UniformWords, l.MaxUniformWords)
	}
	if len(p.TexOps) > l.MaxTexOps {
		return nil, bad(-1, "%d TexOps exceed the limit %d", len(p.TexOps), l.MaxTexOps)
	}
	total := 0
	for i, a := range p.Arrays {
		if a.File > FileI || a.Len < 1 || a.Len > l.MaxArrayScalars {
			return nil, bad(-1, "array %d: bad file or length %d", i, a.Len)
		}
		total += a.Len
		if total > l.MaxArrayScalars {
			return nil, bad(-1, "arrays hold more than %d scalars", l.MaxArrayScalars)
		}
	}
	for i, s := range p.Samplers {
		if !shapeOf(s.Type).ok {
			return nil, bad(-1, "sampler %d: type %d is not a sampler type", i, s.Type)
		}
		if s.Word < 0 || s.Word >= p.UniformWords {
			return nil, bad(-1, "sampler %d: word %d outside uniform storage", i, s.Word)
		}
	}
	regOK := func(f File, r Reg) bool {
		if f == FileF {
			return int64(r) < int64(p.NumF)
		}
		return int64(r) < int64(p.NumI)
	}
	// Interface.
	if err := verifyVars(p, p.Inputs, true, regOK); err != nil {
		return nil, err
	}
	if err := verifyVars(p, p.Outputs, false, regOK); err != nil {
		return nil, err
	}
	for i := range p.TexOps {
		if err := verifyTexOp(p, i, regOK); err != nil {
			return nil, err
		}
	}

	n := len(p.Code)
	st := &structure{match: make([]int32, n), encl: make([]int32, n)}
	type open struct {
		pc       int
		isLoop   bool
		seenElse bool
	}
	var stack []open
	innerLoop := func() int {
		for k := len(stack) - 1; k >= 0; k-- {
			if stack[k].isLoop {
				return stack[k].pc
			}
		}
		return -1
	}
	for pc := 0; pc < n; pc++ {
		in := &p.Code[pc]
		st.match[pc] = -1
		if len(stack) > 0 {
			st.encl[pc] = int32(stack[len(stack)-1].pc)
		} else {
			st.encl[pc] = -1
		}
		if in.Op >= NumOps || opSigs[in.Op].name == "" {
			return nil, bad(pc, "unknown opcode %d", in.Op)
		}
		sg := &opSigs[in.Op]
		if sg.fragOnly && p.Stage != Fragment {
			return nil, bad(pc, "%s outside a fragment program", sg.name)
		}
		if sg.dst != oN && !regOK(fileOf(sg.dst), in.Dst) {
			return nil, bad(pc, "%s: bad destination register %d", sg.name, in.Dst)
		}
		for k, o := range sg.operands() {
			r := [3]Reg{in.A, in.B, in.C}[k]
			switch o {
			case oF, oI:
				if !regOK(fileOf(o), r) {
					return nil, bad(pc, "%s: bad operand %c register %d", sg.name, 'A'+k, r)
				}
			case oIopt:
				if r != NoReg && !regOK(FileI, r) {
					return nil, bad(pc, "%s: bad operand %c register %d", sg.name, 'A'+k, r)
				}
			}
		}
		switch sg.imm {
		case immComp:
			if in.Imm > 1 {
				return nil, bad(pc, "%s: component %d", sg.name, in.Imm)
			}
		case immArrayF, immArrayI:
			want := FileF
			if sg.imm == immArrayI {
				want = FileI
			}
			if int64(in.Imm) >= int64(len(p.Arrays)) || p.Arrays[in.Imm].File != want {
				return nil, bad(pc, "%s: bad array %d", sg.name, in.Imm)
			}
		case immUWord:
			if int64(in.Imm) >= int64(p.UniformWords) {
				return nil, bad(pc, "%s: uniform word %d outside storage", sg.name, in.Imm)
			}
		case immUWordX:
			if in.Imm2 < 1 || int64(in.Imm)+int64(in.Imm2) > int64(p.UniformWords) {
				return nil, bad(pc, "%s: uniform range %d+%d outside storage", sg.name, in.Imm, in.Imm2)
			}
		case immBlock:
			if int64(in.Imm) >= int64(len(p.Blocks)) {
				return nil, bad(pc, "%s: bad block %d", sg.name, in.Imm)
			}
		case immTexOp:
			if int64(in.Imm) >= int64(len(p.TexOps)) {
				return nil, bad(pc, "Tex: bad TexOp %d", in.Imm)
			}
			if p.Stage != Fragment && p.TexOps[in.Imm].Kind == TexSampleBias {
				return nil, bad(pc, "Tex: bias outside a fragment program")
			}
		}
		switch in.Op {
		case If, Loop:
			if len(stack) >= l.MaxNesting {
				return nil, bad(pc, "nesting deeper than %d", l.MaxNesting)
			}
			stack = append(stack, open{pc: pc, isLoop: in.Op == Loop})
			if len(stack) > st.maxDepth {
				st.maxDepth = len(stack)
			}
		case Else:
			if len(stack) == 0 || stack[len(stack)-1].isLoop || stack[len(stack)-1].seenElse {
				return nil, bad(pc, "Else without If")
			}
			top := &stack[len(stack)-1]
			top.seenElse = true
			st.match[top.pc] = int32(pc)
		case EndIf:
			if len(stack) == 0 || stack[len(stack)-1].isLoop {
				return nil, bad(pc, "EndIf without If")
			}
			top := stack[len(stack)-1]
			if top.seenElse {
				st.match[st.match[top.pc]] = int32(pc)
			} else {
				st.match[top.pc] = int32(pc)
			}
			st.match[pc] = int32(top.pc)
			stack = stack[:len(stack)-1]
		case EndLoop:
			if len(stack) == 0 || !stack[len(stack)-1].isLoop {
				return nil, bad(pc, "EndLoop without Loop")
			}
			top := stack[len(stack)-1]
			st.match[top.pc] = int32(pc)
			st.match[pc] = int32(top.pc)
			stack = stack[:len(stack)-1]
		case Break, Continue:
			lp := innerLoop()
			if lp < 0 {
				return nil, bad(pc, "%s outside a loop", sg.name)
			}
			st.match[pc] = int32(lp)
		}
	}
	if len(stack) > 0 {
		return nil, bad(stack[len(stack)-1].pc, "construct not closed")
	}
	return st, nil
}

func verifyVars(p *Program, vars []Var, input bool, regOK func(File, Reg) bool) error {
	what := "output"
	if input {
		what = "input"
	}
	var seen [2]map[Reg]bool
	for i := range vars {
		v := &vars[i]
		if v.File > FileI {
			return bad(-1, "%s %d (%q): bad file", what, i, v.Name)
		}
		if !builtinOK(p.Stage, input, v.Builtin) {
			return bad(-1, "%s %d (%q): builtin %d not allowed here", what, i, v.Name, v.Builtin)
		}
		for _, r := range v.Regs {
			if !regOK(v.File, r) {
				return bad(-1, "%s %d (%q): bad register %d", what, i, v.Name, r)
			}
			if input {
				if seen[v.File] == nil {
					seen[v.File] = map[Reg]bool{}
				}
				if seen[v.File][r] {
					return bad(-1, "%s %d (%q): register %d used twice by inputs", what, i, v.Name, r)
				}
				seen[v.File][r] = true
			}
		}
	}
	return nil
}

func builtinOK(s Stage, input bool, b Builtin) bool {
	if b == NotBuiltin {
		return true
	}
	switch {
	case s == Vertex && input:
		return b == VertexID || b == InstanceID
	case s == Vertex && !input:
		return b == Position || b == PointSize
	case s == Fragment && input:
		return b == FragCoord || b == FrontFacing || b == PointCoord
	default:
		return b == FragColor || b == FragData || b == FragDepth
	}
}

func verifyTexOp(p *Program, i int, regOK func(File, Reg) bool) error {
	t := &p.TexOps[i]
	if t.Kind > TexSize {
		return bad(-1, "TexOp %d: bad kind %d", i, t.Kind)
	}
	if t.Sampler < 0 || t.Sampler >= len(p.Samplers) {
		return bad(-1, "TexOp %d: bad sampler slot %d", i, t.Sampler)
	}
	typ := p.Samplers[t.Sampler].Type
	sh := shapeOf(typ)
	if t.SampIdx != NoReg {
		if !regOK(FileI, t.SampIdx) {
			return bad(-1, "TexOp %d: bad sampler index register", i)
		}
		if t.SampCnt < 1 || t.SampCnt > len(p.Samplers)-t.Sampler {
			return bad(-1, "TexOp %d: bad sampler count %d", i, t.SampCnt)
		}
		for k := t.Sampler; k < t.Sampler+t.SampCnt; k++ {
			if p.Samplers[k].Type != typ {
				return bad(-1, "TexOp %d: sampler array of mixed types", i)
			}
		}
	}
	regs := func(name string, f File, rs []Reg, want int) error {
		if want >= 0 && len(rs) != want {
			return bad(-1, "TexOp %d: %s has %d registers, want %d", i, name, len(rs), want)
		}
		for _, r := range rs {
			if !regOK(f, r) {
				return bad(-1, "TexOp %d: bad %s register %d", i, name, r)
			}
		}
		return nil
	}
	one := func(name string, f File, r Reg) error {
		if !regOK(f, r) {
			return bad(-1, "TexOp %d: missing or bad %s register", i, name)
		}
		return nil
	}
	switch t.Kind {
	case TexSize:
		if err := one("Lod", FileI, t.Lod); err != nil {
			return err
		}
	case TexFetch:
		if sh.cube || sh.shadow || t.Proj {
			return bad(-1, "TexOp %d: texelFetch on this sampler", i)
		}
		if err := regs("Coord", FileI, t.Coord, sh.dims); err != nil {
			return err
		}
		if err := one("Lod", FileI, t.Lod); err != nil {
			return err
		}
	default:
		want := sh.dims
		if t.Proj {
			want++
		}
		if err := regs("Coord", FileF, t.Coord, want); err != nil {
			return err
		}
		if sh.shadow {
			if err := one("Ref", FileF, t.Ref); err != nil {
				return err
			}
		}
		switch t.Kind {
		case TexSampleBias, TexSampleLod:
			if err := one("Lod", FileF, t.Lod); err != nil {
				return err
			}
		case TexSampleGrad:
			if len(t.DPdx) != len(t.DPdy) || len(t.DPdx) < 1 || len(t.DPdx) > 3 {
				return bad(-1, "TexOp %d: bad gradients", i)
			}
			if err := regs("DPdx", FileF, t.DPdx, -1); err != nil {
				return err
			}
			if err := regs("DPdy", FileF, t.DPdy, -1); err != nil {
				return err
			}
		}
	}
	wantF := FileF
	if sh.integer || t.Kind == TexSize {
		wantF = FileI
	}
	if t.DstF != wantF {
		return bad(-1, "TexOp %d: destination file %d, want %d", i, t.DstF, wantF)
	}
	for _, r := range t.Dst {
		if r != NoReg && !regOK(wantF, r) {
			return bad(-1, "TexOp %d: bad destination register %d", i, r)
		}
	}
	return nil
}
