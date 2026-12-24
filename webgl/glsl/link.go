package glsl

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"browser/webgl/sir"
)

// linkLayout is the program-wide interface layout used by lowering.
type linkLayout struct {
	uoff      map[string]int // default-block uniform variable -> first word
	uwords    int
	uniforms  []sir.Uniform
	blockIdx  map[string]int // block name -> first block index
	blocks    []sir.Block
	attribLoc map[string]int
	varySlot  map[string]int // flattened varying name -> slot
}

type linker struct {
	log  strings.Builder
	errs int
	lim  *Limits
}

func (k *linker) errorf(format string, args ...any) {
	k.errs++
	if k.errs <= maxLogMessages {
		fmt.Fprintf(&k.log, "ERROR: Linking: "+format+"\n", args...)
	}
}

func linkProgram(vs, fs *Shader, o *LinkOptions) (out *Linked) {
	out = &Linked{}
	k := &linker{}
	defer func() {
		if r := recover(); r != nil {
			le, ok := r.(linkErr)
			switch {
			case ok:
				k.errorf("%s", le.msg)
			case isTooBig(r):
				k.errorf("program too large after inlining")
			default:
				if debugPanics {
					panic(r)
				}
				k.errorf("internal linker error: %v", r)
			}
			*out = Linked{Log: k.log.String()}
		}
	}()
	if vs == nil || fs == nil || !vs.OK || !fs.OK || vs.unit == nil || fs.unit == nil {
		k.errorf("attached shaders must be compiled successfully")
		out.Log = k.log.String()
		return out
	}
	if vs.Stage != sir.Vertex || fs.Stage != sir.Fragment {
		k.errorf("a vertex and a fragment shader are required")
		out.Log = k.log.String()
		return out
	}
	k.lim = &vs.opts.Limits
	vu, fu := vs.unit, fs.unit
	if vu.version != fu.version {
		k.errorf("Versions of linked shaders have a difference.")
		out.Log = k.log.String()
		return out
	}
	lk := &linkLayout{uoff: map[string]int{}, blockIdx: map[string]int{}, attribLoc: map[string]int{}, varySlot: map[string]int{}}
	k.matchVaryings(vu, fu, lk)
	k.matchUniforms(vu, fu, out, lk)
	k.matchBlocks(vu, fu, out, lk)
	k.assignAttribs(vu, o, out, lk)
	k.fragOutputs(fu, out)
	k.checkPacking(vu, fu)
	if k.errs > 0 {
		out.Log = k.log.String()
		return out
	}
	vp := lowerStage(vu, lk)
	fp := lowerStage(fu, lk)
	k.transformFeedback(vu, vp, o, out)
	if k.errs > 0 {
		*out = Linked{Log: k.log.String()}
		return out
	}
	out.OK = true
	out.VS, out.FS = vp, fp
	out.UniformWords = lk.uwords
	out.Log = k.log.String()
	return out
}

func isTooBig(r any) bool { _, ok := r.(tooBig); return ok }

// ---- type comparison across stages ----

func sameType(a, b Type) bool {
	if a.base != b.base || a.rows != b.rows || a.cols != b.cols || a.arr != b.arr {
		return false
	}
	if a.st != nil || b.st != nil {
		if a.st == nil || b.st == nil || a.st.name != b.st.name || len(a.st.fields) != len(b.st.fields) {
			return false
		}
		for i := range a.st.fields {
			fa, fb := a.st.fields[i], b.st.fields[i]
			if fa.name != fb.name || !sameType(fa.t, fb.t) || fa.prec != fb.prec {
				return false
			}
		}
	}
	return true
}

func sameTypeNoPrec(a, b Type) bool {
	if a.base != b.base || a.rows != b.rows || a.cols != b.cols || a.arr != b.arr {
		return false
	}
	if a.st != nil || b.st != nil {
		if a.st == nil || b.st == nil || a.st.name != b.st.name || len(a.st.fields) != len(b.st.fields) {
			return false
		}
		for i := range a.st.fields {
			fa, fb := a.st.fields[i], b.st.fields[i]
			if fa.name != fb.name || !sameTypeNoPrec(fa.t, fb.t) {
				return false
			}
		}
	}
	return true
}

// ---- varyings ----

// flatVar is one interface leaf variable (struct varyings are split).
type flatVar struct {
	name string
	t    Type
	off  int // first unified leaf in the variable
}

func flattenIface(v *variable) []flatVar {
	if v.t.st == nil {
		return []flatVar{{name: v.name, t: v.t}}
	}
	var out []flatVar
	off := 0
	for _, f := range v.t.st.fields {
		out = append(out, flatVar{name: v.name + "." + f.name, t: f.t, off: off})
		off += f.t.scalars()
	}
	return out
}

func (k *linker) matchVaryings(vu, fu *unit, lk *linkLayout) {
	outs := map[string]*variable{}
	slot := 0
	for _, v := range vu.vars {
		if v.storage == sqVaryingOut {
			outs[v.name] = v
			for _, f := range flattenIface(v) {
				lk.varySlot[f.name] = slot
				slot++
			}
		}
	}
	for _, v := range fu.vars {
		if v.storage != sqVaryingIn {
			continue
		}
		o := outs[v.name]
		if o == nil {
			if v.active {
				k.errorf("Fragment shader input '%s' is not declared in the vertex shader", v.name)
			}
			continue
		}
		if !sameTypeNoPrec(o.t, v.t) {
			k.errorf("Types of varying '%s' differ between the vertex and fragment shaders", v.name)
			continue
		}
		if fu.version == 300 && (o.interp == interpFlat) != (v.interp == interpFlat) {
			k.errorf("Interpolation qualifiers of varying '%s' differ between shaders", v.name)
		}
		if fu.version == 100 {
			vi := o.invariant || vu.invariantAll
			fi := v.invariant
			if vi != fi {
				k.errorf("Invariance of varying '%s' differs between shaders", v.name)
			}
		}
	}
	if fu.version == 100 {
		inv := func(u *unit, name string) bool {
			v := u.builtinVars[name]
			return v != nil && v.invariant || (u.invariantAll && u.stage == stVertex)
		}
		if inv(fu, "gl_FragCoord") && !inv(vu, "gl_Position") {
			k.errorf("gl_FragCoord can only be declared invariant if and only if gl_Position is declared invariant")
		}
		if inv(fu, "gl_PointCoord") && !inv(vu, "gl_PointSize") {
			k.errorf("gl_PointCoord can only be declared invariant if and only if gl_PointSize is declared invariant")
		}
	}
}

// ---- uniforms ----

func isDefaultUniform(v *variable) bool {
	return (v.storage == sqUniform && v.block == nil) || v.storage == sqBuiltinUniform
}

func (k *linker) matchUniforms(vu, fu *unit, out *Linked, lk *linkLayout) {
	vmap := map[string]*variable{}
	for _, v := range vu.vars {
		if v.storage == sqUniform {
			vmap[v.name] = v
		}
	}
	for _, v := range fu.vars {
		if v.storage != sqUniform {
			continue
		}
		o := vmap[v.name]
		if o == nil {
			continue
		}
		if (o.block == nil) != (v.block == nil) {
			k.errorf("Uniform '%s' is declared differently in the vertex and fragment shaders", v.name)
			continue
		}
		if o.block != nil {
			continue // checked with blocks
		}
		if !sameTypeNoPrec(o.t, v.t) {
			k.errorf("Types of uniform '%s' differ between the vertex and fragment shaders", v.name)
			continue
		}
		if !sameType(o.t, v.t) || o.prec != v.prec {
			k.errorf("Precisions of uniform '%s' differ between the vertex and fragment shaders", v.name)
		}
	}
	// Layout: active uniforms of either stage, VS order first.
	type entry struct {
		v      *variable
		vsUsed bool
	}
	var order []*variable
	seen := map[string]bool{}
	add := func(u *unit) {
		for _, v := range u.vars {
			if isDefaultUniform(v) && v.active && !seen[v.name] {
				seen[v.name] = true
				order = append(order, v)
			}
		}
		if dr := u.builtinVars["gl_DepthRange"]; dr != nil && dr.active && !seen[dr.name] {
			seen[dr.name] = true
			order = append(order, dr)
		}
	}
	add(vu)
	add(fu)
	cache := map[layoutKey]*tlayout{}
	for _, v := range order {
		lay := layoutOf(v.t, cache)
		lk.uoff[v.name] = lk.uwords
		base := lk.uwords
		lk.uwords += lay.nU
		if lk.uwords > 1<<16 {
			panic(linkErr{"too many uniforms"})
		}
		for _, leaf := range flattenUniform(v.name, v.t, 0, cache) {
			su := sir.Uniform{Name: leaf.name, Type: leaf.t.sirType(), Array: leaf.t.arr, Offset: base + leaf.off, Stride: leaf.t.elem().components()}
			if leaf.t.base.isSampler() {
				su.Stride = 1
			}
			lk.uniforms = append(lk.uniforms, su)
			// Built-in uniforms (gl_DepthRange.near/far/diff) are reported
			// as active uniforms like ANGLE does; the api fills them.
			name := leaf.name
			size := 1
			if leaf.t.arr > 0 {
				name += "[0]"
				size = leaf.t.arr
			}
			out.Uniforms = append(out.Uniforms, ActiveUniform{
				Name: name, Type: leaf.t.sirType(), Size: size, Precision: int(leaf.prec(v)),
				Offset: su.Offset, Stride: su.Stride, BlockIndex: -1, BlockOffset: -1, ArrayStride: -1, MatrixStride: -1,
			})
		}
	}
}

type uleaf struct {
	name  string
	t     Type // basic type (maybe array)
	off   int  // unified offset
	fprec precision
}

func (u uleaf) prec(v *variable) precision {
	if u.fprec != precNone {
		return u.fprec
	}
	return v.prec
}

// flattenUniform splits a uniform into basic-typed leaves with GL names.
func flattenUniform(name string, t Type, off int, cache map[layoutKey]*tlayout) []uleaf {
	if t.st == nil {
		return []uleaf{{name: name, t: t, off: off}}
	}
	var out []uleaf
	n := 1
	if t.arr > 0 {
		n = t.arr
	}
	el := t.elem()
	elay := layoutOf(el, cache)
	for i := 0; i < n; i++ {
		prefix := name
		if t.arr > 0 {
			prefix = name + "[" + strconv.Itoa(i) + "]"
		}
		o := off + i*elay.nU
		for _, f := range el.st.fields {
			sub := flattenUniform(prefix+"."+f.name, f.t, o, cache)
			if f.t.st == nil {
				for j := range sub {
					sub[j].fprec = f.prec
				}
			}
			out = append(out, sub...)
			o += layoutOf(f.t, cache).nU
		}
	}
	return out
}

// ---- uniform blocks ----

func sameBlock(a, b *ifaceBlock) bool {
	if a.arr != b.arr || len(a.members) != len(b.members) {
		return false
	}
	la, lb := a.layout == layoutStd140, b.layout == layoutStd140
	if la != lb {
		return false
	}
	for i := range a.members {
		ma, mb := a.members[i], b.members[i]
		if ma.name != mb.name || !sameType(ma.t, mb.t) || ma.prec != mb.prec || (ma.rowMajor != mb.rowMajor && (ma.t.isMatrix() || ma.t.elem().isMatrix())) {
			return false
		}
	}
	return true
}

func (k *linker) matchBlocks(vu, fu *unit, out *Linked, lk *linkLayout) {
	vb := map[string]*ifaceBlock{}
	for _, b := range vu.blocks {
		vb[b.name] = b
	}
	fb := map[string]*ifaceBlock{}
	for _, b := range fu.blocks {
		fb[b.name] = b
		if o := vb[b.name]; o != nil {
			if !sameBlock(o, b) || o.inst != b.inst && (o.inst == "" || b.inst == "") {
				k.errorf("Interface block '%s' is declared differently in the vertex and fragment shaders", b.name)
			}
		}
	}
	nv, nf := 0, 0
	type ab struct {
		b      *ifaceBlock
		vs, fs bool
	}
	var list []ab
	seen := map[string]int{}
	for _, b := range vu.blocks {
		if b.used {
			seen[b.name] = len(list)
			list = append(list, ab{b: b, vs: true})
		}
	}
	for _, b := range fu.blocks {
		if !b.used {
			continue
		}
		if i, ok := seen[b.name]; ok {
			list[i].fs = true
			continue
		}
		list = append(list, ab{b: b, fs: true})
	}
	// Check every limit before expanding block arrays and members.
	for _, e := range list {
		n := 1
		if e.b.arr > 0 {
			n = e.b.arr
		}
		if e.vs {
			nv += n
		}
		if e.fs {
			nf += n
		}
		if _, size := blockMemberOffsets(e.b); size > k.lim.MaxUniformBlockSize {
			k.errorf("Uniform block '%s' is larger than MAX_UNIFORM_BLOCK_SIZE", e.b.name)
		}
	}
	if nv > k.lim.MaxVertexUniformBlocks {
		k.errorf("Too many vertex uniform blocks")
	}
	if nf > k.lim.MaxFragmentUniformBlocks {
		k.errorf("Too many fragment uniform blocks")
	}
	if nv+nf > k.lim.MaxCombinedUniformBlocks {
		k.errorf("Too many combined uniform blocks")
	}
	if k.errs > 0 {
		return
	}
	for _, e := range list {
		n := 1
		if e.b.arr > 0 {
			n = e.b.arr
		}
		offs, size := blockMemberOffsets(e.b)
		lk.blockIdx[e.b.name] = len(lk.blocks)
		for i := 0; i < n; i++ {
			name := e.b.name
			if e.b.arr > 0 {
				name += "[" + strconv.Itoa(i) + "]"
			}
			lk.blocks = append(lk.blocks, sir.Block{Name: name, Size: size})
			ablk := ActiveBlock{Name: name, DataSize: size, VS: e.vs, FS: e.fs}
			bi := len(out.Blocks)
			for mi, m := range e.b.members {
				prefix := m.name
				if e.b.inst != "" {
					prefix = e.b.name + "." + m.name
				}
				for _, ml := range flattenBlockMember(prefix, m.t, offs[mi], m.rowMajor) {
					ablk.Uniforms = append(ablk.Uniforms, len(out.Uniforms))
					au := ActiveUniform{Name: ml.name, Type: ml.t.sirType(), Size: 1, Precision: int(m.prec),
						Offset: -1, Stride: -1, BlockIndex: bi, BlockOffset: ml.off, ArrayStride: 0, MatrixStride: 0, RowMajor: m.rowMajor && ml.t.elem().isMatrix()}
					if ml.t.arr > 0 {
						au.Name += "[0]"
						au.Size = ml.t.arr
						au.ArrayStride = std140ArrayStride(ml.t, m.rowMajor)
					}
					if ml.t.elem().isMatrix() {
						au.MatrixStride = 16
					}
					out.Uniforms = append(out.Uniforms, au)
				}
			}
			out.Blocks = append(out.Blocks, ablk)
			if len(out.Uniforms) > maxActiveUniforms {
				panic(linkErr{"too many active uniforms"})
			}
		}
	}
}

// maxActiveUniforms caps the reflection entries of a program. Block limits
// already bound them (24 blocks of at most 16 KiB, 4 bytes per leaf).
const maxActiveUniforms = 1 << 17

type bleaf struct {
	name string
	t    Type
	off  int
}

func flattenBlockMember(name string, t Type, off int, rm bool) []bleaf {
	if t.st == nil {
		return []bleaf{{name: name, t: t, off: off}}
	}
	var out []bleaf
	n := 1
	stride := 0
	if t.arr > 0 {
		n = t.arr
		stride = std140ArrayStride(t, rm)
	}
	el := t.elem()
	for i := 0; i < n; i++ {
		prefix := name
		if t.arr > 0 {
			prefix = name + "[" + strconv.Itoa(i) + "]"
		}
		o := off + i*stride
		fo := 0
		for _, f := range el.st.fields {
			a, s := std140InfoRM(f.t, rm)
			fo = roundUp(fo, a)
			out = append(out, flattenBlockMember(prefix+"."+f.name, f.t, o+fo, rm)...)
			fo += s
		}
	}
	return out
}

// ---- attributes ----

func attribSlots(t Type) int {
	if t.isMatrix() {
		return int(t.cols)
	}
	return 1
}

func (k *linker) assignAttribs(vu *unit, o *LinkOptions, out *Linked, lk *linkLayout) {
	var attrs []*variable
	for _, v := range vu.vars {
		if v.storage == sqVertexIn && v.active {
			attrs = append(attrs, v)
		}
	}
	max := k.lim.MaxVertexAttribs
	if vu.version == 300 {
		// GLSL ES 3.00.6 section 12.46: bound locations of declared
		// attributes must not alias, even for inactive attributes.
		owner := map[int]string{}
		for _, v := range vu.vars {
			if v.storage != sqVertexIn {
				continue
			}
			loc := v.location
			if loc < 0 {
				b, ok := o.AttribBindings[v.name]
				if !ok {
					continue
				}
				loc = b
			}
			n := attribSlots(v.t)
			for i := 0; i < n && loc >= 0 && loc+i < max; i++ {
				if prev, ok := owner[loc+i]; ok {
					k.errorf("Attributes '%s' and '%s' alias the same location", prev, v.name)
					return
				}
				owner[loc+i] = v.name
			}
		}
	}
	used := make([]string, max)
	total := 0
	place := func(v *variable, loc int) bool {
		n := attribSlots(v.t)
		if loc < 0 || loc+n > max {
			k.errorf("Attribute '%s' location out of range", v.name)
			return false
		}
		for i := 0; i < n; i++ {
			if used[loc+i] != "" {
				k.errorf("Attributes '%s' and '%s' alias the same location", used[loc+i], v.name)
				return false
			}
		}
		for i := 0; i < n; i++ {
			used[loc+i] = v.name
		}
		lk.attribLoc[v.name] = loc
		return true
	}
	for _, v := range attrs {
		total += attribSlots(v.t)
	}
	if total > max {
		k.errorf("Too many attributes (MAX_VERTEX_ATTRIBS exceeded)")
		return
	}
	var pending []*variable
	for _, v := range attrs {
		if v.location >= 0 {
			place(v, v.location)
			continue
		}
		if loc, ok := o.AttribBindings[v.name]; ok {
			place(v, loc)
			continue
		}
		pending = append(pending, v)
	}
	// Auto-assign the rest, larger first (matrices need contiguous slots).
	sort.SliceStable(pending, func(i, j int) bool { return attribSlots(pending[i].t) > attribSlots(pending[j].t) })
	for _, v := range pending {
		n := attribSlots(v.t)
		ok := false
		for loc := 0; loc+n <= max; loc++ {
			free := true
			for i := 0; i < n; i++ {
				if used[loc+i] != "" {
					free = false
					break
				}
			}
			if free {
				place(v, loc)
				ok = true
				break
			}
		}
		if !ok {
			k.errorf("Could not find a location for attribute '%s'", v.name)
		}
	}
	for _, v := range attrs {
		out.Attribs = append(out.Attribs, ActiveAttrib{Name: v.name, Type: v.t.sirType(), Size: 1, Location: lk.attribLoc[v.name]})
	}
	// Active built-in inputs are reported (location -1), as in ANGLE.
	for _, name := range []string{"gl_VertexID", "gl_InstanceID"} {
		if v := vu.builtinVars[name]; v != nil && v.active {
			out.Attribs = append(out.Attribs, ActiveAttrib{Name: name, Type: sir.TInt, Size: 1, Location: -1})
		}
	}
}

// ---- fragment outputs ----

func (k *linker) fragOutputs(fu *unit, out *Linked) {
	for _, v := range fu.vars {
		if v.storage != sqFragOut {
			continue
		}
		loc := v.location
		if loc < 0 {
			loc = 0
		}
		size := 1
		if v.t.arr > 0 {
			size = v.t.arr
		}
		out.FragOutputs = append(out.FragOutputs, FragOutput{Name: v.name, Type: v.t.sirType(), Size: size, Location: loc})
	}
}

// ---- packing (GLSL ES 1.00 Appendix A.7) ----

type packVar struct {
	cols, rows int // components per row, rows (per element)
	n          int // array size
	order      int
}

func packInfo(t Type) (cols, rows, order int) {
	switch {
	case t.isMatrix() || t.elem().isMatrix():
		e := t.elem()
		if e.cols == 2 && e.rows == 2 {
			return 4, 2, 1
		}
		c := int(e.rows)
		if c == 4 {
			return 4, int(e.cols), 0
		}
		if c == 3 {
			return 3, int(e.cols), 3
		}
		return 2, int(e.cols), 5
	}
	switch t.rows {
	case 4:
		return 4, 1, 2
	case 3:
		return 3, 1, 4
	case 2:
		return 2, 1, 5
	}
	return 1, 1, 6
}

func expandPack(t Type, out []packVar) []packVar {
	if t.st != nil {
		n := 1
		if t.arr > 0 {
			n = t.arr
		}
		for i := 0; i < n; i++ {
			for _, f := range t.st.fields {
				out = expandPack(f.t, out)
				if len(out) > 1<<16 {
					return out
				}
			}
		}
		return out
	}
	c, r, o := packInfo(t)
	n := 1
	if t.arr > 0 {
		n = t.arr
	}
	return append(out, packVar{cols: c, rows: r * n, n: n, order: o})
}

// packFits runs the packing algorithm for maxRows 4-component rows.
func packFits(vars []packVar, maxRows int) bool {
	if len(vars) > 1<<16 {
		return false
	}
	sort.SliceStable(vars, func(i, j int) bool {
		if vars[i].order != vars[j].order {
			return vars[i].order < vars[j].order
		}
		return vars[i].rows > vars[j].rows
	})
	grid := make([]uint8, maxRows) // bit per column
	top := 0
	i := 0
	for ; i < len(vars) && vars[i].cols == 4; i++ {
		if top+vars[i].rows > maxRows {
			return false
		}
		for r := 0; r < vars[i].rows; r++ {
			grid[top+r] = 0xF
		}
		top += vars[i].rows
	}
	n3 := 0
	for ; i < len(vars) && vars[i].cols == 3; i++ {
		n3 += vars[i].rows
	}
	if top+n3 > maxRows {
		return false
	}
	for r := 0; r < n3; r++ {
		grid[top+r] |= 0x7
	}
	top2 := top + n3
	avail := maxRows - top2
	a01, a23 := avail, avail
	for ; i < len(vars) && vars[i].cols == 2; i++ {
		switch {
		case vars[i].rows <= a01:
			a01 -= vars[i].rows
		case vars[i].rows <= a23:
			a23 -= vars[i].rows
		default:
			return false
		}
	}
	for r := 0; r < avail-a01; r++ {
		grid[top2+r] |= 0x3
	}
	for r := 0; r < avail-a23; r++ {
		grid[maxRows-1-r] |= 0xC
	}
	for ; i < len(vars); i++ {
		need := vars[i].rows
		bestCol, bestRow, bestSize := -1, -1, maxRows+1
		for col := 0; col < 4; col++ {
			bit := uint8(1) << col
			r := 0
			for r < maxRows {
				if grid[r]&bit != 0 {
					r++
					continue
				}
				start := r
				for r < maxRows && grid[r]&bit == 0 {
					r++
				}
				size := r - start
				if size >= need && size < bestSize {
					bestCol, bestRow, bestSize = col, start, size
				}
			}
		}
		if bestCol < 0 {
			return false
		}
		for r := 0; r < need; r++ {
			grid[bestRow+r] |= 1 << bestCol
		}
	}
	return true
}

func (k *linker) checkPacking(vu, fu *unit) {
	check := func(u *unit, max int, what string) {
		var pv []packVar
		samplers := 0
		for _, v := range u.vars {
			if isDefaultUniform(v) && v.active {
				pv = expandPack(v.t, pv)
				samplers += layoutOf(v.t, map[layoutKey]*tlayout{}).nS
			}
		}
		if !packFits(pv, max) {
			k.errorf("Too many %s uniforms (exceeds MAX_%s_UNIFORM_VECTORS)", strings.ToLower(what), what)
		}
		lim := k.lim.MaxTextureImageUnits
		if u.stage == stVertex {
			lim = k.lim.MaxVertexTextureImageUnits
		}
		if samplers > lim {
			k.errorf("Too many %s shader samplers", strings.ToLower(what))
		}
	}
	check(vu, k.lim.MaxVertexUniformVectors, "VERTEX")
	check(fu, k.lim.MaxFragmentUniformVectors, "FRAGMENT")
	ns := 0
	for _, u := range []*unit{vu, fu} {
		for _, v := range u.vars {
			if isDefaultUniform(v) && v.active {
				ns += layoutOf(v.t, map[layoutKey]*tlayout{}).nS
			}
		}
	}
	if ns > k.lim.MaxCombinedTextureImageUnits {
		k.errorf("Too many combined samplers")
	}
	// varyings: inputs of the fragment shader that are statically used and
	// declared in the vertex shader, plus vertex outputs.
	var pv []packVar
	vouts := map[string]bool{}
	for _, v := range vu.vars {
		if v.storage == sqVaryingOut {
			vouts[v.name] = true
		}
	}
	for _, v := range fu.vars {
		if v.storage == sqVaryingIn && vouts[v.name] && (v.active || fu.version == 300) {
			pv = expandPack(v.t, pv)
		}
	}
	maxV := k.lim.MaxVaryingVectors
	if !packFits(pv, maxV) {
		k.errorf("Too many varyings (exceeds MAX_VARYING_VECTORS)")
	}
	if vu.version == 300 {
		comps := 0
		for _, v := range vu.vars {
			if v.storage == sqVaryingOut {
				comps += v.t.scalars()
			}
		}
		if comps > k.lim.MaxVertexOutputComponents {
			k.errorf("Too many vertex shader output components")
		}
	}
}

// ---- transform feedback ----

func (k *linker) transformFeedback(vu *unit, vp *sir.Program, o *LinkOptions, out *Linked) {
	if len(o.TFVaryings) == 0 {
		return
	}
	if vu.version != 300 {
		k.errorf("transform feedback requires ESSL 3.00 shaders")
		return
	}
	seen := map[string]bool{}
	total := 0
	for _, name := range o.TFVaryings {
		if seen[name] {
			k.errorf("Two transform feedback varyings specify the same output variable (%s)", name)
			return
		}
		seen[name] = true
		base, elem := name, -1
		if i := strings.IndexByte(name, '['); i >= 0 && strings.HasSuffix(name, "]") {
			n, err := strconv.Atoi(name[i+1 : len(name)-1])
			if err != nil || n < 0 {
				k.errorf("Invalid transform feedback varying name '%s'", name)
				return
			}
			base, elem = name[:i], n
		}
		idx := -1
		for j, ov := range vp.Outputs {
			if ov.Name == base {
				idx = j
				break
			}
		}
		if idx < 0 {
			k.errorf("Transform feedback varying '%s' does not exist in the vertex shader", name)
			return
		}
		ov := vp.Outputs[idx]
		comps := len(ov.Regs)
		first, count := 0, comps
		size := 1
		if ov.Array > 0 {
			per := comps / ov.Array
			if elem >= 0 {
				if elem >= ov.Array {
					k.errorf("Transform feedback varying '%s' index out of range", name)
					return
				}
				first, count = elem*per, per
			} else {
				size = ov.Array
			}
		} else if elem >= 0 {
			k.errorf("Transform feedback varying '%s' is not an array", name)
			return
		}
		if !o.TFInterleaved {
			if count > k.lim.MaxTransformFeedbackSeparateComponents {
				k.errorf("Transform feedback varying '%s' exceeds MAX_TRANSFORM_FEEDBACK_SEPARATE_COMPONENTS", name)
				return
			}
		}
		total += count
		out.TF = append(out.TF, ActiveVarying{Name: name, Type: ov.Type, Size: size, Output: idx, First: first, Count: count})
	}
	if o.TFInterleaved {
		if total > k.lim.MaxTransformFeedbackInterleavedComponents {
			k.errorf("Too many transform feedback components (MAX_TRANSFORM_FEEDBACK_INTERLEAVED_COMPONENTS)")
		}
	} else if len(o.TFVaryings) > k.lim.MaxTransformFeedbackSeparateAttribs {
		k.errorf("Too many transform feedback varyings (MAX_TRANSFORM_FEEDBACK_SEPARATE_ATTRIBS)")
	}
}
