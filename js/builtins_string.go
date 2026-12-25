package js

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"browser/js/internal/wtf8"
)

func (rt *Runtime) thisStringValue(this Value, method string) (*jsString, error) {
	if this.kind == KindString {
		return this.str(), nil
	}
	if this.kind == KindObject && this.obj().class == classString {
		return this.obj().prim().str(), nil
	}
	return nil, rt.typeError("String.prototype.%s requires that 'this' be a String", method)
}

// thisStr implements RequireObjectCoercible(this) + ToString.
func (rt *Runtime) thisStr(this Value, method string) (*jsString, error) {
	if this.kind == KindString {
		return this.str(), nil
	}
	if this.IsNullish() {
		return nil, rt.typeError("String.prototype.%s called on null or undefined", method)
	}
	return rt.toString(this)
}

func (rt *Runtime) argStr(args []Value, i int) (*jsString, error) {
	v := arg(args, i)
	if v.kind == KindString {
		return v.str(), nil
	}
	return rt.toString(v)
}

func isRegExp(rt *Runtime, v Value) (bool, error) {
	if v.kind != KindObject {
		return false, nil
	}
	m, err := v.obj().getV(rt, SymKey(SymMatch))
	if err != nil {
		return false, err
	}
	if m.kind != KindUndefined {
		return toBoolean(m), nil
	}
	return v.obj().class == classRegExp, nil
}

// repeatString builds s repeated n times with memory checks.
func (rt *Runtime) repeatString(s *jsString, n int) (*jsString, error) {
	if n == 0 || s.n == 0 {
		return emptyString, nil
	}
	if int64(s.n)*int64(n) > MaxStringLength {
		return nil, rt.rangeError("Invalid string length")
	}
	total := int64(s.nb) * int64(n)
	if total > 1<<16 {
		if err := rt.chargeMem(int(total)); err != nil {
			return nil, err
		}
	}
	f := s.flat()
	if wtf8.NeedsJoin(f, f) {
		b := newStringBuilder()
		for i := 0; i < n; i++ {
			if err := rt.tick(int64(i)); err != nil {
				return nil, err
			}
			b.appendStr(s)
		}
		return b.String(), nil
	}
	return newFlatStringKnown(strings.Repeat(f, n), s.n*n, s.ascii), nil
}

// getSubstitution implements GetSubstitution.
func (rt *Runtime) getSubstitution(matched, str *jsString, pos int, captures []Value, named Value, repl *jsString) (*jsString, error) {
	if repl.n == 0 {
		return emptyString, nil
	}
	rf := repl.flat()
	if strings.IndexByte(rf, '$') < 0 {
		return repl, nil
	}
	b := newStringBuilder()
	m := len(captures)
	n := repl.n
	tailPos := pos + matched.n
	// Precompute the last '>' so unclosed "$<" does not trigger O(N^2) scans.
	lastGT := -1
	if named.kind != KindUndefined {
		for j := n - 1; j >= 0; j-- {
			if repl.At(j) == '>' {
				lastGT = j
				break
			}
		}
	}
	for i := 0; i < n; i++ {
		if i&0xfff == 0xfff {
			if err := rt.checkInterrupt(); err != nil {
				return nil, err
			}
		}
		c := repl.At(i)
		if c != '$' || i+1 >= n {
			b.appendUnit(c)
			continue
		}
		d := repl.At(i + 1)
		switch {
		case d == '$':
			b.appendUnit('$')
			i++
		case d == '&':
			if b.len()+matched.n > MaxStringLength {
				return nil, rt.rangeError("Invalid string length")
			}
			b.appendStr(matched)
			i++
		case d == '`':
			segLen := min(pos, str.n)
			if b.len()+segLen > MaxStringLength {
				return nil, rt.rangeError("Invalid string length")
			}
			b.appendStr(str.Substring(0, segLen))
			i++
		case d == '\'':
			if tailPos < str.n {
				if b.len()+(str.n-tailPos) > MaxStringLength {
					return nil, rt.rangeError("Invalid string length")
				}
				b.appendStr(str.Substring(tailPos, str.n))
			}
			i++
		case d >= '0' && d <= '9':
			idx := int(d - '0')
			consumed := 1
			if i+2 < n {
				d2 := repl.At(i + 2)
				if d2 >= '0' && d2 <= '9' {
					two := idx*10 + int(d2-'0')
					if two >= 1 && two <= m {
						idx = two
						consumed = 2
					}
				}
			}
			if idx >= 1 && idx <= m {
				cv := captures[idx-1]
				if cv.kind != KindUndefined {
					s, err := rt.toString(cv)
					if err != nil {
						return nil, err
					}
					if b.len()+s.n > MaxStringLength {
						return nil, rt.rangeError("Invalid string length")
					}
					b.appendStr(s)
				}
				i += consumed
			} else {
				b.appendUnit('$')
			}
		case d == '<':
			if named.kind == KindUndefined || i+2 > lastGT {
				b.appendUnit('$')
				continue
			}
			end := -1
			for j := i + 2; j <= lastGT; j++ {
				if repl.At(j) == '>' {
					end = j
					break
				}
			}
			if end < 0 {
				b.appendUnit('$')
				continue
			}
			name := repl.Substring(i+2, end)
			no, err := rt.ToObject(named)
			if err != nil {
				return nil, err
			}
			cv, err := no.getV(rt, PropertyKey{name: name.flat()})
			if err != nil {
				return nil, err
			}
			if cv.kind != KindUndefined {
				s, err := rt.toString(cv)
				if err != nil {
					return nil, err
				}
				if b.len()+s.n > MaxStringLength {
					return nil, rt.rangeError("Invalid string length")
				}
				b.appendStr(s)
			}
			i = end
		default:
			b.appendUnit('$')
		}
		if b.len() > MaxStringLength {
			return nil, rt.rangeError("Invalid string length")
		}
		if err := rt.chargeBuilder(b); err != nil {
			return nil, err
		}
	}
	return b.String(), nil
}

// collateWindow is the longest run (in bytes) handed to the collator in one
// call: collation cannot be interrupted, so its input is bounded.
const collateWindow = 1 << 16

// localeCompare compares with the root-locale collator. Each Runtime owns
// its collator (a Collator is not safe for concurrent use, and a shared one
// would let one runtime stall the others).
func (rt *Runtime) localeCompare(a, b string) int {
	if rt.collator == nil {
		rt.collator = collate.New(language.Und)
	}
	return rt.compareWith(rt.collator, a, b)
}

// compareWith compares a and b with a collator, bounding the work.
func (rt *Runtime) compareWith(col *collate.Collator, a, b string) int {
	if a == b {
		return 0
	}
	if len(a) > collateWindow || len(b) > collateWindow {
		// Skip the common prefix (backing up to a safe distance so that
		// combining sequences and contractions stay intact) and collate a
		// bounded window; beyond it fall back to code point order.
		i, n := 0, min(len(a), len(b))
		for i < n && a[i] == b[i] {
			i++
		}
		i = max(0, i-64)
		for i > 0 && !utf8.RuneStart(a[i]) {
			i--
		}
		a, b = a[i:], b[i:]
		wa, wb := collateCut(a), collateCut(b)
		if c := col.CompareString(a[:wa], b[:wb]); c != 0 {
			return c
		}
		return strings.Compare(a[wa:], b[wb:])
	}
	return col.CompareString(a, b)
}

// collateCut returns a rune-aligned cut point at most collateWindow in.
func collateCut(s string) int {
	if len(s) <= collateWindow {
		return len(s)
	}
	i := collateWindow
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// transformChunk is the amount of input handed to a text transformer
// between interrupt checks.
const transformChunk = 32 << 10

// transformText applies t (case mapping, normalization) to well-formed
// UTF-8. Long inputs are streamed in chunks so the work can be interrupted.
func (rt *Runtime) transformText(t transform.Transformer, s string, whole func(string) string) (string, error) {
	if len(s) <= 2*transformChunk {
		r := whole(s)
		if len(r) >= 1<<16 {
			if err := rt.chargeMem(len(r)); err != nil {
				return "", err
			}
		}
		if wtf8.Len16(r) > MaxStringLength {
			return "", rt.rangeError("Invalid string length")
		}
		return r, nil
	}
	if err := rt.chargeMem(len(s)); err != nil {
		return "", err
	}
	t.Reset()
	out := make([]byte, 0, len(s)+len(s)/16)
	charged := len(s)
	dst := make([]byte, 2*transformChunk)
	src := make([]byte, 0, 2*transformChunk)
	pos := 0
	for {
		// refill the source window
		take := min(len(s)-pos, cap(src)-len(src))
		src = append(src, s[pos:pos+take]...)
		pos += take
		atEOF := pos == len(s)
		nDst, nSrc, err := t.Transform(dst, src, atEOF)
		out = append(out, dst[:nDst]...)
		src = src[:copy(src, src[nSrc:])]
		if c := cap(out); c-charged >= 1<<16 {
			if cerr := rt.chargeMem(c - charged); cerr != nil {
				return "", cerr
			}
			charged = c
		}
		if len(out) > 4*MaxStringLength {
			return "", rt.rangeError("Invalid string length")
		}
		if err == nil && atEOF {
			res := string(out)
			if wtf8.Len16(res) > MaxStringLength {
				return "", rt.rangeError("Invalid string length")
			}
			return res, nil
		}
		if err != nil && err != transform.ErrShortDst && err != transform.ErrShortSrc {
			return whole(s), nil
		}
		if nDst == 0 && nSrc == 0 && take == 0 {
			// no progress is possible with this window: do it in one go
			return whole(s), nil
		}
		if err := rt.checkInterrupt(); err != nil {
			return "", err
		}
	}
}

// mapCase applies a Unicode case mapping, keeping lone surrogates.
func (rt *Runtime) mapCase(s *jsString, upper bool) (*jsString, error) {
	f := s.flat()
	if s.ascii {
		if upper {
			return newFlatStringKnown(strings.ToUpper(f), s.n, true), nil
		}
		return newFlatStringKnown(strings.ToLower(f), s.n, true), nil
	}
	if !upper {
		return rt.lowerCase(f)
	}
	c := cases.Upper(language.Und)
	if wtf8.IsWellFormed(f) {
		r, err := rt.transformText(c, f, c.String)
		if err != nil {
			return nil, err
		}
		return newFlatString(r), nil
	}
	// process valid runs separately
	b := newStringBuilder()
	start := 0
	for i := 0; i < len(f); {
		r, size := wtf8.DecodeRune(f[i:])
		if r >= 0xD800 && r <= 0xDFFF {
			t, err := rt.transformText(c, f[start:i], c.String)
			if err != nil {
				return nil, err
			}
			b.appendWTF8(t)
			b.appendWTF8(f[i : i+size])
			start = i + size
			if b.len() > MaxStringLength {
				return nil, rt.rangeError("Invalid string length")
			}
			if err := rt.chargeBuilder(b); err != nil {
				return nil, err
			}
			if err := rt.checkInterrupt(); err != nil {
				return nil, err
			}
		}
		i += size
	}
	t, err := rt.transformText(c, f[start:], c.String)
	if err != nil {
		return nil, err
	}
	b.appendWTF8(t)
	if b.len() > MaxStringLength {
		return nil, rt.rangeError("Invalid string length")
	}
	if err := rt.chargeBuilder(b); err != nil {
		return nil, err
	}
	return b.String(), nil
}

// lowerCase implements the Unicode default lowercase mapping of a WTF-8
// string: simple mappings, the unconditional special casing of U+0130 and
// the Final_Sigma context. Lone surrogates are kept.
func (rt *Runtime) lowerCase(f string) (*jsString, error) {
	if err := rt.chargeMem(len(f)); err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(f)+8)
	prevCased := false
	n := 0
	for i := 0; i < len(f); {
		r, size := wtf8.DecodeRune(f[i:])
		if n++; n&0xffff == 0 {
			if err := rt.checkInterrupt(); err != nil {
				return nil, err
			}
		}
		switch {
		case r < 0x80:
			if 'A' <= r && r <= 'Z' {
				r += 'a' - 'A'
			}
			out = append(out, byte(r))
		case r >= 0xD800 && r <= 0xDFFF:
			out = append(out, f[i:i+size]...)
		case r == 0x130:
			out = append(out, "i\u0307"...)
		case r == 0x3A3:
			lr := rune(0x3C3)
			if prevCased && !casedFollows(f[i+size:]) {
				lr = 0x3C2
			}
			out = utf8.AppendRune(out, lr)
		default:
			out = utf8.AppendRune(out, unicode.ToLower(r))
		}
		// (characters both cased and case-ignorable, like U+0345, are
		// skipped as case-ignorable)
		if !isCaseIgnorable(r) {
			prevCased = isCased(r)
		}
		i += size
	}
	return newFlatString(string(out)), nil
}

// casedFollows reports whether s starts with zero or more case-ignorable
// characters followed by a cased letter.
func casedFollows(s string) bool {
	for i := 0; i < len(s); {
		r, size := wtf8.DecodeRune(s[i:])
		if !isCaseIgnorable(r) {
			return isCased(r)
		}
		i += size
	}
	return false
}

func isCased(r rune) bool {
	if r < 0x80 {
		return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
	}
	return unicode.In(r, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Other_Lowercase, unicode.Other_Uppercase)
}

func isCaseIgnorable(r rune) bool {
	switch r {
	case '\'', '.', ':', '^', '`', 0xA8, 0xAD, 0xAF, 0xB4, 0xB7, 0xB8, 0x2018, 0x2019, 0x2024, 0x2027, 0xFE13, 0xFE52, 0xFE55, 0xFF07, 0xFF0E, 0xFF1A:
		return true
	}
	if r < 0x80 {
		return false
	}
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk)
}

func isTrimSpace(c uint16) bool {
	return isJSWhitespace(rune(c)) || c == '\n' || c == '\r' || c == 0x2028 || c == 0x2029
}

func trimString(s *jsString, start, end bool) *jsString {
	i, j := 0, s.n
	if start {
		for i < j && isTrimSpace(s.At(i)) {
			i++
		}
	}
	if end {
		for j > i && isTrimSpace(s.At(j-1)) {
			j--
		}
	}
	return s.Substring(i, j)
}

func (rt *Runtime) stringPad(s *jsString, args []Value, atStart bool) (Value, error) {
	maxLen, err := rt.toLength(arg(args, 0))
	if err != nil {
		return Undefined, err
	}
	if maxLen <= int64(s.n) {
		return strVal(s), nil
	}
	fill := newFlatString(" ")
	if f := arg(args, 1); f.kind != KindUndefined {
		fill, err = rt.toString(f)
		if err != nil {
			return Undefined, err
		}
	}
	if fill.n == 0 {
		return strVal(s), nil
	}
	if maxLen > MaxStringLength {
		return Undefined, rt.rangeError("Invalid string length")
	}
	fillLen := int(maxLen) - s.n
	reps := fillLen/fill.n + 1
	rep, err := rt.repeatString(fill, reps)
	if err != nil {
		return Undefined, err
	}
	pad := rep.Substring(0, fillLen)
	if atStart {
		return strVal(concatStrings(pad, s)), nil
	}
	return strVal(concatStrings(s, pad)), nil
}

func (rt *Runtime) splitString(s, sep *jsString, lim uint32) (Value, error) {
	var out []Value
	if lim == 0 {
		return rt.NewArray().Value(), nil
	}
	if sep.n == 0 {
		n := s.n
		if int64(n) > int64(lim) {
			n = int(lim)
		}
		if n > maxDenseElems {
			return Undefined, rt.rangeError("Invalid array length")
		}
		if err := rt.chargeMem(n * 32); err != nil {
			return Undefined, err
		}
		out = make([]Value, n)
		for i := 0; i < n; i++ {
			if err := rt.tick(int64(i)); err != nil {
				return Undefined, err
			}
			out[i] = strVal(unitString(s.At(i)))
		}
		return rt.newArrayFromSlice(out).Value(), nil
	}
	if s.n == 0 {
		return rt.NewArray(strVal(s)).Value(), nil
	}
	p := 0
	for {
		q := s.IndexOf(sep, p)
		if q < 0 {
			break
		}
		out = append(out, strVal(s.Substring(p, q)))
		if uint32(len(out)) >= lim {
			return rt.newArrayFromSlice(out).Value(), nil
		}
		if len(out)&0xfff == 0 {
			// each piece costs a slot plus a string header
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
			if err := rt.chargeMem(0x1000 * 96); err != nil {
				return Undefined, err
			}
			if len(out) >= maxDenseElems {
				return Undefined, rt.rangeError("Invalid array length")
			}
		}
		p = q + sep.n
	}
	out = append(out, strVal(s.Substring(p, s.n)))
	return rt.newArrayFromSlice(out).Value(), nil
}

func (rt *Runtime) initString() {
	sp := rt.stringProto
	ctor := rt.newNativeCtor("String", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		var s *jsString
		if len(args) == 0 {
			s = emptyString
		} else if nt == nil && args[0].kind == KindSymbol {
			return strVal(args[0].sym().descriptiveString()), nil
		} else {
			var err error
			s, err = rt.toString(args[0])
			if err != nil {
				return Undefined, err
			}
		}
		if nt == nil {
			return strVal(s), nil
		}
		proto, err := rt.getPrototypeFromCtor(nt, rt.stringProto)
		if err != nil {
			return Undefined, err
		}
		return rt.newStringObject(s, proto).Value(), nil
	}, sp)
	rt.stringCtor = ctor
	rt.setGlobal("String", ctor.Value())

	rt.defineMethod(ctor, "fromCharCode", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if len(args) == 1 && args[0].kind == KindNumber {
			return strVal(unitString(toUint16f(args[0].num))), nil
		}
		u := make([]uint16, len(args))
		for i, a := range args {
			n, err := rt.ToNumber(a)
			if err != nil {
				return Undefined, err
			}
			u[i] = toUint16f(n)
		}
		return strVal(newStringFromUnits(u)), nil
	})
	rt.defineMethod(ctor, "fromCodePoint", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		b := newStringBuilder()
		for _, a := range args {
			n, err := rt.ToNumber(a)
			if err != nil {
				return Undefined, err
			}
			if n != math.Trunc(n) || n < 0 || n > 0x10FFFF {
				return Undefined, rt.rangeError("Invalid code point %s", numberToString(n))
			}
			b.appendRune(rune(n))
		}
		return strVal(b.String()), nil
	})
	rt.defineMethod(ctor, "raw", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cooked, err := rt.ToObject(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		rv, err := cooked.getV(rt, wkey("raw"))
		if err != nil {
			return Undefined, err
		}
		raw, err := rt.ToObject(rv)
		if err != nil {
			return Undefined, err
		}
		n, err := rt.lengthOf(raw)
		if err != nil {
			return Undefined, err
		}
		b := newStringBuilder()
		for i := int64(0); i < n; i++ {
			if err := rt.tick(i); err != nil {
				return Undefined, err
			}
			v, err := rt.getIdx(raw, i)
			if err != nil {
				return Undefined, err
			}
			s, err := rt.toString(v)
			if err != nil {
				return Undefined, err
			}
			b.appendStr(s)
			if i+1 < n && int(i+1) < len(args) {
				s, err := rt.toString(args[i+1])
				if err != nil {
					return Undefined, err
				}
				b.appendStr(s)
			}
			if b.len() > MaxStringLength {
				return Undefined, rt.rangeError("Invalid string length")
			}
		}
		return strVal(b.String()), nil
	})

	m := func(name string, n int, f nativeFn) *Object { return rt.defineMethod(sp, name, n, f) }
	m("toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStringValue(this, "toString")
		if err != nil {
			return Undefined, err
		}
		return strVal(s), nil
	})
	m("valueOf", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStringValue(this, "valueOf")
		if err != nil {
			return Undefined, err
		}
		return strVal(s), nil
	})
	m("at", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "at")
		if err != nil {
			return Undefined, err
		}
		rel, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		k := rel
		if rel < 0 {
			k = float64(s.n) + rel
		}
		if k < 0 || k >= float64(s.n) {
			return Undefined, nil
		}
		return strVal(unitString(s.At(int(k)))), nil
	})
	m("charAt", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "charAt")
		if err != nil {
			return Undefined, err
		}
		p, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if p < 0 || p >= float64(s.n) {
			return strVal(emptyString), nil
		}
		return strVal(unitString(s.At(int(p)))), nil
	})
	m("charCodeAt", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "charCodeAt")
		if err != nil {
			return Undefined, err
		}
		p, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if p < 0 || p >= float64(s.n) {
			return valNaN, nil
		}
		return Int(int(s.At(int(p)))), nil
	})
	m("codePointAt", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "codePointAt")
		if err != nil {
			return Undefined, err
		}
		p, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if p < 0 || p >= float64(s.n) {
			return Undefined, nil
		}
		r, _ := s.CodePointAt(int(p))
		return Int(int(r)), nil
	})
	m("concat", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "concat")
		if err != nil {
			return Undefined, err
		}
		for _, a := range args {
			t, err := rt.toString(a)
			if err != nil {
				return Undefined, err
			}
			if s.n+t.n > MaxStringLength {
				return Undefined, rt.rangeError("Invalid string length")
			}
			s = concatStrings(s, t)
		}
		return strVal(s), nil
	})
	startsEnds := func(name string, ends bool) {
		m(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			s, err := rt.thisStr(this, name)
			if err != nil {
				return Undefined, err
			}
			re, err := isRegExp(rt, arg(args, 0))
			if err != nil {
				return Undefined, err
			}
			if re {
				return Undefined, rt.typeError("First argument to String.prototype.%s must not be a regular expression", name)
			}
			search, err := rt.argStr(args, 0)
			if err != nil {
				return Undefined, err
			}
			var pos int
			if ends {
				pos = s.n
				if p := arg(args, 1); p.kind != KindUndefined {
					f, err := rt.toIntegerOrInfinity(p)
					if err != nil {
						return Undefined, err
					}
					pos = int(math.Max(0, math.Min(f, float64(s.n))))
				}
				start := pos - search.n
				if start < 0 {
					return valFalse, nil
				}
				return Bool(s.Substring(start, pos).Equals(search)), nil
			}
			f, err := rt.toIntegerOrInfinity(arg(args, 1))
			if err != nil {
				return Undefined, err
			}
			pos = int(math.Max(0, math.Min(f, float64(s.n))))
			if pos+search.n > s.n {
				return valFalse, nil
			}
			return Bool(s.Substring(pos, pos+search.n).Equals(search)), nil
		})
	}
	startsEnds("startsWith", false)
	startsEnds("endsWith", true)
	m("includes", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "includes")
		if err != nil {
			return Undefined, err
		}
		re, err := isRegExp(rt, arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if re {
			return Undefined, rt.typeError("First argument to String.prototype.includes must not be a regular expression")
		}
		search, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		f, err := rt.toIntegerOrInfinity(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		pos := int(math.Max(0, math.Min(f, float64(s.n))))
		return Bool(s.IndexOf(search, pos) >= 0), nil
	})
	m("indexOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "indexOf")
		if err != nil {
			return Undefined, err
		}
		search, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		f, err := rt.toIntegerOrInfinity(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		pos := int(math.Max(0, math.Min(f, float64(s.n))))
		return Int(s.IndexOf(search, pos)), nil
	})
	m("lastIndexOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "lastIndexOf")
		if err != nil {
			return Undefined, err
		}
		search, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		n, err := rt.ToNumber(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		pos := s.n
		if n == n {
			pos = int(math.Max(0, math.Min(toIntegerOrInfinity(n), float64(s.n))))
		}
		return Int(s.LastIndexOf(search, pos)), nil
	})
	m("isWellFormed", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "isWellFormed")
		if err != nil {
			return Undefined, err
		}
		return Bool(s.ascii || wtf8.IsWellFormed(s.flat())), nil
	})
	m("toWellFormed", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "toWellFormed")
		if err != nil {
			return Undefined, err
		}
		if s.ascii || wtf8.IsWellFormed(s.flat()) {
			return strVal(s), nil
		}
		return strVal(newFlatString(wtf8.ToValidUTF8(s.flat()))), nil
	})
	m("localeCompare", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "localeCompare")
		if err != nil {
			return Undefined, err
		}
		t, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		if arg(args, 1).kind == KindUndefined && arg(args, 2).kind == KindUndefined {
			if rt.defaultCollator == nil {
				c, err := rt.newCollator(Undefined, Undefined)
				if err != nil {
					return Undefined, err
				}
				rt.defaultCollator = c
			}
			return Int(rt.collatorCompare(rt.defaultCollator, s.GoString(), t.GoString())), nil
		}
		c, err := rt.newCollator(arg(args, 1), arg(args, 2))
		if err != nil {
			return Undefined, err
		}
		return Int(rt.collatorCompare(c, s.GoString(), t.GoString())), nil
	})
	m("normalize", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "normalize")
		if err != nil {
			return Undefined, err
		}
		form := "NFC"
		if f := arg(args, 0); f.kind != KindUndefined {
			fs, err := rt.toString(f)
			if err != nil {
				return Undefined, err
			}
			form = fs.GoString()
		}
		var nf norm.Form
		switch form {
		case "NFC":
			nf = norm.NFC
		case "NFD":
			nf = norm.NFD
		case "NFKC":
			nf = norm.NFKC
		case "NFKD":
			nf = norm.NFKD
		default:
			return Undefined, rt.rangeError("The normalization form should be one of NFC, NFD, NFKC, NFKD.")
		}
		if s.ascii {
			return strVal(s), nil
		}
		f := s.flat()
		if wtf8.IsWellFormed(f) {
			r, err := rt.transformText(nf, f, nf.String)
			if err != nil {
				return Undefined, err
			}
			return strVal(newFlatString(r)), nil
		}
		b := newStringBuilder()
		start := 0
		for i := 0; i < len(f); {
			r, size := wtf8.DecodeRune(f[i:])
			if r >= 0xD800 && r <= 0xDFFF {
				t, err := rt.transformText(nf, f[start:i], nf.String)
				if err != nil {
					return Undefined, err
				}
				b.appendWTF8(t)
				b.appendWTF8(f[i : i+size])
				start = i + size
				if b.len() > MaxStringLength {
					return Undefined, rt.rangeError("Invalid string length")
				}
				if err := rt.chargeBuilder(b); err != nil {
					return Undefined, err
				}
				if err := rt.checkInterrupt(); err != nil {
					return Undefined, err
				}
			}
			i += size
		}
		t, err := rt.transformText(nf, f[start:], nf.String)
		if err != nil {
			return Undefined, err
		}
		b.appendWTF8(t)
		if b.len() > MaxStringLength {
			return Undefined, rt.rangeError("Invalid string length")
		}
		if err := rt.chargeBuilder(b); err != nil {
			return Undefined, err
		}
		return strVal(b.String()), nil
	})
	m("padStart", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "padStart")
		if err != nil {
			return Undefined, err
		}
		return rt.stringPad(s, args, true)
	})
	m("padEnd", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "padEnd")
		if err != nil {
			return Undefined, err
		}
		return rt.stringPad(s, args, false)
	})
	m("repeat", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "repeat")
		if err != nil {
			return Undefined, err
		}
		n, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if n < 0 || math.IsInf(n, 1) {
			return Undefined, rt.rangeError("Invalid count value: %s", numberToString(n))
		}
		if s.n == 0 || n == 0 {
			return strVal(emptyString), nil
		}
		if n*float64(s.n) > MaxStringLength {
			return Undefined, rt.rangeError("Invalid string length")
		}
		r, err := rt.repeatString(s, int(n))
		if err != nil {
			return Undefined, err
		}
		return strVal(r), nil
	})
	replaceFn := func(name string, all bool) {
		m(name, 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.IsNullish() {
				return Undefined, rt.typeError("String.prototype.%s called on null or undefined", name)
			}
			sv, rv := arg(args, 0), arg(args, 1)
			// only objects are asked for a custom replacer (ES2025)
			if sv.kind == KindObject {
				if all {
					re, err := isRegExp(rt, sv)
					if err != nil {
						return Undefined, err
					}
					if re {
						fl, err := sv.obj().getV(rt, wkey("flags"))
						if err != nil {
							return Undefined, err
						}
						if err := rt.requireObjectCoercible(fl, "flags"); err != nil {
							return Undefined, err
						}
						fs, err := rt.toString(fl)
						if err != nil {
							return Undefined, err
						}
						if !strings.Contains(fs.flat(), "g") {
							return Undefined, rt.typeError("replaceAll must be called with a global RegExp")
						}
					}
				}
				rep, err := rt.getMethod(sv, SymKey(SymReplace))
				if err != nil {
					return Undefined, err
				}
				if rep != nil {
					return rt.call(rep, sv, []Value{this, rv})
				}
			}
			s, err := rt.toString(this)
			if err != nil {
				return Undefined, err
			}
			search, err := rt.toString(sv)
			if err != nil {
				return Undefined, err
			}
			fnRepl := rv.IsCallable()
			var replStr *jsString
			if !fnRepl {
				replStr, err = rt.toString(rv)
				if err != nil {
					return Undefined, err
				}
			}
			var positions []int
			posCharged := 0
			adv := max(1, search.n)
			p := s.IndexOf(search, 0)
			for p >= 0 {
				positions = append(positions, p)
				if c := cap(positions); c-posCharged >= 1<<13 {
					if err := rt.chargeMem((c - posCharged) * 8); err != nil {
						return Undefined, err
					}
					posCharged = c
				}
				if !all {
					break
				}
				p = s.IndexOf(search, p+adv)
				if len(positions)&0xffff == 0 {
					if err := rt.checkInterrupt(); err != nil {
						return Undefined, err
					}
				}
			}
			if len(positions) == 0 {
				return strVal(s), nil
			}
			b := newStringBuilder()
			end := 0
			for idx, p := range positions {
				if idx&0xfff == 0xfff {
					if err := rt.checkInterrupt(); err != nil {
						return Undefined, err
					}
				}
				if b.len()+(p-end) > MaxStringLength {
					return Undefined, rt.rangeError("Invalid string length")
				}
				b.appendStr(s.Substring(end, p))
				var r *jsString
				if fnRepl {
					v, err := rt.call(rv.obj(), Undefined, []Value{strVal(search), Int(p), strVal(s)})
					if err != nil {
						return Undefined, err
					}
					r, err = rt.toString(v)
					if err != nil {
						return Undefined, err
					}
				} else {
					r, err = rt.getSubstitution(search, s, p, nil, Undefined, replStr)
					if err != nil {
						return Undefined, err
					}
				}
				if b.len()+r.n > MaxStringLength {
					return Undefined, rt.rangeError("Invalid string length")
				}
				b.appendStr(r)
				end = p + search.n
				if err := rt.chargeBuilder(b); err != nil {
					return Undefined, err
				}
			}
			if b.len()+(s.n-end) > MaxStringLength {
				return Undefined, rt.rangeError("Invalid string length")
			}
			b.appendStr(s.Substring(end, s.n))
			if err := rt.chargeBuilder(b); err != nil {
				return Undefined, err
			}
			return strVal(b.String()), nil
		})
	}
	replaceFn("replace", false)
	replaceFn("replaceAll", true)
	regexpDelegate := func(name string, sym *Symbol, flags string) {
		m(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.IsNullish() {
				return Undefined, rt.typeError("String.prototype.%s called on null or undefined", name)
			}
			rv := arg(args, 0)
			if rv.kind == KindObject {
				if name == "matchAll" {
					re, err := isRegExp(rt, rv)
					if err != nil {
						return Undefined, err
					}
					if re {
						fl, err := rv.obj().getV(rt, wkey("flags"))
						if err != nil {
							return Undefined, err
						}
						if err := rt.requireObjectCoercible(fl, "flags"); err != nil {
							return Undefined, err
						}
						fs, err := rt.toString(fl)
						if err != nil {
							return Undefined, err
						}
						if !strings.Contains(fs.flat(), "g") {
							return Undefined, rt.typeError("String.prototype.matchAll called with a non-global RegExp argument")
						}
					}
				}
				mth, err := rt.getMethod(rv, SymKey(sym))
				if err != nil {
					return Undefined, err
				}
				if mth != nil {
					return rt.call(mth, rv, []Value{this})
				}
			}
			s, err := rt.toString(this)
			if err != nil {
				return Undefined, err
			}
			var src Value = rv
			if rv.kind == KindUndefined {
				src = strVal(emptyString)
			}
			re, err := rt.regexpCreate(src, strVal(newFlatString(flags)))
			if err != nil {
				return Undefined, err
			}
			return rt.invoke(re.Value(), SymKey(sym), strVal(s))
		})
	}
	regexpDelegate("match", SymMatch, "")
	regexpDelegate("matchAll", SymMatchAll, "g")
	regexpDelegate("search", SymSearch, "")
	m("slice", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "slice")
		if err != nil {
			return Undefined, err
		}
		n := int64(s.n)
		from, err := rt.relArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		to, err := rt.relArg(args, 1, n, n)
		if err != nil {
			return Undefined, err
		}
		if from >= to {
			return strVal(emptyString), nil
		}
		return strVal(s.Substring(int(from), int(to))), nil
	})
	m("split", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.IsNullish() {
			return Undefined, rt.typeError("String.prototype.split called on null or undefined")
		}
		sepv, limv := arg(args, 0), arg(args, 1)
		if sepv.kind == KindObject {
			sp, err := rt.getMethod(sepv, SymKey(SymSplit))
			if err != nil {
				return Undefined, err
			}
			if sp != nil {
				return rt.call(sp, sepv, []Value{this, limv})
			}
		}
		s, err := rt.toString(this)
		if err != nil {
			return Undefined, err
		}
		lim := uint32(math.MaxUint32)
		if limv.kind != KindUndefined {
			lim, err = rt.toUint32(limv)
			if err != nil {
				return Undefined, err
			}
		}
		sep, err := rt.toString(sepv)
		if err != nil {
			return Undefined, err
		}
		if sepv.kind == KindUndefined {
			if lim == 0 {
				return rt.NewArray().Value(), nil
			}
			return rt.NewArray(strVal(s)).Value(), nil
		}
		return rt.splitString(s, sep, lim)
	})
	m("substring", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "substring")
		if err != nil {
			return Undefined, err
		}
		a, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		b := float64(s.n)
		if e := arg(args, 1); e.kind != KindUndefined {
			b, err = rt.toIntegerOrInfinity(e)
			if err != nil {
				return Undefined, err
			}
		}
		fa := int(math.Max(0, math.Min(a, float64(s.n))))
		fb := int(math.Max(0, math.Min(b, float64(s.n))))
		if fa > fb {
			fa, fb = fb, fa
		}
		return strVal(s.Substring(fa, fb)), nil
	})
	m("substr", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "substr")
		if err != nil {
			return Undefined, err
		}
		n := int64(s.n)
		start, err := rt.relArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		l := float64(n)
		if lv := arg(args, 1); lv.kind != KindUndefined {
			l, err = rt.toIntegerOrInfinity(lv)
			if err != nil {
				return Undefined, err
			}
		}
		end := math.Min(float64(start)+l, float64(n))
		if float64(start) >= end {
			return strVal(emptyString), nil
		}
		return strVal(s.Substring(int(start), int(end))), nil
	})
	caseFn := func(name string, upper bool) {
		m(name, 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			s, err := rt.thisStr(this, name)
			if err != nil {
				return Undefined, err
			}
			if strings.HasPrefix(name, "toLocale") {
				l, err := rt.canonicalizeLocaleList(arg(args, 0))
				if err != nil {
					return Undefined, err
				}
				loc := rt.defLocale()
				if len(l) > 0 {
					loc = l[0]
				}
				if lang, _, _ := strings.Cut(loc, "-"); lang == "tr" || lang == "az" {
					if s, err = rt.turkicPreMap(s, upper); err != nil {
						return Undefined, err
					}
				}
			}
			r, err := rt.mapCase(s, upper)
			if err != nil {
				return Undefined, err
			}
			return strVal(r), nil
		})
	}
	caseFn("toLowerCase", false)
	caseFn("toUpperCase", true)
	caseFn("toLocaleLowerCase", false)
	caseFn("toLocaleUpperCase", true)
	trimFn := func(name string, start, end bool) *Object {
		return m(name, 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			s, err := rt.thisStr(this, name)
			if err != nil {
				return Undefined, err
			}
			return strVal(trimString(s, start, end)), nil
		})
	}
	trimFn("trim", true, true)
	ts := trimFn("trimStart", true, false)
	te := trimFn("trimEnd", false, true)
	sp.setOwn(wkey("trimLeft"), ts.Value(), pWritable|pConfigurable)
	sp.setOwn(wkey("trimRight"), te.Value(), pWritable|pConfigurable)
	rt.defineMethodSym(sp, SymIterator, "[Symbol.iterator]", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.thisStr(this, "[Symbol.iterator]")
		if err != nil {
			return Undefined, err
		}
		i := 0
		return rt.newNativeIterator(rt.stringIteratorProto, func() (Value, bool, error) {
			if i >= s.n {
				return Undefined, true, nil
			}
			_, size := s.CodePointAt(i)
			r := s.Substring(i, i+size)
			i += size
			return strVal(r), false, nil
		}).Value(), nil
	})
	rt.defineNativeIterNext(rt.stringIteratorProto, "String Iterator")
	// Annex B HTML methods
	html := func(name, tag, attr string) {
		m(name, len(attr)/max(1, len(attr)), func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			s, err := rt.thisStr(this, name)
			if err != nil {
				return Undefined, err
			}
			b := newStringBuilder()
			b.appendASCII("<" + tag)
			if attr != "" {
				v, err := rt.argStr(args, 0)
				if err != nil {
					return Undefined, err
				}
				b.appendASCII(" " + attr + "=\"")
				f := v.flat()
				b.appendWTF8(strings.ReplaceAll(f, "\"", "&quot;"))
				b.appendASCII("\"")
			}
			b.appendASCII(">")
			b.appendStr(s)
			b.appendASCII("</" + tag + ">")
			return strVal(b.String()), nil
		})
	}
	html("anchor", "a", "name")
	html("big", "big", "")
	html("blink", "blink", "")
	html("bold", "b", "")
	html("fixed", "tt", "")
	html("fontcolor", "font", "color")
	html("fontsize", "font", "size")
	html("italics", "i", "")
	html("link", "a", "href")
	html("small", "small", "")
	html("strike", "strike", "")
	html("sub", "sub", "")
	html("sup", "sup", "")
}

// turkicPreMap applies the Turkish / Azeri dotted and dotless i mappings
// before the default case mapping. Long strings are processed in chunks
// with interrupt checks and memory charges.
func (rt *Runtime) turkicPreMap(s *jsString, upper bool) (*jsString, error) {
	g := s.flat()
	if upper && !strings.Contains(g, "i") || !upper && !strings.ContainsAny(g, "I\u0130") {
		return s, nil
	}
	var b strings.Builder
	const chunk = 64 << 10
	next := chunk
	for i := 0; i < len(g); {
		if i >= next {
			next += chunk
			if err := rt.checkInterrupt(); err != nil {
				return nil, err
			}
			if err := rt.chargeMem(2 * chunk); err != nil {
				return nil, err
			}
		}
		c := g[i]
		switch {
		case upper && c == 'i':
			b.WriteString("\u0130")
			i++
		case !upper && c == 'I':
			if strings.HasPrefix(g[i+1:], "\u0307") {
				b.WriteByte('i')
				i += 1 + len("\u0307")
			} else {
				b.WriteString("\u0131")
				i++
			}
		case !upper && strings.HasPrefix(g[i:], "\u0130"):
			b.WriteByte('i')
			i += len("\u0130")
		default:
			b.WriteByte(c)
			i++
		}
	}
	return newFlatString(b.String()), nil
}
