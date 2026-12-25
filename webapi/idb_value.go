package webapi

// IndexedDB values and keys: a stable byte format for structured-clone
// values (svals, clone.go), key path evaluation and key injection on
// serialized values (the idb.Codec of every connection), and conversion
// between JS values and idb.Keys.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"browser/js"
	"browser/profile/idb"
)

// Stored value format: "BGV1", then one value. Every non-primitive value
// gets the next object index when it first appears; later occurrences
// are references, so shared subgraphs and cycles survive.
//
//	value := tag payload
//	0 undefined | 1 null | 2 false | 3 true | 4 number f64 | 5 string str |
//	6 bigint str | 7 object n (str value)* | 8 array len n (str value)* |
//	9 date f64 | 10 regexp str str | 11 map n (value value)* |
//	12 set n value* | 13 error str str str hasCause [value] |
//	14 buffer bytes maxLen(varint, -1 none) | 15 view str value off len |
//	16 boxed value | 17 DOMException str str |
//	18 blob type bytes isFile name lastModified(f64) | 19 ref index
//
// str and bytes are a uvarint length then the bytes; n, len, off and
// index are uvarints.
const svMagic = "BGV1"

const (
	stUndefined = iota
	stNull
	stFalse
	stTrue
	stNumber
	stString
	stBigInt
	stObject
	stArray
	stDate
	stRegExp
	stMap
	stSet
	stError
	stBuffer
	stView
	stBoxed
	stDOMException
	stBlob
	stRef
)

// errNotStorable: the value holds something the byte format cannot
// store (MessagePorts, image bitmaps, crypto keys, other platform
// objects).
var errNotStorable = errors.New("not storable")

// encodeSval serializes s.
func encodeSval(s *sval) ([]byte, error) {
	e := &svEncoder{ids: map[*sval]int{}}
	e.buf.WriteString(svMagic)
	if err := e.value(s, 0); err != nil {
		return nil, err
	}
	return e.buf.Bytes(), nil
}

type svEncoder struct {
	buf bytes.Buffer
	ids map[*sval]int
	tmp [binary.MaxVarintLen64]byte
}

func (e *svEncoder) uv(n int) {
	if n < 0 {
		n = 0
	}
	e.buf.Write(e.tmp[:binary.PutUvarint(e.tmp[:], uint64(n))])
}
func (e *svEncoder) iv(n int)       { e.buf.Write(e.tmp[:binary.PutVarint(e.tmp[:], int64(n))]) }
func (e *svEncoder) str(s string)   { e.uv(len(s)); e.buf.WriteString(s) }
func (e *svEncoder) bytes(b []byte) { e.uv(len(b)); e.buf.Write(b) }
func (e *svEncoder) f64(f float64) {
	e.buf.Write(binary.LittleEndian.AppendUint64(e.tmp[:0], math.Float64bits(f)))
}
func (e *svEncoder) tag(t byte) { e.buf.WriteByte(t) }
func (e *svEncoder) boolean(b bool) {
	if b {
		e.tag(1)
	} else {
		e.tag(0)
	}
}

func (e *svEncoder) value(s *sval, depth int) error {
	if depth > maxCloneDepth {
		return errNotStorable
	}
	if s == nil {
		e.tag(stUndefined)
		return nil
	}
	switch s.kind {
	case svUndefined:
		e.tag(stUndefined)
		return nil
	case svNull:
		e.tag(stNull)
		return nil
	case svBool:
		if s.b {
			e.tag(stTrue)
		} else {
			e.tag(stFalse)
		}
		return nil
	case svNumber:
		e.tag(stNumber)
		e.f64(s.f)
		return nil
	case svString:
		e.tag(stString)
		e.str(s.s)
		return nil
	case svBigInt:
		e.tag(stBigInt)
		e.str(s.s)
		return nil
	}
	if id, ok := e.ids[s]; ok {
		e.tag(stRef)
		e.uv(id)
		return nil
	}
	e.ids[s] = len(e.ids)
	switch s.kind {
	case svObject, svArray:
		if s.kind == svArray {
			e.tag(stArray)
			e.uv(s.length)
		} else {
			e.tag(stObject)
		}
		n := min(len(s.keys), len(s.vals))
		e.uv(n)
		for i := 0; i < n; i++ {
			e.str(s.keys[i])
			if err := e.value(s.vals[i], depth+1); err != nil {
				return err
			}
		}
	case svDate:
		e.tag(stDate)
		e.f64(s.f)
	case svRegExp:
		e.tag(stRegExp)
		e.str(s.s)
		e.str(s.s2)
	case svMap, svSet:
		if s.kind == svMap {
			e.tag(stMap)
			e.uv(len(s.vals) / 2)
		} else {
			e.tag(stSet)
			e.uv(len(s.vals))
		}
		for i, v := range s.vals {
			if s.kind == svMap && i >= len(s.vals)/2*2 {
				break
			}
			if err := e.value(v, depth+1); err != nil {
				return err
			}
		}
	case svError:
		e.tag(stError)
		e.str(s.s)
		e.str(s.s2)
		e.str(s.s3)
		e.boolean(len(s.vals) == 1)
		if len(s.vals) == 1 {
			if err := e.value(s.vals[0], depth+1); err != nil {
				return err
			}
		}
	case svBuffer:
		if s.b { // a transferred buffer never reaches IndexedDB
			return errNotStorable
		}
		e.tag(stBuffer)
		e.bytes(s.bytes)
		e.iv(s.length)
	case svView:
		e.tag(stView)
		e.str(s.s)
		if err := e.value(s.buf, depth+1); err != nil {
			return err
		}
		e.uv(s.off)
		e.uv(s.length)
	case svBoxed:
		e.tag(stBoxed)
		var inner *sval
		if len(s.vals) == 1 {
			inner = s.vals[0]
		}
		if err := e.value(inner, depth+1); err != nil {
			return err
		}
	case svDOMException:
		e.tag(stDOMException)
		e.str(s.s)
		e.str(s.s2)
	case svHost:
		b, ok := s.host.(*blobData)
		if !ok {
			return errNotStorable
		}
		e.tag(stBlob)
		e.str(b.typ)
		e.bytes(b.data)
		e.boolean(b.isFile)
		e.str(b.name)
		e.f64(b.lastModified)
	default:
		return errNotStorable
	}
	return nil
}

// decodeSval parses a stored value. Malformed input yields an error,
// never a panic; sizes are bounded by the input length.
func decodeSval(b []byte) (*sval, error) {
	if !bytes.HasPrefix(b, []byte(svMagic)) {
		return nil, errBadValue
	}
	d := &svDecoder{b: b, i: len(svMagic)}
	s := d.value(0)
	if d.err != nil {
		return nil, d.err
	}
	return s, nil
}

var errBadValue = errors.New("malformed stored value")

type svDecoder struct {
	b    []byte
	i    int
	err  error
	objs []*sval
}

func (d *svDecoder) fail() {
	if d.err == nil {
		d.err = errBadValue
	}
}

func (d *svDecoder) byte1() byte {
	if d.err != nil || d.i >= len(d.b) {
		d.fail()
		return 0
	}
	c := d.b[d.i]
	d.i++
	return c
}

func (d *svDecoder) uv() int {
	if d.err != nil {
		return 0
	}
	v, n := binary.Uvarint(d.b[d.i:])
	if n <= 0 || v > uint64(len(d.b)) && v > 1<<40 {
		d.fail()
		return 0
	}
	d.i += n
	return int(v)
}

func (d *svDecoder) iv() int {
	if d.err != nil {
		return 0
	}
	v, n := binary.Varint(d.b[d.i:])
	if n <= 0 || v > 1<<40 || v < -1 {
		d.fail()
		return 0
	}
	d.i += n
	return int(v)
}

// count reads a count of items that each take at least one byte.
func (d *svDecoder) count() int {
	n := d.uv()
	if n > len(d.b)-d.i {
		d.fail()
		return 0
	}
	return n
}

func (d *svDecoder) raw() []byte {
	n := d.uv()
	if d.err != nil || n > len(d.b)-d.i {
		d.fail()
		return nil
	}
	r := d.b[d.i : d.i+n]
	d.i += n
	return r
}

func (d *svDecoder) str() string { return string(d.raw()) }

func (d *svDecoder) f64() float64 {
	if d.err != nil || len(d.b)-d.i < 8 {
		d.fail()
		return 0
	}
	f := math.Float64frombits(binary.LittleEndian.Uint64(d.b[d.i:]))
	d.i += 8
	return f
}

func (d *svDecoder) obj(kind byte) *sval {
	s := &sval{kind: kind}
	d.objs = append(d.objs, s)
	return s
}

func (d *svDecoder) value(depth int) *sval {
	if depth > maxCloneDepth {
		d.fail()
	}
	t := d.byte1()
	if d.err != nil {
		return &sval{kind: svUndefined}
	}
	switch t {
	case stUndefined:
		return &sval{kind: svUndefined}
	case stNull:
		return &sval{kind: svNull}
	case stFalse, stTrue:
		return &sval{kind: svBool, b: t == stTrue}
	case stNumber:
		return &sval{kind: svNumber, f: d.f64()}
	case stString:
		return &sval{kind: svString, s: d.str()}
	case stBigInt:
		s := d.str()
		if !validBigIntLiteral(s) {
			d.fail()
			return &sval{kind: svUndefined}
		}
		return &sval{kind: svBigInt, s: s}
	case stRef:
		i := d.uv()
		if i < 0 || i >= len(d.objs) {
			d.fail()
			return &sval{kind: svUndefined}
		}
		return d.objs[i]
	case stObject, stArray:
		var s *sval
		if t == stArray {
			s = d.obj(svArray)
			s.length = d.uv()
			if s.length > maxIDBArrayLength {
				d.fail()
			}
		} else {
			s = d.obj(svObject)
		}
		n := d.count()
		for k := 0; k < n && d.err == nil; k++ {
			s.keys = append(s.keys, d.str())
			s.vals = append(s.vals, d.value(depth+1))
		}
		return s
	case stDate:
		s := d.obj(svDate)
		s.f = d.f64()
		return s
	case stRegExp:
		s := d.obj(svRegExp)
		s.s, s.s2 = d.str(), d.str()
		return s
	case stMap, stSet:
		s := d.obj(svMap)
		n := d.count()
		if t == stSet {
			s.kind = svSet
		} else {
			n *= 2
		}
		for k := 0; k < n && d.err == nil; k++ {
			s.vals = append(s.vals, d.value(depth+1))
		}
		return s
	case stError:
		s := d.obj(svError)
		s.s, s.s2, s.s3 = d.str(), d.str(), d.str()
		if d.byte1() == 1 {
			s.vals = []*sval{d.value(depth + 1)}
		}
		return s
	case stBuffer:
		s := d.obj(svBuffer)
		s.bytes = bytes.Clone(d.raw())
		if s.bytes == nil {
			s.bytes = []byte{}
		}
		s.length = d.iv()
		return s
	case stView:
		s := d.obj(svView)
		s.s = d.str()
		s.buf = d.value(depth + 1)
		s.off, s.length = d.uv(), d.uv()
		if s.buf == nil || s.buf.kind != svBuffer {
			d.fail()
		}
		return s
	case stBoxed:
		s := d.obj(svBoxed)
		s.vals = []*sval{d.value(depth + 1)}
		return s
	case stDOMException:
		s := d.obj(svDOMException)
		s.s, s.s2 = d.str(), d.str()
		return s
	case stBlob:
		s := d.obj(svHost)
		b := &blobData{}
		b.typ = d.str()
		b.data = bytes.Clone(d.raw())
		b.isFile = d.byte1() == 1
		b.name = d.str()
		b.lastModified = d.f64()
		s.host = b
		return s
	}
	d.fail()
	return &sval{kind: svUndefined}
}

// maxIDBArrayLength bounds the length of a stored array (the deserializer
// allocates it).
const maxIDBArrayLength = 1 << 28

func validBigIntLiteral(s string) bool {
	t := strings.TrimPrefix(s, "-")
	if t == "" || len(t) > 1<<20 {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] < '0' || t[i] > '9' {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Key paths on svals

// svProp returns an own property of a cloned value, plus the special
// properties key paths may use: length of strings and arrays, size/type
// of Blobs, name/lastModified of Files.
func svProp(s *sval, name string) (*sval, bool) {
	if s == nil {
		return nil, false
	}
	switch s.kind {
	case svString:
		if name == "length" {
			return &sval{kind: svNumber, f: float64(len(utf16.Encode([]rune(s.s))))}, true
		}
		return nil, false
	case svArray:
		if name == "length" {
			return &sval{kind: svNumber, f: float64(s.length)}, true
		}
	case svHost:
		if b, ok := s.host.(*blobData); ok {
			switch name {
			case "size":
				return &sval{kind: svNumber, f: float64(len(b.data))}, true
			case "type":
				return &sval{kind: svString, s: b.typ}, true
			case "name":
				if b.isFile {
					return &sval{kind: svString, s: b.name}, true
				}
			case "lastModified":
				if b.isFile {
					return &sval{kind: svNumber, f: b.lastModified}, true
				}
			}
		}
		return nil, false
	case svObject:
	default:
		return nil, false
	}
	for i, k := range s.keys {
		if k == name && i < len(s.vals) {
			return s.vals[i], true
		}
	}
	return nil, false
}

// evalKeyPathString evaluates one key path string on a value.
func evalKeyPathString(s *sval, path string) (*sval, bool) {
	if path == "" {
		return s, true
	}
	for _, id := range strings.Split(path, ".") {
		v, ok := svProp(s, id)
		if !ok {
			return nil, false
		}
		s = v
	}
	return s, true
}

// maxKeyElems and maxKeyBytes bound the work and copied bytes of one
// IndexedDB key conversion (both JS -> key and sval -> key), preventing
// shared-reference DAG blowup and multi-hundred-MiB key allocations.
const (
	maxKeyElems = 1 << 20
	maxKeyBytes = 32 << 20
)

type keyBudget struct {
	elems int
	bytes int
}

func newKeyBudget() *keyBudget {
	return &keyBudget{elems: maxKeyElems, bytes: maxKeyBytes}
}

func (b *keyBudget) take(nbytes int) bool {
	b.elems--
	b.bytes -= nbytes
	return b.elems >= 0 && b.bytes >= 0
}

// svToKey implements "convert a value to a key" on a cloned value.
func svToKey(s *sval, seen map[*sval]bool, depth int, b *keyBudget) (idb.Key, bool) {
	if s == nil || depth > idb.MaxKeyDepth || !b.take(0) {
		return idb.Key{}, false
	}
	switch s.kind {
	case svNumber:
		if math.IsNaN(s.f) {
			return idb.Key{}, false
		}
		return idb.NumberKey(s.f), true
	case svString:
		// Fast O(1) lower bound: UTF-8 to UTF-16 byte length is at least
		// (len(s.s)/3)*2. Reject clearly oversized strings before scanning.
		if (len(s.s)/3)*2 > b.bytes {
			b.bytes = -1
			return idb.Key{}, false
		}
		// Count exact UTF-16 code units without allocating []rune / []uint16.
		n := 0
		for _, r := range s.s {
			if r >= 0x10000 {
				n += 2
			} else {
				n++
			}
		}
		if b.bytes -= n * 2; b.bytes < 0 {
			return idb.Key{}, false
		}
		u := make([]uint16, 0, n)
		for _, r := range s.s {
			u = utf16.AppendRune(u, r)
		}
		return idb.StringKey(u), true
	case svDate:
		if math.IsNaN(s.f) {
			return idb.Key{}, false
		}
		return idb.DateKey(s.f), true
	case svBuffer:
		if b.bytes -= len(s.bytes); b.bytes < 0 {
			return idb.Key{}, false
		}
		return idb.BinaryKey(bytes.Clone(s.bytes)), true
	case svView:
		if s.buf == nil || s.buf.kind != svBuffer {
			return idb.Key{}, false
		}
		n := s.length * viewElemSize(s.s)
		if s.off < 0 || n < 0 || s.off+n > len(s.buf.bytes) {
			return idb.Key{}, false
		}
		if b.bytes -= n; b.bytes < 0 {
			return idb.Key{}, false
		}
		return idb.BinaryKey(bytes.Clone(s.buf.bytes[s.off : s.off+n])), true
	case svArray:
		if seen[s] || s.length < 0 || s.length > len(s.keys) {
			return idb.Key{}, false
		}
		if s.length > b.elems || len(s.keys) > b.elems {
			b.elems = 0
			return idb.Key{}, false
		}
		// Charge the O(len(s.keys)) scan work before calling svArrayElems.
		b.elems -= len(s.keys)
		seen[s] = true
		defer delete(seen, s)
		elems, ok := svArrayElems(s)
		if !ok {
			return idb.Key{}, false
		}
		// Cap initial preallocation so arrays failing early do not allocate
		// O(len(elems)) idb.Key slots.
		arr := make([]idb.Key, 0, min(len(elems), 64))
		for _, e := range elems {
			k, ok := svToKey(e, seen, depth+1, b)
			if !ok {
				return idb.Key{}, false
			}
			arr = append(arr, k)
		}
		return idb.ArrayKey(arr), true
	}
	return idb.Key{}, false
}

// svArrayElems returns the elements 0..length-1 of a cloned array (ok
// false if it has holes).
func svArrayElems(s *sval) ([]*sval, bool) {
	if s.length > len(s.keys) {
		return nil, false
	}
	out := make([]*sval, s.length)
	have := 0
	for i, k := range s.keys {
		n, err := strconv.Atoi(k)
		if err != nil || n < 0 || n >= s.length || strconv.Itoa(n) != k || i >= len(s.vals) {
			continue
		}
		if out[n] == nil {
			have++
		}
		out[n] = s.vals[i]
	}
	return out, have == s.length
}

func viewElemSize(name string) int {
	switch name {
	case "Int16Array", "Uint16Array", "Float16Array":
		return 2
	case "Int32Array", "Uint32Array", "Float32Array":
		return 4
	case "Float64Array", "BigInt64Array", "BigUint64Array":
		return 8
	}
	return 1 // Int8, Uint8, Uint8Clamped, DataView (length in bytes)
}

// extractKey implements "extract a key from a value using a key path"
// (multiEntry: "convert a value to a multiEntry key"). ok is false for
// failure (a path step missing); valid false for an invalid key.
func extractKey(s *sval, kp idb.KeyPath, multiEntry bool) (k idb.Key, ok, valid bool) {
	budget := newKeyBudget()
	if kp.IsArray() {
		arr := make([]idb.Key, 0, len(kp.Paths))
		for _, p := range kp.Paths {
			v, ok := evalKeyPathString(s, p)
			if !ok {
				return idb.Key{}, false, false
			}
			ek, valid := svToKey(v, map[*sval]bool{}, 0, budget)
			if !valid {
				return idb.Key{}, true, false
			}
			arr = append(arr, ek)
		}
		return idb.ArrayKey(arr), true, true
	}
	if len(kp.Paths) != 1 {
		return idb.Key{}, false, false
	}
	v, ok := evalKeyPathString(s, kp.Paths[0])
	if !ok {
		return idb.Key{}, false, false
	}
	if multiEntry && v != nil && v.kind == svArray {
		elems, _ := svArrayElemsSparse(v)
		var keys []idb.Key
		visited := make(map[*sval]bool)
		for _, e := range elems {
			if e != nil {
				if visited[e] {
					continue
				}
				visited[e] = true
			}
			if budget.elems <= 0 || budget.bytes <= 0 {
				break
			}
			ek, ok := svToKey(e, map[*sval]bool{v: true}, 1, budget)
			if !ok {
				continue
			}
			keys = append(keys, ek)
		}
		if len(keys) > 1 {
			slices.SortFunc(keys, idb.Compare)
			out := keys[:1]
			for _, x := range keys[1:] {
				if !idb.Equal(out[len(out)-1], x) {
					out = append(out, x)
				}
			}
			keys = out
		}
		return idb.ArrayKey(keys), true, true
	}
	k, valid = svToKey(v, map[*sval]bool{}, 0, budget)
	return k, true, valid
}

// svArrayElemsSparse returns the present elements of a cloned array in
// index order.
func svArrayElemsSparse(s *sval) ([]*sval, bool) {
	type ent struct {
		i int
		v *sval
	}
	var es []ent
	for i, k := range s.keys {
		n, err := strconv.Atoi(k)
		if err != nil || n < 0 || n >= s.length || strconv.Itoa(n) != k || i >= len(s.vals) {
			continue
		}
		es = append(es, ent{n, s.vals[i]})
	}
	// keys of a cloned array are in index order already (own property
	// order); keep it simple and stable
	out := make([]*sval, len(es))
	for i, e := range es {
		out[i] = e.v
	}
	return out, true
}

// canInjectKey implements "check that a key could be injected into a
// value".
func canInjectKey(s *sval, path string) bool {
	ids := strings.Split(path, ".")
	for _, id := range ids[:len(ids)-1] {
		if s == nil || (s.kind != svObject && s.kind != svArray) {
			return false
		}
		v, ok := svProp(s, id)
		if !ok {
			return true
		}
		s = v
	}
	return s != nil && (s.kind == svObject || s.kind == svArray)
}

// injectKey implements "inject a key into a value using a key path".
func injectKey(s *sval, path string, key *sval) bool {
	if !canInjectKey(s, path) {
		return false
	}
	ids := strings.Split(path, ".")
	for _, id := range ids[:len(ids)-1] {
		v, ok := svProp(s, id)
		if !ok {
			v = &sval{kind: svObject}
			s.keys = append(s.keys, id)
			s.vals = append(s.vals, v)
		}
		s = v
	}
	last := ids[len(ids)-1]
	for i, k := range s.keys {
		if k == last && i < len(s.vals) {
			s.vals[i] = key
			return true
		}
	}
	s.keys = append(s.keys, last)
	s.vals = append(s.vals, key)
	return true
}

// keyToSval converts a key to a cloned value (for injection).
func keyToSval(k idb.Key) *sval {
	switch k.Type {
	case idb.KeyNumber:
		return &sval{kind: svNumber, f: k.Num}
	case idb.KeyDate:
		return &sval{kind: svDate, f: k.Num}
	case idb.KeyString:
		return &sval{kind: svString, s: string(utf16.Decode(k.Str))}
	case idb.KeyBinary:
		return &sval{kind: svBuffer, bytes: bytes.Clone(k.Bin), length: -1}
	case idb.KeyArray:
		s := &sval{kind: svArray, length: len(k.Arr)}
		for i, e := range k.Arr {
			s.keys = append(s.keys, strconv.Itoa(i))
			s.vals = append(s.vals, keyToSval(e))
		}
		return s
	}
	return &sval{kind: svUndefined}
}

// idbCodec is the idb.Codec of webapi connections.
type idbCodec struct{}

func (idbCodec) ExtractKeys(value []byte, kp idb.KeyPath, multiEntry bool) []idb.Key {
	s, err := decodeSval(value)
	if err != nil {
		return nil
	}
	k, ok, valid := extractKey(s, kp, multiEntry)
	if !ok || !valid {
		return nil
	}
	if multiEntry && k.Type == idb.KeyArray && !kp.IsArray() {
		// the members (extractKey already dropped invalid ones and
		// duplicates) unless the value itself was not an array
		if v, _ := evalKeyPathString(s, kp.Paths[0]); v != nil && v.kind == svArray {
			return k.Arr
		}
	}
	return []idb.Key{k}
}

func (idbCodec) InjectKey(value []byte, kp idb.KeyPath, key idb.Key) ([]byte, error) {
	s, err := decodeSval(value)
	if err != nil || kp.Kind != idb.KeyPathString {
		return nil, errBadValue
	}
	if !injectKey(s, kp.Paths[0], keyToSval(key)) {
		return nil, errBadValue
	}
	return encodeSval(s)
}

// ---------------------------------------------------------------------------
// JS values ↔ keys

const idbKeyHelperSrc = `(function(){
"use strict";
const isArr = Array.isArray, isView = ArrayBuffer.isView, OTS = Object.prototype.toString;
const dateTime = Date.prototype.getTime;
const hasOwn = Object.prototype.hasOwnProperty;
const abDetached = Object.getOwnPropertyDescriptor(ArrayBuffer.prototype, "detached");
const viewBuf = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(Uint8Array.prototype), "buffer").get;
const dvBuf = Object.getOwnPropertyDescriptor(DataView.prototype, "buffer").get;
return {
  // 1 date, 2 ArrayBuffer, 3 view, 4 array, 0 other
  kind(v) {
    try { dateTime.call(v); return 1; } catch (e) {}
    if (isArr(v)) return 4;
    if (isView(v)) return 3;
    if (OTS.call(v) === "[object ArrayBuffer]") return 2;
    return 0;
  },
  time: (v) => dateTime.call(v),
  hasOwn: (o, k) => hasOwn.call(o, k),
  detached(v) {
    let b = v;
    if (isView(v)) { try { b = viewBuf.call(v); } catch (e) { b = dvBuf.call(v); } }
    return abDetached ? abDetached.get.call(b) : false;
  },
  makeDate: (t) => new Date(t),
};
})()`

func (w *Window) idbHelper(name string, args ...js.Value) (js.Value, error) {
	s := w.idbState()
	if s.keyH == nil {
		v, err := w.rt.RunScript("webapi:idbkeys", idbKeyHelperSrc)
		if err != nil {
			return js.Undefined, err
		}
		s.keyH = v.Object()
	}
	f, err := s.keyH.Get(w.rt, name)
	if err != nil {
		return js.Undefined, err
	}
	return w.rt.Call(f, js.Undefined, args...)
}

// errInvalidKey: the value is not a valid key (DataError).
var errInvalidKey = errors.New("invalid key")

// toKey implements "convert a value to a key". JS exceptions (getters)
// are returned as they are; an invalid key is errInvalidKey.
func (w *Window) toKey(v js.Value) (idb.Key, error) {
	return w.toKeyRec(v, map[*js.Object]bool{}, 0, newKeyBudget())
}

func (w *Window) toKeyRec(v js.Value, seen map[*js.Object]bool, depth int, budget *keyBudget) (idb.Key, error) {
	if !budget.take(0) || depth > idb.MaxKeyDepth {
		return idb.Key{}, errInvalidKey
	}
	switch {
	case v.IsNumber():
		f := v.Float()
		if math.IsNaN(f) {
			return idb.Key{}, errInvalidKey
		}
		return idb.NumberKey(f), nil
	case v.IsString():
		u := v.UTF16()
		if budget.bytes -= len(u) * 2; budget.bytes < 0 {
			return idb.Key{}, errInvalidKey
		}
		return idb.StringKey(u), nil
	}
	o := v.Object()
	if o == nil {
		return idb.Key{}, errInvalidKey
	}
	kind, err := w.idbHelper("kind", v)
	if err != nil {
		return idb.Key{}, err
	}
	switch int(kind.Float()) {
	case 1:
		t, err := w.idbHelper("time", v)
		if err != nil {
			return idb.Key{}, err
		}
		if math.IsNaN(t.Float()) {
			return idb.Key{}, errInvalidKey
		}
		return idb.DateKey(t.Float()), nil
	case 2, 3:
		if d, err := w.idbHelper("detached", v); err == nil && d.BoolValue() {
			return idb.Key{}, errInvalidKey
		}
		b, ok := w.bufferSource(v)
		if !ok {
			return idb.Key{}, errInvalidKey
		}
		if budget.bytes -= len(b); budget.bytes < 0 {
			return idb.Key{}, errInvalidKey
		}
		return idb.BinaryKey(bytes.Clone(b)), nil
	case 4:
		if seen[o] || !o.IsArray() { // a Proxy is not an Array exotic object
			return idb.Key{}, errInvalidKey
		}
		seen[o] = true
		defer delete(seen, o)
		lv, err := o.Get(w.rt, "length")
		if err != nil {
			return idb.Key{}, err
		}
		n, err := w.rt.ToNumber(lv)
		if err != nil {
			return idb.Key{}, err
		}
		if n > float64(budget.elems) {
			return idb.Key{}, errInvalidKey
		}
		arr := []idb.Key{}
		for i := 0; i < int(n); i++ {
			ks := strconv.Itoa(i)
			has, err := w.idbHelper("hasOwn", v, js.String(ks))
			if err != nil {
				return idb.Key{}, err
			}
			if !has.BoolValue() {
				return idb.Key{}, errInvalidKey
			}
			ev, err := o.Get(w.rt, ks)
			if err != nil {
				return idb.Key{}, err
			}
			k, err := w.toKeyRec(ev, seen, depth+1, budget)
			if err != nil {
				return idb.Key{}, err
			}
			arr = append(arr, k)
		}
		return idb.ArrayKey(arr), nil
	}
	return idb.Key{}, errInvalidKey
}

// keyValue converts a key to a JS value.
func (w *Window) keyValue(k idb.Key) js.Value {
	switch k.Type {
	case idb.KeyNumber:
		return js.Number(k.Num)
	case idb.KeyDate:
		v, err := w.idbHelper("makeDate", js.Number(k.Num))
		if err != nil {
			return js.Undefined
		}
		return v
	case idb.KeyString:
		return js.StringFromUTF16(k.Str)
	case idb.KeyBinary:
		v, _ := w.NewArrayBuffer(k.Bin)
		return v
	case idb.KeyArray:
		vals := make([]js.Value, len(k.Arr))
		for i, e := range k.Arr {
			vals[i] = w.keyValue(e)
		}
		return w.NewArray(vals...)
	}
	return js.Undefined
}

// idbName converts a name argument to WTF-8, keeping lone surrogates
// (see idb.WTF8FromUTF16).
func (w *Window) idbName(v js.Value) string {
	if !v.IsString() {
		v = js.String(w.toStr(v))
	}
	return idb.WTF8FromUTF16(v.UTF16())
}
