package sfnt

import (
	"errors"
	"math"
)

// Type 2 (CFF) and CFF2 charstring interpreter.
//
// Bounds: operand stack 48 (CFF2: 513), subroutine nesting ≤ 10, a budget
// of MaxCharstringOps executed tokens per glyph (subroutines and seac
// components included), ≤ MaxGlyphPoints segments, 32 transient array
// slots, and every emitted point must be finite. Hints are parsed only to
// count stems so hintmask/cntrmask bytes can be skipped; they are never
// applied. seac-style endchar accents compose two standard-encoding glyphs
// (one level, non-CID fonts only).

const (
	t2MaxStack  = 48
	t2MaxStack2 = 513
	t2Transient = 32
)

var errEndchar = errors.New("endchar")

type t2 struct {
	c *cffFont
	b *Buffer

	st       [t2MaxStack2]float64
	sp       int
	maxStack int

	nStems    int
	haveWidth bool
	x, y      float64
	sx, sy    float64 // contour start
	open      bool
	ox, oy    float64 // seac accent offset
	ops       int
	inSeac    bool

	fd      *fdInfo
	coords  []float64
	scalars []float64 // blend weights of the current vsindex's regions
	vsOK    bool      // the current vsindex is valid
	vsSet   bool      // vsindex was used
	blended bool      // blend was used
	trans   [t2Transient]float64
}

func (c *cffFont) loadGlyph(b *Buffer, g GlyphID, coords []float64) error {
	cs, ok := c.charStrings.get(int(g))
	if !ok {
		return ErrFormat
	}
	fdi, ok := c.fdIndex(int(g))
	if !ok {
		return ErrFormat
	}
	t := &b.t2
	scal := t.scalars[:0]
	*t = t2{c: c, b: b, fd: &c.fds[fdi], coords: coords, scalars: scal, maxStack: t2MaxStack}
	if c.cff2 {
		t.maxStack = t2MaxStack2
		t.haveWidth = true
		if err := t.setVsindex(t.fd.vsindex); err != nil {
			return err
		}
	}
	err := t.run(cs, 0)
	if err != nil && err != errEndchar {
		return err
	}
	return t.closePath()
}

// maxBlendRegions is the most regions a blend can use: n*(k+1)+1 operands
// must fit the 513-entry stack.
const maxBlendRegions = t2MaxStack2 - 2

// setVsindex selects ItemVariationData vs and computes its region scalars
// (charged to the op budget). An invalid index makes later blends fail.
func (t *t2) setVsindex(vs int) error {
	t.scalars = t.scalars[:0]
	t.vsOK = false
	if t.c.vstore == nil {
		return nil
	}
	k := t.c.vstore.DataRegionCount(vs)
	if k < 0 || k > maxBlendRegions {
		return nil
	}
	t.ops += k
	if t.ops > MaxCharstringOps {
		return ErrBudget
	}
	t.scalars = t.c.vstore.DataRegionScalars(t.scalars, vs, t.coords)
	t.vsOK = true
	return nil
}

func (t *t2) push(v float64) error {
	if t.sp >= t.maxStack {
		return ErrFormat
	}
	t.st[t.sp] = v
	t.sp++
	return nil
}

// closePath ends the open contour with a line back to its start.
func (t *t2) closePath() error {
	if t.open && (t.x != t.sx || t.y != t.sy) {
		if !t.emit(SegLineTo, t.sx, t.sy, 0, 0, 0, 0) {
			t.open = false
			return ErrBudget
		}
	}
	t.open = false
	return nil
}

// emit appends a segment with up to three absolute points.
func (t *t2) emit(op SegmentOp, x0, y0, x1, y1, x2, y2 float64) bool {
	if len(t.b.segs) >= MaxGlyphPoints {
		return false
	}
	s := Segment{Op: op}
	s.Args = [3]Point{{x0, y0}, {x1, y1}, {x2, y2}}
	for i := range s.Args[:op.points()] {
		p := &s.Args[i]
		p.X += t.ox
		p.Y += t.oy
		if !finite(p.X) || !finite(p.Y) {
			return false
		}
	}
	t.b.segs = append(t.b.segs, s)
	return true
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func (t *t2) moveTo(dx, dy float64) error {
	if err := t.closePath(); err != nil {
		return err
	}
	t.x += dx
	t.y += dy
	t.sx, t.sy = t.x, t.y
	t.open = true
	if !t.emit(SegMoveTo, t.x, t.y, 0, 0, 0, 0) {
		return ErrBudget
	}
	return nil
}

// begin starts an implicit contour when drawing without a moveto.
func (t *t2) begin() error {
	if t.open {
		return nil
	}
	return t.moveTo(0, 0)
}

func (t *t2) lineTo(dx, dy float64) error {
	if err := t.begin(); err != nil {
		return err
	}
	t.x += dx
	t.y += dy
	if !t.emit(SegLineTo, t.x, t.y, 0, 0, 0, 0) {
		return ErrBudget
	}
	return nil
}

func (t *t2) curveTo(dxa, dya, dxb, dyb, dxc, dyc float64) error {
	if err := t.begin(); err != nil {
		return err
	}
	xa, ya := t.x+dxa, t.y+dya
	xb, yb := xa+dxb, ya+dyb
	t.x, t.y = xb+dxc, yb+dyc
	if !t.emit(SegCubeTo, xa, ya, xb, yb, t.x, t.y) {
		return ErrBudget
	}
	return nil
}

// width consumes the optional leading advance-width operand (CFF1) of the
// first stack-clearing operator; extra is true when it is present.
func (t *t2) width(extra bool) int {
	if t.haveWidth {
		return 0
	}
	t.haveWidth = true
	if extra {
		return 1
	}
	return 0
}

func (t *t2) run(code view, depth int) error {
	if depth > MaxSubrDepth {
		return ErrBudget
	}
	c := cursor{v: code}
	for !c.done() {
		t.ops++
		if t.ops > MaxCharstringOps {
			return ErrBudget
		}
		b0 := c.u8()
		switch {
		case b0 >= 32 && b0 <= 246:
			if err := t.push(float64(int(b0) - 139)); err != nil {
				return err
			}
			continue
		case b0 >= 247 && b0 <= 250:
			if err := t.push(float64((int(b0)-247)*256 + int(c.u8()) + 108)); err != nil {
				return err
			}
		case b0 >= 251 && b0 <= 254:
			if err := t.push(float64(-(int(b0)-251)*256 - int(c.u8()) - 108)); err != nil {
				return err
			}
		case b0 == 28:
			if err := t.push(float64(int16(c.u16()))); err != nil {
				return err
			}
		case b0 == 255:
			if err := t.push(float64(int32(c.u32())) / 65536); err != nil {
				return err
			}
		default:
			if err := t.op(b0, &c, depth); err != nil {
				return err
			}
		}
		if c.bad {
			return ErrFormat
		}
	}
	return nil
}

var errReturn = errors.New("return")

func (t *t2) op(b0 byte, c *cursor, depth int) error {
	a := t.st[:t.sp]
	switch b0 {
	case 1, 3, 18, 23: // hstem, vstem, hstemhm, vstemhm
		i := t.width(len(a)%2 == 1)
		t.nStems += (len(a) - i) / 2
		t.sp = 0
	case 19, 20: // hintmask, cntrmask
		i := t.width(len(a)%2 == 1)
		t.nStems += (len(a) - i) / 2 // implicit vstem(hm)
		t.sp = 0
		c.skip((t.nStems + 7) / 8)
		if c.bad {
			return ErrFormat
		}
	// moveto operands are taken from the top of the stack, like FreeType
	// (surplus operands below them are ignored).
	case 21: // rmoveto
		i := t.width(len(a) > 2)
		if len(a)-i < 2 {
			return ErrFormat
		}
		t.sp = 0
		return t.moveTo(a[len(a)-2], a[len(a)-1])
	case 22: // hmoveto
		i := t.width(len(a) > 1)
		if len(a)-i < 1 {
			return ErrFormat
		}
		t.sp = 0
		return t.moveTo(a[len(a)-1], 0)
	case 4: // vmoveto
		i := t.width(len(a) > 1)
		if len(a)-i < 1 {
			return ErrFormat
		}
		t.sp = 0
		return t.moveTo(0, a[len(a)-1])
	case 5: // rlineto
		t.sp = 0
		for i := 0; i+2 <= len(a); i += 2 {
			if err := t.lineTo(a[i], a[i+1]); err != nil {
				return err
			}
		}
	case 6, 7: // hlineto, vlineto
		t.sp = 0
		horiz := b0 == 6
		for _, v := range a {
			var err error
			if horiz {
				err = t.lineTo(v, 0)
			} else {
				err = t.lineTo(0, v)
			}
			if err != nil {
				return err
			}
			horiz = !horiz
		}
	case 8: // rrcurveto
		t.sp = 0
		for i := 0; i+6 <= len(a); i += 6 {
			if err := t.curveTo(a[i], a[i+1], a[i+2], a[i+3], a[i+4], a[i+5]); err != nil {
				return err
			}
		}
	case 24: // rcurveline
		t.sp = 0
		if len(a) < 8 {
			return ErrFormat
		}
		i := 0
		for ; i+6 <= len(a)-2; i += 6 {
			if err := t.curveTo(a[i], a[i+1], a[i+2], a[i+3], a[i+4], a[i+5]); err != nil {
				return err
			}
		}
		return t.lineTo(a[i], a[i+1])
	case 25: // rlinecurve
		t.sp = 0
		if len(a) < 8 {
			return ErrFormat
		}
		i := 0
		for ; i+2 <= len(a)-6; i += 2 {
			if err := t.lineTo(a[i], a[i+1]); err != nil {
				return err
			}
		}
		return t.curveTo(a[i], a[i+1], a[i+2], a[i+3], a[i+4], a[i+5])
	case 26: // vvcurveto: dx1? {dya dxb dyb dyc}+
		t.sp = 0
		i, dx1 := 0, 0.0
		if len(a)%4 == 1 {
			dx1, i = a[0], 1
		}
		for ; i+4 <= len(a); i += 4 {
			if err := t.curveTo(dx1, a[i], a[i+1], a[i+2], 0, a[i+3]); err != nil {
				return err
			}
			dx1 = 0
		}
	case 27: // hhcurveto: dy1? {dxa dxb dyb dxc}+
		t.sp = 0
		i, dy1 := 0, 0.0
		if len(a)%4 == 1 {
			dy1, i = a[0], 1
		}
		for ; i+4 <= len(a); i += 4 {
			if err := t.curveTo(a[i], dy1, a[i+1], a[i+2], a[i+3], 0); err != nil {
				return err
			}
			dy1 = 0
		}
	case 30, 31: // vhcurveto, hvcurveto
		t.sp = 0
		horiz := b0 == 31
		for i := 0; i+4 <= len(a); i += 4 {
			last := 0.0
			if len(a)-i == 5 {
				last = a[i+4]
			}
			var err error
			if horiz {
				err = t.curveTo(a[i], 0, a[i+1], a[i+2], last, a[i+3])
			} else {
				err = t.curveTo(0, a[i], a[i+1], a[i+2], a[i+3], last)
			}
			if err != nil {
				return err
			}
			horiz = !horiz
		}
	case 10, 29: // callsubr, callgsubr
		if t.sp < 1 {
			return ErrFormat
		}
		t.sp--
		n := t.st[t.sp]
		var ix *index
		bias := 0
		if b0 == 10 {
			ix, bias = &t.fd.subrs, t.fd.bias
		} else {
			ix, bias = &t.c.gsubrs, t.c.gbias
		}
		if n != math.Trunc(n) || math.Abs(n) > 1<<20 {
			return ErrFormat
		}
		sub, ok := ix.get(int(n) + bias)
		if !ok {
			return ErrFormat
		}
		err := t.run(sub, depth+1)
		if err == errReturn {
			return nil
		}
		return err
	case 11: // return
		if depth == 0 {
			return ErrFormat
		}
		return errReturn
	case 14: // endchar
		if t.c.cff2 {
			return ErrFormat
		}
		i := t.width(len(a) == 1 || len(a) == 5)
		if len(a)-i >= 4 {
			return t.seac(a[i], a[i+1], a[i+2], a[i+3])
		}
		t.sp = 0
		if err := t.closePath(); err != nil {
			return err
		}
		return errEndchar
	case 15: // vsindex (CFF2): at most once, before the first blend
		if !t.c.cff2 || t.sp < 1 || t.vsSet || t.blended {
			return ErrFormat
		}
		v := a[len(a)-1]
		if !(v >= 0 && v <= 65535) || v != math.Trunc(v) {
			return ErrFormat
		}
		t.vsSet = true
		if err := t.setVsindex(int(v)); err != nil {
			return err
		}
		t.sp = 0
	case 16: // blend (CFF2)
		if !t.c.cff2 {
			return ErrFormat
		}
		return t.blend()
	case 12:
		return t.escape(c.u8(), c)
	default:
		return ErrFormat // reserved operator
	}
	return nil
}

func (t *t2) blend() error {
	if t.sp < 1 {
		return ErrFormat
	}
	n := t.st[t.sp-1]
	k := len(t.scalars)
	if !t.vsOK || t.c.vstore == nil {
		return ErrFormat
	}
	if !(n >= 0 && n <= float64(t.sp)) || n != math.Trunc(n) {
		return ErrFormat
	}
	t.blended = true
	ni := int(n)
	need := ni * (k + 1)
	if need > t.sp-1 {
		return ErrFormat
	}
	base := t.sp - 1 - need
	deltas := base + ni
	for i := 0; i < ni; i++ {
		v := t.st[base+i]
		for j := 0; j < k; j++ {
			if s := t.scalars[j]; s != 0 {
				v += s * t.st[deltas+i*k+j]
			}
		}
		t.st[base+i] = v
	}
	t.sp = base + ni
	return nil
}

// seac composes a standard-encoding base glyph and an accent offset by
// (adx, ady).
func (t *t2) seac(adx, ady, bchar, achar float64) error {
	if t.inSeac || t.c.cid {
		return ErrFormat
	}
	glyph := func(code float64) (view, error) {
		if code < 0 || code > 255 || code != math.Trunc(code) {
			return nil, ErrFormat
		}
		g, ok := t.c.glyphBySID(int(standardEncoding[int(code)]))
		if !ok {
			return nil, ErrFormat
		}
		cs, ok := t.c.charStrings.get(g)
		if !ok {
			return nil, ErrFormat
		}
		return cs, nil
	}
	base, err := glyph(bchar)
	if err != nil {
		return err
	}
	accent, err := glyph(achar)
	if err != nil {
		return err
	}
	if err := t.closePath(); err != nil {
		return err
	}
	t.inSeac = true
	for i, cs := range [2]view{base, accent} {
		t.sp, t.nStems, t.haveWidth = 0, 0, false
		t.x, t.y, t.open = 0, 0, false
		t.ox, t.oy = 0, 0
		if i == 1 {
			t.ox, t.oy = adx, ady
		}
		if err := t.run(cs, 0); err != nil && err != errEndchar {
			return err
		}
		if err := t.closePath(); err != nil {
			return err
		}
	}
	return errEndchar
}

func (t *t2) escape(b1 byte, c *cursor) error {
	if c.bad {
		return ErrFormat
	}
	a := t.st[:t.sp]
	switch b1 {
	case 0: // dotsection (deprecated): no-op
		t.sp = 0
		return nil
	case 35: // flex: dx1 dy1 dx2 dy2 dx3 dy3 dx4 dy4 dx5 dy5 dx6 dy6 fd
		if len(a) < 13 {
			return ErrFormat
		}
		t.sp = 0
		if err := t.curveTo(a[0], a[1], a[2], a[3], a[4], a[5]); err != nil {
			return err
		}
		return t.curveTo(a[6], a[7], a[8], a[9], a[10], a[11])
	case 34: // hflex: dx1 dx2 dy2 dx3 dx4 dx5 dx6
		if len(a) < 7 {
			return ErrFormat
		}
		t.sp = 0
		if err := t.curveTo(a[0], 0, a[1], a[2], a[3], 0); err != nil {
			return err
		}
		return t.curveTo(a[4], 0, a[5], -a[2], a[6], 0)
	case 36: // hflex1: dx1 dy1 dx2 dy2 dx3 dx4 dx5 dy5 dx6
		if len(a) < 9 {
			return ErrFormat
		}
		t.sp = 0
		y0 := t.y
		if err := t.curveTo(a[0], a[1], a[2], a[3], a[4], 0); err != nil {
			return err
		}
		return t.curveTo(a[5], 0, a[6], a[7], a[8], y0-(t.y+a[7]))
	case 37: // flex1: dx1 dy1 ... dx5 dy5 d6
		if len(a) < 11 {
			return ErrFormat
		}
		t.sp = 0
		dx := a[0] + a[2] + a[4] + a[6] + a[8]
		dy := a[1] + a[3] + a[5] + a[7] + a[9]
		if err := t.curveTo(a[0], a[1], a[2], a[3], a[4], a[5]); err != nil {
			return err
		}
		var dx6, dy6 float64
		if math.Abs(dx) > math.Abs(dy) {
			dx6, dy6 = a[10], -dy
		} else {
			dx6, dy6 = -dx, a[10]
		}
		return t.curveTo(a[6], a[7], a[8], a[9], dx6, dy6)
	}
	if t.c.cff2 {
		return ErrFormat // arithmetic operators were removed in CFF2
	}
	return t.arith(b1)
}

// arith implements the (deprecated, rarely used) Type 2 arithmetic and
// storage operators. Results replace their operands on the stack.
func (t *t2) arith(b1 byte) error {
	if int(b1) >= len(arithArgs) || arithArgs[b1] < 0 {
		return ErrFormat
	}
	n := int(arithArgs[b1])
	if t.sp < n {
		return ErrFormat
	}
	s := t.st[:t.sp]
	top := t.sp - n
	b := func(v bool) float64 {
		if v {
			return 1
		}
		return 0
	}
	switch b1 {
	case 3: // and
		s[top] = b(s[top] != 0 && s[top+1] != 0)
	case 4: // or
		s[top] = b(s[top] != 0 || s[top+1] != 0)
	case 5: // not
		s[top] = b(s[top] == 0)
	case 9: // abs
		s[top] = math.Abs(s[top])
	case 10: // add
		s[top] += s[top+1]
	case 11: // sub
		s[top] -= s[top+1]
	case 12: // div
		if s[top+1] == 0 {
			s[top] = 0
		} else {
			s[top] /= s[top+1]
		}
	case 14: // neg
		s[top] = -s[top]
	case 15: // eq
		s[top] = b(s[top] == s[top+1])
	case 18: // drop
		t.sp = top
		return nil
	case 20: // put: val i
		i := s[top+1]
		if i < 0 || i >= t2Transient || i != math.Trunc(i) {
			return ErrFormat
		}
		t.trans[int(i)] = s[top]
		t.sp = top
		return nil
	case 21: // get: i
		i := s[top]
		if i < 0 || i >= t2Transient || i != math.Trunc(i) {
			return ErrFormat
		}
		s[top] = t.trans[int(i)]
	case 22: // ifelse: s1 s2 v1 v2
		if s[top+2] > s[top+3] {
			s[top] = s[top+1]
		}
	case 23: // random: deterministic, in (0, 1]
		if err := t.push(0.5); err != nil {
			return err
		}
		return nil
	case 24: // mul
		s[top] *= s[top+1]
	case 26: // sqrt
		if s[top] < 0 {
			s[top] = 0
		} else {
			s[top] = math.Sqrt(s[top])
		}
	case 27: // dup
		if err := t.push(s[top]); err != nil {
			return err
		}
		return nil
	case 28: // exch
		s[top], s[top+1] = s[top+1], s[top]
		return nil
	case 29: // index
		i := s[top]
		if i < 0 {
			i = 0
		}
		if i != math.Trunc(i) || !(i < float64(top)) {
			return ErrFormat
		}
		s[top] = s[top-1-int(i)]
		return nil
	case 30: // roll: N J
		nn, j := s[top], s[top+1]
		if !(nn > 0 && nn <= float64(top)) || nn != math.Trunc(nn) || !(math.Abs(j) <= 1<<20) || j != math.Trunc(j) {
			return ErrFormat
		}
		cnt := int(nn)
		seg := s[top-cnt : top]
		k := ((int(j) % cnt) + cnt) % cnt
		reverse(seg)
		reverse(seg[:k])
		reverse(seg[k:])
		t.sp = top
		return nil
	}
	t.sp = top + 1
	return nil
}

// arithArgs is the operand count of each arithmetic escape (-1: invalid).
var arithArgs = [31]int8{-1, -1, -1, 2, 2, 1, -1, -1, -1, 1, 2, 2, 2, -1, 1, 2, -1, -1, 1, -1,
	2, 1, 4, 0, 2, -1, 1, 1, 2, 1, 2}

func reverse(s []float64) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}
