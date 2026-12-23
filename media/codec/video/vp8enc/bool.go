package vp8enc

import (
	"math"
	"math/bits"
)

// boolEncoder is the RFC 6386 section 7 boolean entropy encoder (libvpx
// boolhuff.h semantics: 24-bit low value, carry propagated back into the
// bytes already written).
type boolEncoder struct {
	buf   []byte
	low   uint32
	rng   uint32
	count int
}

func (e *boolEncoder) init(buf []byte) {
	e.buf = buf[:0]
	e.low = 0
	e.rng = 255
	e.count = -24
}

// putBool encodes bit with probability prob/256 of being false.
func (e *boolEncoder) putBool(bit bool, prob uint8) {
	split := 1 + (((e.rng - 1) * uint32(prob)) >> 8)
	if bit {
		e.low += split
		e.rng -= split
	} else {
		e.rng = split
	}
	shift := bits.LeadingZeros8(uint8(e.rng))
	e.rng <<= uint(shift)
	e.count += shift
	if e.count >= 0 {
		offset := shift - e.count
		if (e.low<<uint(offset-1))&0x80000000 != 0 {
			// Carry into the bytes already written.
			x := len(e.buf) - 1
			for x >= 0 && e.buf[x] == 0xff {
				e.buf[x] = 0
				x--
			}
			if x >= 0 {
				e.buf[x]++
			}
		}
		e.buf = append(e.buf, byte(e.low>>uint(24-offset)))
		e.low <<= uint(offset)
		shift = e.count
		e.low &= 0xffffff
		e.count -= 8
	}
	e.low <<= uint(shift)
}

func (e *boolEncoder) putBit(b bool) { e.putBool(b, 128) }

// putLiteral writes the n low bits of v, most significant first.
func (e *boolEncoder) putLiteral(v, n int) {
	for i := n - 1; i >= 0; i-- {
		e.putBool((v>>uint(i))&1 != 0, 128)
	}
}

// putSigned writes |v| in n bits and a sign bit (decoder readSigned).
func (e *boolEncoder) putSigned(v, n int) {
	m := v
	if m < 0 {
		m = -m
	}
	e.putLiteral(m, n)
	e.putBit(v < 0)
}

// putOptionalSigned writes a presence flag and, when v != 0, putSigned.
func (e *boolEncoder) putOptionalSigned(v, n int) {
	if v == 0 {
		e.putBit(false)
		return
	}
	e.putBit(true)
	e.putSigned(v, n)
}

// putTree writes leaf v of tree t with the node probabilities.
func (e *boolEncoder) putTree(t *codeTree, probs []uint8, v int) {
	for k := 0; k < int(t.n[v]); k++ {
		st := t.steps[v][k]
		e.putBool(st.bit, probs[st.prob])
	}
}

// finish flushes the coder (libvpx vp8_stop_encode: 32 padding bits) and
// returns the bytes.
func (e *boolEncoder) finish() []byte {
	for i := 0; i < 32; i++ {
		e.putBool(false, 128)
	}
	return e.buf
}

// treeStep is one decision on the path to a leaf.
type treeStep struct {
	prob uint8 // probability index (tree node >> 1)
	bit  bool
}

// codeTree holds, for each leaf of a libvpx-style tree (pairs of
// entries; a value <= 0 is a leaf holding -value), the decisions that
// lead to it.
type codeTree struct {
	steps [16][12]treeStep
	n     [16]uint8
}

func newCodeTree(tree []int8) *codeTree {
	t := &codeTree{}
	var path [12]treeStep
	var walk func(i, depth int)
	walk = func(i, depth int) {
		for b := 0; b < 2; b++ {
			path[depth] = treeStep{prob: uint8(i >> 1), bit: b == 1}
			v := int(tree[i+b])
			if v <= 0 {
				t.steps[-v] = path
				t.n[-v] = uint8(depth + 1)
				continue
			}
			walk(v, depth+1)
		}
	}
	walk(0, 0)
	return t
}

var (
	bmodeCT   = newCodeTree(bmodeTree)
	ymodeCT   = newCodeTree(ymodeTree)
	kfYmodeCT = newCodeTree(kfYmodeTree)
	uvModeCT  = newCodeTree(uvModeTree)
	smallMVCT = newCodeTree(smallMVTree)
)

// probCost[p] is the cost in 1/256 bit of coding a false bool with
// probability p/256 (libvpx vp8_prob_cost); true costs probCost[256-p].
var probCost [257]int32

func init() {
	probCost[0] = 255 * 256 / 8
	for p := 1; p <= 256; p++ {
		probCost[p] = int32(math.Round(-math.Log2(float64(p)/256) * 256))
	}
}

func costBool(bit bool, prob uint8) int32 {
	if bit {
		return probCost[256-int(prob)]
	}
	return probCost[prob]
}

// treeCost is the cost of leaf v.
func treeCost(t *codeTree, probs []uint8, v int) int32 {
	var c int32
	for k := 0; k < int(t.n[v]); k++ {
		st := t.steps[v][k]
		c += costBool(st.bit, probs[st.prob])
	}
	return c
}

// binaryProb returns the probability of false that minimises the cost of
// n0 false and n1 true decisions (libvpx get_binary_prob).
func binaryProb(n0, n1 int) uint8 {
	den := n0 + n1
	if den == 0 {
		return 128
	}
	p := (n0*256 + den/2) / den
	return uint8(max(1, min(255, p)))
}

// branchCost is the cost of n0 false and n1 true decisions at prob p.
func branchCost(n0, n1 int, p uint8) int64 {
	return int64(n0)*int64(probCost[p]) + int64(n1)*int64(probCost[256-int(p)])
}
