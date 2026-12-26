package js

import (
	"math"
	"strconv"
	"strings"
	"unsafe"

	"browser/js/internal/wtf8"
)

const maxJSONDepth = 5000

const jsonShapeCacheSize = 16 // power of two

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
	// kv and vals are stacks of the members and elements of the objects
	// and arrays being parsed (outside track mode): each object or array
	// is built in one go at its closing bracket, with exactly sized slots
	// and elements.
	kv   []jsonMember
	vals []Value
	// lastShape and shapes cache recently built plain shapes during this
	// parse so repeated objects with the same key sequence skip per-key
	// index checks, shape lookups and transition walks.
	lastShape *Shape
	shapes    [jsonShapeCacheSize]*Shape
	shapeHits int
}

type jsonMember struct {
	k string
	v Value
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

// fail reports a syntax error msg at p.i, in V8's words: "msg in JSON at
// position N (line L column C)", with N, L and C counted in UTF-16 code
// units as V8 does. The messages that name what was expected are given
// at the end of the input too; an unexpected token goes through
// unexpected.
func (p *jsonParser) fail(msg string) error {
	pos, line, col := p.location()
	in := " in JSON"
	if strings.HasSuffix(msg, "after JSON") {
		in = ""
	}
	return p.rt.newError(SyntaxErrorKind, "%s%s at position %d (line %d column %d)", msg, in, pos, line, col)
}

// location returns p.i as a UTF-16 offset and V8's line and column of it
// (a line ends at \n, \r or \r\n; both count from 1).
func (p *jsonParser) location() (pos, line, col int) {
	line = 1
	lineStart := 0
	end := min(p.i, len(p.s))
	for i := 0; i < end; i++ {
		c := p.s[i]
		switch {
		case c == '\r' && i+1 < end && p.s[i+1] == '\n':
			pos++
			continue // the line ends at the \n
		case c == '\r' || c == '\n':
			pos++
			line++
			lineStart = pos
			continue
		case c >= 0x80 && c < 0xC0:
			continue // a continuation byte
		case c >= 0xF0:
			pos++ // a supplementary character is two UTF-16 units
		}
		pos++
	}
	return pos, line, pos - lineStart + 1
}

// failPropertyName reports a missing property name: right after "{" a
// "}" would do too; after a comma only a name will (V8's two messages).
func (p *jsonParser) failPropertyName(first bool) error {
	if first {
		return p.fail("Expected property name or '}'")
	}
	return p.fail("Expected double-quoted property name")
}

// jsonContextChars and jsonMinSourceForContext are V8's limits for
// quoting the source around an unexpected token.
const (
	jsonContextChars        = 10
	jsonMinSourceForContext = 2*jsonContextChars + 1
)

// unexpected reports the token at p.i as V8 does: the end of the input,
// a number or a string by kind and position; the source "NaN",
// "Infinity", "undefined" or "[object Object]" as not valid JSON; any
// other token with the source, or the 10 UTF-16 units on each side of
// it when the source is longer than 20.
func (p *jsonParser) unexpected() error {
	if p.i >= len(p.s) {
		return p.rt.newError(SyntaxErrorKind, "Unexpected end of JSON input")
	}
	switch c := p.s[p.i]; {
	case c == '-' || c >= '0' && c <= '9':
		return p.fail("Unexpected number")
	case c == '"':
		return p.fail("Unexpected string")
	}
	switch p.s {
	case "NaN", "Infinity", "undefined", "[object Object]":
		return p.rt.newError(SyntaxErrorKind, "\"%s\" is not valid JSON", p.s)
	}
	// Decode only a bounded window around p.i instead of converting the entire
	// input string to UTF-16 (which could allocate hundreds of MiB on large JSON).
	if len(p.s) < jsonMinSourceForContext*4 {
		pos, _, _ := p.location()
		src := wtf8.ToUTF16(p.s)
		if pos >= len(src) {
			return p.rt.newError(SyntaxErrorKind, "Unexpected end of JSON input")
		}
		tok := wtf8.FromUTF16(src[pos : pos+1])
		if len(src) < jsonMinSourceForContext {
			return p.rt.newError(SyntaxErrorKind, "Unexpected token '%s', \"%s\" is not valid JSON", tok, p.s)
		}
		start, end := 0, len(src)
		pre, post := "", ""
		switch {
		case pos < jsonContextChars:
			end = pos + jsonContextChars
			post = "..."
		case pos < len(src)-jsonContextChars:
			start, end = pos-jsonContextChars, pos+jsonContextChars
			pre, post = "...", "..."
		default:
			start = pos - jsonContextChars
			pre = "..."
		}
		return p.rt.newError(SyntaxErrorKind, "Unexpected token '%s', %s\"%s\"%s is not valid JSON", tok, pre, wtf8.FromUTF16(src[start:end]), post)
	}
	winLo := max(p.i-jsonContextChars*4, 0)
	for winLo > 0 && winLo < len(p.s) && p.s[winLo]&0xC0 == 0x80 {
		winLo--
	}
	winHi := min(p.i+jsonContextChars*4+4, len(p.s))
	for winHi < len(p.s) && p.s[winHi]&0xC0 == 0x80 {
		winHi++
	}
	sub := p.s[winLo:winHi]
	localPos := wtf8.Len16(p.s[winLo:p.i])
	src := wtf8.ToUTF16(sub)
	if localPos >= len(src) {
		return p.rt.newError(SyntaxErrorKind, "Unexpected end of JSON input")
	}
	tok := wtf8.FromUTF16(src[localPos : localPos+1])
	start := max(localPos-jsonContextChars, 0)
	end := min(localPos+jsonContextChars, len(src))
	pre, post := "", ""
	if winLo > 0 || start > 0 {
		pre = "..."
	}
	if winHi < len(p.s) || end < len(src) {
		post = "..."
	}
	return p.rt.newError(SyntaxErrorKind, "Unexpected token '%s', %s\"%s\"%s is not valid JSON", tok, pre, wtf8.FromUTF16(src[start:end]), post)
}

// literal checks that the keyword w starts at p.i and steps over it; at
// the first character that differs it reports that one as unexpected.
func (p *jsonParser) literal(w string) error {
	for k := 0; k < len(w); k++ {
		if p.i+k >= len(p.s) || p.s[p.i+k] != w[k] {
			p.i += k
			return p.unexpected()
		}
	}
	p.i += len(w)
	return nil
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
		return Undefined, p.unexpected()
	}
	c := p.s[p.i]
	switch {
	case c == '{' && !p.track:
		return p.object()
	case c == '[' && !p.track:
		return p.array()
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
		for first := true; ; first = false {
			p.ws()
			if p.i >= len(p.s) || p.s[p.i] != '"' {
				return Undefined, p.failPropertyName(first)
			}
			k, _, err := p.str()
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
		s, ascii, err := p.str()
		if err != nil {
			return Undefined, err
		}
		if ascii {
			return Value{kind: KindString, ref: newFlatStringKnown(s, len(s), true)}, nil
		}
		return wstr(s), nil
	case c == 't':
		if err := p.literal("true"); err != nil {
			return Undefined, err
		}
		return valTrue, nil
	case c == 'f':
		if err := p.literal("false"); err != nil {
			return Undefined, err
		}
		return valFalse, nil
	case c == 'n':
		if err := p.literal("null"); err != nil {
			return Undefined, err
		}
		return Null, nil
	case c == '-' || (c >= '0' && c <= '9'):
		return p.num()
	}
	return Undefined, p.unexpected()
}

// object parses an object (p.s[p.i] == '{'), outside track mode.
func (p *jsonParser) object() (Value, error) {
	p.depth++
	if p.depth > maxJSONDepth {
		return Undefined, p.rt.rangeError("Maximum call stack size exceeded (JSON nesting too deep)")
	}
	p.i++
	base := len(p.kv)
	var o *Object // built early for objects of more than jsonFlushMembers members
	p.ws()
	if p.i < len(p.s) && p.s[p.i] == '}' {
		p.i++
		p.depth--
		return p.rt.NewObject().Value(), nil
	}
	for first := true; ; first = false {
		p.ws()
		if p.i >= len(p.s) || p.s[p.i] != '"' {
			return Undefined, p.failPropertyName(first)
		}
		k, _, err := p.str()
		if err != nil {
			return Undefined, err
		}
		p.ws()
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			return Undefined, p.fail("Expected ':' after property name")
		}
		p.i++
		v, err := p.value0()
		if err != nil {
			return Undefined, err
		}
		if len(p.kv)-base >= jsonFlushMembers {
			// a large object: move the members into it now, so that the
			// stack stays small (with duplicate keys the object itself
			// stays small too)
			if o == nil {
				o = p.buildObject(p.kv[base:])
			} else {
				p.addMembers(o, p.kv[base:])
			}
			clear(p.kv[base:])
			p.kv = p.kv[:base]
		}
		if len(p.kv) == cap(p.kv) {
			if err := p.growKV(); err != nil {
				return Undefined, err
			}
		}
		p.kv = append(p.kv, jsonMember{k, v})
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == ',' {
			p.i++
			continue
		}
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
			p.depth--
			if o == nil {
				o = p.buildObject(p.kv[base:])
			} else {
				p.addMembers(o, p.kv[base:])
			}
			clear(p.kv[base:])
			p.kv = p.kv[:base]
			return o.Value(), nil
		}
		return Undefined, p.fail("Expected ',' or '}' after property value")
	}
}

// growKV and growVals double the member and element stacks, charging the
// new backing array before it is allocated: they hold every member of the
// objects being parsed until the closing brace (with duplicate keys the
// finished object stays small, so nothing else would be charged).
func (p *jsonParser) growKV() error {
	c := 2*cap(p.kv) + 16
	if err := p.rt.chargeMem(c * int(unsafe.Sizeof(jsonMember{}))); err != nil {
		return err
	}
	kv := make([]jsonMember, len(p.kv), c)
	copy(kv, p.kv)
	p.kv = kv
	return nil
}

func (p *jsonParser) growVals() error {
	c := 2*cap(p.vals) + 16
	if err := p.rt.chargeMem(c * int(sizeValue)); err != nil {
		return err
	}
	vals := make([]Value, len(p.vals), c)
	copy(vals, p.vals)
	p.vals = vals
	return nil
}

// jsonShapeSlot hashes kv's key count and boundary keys into a slot of
// jsonParser.shapes.
func jsonShapeSlot(kv []jsonMember) int {
	n := len(kv)
	first := kv[0].k
	last := kv[n-1].k
	h := uint(n)*31 + uint(len(first))*17 + uint(len(last))*7
	if len(first) > 0 {
		h ^= uint(first[0])
	}
	if len(last) > 0 {
		h ^= uint(last[len(last)-1]) << 3
	}
	return int(h) & (jsonShapeCacheSize - 1)
}

// shapeMatchesKV reports whether sh (a cached plain, non-dict, non-index
// shape built by buildObject) has the exact same key sequence as kv.
func shapeMatchesKV(sh *Shape, kv []jsonMember) bool {
	if sh == nil || len(sh.props) != len(kv) {
		return false
	}
	props := sh.props
	for i := range kv {
		if props[i].key.name != kv[i].k {
			return false
		}
	}
	return true
}

// buildObject creates the object with members kv (CreateDataProperty in
// order: a later duplicate key overwrites the earlier value).
func (p *jsonParser) buildObject(kv []jsonMember) *Object {
	rt := p.rt
	n := len(kv)
	if n > 0 && n <= maxShapeTransitions {
		sh := p.lastShape
		if !shapeMatchesKV(sh, kv) {
			sh = p.shapes[jsonShapeSlot(kv)]
			if !shapeMatchesKV(sh, kv) {
				sh = nil
			}
		}
		if sh != nil {
			p.shapeHits++
			p.lastShape = sh
			rt.alloc(allocObject + 32*n)
			o := newObjectSlots(sh, rt.objectProto, n)
			o.slots = o.slots[:n]
			for i := range kv {
				o.slots[i] = kv[i].v
			}
			return o
		}
	}
	rt.alloc(allocObject)
	o := newObjectSlots(rt.emptyShape, rt.objectProto, n)
	p.addMembers(o, kv)
	// Cache plain shapes (non-dict, no array-index keys, no duplicates:
	// every member became a pDefault slot in order).
	if n > 0 && n <= maxShapeTransitions && !o.shape.dict && o.shape.idxKeys == 0 && len(o.shape.props) == n && len(o.elems) == 0 {
		p.lastShape = o.shape
		p.shapes[jsonShapeSlot(kv)] = o.shape
	}
	return o
}

// addMembers adds the members kv to o in order.
func (p *jsonParser) addMembers(o *Object, kv []jsonMember) {
	rt := p.rt
	rt.alloc(32 * len(kv))
	for i := range kv {
		k := PropertyKey{name: kv[i].k}
		if !maybeIndex(k.name) && o.shape.lookup(k) < 0 {
			o.addSlot(k, pDefault, kv[i].v)
		} else {
			rt.createDataProperty(o, k, kv[i].v)
		}
	}
}

// jsonFlushMembers is the member count from which an object being parsed
// is created before its closing brace and filled in batches.
const jsonFlushMembers = 4096

// array parses an array (p.s[p.i] == '['), outside track mode.
func (p *jsonParser) array() (Value, error) {
	p.depth++
	if p.depth > maxJSONDepth {
		return Undefined, p.rt.rangeError("Maximum call stack size exceeded (JSON nesting too deep)")
	}
	p.i++
	base := len(p.vals)
	p.ws()
	if p.i < len(p.s) && p.s[p.i] == ']' {
		p.i++
		p.depth--
		return p.rt.newArrayFromSlice(nil).Value(), nil
	}
	for {
		v, err := p.value0()
		if err != nil {
			return Undefined, err
		}
		if len(p.vals)-base >= maxDenseElems {
			return Undefined, p.rt.rangeError("Invalid array length")
		}
		if len(p.vals) == cap(p.vals) {
			if err := p.growVals(); err != nil {
				return Undefined, err
			}
		}
		p.vals = append(p.vals, v)
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == ',' {
			p.i++
			continue
		}
		if p.i < len(p.s) && p.s[p.i] == ']' {
			p.i++
			p.depth--
			elems := make([]Value, len(p.vals)-base)
			copy(elems, p.vals[base:])
			clear(p.vals[base:])
			p.vals = p.vals[:base]
			return p.rt.newArrayFromSlice(elems).Value(), nil
		}
		return Undefined, p.fail("Expected ',' or ']' after array element")
	}
}

func (p *jsonParser) num() (Value, error) {
	start := p.i
	// fast path: an integer of at most 15 digits (exact in a float64)
	neg := p.s[p.i] == '-'
	j := p.i
	if neg {
		j++
	}
	if d0 := j; j < len(p.s) && p.s[j] >= '1' && p.s[j] <= '9' {
		var n int64
		for j < len(p.s) && p.s[j] >= '0' && p.s[j] <= '9' && j-d0 < 15 {
			n = n*10 + int64(p.s[j]-'0')
			j++
		}
		if j == len(p.s) || p.s[j] != '.' && p.s[j] != 'e' && p.s[j] != 'E' && (p.s[j] < '0' || p.s[j] > '9') {
			p.i = j
			if neg {
				n = -n
			}
			return Value{kind: KindNumber, num: float64(n)}, nil
		}
	} else if j < len(p.s) && p.s[j] == '0' && (j+1 == len(p.s) || p.s[j+1] != '.' && p.s[j+1] != 'e' && p.s[j+1] != 'E' && (p.s[j+1] < '0' || p.s[j+1] > '9')) {
		p.i = j + 1
		if neg {
			return Value{kind: KindNumber, num: math.Copysign(0, -1)}, nil
		}
		return Value{kind: KindNumber}, nil
	}
	if p.s[p.i] == '-' {
		p.i++
	}
	if p.i >= len(p.s) {
		return Undefined, p.fail("No number after minus sign")
	}
	if p.s[p.i] == '0' {
		p.i++
		if p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			return Undefined, p.unexpected() // a leading zero
		}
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

// str parses a string literal; ascii reports that the result is ASCII.
func (p *jsonParser) str() (s string, ascii bool, err error) {
	p.i++ // opening quote
	start := p.i
	// fast path: no escapes
	var hi byte
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == '"' {
			s := p.s[start:p.i]
			p.i++
			return s, hi < 0x80, nil
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			return "", false, p.fail("Bad control character in string literal")
		}
		hi |= c
		p.i++
	}
	var b []byte
	b = append(b, p.s[start:p.i]...)
	surr := false // a \u escape produced a surrogate unit
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			if surr {
				return normalizeJoined(b), false, nil
			}
			return string(b), hi < 0x80, nil
		case c < 0x20:
			return "", false, p.fail("Bad control character in string literal")
		case c == '\\':
			p.i++
			if p.i >= len(p.s) {
				return "", false, p.fail("Bad escaped character")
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
				// reported at the first character that is not a hex
				// digit, as V8 does
				var v uint64
				for k := 0; k < 4; k++ {
					d, ok := hexDigit(p.s, p.i)
					if !ok {
						return "", false, p.fail("Bad Unicode escape")
					}
					v = v<<4 | uint64(d)
					p.i++
				}
				if v >= 0xD800 && v <= 0xDFFF {
					surr = true
				}
				if v >= 0x80 {
					hi = 0x80
				}
				b = wtf8.AppendUnit(b, uint16(v))
			default:
				p.i--
				return "", false, p.fail("Bad escaped character")
			}
		default:
			hi |= c
			b = append(b, c)
			p.i++
		}
	}
	return "", false, p.fail("Unterminated string")
}

// hexDigit returns the value of the hex digit s[i]; ok is false past the
// end of s or for any other character.
func hexDigit(s string, i int) (byte, bool) {
	if i >= len(s) {
		return 0, false
	}
	switch c := s[i]; {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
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
		var n int64 // array length; the index keys are made one at a time
		if isArr {
			if n, err = rt.lengthOf(o); err != nil {
				return Undefined, err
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
		if !isArr {
			n = int64(len(keys))
		}
		for i := int64(0); i < n; i++ {
			// the reviver may have made the array huge: stay interruptible
			if err := rt.tick(i); err != nil {
				return Undefined, err
			}
			var kk PropertyKey
			var cs *jsonSnap
			if isArr {
				kk = idxKey64(i)
				if snap != nil && i < int64(len(snap.elems)) {
					cs = snap.elems[i]
				}
			} else {
				kk = keys[i]
				if snap != nil && kk.sym == nil {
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
	keys     []jsonKey // keys[i]: the key under which stack[i] was reached
	lastKey  jsonKey   // the key of the value being serialized
	b        *stringBuilder
	steps    int
	// plainProtos: %Object.prototype% and %Array.prototype% are ordinary
	// and neither they nor their prototypes have a "toJSON" property (as
	// of the start of the call; see noToJSON)
	plainProtos bool
}

// jsonKey is the key of a value being serialized: a property key, or an
// array index (turned into a key only when toJSON or a replacer needs it).
type jsonKey struct {
	k   PropertyKey
	i   int64
	idx bool
}

func (k jsonKey) value() Value {
	if k.idx {
		return idxKey64(k.i).toValue()
	}
	return k.k.toValue()
}

func (k jsonKey) key() PropertyKey {
	if k.idx {
		return idxKey64(k.i)
	}
	return k.k
}

// noToJSON reports whether o certainly has no "toJSON" property: an
// ordinary object without an own one whose prototype is %Object.prototype%
// or %Array.prototype% while those have none either. The prototypes were
// checked when the call started; script that runs during the call (a
// getter, a toJSON or replacer function) may add one, so the flag is
// dropped as soon as any script runs (see serialize).
func (js *jsonStringifier) noToJSON(o *Object) bool {
	if !js.plainProtos || o.ex != nil || o.proto != js.rt.objectProto && o.proto != js.rt.arrayProto {
		return false
	}
	return o.shape.lookup(wkey("toJSON")) < 0
}

// protosWithoutToJSON reports whether %Object.prototype% and
// %Array.prototype% (and their prototype chains) are ordinary and have no
// "toJSON" property.
func (rt *Runtime) protosWithoutToJSON() bool {
	for _, p := range [...]*Object{rt.arrayProto, rt.objectProto} {
		for ; p != nil; p = p.proto {
			if p.ex != nil || p.shape.lookup(wkey("toJSON")) >= 0 {
				return false
			}
		}
	}
	return true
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
	return quoteJSONFlat(rt, b, s.flat(), s.ascii)
}

// quoteJSONFlat is quoteJSON for the flat form f of a string.
func quoteJSONFlat(rt *Runtime, b *stringBuilder, f string, ascii bool) error {
	const hex = "0123456789abcdef"
	b.appendUnit('"')
	if ascii {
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
		if b.len()+len(f)-start > MaxStringLength {
			return rt.rangeError("Invalid string length")
		}
		b.appendASCII(f[start:])
		b.appendUnit('"')
		return rt.chargeBuilder(b)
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
func (js *jsonStringifier) serialize(holder *Object, k jsonKey, val Value) (bool, error) {
	rt := js.rt
	js.lastKey = k
	js.steps++
	if js.steps&0xfff == 0 {
		if err := rt.checkInterrupt(); err != nil {
			return false, err
		}
		if js.b.len() > MaxStringLength {
			return false, rt.rangeError("Invalid string length")
		}
	}
	if err := rt.chargeBuilder(js.b); err != nil {
		return false, err
	}
	var err error
	if val.kind == KindBigInt || val.kind == KindObject && !js.noToJSON(val.ref.(*Object)) {
		// (a getter may run script)
		js.plainProtos = false
		tj, err := rt.getV(val, wkey("toJSON"))
		if err != nil {
			return false, err
		}
		if tj.IsCallable() {
			val, err = rt.call(tj.obj(), val, []Value{k.value()})
			if err != nil {
				return false, err
			}
		}
	}
	if js.replacer != nil {
		js.plainProtos = false
		val, err = rt.call(js.replacer, holder.Value(), []Value{k.value(), val})
		if err != nil {
			return false, err
		}
	}
	if val.kind == KindObject {
		o := val.obj()
		if _, ok := o.internal.(rawJSONSlot); ok {
			if rv, ok := o.getOwnDataNoSide(wkey("rawJSON")); ok && rv.kind == KindString {
				rs := rv.str()
				if js.b.len()+rs.n > MaxStringLength {
					return false, rt.rangeError("Invalid string length")
				}
				js.b.appendStr(rs)
				if err := rt.chargeBuilder(js.b); err != nil {
					return false, err
				}
				return true, nil
			}
		}
		switch o.class {
		case classNumber:
			js.plainProtos = false // valueOf may run script
			n, err := rt.ToNumber(val)
			if err != nil {
				return false, err
			}
			val = Number(n)
		case classString:
			js.plainProtos = false // toString may run script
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
		} else if x := val.num; x == math.Trunc(x) && x > -1e15 && x < 1e15 {
			// an integer: its decimal form (-0 is "0")
			n0 := len(js.b.buf)
			js.b.buf = strconv.AppendInt(js.b.buf, int64(x), 10)
			js.b.n += len(js.b.buf) - n0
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
	for i, x := range js.stack {
		if x == o {
			return js.rt.typeError("%s", js.circularMessage(i))
		}
	}
	if len(js.stack) >= maxJSONDepth {
		return js.rt.rangeError("Maximum call stack size exceeded")
	}
	js.stack = append(js.stack, o)
	js.keys = append(js.keys, js.lastKey)
	return nil
}

// circularMessage is V8's TypeError text for a cycle back to stack[start]
// closed by js.lastKey: the path from that object, with only the first
// two and the last link when it is longer.
func (js *jsonStringifier) circularMessage(start int) string {
	const prefix, postfix = 2, 1
	var b strings.Builder
	b.WriteString("Converting circular structure to JSON\n    --> starting at object with constructor '")
	b.WriteString(js.rt.jsonConstructorName(js.stack[start]))
	b.WriteString("'")
	line := func(i int) {
		b.WriteString("\n    |     ")
		b.WriteString(js.keys[i].describe())
		b.WriteString(" -> object with constructor '")
		b.WriteString(js.rt.jsonConstructorName(js.stack[i]))
		b.WriteString("'")
	}
	n := len(js.stack)
	i := start + 1
	for end := min(n, start+1+prefix); i < end; i++ {
		line(i)
	}
	if n > i+postfix {
		b.WriteString("\n    |     ...")
	}
	for i = max(i, n-postfix); i < n; i++ {
		line(i)
	}
	b.WriteString("\n    --- ")
	b.WriteString(js.lastKey.describe())
	b.WriteString(" closes the circle")
	return b.String()
}

// describe names a key as V8's cycle message does.
func (k jsonKey) describe() string {
	if k.idx {
		return "index " + strconv.FormatInt(k.i, 10)
	}
	return "property '" + k.k.String() + "'"
}

// jsonConstructorName is the name of o's constructor for the cycle
// message, found without running script: the name of the "constructor"
// data property on its prototype chain, else Array or Object.
func (rt *Runtime) jsonConstructorName(o *Object) string {
	if cv := v8DataLookup(o, wkey("constructor")); cv.kind == KindObject {
		if nv, ok := cv.obj().getOwnDataNoSide(wkey("name")); ok && nv.kind == KindString && nv.str().Len() != 0 {
			return nv.str().GoString()
		}
	}
	if o.class == classArray {
		return "Array"
	}
	return "Object"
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
	if sh := o.shape; !js.hasList && o.ex == nil && !sh.dict && sh.idxKeys == 0 && len(o.elems) == 0 {
		if err := js.plainObject(o, sh); err != nil {
			return err
		}
		js.stack = js.stack[:len(js.stack)-1]
		js.keys = js.keys[:len(js.keys)-1]
		js.indent = stepback
		return nil
	}
	var keys []PropertyKey
	if js.hasList {
		keys = js.propList
	} else {
		if o.ex != nil {
			js.plainProtos = false
		}
		all, err := o.ownKeys(rt)
		if err != nil {
			return err
		}
		for i, k := range all {
			if err := rt.tick(int64(i)); err != nil {
				return err
			}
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
		js.plainProtos = false // getter or exotic [[Get]] may mutate prototypes
		v, err := o.get(rt, k, o.Value())
		if err != nil {
			return err
		}
		mark := js.b.mark()
		if any {
			js.b.appendUnit(',')
		}
		if js.gap != "" {
			if js.b.len()+1+len(js.indent) > MaxStringLength {
				return rt.rangeError("Invalid string length")
			}
			js.b.appendASCII("\n")
			js.b.appendWTF8(js.indent)
			if err := rt.chargeBuilder(js.b); err != nil {
				return err
			}
		}
		if err := quoteJSONFlat(rt, js.b, k.name, wtf8.IsASCII(k.name)); err != nil {
			return err
		}
		if js.b.len() > MaxStringLength {
			return rt.rangeError("Invalid string length")
		}
		js.b.appendUnit(':')
		if js.gap != "" {
			js.b.appendUnit(' ')
		}
		ok, err := js.serialize(o, jsonKey{k: k}, v)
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
	js.keys = js.keys[:len(js.keys)-1]
	js.indent = stepback
	return nil
}

// plainObject writes the members of an ordinary object o with the
// non-dictionary shape sh and no index keys: its keys, in order, are the
// enumerable string keys of sh (whose property list does not change; the
// object may change shape while its values are serialized, in which case
// the remaining values are read with [[Get]]).
func (js *jsonStringifier) plainObject(o *Object, sh *Shape) error {
	rt := js.rt
	props := sh.props
	js.b.appendUnit('{')
	any := false
	for i := range props {
		p := &props[i]
		if p.key.sym != nil || p.flags&pEnumerable == 0 {
			continue
		}
		k := p.key
		var v Value
		if o.shape == sh && p.flags&pAccessor == 0 {
			v = o.slots[i]
		} else {
			js.plainProtos = false // a getter may run script
			var err error
			if v, err = o.get(rt, k, o.Value()); err != nil {
				return err
			}
		}
		mark := js.b.mark()
		if any {
			js.b.appendUnit(',')
		}
		if js.gap != "" {
			js.b.appendASCII("\n")
			js.b.appendWTF8(js.indent)
		}
		if err := quoteJSONFlat(rt, js.b, k.name, wtf8.IsASCII(k.name)); err != nil {
			return err
		}
		if js.b.len() > MaxStringLength {
			return rt.rangeError("Invalid string length")
		}
		js.b.appendUnit(':')
		if js.gap != "" {
			js.b.appendUnit(' ')
		}
		ok, err := js.serialize(o, jsonKey{k: k}, v)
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
		js.b.appendWTF8(js.indent[:len(js.indent)-len(js.gap)])
	}
	js.b.appendUnit('}')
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
			if js.b.len()+1+len(js.indent) > MaxStringLength {
				return rt.rangeError("Invalid string length")
			}
			js.b.appendASCII("\n")
			js.b.appendWTF8(js.indent)
			if err := rt.chargeBuilder(js.b); err != nil {
				return err
			}
		}
		var v Value
		if o.class == classArray && o.ex == nil && i < int64(len(o.elems)) && o.elems[i].kind != kindEmpty {
			v = o.elems[i]
		} else {
			js.plainProtos = false // a getter may run script
			if v, err = rt.getIdx(o, i); err != nil {
				return err
			}
		}
		ok, err := js.serialize(o, jsonKey{i: i, idx: true}, v)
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
	js.keys = js.keys[:len(js.keys)-1]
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
					// a sparse replacer array can be 2^32-1 long
					if err := rt.tick(i); err != nil {
						return Undefined, err
					}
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
							// the list and the set: key, map entry, slice slot
							if err := rt.chargeMem(len(k.name) + 64); err != nil {
								return Undefined, err
							}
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
	js.plainProtos = js.replacer == nil && rt.protosWithoutToJSON()
	wrapper := rt.NewObject()
	rt.createDataProperty(wrapper, wkey(""), v)
	ok, err := js.serialize(wrapper, jsonKey{k: wkey("")}, v)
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
			return Undefined, rt.newError(SyntaxErrorKind, "Invalid value for JSON.rawJSON")
		}
		if text[0] == '{' || text[0] == '[' {
			return Undefined, rt.newError(SyntaxErrorKind, "Invalid value for JSON.rawJSON")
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
