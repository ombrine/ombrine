package wasm

import (
	"browser/wasm/internal/wazero/leb128"
)

var errBadConst = &LinkError{Msg: "bad constant"}

// evalConstGC evaluates a 0xfb-prefixed constant instruction (sub) of a
// validated constant expression.
func (inst *Instance) evalConstGC(sub uint32, d []byte, pc int, st []Value) ([]Value, int, error) {
	u32 := func() (uint32, error) {
		v, n, err := leb128.LoadUint32(d[pc:])
		if err != nil {
			return 0, errBadConst
		}
		pc += int(n)
		return v, nil
	}
	pop := func(n int) ([]Value, error) {
		if n < 0 || n > len(st) {
			return nil, errBadConst
		}
		vs := st[len(st)-n:]
		st = st[:len(st)-n]
		return vs, nil
	}
	s := inst.store
	m := inst.module
	switch sub {
	case 0, 1: // struct.new, struct.new_default
		ti, err := u32()
		if err != nil || uint64(ti) >= uint64(len(m.defs)) || m.defs[ti].kind != compStruct {
			return nil, pc, errBadConst
		}
		def := m.defs[ti]
		obj, err := s.newStruct(def)
		if err != nil {
			return nil, pc, err
		}
		if sub == 0 {
			vs, err := pop(len(def.fields))
			if err != nil {
				return nil, pc, err
			}
			for i := range def.fields {
				f := &def.fields[i]
				p := def.pos[i]
				switch {
				case f.t.IsRef():
					obj.refs[p] = vs[i].Ref
				case f.t == V128:
					obj.num[p], obj.num[p+1] = vs[i].Bits, vs[i].Hi
				default:
					obj.num[p] = packField(f, vs[i].Bits)
				}
			}
		}
		st = append(st, Value{Type: ConcreteRef(ti, false), Ref: obj})
	case 6, 7, 8: // array.new, array.new_default, array.new_fixed
		ti, err := u32()
		if err != nil || uint64(ti) >= uint64(len(m.defs)) || m.defs[ti].kind != compArray {
			return nil, pc, errBadConst
		}
		def := m.defs[ti]
		var n uint64
		var init Value
		var fixed []Value
		switch sub {
		case 6:
			vs, err := pop(2)
			if err != nil {
				return nil, pc, err
			}
			init, n = vs[0], uint64(uint32(vs[1].Bits))
		case 7:
			vs, err := pop(1)
			if err != nil {
				return nil, pc, err
			}
			n = uint64(uint32(vs[0].Bits))
		case 8:
			k, err := u32()
			if err != nil {
				return nil, pc, err
			}
			if fixed, err = pop(int(k)); err != nil {
				return nil, pc, err
			}
			n = uint64(k)
		}
		if n >= 1<<16 {
			if err := s.poll(); err != nil {
				return nil, pc, err
			}
		}
		arr, err := s.newArray(def, n)
		if err != nil {
			return nil, pc, err
		}
		switch {
		case sub == 6 && arr.r != nil:
			for i := range arr.r {
				if i > 0 && i&0xffff == 0 {
					if err := s.poll(); err != nil {
						return nil, pc, err
					}
				}
				arr.r[i] = init.Ref
			}
		case sub == 6:
			const chunk = 1 << 16
			for off := uint64(0); off < n; off += chunk {
				if off > 0 {
					if err := s.poll(); err != nil {
						return nil, pc, err
					}
				}
				arr.fillNum(off, min(chunk, n-off), init.Bits, init.Hi)
			}
		case sub == 8:
			for i, v := range fixed {
				if arr.r != nil {
					arr.r[i] = v.Ref
				} else {
					arr.setNum(uint64(i), v.Bits, v.Hi)
				}
			}
		}
		st = append(st, Value{Type: ConcreteRef(ti, false), Ref: arr})
	case 26, 27: // any.convert_extern, extern.convert_any
		vs, err := pop(1)
		if err != nil {
			return nil, pc, err
		}
		v := vs[0].Ref
		if sub == 26 {
			switch x := v.(type) {
			case nil, I31:
			case *Struct:
				if x == nil || x.store != s {
					v = hostAny{v}
				}
			case *Array:
				if x == nil || x.store != s {
					v = hostAny{v}
				}
			default:
				v = hostAny{v}
			}
			st = append(st, Value{Type: AnyRef, Ref: v})
		} else {
			if hv, ok := v.(hostAny); ok {
				v = hv.v
			}
			st = append(st, Value{Type: ExternRef, Ref: v})
		}
	case 28: // ref.i31
		vs, err := pop(1)
		if err != nil {
			return nil, pc, err
		}
		st = append(st, Value{Type: RefType(I31Ref, false), Ref: i31Of(uint32(vs[0].Bits))})
	default:
		return nil, pc, errBadConst
	}
	return st, pc, nil
}
