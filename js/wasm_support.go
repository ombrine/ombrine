package js

// Small exported hooks for the WebAssembly JS API bindings (webapi/wasm*.go):
// interrupt polling from long-running host code, BigInt conversion, and
// host-owned ArrayBuffers (WebAssembly.Memory.prototype.buffer).

import "math/big"

// CheckInterrupt returns the pending interrupt of the runtime (Interrupt,
// the time limit, a memory limit check) as an error, or nil. Host code
// that runs for a long time without calling back into script (a
// WebAssembly loop) polls it and returns the error unchanged; it is an
// *InterruptedError for a real interrupt, which script cannot catch.
func (rt *Runtime) CheckInterrupt() error {
	if rt.interruptFlag.Load() == 0 {
		return nil
	}
	return rt.checkInterrupt()
}

// BigInt returns a BigInt value holding b (nil is 0n). The runtime keeps
// the pointer: the caller must not modify b afterwards.
func BigInt(b *big.Int) Value {
	if b == nil {
		b = new(big.Int)
	}
	return bigVal(b)
}

// BigInt returns the value of a BigInt (nil for other kinds). The result
// must not be modified.
func (v Value) BigInt() *big.Int {
	if v.kind != KindBigInt {
		return nil
	}
	return v.big()
}

// ToBigInt implements ToBigInt (it may run script: valueOf/toString). The
// result must not be modified.
func (rt *Runtime) ToBigInt(v Value) (*big.Int, error) {
	if v.kind == KindBigInt {
		return v.big(), nil
	}
	var b *big.Int
	err := rt.guardErr(func() error {
		var err error
		b, err = rt.toBigInt(v)
		return err
	})
	return b, err
}

// NewHostArrayBuffer creates a fixed-length ArrayBuffer over data that
// the host keeps owning (a WebAssembly memory): it is not charged to the
// runtime's memory budget (the host accounts for it) and script cannot
// detach it: transfer() and transferToFixedLength() throw a TypeError and
// DetachArrayBuffer reports false (structured-clone transfer must refuse
// it, see IsHostArrayBuffer). Only ForceDetachArrayBuffer detaches it.
func (rt *Runtime) NewHostArrayBuffer(data []byte) *Object {
	if data == nil {
		data = []byte{}
	}
	if len(data) > abMaxBytes {
		data = data[:abMaxBytes]
	}
	data = data[:len(data):len(data)]
	ab := &arrayBuffer{data: data, maxLen: len(data), hostOwned: true}
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: rt.arrayBufferProto, class: classArrayBuffer, internal: ab}
}

// IsHostArrayBuffer reports whether o is an ArrayBuffer made by
// NewHostArrayBuffer (not detachable by script).
func (o *Object) IsHostArrayBuffer() bool {
	ab := abOf(o)
	return ab != nil && ab.hostOwned
}

// ForceDetachArrayBuffer detaches an ArrayBuffer, host-owned or not
// (WebAssembly.Memory refreshing its buffer after a grow). The bytes are
// dropped from the buffer, not freed: the host still owns them.
func (o *Object) ForceDetachArrayBuffer() {
	ab := abOf(o)
	if ab == nil || ab.shared {
		return
	}
	ab.data = nil
	ab.detached = true
}

// NewHostResizableArrayBuffer is NewHostArrayBuffer for a resizable
// buffer (WebAssembly.Memory.prototype.toResizableBuffer): resize(n) on it
// calls the host's resize after the generic checks (n <= maxLen); the host
// grows its memory, updates the buffer with SetHostArrayBufferData and
// returns nil, or returns the error to throw.
func (rt *Runtime) NewHostResizableArrayBuffer(data []byte, maxLen int, resize func(n int) error) *Object {
	if resize == nil {
		return nil
	}
	o := rt.NewHostArrayBuffer(data)
	ab := abOf(o)
	if maxLen > abMaxBytes {
		maxLen = abMaxBytes
	}
	if maxLen < len(ab.data) {
		maxLen = len(ab.data)
	}
	ab.maxLen, ab.resizable, ab.hostResize = maxLen, true, resize
	return o
}

// SetHostArrayBufferData replaces the bytes of a (not detached) host-owned
// ArrayBuffer: its host memory moved or grew in place. Views see the new
// bytes; a fixed-length buffer's length must not change (detach it
// instead).
func (o *Object) SetHostArrayBufferData(data []byte) {
	ab := abOf(o)
	if ab == nil || !ab.hostOwned || ab.detached {
		return
	}
	if len(data) > abMaxBytes {
		data = data[:abMaxBytes]
	}
	ab.data = data[:len(data):len(data)]
}
