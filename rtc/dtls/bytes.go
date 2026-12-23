package dtls

// reader is a bounds-checked cursor over untrusted bytes. Every method
// returns false instead of reading past the end; a failed read leaves the
// reader exhausted so later reads fail too.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) fail() bool {
	r.b = nil
	r.bad = true
	return false
}

func (r *reader) empty() bool { return len(r.b) == 0 }

func (r *reader) u8(v *uint8) bool {
	if len(r.b) < 1 {
		return r.fail()
	}
	*v = r.b[0]
	r.b = r.b[1:]
	return true
}

func (r *reader) u16(v *uint16) bool {
	if len(r.b) < 2 {
		return r.fail()
	}
	*v = uint16(r.b[0])<<8 | uint16(r.b[1])
	r.b = r.b[2:]
	return true
}

func (r *reader) u24(v *uint32) bool {
	if len(r.b) < 3 {
		return r.fail()
	}
	*v = uint32(r.b[0])<<16 | uint32(r.b[1])<<8 | uint32(r.b[2])
	r.b = r.b[3:]
	return true
}

func (r *reader) u48(v *uint64) bool {
	if len(r.b) < 6 {
		return r.fail()
	}
	var x uint64
	for i := 0; i < 6; i++ {
		x = x<<8 | uint64(r.b[i])
	}
	*v = x
	r.b = r.b[6:]
	return true
}

func (r *reader) bytes(n int, v *[]byte) bool {
	if n < 0 || len(r.b) < n {
		return r.fail()
	}
	*v = r.b[:n:n]
	r.b = r.b[n:]
	return true
}

// vec8, vec16 and vec24 read a length-prefixed vector.
func (r *reader) vec8(v *[]byte) bool {
	var n uint8
	return r.u8(&n) && r.bytes(int(n), v)
}

func (r *reader) vec16(v *[]byte) bool {
	var n uint16
	return r.u16(&n) && r.bytes(int(n), v)
}

func (r *reader) vec24(v *[]byte) bool {
	var n uint32
	return r.u24(&n) && r.bytes(int(n), v)
}

// Appenders.

func app8(b []byte, v uint8) []byte   { return append(b, v) }
func app16(b []byte, v uint16) []byte { return append(b, byte(v>>8), byte(v)) }
func app24(b []byte, v uint32) []byte { return append(b, byte(v>>16), byte(v>>8), byte(v)) }
func app48(b []byte, v uint64) []byte {
	return append(b, byte(v>>40), byte(v>>32), byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func appVec8(b, v []byte) []byte  { return append(app8(b, uint8(len(v))), v...) }
func appVec16(b, v []byte) []byte { return append(app16(b, uint16(len(v))), v...) }
func appVec24(b, v []byte) []byte { return append(app24(b, uint32(len(v))), v...) }

// patch16 writes the length of b[at+2:] into b[at:at+2]; used to fill
// placeholder length fields after appending a vector.
func patch16(b []byte, at int) {
	n := len(b) - at - 2
	b[at], b[at+1] = byte(n>>8), byte(n)
}
