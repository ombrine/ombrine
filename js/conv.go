package js

import (
	"math"
	"math/big"
	"reflect"
	"strings"
)

// ToBoolean implements ToBoolean.
func (rt *Runtime) ToBoolean(v Value) bool { return toBoolean(v) }

func toBoolean(v Value) bool {
	switch v.kind {
	case KindBool, KindNumber: // a Boolean's num is 0 or 1
		return v.num == v.num && v.num != 0
	case KindString:
		return v.str().n != 0
	case KindObject:
		// B.3.6.1: an object with [[IsHTMLDDA]] is falsy
		return v.obj().flags&ofHTMLDDA == 0
	case KindBigInt:
		return v.big().Sign() != 0
	}
	return v.kind == KindSymbol
}

// toPrimitive implements ToPrimitive. hint: "default", "number", "string".
func (rt *Runtime) toPrimitive(v Value, hint string) (Value, error) {
	if v.kind != KindObject {
		return v, nil
	}
	o := v.obj()
	ex, err := rt.getMethod(v, SymKey(SymToPrimitive))
	if err != nil {
		return Undefined, err
	}
	if ex != nil {
		r, err := rt.call(ex, v, []Value{wstr(hint)})
		if err != nil {
			return Undefined, err
		}
		if r.kind == KindObject {
			return Undefined, rt.typeError("Cannot convert object to primitive value")
		}
		return r, nil
	}
	if hint == "default" {
		hint = "number"
	}
	return rt.ordinaryToPrimitive(o, hint)
}

func (rt *Runtime) ordinaryToPrimitive(o *Object, hint string) (Value, error) {
	names := [2]string{"valueOf", "toString"}
	if hint == "string" {
		names = [2]string{"toString", "valueOf"}
	}
	for _, n := range names {
		f, err := o.get(rt, wkey(n), o.Value())
		if err != nil {
			return Undefined, err
		}
		if f.IsCallable() {
			r, err := rt.call(f.obj(), o.Value(), nil)
			if err != nil {
				return Undefined, err
			}
			if r.kind != KindObject {
				return r, nil
			}
		}
	}
	return Undefined, rt.typeError("Cannot convert object to primitive value")
}

// ToNumber implements ToNumber.
func (rt *Runtime) ToNumber(v Value) (float64, error) {
	switch v.kind {
	case KindNumber:
		return v.num, nil
	case KindUndefined:
		return math.NaN(), nil
	case KindNull:
		return 0, nil
	case KindBool:
		return v.num, nil
	case KindString:
		return stringToNumber(v.str().flat()), nil
	case KindSymbol:
		return 0, rt.typeError("Cannot convert a Symbol value to a number")
	case KindBigInt:
		return 0, rt.typeError("Cannot convert a BigInt value to a number")
	}
	if rt.apiDepth == 0 && v.kind == KindObject {
		// Called by the host outside any engine entry: converting an object
		// runs script (valueOf/toString), which needs the panic guard and
		// the time/memory limits of a proper entry.
		var f float64
		err := rt.guardErr(func() error {
			var err error
			f, err = rt.ToNumber(v)
			return err
		})
		return f, err
	}
	p, err := rt.toPrimitive(v, "number")
	if err != nil {
		return 0, err
	}
	return rt.ToNumber(p)
}

// toNumeric returns a number or bigint value.
func (rt *Runtime) toNumeric(v Value) (Value, error) {
	if v.kind == KindNumber || v.kind == KindBigInt {
		return v, nil
	}
	p, err := rt.toPrimitive(v, "number")
	if err != nil {
		return Undefined, err
	}
	if p.kind == KindBigInt {
		return p, nil
	}
	f, err := rt.ToNumber(p)
	return Number(f), err
}

// ToString implements ToString, returning a Go string.
func (rt *Runtime) ToString(v Value) (string, error) {
	if rt.apiDepth == 0 && v.kind == KindObject {
		// see ToNumber
		var s string
		err := rt.guardErr(func() error {
			var err error
			s, err = rt.ToString(v)
			return err
		})
		return s, err
	}
	s, err := rt.toString(v)
	if err != nil {
		return "", err
	}
	return s.GoString(), nil
}

var (
	strUndefined = newFlatString("undefined")
	strNull      = newFlatString("null")
	strTrue      = newFlatString("true")
	strFalse     = newFlatString("false")
	strNaN       = newFlatString("NaN")
	strObjectObj = newFlatString("[object Object]")
)

// toString implements ToString.
func (rt *Runtime) toString(v Value) (*jsString, error) {
	switch v.kind {
	case KindString:
		return v.str(), nil
	case KindNumber:
		return numberToJSString(v.num), nil
	case KindUndefined:
		return strUndefined, nil
	case KindNull:
		return strNull, nil
	case KindBool:
		if v.num != 0 {
			return strTrue, nil
		}
		return strFalse, nil
	case KindBigInt:
		return newFlatString(v.big().String()), nil
	case KindSymbol:
		return nil, rt.typeError("Cannot convert a Symbol value to a string")
	}
	p, err := rt.toPrimitive(v, "string")
	if err != nil {
		return nil, err
	}
	return rt.toString(p)
}

var smallIntStrings [1024]*jsString

func init() {
	for i := range smallIntStrings {
		smallIntStrings[i] = newFlatString(numberToString(float64(i)))
	}
	primeSharedStrings()
}

// primeSharedStrings computes the lazily cached UTF-16 view of every string
// that is shared by all runtimes. Runtimes run on different goroutines, so
// a shared string must never be written after package initialization.
func primeSharedStrings() {
	shared := []*jsString{emptyString, strUndefined, strNull, strTrue, strFalse, strNaN, strObjectObj,
		strObject, strBoolean, strNumber, strString, strSymbol, strBigint, strFunction}
	shared = append(shared, strCache[:]...)
	shared = append(shared, smallIntStrings[:]...)
	for _, w := range wellKnownSymbols {
		shared = append(shared, w.sym.desc)
	}
	for _, s := range shared {
		if s != nil {
			s.units()
		}
	}
}

func numberToJSString(f float64) *jsString {
	if f >= 0 && f < 1024 && f == math.Trunc(f) && !(f == 0 && math.Signbit(f)) {
		return smallIntStrings[int(f)]
	}
	if f == 0 {
		return smallIntStrings[0]
	}
	return newFlatString(numberToString(f))
}

// toPropertyKey implements ToPropertyKey.
func (rt *Runtime) toPropertyKey(v Value) (PropertyKey, error) {
	switch v.kind {
	case KindString:
		return PropertyKey{name: v.str().flat()}, nil
	case KindSymbol:
		return PropertyKey{sym: v.sym()}, nil
	case KindNumber:
		return numKey(v.num), nil
	}
	p, err := rt.toPrimitive(v, "string")
	if err != nil {
		return PropertyKey{}, err
	}
	if p.kind == KindSymbol {
		return PropertyKey{sym: p.sym()}, nil
	}
	s, err := rt.toString(p)
	if err != nil {
		return PropertyKey{}, err
	}
	return PropertyKey{name: s.flat()}, nil
}

// ToObject implements ToObject.
func (rt *Runtime) ToObject(v Value) (*Object, error) {
	switch v.kind {
	case KindObject:
		return v.obj(), nil
	case KindUndefined, KindNull:
		return nil, rt.typeError("Cannot convert undefined or null to object")
	}
	return rt.wrapPrimitive(v), nil
}

func (rt *Runtime) wrapPrimitive(v Value) *Object {
	var o *Object
	switch v.kind {
	case KindBool:
		o = rt.newObjectProto(rt.booleanProto)
		o.class = classBoolean
	case KindNumber:
		o = rt.newObjectProto(rt.numberProto)
		o.class = classNumber
	case KindString:
		o = rt.newStringObject(v.str(), rt.stringProto)
		return o
	case KindSymbol:
		o = rt.newObjectProto(rt.symbolProto)
		o.class = classSymbol
	case KindBigInt:
		o = rt.newObjectProto(rt.bigintProto)
		o.class = classBigInt
	}
	o.ext().primitive = v
	return o
}

func (rt *Runtime) toInt32(v Value) (int32, error) {
	if v.kind == KindNumber {
		return toInt32(v.num), nil
	}
	f, err := rt.ToNumber(v)
	return toInt32(f), err
}

func (rt *Runtime) toUint32(v Value) (uint32, error) {
	if v.kind == KindNumber {
		return toUint32(v.num), nil
	}
	f, err := rt.ToNumber(v)
	return toUint32(f), err
}

func (rt *Runtime) toIntegerOrInfinity(v Value) (float64, error) {
	if v.kind == KindNumber {
		return toIntegerOrInfinity(v.num), nil
	}
	f, err := rt.ToNumber(v)
	return toIntegerOrInfinity(f), err
}

// toLength implements ToLength.
func (rt *Runtime) toLength(v Value) (int64, error) {
	f, err := rt.toIntegerOrInfinity(v)
	if err != nil {
		return 0, err
	}
	if f <= 0 {
		return 0, nil
	}
	if f > 9007199254740991 {
		return 9007199254740991, nil
	}
	return int64(f), nil
}

// toIndex implements ToIndex.
func (rt *Runtime) toIndex(v Value) (int64, error) {
	if v.kind == KindUndefined {
		return 0, nil
	}
	f, err := rt.toIntegerOrInfinity(v)
	if err != nil {
		return 0, err
	}
	if f < 0 || f > 9007199254740991 {
		return 0, rt.rangeError("Invalid index")
	}
	return int64(f), nil
}

// toIndexOr is toIndex with the RangeError fail makes from the integer
// value that is out of range (V8 names the argument in the message).
func (rt *Runtime) toIndexOr(v Value, fail func(f float64) error) (int64, error) {
	if v.kind == KindUndefined {
		return 0, nil
	}
	f, err := rt.toIntegerOrInfinity(v)
	if err != nil {
		return 0, err
	}
	if f < 0 || f > 9007199254740991 {
		return 0, fail(f)
	}
	return int64(f), nil
}

// lengthOf implements LengthOfArrayLike.
func (rt *Runtime) lengthOf(o *Object) (int64, error) {
	if o.class == classArray && o.ex == nil {
		return int64(o.alen), nil
	}
	v, err := o.get(rt, wkey("length"), o.Value())
	if err != nil {
		return 0, err
	}
	return rt.toLength(v)
}

// typeOf implements the typeof operator.
func typeOf(v Value) *jsString {
	switch v.kind {
	case KindUndefined:
		return strUndefined
	case KindNull:
		return strObject
	case KindBool:
		return strBoolean
	case KindNumber:
		return strNumber
	case KindString:
		return strString
	case KindSymbol:
		return strSymbol
	case KindBigInt:
		return strBigint
	case KindObject:
		if f := v.obj().flags; f&(ofCallable|ofHTMLDDA) != 0 {
			if f&ofHTMLDDA != 0 {
				return strUndefined // B.3.6.3
			}
			return strFunction
		}
	}
	return strObject
}

var (
	strObject   = newFlatString("object")
	strBoolean  = newFlatString("boolean")
	strNumber   = newFlatString("number")
	strString   = newFlatString("string")
	strSymbol   = newFlatString("symbol")
	strBigint   = newFlatString("bigint")
	strFunction = newFlatString("function")
)

// looseEquals implements IsLooselyEqual (==).
func (rt *Runtime) looseEquals(a, b Value) (bool, error) {
	for i := 0; i < 8; i++ {
		if a.kind == b.kind {
			return strictEqualsSameKind(a, b), nil
		}
		if a.IsNullish() && b.IsNullish() {
			return true, nil
		}
		// B.3.6.2: an object with [[IsHTMLDDA]] == undefined / null
		if a.kind == KindObject && b.IsNullish() {
			return a.obj().flags&ofHTMLDDA != 0, nil
		}
		if b.kind == KindObject && a.IsNullish() {
			return b.obj().flags&ofHTMLDDA != 0, nil
		}
		switch {
		case a.kind == KindNumber && b.kind == KindString:
			return a.num == stringToNumber(b.str().flat()), nil
		case a.kind == KindString && b.kind == KindNumber:
			return stringToNumber(a.str().flat()) == b.num, nil
		case a.kind == KindBigInt && b.kind == KindString:
			bi, ok := stringToBigInt(b.str().flat())
			if !ok {
				return false, nil
			}
			return a.big().Cmp(bi) == 0, nil
		case a.kind == KindString && b.kind == KindBigInt:
			a, b = b, a
			continue
		case a.kind == KindBool:
			a = Number(a.num)
			continue
		case b.kind == KindBool:
			b = Number(b.num)
			continue
		case (a.kind == KindString || a.kind == KindNumber || a.kind == KindBigInt || a.kind == KindSymbol) && b.kind == KindObject:
			p, err := rt.toPrimitive(b, "default")
			if err != nil {
				return false, err
			}
			b = p
			continue
		case a.kind == KindObject && (b.kind == KindString || b.kind == KindNumber || b.kind == KindBigInt || b.kind == KindSymbol):
			p, err := rt.toPrimitive(a, "default")
			if err != nil {
				return false, err
			}
			a = p
			continue
		case a.kind == KindBigInt && b.kind == KindNumber:
			return bigEqualsNumber(a.big(), b.num), nil
		case a.kind == KindNumber && b.kind == KindBigInt:
			return bigEqualsNumber(b.big(), a.num), nil
		}
		return false, nil
	}
	return false, nil
}

func bigEqualsNumber(b *big.Int, f float64) bool {
	if f != f || math.IsInf(f, 0) || f != math.Trunc(f) {
		return false
	}
	bf := new(big.Float).SetInt(b)
	return bf.Cmp(big.NewFloat(f)) == 0
}

// compareValues implements IsLessThan. Returns (result, undefined?) where
// undefined means NaN involved.
func (rt *Runtime) lessThan(a, b Value, leftFirst bool) (bool, bool, error) {
	var px, py Value
	var err error
	if leftFirst {
		if px, err = rt.toPrimitive(a, "number"); err != nil {
			return false, false, err
		}
		if py, err = rt.toPrimitive(b, "number"); err != nil {
			return false, false, err
		}
	} else {
		if py, err = rt.toPrimitive(b, "number"); err != nil {
			return false, false, err
		}
		if px, err = rt.toPrimitive(a, "number"); err != nil {
			return false, false, err
		}
	}
	if px.kind == KindString && py.kind == KindString {
		return px.str().Compare(py.str()) < 0, false, nil
	}
	if px.kind == KindBigInt && py.kind == KindString {
		bi, ok := stringToBigInt(py.str().flat())
		if !ok {
			return false, true, nil
		}
		return px.big().Cmp(bi) < 0, false, nil
	}
	if px.kind == KindString && py.kind == KindBigInt {
		bi, ok := stringToBigInt(px.str().flat())
		if !ok {
			return false, true, nil
		}
		return bi.Cmp(py.big()) < 0, false, nil
	}
	nx, err := rt.toNumeric(px)
	if err != nil {
		return false, false, err
	}
	ny, err := rt.toNumeric(py)
	if err != nil {
		return false, false, err
	}
	if nx.kind == KindNumber && ny.kind == KindNumber {
		if nx.num != nx.num || ny.num != ny.num {
			return false, true, nil
		}
		return nx.num < ny.num, false, nil
	}
	if nx.kind == KindBigInt && ny.kind == KindBigInt {
		return nx.big().Cmp(ny.big()) < 0, false, nil
	}
	// mixed bigint/number
	if nx.kind == KindBigInt {
		f := ny.num
		if f != f {
			return false, true, nil
		}
		if math.IsInf(f, 0) {
			return f > 0, false, nil
		}
		return new(big.Float).SetInt(nx.big()).Cmp(big.NewFloat(f)) < 0, false, nil
	}
	f := nx.num
	if f != f {
		return false, true, nil
	}
	if math.IsInf(f, 0) {
		return f < 0, false, nil
	}
	return big.NewFloat(f).Cmp(new(big.Float).SetInt(ny.big())) < 0, false, nil
}

func stringToBigInt(s string) (*big.Int, bool) {
	s = trimJSSpace(s)
	if s == "" {
		return new(big.Int), true
	}
	base := 10
	if len(s) > 2 && s[0] == '0' {
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 10 {
			s = s[2:]
		}
	}
	if base == 10 && (strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-")) {
		if len(s) == 1 {
			return nil, false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 && base == 10 && (c == '+' || c == '-') {
			continue
		}
		if digitVal(c) >= base {
			return nil, false
		}
	}
	// Reject values beyond the BigInt size limit before converting:
	// decimal conversion is quadratic in the number of digits.
	digits := strings.TrimLeft(strings.TrimLeft(s, "+-"), "0")
	if !bigDigitsFit(len(digits), base) {
		return bigTooLarge, false
	}
	b, ok := new(big.Int).SetString(s, base)
	return b, ok
}

// bigTooLarge is returned (with ok == false) by stringToBigInt for digit
// strings that exceed the BigInt size limit.
var bigTooLarge = new(big.Int)

// getMethod implements GetMethod: returns nil for undefined/null.
func (rt *Runtime) getMethod(v Value, k PropertyKey) (*Object, error) {
	var f Value
	var err error
	if v.kind == KindObject {
		f, err = v.obj().get(rt, k, v)
	} else {
		f, err = rt.getV(v, k)
	}
	if err != nil {
		return nil, err
	}
	if f.IsNullish() {
		return nil, nil
	}
	if !f.IsCallable() {
		return nil, rt.notCallable(f)
	}
	return f.obj(), nil
}

// getMethodNamed is getMethod for the callers where V8 names the property
// and its holder when the value is not callable (proxy traps, Iterator.from).
func (rt *Runtime) getMethodNamed(v Value, k PropertyKey) (*Object, error) {
	var f Value
	var err error
	if v.kind == KindObject {
		f, err = v.obj().get(rt, k, v)
	} else {
		f, err = rt.getV(v, k)
	}
	if err != nil {
		return nil, err
	}
	if f.IsNullish() {
		return nil, nil
	}
	if !f.IsCallable() {
		return nil, rt.typeError("'%s' returned for property '%s' of object '%s' is not a function", rt.v8Str(f), k.String(), rt.v8Str(v))
	}
	return f.obj(), nil
}

// getV implements GetV (property access on any value).
func (rt *Runtime) getV(v Value, k PropertyKey) (Value, error) {
	switch v.kind {
	case KindObject:
		return v.obj().get(rt, k, v)
	case KindString:
		s := v.str()
		if k.sym == nil {
			if k.name == "length" {
				return Number(float64(s.n)), nil
			}
			if i, ok := arrayIndex(k.name); ok && int(i) < s.n {
				return strVal(unitString(s.At(int(i)))), nil
			}
		}
		return rt.stringProto.get(rt, k, v)
	case KindNumber:
		return rt.numberProto.get(rt, k, v)
	case KindBool:
		return rt.booleanProto.get(rt, k, v)
	case KindSymbol:
		return rt.symbolProto.get(rt, k, v)
	case KindBigInt:
		return rt.bigintProto.get(rt, k, v)
	}
	return Undefined, rt.typeError("Cannot read properties of %s (reading '%s')", rt.v8Str(v), k.String())
}

// invoke calls method k on v.
func (rt *Runtime) invoke(v Value, k PropertyKey, args ...Value) (Value, error) {
	f, err := rt.getV(v, k)
	if err != nil {
		return Undefined, err
	}
	if !f.IsCallable() {
		return Undefined, rt.notCallable(f)
	}
	return rt.call(f.obj(), v, args)
}

// instanceOf implements InstanceofOperator.
func (rt *Runtime) instanceOf(v, target Value) (bool, error) {
	if target.kind != KindObject {
		return false, rt.typeError("Right-hand side of 'instanceof' is not an object")
	}
	h, err := rt.getMethod(target, SymKey(SymHasInstance))
	if err != nil {
		return false, err
	}
	if h != nil {
		r, err := rt.call(h, target, []Value{v})
		if err != nil {
			return false, err
		}
		return toBoolean(r), nil
	}
	if !target.IsCallable() {
		return false, rt.typeError("Right-hand side of 'instanceof' is not callable")
	}
	return rt.ordinaryHasInstance(target, v)
}

func (rt *Runtime) ordinaryHasInstance(c, v Value) (bool, error) {
	if !c.IsCallable() {
		return false, nil
	}
	co := c.obj()
	if co.fn != nil && co.fn.kind == fkBound {
		return rt.instanceOf(v, co.fn.bound.target.Value())
	}
	if v.kind != KindObject {
		return false, nil
	}
	p, err := co.get(rt, wkey("prototype"), c)
	if err != nil {
		return false, err
	}
	if p.kind != KindObject {
		return false, rt.typeError("Function has non-object prototype in instanceof check")
	}
	proto := p.obj()
	o := v.obj()
	for i := 0; ; i++ {
		if i > 100000 {
			return false, rt.rangeError("prototype chain too long")
		}
		var err error
		o, err = o.getPrototypeOf(rt)
		if err != nil {
			return false, err
		}
		if o == nil {
			return false, nil
		}
		if o == proto {
			return true, nil
		}
	}
}

// isArray implements IsArray (sees through proxies).
func (rt *Runtime) isArrayValue(v Value) (bool, error) {
	if v.kind != KindObject {
		return false, nil
	}
	o := v.obj()
	for i := 0; i < 10000; i++ {
		if o.class == classArray {
			return true, nil
		}
		if ph, ok := o.ex.(*proxyHandler); ok {
			if ph.target == nil {
				return false, rt.typeError("Cannot perform 'IsArray' on a proxy that has been revoked")
			}
			o = ph.target
			continue
		}
		if he, ok := o.ex.(*hostExotic); ok {
			if ha, ok := he.hooks.(HostArrayHooks); ok {
				return ha.IsArray(), nil
			}
		}
		return false, nil
	}
	return false, rt.rangeError("Maximum call stack size exceeded")
}

// speciesConstructor implements SpeciesConstructor.
func (rt *Runtime) speciesConstructor(o *Object, def *Object) (*Object, error) {
	c, err := o.get(rt, wkey("constructor"), o.Value())
	if err != nil {
		return nil, err
	}
	if c.kind == KindUndefined {
		return def, nil
	}
	if c.kind != KindObject {
		return nil, rt.typeError("The .constructor property is not an object")
	}
	s, err := c.obj().get(rt, SymKey(SymSpecies), c)
	if err != nil {
		return nil, err
	}
	if s.IsNullish() {
		return def, nil
	}
	if s.kind == KindObject && s.obj().isConstructor() {
		return s.obj(), nil
	}
	return nil, rt.typeError("object.constructor[Symbol.species] is not a constructor")
}

// requireObjectCoercible.
func (rt *Runtime) requireObjectCoercible(v Value, what string) error {
	if v.IsNullish() {
		return rt.typeError("%s called on null or undefined", what)
	}
	return nil
}

// toPropertyDescriptor implements ToPropertyDescriptor.
func (rt *Runtime) toPropertyDescriptor(v Value) (PropertyDescriptor, error) {
	var d PropertyDescriptor
	if v.kind != KindObject {
		return d, rt.typeError("Property description must be an object: %s", rt.v8Str(v))
	}
	o := v.obj()
	get := func(name string) (Value, bool, error) {
		k := wkey(name)
		has, err := o.hasProperty(rt, k)
		if err != nil || !has {
			return Undefined, false, err
		}
		val, err := o.get(rt, k, v)
		return val, true, err
	}
	if x, ok, err := get("enumerable"); err != nil {
		return d, err
	} else if ok {
		d.HasEnumerable, d.Enumerable = true, toBoolean(x)
	}
	if x, ok, err := get("configurable"); err != nil {
		return d, err
	} else if ok {
		d.HasConfigurable, d.Configurable = true, toBoolean(x)
	}
	if x, ok, err := get("value"); err != nil {
		return d, err
	} else if ok {
		d.HasValue, d.Value = true, x
	}
	if x, ok, err := get("writable"); err != nil {
		return d, err
	} else if ok {
		d.HasWritable, d.Writable = true, toBoolean(x)
	}
	if x, ok, err := get("get"); err != nil {
		return d, err
	} else if ok {
		if !x.IsUndefined() && !x.IsCallable() {
			return d, rt.typeError("Getter must be a function: %s", rt.v8Str(x))
		}
		d.HasGet, d.Get = true, x
	}
	if x, ok, err := get("set"); err != nil {
		return d, err
	} else if ok {
		if !x.IsUndefined() && !x.IsCallable() {
			return d, rt.typeError("Setter must be a function: %s", rt.v8Str(x))
		}
		d.HasSet, d.Set = true, x
	}
	if (d.HasGet || d.HasSet) && (d.HasValue || d.HasWritable) {
		return d, rt.typeError("Invalid property descriptor. Cannot both specify accessors and a value or writable attribute, %s", rt.v8Str(v))
	}
	return d, nil
}

// fromPropertyDescriptor implements FromPropertyDescriptor.
func (rt *Runtime) fromPropertyDescriptor(d PropertyDescriptor) *Object {
	o := rt.NewObject()
	if d.HasValue {
		o.setOwn(wkey("value"), d.Value, pDefault)
	}
	if d.HasWritable {
		o.setOwn(wkey("writable"), Bool(d.Writable), pDefault)
	}
	if d.HasGet {
		g := d.Get
		if g.kind != KindObject {
			g = Undefined
		}
		o.setOwn(wkey("get"), g, pDefault)
	}
	if d.HasSet {
		st := d.Set
		if st.kind != KindObject {
			st = Undefined
		}
		o.setOwn(wkey("set"), st, pDefault)
	}
	if d.HasEnumerable {
		o.setOwn(wkey("enumerable"), Bool(d.Enumerable), pDefault)
	}
	if d.HasConfigurable {
		o.setOwn(wkey("configurable"), Bool(d.Configurable), pDefault)
	}
	return o
}

// ---- values in error messages ----

// v8Str renders v the way V8 prints a value inside an error message: a
// primitive as its string, a function as its source text, an error as
// "name: message", an object whose toString is the original
// Object.prototype.toString as #<ConstructorName>, and any other object as
// [object Tag]. No script runs.
func (rt *Runtime) v8Str(v Value) string {
	switch v.kind {
	case KindObject:
		return rt.v8ObjStr(v.obj())
	case KindString:
		return v.str().GoString()
	case KindSymbol:
		return v.sym().String()
	}
	s, _ := rt.toStringNoSide(v)
	return s
}

// v8DataLookup finds a data property along the prototype chain without
// running script. A proxy is looked through to its target; an accessor
// counts as undefined.
func v8DataLookup(o *Object, k PropertyKey) Value {
	for depth := 0; o != nil && depth < 1000; depth++ {
		if p, ok := o.ex.(*proxyHandler); ok {
			o = p.target
			continue
		}
		if v, ok := o.getOwnDataNoSide(k); ok {
			return v
		}
		if o.shape.lookup(k) >= 0 {
			return Undefined
		}
		o = o.proto
	}
	return Undefined
}

// isObjectProtoToString reports whether v is an original
// Object.prototype.toString (of any realm).
func isObjectProtoToString(v Value) bool {
	if v.kind != KindObject {
		return false
	}
	fd := v.obj().fn
	return fd != nil && fd.kind == fkNative && fd.native != nil &&
		reflect.ValueOf(fd.native).Pointer() == reflect.ValueOf(nativeFn(objectProtoToString)).Pointer()
}

func (rt *Runtime) v8ObjStr(o *Object) string {
	// a callable proxy prints as its target function
	for depth := 0; depth < 100 && o.isCallable(); depth++ {
		p, ok := o.ex.(*proxyHandler)
		if !ok || p.target == nil {
			break
		}
		o = p.target
	}
	_, isProxy := o.ex.(*proxyHandler)
	if !isProxy && o.class == classFunction && o.fn != nil {
		return rt.functionToString(o).GoString()
	}
	ts := v8DataLookup(o, wkey("toString"))
	isErr := o.class == classError
	if !isErr && ts.kind == KindObject && rt.errorProto != nil {
		if ev, ok := rt.errorProto.getOwnDataNoSide(wkey("toString")); ok && ev.kind == KindObject && ev.obj() == ts.obj() && ts.obj().fn != nil && ts.obj().fn.kind == fkNative {
			isErr = true
		}
	}
	if isErr {
		name, msg := "", ""
		if nv := v8DataLookup(o, wkey("name")); nv.kind == KindString {
			name = nv.str().GoString()
		}
		if mv := v8DataLookup(o, wkey("message")); mv.kind == KindString {
			msg = mv.str().GoString()
		}
		if name == "" {
			return msg
		}
		if msg == "" {
			return name
		}
		return name + ": " + msg
	}
	if isObjectProtoToString(ts) {
		if cv := v8DataLookup(o, wkey("constructor")); cv.kind == KindObject {
			c := cv.obj()
			if _, cp := c.ex.(*proxyHandler); !cp && c.class == classFunction && c.fn != nil {
				if nv, ok := c.getOwnDataNoSide(wkey("name")); ok && nv.kind == KindString && nv.str().Len() != 0 {
					return "#<" + nv.str().GoString() + ">"
				}
			}
		}
	}
	tag := v8ClassName(o)
	if tv := v8DataLookup(o, SymKey(SymToStringTag)); tv.kind == KindString {
		tag = tv.str().GoString()
	}
	return "[object " + tag + "]"
}

// v8ClassName is the builtin tag V8 falls back to in v8ObjStr.
func v8ClassName(o *Object) string {
	if _, ok := o.ex.(*proxyHandler); ok {
		if o.isCallable() {
			return "Function"
		}
		return "Object"
	}
	switch o.class {
	case classArray:
		return "Array"
	case classFunction:
		return "Function"
	case classError:
		return "Error"
	case classBoolean:
		return "Boolean"
	case classNumber:
		return "Number"
	case classString:
		return "String"
	case classSymbol:
		return "Symbol"
	case classBigInt:
		return "BigInt"
	case classDate:
		return "Date"
	case classRegExp:
		return "RegExp"
	case classArguments:
		return "Arguments"
	case classTypedArray:
		if ta := taOf(o); ta != nil {
			return taInfos[ta.kind].name
		}
	}
	if o.isCallable() {
		return "Function"
	}
	return "Object"
}

// v8CallSite renders a value V8 has no source text for in "... is not a
// function" / "... is not iterable" messages thrown by builtins: the
// typeof name, followed by the value for null, booleans, numbers and
// (quoted, cut at 100 code units) strings.
func (rt *Runtime) v8CallSite(v Value) string {
	t := typeOf(v).GoString()
	switch v.kind {
	case KindNull:
		return t + " null"
	case KindBool:
		if v.num != 0 {
			return t + " true"
		}
		return t + " false"
	case KindNumber:
		return t + " " + numberToString(v.num)
	case KindString:
		s := v.str()
		if s.Len() > 100 {
			return t + " \"" + s.Substring(0, 100).GoString() + "<...>\""
		}
		return t + " \"" + s.GoString() + "\""
	}
	return t
}

// nullThis is the TypeError of a builtin method called on null or undefined.
func (rt *Runtime) nullThis(method string) error {
	return rt.typeError("%s called on null or undefined", method)
}

// badThis is the TypeError of a builtin method called on a receiver of
// the wrong kind.
func (rt *Runtime) badThis(method string, this Value) error {
	return rt.typeError("Method %s called on incompatible receiver %s", method, rt.v8Str(this))
}

// notCallable is the TypeError a builtin throws for an argument that must
// be a function.
func (rt *Runtime) notCallable(v Value) error {
	return rt.typeError("%s is not a function", rt.v8CallSite(v))
}

// v8TypeArticle names the type of v with its article, as in "which is a
// number and not a function".
func v8TypeArticle(v Value) string {
	switch v.kind {
	case KindUndefined:
		return "undefined"
	case KindNull:
		return "null"
	case KindObject:
		if v.obj().isCallable() {
			return "a function"
		}
		return "an object"
	}
	return "a " + typeOf(v).GoString()
}
