package pdfrender

import (
	"errors"
	"math"

	"browser/pdfread"
)

// PDF functions (PDF 32000-1 7.10): sampled (0), exponential (2),
// stitching (3) and PostScript calculator (4). Evaluation never fails:
// bad input yields clipped or zero outputs.

type function interface {
	// eval maps in to out (len(out) == nOut()).
	eval(in, out []float64)
	nOut() int
}

const (
	maxFuncDepth   = 8
	maxFuncInputs  = 8
	maxFuncOutputs = 32
	maxSamples     = 1 << 22 // sampled-function table entries
)

var errFunc = errors.New("pdf: bad function")

// loadFunction parses a function object (dictionary or stream), or an
// array of 1-output functions (shadings, tint transforms).
func (r *Renderer) loadFunction(o pdfread.Object, b *pdfread.Budget) (function, error) {
	return r.loadFunc(o, b, 0, &funcLoad{})
}

// maxFuncNodes caps the function tree one loadFunction expands: indirect
// references let a few objects form a DAG of stitching functions and
// arrays whose tree is 256^depth nodes (hang past the deadline before
// this cap), and evaluation walks that tree too.
const maxFuncNodes = 2048

// funcLoad is the state of one loadFunction: nodes of the expanded tree
// counted so far and the functions already loaded per object with their
// expanded size (a shared sub-function is parsed and its samples decoded
// once, but still counts its whole subtree: evaluating a function array
// walks every element).
type funcLoad struct {
	nodes int
	memo  map[pdfread.Ref]memoFunc
}

type memoFunc struct {
	f    function
	size int
}

func (r *Renderer) loadFunc(o pdfread.Object, b *pdfread.Budget, depth int, st *funcLoad) (function, error) {
	if depth > maxFuncDepth {
		return nil, errFunc
	}
	before := st.nodes
	if st.nodes++; st.nodes > maxFuncNodes {
		return nil, errFunc
	}
	if err := b.Err(); err != nil {
		return nil, err
	}
	ref, isRef := o.(pdfread.Ref)
	if isRef {
		if m, ok := st.memo[ref]; ok {
			if st.nodes = before + m.size; st.nodes > maxFuncNodes {
				return nil, errFunc
			}
			return m.f, nil
		}
	}
	f, err := r.loadFuncObj(o, b, depth, st)
	if isRef && err == nil {
		if st.memo == nil {
			st.memo = map[pdfread.Ref]memoFunc{}
		}
		st.memo[ref] = memoFunc{f, st.nodes - before}
	}
	return f, err
}

func (r *Renderer) loadFuncObj(o pdfread.Object, b *pdfread.Budget, depth int, st *funcLoad) (function, error) {
	d := r.doc
	o = d.Resolve(o)
	if arr, ok := o.(pdfread.Array); ok {
		if len(arr) == 0 || len(arr) > maxFuncOutputs {
			return nil, errFunc
		}
		fs := make([]function, 0, len(arr))
		for _, e := range arr {
			f, err := r.loadFunc(e, b, depth+1, st)
			if err != nil {
				return nil, err
			}
			fs = append(fs, f)
		}
		return &funcArray{fs: fs}, nil
	}
	dict := d.Dict(o)
	if dict == nil {
		return nil, errFunc
	}
	domain := numArray(d, dict["Domain"])
	rng := numArray(d, dict["Range"])
	if len(domain) < 2 || len(domain)%2 != 0 || len(domain)/2 > maxFuncInputs || len(rng)%2 != 0 || len(rng)/2 > maxFuncOutputs {
		return nil, errFunc
	}
	t, _ := d.Int(dict["FunctionType"])
	base := funcBase{domain: domain, rng: rng}
	switch t {
	case 0:
		s, ok := o.(*pdfread.Stream)
		if !ok || len(rng) == 0 {
			return nil, errFunc
		}
		return r.sampledFunc(s, base, b)
	case 2:
		f := &expFunc{funcBase: base, c0: numArray(d, dict["C0"]), c1: numArray(d, dict["C1"])}
		f.n, _ = d.Num(dict["N"])
		if f.c0 == nil {
			f.c0 = []float64{0}
		}
		if f.c1 == nil {
			f.c1 = []float64{1}
		}
		if len(f.c0) != len(f.c1) || len(f.c0) > maxFuncOutputs {
			return nil, errFunc
		}
		return f, nil
	case 3:
		fa := d.Array(dict["Functions"])
		if len(fa) == 0 || len(fa) > 256 {
			return nil, errFunc
		}
		f := &stitchFunc{funcBase: base, bounds: numArray(d, dict["Bounds"]), encode: numArray(d, dict["Encode"])}
		for _, e := range fa {
			sub, err := r.loadFunc(e, b, depth+1, st)
			if err != nil {
				return nil, err
			}
			f.fs = append(f.fs, sub)
		}
		if len(f.bounds) != len(f.fs)-1 || len(f.encode) != 2*len(f.fs) {
			return nil, errFunc
		}
		f.nout = f.fs[0].nOut()
		for _, s := range f.fs {
			if s.nOut() != f.nout {
				return nil, errFunc
			}
		}
		return f, nil
	case 4:
		s, ok := o.(*pdfread.Stream)
		if !ok || len(rng) == 0 {
			return nil, errFunc
		}
		src, err := d.Decode(s, b)
		if err != nil && len(src) == 0 {
			return nil, err
		}
		prog, err := compilePS(src)
		if err != nil {
			return nil, err
		}
		return &psFunc{funcBase: base, prog: prog}, nil
	}
	return nil, errFunc
}

func numArray(d *pdfread.Document, o pdfread.Object) []float64 {
	a := d.Array(o)
	if a == nil {
		return nil
	}
	if len(a) > 4096 {
		a = a[:4096]
	}
	out := make([]float64, len(a))
	for i, e := range a {
		v, ok := d.Num(e)
		if !ok || v != v || math.IsInf(v, 0) {
			v = 0
		}
		out[i] = v
	}
	return out
}

type funcBase struct {
	domain, rng []float64
}

func clamp(v, lo, hi float64) float64 {
	if v < lo || v != v {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (f *funcBase) clipIn(i int, v float64) float64 {
	if 2*i+1 < len(f.domain) {
		return clamp(v, f.domain[2*i], f.domain[2*i+1])
	}
	return v
}

func (f *funcBase) clipOut(out []float64) {
	for i := range out {
		if 2*i+1 < len(f.rng) {
			out[i] = clamp(out[i], f.rng[2*i], f.rng[2*i+1])
		}
	}
}

// ---- type 0 ----

type sampledFunc struct {
	funcBase
	size    []int
	encode  []float64
	decode  []float64
	samples []float32 // normalized 0..1, nout per sample
	nout    int
}

func (r *Renderer) sampledFunc(s *pdfread.Stream, base funcBase, b *pdfread.Budget) (function, error) {
	d := r.doc
	m := len(base.domain) / 2
	n := len(base.rng) / 2
	sz := numArray(d, s.Dict["Size"])
	if len(sz) != m {
		return nil, errFunc
	}
	bps, _ := d.Int(s.Dict["BitsPerSample"])
	switch bps {
	case 1, 2, 4, 8, 12, 16, 24, 32:
	default:
		return nil, errFunc
	}
	f := &sampledFunc{funcBase: base, nout: n}
	total := n
	for _, v := range sz {
		iv := int(v)
		if iv < 1 || iv > maxSamples {
			return nil, errFunc
		}
		f.size = append(f.size, iv)
		total *= iv
		if total > maxSamples {
			return nil, errFunc
		}
	}
	f.encode = numArray(d, s.Dict["Encode"])
	if len(f.encode) != 2*m {
		f.encode = make([]float64, 2*m)
		for i := range m {
			f.encode[2*i+1] = float64(f.size[i] - 1)
		}
	}
	f.decode = numArray(d, s.Dict["Decode"])
	if len(f.decode) != 2*n {
		f.decode = base.rng
	}
	data, err := d.Decode(s, b)
	if err != nil && len(data) == 0 {
		return nil, err
	}
	// the table is sized from /Size, not from the (possibly 1-byte) data
	if err := b.ChargeDecoded(int64(total) * 4); err != nil {
		return nil, err
	}
	f.samples = make([]float32, total)
	br := bitReader{data: data}
	maxv := math.Pow(2, float64(bps)) - 1
	for i := range f.samples {
		v, ok := br.read(bps)
		if !ok {
			break
		}
		f.samples[i] = float32(float64(v) / maxv)
	}
	return f, nil
}

func (f *sampledFunc) nOut() int { return f.nout }

func (f *sampledFunc) eval(in, out []float64) {
	m := len(f.size)
	var e [maxFuncInputs]float64
	var i0 [maxFuncInputs]int
	var fr [maxFuncInputs]float64
	for i := 0; i < m; i++ {
		x := 0.0
		if i < len(in) {
			x = f.clipIn(i, in[i])
		}
		d0, d1 := f.domain[2*i], f.domain[2*i+1]
		t := 0.0
		if d1 != d0 {
			t = (x - d0) / (d1 - d0)
		}
		e[i] = clamp(f.encode[2*i]+t*(f.encode[2*i+1]-f.encode[2*i]), 0, float64(f.size[i]-1))
		i0[i] = int(e[i])
		if i0[i] >= f.size[i]-1 {
			i0[i] = max(f.size[i]-2, 0)
		}
		fr[i] = e[i] - float64(i0[i])
	}
	for j := range out {
		out[j] = 0
	}
	// multilinear interpolation over 2^m corners (m <= 8)
	corners := 1 << m
	for c := 0; c < corners; c++ {
		w := 1.0
		idx := 0
		stride := 1
		for i := 0; i < m; i++ {
			k := i0[i]
			if c>>i&1 == 1 {
				if f.size[i] > 1 {
					k++
				}
				w *= fr[i]
			} else {
				w *= 1 - fr[i]
			}
			idx += k * stride
			stride *= f.size[i]
		}
		if w == 0 {
			continue
		}
		base := idx * f.nout
		for j := 0; j < f.nout && j < len(out); j++ {
			if base+j < len(f.samples) {
				out[j] += w * float64(f.samples[base+j])
			}
		}
	}
	for j := range out {
		if 2*j+1 < len(f.decode) {
			out[j] = f.decode[2*j] + out[j]*(f.decode[2*j+1]-f.decode[2*j])
		}
	}
	f.clipOut(out)
}

// ---- type 2 ----

type expFunc struct {
	funcBase
	c0, c1 []float64
	n      float64
}

func (f *expFunc) nOut() int { return len(f.c0) }

func (f *expFunc) eval(in, out []float64) {
	x := 0.0
	if len(in) > 0 {
		x = f.clipIn(0, in[0])
	}
	var p float64
	switch f.n {
	case 1:
		p = x
	default:
		if x < 0 && f.n != math.Trunc(f.n) {
			p = 0
		} else {
			p = math.Pow(x, f.n)
		}
		if p != p || math.IsInf(p, 0) {
			p = 0
		}
	}
	for i := range out {
		if i < len(f.c0) {
			out[i] = f.c0[i] + p*(f.c1[i]-f.c0[i])
		}
	}
	f.clipOut(out)
}

// ---- type 3 ----

type stitchFunc struct {
	funcBase
	fs     []function
	bounds []float64
	encode []float64
	nout   int
}

func (f *stitchFunc) nOut() int { return f.nout }

func (f *stitchFunc) eval(in, out []float64) {
	x := 0.0
	if len(in) > 0 {
		x = f.clipIn(0, in[0])
	}
	k := len(f.fs) - 1
	for i, b := range f.bounds {
		if x < b {
			k = i
			break
		}
	}
	lo, hi := f.domain[0], f.domain[1]
	if k > 0 {
		lo = f.bounds[k-1]
	}
	if k < len(f.bounds) {
		hi = f.bounds[k]
	}
	t := 0.0
	if hi != lo {
		t = (x - lo) / (hi - lo)
	}
	e := f.encode[2*k] + t*(f.encode[2*k+1]-f.encode[2*k])
	f.fs[k].eval([]float64{e}, out)
	f.clipOut(out)
}

// ---- arrays of functions ----

type funcArray struct{ fs []function }

func (f *funcArray) nOut() int { return len(f.fs) }

func (f *funcArray) eval(in, out []float64) {
	var tmp [maxFuncOutputs]float64
	for i, s := range f.fs {
		n := s.nOut()
		if n < 1 || n > maxFuncOutputs {
			continue
		}
		s.eval(in, tmp[:n])
		if i < len(out) {
			out[i] = tmp[0]
		}
	}
}

// ---- type 4 ----

type psFunc struct {
	funcBase
	prog *psProg
}

func (f *psFunc) nOut() int { return len(f.rng) / 2 }

func (f *psFunc) eval(in, out []float64) {
	var stack [psStackMax]float64
	n := 0
	for i := 0; i < len(f.domain)/2; i++ {
		v := 0.0
		if i < len(in) {
			v = f.clipIn(i, in[i])
		}
		stack[n] = v
		n++
	}
	n = f.prog.run(stack[:], n)
	// outputs are the top len(out) values, bottom first
	for i := range out {
		k := n - len(out) + i
		if k >= 0 && k < n {
			out[i] = stack[k]
		} else {
			out[i] = 0
		}
	}
	f.clipOut(out)
}

// bitReader reads big-endian bit fields.
type bitReader struct {
	data []byte
	pos  int // bit position
}

func (b *bitReader) read(n int) (uint32, bool) {
	if n == 8 && b.pos%8 == 0 {
		i := b.pos / 8
		if i >= len(b.data) {
			return 0, false
		}
		b.pos += 8
		return uint32(b.data[i]), true
	}
	var v uint32
	for k := 0; k < n; k++ {
		i := b.pos >> 3
		if i >= len(b.data) {
			return 0, false
		}
		v = v<<1 | uint32(b.data[i]>>(7-b.pos&7)&1)
		b.pos++
	}
	return v, true
}

// align skips to the next byte boundary.
func (b *bitReader) align() { b.pos = (b.pos + 7) &^ 7 }
