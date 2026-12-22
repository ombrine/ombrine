package js

import (
	"math"
	"strconv"
	"strings"

	"browser/js/internal/wtf8"
)

const maxJSONDepth = 5000

type jsonParser struct {
	rt    *Runtime
	s     string
	i     int
	depth int
	steps int
	// track records a parse-tree snapshot (for the reviver's source
	// context): after value() returns, snap describes the parsed value.
	track bool
	snap  *jsonSnap
}

// jsonSnap is a node of the parse tree JSON.parse hands to a reviver: the
// parsed value, the source text of a primitive, and the children of an
// array or object.
type jsonSnap struct {
	val   Value
	src   string
	elems []*jsonSnap
	props map[string]*jsonSnap
}

func (p *jsonParser) fail(msg string) error {
	if p.i >= len(p.s) {
		return p.rt.NewError(SyntaxErrorKind, "Unexpected end of JSON input")
	}
	return p.rt.NewError(SyntaxErrorKind, "%s in JSON at position %d", msg, p.i)
}

func (p *jsonParser) ws() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *jsonParser) value() (Value, error) {
	if !p.track {
		return p.value0()
	}
	p.ws()
	start := p.i
	p.snap = nil
	v, err := p.value0()
	if err != nil {
		return v, err
	}
	if p.snap == nil { // a primitive
		p.snap = &jsonSnap{val: v, src: p.s[start:p.i]}
	}
	return v, nil
}

func (p *jsonParser) value0() (Value, error) {
	p.steps++
	if p.steps&0xffff == 0 {
		if err := p.rt.checkInterrupt(); err != nil {
			return Undefined, err
		}
		charge := 0x10000 * 32
		if p.track {
			charge *= 4
		}
		if err := p.rt.chargeMem(charge); err != nil {
			return Undefined, err
		}
	}
	p.ws()
	if p.i >= len(p.s) {
		return Undefined, p.fail("Unexpected end")
	}
	c := p.s[p.i]
	switch {
	case c == '{':
		p.depth++
		if p.depth > maxJSONDepth {
			return Undefined, p.rt.rangeError("Maximum call stack size exceeded (JSON nesting too deep)")
		}
		p.i++
		o := p.rt.NewObject()
		var osnap *jsonSnap
		if p.track {
			osnap = &jsonSnap{val: o.Value(), props: map[string]*jsonSnap{}}
		}
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
			p.depth--
			p.snap = osnap
			return o.Value(), nil
		}
		for {
			p.ws()
			if p.i >= len(p.s) || p.s[p.i] != '"' {
				return Undefined, p.fail("Expected property name")
			}
			k, err := p.str()
			if err != nil {
				return Undefined, err
			}
			p.ws()
			if p.i >= len(p.s) || p.s[p.i] != ':' {
				return Undefined, p.fail("Expected ':' after property name")
			}
			p.i++
			v, err := p.value()
			if err != nil {
				return Undefined, err
			}
			p.rt.createDataProperty(o, PropertyKey{name: k}, v)
			if osnap != nil {
				osnap.props[k] = p.snap // (a duplicate key keeps the last)
			}
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				p.depth--
				p.snap = osnap
				return o.Value(), nil
			}
			return Undefined, p.fail("Expected ',' or '}' after property value")
		}
	case c == '[':
		p.depth++
		if p.depth > maxJSONDepth {
			return Undefined, p.rt.rangeError("Maximum call stack size exceeded (JSON nesting too deep)")
		}
		p.i++
		var elems []Value
		var esnaps []*jsonSnap
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == ']' {
			p.i++
			p.depth--
			a := p.rt.newArrayFromSlice(nil).Value()
			if p.track {
				p.snap = &jsonSnap{val: a}
			}
			return a, nil
		}
		for {
			v, err := p.value()
			if err != nil {
				return Undefined, err
			}
			if len(elems) >= maxDenseElems {
				return Undefined, p.rt.rangeError("Invalid array length")
			}
			elems = append(elems, v)
			if p.track {
				esnaps = append(esnaps, p.snap)
			}
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.s) && p.s[p.i] == ']' {
				p.i++
				p.depth--
				a := p.rt.newArrayFromSlice(elems).Value()
				if p.track {
					p.snap = &jsonSnap{val: a, elems: esnaps}
				}
				return a, nil
			}
			return Undefined, p.fail("Expected ',' or ']' after array element")
		}
	case c == '"':
		s, err := p.str()
		if err != nil {
			return Undefined, err
		}
		return wstr(s), nil
	case c == 't':
		if strings.HasPrefix(p.s[p.i:], "true") {
			p.i += 4
			return valTrue, nil
		}
	case c == 'f':
		if strings.HasPrefix(p.s[p.i:], "false") {
			p.i += 5
			return valFalse, nil
		}
	case c == 'n':
		if strings.HasPrefix(p.s[p.i:], "null") {
			p.i += 4
			return Null, nil
		}
	case c == '-' || (c >= '0' && c <= '9'):
		return p.num()
	}
	return Undefined, p.fail("Unexpected token '" + string(rune(c)) + "'")
}

func (p *jsonParser) num() (Value, error) {
	start := p.i
	if p.s[p.i] == '-' {
		p.i++
	}
	if p.i >= len(p.s) {
		return Undefined, p.fail("No number after minus sign")
	}
	if p.s[p.i] == '0' {
		p.i++
	} else if p.s[p.i] >= '1' && p.s[p.i] <= '9' {
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
		}
	} else {
		return Undefined, p.fail("No number after minus sign")
	}
	if p.i < len(p.s) && p.s[p.i] == '.' {
		p.i++
		d := p.i
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
		}
		if d == p.i {
			return Undefined, p.fail("Unterminated fractional number")
		}
	}
	if p.i < len(p.s) && (p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		p.i++
		if p.i < len(p.s) && (p.s[p.i] == '+' || p.s[p.i] == '-') {
			p.i++
		}
		d := p.i
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
		}
		if d == p.i {
			return Undefined, p.fail("Exponent part is missing a number")
		}
	}
	f, err := strconv.ParseFloat(p.s[start:p.i], 64)
	if err != nil {
		// out of range values parse to ±Inf
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return Number(f), nil
		}
		return Undefined, p.fail("Bad number")
	}
	return Number(f), nil
}

func (p *jsonParser) str() (string, error) {
	p.i++ // opening quote
	start := p.i
	// fast path: no escapes
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == '"' {
			s := p.s[start:p.i]
			p.i++
			return s, nil
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			return "", p.fail("Bad control character in string literal")
		}
		p.i++
	}
	var b []byte
	b = append(b, p.s[start:p.i]...)
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return normalizeJoined(b), nil
		case c < 0x20:
			return "", p.fail("Bad control character in string literal")
		case c == '\\':
			p.i++
			if p.i >= len(p.s) {
				return "", p.fail("Bad escaped character")
			}
			e := p.s[p.i]
			p.i++
			switch e {
			case '"', '\\', '/':
				b = append(b, e)
			case 'b':
				b = append(b, '\b')
			case 'f':
				b = append(b, '\f')
			case 'n':
				b = append(b, '\n')
			case 'r':
				b = append(b, '\r')
			case 't':
				b = append(b, '\t')
			case 'u':
				if p.i+4 > len(p.s) {
					return "", p.fail("Bad Unicode escape")
				}
				v, err := strconv.ParseUint(p.s[p.i:p.i+4], 16, 32)
				if err != nil {
					return "", p.fail("Bad Unicode escape")
				}
				p.i += 4
				b = wtf8.AppendUnit(b, uint16(v))
			default:
				p.i--
				return "", p.fail("Bad escaped character")
			}
		default:
			b = append(b, c)
			p.i++
		}
	}
	return "", p.fail("Unterminated string")
}

// normalizeJoined re-canonicalizes WTF-8 after appending surrogate units.
func normalizeJoined(b []byte) string {
	return wtf8.FromUTF16(wtf8.ToUTF16(string(b)))
}

func (rt *Runtime) internalize(holder *Object, k PropertyKey, reviver *Object, depth int, snap *jsonSnap) (Value, error) {
	if depth > maxJSONDepth {
		return Undefined, rt.rangeError("Maximum call stack size exceeded")
	}
	if err := rt.enterNative(); err != nil {
		return Undefined, err
	}
	defer rt.leaveNative()
	val, err := holder.get(rt, k, holder.Value())
	if err != nil {
		return Undefined, err
	}
	// the snapshot only describes a value the reviver has not replaced
	if snap != nil && !sameValue(snap.val, val) {
		snap = nil
	}
	if val.kind == KindObject {
		o := val.obj()
		isArr, err := rt.isArrayValue(val)
		if err != nil {
			return Undefined, err
		}
		var keys []PropertyKey
		if isArr {
			n, err := rt.lengthOf(o)
			if err != nil {
				return Undefined, err
			}
			for i := int64(0); i < n; i++ {
				keys = append(keys, idxKey64(i))
			}
		} else {
			all, err := o.ownKeys(rt)
			if err != nil {
				return Undefined, err
			}
			for _, kk := range all {
				if kk.sym != nil {
					continue
				}
				d, ok, err := o.getOwnProperty(rt, kk)
				if err != nil {
					return Undefined, err
				}
				if ok && d.Enumerable {
					keys = append(keys, kk)
				}
			}
		}
		for i, kk := range keys {
			var cs *jsonSnap
			if snap != nil {
				if isArr {
					if i < len(snap.elems) {
						cs = snap.elems[i]
					}
				} else if kk.sym == nil {
					cs = snap.props[kk.name]
				}
			}
			nv, err := rt.internalize(o, kk, reviver, depth+1, cs)
			if err != nil {
				return Undefined, err
			}
			if nv.kind == KindUndefined {
				if _, err := o.deleteProp(rt, kk); err != nil {
					return Undefined, err
				}
			} else if _, err := rt.createDataProperty(o, kk, nv); err != nil {
				return Undefined, err
			}
		}
	}
	ctx := rt.NewObject()
	if snap != nil && val.kind != KindObject {
		rt.createDataProperty(ctx, wkey("source"), strVal(newFlatString(snap.src)))
	}
	return rt.call(reviver, holder.Value(), []Value{k.toValue(), val, ctx.Value()})
}

type jsonStringifier struct {
	rt       *Runtime
	replacer *Object
	propList []PropertyKey
	hasList  bool
	gap      string
	indent   string
	stack    []*Object
	b        *stringBuilder
	steps    int
}

// jsonCtlEscape holds the \u00XX escapes of the control characters.
var jsonCtlEscape = func() (t [32]string) {
	const hex = "0123456789abcdef"
	for c := range t {
		t[c] = "\\u00" + string(hex[c>>4]) + string(hex[c&15])
	}
	return
}()

// quoteJSON appends the JSON quoting of s to b. A string of control
// characters grows sixfold, so the work is bounded by MaxStringLength and
// polls for interrupts.
func quoteJSON(rt *Runtime, b *stringBuilder, s *jsString) error {
	const hex = "0123456789abcdef"
	b.appendUnit('"')
	f := s.flat()
	if s.ascii {
		start := 0
		escapes := 0
		for i := 0; i < len(f); i++ {
			c := f[i]
			if c >= 0x20 && c != '"' && c != '\\' {
				continue
			}
			if b.len() > MaxStringLength {
				// the result is already too long: the caller's length
				// check rejects it, so stop expanding escapes
				return nil
			}
			if escapes++; escapes&0xffff == 0 {
				if err := rt.checkInterrupt(); err != nil {
					return err
				}
			}
			b.appendASCII(f[start:i])
			switch c {
			case '"':
				b.appendASCII("\\\"")
			case '\\':
				b.appendASCII("\\\\")
			case '\b':
				b.appendASCII("\\b")
			case '\f':
				b.appendASCII("\\f")
			case '\n':
				b.appendASCII("\\n")
			case '\r':
				b.appendASCII("\\r")
			case '\t':
				b.appendASCII("\\t")
			default:
				b.appendASCII(jsonCtlEscape[c])
			}
			start = i + 1
		}
		b.appendASCII(f[start:])
		b.appendUnit('"')
		return nil
	}
	for i := 0; i < len(f); {
		if i&0xfff < 4 {
			if b.len() > MaxStringLength {
				return nil // too long already; rejected by the caller's length check
			}
			if i&0xfffff < 4 {
				if err := rt.checkInterrupt(); err != nil {
					return err
				}
			}
		}
		r, size := wtf8.DecodeRune(f[i:])
		switch {
		case r == '"':
			b.appendASCII("\\\"")
		case r == '\\':
			b.appendASCII("\\\\")
		case r == '\b':
			b.appendASCII("\\b")
		case r == '\f':
			b.appendASCII("\\f")
		case r == '\n':
			b.appendASCII("\\n")
		case r == '\r':
			b.appendASCII("\\r")
		case r == '\t':
			b.appendASCII("\\t")
		case r < 0x20 || (r >= 0xD800 && r <= 0xDFFF):
			b.appendASCII("\\u" + string(hex[(r>>12)&15]) + string(hex[(r>>8)&15]) + string(hex[(r>>4)&15]) + string(hex[r&15]))
		default:
			b.appendWTF8(f[i : i+size])
		}
		i += size
	}
	b.appendUnit('"')
	return nil
}

// serialize writes the value; returns false if the value is undefined
// (nothing written).
func (js *jsonStringifier) serialize(holder *Object, k PropertyKey, val Value) (bool, error) {
	rt := js.rt
	js.steps++
	if js.steps&0xfff == 0 {
		if err := rt.checkInterrupt(); err != nil {
			return false, err
		}
		if js.b.len() > MaxStringLength {
			return false, rt.rangeError("Invalid string length")
		}
		if js.b.len() > 1<<20 {
			if err := rt.chargeMem(1 << 14); err != nil {
				return false, err
			}
		}
	}
	var err error
	if val.kind == KindObject || val.kind == KindBigInt {
		tj, err := rt.getV(val, wkey("toJSON"))
		if err != nil {
			return false, err
		}
		if tj.IsCallable() {
			val, err = rt.call(tj.obj(), val, []Value{k.toValue()})
			if err != nil {
				return false, err
			}
		}
	}
	if js.replacer != nil {
		val, err = rt.call(js.replacer, holder.Value(), []Value{k.toValue(), val})
		if err != nil {
			return false, err
		}
	}
	if val.kind == KindObject {
		o := val.obj()
		if _, ok := o.internal.(rawJSONSlot); ok {
			if rv, ok := o.getOwnDataNoSide(wkey("rawJSON")); ok && rv.kind == KindString {
				js.b.appendStr(rv.str())
				return true, nil
			}
		}
		switch o.class {
		case classNumber:
			n, err := rt.ToNumber(val)
			if err != nil {
				return false, err
			}
			val = Number(n)
		case classString:
			s, err := rt.toString(val)
			if err != nil {
				return false, err
			}
			val = strVal(s)
		case classBoolean, classBigInt:
			val = o.prim()
		}
	}
	switch val.kind {
	case KindNull:
		js.b.appendASCII("null")
		return true, nil
	case KindBool:
		if val.num != 0 {
			js.b.appendASCII("true")
		} else {
			js.b.appendASCII("false")
		}
		return true, nil
	case KindString:
		if err := quoteJSON(rt, js.b, val.str()); err != nil {
			return false, err
		}
		if js.b.len() > MaxStringLength {
			return false, rt.rangeError("Invalid string length")
		}
		return true, nil
	case KindNumber:
		if math.IsInf(val.num, 0) || val.num != val.num {
			js.b.appendASCII("null")
		} else {
			js.b.appendStr(numberToJSString(val.num))
		}
		return true, nil
	case KindBigInt:
		return false, rt.typeError("Do not know how to serialize a BigInt")
	case KindObject:
		if val.obj().isCallable() {
			return false, nil
		}
		isArr, err := rt.isArrayValue(val)
		if err != nil {
			return false, err
		}
		if isArr {
			return true, js.array(val.obj())
		}
		return true, js.object(val.obj())
	}
	return false, nil
}

func (js *jsonStringifier) push(o *Object) error {
	for _, x := range js.stack {
		if x == o {
			return js.rt.typeError("Converting circular structure to JSON")
		}
	}
	if len(js.stack) >= maxJSONDepth {
		return js.rt.rangeError("Maximum call stack size exceeded")
	}
	js.stack = append(js.stack, o)
	return nil
}

func (js *jsonStringifier) object(o *Object) error {
	rt := js.rt
	if err := rt.enterNative(); err != nil {
		return err
	}
	defer rt.leaveNative()
	if err := js.push(o); err != nil {
		return err
	}
	stepback := js.indent
	js.indent += js.gap
	var keys []PropertyKey
	if js.hasList {
		keys = js.propList
	} else {
		all, err := o.ownKeys(rt)
		if err != nil {
			return err
		}
		for _, k := range all {
			if k.sym != nil {
				continue
			}
			if o.ex == nil {
				if d, ok := o.ordinaryGetOwn(k); ok && d.Enumerable {
					keys = append(keys, k)
				}
				continue
			}
			d, ok, err := o.getOwnProperty(rt, k)
			if err != nil {
				return err
			}
			if ok && d.Enumerable {
				keys = append(keys, k)
			}
		}
	}
	js.b.appendUnit('{')
	any := false
	for _, k := range keys {
		v, err := o.get(rt, k, o.Value())
		if err != nil {
			return err
		}
		mark := js.b.mark()
		if any {
			js.b.appendUnit(',')
		}
		if js.gap != "" {
			js.b.appendASCII("\n")
			js.b.appendWTF8(js.indent)
		}
		if err := quoteJSON(rt, js.b, newFlatString(k.name)); err != nil {
			return err
		}
		if js.b.len() > MaxStringLength {
			return rt.rangeError("Invalid string length")
		}
		js.b.appendUnit(':')
		if js.gap != "" {
			js.b.appendUnit(' ')
		}
		ok, err := js.serialize(o, k, v)
		if err != nil {
			return err
		}
		if !ok {
			js.b.reset(mark)
			continue
		}
		any = true
	}
	if any && js.gap != "" {
		js.b.appendASCII("\n")
		js.b.appendWTF8(stepback)
	}
	js.b.appendUnit('}')
	js.stack = js.stack[:len(js.stack)-1]
	js.indent = stepback
	return nil
}

func (js *jsonStringifier) array(o *Object) error {
	rt := js.rt
	if err := rt.enterNative(); err != nil {
		return err
	}
	defer rt.leaveNative()
	if err := js.push(o); err != nil {
		return err
	}
	stepback := js.indent
	js.indent += js.gap
	n, err := rt.lengthOf(o)
	if err != nil {
		return err
	}
	js.b.appendUnit('[')
	for i := int64(0); i < n; i++ {
		if i > 0 {
			js.b.appendUnit(',')
		}
		if js.gap != "" {
			js.b.appendASCII("\n")
			js.b.appendWTF8(js.indent)
		}
		v, err := rt.getIdx(o, i)
		if err != nil {
			return err
		}
		ok, err := js.serialize(o, idxKey64(i), v)
		if err != nil {
			return err
		}
		if !ok {
			js.b.appendASCII("null")
		}
	}
	if n > 0 && js.gap != "" {
		js.b.appendASCII("\n")
		js.b.appendWTF8(stepback)
	}
	js.b.appendUnit(']')
	js.stack = js.stack[:len(js.stack)-1]
	js.indent = stepback
	return nil
}

func (rt *Runtime) jsonStringify(v, replacer, space Value) (Value, error) {
	js := &jsonStringifier{rt: rt, b: newStringBuilder()}
	if replacer.kind == KindObject {
		if replacer.obj().isCallable() {
			js.replacer = replacer.obj()
		} else {
			isArr, err := rt.isArrayValue(replacer)
			if err != nil {
				return Undefined, err
			}
			if isArr {
				js.hasList = true
				ro := replacer.obj()
				n, err := rt.lengthOf(ro)
				if err != nil {
					return Undefined, err
				}
				seen := map[PropertyKey]bool{}
				for i := int64(0); i < n; i++ {
					e, err := rt.getIdx(ro, i)
					if err != nil {
						return Undefined, err
					}
					var item *jsString
					switch e.kind {
					case KindString:
						item = e.str()
					case KindNumber:
						item = numberToJSString(e.num)
					case KindObject:
						if c := e.obj().class; c == classString || c == classNumber {
							item, err = rt.toString(e)
							if err != nil {
								return Undefined, err
							}
						}
					}
					if item != nil {
						k := PropertyKey{name: item.flat()}
						if !seen[k] {
							seen[k] = true
							js.propList = append(js.propList, k)
						}
					}
				}
			}
		}
	}
	if space.kind == KindObject {
		switch space.obj().class {
		case classNumber:
			n, err := rt.ToNumber(space)
			if err != nil {
				return Undefined, err
			}
			space = Number(n)
		case classString:
			s, err := rt.toString(space)
			if err != nil {
				return Undefined, err
			}
			space = strVal(s)
		}
	}
	switch space.kind {
	case KindNumber:
		n := int(math.Min(10, toIntegerOrInfinity(space.num)))
		if n >= 1 {
			js.gap = strings.Repeat(" ", n)
		}
	case KindString:
		s := space.str()
		if s.n > 10 {
			s = s.Substring(0, 10)
		}
		js.gap = s.flat()
	}
	wrapper := rt.NewObject()
	rt.createDataProperty(wrapper, wkey(""), v)
	ok, err := js.serialize(wrapper, wkey(""), v)
	if err != nil {
		return Undefined, err
	}
	if !ok {
		return Undefined, nil
	}
	if js.b.len() > MaxStringLength {
		return Undefined, rt.rangeError("Invalid string length")
	}
	return strVal(js.b.String()), nil
}

func (rt *Runtime) initJSON() {
	j := rt.NewObject()
	rt.setGlobal("JSON", j.Value())
	j.setOwn(SymKey(SymToStringTag), strVal(newFlatString("JSON")), pConfigurable)
	rt.defineMethod(j, "parse", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		r := arg(args, 1)
		p := &jsonParser{rt: rt, s: s.flat(), track: r.IsCallable()}
		v, err := p.value()
		if err != nil {
			return Undefined, err
		}
		p.ws()
		if p.i < len(p.s) {
			return Undefined, p.fail("Unexpected non-whitespace character after JSON")
		}
		if r.IsCallable() {
			root := rt.NewObject()
			rt.createDataProperty(root, wkey(""), v)
			return rt.internalize(root, wkey(""), r.obj(), 0, p.snap)
		}
		return v, nil
	})
	rt.defineMethod(j, "stringify", 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.jsonStringify(arg(args, 0), arg(args, 1), arg(args, 2))
	})
	// JSON.rawJSON / JSON.isRawJSON (JSON.parse source text access)
	rt.defineMethod(j, "rawJSON", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.argStr(args, 0)
		if err != nil {
			return Undefined, err
		}
		text := s.flat()
		isWS := func(c byte) bool { return c == '\t' || c == '\n' || c == '\r' || c == ' ' }
		if text == "" || isWS(text[0]) || isWS(text[len(text)-1]) {
			return Undefined, rt.NewError(SyntaxErrorKind, "Invalid value for JSON.rawJSON")
		}
		if text[0] == '{' || text[0] == '[' {
			return Undefined, rt.NewError(SyntaxErrorKind, "Invalid value for JSON.rawJSON")
		}
		p := &jsonParser{rt: rt, s: text}
		if _, err := p.value(); err != nil {
			return Undefined, err
		}
		if p.i < len(p.s) {
			return Undefined, p.fail("Unexpected non-whitespace character after JSON")
		}
		o := rt.newObjectProto(nil)
		o.internal = rawJSONSlot{}
		o.setOwn(wkey("rawJSON"), strVal(s), pEnumerable)
		o.flags |= ofNonExtensible
		return o.Value(), nil
	})
	rt.defineMethod(j, "isRawJSON", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		if v.kind != KindObject {
			return Bool(false), nil
		}
		_, ok := v.obj().internal.(rawJSONSlot)
		return Bool(ok), nil
	})
}

// rawJSONSlot marks objects created by JSON.rawJSON ([[IsRawJSON]]).
type rawJSONSlot struct{}

// JSONStringify serializes v like JSON.stringify(v).
func (rt *Runtime) JSONStringify(v Value) (string, error) {
	r, err := rt.guard(func() (Value, error) { return rt.jsonStringify(v, Undefined, Undefined) })
	if err != nil || r.kind != KindString {
		return "", err
	}
	return r.str().GoString(), nil
}

// JSONParse parses JSON text into a JS value.
func (rt *Runtime) JSONParse(s string) (Value, error) {
	return rt.guard(func() (Value, error) {
		p := &jsonParser{rt: rt, s: wtf8.FromGo(s)}
		v, err := p.value()
		if err != nil {
			return Undefined, err
		}
		p.ws()
		if p.i < len(p.s) {
			return Undefined, p.fail("Unexpected non-whitespace character after JSON")
		}
		return v, nil
	})
}
