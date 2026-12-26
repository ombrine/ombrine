package pdffont

import (
	"errors"

	"browser/gfx/text/sfnt"
)

// Type 1 charstring interpreter (Adobe Type 1 Font Format, chapter 6).
//
// Bounds: operand stack t1MaxStack, PostScript (OtherSubrs result) stack
// t1MaxStack, subroutine nesting ≤ MaxSubrDepth, MaxCharstringOps
// executed tokens per glyph (seac components included), ≤ MaxSegments
// segments, and every emitted point must be finite.
//
// OtherSubrs follow Adobe's reference implementation as FreeType and
// Ghostscript do: 0-2 implement flex (the seven reference points collected
// by othersubr 2 become two curves, always drawn as curves; as in FreeType
// the current point afterwards is the last flex point, not the explicit
// end coordinates passed to othersubr 0, which some fonts round
// differently), 3 is hint
// replacement (its argument is returned, so "pop callsubr" calls the hint
// subroutine, which only holds stem hints), 14-18 are the Multiple Master
// blend operators (blended using /WeightVector when present, otherwise the
// default master's values are returned), and every other OtherSubr returns
// its arguments unchanged.

const (
	t1MaxStack   = 48  // non-MM Type 1 stack cap (spec is 24)
	t1MMMaxStack = 128 // 16-master OtherSubr 18 needs 6*16 + 2 = 98 slots
)

var (
	errEndchar = errors.New("endchar")
	errReturn  = errors.New("return")
)

type t1interp struct {
	f    *Type1
	segs []sfnt.Segment

	st  [t1MMMaxStack]float64
	sp  int
	ps  [t1MMMaxStack]float64 // OtherSubr results, top at ps[psp-1]
	psp int

	x, y   float64 // current point (offset included)
	sx, sy float64 // contour start
	open   bool
	ox, oy float64 // seac accent offset
	ops    int

	width float64
	sbx   float64 // left side bearing x of the outermost glyph
	inner bool    // running a seac component

	flex      bool
	nflex     int
	flexStart sfnt.Point
	flexPts   [7]sfnt.Point
}

func (t *t1interp) glyph(cs []byte) error {
	err := t.run(cs, 0)
	if err == errEndchar || err == errReturn {
		err = nil
	}
	if cerr := t.closePath(); err == nil {
		err = cerr
	}
	return err
}

func (t *t1interp) push(v float64) error {
	limit := t1MaxStack
	if len(t.f.weightVec) > 1 {
		limit = t1MMMaxStack
	}
	if t.sp >= limit {
		return ErrFormat
	}
	t.st[t.sp] = v
	t.sp++
	return nil
}

func (t *t1interp) pop() float64 {
	if t.sp == 0 {
		return 0
	}
	t.sp--
	return t.st[t.sp]
}

func (t *t1interp) emit(op sfnt.SegmentOp, pts ...sfnt.Point) error {
	if len(t.segs) >= MaxSegments {
		return ErrBudget
	}
	s := sfnt.Segment{Op: op}
	for i, p := range pts {
		if !finite(p.X) || !finite(p.Y) {
			return ErrFormat
		}
		s.Args[i] = p
	}
	t.segs = append(t.segs, s)
	return nil
}

func (t *t1interp) closePath() error {
	if t.open && (t.x != t.sx || t.y != t.sy) {
		if err := t.emit(sfnt.SegLineTo, sfnt.Point{X: t.sx, Y: t.sy}); err != nil {
			t.open = false
			// Keep the outline well-formed: drop the unclosed contour.
			t.dropOpenContour()
			return err
		}
	}
	t.open = false
	return nil
}

// dropOpenContour removes the segments of the last (unclosed) contour.
func (t *t1interp) dropOpenContour() {
	for i := len(t.segs) - 1; i >= 0; i-- {
		if t.segs[i].Op == sfnt.SegMoveTo {
			t.segs = t.segs[:i]
			return
		}
	}
}

func (t *t1interp) moveTo(x, y float64) error {
	if err := t.closePath(); err != nil {
		return err
	}
	t.x, t.y = x, y
	t.sx, t.sy = x, y
	t.open = true
	return t.emit(sfnt.SegMoveTo, sfnt.Point{X: x, Y: y})
}

// begin opens a contour at the current point when drawing without a
// moveto (after closepath, or a malformed charstring).
func (t *t1interp) begin() error {
	if t.open {
		return nil
	}
	return t.moveTo(t.x, t.y)
}

func (t *t1interp) lineTo(dx, dy float64) error {
	if err := t.begin(); err != nil {
		return err
	}
	t.x += dx
	t.y += dy
	return t.emit(sfnt.SegLineTo, sfnt.Point{X: t.x, Y: t.y})
}

func (t *t1interp) curveTo(dx1, dy1, dx2, dy2, dx3, dy3 float64) error {
	if err := t.begin(); err != nil {
		return err
	}
	x1, y1 := t.x+dx1, t.y+dy1
	x2, y2 := x1+dx2, y1+dy2
	t.x, t.y = x2+dx3, y2+dy3
	return t.emit(sfnt.SegCubeTo, sfnt.Point{X: x1, Y: y1}, sfnt.Point{X: x2, Y: y2}, sfnt.Point{X: t.x, Y: t.y})
}

// rmove handles rmoveto/hmoveto/vmoveto: inside a flex sequence the
// current point moves without drawing.
func (t *t1interp) rmove(dx, dy float64) error {
	if t.flex {
		t.x += dx
		t.y += dy
		return nil
	}
	return t.moveTo(t.x+dx, t.y+dy)
}

func (t *t1interp) run(code []byte, depth int) error {
	if depth > MaxSubrDepth {
		return ErrBudget
	}
	for i := 0; i < len(code); {
		t.ops++
		if t.ops > MaxCharstringOps {
			return ErrBudget
		}
		v := code[i]
		i++
		switch {
		case v >= 32 && v <= 246:
			if err := t.push(float64(int(v) - 139)); err != nil {
				return err
			}
			continue
		case v >= 247 && v <= 250:
			if i >= len(code) {
				return ErrFormat
			}
			if err := t.push(float64((int(v)-247)*256 + int(code[i]) + 108)); err != nil {
				return err
			}
			i++
			continue
		case v >= 251 && v <= 254:
			if i >= len(code) {
				return ErrFormat
			}
			if err := t.push(float64(-(int(v)-251)*256 - int(code[i]) - 108)); err != nil {
				return err
			}
			i++
			continue
		case v == 255:
			if i+4 > len(code) {
				return ErrFormat
			}
			n := int32(uint32(code[i])<<24 | uint32(code[i+1])<<16 | uint32(code[i+2])<<8 | uint32(code[i+3]))
			if err := t.push(float64(n)); err != nil {
				return err
			}
			i += 4
			continue
		}
		// operators
		if v == 12 {
			if i >= len(code) {
				return ErrFormat
			}
			e := code[i]
			i++
			if err := t.escape(e, depth); err != nil {
				return err
			}
			continue
		}
		if err := t.op(v, depth); err != nil {
			return err
		}
	}
	return nil
}

// arg returns stack entry i (0 = bottom) or 0.
func (t *t1interp) arg(i int) float64 {
	if i < 0 || i >= t.sp {
		return 0
	}
	return t.st[i]
}

func (t *t1interp) op(v byte, depth int) error {
	a := t.arg
	var err error
	switch v {
	case 1, 3: // hstem, vstem
	case 4: // vmoveto
		err = t.rmove(0, a(t.sp-1))
	case 5: // rlineto
		err = t.lineTo(a(t.sp-2), a(t.sp-1))
	case 6: // hlineto
		err = t.lineTo(a(t.sp-1), 0)
	case 7: // vlineto
		err = t.lineTo(0, a(t.sp-1))
	case 8: // rrcurveto
		b := t.sp - 6
		err = t.curveTo(a(b), a(b+1), a(b+2), a(b+3), a(b+4), a(b+5))
	case 9: // closepath (does not move the current point)
		err = t.closePath()
	case 10: // callsubr
		idx := t.pop()
		if !(idx >= 0 && idx < float64(len(t.f.subrs))) {
			return ErrFormat
		}
		s := t.f.subrs[int(idx)]
		if s == nil {
			return ErrFormat
		}
		err = t.run(s, depth+1)
		if err == errReturn {
			err = nil
		}
		return err // the subroutine's operands stay on the stack
	case 11: // return
		return errReturn
	case 13: // hsbw: sbx wx
		t.hsbw(a(0), 0, a(1))
	case 14: // endchar
		t.sp = 0
		if err := t.closePath(); err != nil {
			return err
		}
		return errEndchar
	case 21: // rmoveto
		err = t.rmove(a(t.sp-2), a(t.sp-1))
	case 22: // hmoveto
		err = t.rmove(a(t.sp-1), 0)
	case 30: // vhcurveto: dy1 dx2 dy2 dx3
		b := t.sp - 4
		err = t.curveTo(0, a(b), a(b+1), a(b+2), a(b+3), 0)
	case 31: // hvcurveto: dx1 dx2 dy2 dy3
		b := t.sp - 4
		err = t.curveTo(a(b), 0, a(b+1), a(b+2), 0, a(b+3))
	default:
		// Reserved operator: ignore it with its operands.
	}
	t.sp = 0
	return err
}

// hsbw sets the side bearing point (current point) and the advance width.
func (t *t1interp) hsbw(sbx, sby, wx float64) {
	t.x, t.y = sbx+t.ox, sby+t.oy
	if !t.inner {
		t.width = wx
		t.sbx = sbx
	}
}

func (t *t1interp) escape(e byte, depth int) error {
	a := t.arg
	switch e {
	case 0, 1, 2: // dotsection, vstem3, hstem3
	case 6: // seac: asb adx ady bchar achar
		if t.inner {
			return ErrFormat
		}
		b := t.sp - 5
		err := t.seac(a(b), a(b+1), a(b+2), a(b+3), a(b+4))
		if err != nil {
			return err
		}
		return errEndchar
	case 7: // sbw: sbx sby wx wy
		t.hsbw(a(0), a(1), a(2))
	case 12: // div
		if t.sp < 2 {
			return ErrFormat
		}
		den := t.pop()
		num := t.pop()
		r := 0.0
		if den != 0 {
			r = num / den
		}
		if !finite(r) {
			return ErrFormat
		}
		return t.push(r) // the result stays on the stack
	case 16: // callothersubr: args... n othersubr#
		return t.callOtherSubr()
	case 17: // pop: move an OtherSubr result to the operand stack
		v := 0.0
		if t.psp > 0 {
			t.psp--
			v = t.ps[t.psp]
		}
		return t.push(v)
	case 33: // setcurrentpoint x y
		if t.sp >= 2 {
			t.x, t.y = a(t.sp-2)+t.ox, a(t.sp-1)+t.oy
		}
	default:
		// Reserved: ignore with operands.
	}
	t.sp = 0
	return nil
}

func (t *t1interp) callOtherSubr() error {
	if t.sp < 2 {
		return ErrFormat
	}
	num := t.pop()
	n := t.pop()
	if !(n >= 0 && n <= float64(t.sp)) {
		return ErrFormat
	}
	k := int(n)
	args := t.st[t.sp-k : t.sp]
	t.psp = 0
	// pushResults makes "pop" return res[0], res[1], ... in order.
	pushResults := func(res []float64) {
		for i := len(res) - 1; i >= 0; i-- {
			t.ps[t.psp] = res[i]
			t.psp++
		}
	}
	switch num {
	case 0: // end flex
		if t.flex {
			t.flex = false
			if t.nflex == 7 {
				p := t.flexPts
				t.x, t.y = t.flexStart.X, t.flexStart.Y
				if err := t.begin(); err != nil {
					return err
				}
				if err := t.emit(sfnt.SegCubeTo, p[1], p[2], p[3]); err != nil {
					return err
				}
				if err := t.emit(sfnt.SegCubeTo, p[4], p[5], p[6]); err != nil {
					return err
				}
				t.x, t.y = p[6].X, p[6].Y
			} else {
				// Malformed flex: draw a line to where it ended.
				ex, ey := t.x, t.y
				t.x, t.y = t.flexStart.X, t.flexStart.Y
				if err := t.lineTo(ex-t.x, ey-t.y); err != nil {
					return err
				}
			}
		}
		pushResults([]float64{t.x - t.ox, t.y - t.oy})
	case 1: // start flex
		if err := t.begin(); err != nil {
			return err
		}
		t.flex = true
		t.nflex = 0
		t.flexStart = sfnt.Point{X: t.x, Y: t.y}
	case 2: // add flex point
		if t.flex && t.nflex < len(t.flexPts) {
			t.flexPts[t.nflex] = sfnt.Point{X: t.x, Y: t.y}
			t.nflex++
		}
	case 14, 15, 16, 17, 18: // Multiple Master blends (Adobe TN 5015)
		nres := [...]int{1, 2, 3, 4, 6}[int(num)-14]
		if k < nres {
			pushResults(args)
			break
		}
		wv := t.f.weightVec
		if len(wv) > 1 && k == nres*len(wv) {
			var res [6]float64
			m := len(wv) - 1
			for i := 0; i < nres; i++ {
				v := args[i]
				deltas := args[nres+i*m : nres+(i+1)*m]
				for j, d := range deltas {
					v += wv[j+1] * d
				}
				if !finite(v) {
					return ErrFormat
				}
				res[i] = v
			}
			pushResults(res[:nres])
		} else {
			pushResults(args[:nres])
		}
	default: // 3 (hint replacement) and unknown OtherSubrs
		pushResults(args)
	}
	t.sp -= k
	return nil
}

// seac composes an accented glyph from two StandardEncoding glyphs,
// placing the accent like FreeType and Ghostscript: its origin is offset
// by (sbx + adx - asb, ady), sbx being the composite's side bearing.
func (t *t1interp) seac(asb, adx, ady, bchar, achar float64) error {
	name := func(c float64) string {
		if !(c >= 0 && c < 256) {
			return ""
		}
		return StandardEncoding[int(c)]
	}
	bn, an := name(bchar), name(achar)
	base, ok1 := t.f.glyphs[bn]
	acc, ok2 := t.f.glyphs[an]
	if bn == "" || an == "" || !ok1 || !ok2 {
		return ErrNotFound
	}
	if err := t.closePath(); err != nil {
		return err
	}
	width, sbx := t.width, t.sbx
	t.inner = true
	run := func(cs []byte, ox, oy float64) error {
		t.sp, t.psp = 0, 0
		t.flex = false
		t.ox, t.oy = ox, oy
		t.x, t.y = ox, oy
		err := t.run(cs, 1)
		if err == errEndchar || err == errReturn {
			err = nil
		}
		if cerr := t.closePath(); err == nil {
			err = cerr
		}
		return err
	}
	if err := run(base, 0, 0); err != nil {
		return err
	}
	if err := run(acc, sbx+adx-asb, ady); err != nil {
		return err
	}
	t.width = width
	return nil
}
