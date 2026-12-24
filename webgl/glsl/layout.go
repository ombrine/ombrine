package glsl

import (
	"browser/webgl/sir"
)

// Leaf layouts of types in the numberings used by lowering:
//   u: unified scalar index (registers, uniform words, constants)
//   fi: index within the leaf's register file (dynamically indexed arrays)
//   s: sampler index (sampler slots), -1 for non-samplers
// and std140 byte offsets for uniform blocks.

type lleaf struct {
	base baseType
	file sir.File
	u    int
	fi   int
	s    int
}

type tlayout struct {
	leaves     []lleaf
	nU, nF, nI int
	nS         int
}

func (l *tlayout) size(f sir.File) int {
	if f == sir.FileF {
		return l.nF
	}
	return l.nI
}

type layoutKey struct {
	base       baseType
	rows, cols uint8
	arr        int
	st         *structType
}

// layoutOf returns the leaf layout of t (cached per compile via the
// checker-independent key; struct pointers are unique per compile).
func layoutOf(t Type, cache map[layoutKey]*tlayout) *tlayout {
	k := layoutKey{t.base, t.rows, t.cols, t.arr, t.st}
	if l := cache[k]; l != nil {
		return l
	}
	l := &tlayout{}
	var add func(t Type)
	add = func(t Type) {
		n := 1
		if t.arr > 0 {
			n = t.arr
		}
		for e := 0; e < n; e++ {
			switch {
			case t.st != nil:
				for _, f := range t.st.fields {
					add(f.t)
				}
			case t.base.isSampler():
				l.leaves = append(l.leaves, lleaf{base: t.base, file: sir.FileI, u: l.nU, fi: l.nI, s: l.nS})
				l.nU++
				l.nI++
				l.nS++
			default:
				f := fileOf(t.base)
				for c := 0; c < t.components(); c++ {
					lf := lleaf{base: t.base, file: f, u: l.nU, s: -1}
					if f == sir.FileF {
						lf.fi = l.nF
						l.nF++
					} else {
						lf.fi = l.nI
						l.nI++
					}
					l.nU++
					l.leaves = append(l.leaves, lf)
				}
			}
		}
	}
	add(t)
	cache[k] = l
	return l
}

// ---- std140 ----

func roundUp(x, a int) int { return (x + a - 1) / a * a }

// std140Align returns the base alignment and size of t (bytes).
func std140Info(t Type) (align, size int) { return std140InfoRM(t, false) }

// std140InfoRM returns the std140 alignment and size of t; rm (row_major)
// applies to every matrix inside t, through arrays and struct fields.
func std140InfoRM(t Type, rm bool) (align, size int) {
	if t.arr > 0 {
		_, es := std140InfoRM(t.elem(), rm)
		return 16, roundUp(es, 16) * t.arr
	}
	if t.st != nil {
		off := 0
		for _, f := range t.st.fields {
			fa, fs := std140InfoRM(f.t, rm)
			off = roundUp(off, fa) + fs
		}
		return 16, roundUp(off, 16)
	}
	if t.isMatrix() {
		// An array of column vectors (rows when row-major), stride 16.
		if rm {
			return 16, 16 * int(t.rows)
		}
		return 16, 16 * int(t.cols)
	}
	switch n := int(t.rows); n {
	case 1:
		return 4, 4
	case 2:
		return 8, 8
	default:
		return 16, 4 * n
	}
}

// std140Leaves returns the byte offset of every unified leaf of t.
func std140Leaves(t Type, rm bool, base int, out []int) []int {
	if t.arr > 0 {
		e := t.elem()
		_, es := std140InfoRM(e, rm)
		stride := roundUp(es, 16)
		for i := 0; i < t.arr; i++ {
			out = std140Leaves(e, rm, base+i*stride, out)
		}
		return out
	}
	if t.st != nil {
		off := 0
		for _, f := range t.st.fields {
			fa, fs := std140InfoRM(f.t, rm)
			off = roundUp(off, fa)
			out = std140Leaves(f.t, rm, base+off, out)
			off += fs
		}
		return out
	}
	if t.isMatrix() {
		for c := 0; c < int(t.cols); c++ {
			for r := 0; r < int(t.rows); r++ {
				if rm {
					out = append(out, base+r*16+c*4)
				} else {
					out = append(out, base+c*16+r*4)
				}
			}
		}
		return out
	}
	for c := 0; c < int(t.rows); c++ {
		out = append(out, base+c*4)
	}
	return out
}

// blockMemberOffsets computes std140 offsets of block members and the
// block data size.
func blockMemberOffsets(b *ifaceBlock) (offs []int, size int) {
	off := 0
	for _, m := range b.members {
		a, s := std140InfoRM(m.t, m.rowMajor)
		off = roundUp(off, a)
		offs = append(offs, off)
		off += s
	}
	return offs, roundUp(off, 16)
}

// std140ArrayStride returns the array stride of an array type's elements.
func std140ArrayStride(t Type, rm bool) int {
	_, es := std140InfoRM(t.elem(), rm)
	return roundUp(es, 16)
}
