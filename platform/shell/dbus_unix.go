//go:build unix && !darwin

package shell

// A minimal D-Bus client: just enough of the wire protocol to call
// methods on the session bus and pass file descriptors. Everything
// received is parsed defensively: message sizes are capped, every length
// and alignment is checked, recursion and the number of decoded values
// are bounded, and every read happens under a socket deadline.

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Limits on what we accept from (and send to) the bus.
const (
	maxMsgSize    = 1 << 20 // whole message, header included
	maxSigLen     = 255     // D-Bus signature limit
	maxNesting    = 32      // array or struct nesting (spec limit)
	maxDepth      = 64      // total container nesting including variants
	maxValues     = 1 << 16 // decoded values per message
	maxFDsPerRead = 16      // fds accepted per read; the rest are closed
	maxLineLen    = 1024    // SASL line
	maxSkipped    = 4096    // unrelated messages skipped waiting for a reply
	maxAddrLen    = 4096    // $DBUS_SESSION_BUS_ADDRESS
	maxErrText    = 256     // error text kept from an ERROR reply
)

// Message types.
const (
	msgMethodCall   = 1
	msgMethodReturn = 2
	msgError        = 3
	msgSignal       = 4
)

// Header field codes.
const (
	fieldPath        = 1
	fieldInterface   = 2
	fieldMember      = 3
	fieldErrorName   = 4
	fieldReplySerial = 5
	fieldDestination = 6
	fieldSender      = 7
	fieldSignature   = 8
	fieldUnixFDs     = 9
)

// Go representations of D-Bus values. Decoding produces: byte (y), bool
// (b), int16 (n), uint16 (q), int32 (i), uint32 (u), int64 (x), uint64
// (t), float64 (d), unixFD (h), string (s), objectPath (o), signature (g),
// []byte (ay), []any (other arrays and structs), dictEntry ({..}) and
// variant (v). Encoding also accepts []string for "as" and
// map[string]variant for "a{sv}".
type (
	objectPath string
	signature  string
	unixFD     uint32 // index into the message's fd list
	variant    struct {
		sig string
		val any
	}
	dictEntry struct{ key, val any }
)

var (
	errBadSig    = errors.New("dbus: invalid signature")
	errTruncated = errors.New("dbus: truncated data")
	errTooBig    = errors.New("dbus: message too large")
	errNoFDs     = errors.New("dbus: bus does not support fd passing")
)

// busError is an ERROR reply.
type busError struct{ name, text string }

func (e *busError) Error() string {
	if e.text == "" {
		return "dbus: " + e.name
	}
	return "dbus: " + e.name + ": " + e.text
}

// --- signatures ----------------------------------------------------------

func isBasic(c byte) bool {
	return strings.IndexByte("ybnqiuxtdhsog", c) >= 0
}

// sigNext returns the index just past the single complete type starting
// at sig[i].
func sigNext(sig string, i, arrays, structs int) (int, error) {
	if i >= len(sig) {
		return 0, errBadSig
	}
	switch sig[i] {
	case 'y', 'b', 'n', 'q', 'i', 'u', 'x', 't', 'd', 'h', 's', 'o', 'g', 'v':
		return i + 1, nil
	case 'a':
		if arrays >= maxNesting {
			return 0, errBadSig
		}
		if i+1 < len(sig) && sig[i+1] == '{' {
			if structs >= maxNesting || i+2 >= len(sig) || !isBasic(sig[i+2]) {
				return 0, errBadSig
			}
			j, err := sigNext(sig, i+3, arrays+1, structs+1)
			if err != nil {
				return 0, err
			}
			if j >= len(sig) || sig[j] != '}' {
				return 0, errBadSig
			}
			return j + 1, nil
		}
		return sigNext(sig, i+1, arrays+1, structs)
	case '(':
		if structs >= maxNesting {
			return 0, errBadSig
		}
		j := i + 1
		if j < len(sig) && sig[j] == ')' {
			return 0, errBadSig // empty struct
		}
		for j < len(sig) && sig[j] != ')' {
			var err error
			if j, err = sigNext(sig, j, arrays, structs+1); err != nil {
				return 0, err
			}
		}
		if j >= len(sig) {
			return 0, errBadSig
		}
		return j + 1, nil
	}
	return 0, errBadSig
}

// validSignature checks a signature (a sequence of complete types).
func validSignature(sig string) error {
	if len(sig) > maxSigLen {
		return errBadSig
	}
	for i := 0; i < len(sig); {
		j, err := sigNext(sig, i, 0, 0)
		if err != nil {
			return err
		}
		i = j
	}
	return nil
}

// splitSignature splits a valid signature into its complete types.
func splitSignature(sig string) ([]string, error) {
	if err := validSignature(sig); err != nil {
		return nil, err
	}
	var out []string
	for i := 0; i < len(sig); {
		j, _ := sigNext(sig, i, 0, 0)
		out = append(out, sig[i:j])
		i = j
	}
	return out, nil
}

func alignOf(c byte) int {
	switch c {
	case 'n', 'q':
		return 2
	case 'b', 'i', 'u', 'h', 's', 'o', 'a':
		return 4
	case 'x', 't', 'd', '(', '{':
		return 8
	}
	return 1 // y, g, v
}

func validString(s string) bool {
	return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

func validObjectPath(p string) bool {
	if p == "/" {
		return true
	}
	if len(p) < 2 || p[0] != '/' || p[len(p)-1] == '/' {
		return false
	}
	prev := byte('/')
	for i := 1; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '/':
			if prev == '/' {
				return false
			}
		case c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9':
		default:
			return false
		}
		prev = c
	}
	return true
}

// --- encoding ------------------------------------------------------------

// encoder marshals little-endian D-Bus data. Offsets are relative to the
// start of the buffer, which must be the start of the message or of the
// (8-aligned) body.
type encoder struct{ b []byte }

func (e *encoder) pad(n int) {
	for len(e.b)%n != 0 {
		e.b = append(e.b, 0)
	}
}

func (e *encoder) u32(v uint32) {
	e.pad(4)
	e.b = binary.LittleEndian.AppendUint32(e.b, v)
}

func (e *encoder) str(s string) error {
	if !validString(s) || len(s) > maxMsgSize {
		return errors.New("dbus: invalid string")
	}
	e.u32(uint32(len(s)))
	e.b = append(e.b, s...)
	e.b = append(e.b, 0)
	return nil
}

func (e *encoder) sig(s string) error {
	if validSignature(s) != nil {
		return errBadSig
	}
	e.b = append(e.b, byte(len(s)))
	e.b = append(e.b, s...)
	e.b = append(e.b, 0)
	return nil
}

func typeErr(sig string, v any) error {
	return fmt.Errorf("dbus: cannot encode %T as %q", v, sig)
}

// encode marshals v as the single complete type sig (already validated).
func (e *encoder) encode(sig string, v any) error {
	if len(e.b) > maxMsgSize {
		return errTooBig
	}
	switch sig[0] {
	case 'y':
		x, ok := v.(byte)
		if !ok {
			return typeErr(sig, v)
		}
		e.b = append(e.b, x)
	case 'b':
		x, ok := v.(bool)
		if !ok {
			return typeErr(sig, v)
		}
		var u uint32
		if x {
			u = 1
		}
		e.u32(u)
	case 'n', 'q':
		var u uint16
		switch x := v.(type) {
		case int16:
			u = uint16(x)
		case uint16:
			u = x
		default:
			return typeErr(sig, v)
		}
		e.pad(2)
		e.b = binary.LittleEndian.AppendUint16(e.b, u)
	case 'i', 'u', 'h':
		var u uint32
		switch x := v.(type) {
		case int32:
			u = uint32(x)
		case uint32:
			u = x
		case unixFD:
			u = uint32(x)
		default:
			return typeErr(sig, v)
		}
		e.u32(u)
	case 'x', 't', 'd':
		var u uint64
		switch x := v.(type) {
		case int64:
			u = uint64(x)
		case uint64:
			u = x
		case float64:
			u = math.Float64bits(x)
		default:
			return typeErr(sig, v)
		}
		e.pad(8)
		e.b = binary.LittleEndian.AppendUint64(e.b, u)
	case 's':
		x, ok := v.(string)
		if !ok {
			return typeErr(sig, v)
		}
		return e.str(x)
	case 'o':
		x, ok := v.(objectPath)
		if !ok || !validObjectPath(string(x)) {
			return typeErr(sig, v)
		}
		return e.str(string(x))
	case 'g':
		x, ok := v.(signature)
		if !ok {
			return typeErr(sig, v)
		}
		return e.sig(string(x))
	case 'v':
		x, ok := v.(variant)
		if !ok {
			return typeErr(sig, v)
		}
		if _, err := sigNext(x.sig, 0, 0, 0); err != nil || len(x.sig) > maxSigLen {
			return errBadSig
		}
		if j, _ := sigNext(x.sig, 0, 0, 0); j != len(x.sig) {
			return errBadSig
		}
		if err := e.sig(x.sig); err != nil {
			return err
		}
		return e.encode(x.sig, x.val)
	case 'a':
		return e.array(sig, v)
	case '(':
		fields, ok := v.([]any)
		if !ok {
			return typeErr(sig, v)
		}
		e.pad(8)
		i := 1
		for _, f := range fields {
			if i >= len(sig)-1 {
				return typeErr(sig, v)
			}
			j, _ := sigNext(sig, i, 0, 0)
			if err := e.encode(sig[i:j], f); err != nil {
				return err
			}
			i = j
		}
		if i != len(sig)-1 {
			return typeErr(sig, v)
		}
	case '{':
		x, ok := v.(dictEntry)
		if !ok {
			return typeErr(sig, v)
		}
		e.pad(8)
		if err := e.encode(sig[1:2], x.key); err != nil {
			return err
		}
		return e.encode(sig[2:len(sig)-1], x.val)
	default:
		return errBadSig
	}
	return nil
}

func (e *encoder) array(sig string, v any) error {
	elem := sig[1:]
	e.pad(4)
	lenAt := len(e.b)
	e.b = append(e.b, 0, 0, 0, 0)
	e.pad(alignOf(elem[0]))
	start := len(e.b)
	switch x := v.(type) {
	case []byte:
		if elem != "y" {
			return typeErr(sig, v)
		}
		e.b = append(e.b, x...)
	case []string:
		if elem != "s" {
			return typeErr(sig, v)
		}
		for _, s := range x {
			if err := e.str(s); err != nil {
				return err
			}
		}
	case map[string]variant:
		if elem != "{sv}" {
			return typeErr(sig, v)
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := e.encode(elem, dictEntry{k, x[k]}); err != nil {
				return err
			}
		}
	case []any:
		for _, it := range x {
			if err := e.encode(elem, it); err != nil {
				return err
			}
		}
	default:
		return typeErr(sig, v)
	}
	n := len(e.b) - start
	if n > maxMsgSize {
		return errTooBig
	}
	binary.LittleEndian.PutUint32(e.b[lenAt:], uint32(n))
	return nil
}

// --- decoding ------------------------------------------------------------

type decoder struct {
	b      []byte
	off    int
	order  binary.ByteOrder
	values int
}

func (d *decoder) align(n int) error {
	p := (n - d.off%n) % n
	if p > len(d.b)-d.off {
		return errTruncated
	}
	for _, c := range d.b[d.off : d.off+p] {
		if c != 0 {
			return errors.New("dbus: non-zero padding")
		}
	}
	d.off += p
	return nil
}

func (d *decoder) take(n int) ([]byte, error) {
	if n < 0 || n > len(d.b)-d.off {
		return nil, errTruncated
	}
	b := d.b[d.off : d.off+n]
	d.off += n
	return b, nil
}

func (d *decoder) u32() (uint32, error) {
	if err := d.align(4); err != nil {
		return 0, err
	}
	b, err := d.take(4)
	if err != nil {
		return 0, err
	}
	return d.order.Uint32(b), nil
}

func (d *decoder) str() (string, error) {
	n, err := d.u32()
	if err != nil {
		return "", err
	}
	if n > uint32(len(d.b)-d.off) {
		return "", errTruncated
	}
	b, err := d.take(int(n) + 1)
	if err != nil {
		return "", err
	}
	if b[n] != 0 {
		return "", errors.New("dbus: string not NUL-terminated")
	}
	s := string(b[:n])
	if !validString(s) {
		return "", errors.New("dbus: invalid string")
	}
	return s, nil
}

func (d *decoder) sig() (string, error) {
	b, err := d.take(1)
	if err != nil {
		return "", err
	}
	n := int(b[0])
	b, err = d.take(n + 1)
	if err != nil {
		return "", err
	}
	if b[n] != 0 {
		return "", errBadSig
	}
	s := string(b[:n])
	if validSignature(s) != nil {
		return "", errBadSig
	}
	return s, nil
}

// decode unmarshals one value of the single complete type sig, which the
// caller has validated.
func (d *decoder) decode(sig string, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("dbus: nesting too deep")
	}
	if d.values++; d.values > maxValues {
		return nil, errors.New("dbus: too many values")
	}
	switch sig[0] {
	case 'y':
		b, err := d.take(1)
		if err != nil {
			return nil, err
		}
		return b[0], nil
	case 'b':
		u, err := d.u32()
		if err != nil {
			return nil, err
		}
		if u > 1 {
			return nil, errors.New("dbus: invalid boolean")
		}
		return u == 1, nil
	case 'n', 'q':
		if err := d.align(2); err != nil {
			return nil, err
		}
		b, err := d.take(2)
		if err != nil {
			return nil, err
		}
		u := d.order.Uint16(b)
		if sig[0] == 'n' {
			return int16(u), nil
		}
		return u, nil
	case 'i', 'u', 'h':
		u, err := d.u32()
		if err != nil {
			return nil, err
		}
		switch sig[0] {
		case 'i':
			return int32(u), nil
		case 'h':
			return unixFD(u), nil
		}
		return u, nil
	case 'x', 't', 'd':
		if err := d.align(8); err != nil {
			return nil, err
		}
		b, err := d.take(8)
		if err != nil {
			return nil, err
		}
		u := d.order.Uint64(b)
		switch sig[0] {
		case 'x':
			return int64(u), nil
		case 'd':
			return math.Float64frombits(u), nil
		}
		return u, nil
	case 's':
		return d.str()
	case 'o':
		s, err := d.str()
		if err != nil {
			return nil, err
		}
		if !validObjectPath(s) {
			return nil, errors.New("dbus: invalid object path")
		}
		return objectPath(s), nil
	case 'g':
		s, err := d.sig()
		if err != nil {
			return nil, err
		}
		return signature(s), nil
	case 'v':
		s, err := d.sig()
		if err != nil {
			return nil, err
		}
		if j, err := sigNext(s, 0, 0, 0); err != nil || j != len(s) {
			return nil, errBadSig
		}
		val, err := d.decode(s, depth+1)
		if err != nil {
			return nil, err
		}
		return variant{s, val}, nil
	case 'a':
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		elem := sig[1:]
		if err := d.align(alignOf(elem[0])); err != nil {
			return nil, err
		}
		if n > uint32(len(d.b)-d.off) {
			return nil, errTruncated
		}
		end := d.off + int(n)
		if elem == "y" {
			b, _ := d.take(int(n))
			return append([]byte{}, b...), nil
		}
		out := []any{}
		for d.off < end {
			v, err := d.decode(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		if d.off != end {
			return nil, errors.New("dbus: array length mismatch")
		}
		return out, nil
	case '(':
		if err := d.align(8); err != nil {
			return nil, err
		}
		out := []any{}
		for i := 1; i < len(sig)-1; {
			j, err := sigNext(sig, i, 0, 0)
			if err != nil {
				return nil, err
			}
			v, err := d.decode(sig[i:j], depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			i = j
		}
		return out, nil
	case '{':
		if err := d.align(8); err != nil {
			return nil, err
		}
		k, err := d.decode(sig[1:2], depth+1)
		if err != nil {
			return nil, err
		}
		v, err := d.decode(sig[2:len(sig)-1], depth+1)
		if err != nil {
			return nil, err
		}
		return dictEntry{k, v}, nil
	}
	return nil, errBadSig
}

// --- messages --------------------------------------------------------------

type message struct {
	typ, flags  byte
	serial      uint32
	path        objectPath
	iface       string
	member      string
	errName     string
	replySerial uint32
	dest        string
	sender      string
	sig         string
	nfds        uint32
	order       binary.ByteOrder
	body        []byte // starts 8-aligned in the message
}

// setBody encodes args according to sig into m.body.
func (m *message) setBody(sig string, args ...any) error {
	types, err := splitSignature(sig)
	if err != nil {
		return err
	}
	if len(types) != len(args) {
		return fmt.Errorf("dbus: %d arguments for signature %q", len(args), sig)
	}
	var e encoder
	for i, t := range types {
		if err := e.encode(t, args[i]); err != nil {
			return err
		}
	}
	m.sig, m.body, m.order = sig, e.b, binary.LittleEndian
	return nil
}

// args decodes the body according to the SIGNATURE header field.
func (m *message) args() ([]any, error) {
	types, err := splitSignature(m.sig)
	if err != nil {
		return nil, err
	}
	order := m.order
	if order == nil {
		order = binary.LittleEndian
	}
	d := decoder{b: m.body, order: order}
	out := make([]any, 0, len(types))
	for _, t := range types {
		v, err := d.decode(t, 0)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if d.off != len(d.b) {
		return nil, errors.New("dbus: trailing bytes in body")
	}
	return out, nil
}

// marshal returns the wire form of m (little-endian).
func (m *message) marshal() ([]byte, error) {
	var fields []any
	add := func(code byte, sig string, v any) {
		fields = append(fields, []any{code, variant{sig, v}})
	}
	if m.path != "" {
		add(fieldPath, "o", m.path)
	}
	if m.iface != "" {
		add(fieldInterface, "s", m.iface)
	}
	if m.member != "" {
		add(fieldMember, "s", m.member)
	}
	if m.errName != "" {
		add(fieldErrorName, "s", m.errName)
	}
	if m.replySerial != 0 {
		add(fieldReplySerial, "u", m.replySerial)
	}
	if m.dest != "" {
		add(fieldDestination, "s", m.dest)
	}
	if m.sender != "" {
		add(fieldSender, "s", m.sender)
	}
	if m.sig != "" {
		add(fieldSignature, "g", signature(m.sig))
	}
	if m.nfds != 0 {
		add(fieldUnixFDs, "u", m.nfds)
	}
	e := encoder{b: []byte{'l', m.typ, m.flags, 1}}
	e.u32(uint32(len(m.body)))
	e.u32(m.serial)
	if err := e.encode("a(yv)", fields); err != nil {
		return nil, err
	}
	e.pad(8)
	e.b = append(e.b, m.body...)
	if len(e.b) > maxMsgSize {
		return nil, errTooBig
	}
	return e.b, nil
}

// headerSize parses the 16-byte fixed header prefix and returns the
// total message size it announces.
func headerSize(h []byte) (int, error) {
	if len(h) < 16 {
		return 0, errTruncated
	}
	var order binary.ByteOrder
	switch h[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return 0, errors.New("dbus: bad endianness byte")
	}
	if h[3] != 1 {
		return 0, errors.New("dbus: unsupported protocol version")
	}
	body := uint64(order.Uint32(h[4:]))
	fields := uint64(order.Uint32(h[12:]))
	total := (16+fields+7)&^7 + body
	if body > maxMsgSize || fields > maxMsgSize || total > maxMsgSize {
		return 0, errTooBig
	}
	return int(total), nil
}

// parseMessage parses one complete message.
func parseMessage(raw []byte) (*message, error) {
	total, err := headerSize(raw)
	if err != nil {
		return nil, err
	}
	if total != len(raw) {
		return nil, errTruncated
	}
	m := &message{typ: raw[1], flags: raw[2]}
	if raw[0] == 'B' {
		m.order = binary.BigEndian
	} else {
		m.order = binary.LittleEndian
	}
	if m.typ == 0 {
		return nil, errors.New("dbus: invalid message type")
	}
	bodyLen := int(m.order.Uint32(raw[4:]))
	m.serial = m.order.Uint32(raw[8:])
	if m.serial == 0 {
		return nil, errors.New("dbus: zero serial")
	}
	fieldsEnd := 16 + int(m.order.Uint32(raw[12:]))
	d := decoder{b: raw[:fieldsEnd], off: 12, order: m.order}
	v, err := d.decode("a(yv)", 0)
	if err != nil {
		return nil, err
	}
	if d.off != fieldsEnd {
		return nil, errors.New("dbus: header length mismatch")
	}
	d = decoder{b: raw[:len(raw)-bodyLen], off: fieldsEnd, order: m.order}
	if err := d.align(8); err != nil || d.off != len(d.b) {
		return nil, errors.New("dbus: bad header padding")
	}
	m.body = raw[len(raw)-bodyLen:]
	for _, f := range v.([]any) {
		st := f.([]any)
		code, val := st[0].(byte), st[1].(variant)
		var ok bool
		switch code {
		case fieldPath:
			m.path, ok = val.val.(objectPath)
		case fieldInterface:
			m.iface, ok = val.val.(string)
		case fieldMember:
			m.member, ok = val.val.(string)
		case fieldErrorName:
			m.errName, ok = val.val.(string)
		case fieldReplySerial:
			m.replySerial, ok = val.val.(uint32)
		case fieldDestination:
			m.dest, ok = val.val.(string)
		case fieldSender:
			m.sender, ok = val.val.(string)
		case fieldSignature:
			var s signature
			s, ok = val.val.(signature)
			m.sig = string(s)
		case fieldUnixFDs:
			m.nfds, ok = val.val.(uint32)
		default:
			ok = true // unknown fields are ignored
		}
		if !ok {
			return nil, fmt.Errorf("dbus: header field %d has type %q", code, val.sig)
		}
	}
	if m.sig == "" && bodyLen != 0 {
		return nil, errors.New("dbus: body without signature")
	}
	switch m.typ {
	case msgMethodReturn:
		ok := m.replySerial != 0
		if !ok {
			return nil, errors.New("dbus: reply without serial")
		}
	case msgError:
		if m.replySerial == 0 || m.errName == "" {
			return nil, errors.New("dbus: malformed error")
		}
	case msgSignal:
		if m.path == "" || m.iface == "" || m.member == "" {
			return nil, errors.New("dbus: malformed signal")
		}
	case msgMethodCall:
		if m.path == "" || m.member == "" {
			return nil, errors.New("dbus: malformed call")
		}
	}
	return m, nil
}

// --- transport -------------------------------------------------------------

// wireReader buffers a unix stream socket, collecting passed fds.
type wireReader struct {
	c    *net.UnixConn
	data []byte
	fds  []int
}

func (r *wireReader) fill() error {
	var buf [4096]byte
	oob := make([]byte, syscall.CmsgSpace(maxFDsPerRead*4))
	n, oobn, _, _, err := r.c.ReadMsgUnix(buf[:], oob)
	n = max(0, min(n, len(buf))) // n can be -1 on error
	if oobn > 0 && oobn <= len(oob) {
		r.takeFDs(oob[:oobn])
	}
	r.data = append(r.data, buf[:n]...)
	if n == 0 && err == nil {
		err = io.EOF
	}
	if n > 0 {
		return nil
	}
	return err
}

func (r *wireReader) takeFDs(oob []byte) {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return
	}
	for i := range msgs {
		fds, err := syscall.ParseUnixRights(&msgs[i])
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if len(r.fds) < maxFDsPerRead {
				r.fds = append(r.fds, fd)
			} else {
				syscall.Close(fd)
			}
		}
	}
}

// closeFDs closes every fd received so far.
func (r *wireReader) closeFDs() {
	for _, fd := range r.fds {
		syscall.Close(fd)
	}
	r.fds = r.fds[:0]
}

// ensure buffers at least n bytes without consuming them.
func (r *wireReader) ensure(n int) error {
	for len(r.data) < n {
		if err := r.fill(); err != nil {
			return err
		}
	}
	return nil
}

func (r *wireReader) consume(n int) []byte {
	out := append([]byte(nil), r.data[:n]...)
	r.data = append(r.data[:0], r.data[n:]...)
	return out
}

// readLine reads one SASL line, without its CR LF.
func (r *wireReader) readLine() (string, error) {
	for {
		if i := strings.IndexByte(string(r.data), '\n'); i >= 0 {
			line := r.consume(i + 1)
			if i == 0 || line[i-1] != '\r' {
				return "", errors.New("dbus: malformed auth line")
			}
			return string(line[:i-1]), nil
		}
		if len(r.data) > maxLineLen {
			return "", errors.New("dbus: auth line too long")
		}
		if err := r.fill(); err != nil {
			return "", err
		}
	}
}

// readMessage reads one message. A deadline expiring mid-message leaves
// the partial data buffered, so the next call can resume.
func (r *wireReader) readMessage() (*message, error) {
	if err := r.ensure(16); err != nil {
		return nil, err
	}
	total, err := headerSize(r.data[:16])
	if err != nil {
		return nil, err
	}
	if err := r.ensure(total); err != nil {
		return nil, err
	}
	return parseMessage(r.consume(total))
}

// writeAll writes b, attaching fds to the first chunk.
func writeAll(c *net.UnixConn, b []byte, fds []int) error {
	if len(fds) > 0 {
		n, _, err := c.WriteMsgUnix(b, syscall.UnixRights(fds...), nil)
		if err != nil {
			return err
		}
		b = b[n:]
	}
	for len(b) > 0 {
		n, err := c.Write(b)
		if err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// --- bus addresses -----------------------------------------------------------

// sessionBusSockets returns the socket names to try for the session bus,
// in order: those of $DBUS_SESSION_BUS_ADDRESS, else $XDG_RUNTIME_DIR/bus.
func sessionBusSockets() ([]string, error) {
	if a := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); a != "" {
		return parseBusAddress(a)
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" && d[0] == '/' {
		return []string{strings.TrimRight(d, "/") + "/bus"}, nil
	}
	return nil, errors.New("dbus: no session bus address")
}

// parseBusAddress parses a D-Bus address list and returns the unix socket
// names it contains (abstract names prefixed with '@', Linux only). Other
// transports (tcp, autolaunch, unixexec...) are skipped.
func parseBusAddress(s string) ([]string, error) {
	if len(s) > maxAddrLen {
		return nil, errors.New("dbus: bus address too long")
	}
	var out []string
	for _, entry := range strings.Split(s, ";") {
		transport, params, ok := strings.Cut(entry, ":")
		if !ok || transport != "unix" {
			continue
		}
		kv := map[string]string{}
		bad := false
		for _, p := range strings.Split(params, ",") {
			if p == "" {
				continue
			}
			k, v, ok := strings.Cut(p, "=")
			if !ok {
				bad = true
				break
			}
			if v, ok = unescapeAddr(v); !ok {
				bad = true
				break
			}
			kv[k] = v
		}
		if bad {
			continue
		}
		if p := kv["path"]; p != "" {
			out = append(out, p)
		} else if a := kv["abstract"]; a != "" && (runtime.GOOS == "linux" || runtime.GOOS == "android") {
			out = append(out, "@"+a)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("dbus: no usable unix transport in bus address")
	}
	return out, nil
}

// unescapeAddr decodes the %XX escapes of an address value.
func unescapeAddr(v string) (string, bool) {
	if !strings.Contains(v, "%") {
		return v, strings.IndexByte(v, 0) < 0
	}
	b := make([]byte, 0, len(v))
	for i := 0; i < len(v); i++ {
		if v[i] != '%' {
			b = append(b, v[i])
			continue
		}
		if i+2 >= len(v) {
			return "", false
		}
		x, err := hex.DecodeString(v[i+1 : i+3])
		if err != nil {
			return "", false
		}
		b = append(b, x[0])
		i += 2
	}
	if strings.IndexByte(string(b), 0) >= 0 {
		return "", false
	}
	return string(b), true
}

// --- connection --------------------------------------------------------------

type busConn struct {
	c      *net.UnixConn
	r      wireReader
	serial uint32
	fdOK   bool   // NEGOTIATE_UNIX_FD agreed
	name   string // unique name from Hello
}

// dialSessionBus connects and authenticates to the session bus; every
// operation on the returned connection is bounded by deadline.
func dialSessionBus(deadline time.Time) (*busConn, error) {
	socks, err := sessionBusSockets()
	if err != nil {
		return nil, err
	}
	var firstErr error
	for _, s := range socks {
		b, err := dialBus(s, deadline)
		if err == nil {
			return b, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, firstErr
}

func dialBus(sock string, deadline time.Time) (*busConn, error) {
	d := net.Dialer{Deadline: deadline}
	c, err := d.Dial("unix", sock)
	if err != nil {
		return nil, fmt.Errorf("dbus: %w", err)
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, errors.New("dbus: not a unix socket")
	}
	if err := uc.SetDeadline(deadline); err != nil {
		uc.Close()
		return nil, err
	}
	b := &busConn{c: uc}
	b.r.c = uc
	if err := b.auth(); err != nil {
		b.Close()
		return nil, err
	}
	reply, err := b.call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "Hello", "", nil, nil)
	if err != nil {
		b.Close()
		return nil, err
	}
	if args, err := reply.args(); err == nil && len(args) == 1 {
		b.name, _ = args[0].(string)
	}
	return b, nil
}

func (b *busConn) Close() error {
	b.r.closeFDs()
	return b.c.Close()
}

// auth runs the SASL EXTERNAL exchange and negotiates fd passing.
func (b *busConn) auth() error {
	uid := strconv.Itoa(os.Getuid())
	if _, err := b.c.Write([]byte("\x00AUTH EXTERNAL " + hex.EncodeToString([]byte(uid)) + "\r\n")); err != nil {
		return fmt.Errorf("dbus: %w", err)
	}
	line, err := b.r.readLine()
	if err != nil {
		return fmt.Errorf("dbus: auth: %w", err)
	}
	if line == "DATA" || strings.HasPrefix(line, "DATA ") {
		if _, err := b.c.Write([]byte("DATA\r\n")); err != nil {
			return fmt.Errorf("dbus: %w", err)
		}
		if line, err = b.r.readLine(); err != nil {
			return fmt.Errorf("dbus: auth: %w", err)
		}
	}
	if !strings.HasPrefix(line, "OK ") {
		return fmt.Errorf("dbus: authentication failed: %q", truncate(line, 64))
	}
	if _, err := b.c.Write([]byte("NEGOTIATE_UNIX_FD\r\n")); err != nil {
		return fmt.Errorf("dbus: %w", err)
	}
	if line, err = b.r.readLine(); err != nil {
		return fmt.Errorf("dbus: auth: %w", err)
	}
	b.fdOK = line == "AGREE_UNIX_FD"
	if _, err := b.c.Write([]byte("BEGIN\r\n")); err != nil {
		return fmt.Errorf("dbus: %w", err)
	}
	return nil
}

// call sends a method call and waits for its reply. An ERROR reply is
// returned as a *busError.
func (b *busConn) call(dest string, path objectPath, iface, member, sig string, args []any, fds []int) (*message, error) {
	if len(fds) > 0 && !b.fdOK {
		return nil, errNoFDs
	}
	b.serial++
	m := &message{typ: msgMethodCall, serial: b.serial, dest: dest, path: path, iface: iface, member: member, nfds: uint32(len(fds))}
	if err := m.setBody(sig, args...); err != nil {
		return nil, err
	}
	raw, err := m.marshal()
	if err != nil {
		return nil, err
	}
	if err := writeAll(b.c, raw, fds); err != nil {
		return nil, fmt.Errorf("dbus: %w", err)
	}
	for i := 0; i < maxSkipped; i++ {
		r, err := b.r.readMessage()
		b.r.closeFDs()
		if err != nil {
			return nil, err
		}
		if r.replySerial != m.serial || (r.typ != msgMethodReturn && r.typ != msgError) {
			continue
		}
		if (dest == "org.freedesktop.DBus" || strings.HasPrefix(dest, ":")) && r.sender != dest {
			continue
		}
		if r.typ == msgError {
			e := &busError{name: truncate(r.errName, maxErrText)}
			if a, err := r.args(); err == nil && len(a) > 0 {
				if s, ok := a[0].(string); ok {
					e.text = truncate(s, maxErrText)
				}
			}
			return nil, e
		}
		return r, nil
	}
	return nil, errors.New("dbus: no reply")
}

// nextSignal reads messages until a signal for path/iface/member arrives
// from sender (when non-empty).
func (b *busConn) nextSignal(path objectPath, iface, member, sender string) (*message, error) {
	for i := 0; i < maxSkipped; i++ {
		r, err := b.r.readMessage()
		b.r.closeFDs()
		if err != nil {
			return nil, err
		}
		if r.typ == msgSignal && r.path == path && r.iface == iface && r.member == member &&
			(sender == "" || r.sender == sender) {
			return r, nil
		}
	}
	return nil, errors.New("dbus: signal not received")
}

// truncate cuts s to at most n bytes on a UTF-8 boundary and drops
// control characters.
func truncate(s string, n int) string {
	return sanitizeURL(s, n)
}
