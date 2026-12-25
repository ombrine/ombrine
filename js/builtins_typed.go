package js

import (
	"encoding/binary"
	"math"
	"math/big"

	"browser/internal/sharedmem"
)

// ---------------------------------------------------------------------------
// Kinds

type taKind uint8

const (
	taInt8 taKind = iota
	taUint8
	taUint8Clamped
	taInt16
	taUint16
	taInt32
	taUint32
	taFloat16
	taFloat32
	taFloat64
	taBigInt64
	taBigUint64
	numTypedKinds = 12
)

type taInfo struct {
	name string
	size int
	big  bool
}

var taInfos = [numTypedKinds]taInfo{
	{"Int8Array", 1, false},
	{"Uint8Array", 1, false},
	{"Uint8ClampedArray", 1, false},
	{"Int16Array", 2, false},
	{"Uint16Array", 2, false},
	{"Int32Array", 4, false},
	{"Uint32Array", 4, false},
	{"Float16Array", 2, false},
	{"Float32Array", 4, false},
	{"Float64Array", 8, false},
	{"BigInt64Array", 8, true},
	{"BigUint64Array", 8, true},
}

// abMaxBytes caps a single buffer allocation.
const abMaxBytes = 1<<31 - 1 // fits int on 32-bit targets

// ---------------------------------------------------------------------------
// Internal records

type arrayBuffer struct {
	data      []byte
	detached  bool
	maxLen    int
	resizable bool
	shared    bool
	hostOwned bool // NewHostArrayBuffer: not detachable by script, not charged (wasm_support.go)
	// hostResize, for a resizable host-owned buffer, performs resize(n)
	// (the host then updates data with SetHostArrayBufferData)
	hostResize func(n int) error
	// sm backs a SharedArrayBuffer (atomics.go); smOwner: this Runtime
	// created it and accounts for its bytes
	sm      *sharedmem.Buffer
	smOwner bool
}

type typedArray struct {
	kind     taKind
	buf      *Object
	ab       *arrayBuffer
	offset   int
	fixedLen int
	tracking bool
}

type dataView struct {
	buf      *Object
	ab       *arrayBuffer
	offset   int
	fixedLen int
	tracking bool
}

func (ta *typedArray) size() int   { return taInfos[ta.kind].size }
func (ta *typedArray) isBig() bool { return taInfos[ta.kind].big }

// outOfBounds implements IsTypedArrayOutOfBounds (incl. detached).
func (ta *typedArray) outOfBounds() bool {
	if ta.ab.detached {
		return true
	}
	ta.ab.sync()
	bl := len(ta.ab.data)
	if ta.offset > bl {
		return true
	}
	if !ta.tracking && ta.offset+ta.fixedLen*ta.size() > bl {
		return true
	}
	return false
}

// length returns the current element length (0 if out of bounds).
func (ta *typedArray) length() int {
	if ta.outOfBounds() {
		return 0
	}
	if ta.tracking {
		return (len(ta.ab.data) - ta.offset) / ta.size()
	}
	return ta.fixedLen
}

func (ta *typedArray) byteLength() int { return ta.length() * ta.size() }

// get reads element i (must be in range).
func (ta *typedArray) get(i int) Value {
	sz := ta.size()
	off := ta.offset + i*sz
	return taRawGet(ta.kind, ta.ab.data[off:off+sz], true)
}

// getOr returns element i or undefined if out of range.
func (ta *typedArray) getOr(i int) Value {
	if i < 0 || i >= ta.length() {
		return Undefined
	}
	return ta.get(i)
}

// putNumeric writes an already converted numeric value if i is in range.
func (ta *typedArray) putNumeric(i int, nv Value) {
	if i < 0 || i >= ta.length() {
		return
	}
	sz := ta.size()
	off := ta.offset + i*sz
	taRawSet(ta.kind, ta.ab.data[off:off+sz], nv, true)
}

// set converts v and writes element i (TypedArraySetElement).
func (ta *typedArray) set(rt *Runtime, i int, v Value) error {
	nv, err := rt.toNumericForTA(ta, v)
	if err != nil {
		return err
	}
	ta.putNumeric(i, nv)
	return nil
}

func (ta *typedArray) validIndex(n float64) (int, bool) {
	if n != math.Trunc(n) || n < 0 || (n == 0 && math.Signbit(n)) {
		return 0, false
	}
	if n >= float64(ta.length()) {
		return 0, false
	}
	return int(n), true
}

func (rt *Runtime) toNumericForTA(ta *typedArray, v Value) (Value, error) {
	if ta.isBig() {
		b, err := rt.taToBigInt(v)
		if err != nil {
			return Undefined, err
		}
		return bigVal(b), nil
	}
	if v.kind == KindNumber {
		return v, nil
	}
	f, err := rt.ToNumber(v)
	if err != nil {
		return Undefined, err
	}
	return Number(f), nil
}

// taToBigInt implements ToBigInt.
func (rt *Runtime) taToBigInt(v Value) (*big.Int, error) {
	p, err := rt.toPrimitive(v, "number")
	if err != nil {
		return nil, err
	}
	switch p.kind {
	case KindBigInt:
		return p.big(), nil
	case KindBool:
		if p.num != 0 {
			return big.NewInt(1), nil
		}
		return new(big.Int), nil
	case KindString:
		b, ok := stringToBigInt(p.str().flat())
		if !ok {
			return nil, rt.newError(SyntaxErrorKind, "Cannot convert %s to a BigInt", p.str().GoString())
		}
		return b, nil
	case KindNumber:
		return nil, rt.typeError("Cannot convert %s to a BigInt", numberToString(p.num))
	}
	return nil, rt.typeError("Cannot convert %s to a BigInt", rt.v8Str(p))
}

func (dv *dataView) outOfBounds() bool {
	if dv.ab.detached {
		return true
	}
	dv.ab.sync()
	bl := len(dv.ab.data)
	if dv.offset > bl {
		return true
	}
	if !dv.tracking && dv.offset+dv.fixedLen > bl {
		return true
	}
	return false
}

func (dv *dataView) byteLength() int {
	if dv.outOfBounds() {
		return 0
	}
	if dv.tracking {
		return len(dv.ab.data) - dv.offset
	}
	return dv.fixedLen
}

// ---------------------------------------------------------------------------
// Raw element encoding

var taBigMask64 = new(big.Int).SetUint64(math.MaxUint64)

func taBigToUint64(b *big.Int) uint64 {
	if b.IsUint64() {
		return b.Uint64()
	}
	return new(big.Int).And(b, taBigMask64).Uint64()
}

func taRawGet(k taKind, b []byte, little bool) Value {
	var bo binary.ByteOrder = binary.BigEndian
	if little {
		bo = binary.LittleEndian
	}
	switch k {
	case taInt8:
		return Int(int(int8(b[0])))
	case taUint8, taUint8Clamped:
		return Int(int(b[0]))
	case taInt16:
		return Int(int(int16(bo.Uint16(b))))
	case taUint16:
		return Int(int(bo.Uint16(b)))
	case taInt32:
		return Int(int(int32(bo.Uint32(b))))
	case taUint32:
		return Number(float64(bo.Uint32(b)))
	case taFloat16:
		return Number(taF16ToF64(bo.Uint16(b)))
	case taFloat32:
		return Number(float64(math.Float32frombits(bo.Uint32(b))))
	case taFloat64:
		return Number(math.Float64frombits(bo.Uint64(b)))
	case taBigInt64:
		return bigVal(big.NewInt(int64(bo.Uint64(b))))
	case taBigUint64:
		return bigVal(new(big.Int).SetUint64(bo.Uint64(b)))
	}
	return Undefined
}

// taRawSet stores an already converted value (Number for numeric kinds,
// BigInt for bigint kinds).
func taRawSet(k taKind, b []byte, v Value, little bool) {
	var bo binary.ByteOrder = binary.BigEndian
	if little {
		bo = binary.LittleEndian
	}
	if k == taBigInt64 || k == taBigUint64 {
		if v.kind != KindBigInt {
			bo.PutUint64(b, 0) // defensive: callers convert first
			return
		}
		bo.PutUint64(b, taBigToUint64(v.big()))
		return
	}
	f := v.num
	if v.kind != KindNumber {
		f = math.NaN() // defensive: callers convert first
	}
	switch k {
	case taInt8, taUint8:
		b[0] = byte(toUint32(f))
	case taUint8Clamped:
		switch {
		case !(f > 0):
			b[0] = 0
		case f >= 255:
			b[0] = 255
		default:
			b[0] = byte(math.RoundToEven(f))
		}
	case taInt16, taUint16:
		bo.PutUint16(b, uint16(toUint32(f)))
	case taInt32, taUint32:
		bo.PutUint32(b, toUint32(f))
	case taFloat16:
		bo.PutUint16(b, taF64ToF16(f))
	case taFloat32:
		if f != f {
			bo.PutUint32(b, 0x7FC00000) // canonical NaN
		} else {
			bo.PutUint32(b, math.Float32bits(float32(f)))
		}
	case taFloat64:
		if f != f {
			bo.PutUint64(b, 0x7FF8000000000000) // canonical NaN
		} else {
			bo.PutUint64(b, math.Float64bits(f))
		}
	}
}

// taF64ToF16 converts to IEEE binary16 with round-half-even.
func taF64ToF16(f float64) uint16 {
	var sign uint16
	if math.Signbit(f) {
		sign = 0x8000
	}
	if f != f {
		return 0x7e00
	}
	a := math.Abs(f)
	if a >= 65520 { // includes +Inf
		return sign | 0x7c00
	}
	if a < 6.103515625e-05 { // subnormal range (< 2^-14)
		m := math.RoundToEven(a * (1 << 24))
		return sign | uint16(m) // m == 1024 yields the smallest normal
	}
	fr, exp := math.Frexp(a) // a = fr * 2^exp, fr in [0.5,1)
	e := exp - 1
	mant := math.RoundToEven((fr*2 - 1) * 1024)
	if mant == 1024 {
		mant = 0
		e++
	}
	if e > 15 {
		return sign | 0x7c00
	}
	return sign | uint16(e+15)<<10 | uint16(mant)
}

func taF16ToF64(h uint16) float64 {
	sign := 1.0
	if h&0x8000 != 0 {
		sign = -1
	}
	e := int(h>>10) & 0x1f
	m := float64(h & 0x3ff)
	switch e {
	case 0:
		return sign * math.Ldexp(m, -24)
	case 31:
		if m != 0 {
			return math.NaN()
		}
		return math.Inf(int(sign))
	}
	return sign * math.Ldexp(1+m/1024, e-15)
}

// ---------------------------------------------------------------------------
// Integer-indexed exotic behaviour

type taExotic struct{}

func taNumericIndex(k PropertyKey) (float64, bool) {
	if k.sym != nil {
		return 0, false
	}
	s := k.name
	if i, ok := arrayIndex(s); ok {
		return float64(i), true
	}
	if s == "" {
		return 0, false
	}
	c := s[0]
	if !(c >= '0' && c <= '9' || c == '-' || c == 'I' || c == 'N') {
		return 0, false
	}
	if s == "-0" {
		return math.Copysign(0, -1), true
	}
	n := stringToNumber(s)
	if numberToString(n) == s {
		return n, true
	}
	return 0, false
}

func taOf(o *Object) *typedArray {
	if o == nil || o.class != classTypedArray {
		return nil
	}
	ta, _ := o.internal.(*typedArray)
	return ta
}

func (taExotic) getOwn(rt *Runtime, o *Object, k PropertyKey) (PropertyDescriptor, bool, error) {
	if n, ok := taNumericIndex(k); ok {
		ta := taOf(o)
		i, ok := ta.validIndex(n)
		if !ok {
			return PropertyDescriptor{}, false, nil
		}
		return dataDesc(ta.get(i), true, true, true), true, nil
	}
	d, ok := o.ordinaryGetOwn(k)
	return d, ok, nil
}

func (taExotic) defineOwn(rt *Runtime, o *Object, k PropertyKey, d PropertyDescriptor) (bool, error) {
	if n, ok := taNumericIndex(k); ok {
		ta := taOf(o)
		i, ok := ta.validIndex(n)
		if !ok {
			return false, nil
		}
		if d.HasConfigurable && !d.Configurable || d.HasEnumerable && !d.Enumerable || d.isAccessor() || d.HasWritable && !d.Writable {
			return false, nil
		}
		if d.HasValue {
			if err := ta.set(rt, i, d.Value); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	return rt.ordinaryDefineOwn(o, k, d)
}

func (taExotic) has(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if n, ok := taNumericIndex(k); ok {
		_, ok := taOf(o).validIndex(n)
		return ok, nil
	}
	if _, ok := o.ordinaryGetOwn(k); ok {
		return true, nil
	}
	if o.proto == nil {
		return false, nil
	}
	return o.proto.hasProperty(rt, k)
}

func (taExotic) get(rt *Runtime, o *Object, k PropertyKey, recv Value) (Value, error) {
	if n, ok := taNumericIndex(k); ok {
		ta := taOf(o)
		i, ok := ta.validIndex(n)
		if !ok {
			return Undefined, nil
		}
		return ta.get(i), nil
	}
	if d, ok := o.ordinaryGetOwn(k); ok {
		if d.isAccessor() {
			if d.Get.kind != KindObject {
				return Undefined, nil
			}
			return rt.call(d.Get.obj(), recv, nil)
		}
		return d.Value, nil
	}
	if o.proto == nil {
		return Undefined, nil
	}
	return o.proto.get(rt, k, recv)
}

func (taExotic) set(rt *Runtime, o *Object, k PropertyKey, v Value, recv Value) (bool, error) {
	if n, ok := taNumericIndex(k); ok {
		ta := taOf(o)
		if recv.kind == KindObject && recv.obj() == o {
			nv, err := rt.toNumericForTA(ta, v)
			if err != nil {
				return false, err
			}
			if i, ok := ta.validIndex(n); ok {
				ta.putNumeric(i, nv)
			}
			return true, nil
		}
		if _, ok := ta.validIndex(n); !ok {
			return true, nil
		}
	}
	return rt.ordinarySetGeneric(o, k, v, recv)
}

func (taExotic) del(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if n, ok := taNumericIndex(k); ok {
		_, ok := taOf(o).validIndex(n)
		return !ok, nil
	}
	return o.ordinaryDelete(k), nil
}

func (taExotic) keys(rt *Runtime, o *Object) ([]PropertyKey, error) {
	ta := taOf(o)
	n := ta.length()
	own := o.ordinaryOwnKeys()
	if err := rt.chargeKeys(n); err != nil {
		return nil, err
	}
	keys := make([]PropertyKey, 0, n+len(own))
	for i := 0; i < n; i++ {
		if err := rt.tick(int64(i)); err != nil {
			return nil, err
		}
		keys = append(keys, idxKey(uint32(i)))
	}
	return append(keys, own...), nil
}

// ---------------------------------------------------------------------------
// Allocation helpers

func (rt *Runtime) abAllocBytes(n int64) ([]byte, error) {
	if n < 0 || n > abMaxBytes {
		return nil, rt.rangeError("Array buffer allocation failed")
	}
	if err := rt.chargeMem(int(n)); err != nil {
		return nil, err
	}
	return make([]byte, n), nil
}

// abCreate implements AllocateArrayBuffer.
func (rt *Runtime) abCreate(proto *Object, byteLen int64, maxLen int64, resizable bool, shared bool) (*Object, error) {
	if resizable && byteLen > maxLen {
		return nil, rt.rangeError("Invalid array buffer length")
	}
	if resizable && (maxLen > 1<<40 || maxLen > math.MaxInt) {
		// an absurd maximum (over 1 TiB, or > int on 32-bit) is rejected up front
		return nil, rt.rangeError("Invalid array buffer max length")
	}
	if shared {
		return rt.sabCreate(proto, byteLen, maxLen, resizable)
	}
	data, err := rt.abAllocBytes(byteLen)
	if err != nil {
		return nil, err
	}
	if proto == nil {
		if shared {
			proto = rt.sharedArrayBufferProto
		} else {
			proto = rt.arrayBufferProto
		}
	}
	ab := &arrayBuffer{data: data, resizable: resizable, shared: shared}
	if resizable {
		ab.maxLen = int(maxLen)
	} else {
		ab.maxLen = int(byteLen)
	}
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: proto, class: classArrayBuffer, internal: ab}, nil
}

func abOf(o *Object) *arrayBuffer {
	if o == nil || o.class != classArrayBuffer {
		return nil
	}
	ab, _ := o.internal.(*arrayBuffer)
	return ab
}

func (rt *Runtime) newTAObject(proto *Object, ta *typedArray) *Object {
	rt.alloc(allocObject)
	o := &Object{shape: rt.emptyShape, proto: proto, class: classTypedArray, internal: ta}
	o.setExotic(taExotic{})
	return o
}

// taAllocate creates a typed array of kind with a fresh zeroed buffer.
func (rt *Runtime) taAllocate(kind taKind, proto *Object, length int64) (*Object, *typedArray, error) {
	sz := int64(taInfos[kind].size)
	if length < 0 || length > abMaxBytes/sz {
		return nil, nil, rt.rangeError("Invalid typed array length: %d", length)
	}
	buf, err := rt.abCreate(nil, length*sz, 0, false, false)
	if err != nil {
		return nil, nil, err
	}
	if proto == nil {
		proto = rt.typedArrayProtos[kind]
	}
	ta := &typedArray{kind: kind, buf: buf, ab: buf.internal.(*arrayBuffer), fixedLen: int(length)}
	return rt.newTAObject(proto, ta), ta, nil
}

func (rt *Runtime) typedArrayLength(o *Object) (int, error) {
	ta := taOf(o)
	if ta == nil {
		return 0, rt.typeError("this is not a typed array.")
	}
	if ta.outOfBounds() {
		return 0, rt.typeError("Cannot perform operation on a detached or out-of-bounds ArrayBuffer")
	}
	return ta.length(), nil
}

// taValidate implements ValidateTypedArray.
func (rt *Runtime) taValidate(v Value, method string) (*Object, *typedArray, int, error) {
	if v.kind == KindObject {
		if ta := taOf(v.obj()); ta != nil {
			if ta.outOfBounds() {
				return nil, nil, 0, rt.typeError("Cannot perform %s on a detached ArrayBuffer", method)
			}
			return v.obj(), ta, ta.length(), nil
		}
	}
	return nil, nil, 0, rt.typeError("this is not a typed array.")
}

// taCreateFromCtor implements TypedArrayCreateFromConstructor.
func (rt *Runtime) taCreateFromCtor(c *Object, args []Value) (*Object, *typedArray, error) {
	nv, err := rt.construct(c, args, nil)
	if err != nil {
		return nil, nil, err
	}
	o, ta, n, err := rt.taValidate(nv, "construct")
	if err != nil {
		return nil, nil, err
	}
	if len(args) == 1 && args[0].kind == KindNumber {
		if float64(n) < args[0].num {
			return nil, nil, rt.typeError("Derived TypedArray constructor created an array which was too small")
		}
	}
	return o, ta, nil
}

// taSpeciesCreate implements TypedArraySpeciesCreate.
func (rt *Runtime) taSpeciesCreate(ex *Object, exta *typedArray, args []Value) (*Object, *typedArray, error) {
	def := rt.typedArrayCtors[exta.kind]
	c, err := rt.speciesConstructor(ex, def)
	if err != nil {
		return nil, nil, err
	}
	o, ta, err := rt.taCreateFromCtor(c, args)
	if err != nil {
		return nil, nil, err
	}
	if ta.isBig() != exta.isBig() {
		return nil, nil, rt.typeError("Content type of the species-created typed array does not match")
	}
	return o, ta, nil
}

func taTick(rt *Runtime, i int) error {
	if i&0xffff == 0xffff {
		return rt.checkInterrupt()
	}
	return nil
}

func taRelIndex(rel float64, n int) int {
	if math.IsInf(rel, -1) {
		return 0
	}
	if rel < 0 {
		r := float64(n) + rel
		if r < 0 {
			return 0
		}
		return int(r)
	}
	if rel > float64(n) {
		return n
	}
	return int(rel)
}

func (rt *Runtime) taRelArg(args []Value, i int, n int, def int) (int, error) {
	v := arg(args, i)
	if v.kind == KindUndefined {
		return def, nil
	}
	f, err := rt.toIntegerOrInfinity(v)
	if err != nil {
		return 0, err
	}
	return taRelIndex(f, n), nil
}

// ---------------------------------------------------------------------------
// Constructors

func (rt *Runtime) taConstruct(kind taKind, args []Value, nt *Object) (Value, error) {
	info := taInfos[kind]
	if nt == nil {
		return Undefined, rt.typeError("Constructor %s requires 'new'", info.name)
	}
	proto, err := rt.getPrototypeFromCtor(nt, rt.typedArrayProtos[kind])
	if err != nil {
		return Undefined, err
	}
	first := arg(args, 0)
	if first.kind != KindObject {
		n, err := rt.toIndexOr(first, func(f float64) error {
			return rt.rangeError("Invalid typed array length: %s", numberToString(f))
		})
		if err != nil {
			return Undefined, err
		}
		o, _, err := rt.taAllocate(kind, proto, n)
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	}
	src := first.obj()
	if sta := taOf(src); sta != nil {
		if sta.outOfBounds() {
			return Undefined, rt.typeError("Cannot perform Construct on a detached ArrayBuffer")
		}
		n := sta.length()
		if sta.isBig() != info.big {
			return Undefined, rt.typeError("Content type mismatch: cannot mix BigInt and other types")
		}
		o, ta, err := rt.taAllocate(kind, proto, int64(n))
		if err != nil {
			return Undefined, err
		}
		if sta.kind == kind {
			copy(ta.ab.data, sta.ab.data[sta.offset:sta.offset+n*sta.size()])
		} else {
			for i := 0; i < n; i++ {
				if err := taTick(rt, i); err != nil {
					return Undefined, err
				}
				ta.putNumeric(i, sta.get(i))
			}
		}
		return o.Value(), nil
	}
	if ab := abOf(src); ab != nil {
		sz := info.size
		off, err := rt.toIndex(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if off%int64(sz) != 0 {
			return Undefined, rt.rangeError("start offset of %s should be a multiple of %d", info.name, sz)
		}
		lenArg := arg(args, 2)
		var newLen int64
		if lenArg.kind != KindUndefined {
			newLen, err = rt.toIndex(lenArg)
			if err != nil {
				return Undefined, err
			}
		}
		if ab.detached {
			return Undefined, rt.typeError("Cannot perform Construct on a detached ArrayBuffer")
		}
		ab.sync()
		bufLen := int64(len(ab.data))
		ta := &typedArray{kind: kind, buf: src, ab: ab}
		if lenArg.kind == KindUndefined && ab.resizable {
			if off > bufLen {
				return Undefined, rt.rangeError("Start offset %d is outside the bounds of the buffer", off)
			}
			ta.tracking = true
			ta.offset = int(off)
		} else {
			var newByteLen int64
			if lenArg.kind == KindUndefined {
				if bufLen%int64(sz) != 0 {
					return Undefined, rt.rangeError("byte length of %s should be a multiple of %d", info.name, sz)
				}
				newByteLen = bufLen - off
				if newByteLen < 0 {
					return Undefined, rt.rangeError("Start offset %d is outside the bounds of the buffer", off)
				}
			} else {
				newByteLen = newLen * int64(sz)
				if off+newByteLen > bufLen {
					return Undefined, rt.rangeError("Invalid typed array length: %d", newLen)
				}
			}
			ta.offset = int(off)
			ta.fixedLen = int(newByteLen / int64(sz))
		}
		return rt.newTAObject(proto, ta).Value(), nil
	}
	// iterable or array-like
	iter, err := rt.getMethod(first, SymKey(SymIterator))
	if err != nil {
		return Undefined, err
	}
	var vals []Value
	if iter != nil {
		count := 0
		err := rt.iterateMethod(first, iter, func(v Value) error {
			count++
			if count > abMaxBytes/info.size {
				return rt.rangeError("Invalid typed array length: %d", count)
			}
			if count&0xffff == 0 {
				if err := rt.chargeMem(0x10000 * 32); err != nil {
					return err
				}
			}
			vals = append(vals, v)
			return nil
		})
		if err != nil {
			return Undefined, err
		}
		o, ta, err := rt.taAllocate(kind, proto, int64(len(vals)))
		if err != nil {
			return Undefined, err
		}
		for i, v := range vals {
			if err := ta.set(rt, i, v); err != nil {
				return Undefined, err
			}
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
		}
		return o.Value(), nil
	}
	n, err := rt.lengthOf(src)
	if err != nil {
		return Undefined, err
	}
	o, ta, err := rt.taAllocate(kind, proto, n)
	if err != nil {
		return Undefined, err
	}
	for i := 0; i < int(n); i++ {
		v, err := src.get(rt, idxKey(uint32(i)), first)
		if err != nil {
			return Undefined, err
		}
		if err := ta.set(rt, i, v); err != nil {
			return Undefined, err
		}
		if err := taTick(rt, i); err != nil {
			return Undefined, err
		}
	}
	return o.Value(), nil
}

// ---------------------------------------------------------------------------
// Sorting

func taMergeSort(vals []Value, less func(a, b Value) (bool, error), rt *Runtime) error {
	n := len(vals)
	if n < 2 {
		return nil
	}
	tmp := make([]Value, n)
	steps := 0
	// insertion sort small runs
	const run = 16
	for lo := 0; lo < n; lo += run {
		if lo&0xffff == 0 {
			if err := rt.checkInterrupt(); err != nil {
				return err
			}
		}
		hi := lo + run
		if hi > n {
			hi = n
		}
		for i := lo + 1; i < hi; i++ {
			for j := i; j > lo; j-- {
				l, err := less(vals[j], vals[j-1])
				if err != nil {
					return err
				}
				if !l {
					break
				}
				vals[j], vals[j-1] = vals[j-1], vals[j]
			}
		}
	}
	src, dst := vals, tmp
	for width := run; width < n; width *= 2 {
		for lo := 0; lo < n; lo += 2 * width {
			mid := lo + width
			if mid > n {
				mid = n
			}
			hi := lo + 2*width
			if hi > n {
				hi = n
			}
			i, j, k := lo, mid, lo
			for i < mid && j < hi {
				l, err := less(src[j], src[i])
				if err != nil {
					return err
				}
				if l {
					dst[k] = src[j]
					j++
				} else {
					dst[k] = src[i]
					i++
				}
				k++
				steps++
				if steps&0xffff == 0 {
					if err := rt.checkInterrupt(); err != nil {
						return err
					}
				}
			}
			k += copy(dst[k:], src[i:mid])
			copy(dst[k:], src[j:hi])
		}
		src, dst = dst, src
	}
	if &src[0] != &vals[0] {
		copy(vals, src)
	}
	return nil
}

func taDefaultLess(a, b Value) bool {
	if a.kind == KindBigInt {
		return a.big().Cmp(b.big()) < 0
	}
	x, y := a.num, b.num
	if x != x {
		return false
	}
	if y != y {
		return true
	}
	if x < y {
		return true
	}
	if x == 0 && y == 0 {
		return math.Signbit(x) && !math.Signbit(y)
	}
	return false
}

func (rt *Runtime) taSortValues(vals []Value, cmp Value) error {
	if cmp.kind == KindUndefined {
		return taMergeSort(vals, func(a, b Value) (bool, error) { return taDefaultLess(a, b), nil }, rt)
	}
	fn := cmp.obj()
	return taMergeSort(vals, func(a, b Value) (bool, error) {
		r, err := rt.call(fn, Undefined, []Value{a, b})
		if err != nil {
			return false, err
		}
		f, err := rt.ToNumber(r)
		if err != nil {
			return false, err
		}
		return f < 0, nil
	}, rt)
}

// ---------------------------------------------------------------------------
// Initialization

func (rt *Runtime) initTypedArrays() {
	rt.initArrayBuffer()
	rt.initSharedArrayBuffer()
	rt.initTypedArrayIntrinsic()
	for k := taKind(0); k < numTypedKinds; k++ {
		rt.initTypedArrayKind(k)
	}
	rt.initDataView()
}

func (rt *Runtime) taSpeciesGetter(o *Object) {
	rt.defineGetterSym(o, SymSpecies, "[Symbol.species]", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return this, nil
	})
}

func (rt *Runtime) thisAB(this Value, method string, shared bool) (*Object, *arrayBuffer, error) {
	if this.kind == KindObject {
		if ab := abOf(this.obj()); ab != nil && ab.shared == shared {
			return this.obj(), ab, nil
		}
	}
	name := "ArrayBuffer"
	if shared {
		name = "SharedArrayBuffer"
	}
	return nil, nil, rt.typeError("Method %s.prototype.%s called on incompatible receiver %s", name, method, rt.v8Str(this))
}

func (rt *Runtime) abConstructor(shared bool) nativeFn {
	return func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		name, def := "ArrayBuffer", rt.arrayBufferProto
		if shared {
			name, def = "SharedArrayBuffer", rt.sharedArrayBufferProto
		}
		if nt == nil {
			return Undefined, rt.typeError("Constructor %s requires 'new'", name)
		}
		n, err := rt.toIndexOr(arg(args, 0), func(float64) error {
			return rt.rangeError("Invalid array buffer length")
		})
		if err != nil {
			return Undefined, err
		}
		var maxLen int64
		resizable := false
		if opts := arg(args, 1); opts.kind == KindObject {
			mv, err := opts.obj().getV(rt, wkey("maxByteLength"))
			if err != nil {
				return Undefined, err
			}
			if mv.kind != KindUndefined {
				maxLen, err = rt.toIndex(mv)
				if err != nil {
					return Undefined, err
				}
				resizable = true
			}
		}
		if resizable && n > maxLen {
			return Undefined, rt.rangeError("Invalid array buffer max length")
		}
		proto, err := rt.getPrototypeFromCtor(nt, def)
		if err != nil {
			return Undefined, err
		}
		o, err := rt.abCreate(proto, n, maxLen, resizable, shared)
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	}
}

// abSlice implements ArrayBuffer/SharedArrayBuffer.prototype.slice.
func (rt *Runtime) abSlice(this Value, args []Value, shared bool) (Value, error) {
	o, ab, err := rt.thisAB(this, "slice", shared)
	if err != nil {
		return Undefined, err
	}
	if ab.detached {
		return Undefined, rt.typeError("Cannot perform ArrayBuffer.prototype.slice on a detached ArrayBuffer")
	}
	ab.sync()
	n := len(ab.data)
	first, err := rt.taRelArg(args, 0, n, 0)
	if err != nil {
		return Undefined, err
	}
	final, err := rt.taRelArg(args, 1, n, n)
	if err != nil {
		return Undefined, err
	}
	newLen := final - first
	if newLen < 0 {
		newLen = 0
	}
	def := rt.arrayBufferCtor
	if shared {
		def, _ = rt.sharedArrayBufferProto.internal.(*Object) // SAB constructor stashed at init
	}
	c, err := rt.speciesConstructor(o, def)
	if err != nil {
		return Undefined, err
	}
	nv, err := rt.construct(c, []Value{Int(newLen)}, nil)
	if err != nil {
		return Undefined, err
	}
	var nab *arrayBuffer
	if nv.kind == KindObject {
		nab = abOf(nv.obj())
	}
	if nab == nil || nab.shared != shared {
		return Undefined, rt.typeError("Species constructor did not return an ArrayBuffer")
	}
	if nab.detached {
		return Undefined, rt.typeError("Species constructor returned a detached ArrayBuffer")
	}
	if nv.obj() == o || nab.sm != nil && nab.sm == ab.sm {
		return Undefined, rt.typeError("ArrayBuffer subclass returned this from species constructor")
	}
	nab.sync()
	if len(nab.data) < newLen {
		return Undefined, rt.typeError("Species constructor returned a too small ArrayBuffer")
	}
	if ab.detached {
		return Undefined, rt.typeError("Cannot perform ArrayBuffer.prototype.slice on a detached ArrayBuffer")
	}
	ab.sync()
	cur := len(ab.data)
	if first < cur {
		end := first + newLen
		if end > cur {
			end = cur
		}
		copy(nab.data, ab.data[first:end])
	}
	return nv, nil
}

func (rt *Runtime) initArrayBuffer() {
	proto := rt.newObjectProto(rt.objectProto)
	rt.arrayBufferProto = proto
	ctor := rt.newNativeCtor("ArrayBuffer", 1, rt.abConstructor(false), proto)
	rt.arrayBufferCtor = ctor
	rt.taSpeciesGetter(ctor)
	rt.defineMethod(ctor, "isView", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		a := arg(args, 0)
		if a.kind == KindObject && (a.obj().class == classTypedArray || a.obj().class == classDataView) {
			return valTrue, nil
		}
		return valFalse, nil
	})
	rt.defineGetter(proto, "byteLength", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "byteLength", false)
		if err != nil {
			return Undefined, err
		}
		return Int(len(ab.data)), nil
	})
	rt.defineGetter(proto, "maxByteLength", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "maxByteLength", false)
		if err != nil {
			return Undefined, err
		}
		if ab.detached {
			return Int(0), nil
		}
		if ab.resizable {
			return Int(ab.maxLen), nil
		}
		return Int(len(ab.data)), nil
	})
	rt.defineGetter(proto, "resizable", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "resizable", false)
		if err != nil {
			return Undefined, err
		}
		return Bool(ab.resizable), nil
	})
	rt.defineGetter(proto, "detached", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "detached", false)
		if err != nil {
			return Undefined, err
		}
		return Bool(ab.detached), nil
	})
	rt.defineMethod(proto, "slice", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.abSlice(this, args, false)
	})
	rt.defineMethod(proto, "resize", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "resize", false)
		if err != nil {
			return Undefined, err
		}
		if !ab.resizable {
			return Undefined, rt.typeError("Method ArrayBuffer.prototype.resize called on incompatible receiver %s", rt.v8Str(this))
		}
		n, err := rt.toIndex(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if ab.detached {
			return Undefined, rt.typeError("Cannot perform ArrayBuffer.prototype.resize on a detached ArrayBuffer")
		}
		if n > int64(ab.maxLen) {
			return Undefined, rt.rangeError("ArrayBuffer.prototype.resize: Invalid length parameter")
		}
		return Undefined, rt.abResize(ab, int(n))
	})
	transfer := func(preserve bool) nativeFn {
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			name := "transfer"
			if !preserve {
				name = "transferToFixedLength"
			}
			_, ab, err := rt.thisAB(this, name, false)
			if err != nil {
				return Undefined, err
			}
			var n int64
			if a := arg(args, 0); a.kind == KindUndefined {
				n = int64(len(ab.data))
			} else {
				n, err = rt.toIndex(a)
				if err != nil {
					return Undefined, err
				}
			}
			if ab.detached {
				return Undefined, rt.typeError("Cannot perform ArrayBuffer.prototype.%s on a detached ArrayBuffer", name)
			}
			if ab.hostOwned { // [[ArrayBufferDetachKey]] set (wasm_support.go)
				return Undefined, rt.typeError("Cannot perform ArrayBuffer.prototype.%s on a non-detachable ArrayBuffer", name)
			}
			resizable := preserve && ab.resizable
			maxLen := int64(0)
			if resizable {
				maxLen = int64(ab.maxLen)
				if n > maxLen {
					return Undefined, rt.rangeError("ArrayBuffer.prototype.%s: Invalid length parameter", name)
				}
			}
			if n > abMaxBytes {
				return Undefined, rt.rangeError("Array buffer allocation failed")
			}
			var data []byte
			if n == 0 {
				// Release the old backing array so transfer(0) cannot pin megabytes while accounting 0 bytes.
				data = nil
			} else if int(n) <= len(ab.data) {
				if cap(ab.data)-int(n) > 4096 && int(n) <= cap(ab.data)/2 {
					data, err = rt.abAllocBytes(n)
					if err != nil {
						return Undefined, err
					}
					copy(data, ab.data[:n])
				} else {
					// Preserve full backing capacity so memWalker and subsequent
					// chained shrinks still see the true retained array size.
					data = ab.data[:n]
				}
			} else {
				data, err = rt.abAllocBytes(n)
				if err != nil {
					return Undefined, err
				}
				copy(data, ab.data)
			}
			nab := &arrayBuffer{data: data, resizable: resizable, maxLen: int(n)}
			if resizable {
				nab.maxLen = int(maxLen)
			}
			ab.data = nil
			ab.detached = true
			rt.alloc(allocObject)
			return (&Object{shape: rt.emptyShape, proto: rt.arrayBufferProto, class: classArrayBuffer, internal: nab}).Value(), nil
		}
	}
	rt.defineMethod(proto, "transfer", 0, transfer(true))
	rt.defineMethod(proto, "transferToFixedLength", 0, transfer(false))
	proto.setOwn(SymKey(SymToStringTag), String("ArrayBuffer"), pConfigurable)
	rt.global.setOwn(wkey("ArrayBuffer"), ctor.Value(), pWritable|pConfigurable)
}

func (rt *Runtime) abResize(ab *arrayBuffer, n int) error {
	if ab.hostResize != nil {
		return ab.hostResize(n)
	}
	old := len(ab.data)
	if n <= cap(ab.data) {
		ab.data = ab.data[:n]
		if n > old {
			clear(ab.data[old:n])
		}
		return nil
	}
	data, err := rt.abAllocBytes(int64(n))
	if err != nil {
		return err
	}
	copy(data, ab.data)
	ab.data = data
	return nil
}

func (rt *Runtime) initSharedArrayBuffer() {
	proto := rt.newObjectProto(rt.objectProto)
	rt.sharedArrayBufferProto = proto
	ctor := rt.newNativeCtor("SharedArrayBuffer", 1, rt.abConstructor(true), proto)
	proto.internal = ctor
	rt.taSpeciesGetter(ctor)
	rt.defineGetter(proto, "byteLength", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "byteLength", true)
		if err != nil {
			return Undefined, err
		}
		ab.sync()
		return Int(len(ab.data)), nil
	})
	rt.defineGetter(proto, "growable", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "growable", true)
		if err != nil {
			return Undefined, err
		}
		return Bool(ab.resizable), nil
	})
	rt.defineGetter(proto, "maxByteLength", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "maxByteLength", true)
		if err != nil {
			return Undefined, err
		}
		if ab.resizable {
			return Int(ab.maxLen), nil
		}
		return Int(len(ab.data)), nil
	})
	rt.defineMethod(proto, "grow", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ab, err := rt.thisAB(this, "grow", true)
		if err != nil {
			return Undefined, err
		}
		if !ab.resizable {
			return Undefined, rt.typeError("Method SharedArrayBuffer.prototype.grow called on incompatible receiver %s", rt.v8Str(this))
		}
		n, err := rt.toIndex(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if n > int64(ab.maxLen) {
			return Undefined, rt.rangeError("SharedArrayBuffer.prototype.grow: Invalid length parameter")
		}
		return Undefined, rt.sabGrow(ab, int(n))
	})
	rt.defineMethod(proto, "slice", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.abSlice(this, args, true)
	})
	proto.setOwn(SymKey(SymToStringTag), String("SharedArrayBuffer"), pConfigurable)
	rt.global.setOwn(wkey("SharedArrayBuffer"), ctor.Value(), pWritable|pConfigurable)
}

// ---------------------------------------------------------------------------
// %TypedArray%

func (rt *Runtime) taCallback(args []Value, method string) (*Object, Value, error) {
	f := arg(args, 0)
	if !f.IsCallable() {
		return nil, Undefined, rt.typeError("%s is not a function", rt.v8Str(f))
	}
	return f.obj(), arg(args, 1), nil
}

func (rt *Runtime) initTypedArrayIntrinsic() {
	proto := rt.newObjectProto(rt.objectProto)
	rt.typedArrayProto = proto
	ctor := rt.newNativeCtor("TypedArray", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		return Undefined, rt.typeError("Abstract class TypedArray not directly constructable")
	}, proto)
	rt.typedArrayCtor = ctor
	rt.taSpeciesGetter(ctor)

	rt.defineMethod(ctor, "from", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject || !this.obj().isConstructor() {
			return Undefined, rt.typeError("%s is not a constructor", rt.v8Str(this))
		}
		c := this.obj()
		mapFn := arg(args, 1)
		thisArg := arg(args, 2)
		if mapFn.kind != KindUndefined && !mapFn.IsCallable() {
			return Undefined, rt.typeError("%s is not a function", rt.v8Str(mapFn))
		}
		source := arg(args, 0)
		iter, err := rt.getMethod(source, SymKey(SymIterator))
		if err != nil {
			return Undefined, err
		}
		var vals []Value
		var srcObj *Object
		var n int64
		if iter != nil {
			err := rt.iterateMethod(source, iter, func(v Value) error {
				if len(vals) >= abMaxBytes {
					return rt.rangeError("Invalid typed array length")
				}
				if len(vals)&0xffff == 0xffff {
					if err := rt.chargeMem(0x10000 * 32); err != nil {
						return err
					}
				}
				vals = append(vals, v)
				return nil
			})
			if err != nil {
				return Undefined, err
			}
			n = int64(len(vals))
		} else {
			srcObj, err = rt.ToObject(source)
			if err != nil {
				return Undefined, err
			}
			n, err = rt.lengthOf(srcObj)
			if err != nil {
				return Undefined, err
			}
		}
		o, ta, err := rt.taCreateFromCtor(c, []Value{Number(float64(n))})
		if err != nil {
			return Undefined, err
		}
		for i := int64(0); i < n; i++ {
			var v Value
			if srcObj == nil {
				v = vals[i]
			} else {
				v, err = srcObj.get(rt, idxKey(uint32(i)), srcObj.Value())
				if err != nil {
					return Undefined, err
				}
			}
			if mapFn.kind != KindUndefined {
				v, err = rt.call(mapFn.obj(), thisArg, []Value{v, Number(float64(i))})
				if err != nil {
					return Undefined, err
				}
			}
			if err := ta.set(rt, int(i), v); err != nil {
				return Undefined, err
			}
			if err := taTick(rt, int(i)); err != nil {
				return Undefined, err
			}
		}
		return o.Value(), nil
	})
	rt.defineMethod(ctor, "of", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject || !this.obj().isConstructor() {
			return Undefined, rt.typeError("%s is not a constructor", rt.v8Str(this))
		}
		items := append([]Value(nil), args...)
		o, ta, err := rt.taCreateFromCtor(this.obj(), []Value{Int(len(items))})
		if err != nil {
			return Undefined, err
		}
		for i, v := range items {
			if err := ta.set(rt, i, v); err != nil {
				return Undefined, err
			}
		}
		return o.Value(), nil
	})

	// getters
	rt.defineGetter(proto, "buffer", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ta := rt.thisTA(this)
		if ta == nil {
			return Undefined, rt.typeError("this is not a typed array.")
		}
		return ta.buf.Value(), nil
	})
	rt.defineGetter(proto, "byteLength", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ta := rt.thisTA(this)
		if ta == nil {
			return Undefined, rt.typeError("this is not a typed array.")
		}
		return Int(ta.byteLength()), nil
	})
	rt.defineGetter(proto, "byteOffset", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ta := rt.thisTA(this)
		if ta == nil {
			return Undefined, rt.typeError("this is not a typed array.")
		}
		if ta.outOfBounds() {
			return Int(0), nil
		}
		return Int(ta.offset), nil
	})
	rt.defineGetter(proto, "length", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ta := rt.thisTA(this)
		if ta == nil {
			return Undefined, rt.typeError("this is not a typed array.")
		}
		return Int(ta.length()), nil
	})
	if sl := proto.shape.lookup(wkey("length")); sl >= 0 {
		rt.taLengthGetter = proto.slots[sl].ref.(*accessor).get
	}
	rt.defineGetterSym(proto, SymToStringTag, "[Symbol.toStringTag]", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ta := rt.thisTA(this)
		if ta == nil {
			return Undefined, nil
		}
		return String(taInfos[ta.kind].name), nil
	})

	m := func(name string, length int, fn nativeFn) { rt.defineMethod(proto, name, length, fn) }

	m("at", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.at")
		if err != nil {
			return Undefined, err
		}
		rel, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		k := rel
		if rel < 0 {
			k = float64(n) + rel
		}
		if k < 0 || k >= float64(n) {
			return Undefined, nil
		}
		return ta.getOr(int(k)), nil
	})
	m("copyWithin", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.copyWithin")
		if err != nil {
			return Undefined, err
		}
		to, err := rt.taRelArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		from, err := rt.taRelArg(args, 1, n, 0)
		if err != nil {
			return Undefined, err
		}
		final, err := rt.taRelArg(args, 2, n, n)
		if err != nil {
			return Undefined, err
		}
		count := final - from
		if n-to < count {
			count = n - to
		}
		if count > 0 {
			if ta.outOfBounds() {
				return Undefined, rt.typeError("Cannot perform %%TypedArray%%.prototype.copyWithin on a detached ArrayBuffer")
			}
			cur := ta.length()
			sz := ta.size()
			limit := cur*sz + ta.offset
			toB := to*sz + ta.offset
			fromB := from*sz + ta.offset
			cb := count * sz
			if limit-fromB < cb {
				cb = limit - fromB
			}
			if limit-toB < cb {
				cb = limit - toB
			}
			if cb > 0 {
				copy(ta.ab.data[toB:toB+cb], ta.ab.data[fromB:fromB+cb])
			}
		}
		return o.Value(), nil
	})
	iterFn := func(kind int, name string) nativeFn {
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, _, _, err := rt.taValidate(this, "%TypedArray%.prototype."+name)
			if err != nil {
				return Undefined, err
			}
			return rt.newArrayIterator(o, kind).Value(), nil
		}
	}
	m("entries", 0, iterFn(2, "entries"))
	m("keys", 0, iterFn(1, "keys"))
	values := rt.defineMethod(proto, "values", 0, iterFn(0, "values"))
	proto.setOwn(SymKey(SymIterator), values.Value(), pWritable|pConfigurable)

	// predicate-style iteration helpers
	type visit func(i int, v Value, r Value) (stop bool, ret Value)
	iterate := func(name string, reverse bool, onDone func(o *Object) Value, f visit) nativeFn {
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype."+name)
			if err != nil {
				return Undefined, err
			}
			fn, thisArg, err := rt.taCallback(args, name)
			if err != nil {
				return Undefined, err
			}
			for j := 0; j < n; j++ {
				i := j
				if reverse {
					i = n - 1 - j
				}
				v := ta.getOr(i)
				r, err := rt.call(fn, thisArg, []Value{v, Int(i), o.Value()})
				if err != nil {
					return Undefined, err
				}
				if stop, ret := f(i, v, r); stop {
					return ret, nil
				}
			}
			return onDone(o), nil
		}
	}
	m("every", 1, iterate("every", false, func(*Object) Value { return valTrue }, func(i int, v, r Value) (bool, Value) {
		return !toBoolean(r), valFalse
	}))
	m("some", 1, iterate("some", false, func(*Object) Value { return valFalse }, func(i int, v, r Value) (bool, Value) {
		return toBoolean(r), valTrue
	}))
	m("find", 1, iterate("find", false, func(*Object) Value { return Undefined }, func(i int, v, r Value) (bool, Value) {
		return toBoolean(r), v
	}))
	m("findIndex", 1, iterate("findIndex", false, func(*Object) Value { return Int(-1) }, func(i int, v, r Value) (bool, Value) {
		return toBoolean(r), Int(i)
	}))
	m("findLast", 1, iterate("findLast", true, func(*Object) Value { return Undefined }, func(i int, v, r Value) (bool, Value) {
		return toBoolean(r), v
	}))
	m("findLastIndex", 1, iterate("findLastIndex", true, func(*Object) Value { return Int(-1) }, func(i int, v, r Value) (bool, Value) {
		return toBoolean(r), Int(i)
	}))
	m("forEach", 1, iterate("forEach", false, func(*Object) Value { return Undefined }, func(i int, v, r Value) (bool, Value) {
		return false, Undefined
	}))

	m("fill", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.fill")
		if err != nil {
			return Undefined, err
		}
		nv, err := rt.toNumericForTA(ta, arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		k, err := rt.taRelArg(args, 1, n, 0)
		if err != nil {
			return Undefined, err
		}
		final, err := rt.taRelArg(args, 2, n, n)
		if err != nil {
			return Undefined, err
		}
		if ta.outOfBounds() {
			return Undefined, rt.typeError("Cannot perform %%TypedArray%%.prototype.fill on a detached ArrayBuffer")
		}
		if cur := ta.length(); final > cur {
			final = cur
		}
		if k >= final {
			return o.Value(), nil
		}
		sz := ta.size()
		// encode once, then replicate
		var cell [8]byte
		taRawSet(ta.kind, cell[:sz], nv, true)
		start := ta.offset + k*sz
		end := ta.offset + final*sz
		region := ta.ab.data[start:end]
		copy(region, cell[:sz])
		for filled := sz; filled < len(region); {
			filled += copy(region[filled:], region[:filled])
		}
		return o.Value(), nil
	})
	m("filter", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.filter")
		if err != nil {
			return Undefined, err
		}
		fn, thisArg, err := rt.taCallback(args, "filter")
		if err != nil {
			return Undefined, err
		}
		var kept []Value
		charged := 0
		for i := 0; i < n; i++ {
			v := ta.getOr(i)
			r, err := rt.call(fn, thisArg, []Value{v, Int(i), o.Value()})
			if err != nil {
				return Undefined, err
			}
			if toBoolean(r) {
				kept = append(kept, v)
				if c := cap(kept); c-charged >= 1<<12 {
					if err := rt.chargeMem((c - charged) * int(sizeValue)); err != nil {
						return Undefined, err
					}
					charged = c
				}
			}
		}
		a, ata, err := rt.taSpeciesCreate(o, ta, []Value{Int(len(kept))})
		if err != nil {
			return Undefined, err
		}
		for i, v := range kept {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			if err := ata.set(rt, i, v); err != nil {
				return Undefined, err
			}
		}
		return a.Value(), nil
	})
	search := func(name string, mode int) nativeFn {
		// mode 0 includes, 1 indexOf, 2 lastIndexOf
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			_, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype."+name)
			if err != nil {
				return Undefined, err
			}
			notFound := Int(-1)
			if mode == 0 {
				notFound = valFalse
			}
			if n == 0 {
				return notFound, nil
			}
			var k int
			if mode == 2 {
				k = n - 1
				if len(args) > 1 {
					f, err := rt.toIntegerOrInfinity(args[1])
					if err != nil {
						return Undefined, err
					}
					if math.IsInf(f, -1) {
						return notFound, nil
					}
					if f >= 0 {
						if f < float64(n-1) {
							k = int(f)
						}
					} else {
						k = int(float64(n) + f)
					}
				}
			} else {
				f, err := rt.toIntegerOrInfinity(arg(args, 1))
				if err != nil {
					return Undefined, err
				}
				if math.IsInf(f, 1) {
					return notFound, nil
				}
				k = taRelIndex(f, n)
			}
			target := arg(args, 0)
			cur := ta.length()
			match := func(i int) bool {
				if i >= cur {
					// beyond current length: undefined (only includes can match)
					return mode == 0 && target.kind == KindUndefined
				}
				v := ta.get(i)
				if mode == 0 {
					return sameValueZero(v, target)
				}
				return strictEquals(v, target)
			}
			if mode == 2 {
				for i := k; i >= 0; i-- {
					if match(i) {
						return Int(i), nil
					}
					if err := taTick(rt, i); err != nil {
						return Undefined, err
					}
				}
				return notFound, nil
			}
			// fast reject: type mismatch
			if target.kind != KindNumber && target.kind != KindBigInt && !(mode == 0 && target.kind == KindUndefined && cur < n) {
				return notFound, nil
			}
			for i := k; i < n; i++ {
				if match(i) {
					if mode == 0 {
						return valTrue, nil
					}
					return Int(i), nil
				}
				if err := taTick(rt, i); err != nil {
					return Undefined, err
				}
			}
			return notFound, nil
		}
	}
	m("includes", 1, search("includes", 0))
	m("indexOf", 1, search("indexOf", 1))
	m("lastIndexOf", 1, search("lastIndexOf", 2))
	m("join", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.join")
		if err != nil {
			return Undefined, err
		}
		sep := newFlatString(",")
		if s := arg(args, 0); s.kind != KindUndefined {
			sep, err = rt.toString(s)
			if err != nil {
				return Undefined, err
			}
		}
		b := newStringBuilder()
		for i := 0; i < n; i++ {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			if i > 0 {
				if b.len()+sep.n > MaxStringLength {
					return Undefined, rt.rangeError("Invalid string length")
				}
				b.appendStr(sep)
			}
			v := ta.getOr(i)
			if v.kind != KindUndefined {
				s, err := rt.toString(v)
				if err != nil {
					return Undefined, err
				}
				if b.len()+s.n > MaxStringLength {
					return Undefined, rt.rangeError("Invalid string length")
				}
				b.appendStr(s)
			}
			if err := rt.chargeBuilder(b); err != nil {
				return Undefined, err
			}
		}
		return strVal(b.String()), nil
	})
	m("map", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.map")
		if err != nil {
			return Undefined, err
		}
		fn, thisArg, err := rt.taCallback(args, "map")
		if err != nil {
			return Undefined, err
		}
		a, ata, err := rt.taSpeciesCreate(o, ta, []Value{Int(n)})
		if err != nil {
			return Undefined, err
		}
		for i := 0; i < n; i++ {
			r, err := rt.call(fn, thisArg, []Value{ta.getOr(i), Int(i), o.Value()})
			if err != nil {
				return Undefined, err
			}
			if err := ata.set(rt, i, r); err != nil {
				return Undefined, err
			}
		}
		return a.Value(), nil
	})
	reduce := func(name string, right bool) nativeFn {
		return func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype."+name)
			if err != nil {
				return Undefined, err
			}
			f := arg(args, 0)
			if !f.IsCallable() {
				return Undefined, rt.typeError("%s is not a function", rt.v8Str(f))
			}
			idx := func(j int) int {
				if right {
					return n - 1 - j
				}
				return j
			}
			j := 0
			var acc Value
			if len(args) > 1 {
				acc = args[1]
			} else {
				if n == 0 {
					return Undefined, rt.typeError("Reduce of empty array with no initial value")
				}
				acc = ta.getOr(idx(0))
				j = 1
			}
			for ; j < n; j++ {
				i := idx(j)
				acc, err = rt.call(f.obj(), Undefined, []Value{acc, ta.getOr(i), Int(i), o.Value()})
				if err != nil {
					return Undefined, err
				}
			}
			return acc, nil
		}
	}
	m("reduce", 1, reduce("reduce", false))
	m("reduceRight", 1, reduce("reduceRight", true))
	m("reverse", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.reverse")
		if err != nil {
			return Undefined, err
		}
		sz := ta.size()
		d := ta.ab.data[ta.offset : ta.offset+n*sz]
		var tmp [8]byte
		for lo, hi := 0, n-1; lo < hi; lo, hi = lo+1, hi-1 {
			if err := taTick(rt, lo); err != nil {
				return Undefined, err
			}
			a, b := d[lo*sz:lo*sz+sz], d[hi*sz:hi*sz+sz]
			copy(tmp[:sz], a)
			copy(a, b)
			copy(b, tmp[:sz])
		}
		return o.Value(), nil
	})
	m("set", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ta := rt.thisTA(this)
		if ta == nil {
			return Undefined, rt.typeError("this is not a typed array.")
		}
		off, err := rt.toIntegerOrInfinity(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if off < 0 {
			return Undefined, rt.rangeError("offset is out of bounds")
		}
		src := arg(args, 0)
		if src.kind == KindObject {
			if sta := taOf(src.obj()); sta != nil {
				return Undefined, rt.taSetFromTA(ta, sta, off)
			}
		}
		if ta.outOfBounds() {
			return Undefined, rt.typeError("Cannot perform %%TypedArray%%.prototype.set on a detached ArrayBuffer")
		}
		tlen := ta.length()
		so, err := rt.ToObject(src)
		if err != nil {
			return Undefined, err
		}
		slen, err := rt.lengthOf(so)
		if err != nil {
			return Undefined, err
		}
		if math.IsInf(off, 1) || float64(slen)+off > float64(tlen) {
			return Undefined, rt.rangeError("offset is out of bounds")
		}
		o := int(off)
		for i := 0; i < int(slen); i++ {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			v, err := so.get(rt, idxKey(uint32(i)), so.Value())
			if err != nil {
				return Undefined, err
			}
			if err := ta.set(rt, o+i, v); err != nil {
				return Undefined, err
			}
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
		}
		return Undefined, nil
	})
	m("slice", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.slice")
		if err != nil {
			return Undefined, err
		}
		start, err := rt.taRelArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		final, err := rt.taRelArg(args, 1, n, n)
		if err != nil {
			return Undefined, err
		}
		count := final - start
		if count < 0 {
			count = 0
		}
		a, ata, err := rt.taSpeciesCreate(o, ta, []Value{Int(count)})
		if err != nil {
			return Undefined, err
		}
		if count > 0 {
			if ta.outOfBounds() {
				return Undefined, rt.typeError("Cannot perform %%TypedArray%%.prototype.slice on a detached ArrayBuffer")
			}
			cur := ta.length()
			if final > cur {
				final = cur
			}
			count = final - start
			if count < 0 {
				count = 0
			}
			if ata.kind == ta.kind {
				sz := ta.size()
				srcB := ta.offset + start*sz
				dstB := ata.offset
				nb := count * sz
				if lim := ata.byteLength(); nb > lim {
					nb = lim
				}
				if nb > 0 {
					if ata.ab == ta.ab || (ata.ab.sm != nil && ata.ab.sm == ta.ab.sm) {
						// same buffer: the spec copies byte by byte, front
						// to back, and the overlap is observable
						d := ata.ab.data
						for i := 0; i < nb; i++ {
							if err := taTick(rt, i); err != nil {
								return Undefined, err
							}
							d[dstB+i] = d[srcB+i]
						}
					} else {
						copy(ata.ab.data[dstB:dstB+nb], ta.ab.data[srcB:srcB+nb])
					}
				}
			} else {
				for i := 0; i < count; i++ {
					if err := taTick(rt, i); err != nil {
						return Undefined, err
					}
					if err := ata.set(rt, i, ta.getOr(start+i)); err != nil {
						return Undefined, err
					}
				}
			}
		}
		return a.Value(), nil
	})
	m("sort", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cmp := arg(args, 0)
		if cmp.kind != KindUndefined && !cmp.IsCallable() {
			return Undefined, rt.typeError("The comparison function must be either a function or undefined")
		}
		o, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.sort")
		if err != nil {
			return Undefined, err
		}
		perElem := int64(2 * sizeValue) // vals + taMergeSort tmp
		if ta.isBig() {
			perElem += 48
		}
		if int64(n) > math.MaxInt/perElem {
			return Undefined, rt.rangeError("Array buffer allocation failed")
		}
		if err := rt.chargeMem(int(int64(n) * perElem)); err != nil {
			return Undefined, err
		}
		vals := make([]Value, n)
		for i := range vals {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			vals[i] = ta.get(i)
		}
		if err := rt.taSortValues(vals, cmp); err != nil {
			return Undefined, err
		}
		for i, v := range vals {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			ta.putNumeric(i, v)
		}
		return o.Value(), nil
	})
	m("subarray", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ta := rt.thisTA(this)
		if ta == nil {
			return Undefined, rt.typeError("this is not a typed array.")
		}
		o := this.obj()
		n := ta.length()
		begin, err := rt.taRelArg(args, 0, n, 0)
		if err != nil {
			return Undefined, err
		}
		endArg := arg(args, 1)
		sz := ta.size()
		beginByte := ta.offset + begin*sz
		var cargs []Value
		if ta.tracking && endArg.kind == KindUndefined {
			cargs = []Value{ta.buf.Value(), Int(beginByte)}
		} else {
			final, err := rt.taRelArg(args, 1, n, n)
			if err != nil {
				return Undefined, err
			}
			nl := final - begin
			if nl < 0 {
				nl = 0
			}
			cargs = []Value{ta.buf.Value(), Int(beginByte), Int(nl)}
		}
		a, _, err := rt.taSpeciesCreate(o, ta, cargs)
		if err != nil {
			return Undefined, err
		}
		return a.Value(), nil
	})
	m("toLocaleString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.toLocaleString")
		if err != nil {
			return Undefined, err
		}
		b := newStringBuilder()
		for i := 0; i < n; i++ {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			if i > 0 {
				b.appendASCII(",")
			}
			v := ta.getOr(i)
			if !v.IsNullish() {
				r, err := rt.invoke(v, wkey("toLocaleString"), args[:min(len(args), 2)]...)
				if err != nil {
					return Undefined, err
				}
				s, err := rt.toString(r)
				if err != nil {
					return Undefined, err
				}
				if b.len()+s.n > MaxStringLength {
					return Undefined, rt.rangeError("Invalid string length")
				}
				b.appendStr(s)
			}
			if b.len() > MaxStringLength {
				return Undefined, rt.rangeError("Invalid string length")
			}
			if err := rt.chargeBuilder(b); err != nil {
				return Undefined, err
			}
		}
		return strVal(b.String()), nil
	})
	m("toReversed", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.toReversed")
		if err != nil {
			return Undefined, err
		}
		a, ata, err := rt.taAllocate(ta.kind, nil, int64(n))
		if err != nil {
			return Undefined, err
		}
		for i := 0; i < n; i++ {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			ata.putNumeric(i, ta.get(n-1-i))
		}
		return a.Value(), nil
	})
	m("toSorted", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		cmp := arg(args, 0)
		if cmp.kind != KindUndefined && !cmp.IsCallable() {
			return Undefined, rt.typeError("The comparison function must be either a function or undefined")
		}
		_, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.toSorted")
		if err != nil {
			return Undefined, err
		}
		a, ata, err := rt.taAllocate(ta.kind, nil, int64(n))
		if err != nil {
			return Undefined, err
		}
		perElem := int64(2 * sizeValue) // vals + taMergeSort tmp
		if ta.isBig() {
			perElem += 48
		}
		if int64(n) > math.MaxInt/perElem {
			return Undefined, rt.rangeError("Array buffer allocation failed")
		}
		if err := rt.chargeMem(int(int64(n) * perElem)); err != nil {
			return Undefined, err
		}
		vals := make([]Value, n)
		for i := range vals {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			vals[i] = ta.get(i)
		}
		if err := rt.taSortValues(vals, cmp); err != nil {
			return Undefined, err
		}
		for i, v := range vals {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			ata.putNumeric(i, v)
		}
		return a.Value(), nil
	})
	m("with", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, ta, n, err := rt.taValidate(this, "%TypedArray%.prototype.with")
		if err != nil {
			return Undefined, err
		}
		rel, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		idx := rel
		if rel < 0 {
			idx = float64(n) + rel
		}
		nv, err := rt.toNumericForTA(ta, arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if _, ok := ta.validIndex(idx); !ok {
			return Undefined, rt.rangeError("Invalid typed array index")
		}
		a, ata, err := rt.taAllocate(ta.kind, nil, int64(n))
		if err != nil {
			return Undefined, err
		}
		for i := 0; i < n; i++ {
			if err := taTick(rt, i); err != nil {
				return Undefined, err
			}
			if float64(i) == idx {
				ata.putNumeric(i, nv)
			} else if err := ata.set(rt, i, ta.getOr(i)); err != nil {
				// the source may have shrunk while the arguments were
				// coerced: reading past its end yields undefined
				return Undefined, err
			}
		}
		return a.Value(), nil
	})
	if ts, ok := rt.arrayProto.getOwnDataNoSide(wkey("toString")); ok && ts.IsCallable() {
		proto.setOwn(wkey("toString"), ts, pWritable|pConfigurable)
	} else {
		m("toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			return rt.invoke(this, wkey("join"))
		})
	}
}

func (rt *Runtime) thisTA(this Value) *typedArray {
	if this.kind == KindObject {
		return taOf(this.obj())
	}
	return nil
}

// taSetFromTA implements SetTypedArrayFromTypedArray.
func (rt *Runtime) taSetFromTA(ta, sta *typedArray, off float64) error {
	if ta.outOfBounds() || sta.outOfBounds() {
		return rt.typeError("Cannot perform %%TypedArray%%.prototype.set on a detached ArrayBuffer")
	}
	tlen := ta.length()
	slen := sta.length()
	if ta.isBig() != sta.isBig() {
		return rt.typeError("Content type mismatch: cannot mix BigInt and other types")
	}
	if math.IsInf(off, 1) || float64(slen)+off > float64(tlen) {
		return rt.rangeError("offset is out of bounds")
	}
	o := int(off)
	ssz := sta.size()
	sbytes := sta.ab.data[sta.offset : sta.offset+slen*ssz]
	if ta.kind == sta.kind {
		tsz := ta.size()
		copy(ta.ab.data[ta.offset+o*tsz:], sbytes)
		return nil
	}
	if ta.ab == sta.ab || (ta.ab.sm != nil && ta.ab.sm == sta.ab.sm) {
		if err := rt.chargeMem(len(sbytes)); err != nil {
			return err
		}
		sbytes = append([]byte(nil), sbytes...)
	}
	for i := 0; i < slen; i++ {
		if err := taTick(rt, i); err != nil {
			return err
		}
		v := taRawGet(sta.kind, sbytes[i*ssz:i*ssz+ssz], true)
		ta.putNumeric(o+i, v)
	}
	return nil
}

func (rt *Runtime) initTypedArrayKind(k taKind) {
	info := taInfos[k]
	proto := rt.newObjectProto(rt.typedArrayProto)
	rt.typedArrayProtos[k] = proto
	ctor := rt.newNativeCtor(info.name, 3, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		return rt.taConstruct(k, args, nt)
	}, proto)
	ctor.proto = rt.typedArrayCtor
	rt.typedArrayCtors[k] = ctor
	ctor.setOwn(wkey("BYTES_PER_ELEMENT"), Int(info.size), 0)
	proto.setOwn(wkey("BYTES_PER_ELEMENT"), Int(info.size), 0)
	rt.global.setOwn(wkey(info.name), ctor.Value(), pWritable|pConfigurable)
}

// ---------------------------------------------------------------------------
// DataView

func (rt *Runtime) thisDV(this Value, method string) (*dataView, error) {
	if this.kind == KindObject && this.obj().class == classDataView {
		if dv, ok := this.obj().internal.(*dataView); ok {
			return dv, nil
		}
	}
	return nil, rt.typeError("Method DataView.prototype.%s called on incompatible receiver %s", method, rt.v8Str(this))
}

func (rt *Runtime) initDataView() {
	proto := rt.newObjectProto(rt.objectProto)
	rt.dataViewProto = proto
	ctor := rt.newNativeCtor("DataView", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor DataView requires 'new'")
		}
		bv := arg(args, 0)
		var ab *arrayBuffer
		if bv.kind == KindObject {
			ab = abOf(bv.obj())
		}
		if ab == nil {
			return Undefined, rt.typeError("First argument to DataView constructor must be an ArrayBuffer")
		}
		off, err := rt.toIndex(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if ab.detached {
			return Undefined, rt.typeError("Cannot perform DataView constructor on a detached ArrayBuffer")
		}
		ab.sync()
		bufLen := int64(len(ab.data))
		if off > bufLen {
			return Undefined, rt.rangeError("Start offset %d is outside the bounds of the buffer", off)
		}
		lenArg := arg(args, 2)
		tracking := lenArg.kind == KindUndefined && ab.resizable
		var viewLen int64
		if !tracking {
			if lenArg.kind == KindUndefined {
				viewLen = bufLen - off
			} else {
				viewLen, err = rt.toIndex(lenArg)
				if err != nil {
					return Undefined, err
				}
				if off+viewLen > bufLen {
					return Undefined, rt.rangeError("Invalid DataView length %d", viewLen)
				}
			}
		}
		p, err := rt.getPrototypeFromCtor(nt, rt.dataViewProto)
		if err != nil {
			return Undefined, err
		}
		if ab.detached {
			return Undefined, rt.typeError("Cannot perform DataView constructor on a detached ArrayBuffer")
		}
		ab.sync()
		bufLen = int64(len(ab.data))
		if off > bufLen {
			return Undefined, rt.rangeError("Start offset %d is outside the bounds of the buffer", off)
		}
		if !tracking && lenArg.kind != KindUndefined && off+viewLen > bufLen {
			return Undefined, rt.rangeError("Invalid DataView length %d", viewLen)
		}
		dv := &dataView{buf: bv.obj(), ab: ab, offset: int(off), fixedLen: int(viewLen), tracking: tracking}
		rt.alloc(allocObject)
		o := &Object{shape: rt.emptyShape, proto: p, class: classDataView, internal: dv}
		return o.Value(), nil
	}, proto)
	rt.defineGetter(proto, "buffer", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		dv, err := rt.thisDV(this, "buffer")
		if err != nil {
			return Undefined, err
		}
		return dv.buf.Value(), nil
	})
	rt.defineGetter(proto, "byteLength", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		dv, err := rt.thisDV(this, "byteLength")
		if err != nil {
			return Undefined, err
		}
		if dv.outOfBounds() {
			return Undefined, rt.typeError("Cannot perform DataView.prototype.byteLength on a detached ArrayBuffer")
		}
		return Int(dv.byteLength()), nil
	})
	rt.defineGetter(proto, "byteOffset", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		dv, err := rt.thisDV(this, "byteOffset")
		if err != nil {
			return Undefined, err
		}
		if dv.outOfBounds() {
			return Undefined, rt.typeError("Cannot perform DataView.prototype.byteOffset on a detached ArrayBuffer")
		}
		return Int(dv.offset), nil
	})
	proto.setOwn(SymKey(SymToStringTag), String("DataView"), pConfigurable)

	types := []struct {
		name string
		kind taKind
	}{
		{"Int8", taInt8}, {"Uint8", taUint8}, {"Int16", taInt16}, {"Uint16", taUint16},
		{"Int32", taInt32}, {"Uint32", taUint32}, {"Float16", taFloat16}, {"Float32", taFloat32},
		{"Float64", taFloat64}, {"BigInt64", taBigInt64}, {"BigUint64", taBigUint64},
	}
	for _, t := range types {
		t := t
		sz := taInfos[t.kind].size
		rt.defineMethod(proto, "get"+t.name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			dv, err := rt.thisDV(this, "get"+t.name)
			if err != nil {
				return Undefined, err
			}
			idx, err := rt.toIndex(arg(args, 0))
			if err != nil {
				return Undefined, err
			}
			little := toBoolean(arg(args, 1))
			if dv.outOfBounds() {
				return Undefined, rt.typeError("Cannot perform DataView.prototype.get%s on a detached ArrayBuffer", t.name)
			}
			if idx+int64(sz) > int64(dv.byteLength()) {
				return Undefined, rt.rangeError("Offset is outside the bounds of the DataView")
			}
			p := dv.offset + int(idx)
			return taRawGet(t.kind, dv.ab.data[p:p+sz], little), nil
		})
		rt.defineMethod(proto, "set"+t.name, 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			dv, err := rt.thisDV(this, "set"+t.name)
			if err != nil {
				return Undefined, err
			}
			idx, err := rt.toIndex(arg(args, 0))
			if err != nil {
				return Undefined, err
			}
			var nv Value
			if taInfos[t.kind].big {
				b, err := rt.taToBigInt(arg(args, 1))
				if err != nil {
					return Undefined, err
				}
				nv = bigVal(b)
			} else {
				f, err := rt.ToNumber(arg(args, 1))
				if err != nil {
					return Undefined, err
				}
				nv = Number(f)
			}
			little := toBoolean(arg(args, 2))
			if dv.outOfBounds() {
				return Undefined, rt.typeError("Cannot perform DataView.prototype.set%s on a detached ArrayBuffer", t.name)
			}
			if idx+int64(sz) > int64(dv.byteLength()) {
				return Undefined, rt.rangeError("Offset is outside the bounds of the DataView")
			}
			p := dv.offset + int(idx)
			taRawSet(t.kind, dv.ab.data[p:p+sz], nv, little)
			return Undefined, nil
		})
	}
	rt.global.setOwn(wkey("DataView"), ctor.Value(), pWritable|pConfigurable)
}
