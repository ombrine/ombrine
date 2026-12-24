package wasm

import (
	"math"
	"math/bits"
)

// The interpreter runs the register IR produced by translate.go. A frame is
// a window of Store.stack starting at fp: parameters, locals, then operand
// slots. Reference-typed slots live at the same indices in Store.refs,
// which only functions that use references touch. WebAssembly-to-
// WebAssembly calls never recurse on the Go stack: the caller's state is
// pushed on Store.frames and the loop continues in the callee. Only host
// functions that call back into WebAssembly recurse (bounded by
// Config.MaxHostDepth).

type frame struct {
	cf   *compiledFunc
	inst *Instance
	pc   int
	fp   int
}

func b2u(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func memOf(inst *Instance) []byte {
	if inst.mem != nil {
		return inst.mem.data
	}
	return nil
}

func (s *Store) poll() error {
	if s.cfg.Poll != nil {
		if err := s.runHook(s.cfg.Poll); err != nil {
			s.pollAborted = true
			return err
		}
	}
	return nil
}

// enter prepares the frame of cf at fp: grows the stack if needed and
// zeroes the declared locals.
func (s *Store) enter(cf *compiledFunc, fp int) error {
	need := fp + cf.frameSize
	if need > len(s.stack) {
		if need > s.cfg.MaxStackSlots {
			return ErrStackOverflow
		}
		n := 2 * len(s.stack)
		if n < need {
			n = need
		}
		if n < 1024 {
			n = 1024
		}
		if n > s.cfg.MaxStackSlots {
			n = s.cfg.MaxStackSlots
		}
		ns := make([]uint64, n)
		copy(ns, s.stack)
		s.stack = ns
	}
	clear(s.stack[fp+cf.numParams : fp+cf.numLocals])
	if cf.usesRefs {
		s.ensureRefs(need)
		clear(s.refs[fp+cf.numParams : need])
	}
	if cf.usesV128 {
		s.ensureHi(need)
		clear(s.hi[fp+cf.numParams : fp+cf.numLocals])
	}
	return nil
}

// bulkPoll charges a bulk instruction (memory/table fill, copy, init,
// grow) to the poll budget: one unit plus one per 64 KiB or 4096 entries of
// work, so that loops or straight-line runs of large bulk operations still
// reach Poll.
func (s *Store) bulkPoll(fc *fastCtx, inst *Instance, units uint64) error {
	fc.budget -= 1 + int(min(units, 1<<30))
	if fc.budget <= 0 {
		fc.budget = s.cfg.PollInterval
		return s.pollAt(inst)
	}
	return nil
}

// pollAt polls while code of inst runs; an abort leaves inst trapped
// (TrapInterrupted).
func (s *Store) pollAt(inst *Instance) error {
	err := s.poll()
	if err != nil && inst != nil {
		inst.interrupted = true
	}
	return err
}

// MarkInterrupted tells the Store that the agent was interrupted while a
// host function ran (the JS VM's stop-script or time limit fired inside
// an import): the Wasm calls being unwound then leave their instances
// trapped, as a Poll abort does.
func (s *Store) MarkInterrupted() { s.pollAborted = true }

func (s *Store) ensureRefs(need int) {
	if need > s.refsHW {
		s.refsHW = need
	}
	if need > len(s.refs) {
		n := 2 * len(s.refs)
		if n < need {
			n = need
		}
		if n < 256 {
			n = 256
		}
		if n > len(s.stack) {
			n = len(s.stack)
		}
		if n < need {
			n = need
		}
		nr := make([]any, n)
		copy(nr, s.refs)
		s.refs = nr
	}
}

// ensureHi sizes the v128 high-half slots (parallel to stack) for a frame
// ending at need.
func (s *Store) ensureHi(need int) {
	if need > len(s.hi) {
		n := max(2*len(s.hi), need, 256)
		n = min(n, max(len(s.stack), need))
		nh := make([]uint64, n)
		copy(nh, s.hi)
		s.hi = nh
	}
}

// callHost calls host function f with its arguments at slots base...
// and stores its results there.
func (s *Store) callHost(f *Func, base int) error {
	t := f.typ
	var argBuf [8]Value
	args := argBuf[:0]
	if len(t.Params) > len(argBuf) {
		args = make([]Value, 0, len(t.Params))
	}
	for i, p := range t.Params {
		switch {
		case p.IsRef():
			args = append(args, Value{Type: p, Ref: exportRef(s.refs[base+i])})
		case p == V128:
			args = append(args, Value{Type: p, Bits: s.stack[base+i], Hi: s.hi[base+i]})
		default:
			args = append(args, Value{Type: p, Bits: s.stack[base+i]})
		}
	}
	if s.hostDepth >= s.cfg.MaxHostDepth {
		return ErrStackOverflow
	}
	s.hostDepth++
	res, err := f.host(args)
	s.hostDepth--
	if err != nil {
		return err
	}
	if len(res) != len(t.Results) {
		return errHostResults
	}
	for i, rt := range t.Results {
		v := res[i]
		if !sameValType(v.Type, rt) {
			return errHostResults
		}
		switch {
		case rt.IsRef():
			r, err := s.importRef(rt, v.Ref, f.def.results[i].def)
			if err != nil {
				return errHostResults
			}
			s.ensureRefs(base + i + 1)
			s.refs[base+i] = r
		case rt == V128:
			s.ensureHi(base + i + 1)
			s.stack[base+i] = v.Bits
			s.hi[base+i] = v.Hi
		default:
			s.stack[base+i] = normBits(rt, v.Bits)
		}
	}
	return nil
}

// Call calls f with the given arguments and returns its results. It may
// be called recursively from host functions. An exception thrown and not
// caught by the WebAssembly code is returned as an *Exception error.
func (f *Func) Call(args ...Value) (results []Value, err error) {
	s := f.store
	t := f.typ
	if s.hooks > 0 {
		return nil, errHookReentry
	}
	if len(args) != len(t.Params) {
		return nil, errArgCount
	}
	var argRefs [8]any
	refs := argRefs[:0]
	for i, p := range t.Params {
		if !sameValType(args[i].Type, p) {
			return nil, errArgType
		}
		var r any
		if p.IsRef() {
			var err error
			if r, err = s.importRef(p, args[i].Ref, f.def.params[i].def); err != nil {
				return nil, err
			}
		}
		refs = append(refs, r)
	}
	if f.host != nil {
		if s.hostDepth >= s.cfg.MaxHostDepth {
			return nil, ErrStackOverflow
		}
		depth := s.hostDepth
		s.hostDepth++
		defer func() {
			s.hostDepth = depth
			if depth == 0 {
				s.pollAborted = false
				if s.releasePending {
					s.Release()
				}
			}
		}()
		return f.host(args)
	}
	if s.hostDepth >= s.cfg.MaxHostDepth {
		return nil, ErrStackOverflow
	}
	if f.inst != nil && f.inst.interrupted {
		return nil, newTrap(TrapInterrupted)
	}
	base, nframes, depth := s.sp, len(s.frames), s.hostDepth
	s.hostDepth++
	defer func() {
		// Restore rather than decrement: a panic in a nested host call
		// skips callHost's own decrement.
		s.hostDepth = depth
		if r := recover(); r != nil {
			reportBug("call", r)
			results, err = nil, &ErrInternal{Panic: r}
		}
		// A Poll abort stops code in the middle of its work: the
		// instances on the aborted stack are left in a defined trapped
		// state instead of being re-entered half-updated.
		if s.pollAborted && err != nil {
			f.inst.interrupted = true
			for _, fr := range s.frames[nframes:] {
				if fr.inst != nil {
					fr.inst.interrupted = true
				}
			}
		}
		if depth == 0 {
			s.pollAborted = false
		}
		// Drop the references of this call's frames on every exit path
		// (a trap leaves them behind, pinning instances and JS objects).
		if s.refsHW > base {
			clear(s.refs[base:min(s.refsHW, len(s.refs))])
			s.refsHW = base
		}
		s.sp = base
		if len(s.frames) > nframes {
			clear(s.frames[nframes:])
		}
		s.frames = s.frames[:nframes]
		if depth == 0 && s.releasePending {
			s.Release()
		}
	}()
	cf := f.cf
	if cf == nil {
		if cf, err = f.compile(); err != nil {
			return nil, err
		}
	}
	if err := s.enter(cf, base); err != nil {
		return nil, err
	}
	for i, p := range t.Params {
		switch {
		case p.IsRef():
			s.refs[base+i] = refs[i]
		case p == V128:
			s.stack[base+i] = args[i].Bits
			s.hi[base+i] = args[i].Hi
		default:
			s.stack[base+i] = normBits(p, args[i].Bits)
		}
	}
	if err := s.run(f, cf, base); err != nil {
		return nil, err
	}
	results = make([]Value, len(t.Results))
	for i, rt := range t.Results {
		switch {
		case rt.IsRef():
			results[i] = Value{Type: rt, Ref: exportRef(s.refs[base+i])}
			s.refs[base+i] = nil
		case rt == V128:
			results[i] = Value{Type: rt, Bits: s.stack[base+i], Hi: s.hi[base+i]}
		default:
			results[i] = Value{Type: rt, Bits: s.stack[base+i]}
		}
	}
	return results, nil
}

// compile returns f's translated code, translating it on first use.
func (f *Func) compile() (*compiledFunc, error) {
	cf, err := f.inst.module.compile(f.idx)
	if err != nil {
		return nil, err
	}
	f.cf = cf
	return cf, nil
}

// fast runs the simple instructions of a frame starting at pc. It returns
// at the first instruction it does not handle (pc pointing at it), after a
// taken back-edge that exhausted the poll budget (pc = branch target,
// budget <= 0), or on a trap. Keeping it separate from run, with few live
// values, lets the compiler keep code, pc and the frame in registers.
// fastCtx holds the rarely used state of fast, kept out of registers.
type fastCtx struct {
	budget  int
	globals []*Global
	brTable []uint32
	h       []uint64 // v128 high halves of the frame (nil if it has none)
	err     error    // trap raised by fast

	// Calls and returns between functions of one instance that use no
	// reference or v128 slots run in fast too (others go to run): fast
	// then switches cf and fp, and run picks the new frame up from here.
	s    *Store
	inst *Instance
	cf   *compiledFunc
	fp   int
	base int // len(s.frames) when run started (frames below are not run's)
}

func (fc *fastCtx) trap(pc int, c TrapCode) int {
	fc.err = trap(c)
	return pc
}

func fast(fc *fastCtx, code []instr, pc int, r []uint64, mem []byte) int {
	for {
		in := &code[pc]
		pc++
		switch in.op {
		case opNop:
		case opMov:
			r[in.a] = r[in.b]
		case opConst32:
			r[in.a] = uint64(in.b)
		case opConst64:
			r[in.a] = uint64(in.b) | uint64(in.c)<<32
		case opJmp:
			if int(in.c) < pc {
				if fc.budget--; fc.budget <= 0 {
					return int(in.c)
				}
			}
			pc = int(in.c)
		case opBrz:
			if uint32(r[in.a]) == 0 {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrnz:
			if uint32(r[in.a]) != 0 {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrTable:
			i := uint32(r[in.a])
			if i > in.c {
				i = in.c
			}
			t := int(fc.brTable[int(in.b)+int(i)])
			if t < pc {
				if fc.budget--; fc.budget <= 0 {
					return t
				}
			}
			pc = t
		case opSelect:
			if uint32(r[in.c]) == 0 {
				r[in.a] = r[in.b]
			}
		case opGlobalGet:
			r[in.a] = fc.globals[in.b].bits
		case opGlobalSet:
			fc.globals[in.b].bits = r[in.a]
		case opLoad32:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)
		case opLoad64:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+8 : ea+8]
			r[in.a] = uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 | uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
		case opLoad8S32:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(uint32(int32(int8(mem[ea]))))
		case opLoad8S64:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(int64(int8(mem[ea])))
		case opLoad8U:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(mem[ea])
		case opLoad16S32:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(uint32(int32(int16(uint16(b[0]) | uint16(b[1])<<8))))
		case opLoad16S64:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(int64(int16(uint16(b[0]) | uint16(b[1])<<8)))
		case opLoad16U:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(uint16(b[0]) | uint16(b[1])<<8)
		case opLoad32S64:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64(int64(int32(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)))
		case opStore8:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			mem[ea] = byte(r[in.a])
		case opStore16:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+2:ea+2], r[in.a]
			b[0], b[1] = byte(v), byte(v>>8)
		case opStore32:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+4:ea+4], r[in.a]
			b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
		case opStore64:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+8:ea+8], r[in.a]
			b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24), byte(v>>32), byte(v>>40), byte(v>>48), byte(v>>56)

		case opMemorySize:
			if in.b != 0 {
				return pc - 1 // shared memory: run reads the buffer's length
			}
			r[in.a] = uint64(len(mem) / PageSize)
		case opI32Eqz:
			x := uint32(r[in.b])
			r[in.a] = b2u(x == 0)
		case opI32Eq:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(x == y)
		case opI32EqImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(x == y)
		case opI32Ne:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(x != y)
		case opI32NeImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(x != y)
		case opI32LtS:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(int32(x) < int32(y))
		case opI32LtSImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(int32(x) < int32(y))
		case opI32LtU:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(x < y)
		case opI32LtUImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(x < y)
		case opI32GtS:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(int32(x) > int32(y))
		case opI32GtSImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(int32(x) > int32(y))
		case opI32GtU:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(x > y)
		case opI32GtUImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(x > y)
		case opI32LeS:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(int32(x) <= int32(y))
		case opI32LeSImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(int32(x) <= int32(y))
		case opI32LeU:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(x <= y)
		case opI32LeUImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(x <= y)
		case opI32GeS:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(int32(x) >= int32(y))
		case opI32GeSImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(int32(x) >= int32(y))
		case opI32GeU:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = b2u(x >= y)
		case opI32GeUImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = b2u(x >= y)
		case opI64Eq:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(x == y)
		case opI64EqImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(x == y)
		case opI64Ne:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(x != y)
		case opI64NeImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(x != y)
		case opI64LtS:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(int64(x) < int64(y))
		case opI64LtSImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(int64(x) < int64(y))
		case opI64LtU:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(x < y)
		case opI64LtUImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(x < y)
		case opI64GtS:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(int64(x) > int64(y))
		case opI64GtSImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(int64(x) > int64(y))
		case opI64GtU:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(x > y)
		case opI64GtUImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(x > y)
		case opI64LeS:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(int64(x) <= int64(y))
		case opI64LeSImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(int64(x) <= int64(y))
		case opI64LeU:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(x <= y)
		case opI64LeUImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(x <= y)
		case opI64GeS:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(int64(x) >= int64(y))
		case opI64GeSImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(int64(x) >= int64(y))
		case opI64GeU:
			x, y := r[in.b], r[in.c]
			r[in.a] = b2u(x >= y)
		case opI64GeUImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = b2u(x >= y)
		case opI64Eqz:
			x := r[in.b]
			r[in.a] = b2u(x == 0)
		case opF32Eq:
			x, y := math.Float32frombits(uint32(r[in.b])), math.Float32frombits(uint32(r[in.c]))
			r[in.a] = b2u(x == y)
		case opF32Ne:
			x, y := math.Float32frombits(uint32(r[in.b])), math.Float32frombits(uint32(r[in.c]))
			r[in.a] = b2u(x != y)
		case opF32Lt:
			x, y := math.Float32frombits(uint32(r[in.b])), math.Float32frombits(uint32(r[in.c]))
			r[in.a] = b2u(x < y)
		case opF32Gt:
			x, y := math.Float32frombits(uint32(r[in.b])), math.Float32frombits(uint32(r[in.c]))
			r[in.a] = b2u(x > y)
		case opF32Le:
			x, y := math.Float32frombits(uint32(r[in.b])), math.Float32frombits(uint32(r[in.c]))
			r[in.a] = b2u(x <= y)
		case opF32Ge:
			x, y := math.Float32frombits(uint32(r[in.b])), math.Float32frombits(uint32(r[in.c]))
			r[in.a] = b2u(x >= y)
		case opF64Eq:
			x, y := math.Float64frombits(r[in.b]), math.Float64frombits(r[in.c])
			r[in.a] = b2u(x == y)
		case opF64Ne:
			x, y := math.Float64frombits(r[in.b]), math.Float64frombits(r[in.c])
			r[in.a] = b2u(x != y)
		case opF64Lt:
			x, y := math.Float64frombits(r[in.b]), math.Float64frombits(r[in.c])
			r[in.a] = b2u(x < y)
		case opF64Gt:
			x, y := math.Float64frombits(r[in.b]), math.Float64frombits(r[in.c])
			r[in.a] = b2u(x > y)
		case opF64Le:
			x, y := math.Float64frombits(r[in.b]), math.Float64frombits(r[in.c])
			r[in.a] = b2u(x <= y)
		case opF64Ge:
			x, y := math.Float64frombits(r[in.b]), math.Float64frombits(r[in.c])
			r[in.a] = b2u(x >= y)
		case opI32Clz:
			x := uint32(r[in.b])
			r[in.a] = uint64(uint32(bits.LeadingZeros32(x)))
		case opI32Ctz:
			x := uint32(r[in.b])
			r[in.a] = uint64(uint32(bits.TrailingZeros32(x)))
		case opI32Add:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x + y)
		case opI32AddImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(x + y)
		case opI32Sub:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x - y)
		case opI32SubImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(x - y)
		case opI32Mul:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x * y)
		case opI32MulImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(x * y)
		case opI32DivS:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			if y == 0 {
				return fc.trap(pc, TrapIntegerDivideByZero)
			}
			if int32(x) == math.MinInt32 && int32(y) == -1 {
				return fc.trap(pc, TrapIntegerOverflow)
			}
			r[in.a] = uint64(uint32(int32(x) / int32(y)))
		case opI32DivU:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			if y == 0 {
				return fc.trap(pc, TrapIntegerDivideByZero)
			}
			r[in.a] = uint64(x / y)
		case opI32RemS:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			if y == 0 {
				return fc.trap(pc, TrapIntegerDivideByZero)
			}
			if int32(y) == -1 {
				r[in.a] = 0
			} else {
				r[in.a] = uint64(uint32(int32(x) % int32(y)))
			}
		case opI32RemU:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			if y == 0 {
				return fc.trap(pc, TrapIntegerDivideByZero)
			}
			r[in.a] = uint64(x % y)
		case opI32And:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x & y)
		case opI32AndImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(x & y)
		case opI32Or:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x | y)
		case opI32OrImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(x | y)
		case opI32Xor:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x ^ y)
		case opI32XorImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(x ^ y)
		case opI32Shl:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x << (y & 31))
		case opI32ShlImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(x << (y & 31))
		case opI32ShrS:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(uint32(int32(x) >> (y & 31)))
		case opI32ShrSImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(uint32(int32(x) >> (y & 31)))
		case opI32ShrU:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x >> (y & 31))
		case opI32ShrUImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(x >> (y & 31))
		case opI32Rotl:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(bits.RotateLeft32(x, int(y&31)))
		case opI32RotlImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(bits.RotateLeft32(x, int(y&31)))
		case opI32Rotr:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(bits.RotateLeft32(x, -int(y&31)))
		case opI32RotrImm:
			x, y := uint32(r[in.b]), in.c
			r[in.a] = uint64(bits.RotateLeft32(x, -int(y&31)))
		case opI64Clz:
			x := r[in.b]
			r[in.a] = uint64(bits.LeadingZeros64(x))
		case opI64Ctz:
			x := r[in.b]
			r[in.a] = uint64(bits.TrailingZeros64(x))
		case opI64Add:
			x, y := r[in.b], r[in.c]
			r[in.a] = x + y
		case opI64AddImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = x + y
		case opI64Sub:
			x, y := r[in.b], r[in.c]
			r[in.a] = x - y
		case opI64SubImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = x - y
		case opI64Mul:
			x, y := r[in.b], r[in.c]
			r[in.a] = x * y
		case opI64MulImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = x * y
		case opI64DivS:
			x, y := r[in.b], r[in.c]
			if y == 0 {
				return fc.trap(pc, TrapIntegerDivideByZero)
			}
			if int64(x) == math.MinInt64 && int64(y) == -1 {
				return fc.trap(pc, TrapIntegerOverflow)
			}
			r[in.a] = uint64(int64(x) / int64(y))
		case opI64DivU:
			x, y := r[in.b], r[in.c]
			if y == 0 {
				return fc.trap(pc, TrapIntegerDivideByZero)
			}
			r[in.a] = x / y
		case opI64RemS:
			x, y := r[in.b], r[in.c]
			if y == 0 {
				return fc.trap(pc, TrapIntegerDivideByZero)
			}
			if int64(y) == -1 {
				r[in.a] = 0
			} else {
				r[in.a] = uint64(int64(x) % int64(y))
			}
		case opI64RemU:
			x, y := r[in.b], r[in.c]
			if y == 0 {
				return fc.trap(pc, TrapIntegerDivideByZero)
			}
			r[in.a] = x % y
		case opI64And:
			x, y := r[in.b], r[in.c]
			r[in.a] = x & y
		case opI64AndImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = x & y
		case opI64Or:
			x, y := r[in.b], r[in.c]
			r[in.a] = x | y
		case opI64OrImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = x | y
		case opI64Xor:
			x, y := r[in.b], r[in.c]
			r[in.a] = x ^ y
		case opI64XorImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = x ^ y
		case opI64Shl:
			x, y := r[in.b], r[in.c]
			r[in.a] = x << (y & 63)
		case opI64ShlImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = x << (y & 63)
		case opI64ShrS:
			x, y := r[in.b], r[in.c]
			r[in.a] = uint64(int64(x) >> (y & 63))
		case opI64ShrSImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = uint64(int64(x) >> (y & 63))
		case opI64ShrU:
			x, y := r[in.b], r[in.c]
			r[in.a] = x >> (y & 63)
		case opI64ShrUImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = x >> (y & 63)
		case opI64Rotl:
			x, y := r[in.b], r[in.c]
			r[in.a] = bits.RotateLeft64(x, int(y&63))
		case opI64RotlImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = bits.RotateLeft64(x, int(y&63))
		case opI64Rotr:
			x, y := r[in.b], r[in.c]
			r[in.a] = bits.RotateLeft64(x, -int(y&63))
		case opI64RotrImm:
			x, y := r[in.b], uint64(int64(int32(in.c)))
			r[in.a] = bits.RotateLeft64(x, -int(y&63))
		case opF32Abs:
			x := uint32(r[in.b])
			r[in.a] = uint64(x &^ (1 << 31))
		case opF32Neg:
			x := uint32(r[in.b])
			r[in.a] = uint64(x ^ (1 << 31))
		case opF32Sqrt:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = uint64(math.Float32bits(float32(math.Sqrt(float64(x)))))
		case opF32Add:
			a, b := uint32(r[in.b]), uint32(r[in.c])
			z := math.Float32bits(math.Float32frombits(a) + math.Float32frombits(b))
			if z&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a&0x7fffffff > 0x7f800000 {
					z = a | 0x400000
				} else if b&0x7fffffff > 0x7f800000 {
					z = b | 0x400000
				} else {
					z = 0xffc00000
				}
			}
			r[in.a] = uint64(z)
		case opF32Sub:
			a, b := uint32(r[in.b]), uint32(r[in.c])
			z := math.Float32bits(math.Float32frombits(a) - math.Float32frombits(b))
			if z&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a&0x7fffffff > 0x7f800000 {
					z = a | 0x400000
				} else if b&0x7fffffff > 0x7f800000 {
					z = b | 0x400000
				} else {
					z = 0xffc00000
				}
			}
			r[in.a] = uint64(z)
		case opF32Mul:
			a, b := uint32(r[in.b]), uint32(r[in.c])
			z := math.Float32bits(math.Float32frombits(a) * math.Float32frombits(b))
			if z&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a&0x7fffffff > 0x7f800000 {
					z = a | 0x400000
				} else if b&0x7fffffff > 0x7f800000 {
					z = b | 0x400000
				} else {
					z = 0xffc00000
				}
			}
			r[in.a] = uint64(z)
		case opF32Div:
			a, b := uint32(r[in.b]), uint32(r[in.c])
			z := math.Float32bits(math.Float32frombits(a) / math.Float32frombits(b))
			if z&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a&0x7fffffff > 0x7f800000 {
					z = a | 0x400000
				} else if b&0x7fffffff > 0x7f800000 {
					z = b | 0x400000
				} else {
					z = 0xffc00000
				}
			}
			r[in.a] = uint64(z)
		case opF32Copysign:
			x, y := uint32(r[in.b]), uint32(r[in.c])
			r[in.a] = uint64(x&^(1<<31) | y&(1<<31))
		case opF64Abs:
			x := r[in.b]
			r[in.a] = x &^ (1 << 63)
		case opF64Neg:
			x := r[in.b]
			r[in.a] = x ^ (1 << 63)
		case opF64Sqrt:
			x := math.Float64frombits(r[in.b])
			r[in.a] = math.Float64bits(math.Sqrt(x))
		case opF64Add:
			a, b := r[in.b], r[in.c]
			z := math.Float64bits(math.Float64frombits(a) + math.Float64frombits(b))
			if z&0x7fffffffffffffff > 0x7ff0000000000000 { // NaN: as nanF64
				if a&0x7fffffffffffffff > 0x7ff0000000000000 {
					z = a | 0x8000000000000
				} else if b&0x7fffffffffffffff > 0x7ff0000000000000 {
					z = b | 0x8000000000000
				} else {
					z = 0xfff8000000000000
				}
			}
			r[in.a] = z
		case opF64Sub:
			a, b := r[in.b], r[in.c]
			z := math.Float64bits(math.Float64frombits(a) - math.Float64frombits(b))
			if z&0x7fffffffffffffff > 0x7ff0000000000000 { // NaN: as nanF64
				if a&0x7fffffffffffffff > 0x7ff0000000000000 {
					z = a | 0x8000000000000
				} else if b&0x7fffffffffffffff > 0x7ff0000000000000 {
					z = b | 0x8000000000000
				} else {
					z = 0xfff8000000000000
				}
			}
			r[in.a] = z
		case opF64Mul:
			a, b := r[in.b], r[in.c]
			z := math.Float64bits(math.Float64frombits(a) * math.Float64frombits(b))
			if z&0x7fffffffffffffff > 0x7ff0000000000000 { // NaN: as nanF64
				if a&0x7fffffffffffffff > 0x7ff0000000000000 {
					z = a | 0x8000000000000
				} else if b&0x7fffffffffffffff > 0x7ff0000000000000 {
					z = b | 0x8000000000000
				} else {
					z = 0xfff8000000000000
				}
			}
			r[in.a] = z
		case opF64Div:
			a, b := r[in.b], r[in.c]
			z := math.Float64bits(math.Float64frombits(a) / math.Float64frombits(b))
			if z&0x7fffffffffffffff > 0x7ff0000000000000 { // NaN: as nanF64
				if a&0x7fffffffffffffff > 0x7ff0000000000000 {
					z = a | 0x8000000000000
				} else if b&0x7fffffffffffffff > 0x7ff0000000000000 {
					z = b | 0x8000000000000
				} else {
					z = 0xfff8000000000000
				}
			}
			r[in.a] = z
		case opF64Copysign:
			x, y := r[in.b], r[in.c]
			r[in.a] = x&^(1<<63) | y&(1<<63)
		case opI32WrapI64:
			x := r[in.b]
			r[in.a] = uint64(uint32(x))
		case opI64ExtendI32S:
			x := uint32(r[in.b])
			r[in.a] = uint64(int64(int32(x)))
		case opI64ExtendI32U:
			x := uint32(r[in.b])
			r[in.a] = uint64(x)
		case opF32ConvertI32S:
			x := uint32(r[in.b])
			r[in.a] = uint64(math.Float32bits(float32(int32(x))))
		case opF32ConvertI32U:
			x := uint32(r[in.b])
			r[in.a] = uint64(math.Float32bits(float32(x)))
		case opF32ConvertI64S:
			x := r[in.b]
			r[in.a] = uint64(math.Float32bits(float32(int64(x))))
		case opF32DemoteF64:
			x := math.Float64frombits(r[in.b])
			r[in.a] = uint64(math.Float32bits(float32(x)))
		case opF64ConvertI32S:
			x := uint32(r[in.b])
			r[in.a] = math.Float64bits(float64(int32(x)))
		case opF64ConvertI32U:
			x := uint32(r[in.b])
			r[in.a] = math.Float64bits(float64(x))
		case opF64ConvertI64S:
			x := r[in.b]
			r[in.a] = math.Float64bits(float64(int64(x)))
		case opF64PromoteF32:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = math.Float64bits(float64(x))
		case opI32Extend8S:
			x := uint32(r[in.b])
			r[in.a] = uint64(uint32(int32(int8(x))))
		case opI32Extend16S:
			x := uint32(r[in.b])
			r[in.a] = uint64(uint32(int32(int16(x))))
		case opI64Extend8S:
			x := r[in.b]
			r[in.a] = uint64(int64(int8(x)))
		case opI64Extend16S:
			x := r[in.b]
			r[in.a] = uint64(int64(int16(x)))
		case opI64Extend32S:
			x := r[in.b]
			r[in.a] = uint64(int64(int32(x)))
		case opBrI32Eq:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); x == y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32EqImm:
			if x, y := uint32(r[in.a]), in.b; x == y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32Ne:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); x != y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32NeImm:
			if x, y := uint32(r[in.a]), in.b; x != y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32LtS:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); int32(x) < int32(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32LtSImm:
			if x, y := uint32(r[in.a]), in.b; int32(x) < int32(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32LtU:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); x < y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32LtUImm:
			if x, y := uint32(r[in.a]), in.b; x < y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32GtS:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); int32(x) > int32(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32GtSImm:
			if x, y := uint32(r[in.a]), in.b; int32(x) > int32(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32GtU:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); x > y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32GtUImm:
			if x, y := uint32(r[in.a]), in.b; x > y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32LeS:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); int32(x) <= int32(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32LeSImm:
			if x, y := uint32(r[in.a]), in.b; int32(x) <= int32(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32LeU:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); x <= y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32LeUImm:
			if x, y := uint32(r[in.a]), in.b; x <= y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32GeS:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); int32(x) >= int32(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32GeSImm:
			if x, y := uint32(r[in.a]), in.b; int32(x) >= int32(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32GeU:
			if x, y := uint32(r[in.a]), uint32(r[in.b]); x >= y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI32GeUImm:
			if x, y := uint32(r[in.a]), in.b; x >= y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64Eq:
			if x, y := r[in.a], r[in.b]; x == y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64EqImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); x == y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64Ne:
			if x, y := r[in.a], r[in.b]; x != y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64NeImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); x != y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64LtS:
			if x, y := r[in.a], r[in.b]; int64(x) < int64(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64LtSImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); int64(x) < int64(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64LtU:
			if x, y := r[in.a], r[in.b]; x < y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64LtUImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); x < y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64GtS:
			if x, y := r[in.a], r[in.b]; int64(x) > int64(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64GtSImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); int64(x) > int64(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64GtU:
			if x, y := r[in.a], r[in.b]; x > y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64GtUImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); x > y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64LeS:
			if x, y := r[in.a], r[in.b]; int64(x) <= int64(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64LeSImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); int64(x) <= int64(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64LeU:
			if x, y := r[in.a], r[in.b]; x <= y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64LeUImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); x <= y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64GeS:
			if x, y := r[in.a], r[in.b]; int64(x) >= int64(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64GeSImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); int64(x) >= int64(y) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64GeU:
			if x, y := r[in.a], r[in.b]; x >= y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opBrI64GeUImm:
			if x, y := r[in.a], uint64(int64(int32(in.b))); x >= y {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opLoad32Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)
		case opLoad64Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+8 : ea+8]
			r[in.a] = uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 | uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
		case opLoad8S32Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(uint32(int32(int8(mem[ea]))))
		case opLoad8S64Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(int64(int8(mem[ea])))
		case opLoad8UIdx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(mem[ea])
		case opLoad16S32Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(uint32(int32(int16(uint16(b[0]) | uint16(b[1])<<8))))
		case opLoad16S64Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(int64(int16(uint16(b[0]) | uint16(b[1])<<8)))
		case opLoad16UIdx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(uint16(b[0]) | uint16(b[1])<<8)
		case opLoad32S64Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64(int64(int32(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)))
		case opStore8Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			mem[ea] = byte(r[in.a])
		case opStore16Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+2:ea+2], r[in.a]
			b[0], b[1] = byte(v), byte(v>>8)
		case opStore32Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+4:ea+4], r[in.a]
			b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
		case opStore64Idx:
			ea := uint64(uint32(r[in.b&slotLow])+uint32(r[in.d])<<(in.b>>24)) + uint64(in.c)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+8:ea+8], r[in.a]
			b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24), byte(v>>32), byte(v>>40), byte(v>>48), byte(v>>56)
		case opLoad32AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)
		case opLoad64AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+8 : ea+8]
			r[in.a] = uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 | uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
		case opLoad8S32AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(uint32(int32(int8(mem[ea]))))
		case opLoad8S64AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(int64(int8(mem[ea])))
		case opLoad8UAI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(mem[ea])
		case opLoad16S32AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(uint32(int32(int16(uint16(b[0]) | uint16(b[1])<<8))))
		case opLoad16S64AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(int64(int16(uint16(b[0]) | uint16(b[1])<<8)))
		case opLoad16UAI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+2 : ea+2]
			r[in.a] = uint64(uint16(b[0]) | uint16(b[1])<<8)
		case opLoad32S64AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64(int64(int32(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)))
		case opStore8AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			mem[ea] = byte(r[in.a])
		case opStore16AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+2 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+2:ea+2], r[in.a]
			b[0], b[1] = byte(v), byte(v>>8)
		case opStore32AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+4:ea+4], r[in.a]
			b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
		case opStore64AI:
			ea := uint64(uint32(r[in.b])+in.c) + uint64(in.d)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b, v := mem[ea:ea+8:ea+8], r[in.a]
			b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24), byte(v>>32), byte(v>>40), byte(v>>48), byte(v>>56)
		case opI32TruncSatF32S, opI32TruncSatF64S: // the others run in run
			x := float64(math.Float32frombits(uint32(r[in.b])))
			if in.op == opI32TruncSatF64S {
				x = math.Float64frombits(r[in.b])
			}
			var v int32
			switch {
			case x != x:
			case x <= math.MinInt32:
				v = math.MinInt32
			case x >= math.MaxInt32:
				v = math.MaxInt32
			default:
				v = int32(x)
			}
			r[in.a] = uint64(uint32(v))
		case opI32TruncF32S, opI32TruncF64S:
			x := float64(math.Float32frombits(uint32(r[in.b])))
			if in.op == opI32TruncF64S {
				x = math.Float64frombits(r[in.b])
			}
			switch {
			case x != x:
				return fc.trap(pc, TrapInvalidConversion)
			case x <= -2147483649.0 || x >= 2147483648.0:
				return fc.trap(pc, TrapIntegerOverflow)
			}
			r[in.a] = uint64(uint32(int32(x)))
		case opCall, opCallIndirect:
			// The common case of a call to a function of the same
			// instance; anything else (host functions, other instances,
			// untranslated callees, frames with references or v128 slots,
			// a poll due, growth of the frame or value stacks, the depth
			// limit, an indirect call that traps or needs a subtype check)
			// is left to run.
			s, inst := fc.s, fc.inst
			var callee *Func
			if in.op == opCall {
				callee = inst.funcs[in.b]
			} else {
				t := inst.tables[in.c]
				i := uint64(uint32(r[int(in.a)+len(inst.module.types[in.b].Params)]))
				if i >= uint64(len(t.elems)) {
					return pc - 1
				}
				var ok bool
				if callee, ok = t.elems[i].(*Func); !ok || callee.inst != inst || callee.def != inst.module.defs[in.b] {
					return pc - 1
				}
			}
			ccf := callee.cf
			if ccf == nil || callee.inst != inst || ccf.usesRefs || ccf.native != nil || fc.budget <= 1 {
				return pc - 1
			}
			n := len(s.frames)
			nfp := fc.fp + int(in.a)
			if n == cap(s.frames) || n-fc.base >= s.cfg.MaxCallDepth || n >= s.cfg.MaxCallDepth*4 || nfp+ccf.frameSize > len(s.stack) || ccf.usesV128 && nfp+ccf.frameSize > len(s.hi) {
				return pc - 1
			}
			fc.budget--
			s.frames = s.frames[:n+1]
			s.frames[n] = frame{cf: fc.cf, inst: inst, pc: pc, fp: fc.fp}
			st := s.stack[nfp : nfp+ccf.frameSize]
			for i := ccf.numParams; i < ccf.numLocals; i++ {
				st[i] = 0
			}
			var h []uint64
			if ccf.usesV128 {
				h = s.hi[nfp : nfp+ccf.frameSize]
				for i := ccf.numParams; i < ccf.numLocals; i++ {
					h[i] = 0
				}
			}
			fc.cf, fc.fp, fc.brTable, fc.h = ccf, nfp, ccf.brTable, h
			code, r, pc = ccf.code, st, 0
		case opReturn:
			s, cf := fc.s, fc.cf
			n := len(s.frames)
			if n <= fc.base || cf.usesRefs {
				return pc - 1
			}
			fr := &s.frames[n-1]
			if fr.inst != fc.inst {
				return pc - 1
			}
			ccf, rpc, fp := fr.cf, fr.pc, fr.fp
			*fr = frame{}
			s.frames = s.frames[:n-1]
			fc.cf, fc.fp, fc.brTable = ccf, fp, ccf.brTable
			if ccf.usesV128 {
				fc.h = s.hi[fp : fp+ccf.frameSize]
			} else {
				fc.h = nil
			}
			code, r, pc = ccf.code, s.stack[fp:fp+ccf.frameSize], rpc
		case opMov2:
			r[in.a] = r[in.b]
			r[in.d] = r[in.c]
		case opI32IncBrNe, opI32IncBrNeImm, opI32IncBrLtS:
			x := uint32(r[in.a]) + uint32(int32(int16(in.d)))
			r[in.a] = uint64(x)
			var taken bool
			switch in.op {
			case opI32IncBrNe:
				taken = x != uint32(r[in.b])
			case opI32IncBrNeImm:
				taken = x != in.b
			default:
				taken = int32(x) < int32(uint32(r[in.b]))
			}
			if taken {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						return int(in.c)
					}
				}
				pc = int(in.c)
			}
		case opI32XorRotl:
			x, k := uint32(r[in.b]), in.c&31
			r[in.a] = uint64(uint32(r[in.d]) ^ (x<<k | x>>(32-k)))
		case opI32XorShrU:
			r[in.a] = uint64(uint32(r[in.d]) ^ uint32(r[in.b])>>(in.c&31))
		case opF64Nearest:
			// math.RoundToEven on the bits (no call in fast), then NaNs quieted
			bits := r[in.b]
			e := uint(bits>>52) & 0x7ff
			switch {
			case e >= 1023:
				e -= 1023
				bits += ((1<<51 - 1) + (bits>>(52-e))&1) >> e
				bits &^= (1<<52 - 1) >> e
				if bits&0x7fffffffffffffff > 0x7ff0000000000000 {
					bits |= 1 << 51
				}
			case e == 1022 && bits&(1<<52-1) != 0:
				bits = bits&(1<<63) | 0x3ff0000000000000
			default:
				bits &= 1 << 63
			}
			r[in.a] = bits
		case opF32Nearest:
			bits := uint32(r[in.b])
			e := uint(bits>>23) & 0xff
			switch {
			case e >= 127:
				e -= 127
				bits += ((1<<22 - 1) + (bits>>(23-e))&1) >> e
				bits &^= (1<<23 - 1) >> e
				if bits&0x7fffffff > 0x7f800000 {
					bits |= 1 << 22
				}
			case e == 126 && bits&(1<<23-1) != 0:
				bits = bits&(1<<31) | 0x3f800000
			default:
				bits &= 1 << 31
			}
			r[in.a] = uint64(bits)
		case opI32AddImmShrU:
			r[in.a] = uint64((uint32(r[in.b]) + in.c) >> (in.d & 31))
		case opI32AddImmShrS:
			r[in.a] = uint64(uint32(int32(uint32(r[in.b])+in.c) >> (in.d & 31)))
		case opI32AddShrS:
			r[in.a] = uint64(uint32(int32(uint32(r[in.b])+uint32(r[in.c])) >> (in.d & 31)))
		case opI32Add2Imm:
			r[in.a] = uint64(uint32(r[in.b]) + uint32(r[in.d]) + in.c)
		case opI32AddShl:
			x, y := uint32(r[in.b]), uint32(r[in.c&slotLow])
			r[in.a] = uint64(x + y<<(in.c>>24))
		case opI32Field:
			x := uint32(r[in.b&slotLow])
			r[in.a] = uint64((x >> (in.b >> 24) & in.c) << in.d)
		case opI32TabAddr:
			x := uint32(r[in.b&slotLow])
			r[in.a] = uint64((x>>(in.b>>24&31)&uint32(in.d))<<(in.b>>29) + in.c)
		case opLoad32Tab:
			x := uint32(r[in.b&slotLow])
			ea := uint64((x>>(in.b>>24&31)&uint32(in.d))<<(in.b>>29) + in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)
		case opLoad8UTab:
			x := uint32(r[in.b&slotLow])
			ea := uint64((x>>(in.b>>24&31)&uint32(in.d))<<(in.b>>29) + in.c)
			if ea >= uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			r[in.a] = uint64(mem[ea])
		case opSelectTo:
			v := r[in.b]
			if uint32(r[in.c]) != 0 {
				v = r[in.d]
			}
			r[in.a] = v
		case opI32Add3:
			r[in.a] = uint64(uint32(r[in.b]) + uint32(r[in.c]) + uint32(r[in.d]))
		case opI32Xor3:
			r[in.a] = uint64(uint32(r[in.b] ^ r[in.c] ^ r[in.d]))
		case opI32MulImmAdd:
			r[in.a] = uint64(uint32(r[in.b])*in.c + uint32(r[in.d]))
		case opLoad32Add:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64((uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24) + uint32(r[in.d]))
		case opI64ShrUAnd:
			x := r[in.b&slotLow]
			r[in.a] = x >> (in.b >> 24) & uint64(int64(int32(in.c)))
		case opLoad32Xor:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			r[in.a] = uint64(uint32(b[0])|uint32(b[1])<<8|uint32(b[2])<<16|uint32(b[3])<<24) ^ uint64(uint32(r[in.d]))
		case opLoad64Xor:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+8 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+8 : ea+8]
			r[in.a] = (uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 | uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56) ^ r[in.d]

		// The most frequent SIMD instructions run here (h = fc.h, the
		// v128 high halves); fastSIMD hands the others to simdRun. Go does
		// not inline calls in a function this large, and a call anywhere
		// in the loop makes the compiler spill pc and the slices at every
		// dispatch, so these cases are written out without calls.
		case opMovV128:
			h := fc.h
			r[in.a], h[in.a] = r[in.b], h[in.b]
		case opSelectV128:
			if uint32(r[in.c]) == 0 {
				h := fc.h
				r[in.a], h[in.a] = r[in.b], h[in.b]
			}
		case opV128Load:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+16 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+16 : ea+16]
			h := fc.h
			r[in.a], h[in.a] = uint64(b[0])|uint64(b[1])<<8|uint64(b[2])<<16|uint64(b[3])<<24|uint64(b[4])<<32|uint64(b[5])<<40|uint64(b[6])<<48|uint64(b[7])<<56, uint64(b[8])|uint64(b[9])<<8|uint64(b[10])<<16|uint64(b[11])<<24|uint64(b[12])<<32|uint64(b[13])<<40|uint64(b[14])<<48|uint64(b[15])<<56
		case opV128Store:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+16 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+16 : ea+16]
			h := fc.h
			v, w := r[in.a], h[in.a]
			b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24), byte(v>>32), byte(v>>40), byte(v>>48), byte(v>>56)
			b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15] = byte(w), byte(w>>8), byte(w>>16), byte(w>>24), byte(w>>32), byte(w>>40), byte(w>>48), byte(w>>56)
		case opV128Load32Splat:
			ea := uint64(uint32(r[in.b])) + uint64(in.c)
			if ea+4 > uint64(len(mem)) {
				return fc.trap(pc, TrapMemoryOutOfBounds)
			}
			b := mem[ea : ea+4 : ea+4]
			v := uint64(uint32(b[0])|uint32(b[1])<<8|uint32(b[2])<<16|uint32(b[3])<<24) * 0x0000000100000001
			h := fc.h
			r[in.a], h[in.a] = v, v
		case opV128Const:
			p := fc.brTable[in.b : in.b+4 : in.b+4]
			h := fc.h
			r[in.a], h[in.a] = uint64(p[0])|uint64(p[1])<<32, uint64(p[2])|uint64(p[3])<<32
		case opI32x4Splat, opF32x4Splat:
			v := uint64(uint32(r[in.b])) * 0x0000000100000001
			h := fc.h
			r[in.a], h[in.a] = v, v
		case opShuf32:
			h := fc.h
			w := [4]uint64{r[in.b], h[in.b], r[in.c], h[in.c]}
			d := in.d
			l0 := w[d>>1&3] >> (d & 1 * 32)
			l1 := w[d>>4&3] >> (d >> 3 & 1 * 32)
			l2 := w[d>>7&3] >> (d >> 6 & 1 * 32)
			l3 := w[d>>10&3] >> (d >> 9 & 1 * 32)
			r[in.a], h[in.a] = uint64(uint32(l0))|l1<<32, uint64(uint32(l2))|l3<<32
		case opShuf64:
			h := fc.h
			w := [4]uint64{r[in.b], h[in.b], r[in.c], h[in.c]}
			r[in.a], h[in.a] = w[in.d&3], w[in.d>>2&3]
		case opShufAlign:
			h := fc.h
			x0, x1, y0 := r[in.b], h[in.b], r[in.c]
			s := uint(in.d)
			if s >= 8 {
				x0, x1, y0 = x1, y0, h[in.c]
				s -= 8
			}
			s *= 8
			r[in.a], h[in.a] = x0>>s|x1<<(64-s), x1>>s|y0<<(64-s)
		case opV128And:
			h := fc.h
			r[in.a], h[in.a] = r[in.b]&r[in.c], h[in.b]&h[in.c]
		case opV128Or:
			h := fc.h
			r[in.a], h[in.a] = r[in.b]|r[in.c], h[in.b]|h[in.c]
		case opV128Xor:
			h := fc.h
			r[in.a], h[in.a] = r[in.b]^r[in.c], h[in.b]^h[in.c]
		case opI32x4Add:
			h := fc.h
			x0, x1, y0, y1 := r[in.b], h[in.b], r[in.c], h[in.c]
			r[in.a], h[in.a] = uint64(uint32(x0)+uint32(y0))|(x0>>32+y0>>32)<<32, uint64(uint32(x1)+uint32(y1))|(x1>>32+y1>>32)<<32
		case opI32x4Sub:
			h := fc.h
			x0, x1, y0, y1 := r[in.b], h[in.b], r[in.c], h[in.c]
			r[in.a], h[in.a] = uint64(uint32(x0)-uint32(y0))|(x0>>32-y0>>32)<<32, uint64(uint32(x1)-uint32(y1))|(x1>>32-y1>>32)<<32
		case opI64x2Add:
			h := fc.h
			r[in.a], h[in.a] = r[in.b]+r[in.c], h[in.b]+h[in.c]
		case opI64x2Sub:
			h := fc.h
			r[in.a], h[in.a] = r[in.b]-r[in.c], h[in.b]-h[in.c]
		case opI64x2Mul:
			h := fc.h
			r[in.a], h[in.a] = r[in.b]*r[in.c], h[in.b]*h[in.c]
		case opI64x2ExtendLowI32x4S:
			h := fc.h
			v := r[in.b]
			r[in.a], h[in.a] = uint64(int32(v)), uint64(int32(v>>32))
		case opI64x2ExtmulLowI32x4S:
			h := fc.h
			x, y := r[in.b], r[in.c]
			r[in.a], h[in.a] = uint64(int64(int32(x))*int64(int32(y))), uint64(int64(int32(x>>32))*int64(int32(y>>32)))
		case opI32x4Mul:
			h := fc.h
			x0, x1, y0, y1 := r[in.b], h[in.b], r[in.c], h[in.c]
			r[in.a], h[in.a] = uint64(uint32(x0)*uint32(y0))|uint64(uint32(x0>>32)*uint32(y0>>32))<<32, uint64(uint32(x1)*uint32(y1))|uint64(uint32(x1>>32)*uint32(y1>>32))<<32
		case opI32x4DotI16x8S:
			h := fc.h
			x0, x1, y0, y1 := r[in.b], h[in.b], r[in.c], h[in.c]
			r[in.a], h[in.a] = uint64(uint32(int32(int16(x0))*int32(int16(y0))+int32(int16(x0>>16))*int32(int16(y0>>16))))|uint64(uint32(int32(int16(x0>>32))*int32(int16(y0>>32))+int32(int16(x0>>48))*int32(int16(y0>>48))))<<32,
				uint64(uint32(int32(int16(x1))*int32(int16(y1))+int32(int16(x1>>16))*int32(int16(y1>>16))))|uint64(uint32(int32(int16(x1>>32))*int32(int16(y1>>32))+int32(int16(x1>>48))*int32(int16(y1>>48))))<<32
		case opF32x4Add:
			h := fc.h
			x0, x1, y0, y1 := r[in.b], h[in.b], r[in.c], h[in.c]
			a0, b0 := uint32(x0), uint32(y0)
			z0 := math.Float32bits(math.Float32frombits(a0) + math.Float32frombits(b0))
			if z0&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a0&0x7fffffff > 0x7f800000 {
					z0 = a0 | 0x400000
				} else if b0&0x7fffffff > 0x7f800000 {
					z0 = b0 | 0x400000
				} else {
					z0 = 0xffc00000
				}
			}
			a1, b1 := uint32(x0>>32), uint32(y0>>32)
			z1 := math.Float32bits(math.Float32frombits(a1) + math.Float32frombits(b1))
			if z1&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a1&0x7fffffff > 0x7f800000 {
					z1 = a1 | 0x400000
				} else if b1&0x7fffffff > 0x7f800000 {
					z1 = b1 | 0x400000
				} else {
					z1 = 0xffc00000
				}
			}
			a2, b2 := uint32(x1), uint32(y1)
			z2 := math.Float32bits(math.Float32frombits(a2) + math.Float32frombits(b2))
			if z2&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a2&0x7fffffff > 0x7f800000 {
					z2 = a2 | 0x400000
				} else if b2&0x7fffffff > 0x7f800000 {
					z2 = b2 | 0x400000
				} else {
					z2 = 0xffc00000
				}
			}
			a3, b3 := uint32(x1>>32), uint32(y1>>32)
			z3 := math.Float32bits(math.Float32frombits(a3) + math.Float32frombits(b3))
			if z3&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a3&0x7fffffff > 0x7f800000 {
					z3 = a3 | 0x400000
				} else if b3&0x7fffffff > 0x7f800000 {
					z3 = b3 | 0x400000
				} else {
					z3 = 0xffc00000
				}
			}
			r[in.a], h[in.a] = uint64(z0)|uint64(z1)<<32, uint64(z2)|uint64(z3)<<32
		case opF32x4Sub:
			h := fc.h
			x0, x1, y0, y1 := r[in.b], h[in.b], r[in.c], h[in.c]
			a0, b0 := uint32(x0), uint32(y0)
			z0 := math.Float32bits(math.Float32frombits(a0) - math.Float32frombits(b0))
			if z0&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a0&0x7fffffff > 0x7f800000 {
					z0 = a0 | 0x400000
				} else if b0&0x7fffffff > 0x7f800000 {
					z0 = b0 | 0x400000
				} else {
					z0 = 0xffc00000
				}
			}
			a1, b1 := uint32(x0>>32), uint32(y0>>32)
			z1 := math.Float32bits(math.Float32frombits(a1) - math.Float32frombits(b1))
			if z1&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a1&0x7fffffff > 0x7f800000 {
					z1 = a1 | 0x400000
				} else if b1&0x7fffffff > 0x7f800000 {
					z1 = b1 | 0x400000
				} else {
					z1 = 0xffc00000
				}
			}
			a2, b2 := uint32(x1), uint32(y1)
			z2 := math.Float32bits(math.Float32frombits(a2) - math.Float32frombits(b2))
			if z2&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a2&0x7fffffff > 0x7f800000 {
					z2 = a2 | 0x400000
				} else if b2&0x7fffffff > 0x7f800000 {
					z2 = b2 | 0x400000
				} else {
					z2 = 0xffc00000
				}
			}
			a3, b3 := uint32(x1>>32), uint32(y1>>32)
			z3 := math.Float32bits(math.Float32frombits(a3) - math.Float32frombits(b3))
			if z3&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a3&0x7fffffff > 0x7f800000 {
					z3 = a3 | 0x400000
				} else if b3&0x7fffffff > 0x7f800000 {
					z3 = b3 | 0x400000
				} else {
					z3 = 0xffc00000
				}
			}
			r[in.a], h[in.a] = uint64(z0)|uint64(z1)<<32, uint64(z2)|uint64(z3)<<32
		case opF32x4Mul:
			h := fc.h
			x0, x1, y0, y1 := r[in.b], h[in.b], r[in.c], h[in.c]
			a0, b0 := uint32(x0), uint32(y0)
			z0 := math.Float32bits(math.Float32frombits(a0) * math.Float32frombits(b0))
			if z0&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a0&0x7fffffff > 0x7f800000 {
					z0 = a0 | 0x400000
				} else if b0&0x7fffffff > 0x7f800000 {
					z0 = b0 | 0x400000
				} else {
					z0 = 0xffc00000
				}
			}
			a1, b1 := uint32(x0>>32), uint32(y0>>32)
			z1 := math.Float32bits(math.Float32frombits(a1) * math.Float32frombits(b1))
			if z1&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a1&0x7fffffff > 0x7f800000 {
					z1 = a1 | 0x400000
				} else if b1&0x7fffffff > 0x7f800000 {
					z1 = b1 | 0x400000
				} else {
					z1 = 0xffc00000
				}
			}
			a2, b2 := uint32(x1), uint32(y1)
			z2 := math.Float32bits(math.Float32frombits(a2) * math.Float32frombits(b2))
			if z2&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a2&0x7fffffff > 0x7f800000 {
					z2 = a2 | 0x400000
				} else if b2&0x7fffffff > 0x7f800000 {
					z2 = b2 | 0x400000
				} else {
					z2 = 0xffc00000
				}
			}
			a3, b3 := uint32(x1>>32), uint32(y1>>32)
			z3 := math.Float32bits(math.Float32frombits(a3) * math.Float32frombits(b3))
			if z3&0x7fffffff > 0x7f800000 { // NaN: as nanF32, written out (no calls in fast)
				if a3&0x7fffffff > 0x7f800000 {
					z3 = a3 | 0x400000
				} else if b3&0x7fffffff > 0x7f800000 {
					z3 = b3 | 0x400000
				} else {
					z3 = 0xffc00000
				}
			}
			r[in.a], h[in.a] = uint64(z0)|uint64(z1)<<32, uint64(z2)|uint64(z3)<<32
		case opV128Bitselect:
			h := fc.h
			s1, s2, s3 := in.b&(simdSlotMax-1), in.c&(simdSlotMax-1), in.b>>20|(in.c>>20)<<12
			m0, m1 := r[s3], h[s3]
			r[in.a], h[in.a] = r[s1]&m0|r[s2]&^m0, h[s1]&m1|h[s2]&^m1
		case opI32x4MinS, opI32x4MaxS:
			h := fc.h
			x0, x1, y0, y1 := r[in.b], h[in.b], r[in.c], h[in.c]
			a0, a1, a2, a3 := int32(x0), int32(x0>>32), int32(x1), int32(x1>>32)
			b0, b1, b2, b3 := int32(y0), int32(y0>>32), int32(y1), int32(y1>>32)
			if in.op == opI32x4MinS {
				a0, a1, a2, a3 = min(a0, b0), min(a1, b1), min(a2, b2), min(a3, b3)
			} else {
				a0, a1, a2, a3 = max(a0, b0), max(a1, b1), max(a2, b2), max(a3, b3)
			}
			r[in.a] = uint64(uint32(a0)) | uint64(uint32(a1))<<32
			h[in.a] = uint64(uint32(a2)) | uint64(uint32(a3))<<32
		case opI32x4ReplaceLane, opF32x4ReplaceLane:
			h := fc.h
			lo, hi := r[in.b], h[in.b]
			v := uint64(uint32(r[in.c&0xffffff]))
			sh := (in.c >> 24 & 1) * 32
			if in.c>>24&2 == 0 {
				lo = lo&^(0xffffffff<<sh) | v<<sh
			} else {
				hi = hi&^(0xffffffff<<sh) | v<<sh
			}
			r[in.a], h[in.a] = lo, hi
		case opI32x4ExtractLane, opF32x4ExtractLane:
			v := r[in.b]
			if in.c&2 != 0 {
				v = fc.h[in.b]
			}
			r[in.a] = uint64(uint32(v >> (in.c & 1 * 32)))
		case opSIMDShiftImm + 6: // i32x4.shl
			h := fc.h
			s := in.c & 31
			m := uint64(0xffffffff<<s&0xffffffff) * 0x0000000100000001
			r[in.a], h[in.a] = r[in.b]<<s&m, h[in.b]<<s&m
		case opSIMDShiftImm + 7: // i32x4.shr_s
			h := fc.h
			s := in.c & 31
			lo, hi := r[in.b], h[in.b]
			r[in.a], h[in.a] = uint64(uint32(int32(lo)>>s))|uint64(uint32(int32(lo>>32)>>s))<<32,
				uint64(uint32(int32(hi)>>s))|uint64(uint32(int32(hi>>32)>>s))<<32
		case opSIMDShiftImm + 8: // i32x4.shr_u
			h := fc.h
			s := in.c & 31
			m := uint64(0xffffffff>>s) * 0x0000000100000001
			r[in.a], h[in.a] = r[in.b]>>s&m, h[in.b]>>s&m
		case opSIMDShiftImm + 9: // i64x2.shl
			h := fc.h
			s := in.c & 63
			r[in.a], h[in.a] = r[in.b]<<s, h[in.b]<<s
		case opSIMDShiftImm + 10: // i64x2.shr_s
			h := fc.h
			s := in.c & 63
			r[in.a], h[in.a] = uint64(int64(r[in.b])>>s), uint64(int64(h[in.b])>>s)
		case opSIMDShiftImm + 11: // i64x2.shr_u
			h := fc.h
			s := in.c & 63
			r[in.a], h[in.a] = r[in.b]>>s, h[in.b]>>s
		default:
			return pc - 1
		}
	}
}

// fastSIMD runs fast and simdRun alternately until an instruction that
// neither handles, a trap or an exhausted poll budget, with fast's
// conventions (on a trap, pc is after the trapping instruction).
func fastSIMD(fc *fastCtx, code []instr, pc int, r []uint64, mem []byte) int {
	for {
		cf, fp := fc.cf, fc.fp
		pc = fast(fc, code, pc, r, mem)
		if fc.cf != cf || fc.fp != fp {
			// fast called or returned
			code, r = fc.cf.code, fc.s.stack[fc.fp:fc.fp+fc.cf.frameSize]
		}
		if fc.err != nil || fc.budget <= 0 || code[pc].op < opSIMDBase {
			return pc
		}
		pc = simdRun(fc, code, pc, r, fc.h, mem)
		if fc.err != nil {
			return pc + 1
		}
	}
}

// run executes the function whose frame (already entered) is at fp until
// it returns. Results are left at fp...
func (s *Store) run(f *Func, cf *compiledFunc, fp int) error {
	baseFrames := len(s.frames)
	inst := f.inst
	mem := memOf(inst)
	smem := sharedMemOf(inst) // non-nil: mem is a view of a shared memory that other agents may grow
	code := cf.code
	r := s.stack[fp : fp+cf.frameSize]
	var rr []any
	if cf.usesRefs {
		rr = s.refs[fp : fp+cf.frameSize]
	}
	var h []uint64 // v128 high halves
	if cf.usesV128 {
		h = s.hi[fp : fp+cf.frameSize]
	}
	pc := 0
	fc := fastCtx{budget: s.cfg.PollInterval, s: s, base: baseFrames}
	var callee *Func
	var exc *Exception // being thrown (see unwind below)
	for {
		fc.globals, fc.brTable, fc.h = inst.globals, cf.brTable, h
		fc.inst, fc.cf, fc.fp = inst, cf, fp
		pc = fastSIMD(&fc, code, pc, r, mem)
		if fc.cf != cf || fc.fp != fp {
			// fast called or returned: continue in its frame (same instance)
			cf, fp = fc.cf, fc.fp
			code = cf.code
			r = s.stack[fp : fp+cf.frameSize]
			if cf.usesRefs {
				rr = s.refs[fp : fp+cf.frameSize]
			} else {
				rr = nil
			}
			h = fc.h
		}
		if fc.err != nil {
			if fc.err == trap(TrapMemoryOutOfBounds) && smem != nil && smem.refresh() {
				// another agent grew the memory: retry the access
				mem, fc.err = smem.data, nil
				pc--
				continue
			}
			return fc.err
		}
		if fc.budget <= 0 {
			fc.budget = s.cfg.PollInterval
			if err := s.pollAt(inst); err != nil {
				return err
			}
			continue
		}
		if smem != nil && smem.buf.Len() != len(mem) {
			smem.refresh() // growth by another agent
			mem = smem.data
		}
		in := &code[pc]
		if in.op >= opSIMDBase {
			pc = simdRun(&fc, code, pc, r, h, mem)
			if fc.err != nil {
				return fc.err
			}
			continue
		}
		pc++
		switch in.op {
		case opUnreachable:
			return trap(TrapUnreachable)
		case opMovRef:
			rr[in.a] = rr[in.b]
		case opGlobalGetV128:
			g := inst.globals[in.b]
			r[in.a], h[in.a] = g.bits, g.hi
		case opGlobalSetV128:
			g := inst.globals[in.b]
			g.bits, g.hi = r[in.a], h[in.a]
		case opSelectRef:
			if uint32(r[in.c]) == 0 {
				rr[in.a] = rr[in.b]
			}
		case opGlobalGetRef:
			rr[in.a] = inst.globals[in.b].ref
		case opGlobalSetRef:
			inst.globals[in.b].ref = rr[in.a]
		case opRefNull:
			rr[in.a] = nil
		case opRefIsNull:
			r[in.a] = b2u(rr[in.b] == nil)
		case opRefFunc:
			rr[in.a] = inst.funcs[in.b]

		case opMemoryGrow:
			if err := s.bulkPoll(&fc, inst, uint64(uint32(r[in.b]))+uint64(len(mem)>>16)); err != nil {
				return err
			}
			old, ok := inst.mem.Grow(uint32(r[in.b]))
			if ok {
				r[in.a] = uint64(old)
			} else {
				r[in.a] = 0xffffffff
			}
			mem = inst.mem.data
		case opMemoryInit:
			if err := s.bulkPoll(&fc, inst, uint64(uint32(r[in.a+2]))>>16); err != nil {
				return err
			}
			if err := inst.memoryInit(in.b, uint32(r[in.a]), uint32(r[in.a+1]), uint32(r[in.a+2])); err != nil {
				return err
			}
		case opDataDrop:
			inst.data[in.b] = nil

		case opTableGet:
			t := inst.tables[in.c]
			i := uint64(uint32(r[in.b]))
			if i >= uint64(len(t.elems)) {
				return trap(TrapTableOutOfBounds)
			}
			rr[in.a] = t.elems[i]
		case opTableSet:
			t := inst.tables[in.c]
			i := uint64(uint32(r[in.a]))
			if i >= uint64(len(t.elems)) {
				return trap(TrapTableOutOfBounds)
			}
			t.elems[i] = rr[in.a+1]
		case opTableSize:
			r[in.a] = uint64(len(inst.tables[in.c].elems))
		case opTableGrow:
			if err := s.bulkPoll(&fc, inst, (uint64(uint32(r[in.a+1]))+uint64(len(inst.tables[in.c].elems)))>>12); err != nil {
				return err
			}
			t := inst.tables[in.c]
			old, ok := t.grow(uint32(r[in.a+1]), rr[in.a])
			rr[in.a] = nil
			if ok {
				r[in.a] = uint64(old)
			} else {
				r[in.a] = 0xffffffff
			}
		case opTableFill:
			if err := s.bulkPoll(&fc, inst, uint64(uint32(r[in.a+2]))>>12); err != nil {
				return err
			}
			t := inst.tables[in.c]
			i, n := uint64(uint32(r[in.a])), uint64(uint32(r[in.a+2]))
			if i+n > uint64(len(t.elems)) {
				return trap(TrapTableOutOfBounds)
			}
			v := rr[in.a+1]
			for j := i; j < i+n; j++ {
				t.elems[j] = v
			}
		case opTableCopy:
			if err := s.bulkPoll(&fc, inst, uint64(uint32(r[in.a+2]))>>12); err != nil {
				return err
			}
			dt, st := inst.tables[in.b], inst.tables[in.c]
			d, sa, n := uint64(uint32(r[in.a])), uint64(uint32(r[in.a+1])), uint64(uint32(r[in.a+2]))
			if d+n > uint64(len(dt.elems)) || sa+n > uint64(len(st.elems)) {
				return trap(TrapTableOutOfBounds)
			}
			copy(dt.elems[d:d+n], st.elems[sa:sa+n])
		case opTableInit:
			if err := s.bulkPoll(&fc, inst, uint64(uint32(r[in.a+2]))>>12); err != nil {
				return err
			}
			if err := inst.tableInit(in.c, in.b, uint32(r[in.a]), uint32(r[in.a+1]), uint32(r[in.a+2])); err != nil {
				return err
			}
		case opElemDrop:
			inst.dropElem(in.b)

		case opCallIndirect, opCallRef:
			et := inst.module.types[in.b]
			if in.op == opCallRef {
				e := rr[int(in.a)+len(et.Params)]
				if e == nil {
					return trap(TrapNullDeref)
				}
				callee = e.(*Func)
				rr[int(in.a)+len(et.Params)] = nil
			} else {
				t := inst.tables[in.c]
				i := uint64(uint32(r[int(in.a)+len(et.Params)]))
				if i >= uint64(len(t.elems)) {
					return trap(TrapUndefinedElement)
				}
				e := t.elems[i]
				if e == nil {
					return trap(TrapUninitializedElement)
				}
				var ok bool
				if callee, ok = e.(*Func); !ok || !callee.def.subOf(inst.module.defs[in.b]) {
					return trap(TrapIndirectCallType)
				}
			}
			fallthrough
		case opCall:
			if in.op == opCall {
				callee = inst.funcs[in.b]
			}
			if fc.budget--; fc.budget <= 0 {
				fc.budget = s.cfg.PollInterval
				if err := s.pollAt(inst); err != nil {
					return err
				}
			}
			if callee.store != s {
				return &Trap{Code: TrapIndirectCallType, Msg: "function belongs to another agent"}
			}
			if callee.host != nil {
				s.sp = fp + cf.frameSize
				if err := s.callHost(callee, fp+int(in.a)); err != nil {
					if !s.pollAborted {
						if e, ok := err.(*Exception); ok && (e.store == nil || e.store == s) {
							exc = e
							goto unwind
						}
					}
					if s.pollAborted {
						inst.interrupted = true
					}
					return err
				}
				r = s.stack[fp : fp+cf.frameSize]
				if cf.usesRefs {
					rr = s.refs[fp : fp+cf.frameSize]
				}
				if cf.usesV128 {
					h = s.hi[fp : fp+cf.frameSize]
				}
				mem, smem = memOf(inst), sharedMemOf(inst)
				continue
			}
			if callee.inst != nil && callee.inst.interrupted {
				return newTrap(TrapInterrupted)
			}
			ccf := callee.cf
			if ccf == nil {
				var err error
				if ccf, err = callee.compile(); err != nil {
					return err
				}
			}
			if len(s.frames)-baseFrames >= s.cfg.MaxCallDepth || len(s.frames) >= s.cfg.MaxCallDepth*4 {
				return ErrStackOverflow
			}
			if ccf.native != nil && callee.inst == inst && smem == nil {
				// A recognised function implemented in Go (intrinsics.go):
				// arguments at slot a..., results there too. After the depth
				// check, and only if the frame would fit: at the limits the
				// call fails as the interpreted one would.
				nfp := fp + int(in.a)
				if st := s.stack[nfp:]; len(st) >= ccf.nativeSlots && nfp+ccf.frameSize <= s.cfg.MaxStackSlots {
					ok, err := ccf.native(s, &fc, inst, mem, st[:ccf.nativeSlots:ccf.nativeSlots])
					if err != nil {
						return err
					}
					if ok {
						continue
					}
				}
			}
			s.frames = append(s.frames, frame{cf: cf, inst: inst, pc: pc, fp: fp})
			nfp := fp + int(in.a)
			if nfp+ccf.frameSize <= len(s.stack) && !ccf.usesRefs && !ccf.usesV128 {
				if ccf.numLocals > ccf.numParams {
					clear(s.stack[nfp+ccf.numParams : nfp+ccf.numLocals])
				}
			} else if err := s.enter(ccf, nfp); err != nil {
				return err
			}
			cf, code, fp, pc = ccf, ccf.code, nfp, 0
			if callee.inst != inst {
				inst = callee.inst
				mem, smem = memOf(inst), sharedMemOf(inst)
			}
			r = s.stack[fp : fp+cf.frameSize]
			if cf.usesRefs {
				rr = s.refs[fp : fp+cf.frameSize]
			} else {
				rr = nil
			}
			if cf.usesV128 {
				h = s.hi[fp : fp+cf.frameSize]
			} else {
				h = nil
			}
		case opReturnCall, opReturnCallIndirect, opReturnCallRef:
			var np int
			if in.op != opReturnCall {
				np = len(inst.module.types[in.b].Params)
			}
			switch in.op {
			case opReturnCall:
				callee = inst.funcs[in.b]
			case opReturnCallRef:
				e := rr[int(in.a)+np]
				if e == nil {
					return trap(TrapNullDeref)
				}
				callee = e.(*Func)
			default:
				t := inst.tables[in.c]
				i := uint64(uint32(r[int(in.a)+np]))
				if i >= uint64(len(t.elems)) {
					return trap(TrapUndefinedElement)
				}
				e := t.elems[i]
				if e == nil {
					return trap(TrapUninitializedElement)
				}
				var ok bool
				if callee, ok = e.(*Func); !ok || !callee.def.subOf(inst.module.defs[in.b]) {
					return trap(TrapIndirectCallType)
				}
			}
			if fc.budget--; fc.budget <= 0 {
				fc.budget = s.cfg.PollInterval
				if err := s.pollAt(inst); err != nil {
					return err
				}
			}
			// The callee's frame replaces this one: arguments move to
			// slot 0, the frame's other references are dropped.
			np = len(callee.typ.Params)
			a := int(in.a)
			copy(r[:np], r[a:a+np])
			if rr != nil {
				copy(rr[:np], rr[a:a+np])
				clear(rr[np:])
			}
			if h != nil {
				copy(h[:np], h[a:a+np])
			}
			if callee.store != s {
				return &Trap{Code: TrapIndirectCallType, Msg: "function belongs to another agent"}
			}
			if callee.host != nil {
				s.sp = fp + max(cf.frameSize, np)
				if err := s.callHost(callee, fp); err != nil {
					if !s.pollAborted {
						if e, ok := err.(*Exception); ok && (e.store == nil || e.store == s) {
							// The throw happens in the caller's frame, at its call.
							exc = e
							goto unwindCaller
						}
					}
					if s.pollAborted {
						inst.interrupted = true
					}
					return err
				}
				if len(s.frames) == baseFrames {
					return nil
				}
				fr := &s.frames[len(s.frames)-1]
				cf, inst, pc, fp = fr.cf, fr.inst, fr.pc, fr.fp
				*fr = frame{}
				s.frames = s.frames[:len(s.frames)-1]
			} else {
				if callee.inst != nil && callee.inst.interrupted {
					return newTrap(TrapInterrupted)
				}
				ccf := callee.cf
				if ccf == nil {
					var err error
					if ccf, err = callee.compile(); err != nil {
						return err
					}
				}
				if err := s.enter(ccf, fp); err != nil {
					return err
				}
				cf, pc, inst = ccf, 0, callee.inst
			}
			// The callee may belong to another instance (an imported
			// function, or a table or reference from elsewhere): install
			// its memory views like any other frame switch.
			goto install
		case opThrow:
			var err error
			if exc, err = s.newExc(inst.tags[in.b], r[in.a:], rr, h, int(in.a)); err != nil {
				return err
			}
			goto unwind
		case opThrowRef:
			e, _ := rr[in.a].(*Exception)
			if e == nil {
				return trap(TrapNullDeref)
			}
			exc = e
			goto unwind
		case opRethrow:
			exc, _ = rr[in.a].(*Exception)
			if exc == nil {
				return trap(TrapNullDeref)
			}
			goto unwind
		case opRefAsNonNull:
			if rr[in.a] == nil {
				return trap(TrapNullDeref)
			}
		case opBrNull:
			if rr[in.a] == nil {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						fc.budget = s.cfg.PollInterval
						if err := s.pollAt(inst); err != nil {
							return err
						}
					}
				}
				pc = int(in.c)
			}
		case opBrNonNull:
			if rr[in.a] != nil {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						fc.budget = s.cfg.PollInterval
						if err := s.pollAt(inst); err != nil {
							return err
						}
					}
				}
				pc = int(in.c)
			}

		case opReturn:
			if cf.usesRefs {
				clear(rr[cf.numResults:])
			}
			if len(s.frames) == baseFrames {
				return nil
			}
			fr := &s.frames[len(s.frames)-1]
			cf, inst, pc, fp = fr.cf, fr.inst, fr.pc, fr.fp
			*fr = frame{}
			s.frames = s.frames[:len(s.frames)-1]
			goto install

		case opMemoryFill:
			if err := s.bulkPoll(&fc, inst, uint64(uint32(r[in.a+2]))>>16); err != nil {
				return err
			}
			d, v, n := uint64(uint32(r[in.a])), byte(r[in.a+1]), uint64(uint32(r[in.a+2]))
			if d+n > uint64(len(mem)) {
				return trap(TrapMemoryOutOfBounds)
			}
			fill(mem[d:d+n], v)
		case opMemoryCopy:
			if err := s.bulkPoll(&fc, inst, uint64(uint32(r[in.a+2]))>>16); err != nil {
				return err
			}
			d, sa, n := uint64(uint32(r[in.a])), uint64(uint32(r[in.a+1])), uint64(uint32(r[in.a+2]))
			if d+n > uint64(len(mem)) || sa+n > uint64(len(mem)) {
				return trap(TrapMemoryOutOfBounds)
			}
			copy(mem[d:d+n], mem[sa:sa+n])
		case opAtomicLoad, opAtomicStore, opAtomicRMW, opAtomicCmpxchg, opAtomicNotify, opAtomicWait:
			if err := s.atomicOp(inst, in, r, mem); err != nil {
				return err
			}
		case opMemorySize: // shared memory (fast handles the others)
			r[in.a] = uint64(inst.mem.Pages())
		case opI32Popcnt:
			x := uint32(r[in.b])
			r[in.a] = uint64(uint32(bits.OnesCount32(x)))
		case opI64Popcnt:
			x := r[in.b]
			r[in.a] = uint64(bits.OnesCount64(x))
		case opI32TruncF32S:
			x := math.Float32frombits(uint32(r[in.b]))
			t := math.Trunc(float64(x))
			if t != t {
				return trap(TrapInvalidConversion)
			}
			if t <= -2147483649.0 || t >= 2147483648.0 {
				return trap(TrapIntegerOverflow)
			}
			r[in.a] = uint64(uint32(int32(t)))
		case opI32TruncF32U:
			x := math.Float32frombits(uint32(r[in.b]))
			t := math.Trunc(float64(x))
			if t != t {
				return trap(TrapInvalidConversion)
			}
			if t <= -1.0 || t >= 4294967296.0 {
				return trap(TrapIntegerOverflow)
			}
			r[in.a] = uint64(uint32(t))
		case opI32TruncF64S:
			x := math.Float64frombits(r[in.b])
			t := math.Trunc(float64(x))
			if t != t {
				return trap(TrapInvalidConversion)
			}
			if t <= -2147483649.0 || t >= 2147483648.0 {
				return trap(TrapIntegerOverflow)
			}
			r[in.a] = uint64(uint32(int32(t)))
		case opI32TruncF64U:
			x := math.Float64frombits(r[in.b])
			t := math.Trunc(float64(x))
			if t != t {
				return trap(TrapInvalidConversion)
			}
			if t <= -1.0 || t >= 4294967296.0 {
				return trap(TrapIntegerOverflow)
			}
			r[in.a] = uint64(uint32(t))
		case opI64TruncF32S:
			x := math.Float32frombits(uint32(r[in.b]))
			t := math.Trunc(float64(x))
			if t != t {
				return trap(TrapInvalidConversion)
			}
			if t < -9223372036854775808.0 || t >= 9223372036854775808.0 {
				return trap(TrapIntegerOverflow)
			}
			r[in.a] = uint64(int64(t))
		case opI64TruncF32U:
			x := math.Float32frombits(uint32(r[in.b]))
			t := math.Trunc(float64(x))
			if t != t {
				return trap(TrapInvalidConversion)
			}
			if t <= -1.0 || t >= 18446744073709551616.0 {
				return trap(TrapIntegerOverflow)
			}
			r[in.a] = f2u64(t)
		case opI64TruncF64S:
			x := math.Float64frombits(r[in.b])
			t := math.Trunc(x)
			if t != t {
				return trap(TrapInvalidConversion)
			}
			if t < -9223372036854775808.0 || t >= 9223372036854775808.0 {
				return trap(TrapIntegerOverflow)
			}
			r[in.a] = uint64(int64(t))
		case opI64TruncF64U:
			x := math.Float64frombits(r[in.b])
			t := math.Trunc(x)
			if t != t {
				return trap(TrapInvalidConversion)
			}
			if t <= -1.0 || t >= 18446744073709551616.0 {
				return trap(TrapIntegerOverflow)
			}
			r[in.a] = f2u64(t)
		case opF32ConvertI64U:
			x := r[in.b]
			r[in.a] = uint64(math.Float32bits(u64tof32(x)))
		case opF64ConvertI64U:
			x := r[in.b]
			r[in.a] = math.Float64bits(u64tof64(x))
		case opI32TruncSatF32U:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = uint64(satU32(float64(x)))
		case opI32TruncSatF64U:
			x := math.Float64frombits(r[in.b])
			r[in.a] = uint64(satU32(x))
		case opI64TruncSatF32S:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = uint64(satI64(float64(x)))
		case opI64TruncSatF32U:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = satU64(float64(x))
		case opI64TruncSatF64S:
			x := math.Float64frombits(r[in.b])
			r[in.a] = uint64(satI64(x))
		case opI64TruncSatF64U:
			x := math.Float64frombits(r[in.b])
			r[in.a] = satU64(x)
		case opF32Ceil:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = uint64(math.Float32bits(quiet32(float32(math.Ceil(float64(x))))))
		case opF32Floor:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = uint64(math.Float32bits(quiet32(float32(math.Floor(float64(x))))))
		case opF32Trunc:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = uint64(math.Float32bits(quiet32(float32(math.Trunc(float64(x))))))
		case opF32Nearest:
			x := math.Float32frombits(uint32(r[in.b]))
			r[in.a] = uint64(math.Float32bits(quiet32(float32(math.RoundToEven(float64(x))))))
		case opF64Ceil:
			x := math.Float64frombits(r[in.b])
			r[in.a] = math.Float64bits(quiet64(math.Ceil(x)))
		case opF64Floor:
			x := math.Float64frombits(r[in.b])
			r[in.a] = math.Float64bits(quiet64(math.Floor(x)))
		case opF64Trunc:
			x := math.Float64frombits(r[in.b])
			r[in.a] = math.Float64bits(quiet64(math.Trunc(x)))
		case opF64Nearest:
			x := math.Float64frombits(r[in.b])
			r[in.a] = math.Float64bits(quiet64(math.RoundToEven(x)))
		case opF32Min:
			x, y := math.Float32frombits(uint32(r[in.b])), math.Float32frombits(uint32(r[in.c]))
			r[in.a] = uint64(math.Float32bits(fmin32(x, y)))
		case opF32Max:
			x, y := math.Float32frombits(uint32(r[in.b])), math.Float32frombits(uint32(r[in.c]))
			r[in.a] = uint64(math.Float32bits(fmax32(x, y)))
		case opF64Min:
			x, y := math.Float64frombits(r[in.b]), math.Float64frombits(r[in.c])
			r[in.a] = math.Float64bits(fmin64(x, y))
		case opF64Max:
			x, y := math.Float64frombits(r[in.b]), math.Float64frombits(r[in.c])
			r[in.a] = math.Float64bits(fmax64(x, y))
		case opMemSel:
			var err error
			if pc, err = s.memSel(&fc, inst, cf, pc, r, h); err != nil {
				return err
			}
		case opSat64:
			r[in.a] = sat32(r[in.b])
		case opMemorySizeX:
			m := inst.memAt(in.c)
			m.refresh()
			r[in.a] = uint64(len(m.data) / PageSize)
		case opMemoryGrowX:
			v, err := s.memGrowX(&fc, inst, in.c, uint32(r[in.b]))
			if err != nil {
				return err
			}
			r[in.a] = v
			// Memory in.c may be memory 0 too (one memory imported twice):
			// mem must not keep the view from before the growth.
			mem = memOf(inst)
		case opMemoryFillX, opMemoryCopyX, opMemoryInitX:
			if err := s.memBulkX(&fc, inst, in, r); err != nil {
				return err
			}
		case opBrOnCast, opBrOnCastFail:
			t := ValType(cf.brTable[in.b]) | ValType(cf.brTable[in.b+1])<<32
			if refMatches(rr[in.a], t, inst.module.heapDef(t)) == (in.op == opBrOnCast) {
				if int(in.c) < pc {
					if fc.budget--; fc.budget <= 0 {
						fc.budget = s.cfg.PollInterval
						if err := s.pollAt(inst); err != nil {
							return err
						}
					}
				}
				pc = int(in.c)
			}
		default:
			if in.op >= opGCFirst && in.op <= opGCLast {
				if err := s.gcOp(&fc, inst, in, r, rr, h); err != nil {
					return err
				}
				continue
			}
			return &ErrInternal{Panic: "wasm: bad opcode"}
		}
		continue
	unwindCaller:
		// A tail-called host function threw: its frame was this one, so
		// the exception surfaces at the caller's call instruction.
		if cf.usesRefs {
			clear(rr)
		}
		if len(s.frames) == baseFrames {
			return exc
		}
		{
			fr := &s.frames[len(s.frames)-1]
			cf, inst, pc, fp = fr.cf, fr.inst, fr.pc, fr.fp
			*fr = frame{}
			s.frames = s.frames[:len(s.frames)-1]
		}
	unwind:
		{
			fr, ok, err := s.unwind(&fc, exc, frame{cf: cf, inst: inst, pc: pc, fp: fp}, baseFrames)
			if err != nil {
				return err
			}
			if !ok {
				return exc
			}
			exc = nil
			cf, inst, pc, fp = fr.cf, fr.inst, fr.pc, fr.fp
		}
	install:
		// Every frame switch that may change the instance (return,
		// tail calls, exception unwinding) lands here, so that mem and
		// smem always describe inst's memory 0: the slow path's refresh,
		// retry and memory.size must never see another instance's memory.
		code = cf.code
		mem, smem = memOf(inst), sharedMemOf(inst)
		r = s.stack[fp : fp+cf.frameSize]
		if cf.usesRefs {
			rr = s.refs[fp : fp+cf.frameSize]
		} else {
			rr = nil
		}
		if cf.usesV128 {
			h = s.hi[fp : fp+cf.frameSize]
		} else {
			h = nil
		}
	}
}

func fill(b []byte, v byte) {
	if len(b) == 0 {
		return
	}
	b[0] = v
	for n := 1; n < len(b); n *= 2 {
		copy(b[n:], b[:n])
	}
}

const (
	canonNaN32 = 0x7fc00000
	canonNaN64 = 0x7ff8000000000000
)

// quiet32 and quiet64 set the quiet bit of a NaN result: the Go fallbacks
// of math.Ceil/Floor/Trunc/RoundToEven pass signaling NaNs through on
// platforms without a hardware instruction for them (386).
func quiet32(x float32) float32 {
	if x != x {
		return math.Float32frombits(math.Float32bits(x) | 1<<22)
	}
	return x
}

func quiet64(x float64) float64 {
	if x != x {
		return math.Float64frombits(math.Float64bits(x) | 1<<51)
	}
	return x
}

func fmin32(x, y float32) float32 {
	if x != x || y != y {
		return math.Float32frombits(canonNaN32)
	}
	if x == y {
		return math.Float32frombits(math.Float32bits(x) | math.Float32bits(y))
	}
	if x < y {
		return x
	}
	return y
}

func fmax32(x, y float32) float32 {
	if x != x || y != y {
		return math.Float32frombits(canonNaN32)
	}
	if x == y {
		return math.Float32frombits(math.Float32bits(x) & math.Float32bits(y))
	}
	if x > y {
		return x
	}
	return y
}

func fmin64(x, y float64) float64 {
	if x != x || y != y {
		return math.Float64frombits(canonNaN64)
	}
	if x == y {
		return math.Float64frombits(math.Float64bits(x) | math.Float64bits(y))
	}
	if x < y {
		return x
	}
	return y
}

func fmax64(x, y float64) float64 {
	if x != x || y != y {
		return math.Float64frombits(canonNaN64)
	}
	if x == y {
		return math.Float64frombits(math.Float64bits(x) & math.Float64bits(y))
	}
	if x > y {
		return x
	}
	return y
}

// f2u64 converts an in-range (0 <= t < 2^64) integral float to uint64.
func f2u64(t float64) uint64 {
	if t >= 9223372036854775808.0 {
		return uint64(int64(t-9223372036854775808.0)) | 1<<63
	}
	return uint64(int64(t))
}

// u64tof32 and u64tof64 round a uint64 to nearest even exactly once.
func u64tof32(x uint64) float32 {
	if int64(x) >= 0 {
		return float32(int64(x))
	}
	y := x>>1 | x&1
	return float32(int64(y)) * 2
}

func u64tof64(x uint64) float64 {
	if int64(x) >= 0 {
		return float64(int64(x))
	}
	y := x>>1 | x&1
	return float64(int64(y)) * 2
}

func satI32(x float64) int32 {
	switch {
	case x != x:
		return 0
	case x <= math.MinInt32:
		return math.MinInt32
	case x >= math.MaxInt32:
		return math.MaxInt32
	}
	return int32(x)
}

func satU32(x float64) uint32 {
	switch {
	case x != x || x <= 0:
		return 0
	case x >= math.MaxUint32:
		return math.MaxUint32
	}
	return uint32(x)
}

func satI64(x float64) int64 {
	switch {
	case x != x:
		return 0
	case x <= -9223372036854775808.0:
		return math.MinInt64
	case x >= 9223372036854775808.0:
		return math.MaxInt64
	}
	return int64(x)
}

func satU64(x float64) uint64 {
	switch {
	case x != x || x <= 0:
		return 0
	case x >= 18446744073709551616.0:
		return math.MaxUint64
	}
	return f2u64(math.Trunc(x))
}

// CheckResults reports whether res are valid results of host function f
// (count, types, and reference values matching possibly concrete,
// non-nullable result types). The JS bindings call it before returning,
// to throw a catchable TypeError instead of the uncatchable error the
// engine raises for bad host results.
func (f *Func) CheckResults(res []Value) error {
	t := f.typ
	if len(res) != len(t.Results) {
		return errHostResults
	}
	for i, rt := range t.Results {
		v := res[i]
		if !sameValType(v.Type, rt) {
			return errHostResults
		}
		if rt.IsRef() && f.def != nil && i < len(f.def.results) {
			if _, err := f.store.importRef(rt, v.Ref, f.def.results[i].def); err != nil {
				return err
			}
		}
	}
	return nil
}
