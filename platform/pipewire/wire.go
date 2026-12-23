package pipewire

import (
	"errors"
	"fmt"
)

// Native protocol framing (version 3), from
// src/modules/module-protocol-native/connection.c (MIT): every message
// is a 16-byte header
//
//	uint32 id            object (proxy/resource) id
//	uint32 opcode<<24 | size (payload bytes, 24 bits)
//	uint32 seq
//	uint32 n_fds         file descriptors this message takes from the
//	                     stream's fd queue (sent with SCM_RIGHTS)
//
// followed by the payload: one Struct POD, optionally followed by a
// footer POD (ignored here). Fd PODs in the payload are indices into the
// message's fds.

const (
	headerSize = 16
	// maxMessage bounds one received payload (the format allows 16 MiB;
	// real messages are a few KiB, EnumFormat lists and registry props
	// the largest).
	maxMessage = 1 << 20
	// maxMsgFds bounds the fds one message may take; maxQueuedFds the
	// fds received but not yet claimed by a message.
	maxMsgFds    = 64
	maxQueuedFds = 256
)

var errProto = errors.New("pipewire: protocol error")

func protoErr(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errProto}, a...)...)
}

// message is one framed message.
type message struct {
	ID, Opcode, Seq uint32
	Payload         []byte
	Fds             []int // fds received with the message (-1 once taken)
}

// header encodes a message header.
func header(id, opcode uint32, size int, seq uint32, nfds int) []byte {
	b := make([]byte, 0, headerSize+size)
	b = le.AppendUint32(b, id)
	b = le.AppendUint32(b, opcode<<24|uint32(size)&0xffffff)
	b = le.AppendUint32(b, seq)
	b = le.AppendUint32(b, uint32(nfds))
	return b
}

// parseHeader decodes a header; size is the payload size.
func parseHeader(b []byte) (id, opcode uint32, size int, seq uint32, nfds int, err error) {
	if len(b) < headerSize {
		return 0, 0, 0, 0, 0, protoErr("short header")
	}
	id = le.Uint32(b)
	w := le.Uint32(b[4:])
	opcode, size = w>>24, int(w&0xffffff)
	seq = le.Uint32(b[8:])
	n := le.Uint32(b[12:])
	if size > maxMessage {
		return 0, 0, 0, 0, 0, protoErr("message of %d bytes", size)
	}
	if n > maxMsgFds {
		return 0, 0, 0, 0, 0, protoErr("message with %d fds", n)
	}
	return id, opcode, size, seq, int(n), nil
}

// framer splits a byte stream into messages and assigns queued fds to
// them. It is fed whatever recvmsg returned.
type framer struct {
	buf []byte
	fds []int
}

// addFds queues fds received from the socket. It fails (and the caller
// must drop the connection) when too many are pending.
func (f *framer) addFds(fds []int) error {
	f.fds = append(f.fds, fds...)
	if len(f.fds) > maxQueuedFds {
		return protoErr("%d unclaimed fds", len(f.fds))
	}
	return nil
}

// next returns the next complete message, or nil when more bytes are
// needed.
func (f *framer) next() (*message, error) {
	if len(f.buf) < headerSize {
		return nil, nil
	}
	id, op, size, seq, nfds, err := parseHeader(f.buf)
	if err != nil {
		return nil, err
	}
	if len(f.buf) < headerSize+size {
		return nil, nil
	}
	if nfds > len(f.fds) {
		return nil, protoErr("message claims %d fds, %d received", nfds, len(f.fds))
	}
	m := &message{ID: id, Opcode: op, Seq: seq}
	m.Payload = append([]byte(nil), f.buf[headerSize:headerSize+size]...)
	if nfds > 0 {
		m.Fds = append([]int(nil), f.fds[:nfds]...)
		f.fds = append(f.fds[:0], f.fds[nfds:]...)
	}
	f.buf = append(f.buf[:0], f.buf[headerSize+size:]...)
	return m, nil
}

// pending returns (and forgets) every queued fd, for closing.
func (f *framer) pending() []int {
	fds := f.fds
	f.fds = nil
	return fds
}

// args walks the fields of a message's Struct payload.
type args struct {
	f   Struct
	i   int
	msg *message
}

func parseArgs(m *message) (*args, error) {
	v, _, err := Decode(m.Payload)
	if err != nil {
		return nil, err
	}
	s, ok := v.(Struct)
	if !ok {
		return nil, protoErr("payload is not a struct")
	}
	return &args{f: s, msg: m}, nil
}

func (a *args) next() (any, error) {
	if a.i >= len(a.f) {
		return nil, protoErr("missing field %d", a.i)
	}
	v := a.f[a.i]
	a.i++
	return v, nil
}

func (a *args) more() bool { return a.i < len(a.f) }

func (a *args) int() (int32, error) {
	v, err := a.next()
	if err != nil {
		return 0, err
	}
	x, ok := v.(int32)
	if !ok {
		return 0, protoErr("field %d: want Int, got %T", a.i-1, v)
	}
	return x, nil
}

func (a *args) uint() (uint32, error) {
	x, err := a.int()
	return uint32(x), err
}

func (a *args) id() (uint32, error) {
	v, err := a.next()
	if err != nil {
		return 0, err
	}
	switch x := v.(type) {
	case ID:
		return uint32(x), nil
	case int32: // tolerated, as spa_pod_parser does for Id/Int
		return uint32(x), nil
	}
	return 0, protoErr("field %d: want Id, got %T", a.i-1, v)
}

func (a *args) long() (int64, error) {
	v, err := a.next()
	if err != nil {
		return 0, err
	}
	x, ok := v.(int64)
	if !ok {
		return 0, protoErr("field %d: want Long, got %T", a.i-1, v)
	}
	return x, nil
}

// str accepts a String or None (NULL).
func (a *args) str() (string, error) {
	v, err := a.next()
	if err != nil {
		return "", err
	}
	switch x := v.(type) {
	case string:
		return x, nil
	case nil:
		return "", nil
	}
	return "", protoErr("field %d: want String, got %T", a.i-1, v)
}

func (a *args) bool() (bool, error) {
	v, err := a.next()
	if err != nil {
		return false, err
	}
	x, ok := v.(bool)
	if !ok {
		return false, protoErr("field %d: want Bool, got %T", a.i-1, v)
	}
	return x, nil
}

// fd returns the message fd an Fd field refers to (-1 for a negative
// index) and marks it taken: the caller owns it.
func (a *args) fd() (int, error) {
	v, err := a.next()
	if err != nil {
		return -1, err
	}
	x, ok := v.(Fd)
	if !ok {
		return -1, protoErr("field %d: want Fd, got %T", a.i-1, v)
	}
	if x < 0 {
		return -1, nil
	}
	if a.msg == nil || int64(x) >= int64(len(a.msg.Fds)) || a.msg.Fds[x] < 0 {
		return -1, protoErr("fd index %d out of range", x)
	}
	fd := a.msg.Fds[x]
	a.msg.Fds[x] = -1
	return fd, nil
}

// object returns an Object field, or nil for a None field.
func (a *args) object() (*Object, error) {
	v, err := a.next()
	if err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case Object:
		return &x, nil
	case nil:
		return nil, nil
	}
	return nil, protoErr("field %d: want Object, got %T", a.i-1, v)
}

func (a *args) structure() (*args, error) {
	v, err := a.next()
	if err != nil {
		return nil, err
	}
	s, ok := v.(Struct)
	if !ok {
		return nil, protoErr("field %d: want Struct, got %T", a.i-1, v)
	}
	return &args{f: s, msg: a.msg}, nil
}

const maxDictItems = 1024

// dict reads n_items followed by key/value strings (the body of a dict
// Struct).
func (a *args) dict() (map[string]string, error) {
	n, err := a.int()
	if err != nil {
		return nil, err
	}
	if n < 0 || n > maxDictItems {
		return nil, protoErr("dict of %d items", n)
	}
	d := make(map[string]string, min(int(n), 64))
	for i := int32(0); i < n; i++ {
		k, err := a.str()
		if err != nil {
			return nil, err
		}
		v, err := a.str()
		if err != nil {
			return nil, err
		}
		d[k] = v
	}
	return d, nil
}

// dictStruct reads a dict wrapped in its own Struct.
func (a *args) dictStruct() (map[string]string, error) {
	s, err := a.structure()
	if err != nil {
		return nil, err
	}
	return s.dict()
}

// encodeDict appends the n_items/key/value fields of a sorted dict.
func encodeDict(kv [][2]string) Struct {
	s := Struct{int32(len(kv))}
	for _, p := range kv {
		s = append(s, p[0], p[1])
	}
	return s
}
