package sir

// Uniformity (lane-invariance) analysis.
//
// A web is uniform when it holds the same value in every lane that reads
// it: constants, uniform loads and pure expressions of uniform webs. A web
// with one definition and no other value source can be computed in any
// control context (its definition dominates every use). A web with several
// definitions (a loop counter, a variable assigned in branches) is uniform
// only when all its definitions sit in uniform control flow: every
// enclosing If has a uniform condition and no enclosing Loop has a Break or
// Continue under a non-uniform condition.
//
// Uniform single-definition webs whose operands are hoistable are computed
// once per batch in a scalar prologue ("hoisted"); the other uniform webs
// are computed by scalar instructions in place.

func (o *optim) uniformity() (uni, hoist []bool) {
	code := o.code
	n := o.w.n
	st := tstruct(code)
	uni = make([]bool, n)
	defsOf := make([][]int32, n)
	for pc := range code {
		code[pc].forDefs(func(q *int32) { defsOf[*q] = append(defsOf[*q], int32(pc)) })
	}
	for x := 0; x < n; x++ {
		if o.w.isIn[x] || o.w.isOut[x] || len(defsOf[x]) == 0 {
			continue
		}
		ok := true
		for _, pc := range defsOf[x] {
			in := &code[pc]
			k := in.kind()
			if in.tex != nil || (k != kPure && k != kUniform) {
				ok = false
				break
			}
		}
		uni[x] = ok
	}
	uniCF := make([]bool, len(code))
	for pc := range code {
		uniCF[pc] = true
	}
	// Per iteration, in linear order (constructs open before their
	// contents): uniPath[c] = every construct from c outwards is uniform;
	// nu[c] = nearest enclosing-or-self non-uniform construct (-1 none).
	uniPath := make([]bool, len(code))
	nu := make([]int32, len(code))
	refresh := func() {
		for pc := range code {
			if op := code[pc].op; op != If && op != Loop {
				continue
			}
			e := st.encl[pc]
			outer, outerNU := true, int32(-1)
			if e >= 0 {
				outer, outerNU = uniPath[e], nu[e]
			}
			uniPath[pc] = uniCF[pc] && outer
			if !uniCF[pc] {
				nu[pc] = int32(pc)
			} else {
				nu[pc] = outerNU
			}
		}
	}
	ctrlUniform := func(pc int32) bool {
		e := st.encl[pc]
		return e < 0 || uniPath[e]
	}
	converged := false
	for iter := 0; iter < 64; iter++ {
		changed := false
		refresh()
		for x := 0; x < n; x++ {
			if !uni[x] {
				continue
			}
			multi := len(defsOf[x]) > 1
			for _, pc := range defsOf[x] {
				in := &code[pc]
				bad := false
				in.forUses(func(q *int32) {
					if !uni[*q] {
						bad = true
					}
				})
				if bad || (multi && !ctrlUniform(pc)) {
					uni[x] = false
					changed = true
					break
				}
			}
		}
		for pc := range code {
			in := &code[pc]
			switch in.op {
			case If:
				if uniCF[pc] && !uni[in.a] {
					uniCF[pc] = false
					changed = true
				}
			case Break, Continue:
				// A non-uniform If between the jump and its loop (it opens
				// after the loop, so its index is larger) makes the loop's
				// exits divergent.
				lp := st.match[pc]
				if uniCF[lp] && st.encl[pc] >= 0 && nu[st.encl[pc]] > lp {
					uniCF[lp] = false
					changed = true
				}
			}
		}
		if !changed {
			converged = true
			break
		}
	}
	if !converged {
		// Conservative fallback: only single-definition webs (no control
		// dependence), recomputed to a fixpoint over operands.
		for x := 0; x < n; x++ {
			if len(defsOf[x]) != 1 {
				uni[x] = false
			}
		}
		for pc := range code {
			in := &code[pc]
			if in.dst >= 0 && in.tex == nil && uni[in.dst] {
				in.forUses(func(q *int32) {
					if !uni[*q] {
						uni[in.dst] = false
					}
				})
			}
		}
	}
	hoist = make([]bool, n)
	for pc := range code {
		in := &code[pc]
		if !in.singleDef() || !uni[in.dst] || len(defsOf[in.dst]) != 1 {
			continue
		}
		ok := true
		in.forUses(func(q *int32) {
			if !hoist[*q] {
				ok = false
			}
		})
		hoist[in.dst] = ok
	}
	return uni, hoist
}

// uniformOutputs makes an output web uniform and hoisted when its only
// definition is a pure or uniform-load instruction of hoisted operands at
// top level, before any conditional Ret: every lane then ends with that
// value (lanes that never get there are discarded or outside the batch).
// Its output row becomes a splat row filled with the prologue (a solid
// colour fragment shader then runs no per-lane work at all).
func (o *optim) uniformOutputs(uni, hoist []bool) {
	code := o.code
	st := tstruct(code)
	seenRet := false
	for pc := range code {
		in := &code[pc]
		if in.op == Ret && st.encl[pc] >= 0 {
			seenRet = true
		}
		if st.encl[pc] >= 0 || seenRet || !in.singleDef() {
			continue
		}
		v := in.dst
		if !o.w.isOut[v] || o.w.isIn[v] || uni[v] || o.a.ndef[v] != 1 {
			continue
		}
		if k := in.kind(); k != kPure && k != kUniform {
			continue
		}
		ok := true
		in.forUses(func(q *int32) {
			if !hoist[*q] {
				ok = false
			}
		})
		if ok {
			uni[v], hoist[v] = true, true
		}
	}
}
