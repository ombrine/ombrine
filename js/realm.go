package js

import (
	"math"
	"strings"
)

// initRealm creates the intrinsics and the global object.
func (rt *Runtime) initRealm() {
	rt.inInit = true
	defer func() { rt.inInit = false }()
	rt.objectProto = &Object{shape: rt.emptyShape, flags: ofImmutableProto}
	fp := rt.newObjectProto(rt.objectProto)
	fp.class = classFunction
	fp.flags = ofCallable
	fp.fn = &funcData{kind: fkNative, native: func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return Undefined, nil
	}}
	rt.functionProto = fp
	fp.addSlot(wkey("length"), pConfigurable, Int(0))
	fp.addSlot(wkey("name"), pConfigurable, wstr(""))

	rt.global = rt.newObjectProto(rt.objectProto)
	rt.global.ensureDict()

	mk := func() *Object { return rt.newObjectProto(rt.objectProto) }
	rt.iteratorProto = mk()
	rt.asyncIteratorProto = mk()
	rt.arrayIteratorProto = rt.newObjectProto(rt.iteratorProto)
	rt.stringIteratorProto = rt.newObjectProto(rt.iteratorProto)
	rt.mapIteratorProto = rt.newObjectProto(rt.iteratorProto)
	rt.setIteratorProto = rt.newObjectProto(rt.iteratorProto)
	rt.regexpStringIteratorProto = rt.newObjectProto(rt.iteratorProto)
	rt.iteratorHelperProto = rt.newObjectProto(rt.iteratorProto)
	rt.generatorProto = rt.newObjectProto(rt.iteratorProto)
	rt.asyncGeneratorProto = rt.newObjectProto(rt.asyncIteratorProto)
	rt.generatorFunctionProto = rt.newObjectProto(rt.functionProto)
	rt.asyncFunctionProto = rt.newObjectProto(rt.functionProto)
	rt.asyncGeneratorFunctionProto = rt.newObjectProto(rt.functionProto)
	rt.promiseProto = mk()
	rt.arrayProto = &Object{shape: rt.arrayShape, proto: rt.objectProto, class: classArray}
	rt.stringProto = &Object{shape: rt.emptyShape, proto: rt.objectProto, class: classString, x: &objExtra{primitive: strVal(emptyString)}}
	rt.stringProto.setExotic(stringExotic{})
	rt.stringProto.setOwn(wkey("length"), Int(0), 0)
	rt.numberProto = &Object{shape: rt.emptyShape, proto: rt.objectProto, class: classNumber, x: &objExtra{primitive: Number(0)}}
	rt.booleanProto = &Object{shape: rt.emptyShape, proto: rt.objectProto, class: classBoolean, x: &objExtra{primitive: valFalse}}
	rt.symbolProto = mk()
	rt.bigintProto = mk()
	rt.mapProto = mk()
	rt.setProto = mk()
	rt.weakMapProto = mk()
	rt.weakSetProto = mk()
	rt.weakRefProto = mk()
	rt.finRegProto = mk()
	rt.regexpProto = mk()

	rt.throwTypeErrorFn = rt.newNativeFunc("", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return Undefined, rt.typeError("'caller', 'callee', and 'arguments' properties may not be accessed on strict mode functions or the arguments objects for calls to them")
	})
	// %ThrowTypeError% is frozen: length and name are not configurable
	rt.throwTypeErrorFn.setOwn(wkey("length"), Int(0), 0)
	rt.throwTypeErrorFn.setOwn(wkey("name"), wstr(""), 0)
	rt.throwTypeErrorFn.flags |= ofNonExtensible

	rt.initErrors()
	rt.initObject()
	rt.initFunction()
	rt.initIterators()
	rt.initArray()
	rt.initString()
	rt.initNumber()
	rt.initBoolean()
	rt.initSymbol()
	rt.initBigInt()
	rt.initMath()
	rt.initJSON()
	rt.initReflect()
	rt.initPromise()
	rt.initCollections()
	rt.initRegExp()
	rt.initProxy()
	rt.initGenerators()
	rt.initAsyncFromSync()
	rt.initDate()
	rt.initTypedArrays()
	rt.initAtomics()
	rt.initIntl()
	rt.initGlobals()
	rt.markFastNatives()
	rt.markHiddenFrames()
}

func (rt *Runtime) setGlobal(name string, v Value) {
	rt.global.setOwn(wkey(name), v, pWritable|pConfigurable)
}

func (rt *Runtime) initGlobals() {
	g := rt.global
	g.setOwn(wkey("globalThis"), g.Value(), pWritable|pConfigurable)
	g.setOwn(wkey("NaN"), valNaN, 0)
	g.setOwn(wkey("Infinity"), Number(math.Inf(1)), 0)
	g.setOwn(wkey("undefined"), Undefined, 0)

	rt.evalFn = rt.defineMethod(g, "eval", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.indirectEval(arg(args, 0))
	})
	parseIntFn := rt.defineMethod(g, "parseInt", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.toString(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		r, err := rt.toInt32(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return Number(jsParseInt(s.GoString(), int(r))), nil
	})
	parseFloatFn := rt.defineMethod(g, "parseFloat", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.toString(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return Number(jsParseFloat(s.GoString())), nil
	})
	rt.numberCtor.setOwn(wkey("parseInt"), parseIntFn.Value(), pWritable|pConfigurable)
	rt.numberCtor.setOwn(wkey("parseFloat"), parseFloatFn.Value(), pWritable|pConfigurable)
	rt.defineMethod(g, "isNaN", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		n, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return Bool(n != n), nil
	})
	rt.defineMethod(g, "isFinite", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		n, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return Bool(!math.IsInf(n, 0) && n == n), nil
	})
	uriFn := func(name string, f func(rt *Runtime, s *jsString) (*jsString, error)) {
		rt.defineMethod(g, name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			s, err := rt.toString(arg(args, 0))
			if err != nil {
				return Undefined, err
			}
			r, err := f(rt, s)
			if err != nil {
				return Undefined, err
			}
			return strVal(r), nil
		})
	}
	const uriReserved = ";/?:@&=+$,"
	const uriUnescaped = "-_.!~*'()"
	uriFn("encodeURI", func(rt *Runtime, s *jsString) (*jsString, error) {
		return rt.uriEncode(s, uriReserved+uriUnescaped+"#")
	})
	uriFn("encodeURIComponent", func(rt *Runtime, s *jsString) (*jsString, error) {
		return rt.uriEncode(s, uriUnescaped)
	})
	uriFn("decodeURI", func(rt *Runtime, s *jsString) (*jsString, error) {
		return rt.uriDecode(s, uriReserved+"#")
	})
	uriFn("decodeURIComponent", func(rt *Runtime, s *jsString) (*jsString, error) {
		return rt.uriDecode(s, "")
	})
	uriFn("escape", func(rt *Runtime, s *jsString) (*jsString, error) {
		b := newStringBuilder()
		const ok = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789@*_+-./"
		const hex = "0123456789ABCDEF"
		for i := 0; i < s.n; i++ {
			if err := rt.tickBuilder(i, b); err != nil {
				return nil, err
			}
			c := s.At(i)
			switch {
			case c < 128 && strings.IndexByte(ok, byte(c)) >= 0:
				b.appendUnit(c)
			case c < 256:
				b.appendASCII("%" + string(hex[c>>4]) + string(hex[c&15]))
			default:
				b.appendASCII("%u" + string(hex[c>>12]) + string(hex[(c>>8)&15]) + string(hex[(c>>4)&15]) + string(hex[c&15]))
			}
		}
		if b.len() > MaxStringLength {
			return nil, rt.rangeError("Invalid string length")
		}
		return b.String(), nil
	})
	uriFn("unescape", func(rt *Runtime, s *jsString) (*jsString, error) {
		b := newStringBuilder()
		n := s.n
		for i, it := 0, 0; i < n; i, it = i+1, it+1 {
			// (it counts iterations: i skips over escapes)
			if err := rt.tickBuilder(it, b); err != nil {
				return nil, err
			}
			c := s.At(i)
			if c == '%' {
				if i+6 <= n && s.At(i+1) == 'u' {
					if v, ok := hexUnits(s, i+2, 4); ok {
						b.appendUnit(uint16(v))
						i += 5
						continue
					}
				}
				if i+3 <= n {
					if v, ok := hexUnits(s, i+1, 2); ok {
						b.appendUnit(uint16(v))
						i += 2
						continue
					}
				}
			}
			b.appendUnit(c)
		}
		return b.String(), nil
	})
}

func hexUnits(s *jsString, i, n int) (int, bool) {
	v := 0
	for j := 0; j < n; j++ {
		c := s.At(i + j)
		if c > 127 || digitVal(byte(c)) >= 16 {
			return 0, false
		}
		d := digitVal(byte(c))
		if d >= 16 {
			return 0, false
		}
		v = v*16 + d
	}
	return v, true
}

func (rt *Runtime) uriEncode(s *jsString, unescaped string) (*jsString, error) {
	b := newStringBuilder()
	const hex = "0123456789ABCDEF"
	n := s.n
	for k, it := 0, 0; k < n; k, it = k+1, it+1 {
		// (it counts iterations: k skips the low half of a pair)
		if err := rt.tickBuilder(it, b); err != nil {
			return nil, err
		}
		c := s.At(k)
		if c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(unescaped, byte(c)) >= 0) {
			b.appendUnit(c)
			continue
		}
		var cp rune
		if c >= 0xDC00 && c <= 0xDFFF {
			return nil, rt.newError(URIError, "URI malformed")
		}
		if c >= 0xD800 && c <= 0xDBFF {
			if k+1 >= n {
				return nil, rt.newError(URIError, "URI malformed")
			}
			c2 := s.At(k + 1)
			if c2 < 0xDC00 || c2 > 0xDFFF {
				return nil, rt.newError(URIError, "URI malformed")
			}
			cp = (rune(c)-0xD800)<<10 + (rune(c2) - 0xDC00) + 0x10000
			k++
		} else {
			cp = rune(c)
		}
		var buf [4]byte
		m := encodeRuneUTF8(buf[:], cp)
		for _, x := range buf[:m] {
			b.appendASCII("%" + string(hex[x>>4]) + string(hex[x&15]))
		}
	}
	if b.len() > MaxStringLength {
		return nil, rt.rangeError("Invalid string length")
	}
	return b.String(), nil
}

// tickBuilder is the per-iteration check of the string transcoding loops:
// every 64K iterations it polls for interrupts, charges the output and
// bounds its length. i must count iterations (not an index that can skip
// ahead, or the check may never fire).
func (rt *Runtime) tickBuilder(i int, b *stringBuilder) error {
	if i&0xffff != 0xffff {
		return nil
	}
	if b.len() > MaxStringLength {
		return rt.rangeError("Invalid string length")
	}
	if err := rt.chargeBuilder(b); err != nil {
		return err
	}
	return rt.checkInterrupt()
}

// chargeBuilder charges the growth of b's buffer since the last charge.
func (rt *Runtime) chargeBuilder(b *stringBuilder) error {
	if d := cap(b.buf) - b.charged; d >= 1<<16 {
		b.charged = cap(b.buf)
		return rt.chargeMem(d)
	}
	return nil
}

func encodeRuneUTF8(p []byte, r rune) int {
	switch {
	case r < 0x80:
		p[0] = byte(r)
		return 1
	case r < 0x800:
		p[0] = 0xC0 | byte(r>>6)
		p[1] = 0x80 | byte(r)&0x3F
		return 2
	case r < 0x10000:
		p[0] = 0xE0 | byte(r>>12)
		p[1] = 0x80 | byte(r>>6)&0x3F
		p[2] = 0x80 | byte(r)&0x3F
		return 3
	default:
		p[0] = 0xF0 | byte(r>>18)
		p[1] = 0x80 | byte(r>>12)&0x3F
		p[2] = 0x80 | byte(r>>6)&0x3F
		p[3] = 0x80 | byte(r)&0x3F
		return 4
	}
}

func (rt *Runtime) uriDecode(s *jsString, reserved string) (*jsString, error) {
	b := newStringBuilder()
	n := s.n
	bad := func() (*jsString, error) { return nil, rt.newError(URIError, "URI malformed") }
	for k, it := 0, 0; k < n; k, it = k+1, it+1 {
		// (it counts iterations: k skips over escape sequences)
		if err := rt.tickBuilder(it, b); err != nil {
			return nil, err
		}
		c := s.At(k)
		if c != '%' {
			b.appendUnit(c)
			continue
		}
		start := k
		if k+2 >= n {
			return bad()
		}
		v, ok := hexUnits(s, k+1, 2)
		if !ok {
			return bad()
		}
		k += 2
		if v < 0x80 {
			if strings.IndexByte(reserved, byte(v)) >= 0 {
				for j := start; j <= k; j++ {
					b.appendUnit(s.At(j))
				}
			} else {
				b.appendUnit(uint16(v))
			}
			continue
		}
		var nb int
		switch {
		case v&0xE0 == 0xC0:
			nb = 2
		case v&0xF0 == 0xE0:
			nb = 3
		case v&0xF8 == 0xF0:
			nb = 4
		default:
			return bad()
		}
		octets := []byte{byte(v)}
		for j := 1; j < nb; j++ {
			k++
			if k+2 >= n || s.At(k) != '%' {
				return bad()
			}
			w, ok := hexUnits(s, k+1, 2)
			if !ok || w&0xC0 != 0x80 {
				return bad()
			}
			k += 2
			octets = append(octets, byte(w))
		}
		r, size := decodeUTF8Strict(octets)
		if size != nb {
			return bad()
		}
		b.appendRune(r)
	}
	return b.String(), nil
}

func decodeUTF8Strict(p []byte) (rune, int) {
	switch len(p) {
	case 2:
		r := rune(p[0]&0x1F)<<6 | rune(p[1]&0x3F)
		if r < 0x80 {
			return 0, 0
		}
		return r, 2
	case 3:
		r := rune(p[0]&0x0F)<<12 | rune(p[1]&0x3F)<<6 | rune(p[2]&0x3F)
		if r < 0x800 || r >= 0xD800 && r <= 0xDFFF {
			return 0, 0
		}
		return r, 3
	case 4:
		r := rune(p[0]&0x07)<<18 | rune(p[1]&0x3F)<<12 | rune(p[2]&0x3F)<<6 | rune(p[3]&0x3F)
		if r < 0x10000 || r > 0x10FFFF {
			return 0, 0
		}
		return r, 4
	}
	return 0, 0
}

// jsParseInt implements parseInt on a Go string (WTF-8).
func jsParseInt(s string, radix int) float64 {
	s = trimJSSpace(s)
	neg := false
	if s != "" && (s[0] == '-' || s[0] == '+') {
		neg = s[0] == '-'
		s = s[1:]
	}
	strip := true
	if radix != 0 {
		if radix < 2 || radix > 36 {
			return math.NaN()
		}
		if radix != 16 {
			strip = false
		}
	} else {
		radix = 10
	}
	if strip && len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		s = s[2:]
		radix = 16
	}
	v := parseIntDigits(s, radix, false)
	if neg {
		v = -v
	}
	return v
}

// jsParseFloat implements parseFloat.
func jsParseFloat(s string) float64 {
	s = trimJSSpace(s)
	// longest prefix that is a StrDecimalLiteral
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	if strings.HasPrefix(s[i:], "Infinity") {
		if s[0] == '-' {
			return math.Inf(-1)
		}
		return math.Inf(1)
	}
	start := i
	digits := false
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits = true
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			digits = true
		}
	}
	if !digits {
		return math.NaN()
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && s[j] >= '0' && s[j] <= '9' {
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			i = j
		}
	}
	_ = start
	return stringToNumber(s[:i])
}
