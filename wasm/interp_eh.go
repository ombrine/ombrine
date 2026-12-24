package wasm

// Exception unwinding. Handlers are found by the IR pc of the raising
// instruction (pc-1: the throw, or the call whose callee threw) in each
// frame's handler table; frames without a matching handler are popped.

// newExc creates the exception thrown by throw: the payload is in the
// consecutive slots starting at a (vals = r[a:]).
func (s *Store) newExc(tag *Tag, vals []uint64, rr []any, h []uint64, a int) *Exception {
	ps := tag.typ.Params
	e := &Exception{tag: tag, payload: make([]Value, len(ps))}
	for i, p := range ps {
		v := Value{Type: p}
		switch {
		case p.IsRef():
			v.Ref = rr[a+i]
		case p == V128:
			v.Bits, v.Hi = vals[i], h[a+i]
		default:
			v.Bits = vals[i]
		}
		e.payload[i] = v
	}
	return e
}

// unwind searches cur and then the frames below it (down to baseFrames)
// for a handler of exc. On success the frames above the handler's are
// popped, the payload is stored and the returned frame continues at the
// landing pad.
func (s *Store) unwind(exc *Exception, cur frame, baseFrames int) (frame, bool) {
	for {
		cf := cur.cf
		if len(cf.handlers) > 0 {
			if cc := cf.findCatch(cur.inst, exc, uint32(cur.pc-1)); cc != nil {
				s.land(exc, cc, cur.fp)
				cur.pc = int(cc.pad)
				return cur, true
			}
		}
		if cf.usesRefs {
			end := min(cur.fp+cf.frameSize, len(s.refs))
			if cur.fp < end {
				clear(s.refs[cur.fp:end])
			}
		}
		if len(s.frames) <= baseFrames {
			return cur, false
		}
		fr := &s.frames[len(s.frames)-1]
		cur = *fr
		*fr = frame{}
		s.frames = s.frames[:len(s.frames)-1]
	}
}

// findCatch returns the catch clause of cf that handles exc raised at pc.
func (cf *compiledFunc) findCatch(inst *Instance, exc *Exception, pc uint32) *catchClause {
	hs := cf.handlers
	hi := -1
	for i := len(hs) - 1; i >= 0; i-- { // innermost first: later starts are nested deeper
		if hs[i].start <= pc && pc < hs[i].end {
			hi = i
			break
		}
	}
	for steps := 0; hi >= 0 && steps <= len(hs); steps++ {
		h := &hs[hi]
		for j := range h.catches {
			cc := &h.catches[j]
			if cc.tag < 0 || (int(cc.tag) < len(inst.tags) && inst.tags[cc.tag] == exc.tag) {
				return cc
			}
		}
		hi = int(h.parent)
	}
	return nil
}

// land stores the payload of exc (and the exception itself where the
// clause wants it) into the frame at fp.
func (s *Store) land(exc *Exception, cc *catchClause, fp int) {
	base := fp + int(cc.slot)
	n := 0
	if cc.tag >= 0 {
		n = len(exc.payload)
	}
	need := base + n + 1
	if cc.exnSlot >= 0 {
		need = max(need, fp+int(cc.exnSlot)+1)
	}
	s.ensureRefs(need)
	for i := 0; i < n; i++ {
		v := &exc.payload[i]
		switch {
		case v.Type.IsRef():
			s.refs[base+i] = v.Ref
		case v.Type == V128:
			s.ensureHi(base + i + 1)
			s.stack[base+i], s.hi[base+i] = v.Bits, v.Hi
		default:
			s.stack[base+i] = v.Bits
		}
	}
	if cc.ref {
		s.refs[base+n] = exc
	}
	if cc.exnSlot >= 0 {
		s.refs[fp+int(cc.exnSlot)] = exc
	}
}
