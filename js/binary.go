package js

// Fast binary data exchange between Go and ArrayBuffers / typed arrays.
//
// Aliasing: the slices returned by ArrayBufferBytes, TypedArrayBytes and
// BufferSourceBytes are the live backing store of the buffer, not copies.
// Writes through them are immediately visible to script and vice versa.
// They must only be used on the Runtime's goroutine (like the rest of the
// API), and only until script runs again if the buffer may be detached or
// resized meanwhile:
//   - detaching (ArrayBuffer.prototype.transfer, DetachArrayBuffer,
//     structured-clone transfer) hands the memory to the new owner: the old
//     slice keeps working as Go memory but is no longer the buffer's;
//   - resizing a resizable ArrayBuffer may move its bytes to a new array;
//     the old slice then no longer aliases the buffer.
// Copy the bytes (copy(dst, b)) when they must outlive that window.
//
// Ownership: NewArrayBuffer and NewTypedArray take ownership of the slice
// they are given; the caller must not keep using it afterwards (except
// through the accessors above).

// TypedArrayKind identifies a typed array constructor.
type TypedArrayKind uint8

// Typed array kinds.
const (
	TypedInt8 TypedArrayKind = iota
	TypedUint8
	TypedUint8Clamped
	TypedInt16
	TypedUint16
	TypedInt32
	TypedUint32
	TypedFloat16
	TypedFloat32
	TypedFloat64
	TypedBigInt64
	TypedBigUint64
)

// String returns the constructor name ("Uint8Array", ...).
func (k TypedArrayKind) String() string {
	if int(k) < numTypedKinds {
		return taInfos[k].name
	}
	return "TypedArray?"
}

// ElementSize returns the size in bytes of one element.
func (k TypedArrayKind) ElementSize() int {
	if int(k) < numTypedKinds {
		return taInfos[k].size
	}
	return 1
}

// NewArrayBuffer creates an ArrayBuffer whose backing store is data (no
// copy; the Runtime takes ownership). The bytes are charged to the
// Runtime's memory budget: if that exceeds the limit, the running script
// is terminated at its next check.
func (rt *Runtime) NewArrayBuffer(data []byte) *Object {
	if data == nil {
		data = []byte{}
	}
	if len(data) > abMaxBytes {
		data = data[:abMaxBytes]
	}
	rt.alloc(len(data))
	ab := &arrayBuffer{data: data, maxLen: len(data)}
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: rt.arrayBufferProto, class: classArrayBuffer, internal: ab}
}

// NewTypedArray creates a typed array of the given kind over a new
// ArrayBuffer whose backing store is buf (no copy; the Runtime takes
// ownership). The length is len(buf) / kind.ElementSize(); trailing bytes
// that do not fill an element belong to the buffer but not to the view.
// Multi-byte elements use the platform (little-endian) byte order.
func (rt *Runtime) NewTypedArray(kind TypedArrayKind, buf []byte) *Object {
	if int(kind) >= numTypedKinds {
		kind = TypedUint8
	}
	ab := rt.NewArrayBuffer(buf)
	data := abOf(ab).data
	ta := &typedArray{kind: taKind(kind), buf: ab, ab: abOf(ab), fixedLen: len(data) / taInfos[kind].size}
	return rt.newTAObject(rt.typedArrayProtos[kind], ta)
}

// NewUint8Array is NewTypedArray(TypedUint8, buf).
func (rt *Runtime) NewUint8Array(buf []byte) *Object { return rt.NewTypedArray(TypedUint8, buf) }

// NewUint8ClampedArray is NewTypedArray(TypedUint8Clamped, buf) (canvas
// ImageData.data).
func (rt *Runtime) NewUint8ClampedArray(buf []byte) *Object {
	return rt.NewTypedArray(TypedUint8Clamped, buf)
}

// ArrayBufferBytes returns the live bytes of an ArrayBuffer or
// SharedArrayBuffer (see the aliasing rules above). ok is false if o is
// not one, or is detached.
func (o *Object) ArrayBufferBytes() ([]byte, bool) {
	ab := abOf(o)
	if ab == nil || ab.detached {
		return nil, false
	}
	ab.sync()
	return ab.data[:len(ab.data):len(ab.data)], true
}

// TypedArrayBytes returns the live bytes viewed by a typed array (offset
// and length applied) and its kind. ok is false if o is not a typed array,
// or its buffer is detached or the view is out of bounds.
func (o *Object) TypedArrayBytes() ([]byte, TypedArrayKind, bool) {
	ta := taOf(o)
	if ta == nil || ta.ab == nil || ta.ab.detached || ta.outOfBounds() {
		return nil, 0, false
	}
	end := ta.offset + ta.byteLength()
	return ta.ab.data[ta.offset:end:end], TypedArrayKind(ta.kind), true
}

// BufferSourceBytes returns the live bytes of an ArrayBuffer, a typed
// array or a DataView (WebIDL BufferSource / AllowSharedBufferSource).
func (o *Object) BufferSourceBytes() ([]byte, bool) {
	if o == nil {
		return nil, false
	}
	switch o.class {
	case classArrayBuffer:
		return o.ArrayBufferBytes()
	case classTypedArray:
		b, _, ok := o.TypedArrayBytes()
		return b, ok
	case classDataView:
		dv, _ := o.internal.(*dataView)
		if dv == nil || dv.ab == nil || dv.ab.detached {
			return nil, false
		}
		dv.ab.sync()
		n := dv.fixedLen
		if dv.tracking {
			n = len(dv.ab.data) - dv.offset
		}
		if dv.offset+n > len(dv.ab.data) || n < 0 {
			return nil, false
		}
		end := dv.offset + n
		return dv.ab.data[dv.offset:end:end], true
	}
	return nil, false
}

// DetachArrayBuffer detaches a (non-shared) ArrayBuffer and returns its
// former bytes, now owned by the caller (structured-clone transfer). Views
// on it become length 0; script sees buffer.detached === true.
func (o *Object) DetachArrayBuffer() ([]byte, bool) {
	ab := abOf(o)
	if ab == nil || ab.detached || ab.shared || ab.hostOwned {
		return nil, false
	}
	data := ab.data
	ab.data = nil
	ab.detached = true
	return data, true
}

// ViewedBuffer returns the ArrayBuffer (or SharedArrayBuffer) viewed by a
// typed array or DataView, nil for any other object.
func (o *Object) ViewedBuffer() *Object {
	if o == nil {
		return nil
	}
	switch in := o.internal.(type) {
	case *typedArray:
		if o.class == classTypedArray {
			return in.buf
		}
	case *dataView:
		if o.class == classDataView {
			return in.buf
		}
	}
	return nil
}

// AliasBinary creates, in rt, an object of the same kind as o (an
// ArrayBuffer, SharedArrayBuffer, typed array or DataView of another
// Runtime driven by the same goroutine: same-origin windows) that shares
// o's backing store: writes, resizes and detaching through either object
// are seen through both, and the alias passes rt's brand checks
// (ArrayBuffer.isView, typed array methods, WebIDL BufferSource
// arguments). For a typed array or DataView, buf is rt's alias of
// o.ViewedBuffer() (made by an earlier AliasBinary call): it is the
// alias's .buffer. The prototype is rt's intrinsic one for the kind. The
// bytes stay charged to o's Runtime. It returns nil if o is not binary,
// or buf is missing or does not share o's buffer.
func (rt *Runtime) AliasBinary(o, buf *Object) *Object {
	if o == nil {
		return nil
	}
	switch o.class {
	case classArrayBuffer:
		ab := abOf(o)
		if ab == nil {
			return nil
		}
		proto := rt.arrayBufferProto
		if ab.shared {
			proto = rt.sharedArrayBufferProto
		}
		rt.alloc(allocObject)
		return &Object{shape: rt.emptyShape, proto: proto, class: classArrayBuffer, internal: ab}
	case classTypedArray:
		ta := taOf(o)
		if ta == nil || abOf(buf) == nil || abOf(buf) != ta.ab {
			return nil
		}
		c := *ta
		c.buf = buf
		return rt.newTAObject(rt.typedArrayProtos[ta.kind], &c)
	case classDataView:
		dv, _ := o.internal.(*dataView)
		if dv == nil || abOf(buf) == nil || abOf(buf) != dv.ab {
			return nil
		}
		c := *dv
		c.buf = buf
		rt.alloc(allocObject)
		return &Object{shape: rt.emptyShape, proto: rt.dataViewProto, class: classDataView, internal: &c}
	}
	return nil
}
