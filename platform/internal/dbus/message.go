package dbus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// MsgType is the type of a message.
type MsgType byte

const (
	TypeMethodCall   MsgType = 1
	TypeMethodReturn MsgType = 2
	TypeError        MsgType = 3
	TypeSignal       MsgType = 4
)

// Message flags.
const (
	FlagNoReplyExpected               byte = 0x1
	FlagNoAutoStart                   byte = 0x2
	FlagAllowInteractiveAuthorization byte = 0x4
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

// Message is a decoded (or to-be-sent) D-Bus message.
type Message struct {
	Type        MsgType
	Flags       byte
	Serial      uint32
	Path        ObjectPath
	Interface   string
	Member      string
	ErrorName   string
	ReplySerial uint32
	Destination string
	Sender      string
	Signature   Signature
	Body        []any
}

// MaxProtocolMessageSize is the largest message the D-Bus specification
// allows (128 MiB). A larger length prefix is a framing error.
const MaxProtocolMessageSize = 128 << 20

// Error is a D-Bus error reply (or an error to return from a method
// handler).
type Error struct {
	Name string
	Body []any // usually one string: the message
}

func (e *Error) Error() string {
	if len(e.Body) > 0 {
		if s, ok := e.Body[0].(string); ok {
			return e.Name + ": " + s
		}
	}
	return e.Name
}

// NewError returns an *Error with a human-readable message.
func NewError(name, msg string) *Error { return &Error{Name: name, Body: []any{msg}} }

// Standard error names.
const (
	ErrNameFailed         = "org.freedesktop.DBus.Error.Failed"
	ErrNameUnknownMethod  = "org.freedesktop.DBus.Error.UnknownMethod"
	ErrNameUnknownObject  = "org.freedesktop.DBus.Error.UnknownObject"
	ErrNameUnknownIface   = "org.freedesktop.DBus.Error.UnknownInterface"
	ErrNameInvalidArgs    = "org.freedesktop.DBus.Error.InvalidArgs"
	ErrNameLimitsExceeded = "org.freedesktop.DBus.Error.LimitsExceeded"
	ErrNameNoReply        = "org.freedesktop.DBus.Error.NoReply"
)

// validate checks that the required header fields of m's type are present
// and well-formed.
func (m *Message) validate() error {
	switch m.Type {
	case TypeMethodCall:
		if m.Path == "" || m.Member == "" {
			return errors.New("dbus: method call without path or member")
		}
	case TypeSignal:
		if m.Path == "" || m.Member == "" || m.Interface == "" {
			return errors.New("dbus: signal without path, interface or member")
		}
	case TypeError:
		if m.ErrorName == "" || m.ReplySerial == 0 {
			return errors.New("dbus: error without name or reply serial")
		}
	case TypeMethodReturn:
		if m.ReplySerial == 0 {
			return errors.New("dbus: method return without reply serial")
		}
	default:
		return fmt.Errorf("dbus: unknown message type %d", m.Type)
	}
	if m.Path != "" && !validObjectPath(string(m.Path)) {
		return fmt.Errorf("dbus: invalid object path %q", m.Path)
	}
	if m.Interface != "" && !validInterfaceName(m.Interface) {
		return fmt.Errorf("dbus: invalid interface name %q", m.Interface)
	}
	if m.Member != "" && !validMemberName(m.Member) {
		return fmt.Errorf("dbus: invalid member name %q", m.Member)
	}
	if m.ErrorName != "" && !validInterfaceName(m.ErrorName) {
		return fmt.Errorf("dbus: invalid error name %q", m.ErrorName)
	}
	if m.Destination != "" && !validBusName(m.Destination) {
		return fmt.Errorf("dbus: invalid destination %q", m.Destination)
	}
	if m.Sender != "" && !validBusName(m.Sender) {
		return fmt.Errorf("dbus: invalid sender %q", m.Sender)
	}
	return nil
}

// marshal encodes m (little-endian) with the given serial.
func (m *Message) marshal(serial uint32) ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	var body encoder
	if err := body.encodeAll(string(m.Signature), m.Body); err != nil {
		return nil, err
	}
	var fields []any
	add := func(code byte, sig Signature, v any) {
		fields = append(fields, Struct{code, Variant{Sig: sig, Value: v}})
	}
	if m.Path != "" {
		add(fieldPath, "o", m.Path)
	}
	if m.Interface != "" {
		add(fieldInterface, "s", m.Interface)
	}
	if m.Member != "" {
		add(fieldMember, "s", m.Member)
	}
	if m.ErrorName != "" {
		add(fieldErrorName, "s", m.ErrorName)
	}
	if m.ReplySerial != 0 {
		add(fieldReplySerial, "u", m.ReplySerial)
	}
	if m.Destination != "" {
		add(fieldDestination, "s", m.Destination)
	}
	if m.Sender != "" {
		add(fieldSender, "s", m.Sender)
	}
	if m.Signature != "" {
		add(fieldSignature, "g", m.Signature)
	}
	h := encoder{buf: make([]byte, 0, 128+len(body.buf))}
	h.buf = append(h.buf, 'l', byte(m.Type), m.Flags, 1)
	h.buf = binary.LittleEndian.AppendUint32(h.buf, uint32(len(body.buf)))
	h.buf = binary.LittleEndian.AppendUint32(h.buf, serial)
	if err := h.encode("a(yv)", fields); err != nil {
		return nil, err
	}
	h.pad(8)
	out := append(h.buf, body.buf...)
	if len(out) > DefaultMaxMessageSize*32 {
		return nil, errors.New("dbus: message too large")
	}
	return out, nil
}

// readMessage reads and decodes one message from r. A message larger
// than maxSize (but within the protocol's 128 MiB) is skipped without
// being buffered: readMessage then returns its header when that fits in
// maxSize (nil otherwise) and an *OversizeError, and the stream stays in
// sync. A length prefix beyond the protocol limit, or an I/O error, leaves
// the stream out of sync and the caller must close it. A message that is
// well-framed but invalid returns an *invalidError after consuming it, so
// the caller may skip it.
func readMessage(r io.Reader, maxSize int) (*Message, int, error) {
	var fixed [16]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return nil, 0, err
	}
	var order binary.ByteOrder
	switch fixed[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return nil, 0, errors.New("dbus: bad endianness byte")
	}
	if fixed[3] != 1 {
		return nil, 0, errors.New("dbus: unsupported protocol version")
	}
	bodyLen := uint64(order.Uint32(fixed[4:]))
	fieldsLen := uint64(order.Uint32(fixed[12:]))
	hdrLen := 16 + fieldsLen
	hdrLen = (hdrLen + 7) &^ 7
	total := hdrLen + bodyLen
	if total > MaxProtocolMessageSize {
		return nil, 0, fmt.Errorf("dbus: message of %d bytes exceeds the protocol limit", total)
	}
	if total > uint64(maxSize) {
		// Skip it, keeping the stream in sync: read the header if it is
		// small enough (so a call can be answered), discard the rest.
		var hdr *Message
		rest := total - 16
		if hdrLen <= uint64(maxSize) {
			buf := make([]byte, hdrLen)
			copy(buf, fixed[:])
			if _, err := io.ReadFull(r, buf[16:]); err != nil {
				return nil, 0, err
			}
			rest = bodyLen
			if m, err := decodeHeader(buf, order, int(hdrLen)); err == nil {
				hdr = m
			}
		}
		if n, err := io.CopyN(io.Discard, r, int64(rest)); err != nil || uint64(n) != rest {
			if err == nil || err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, 0, err
		}
		return hdr, int(total), &OversizeError{Size: int64(total), Limit: maxSize}
	}
	buf := make([]byte, total)
	copy(buf, fixed[:])
	if _, err := io.ReadFull(r, buf[16:]); err != nil {
		return nil, 0, err
	}
	m, err := decodeMessage(buf, order, int(hdrLen))
	if err != nil {
		return nil, int(total), &invalidError{err}
	}
	return m, int(total), nil
}

// OversizeError reports a message larger than the connection's limit that
// was skipped; the stream is still in sync.
type OversizeError struct {
	Size  int64
	Limit int
}

func (e *OversizeError) Error() string {
	return fmt.Sprintf("dbus: message of %d bytes exceeds the limit of %d", e.Size, e.Limit)
}

// invalidError marks a well-framed message whose content is invalid; the
// stream is still in sync.
type invalidError struct{ err error }

func (e *invalidError) Error() string { return e.err.Error() }
func (e *invalidError) Unwrap() error { return e.err }

func decodeMessage(buf []byte, order binary.ByteOrder, hdrLen int) (m *Message, err error) {
	m, err = decodeHeader(buf, order, hdrLen)
	if err != nil {
		return nil, err
	}
	body, err := unmarshal(m.Signature, buf[hdrLen:], order)
	if err != nil {
		return nil, err
	}
	m.Body = body
	return m, nil
}

// decodeHeader decodes and validates the fixed header and the header
// fields of buf (buf[:hdrLen]); the body is not looked at.
func decodeHeader(buf []byte, order binary.ByteOrder, hdrLen int) (m *Message, err error) {
	defer func() {
		if r := recover(); r != nil {
			m, err = nil, fmt.Errorf("dbus: decode panic: %v", r)
		}
	}()
	m = &Message{
		Type:   MsgType(buf[1]),
		Flags:  buf[2],
		Serial: order.Uint32(buf[8:]),
	}
	if m.Serial == 0 {
		return nil, errors.New("dbus: zero serial")
	}
	d := decoder{buf: buf[:hdrLen], off: 12, order: order}
	fv, err := d.decode("a(yv)")
	if err != nil {
		return nil, err
	}
	var unixFDs uint32
	for _, f := range fv.([]any) {
		s := f.(Struct)
		code := s[0].(byte)
		v := s[1].(Variant)
		want := fieldSig(code)
		if want == "" {
			continue // unknown fields must be ignored
		}
		if v.Sig != want {
			return nil, fmt.Errorf("dbus: header field %d has type %q", code, v.Sig)
		}
		switch code {
		case fieldPath:
			m.Path = v.Value.(ObjectPath)
		case fieldInterface:
			m.Interface = v.Value.(string)
		case fieldMember:
			m.Member = v.Value.(string)
		case fieldErrorName:
			m.ErrorName = v.Value.(string)
		case fieldReplySerial:
			m.ReplySerial = v.Value.(uint32)
		case fieldDestination:
			m.Destination = v.Value.(string)
		case fieldSender:
			m.Sender = v.Value.(string)
		case fieldSignature:
			m.Signature = v.Value.(Signature)
		case fieldUnixFDs:
			unixFDs = v.Value.(uint32)
		}
	}
	if unixFDs != 0 {
		return nil, errors.New("dbus: message carries file descriptors (not negotiated)")
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return m, nil
}

// fieldSig returns the type of header field code ("" for unknown fields).
func fieldSig(code byte) Signature {
	switch code {
	case fieldPath:
		return "o"
	case fieldInterface, fieldMember, fieldErrorName, fieldDestination, fieldSender:
		return "s"
	case fieldReplySerial, fieldUnixFDs:
		return "u"
	case fieldSignature:
		return "g"
	}
	return ""
}

// EncodeMessage encodes m (little-endian) with the given serial: for
// test servers and raw transports.
func EncodeMessage(m *Message, serial uint32) ([]byte, error) { return m.marshal(serial) }

// ReadMessage reads one message from r (see Conn for the limits applied):
// for test servers. An error wrapping a decode failure leaves r in sync
// (IsInvalid reports it); any other error does not.
func ReadMessage(r io.Reader, maxSize int) (*Message, error) {
	m, _, err := readMessage(r, maxSize)
	return m, err
}

// IsInvalid reports whether err (from ReadMessage) is a well-framed but
// invalid or oversized message, after which the stream is still in sync.
func IsInvalid(err error) bool {
	var inv *invalidError
	var big *OversizeError
	return errors.As(err, &inv) || errors.As(err, &big)
}
