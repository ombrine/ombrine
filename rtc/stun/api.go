package stun

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"

	"browser/rtc"
)

// MagicCookie is the fixed STUN magic cookie.
const MagicCookie = 0x2112A442

// MaxAttrs bounds the attributes kept from one message. A message with more
// is refused (no legitimate STUN or TURN message comes near it).
const MaxAttrs = 64

// HeaderSize is the size of the fixed STUN header.
const HeaderSize = 20

// MaxMessageSize bounds a message (header included): 20 + the largest
// 16-bit body length. Datagrams are far smaller in practice; TCP framing
// (TURN over TCP/TLS) can carry up to this.
const MaxMessageSize = HeaderSize + 0xFFFC

// fingerprintXOR is the value FINGERPRINT's CRC-32 is XORed with.
const fingerprintXOR = 0x5354554e

// MessageType is the 14-bit STUN message type (method and class bits).
type MessageType uint16

// Class is the class part of a message type.
type Class uint16

// Classes.
const (
	ClassRequest    Class = 0x000
	ClassIndication Class = 0x010
	ClassSuccess    Class = 0x100
	ClassError      Class = 0x110
)

// Method is the method part of a message type.
type Method uint16

// Methods used by ICE (RFC 8445) and TURN (RFC 8656).
const (
	MethodBinding          Method = 0x001
	MethodAllocate         Method = 0x003
	MethodRefresh          Method = 0x004
	MethodSend             Method = 0x006
	MethodData             Method = 0x007
	MethodCreatePermission Method = 0x008
	MethodChannelBind      Method = 0x009
)

// NewType combines a method and a class.
func NewType(m Method, c Class) MessageType {
	mm := uint16(m) & 0xfff
	t := (mm & 0x000f) | ((mm & 0x0070) << 1) | ((mm & 0x0f80) << 2)
	return MessageType(t | uint16(c))
}

// Method returns the method bits.
func (t MessageType) Method() Method {
	v := uint16(t)
	return Method((v & 0x000f) | ((v & 0x00e0) >> 1) | ((v & 0x3e00) >> 2))
}

// Class returns the class bits.
func (t MessageType) Class() Class { return Class(uint16(t) & 0x110) }

func (t MessageType) String() string {
	var c string
	switch t.Class() {
	case ClassRequest:
		c = "request"
	case ClassIndication:
		c = "indication"
	case ClassSuccess:
		c = "success"
	default:
		c = "error"
	}
	return t.Method().String() + " " + c
}

func (m Method) String() string {
	switch m {
	case MethodBinding:
		return "Binding"
	case MethodAllocate:
		return "Allocate"
	case MethodRefresh:
		return "Refresh"
	case MethodSend:
		return "Send"
	case MethodData:
		return "Data"
	case MethodCreatePermission:
		return "CreatePermission"
	case MethodChannelBind:
		return "ChannelBind"
	}
	return fmt.Sprintf("0x%03x", uint16(m))
}

// Message types used by ICE and TURN.
const (
	BindingRequest    MessageType = 0x0001
	BindingSuccess    MessageType = 0x0101
	BindingError      MessageType = 0x0111
	BindingIndication MessageType = 0x0011
)

// AttrType is a STUN attribute type.
type AttrType uint16

// Attribute types (RFC 8489, 8445, 8656, 5780 subset).
const (
	AttrMappedAddress          AttrType = 0x0001
	AttrUsername               AttrType = 0x0006
	AttrMessageIntegrity       AttrType = 0x0008
	AttrErrorCode              AttrType = 0x0009
	AttrUnknownAttributes      AttrType = 0x000A
	AttrChannelNumber          AttrType = 0x000C
	AttrLifetime               AttrType = 0x000D
	AttrXORPeerAddress         AttrType = 0x0012
	AttrData                   AttrType = 0x0013
	AttrRealm                  AttrType = 0x0014
	AttrNonce                  AttrType = 0x0015
	AttrXORRelayedAddress      AttrType = 0x0016
	AttrRequestedAddressFamily AttrType = 0x0017
	AttrEvenPort               AttrType = 0x0018
	AttrRequestedTransport     AttrType = 0x0019
	AttrDontFragment           AttrType = 0x001A
	AttrMessageIntegritySHA256 AttrType = 0x001C
	AttrPasswordAlgorithm      AttrType = 0x001D
	AttrUserhash               AttrType = 0x001E
	AttrXORMappedAddress       AttrType = 0x0020
	AttrReservationToken       AttrType = 0x0022
	AttrPriority               AttrType = 0x0024
	AttrUseCandidate           AttrType = 0x0025
	AttrPasswordAlgorithms     AttrType = 0x8002
	AttrAlternateDomain        AttrType = 0x8003
	AttrSoftware               AttrType = 0x8022
	AttrAlternateServer        AttrType = 0x8023
	AttrFingerprint            AttrType = 0x8028
	AttrICEControlled          AttrType = 0x8029
	AttrICEControlling         AttrType = 0x802A
	AttrResponseOrigin         AttrType = 0x802B
	AttrOtherAddress           AttrType = 0x802C
	AttrAdditionalAddrFamily   AttrType = 0x8000
	AttrAddressErrorCode       AttrType = 0x8001
	AttrGoogNetworkInfo        AttrType = 0xC057 // libwebrtc GOOG_NETWORK_INFO (ignored)
)

// Required reports whether the attribute is comprehension-required
// (0x0000-0x7FFF): an unknown one in a request makes the receiver answer
// 420 Unknown Attribute.
func (t AttrType) Required() bool { return t < 0x8000 }

// Error codes (RFC 8489 14.8, RFC 8445, RFC 8656).
const (
	CodeTryAlternate        = 300
	CodeBadRequest          = 400
	CodeUnauthorized        = 401
	CodeForbidden           = 403
	CodeUnknownAttribute    = 420
	CodeAllocationMismatch  = 437
	CodeStaleNonce          = 438
	CodeAddressFamily       = 440
	CodeWrongCredentials    = 441
	CodeUnsupportedProtocol = 442
	CodePeerAddressFamily   = 443
	CodeAllocationQuota     = 486
	CodeRoleConflict        = 487
	CodeServerError         = 500
	CodeInsufficientCap     = 508
)

// Attr is one attribute. Value aliases nothing after Parse (copied).
type Attr struct {
	Type  AttrType
	Value []byte
}

// Message is a parsed or to-be-marshalled STUN message.
type Message struct {
	Type          MessageType
	TransactionID [12]byte
	Attrs         []Attr // bounded by MaxAttrs

	// Set by Parse: the message carried these trailer attributes (their
	// values are not in Attrs; check them with CheckIntegrity).
	HasIntegrity       bool
	HasIntegritySHA256 bool
	HasFingerprint     bool // and it was correct (Parse refuses a wrong one)
}

// Is reports whether b looks like a STUN message: first two bits 00, the
// magic cookie, and a length that is a multiple of 4 and fits b.
func Is(b []byte) bool {
	if len(b) < HeaderSize || b[0]&0xc0 != 0 {
		return false
	}
	n := int(binary.BigEndian.Uint16(b[2:4]))
	return binary.BigEndian.Uint32(b[4:8]) == MagicCookie && n%4 == 0 && HeaderSize+n <= len(b)
}

// Size returns the total size of the STUN message at the start of b (from
// its header), or 0 when b holds no complete header. Used by stream
// framing (TURN over TCP).
func Size(b []byte) int {
	if len(b) < 4 {
		return 0
	}
	return HeaderSize + int(binary.BigEndian.Uint16(b[2:4]))
}

func corrupt(what string) error { return fmt.Errorf("stun: %s: %w", what, rtc.ErrCorrupt) }

// Parse decodes a message. It never retains b and never panics. Bytes after
// the message length are ignored. A FINGERPRINT that does not match makes
// the message invalid. Attributes after MESSAGE-INTEGRITY other than
// MESSAGE-INTEGRITY-SHA256 and FINGERPRINT are ignored (RFC 8489 14.5); no
// attribute may follow FINGERPRINT.
func Parse(b []byte) (*Message, error) {
	m := new(Message)
	if err := m.parse(b); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Message) parse(b []byte) error {
	if len(b) < HeaderSize {
		return corrupt("short header")
	}
	if b[0]&0xc0 != 0 {
		return corrupt("not STUN")
	}
	if binary.BigEndian.Uint32(b[4:8]) != MagicCookie {
		return corrupt("bad magic cookie")
	}
	n := int(binary.BigEndian.Uint16(b[2:4]))
	if n%4 != 0 || HeaderSize+n > len(b) {
		return corrupt("bad length")
	}
	b = b[:HeaderSize+n]
	m.Type = MessageType(binary.BigEndian.Uint16(b[0:2]))
	copy(m.TransactionID[:], b[8:20])
	// One copy of the attribute region; Attr values alias it.
	body := append([]byte(nil), b[HeaderSize:]...)
	count := 0
	afterMI := false
	for off := 0; off < len(body); {
		if len(body)-off < 4 {
			return corrupt("truncated attribute header")
		}
		t := AttrType(binary.BigEndian.Uint16(body[off:]))
		l := int(binary.BigEndian.Uint16(body[off+2:]))
		vs := off + 4
		if l > len(body)-vs {
			return corrupt("attribute overruns message")
		}
		next := vs + (l+3)&^3
		if next > len(body) {
			// Last attribute without its padding: tolerated by RFC 8489?
			// No: the message length is a multiple of 4, so this cannot
			// happen unless the length field lies.
			return corrupt("attribute padding overruns message")
		}
		if m.HasFingerprint {
			return corrupt("attribute after FINGERPRINT")
		}
		switch t {
		case AttrMessageIntegrity:
			if l != 20 {
				return corrupt("MESSAGE-INTEGRITY length")
			}
			if !afterMI {
				m.HasIntegrity = true
			}
			afterMI = true
		case AttrMessageIntegritySHA256:
			if l < 16 || l > 32 || l%4 != 0 {
				return corrupt("MESSAGE-INTEGRITY-SHA256 length")
			}
			if !m.HasIntegritySHA256 {
				m.HasIntegritySHA256 = true
			}
			afterMI = true
		case AttrFingerprint:
			if l != 4 {
				return corrupt("FINGERPRINT length")
			}
			want := binary.BigEndian.Uint32(body[vs:])
			if fingerprintOf(b[:HeaderSize+off], HeaderSize+off+8) != want {
				return corrupt("FINGERPRINT mismatch")
			}
			m.HasFingerprint = true
		default:
			if !afterMI {
				count++
				if count > MaxAttrs {
					return fmt.Errorf("stun: more than %d attributes: %w", MaxAttrs, rtc.ErrTooLarge)
				}
				m.Attrs = append(m.Attrs, Attr{Type: t, Value: body[vs : vs+l : vs+l]})
			}
		}
		off = next
	}
	return nil
}

// fingerprintOf computes the FINGERPRINT value of the message prefix pre,
// with the header length field set to totalLen-20.
func fingerprintOf(pre []byte, totalLen int) uint32 {
	var hdr [4]byte
	copy(hdr[:], pre[:4])
	binary.BigEndian.PutUint16(hdr[2:], uint16(totalLen-HeaderSize))
	c := crc32.NewIEEE()
	c.Write(hdr[:])
	c.Write(pre[4:])
	return c.Sum32() ^ fingerprintXOR
}

// Get returns the value of the first attribute of type t.
func (m *Message) Get(t AttrType) ([]byte, bool) {
	for i := range m.Attrs {
		if m.Attrs[i].Type == t {
			return m.Attrs[i].Value, true
		}
	}
	return nil, false
}

// Has reports whether an attribute of type t is present.
func (m *Message) Has(t AttrType) bool {
	_, ok := m.Get(t)
	return ok
}

// Add appends an attribute (v is copied).
func (m *Message) Add(t AttrType, v []byte) {
	m.Attrs = append(m.Attrs, Attr{Type: t, Value: append([]byte(nil), v...)})
}

// Integrity selects the integrity attribute Marshal adds.
type Integrity struct {
	Key    []byte
	SHA256 bool // MESSAGE-INTEGRITY-SHA256 instead of MESSAGE-INTEGRITY
}

// Marshal appends the encoded message to dst, adding MESSAGE-INTEGRITY
// with key (when non-nil) and FINGERPRINT (when fingerprint).
func (m *Message) Marshal(dst []byte, key []byte, fingerprint bool) []byte {
	return m.MarshalWith(dst, Integrity{Key: key}, fingerprint)
}

// MarshalWith is Marshal with a choice of integrity algorithm. Attributes
// that would overflow the 16-bit STUN body length (0xFFFC including any
// trailing MESSAGE-INTEGRITY and FINGERPRINT) are omitted rather than
// wrapping the header length field.
func (m *Message) MarshalWith(dst []byte, in Integrity, fingerprint bool) []byte {
	start := len(dst)
	dst = binary.BigEndian.AppendUint16(dst, uint16(m.Type)&0x3fff)
	dst = append(dst, 0, 0)
	dst = binary.BigEndian.AppendUint32(dst, MagicCookie)
	dst = append(dst, m.TransactionID[:]...)
	trailer := 0
	if in.Key != nil {
		if in.SHA256 {
			trailer += 4 + 32
		} else {
			trailer += 4 + 20
		}
	}
	if fingerprint {
		trailer += 8
	}
	maxAttrsBody := 0xfffc - trailer
	for _, a := range m.Attrs {
		if len(a.Value) > 0xffff {
			continue
		}
		need := 4 + (len(a.Value)+3)&^3
		if (len(dst)-start-HeaderSize)+need > maxAttrsBody {
			break
		}
		dst = appendAttr(dst, a.Type, a.Value)
	}
	setLen := func(extra int) {
		binary.BigEndian.PutUint16(dst[start+2:], uint16(len(dst)-start-HeaderSize+extra))
	}
	if in.Key != nil {
		if in.SHA256 {
			setLen(4 + 32)
			mac := hmac.New(sha256.New, in.Key)
			mac.Write(dst[start:])
			dst = appendAttr(dst, AttrMessageIntegritySHA256, mac.Sum(nil))
		} else {
			setLen(4 + 20)
			mac := hmac.New(sha1.New, in.Key)
			mac.Write(dst[start:])
			dst = appendAttr(dst, AttrMessageIntegrity, mac.Sum(nil))
		}
	}
	if fingerprint {
		setLen(8)
		fp := fingerprintOf(dst[start:], len(dst)-start+8)
		var v [4]byte
		binary.BigEndian.PutUint32(v[:], fp)
		dst = appendAttr(dst, AttrFingerprint, v[:])
	}
	setLen(0)
	return dst
}

func appendAttr(dst []byte, t AttrType, v []byte) []byte {
	if len(v) > 0xffff {
		v = v[:0xffff]
	}
	dst = binary.BigEndian.AppendUint16(dst, uint16(t))
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(v)))
	dst = append(dst, v...)
	for i := len(v); i%4 != 0; i++ {
		dst = append(dst, 0)
	}
	return dst
}

// CheckIntegrity verifies MESSAGE-INTEGRITY or MESSAGE-INTEGRITY-SHA256 of
// the raw message with key. When both are present the SHA-256 one is
// checked (RFC 8489 14.6); a message without either fails. raw is the wire
// form m was parsed from; the method rescans it and does not trust m.
func (m *Message) CheckIntegrity(raw, key []byte) bool {
	if len(raw) < HeaderSize || key == nil {
		return false
	}
	n := int(binary.BigEndian.Uint16(raw[2:4]))
	if n%4 != 0 || HeaderSize+n > len(raw) {
		return false
	}
	raw = raw[:HeaderSize+n]
	miOff, sha256Off := -1, -1
	for off := HeaderSize; off+4 <= len(raw); {
		t := AttrType(binary.BigEndian.Uint16(raw[off:]))
		l := int(binary.BigEndian.Uint16(raw[off+2:]))
		if l > len(raw)-off-4 {
			return false
		}
		switch t {
		case AttrMessageIntegrity:
			if miOff < 0 && sha256Off < 0 && l == 20 {
				miOff = off
			}
		case AttrMessageIntegritySHA256:
			if sha256Off < 0 && l >= 16 && l <= 32 {
				sha256Off = off
			}
		}
		off += 4 + (l+3)&^3
	}
	off, newHash, want := miOff, sha1.New, 20
	if sha256Off >= 0 {
		off, newHash = sha256Off, sha256.New
		want = int(binary.BigEndian.Uint16(raw[off+2:]))
	}
	if off < 0 {
		return false
	}
	var hdr [4]byte
	copy(hdr[:], raw[:4])
	l := int(binary.BigEndian.Uint16(raw[off+2:]))
	binary.BigEndian.PutUint16(hdr[2:], uint16(off+4+l-HeaderSize))
	mac := hmac.New(newHash, key)
	mac.Write(hdr[:])
	mac.Write(raw[4:off])
	sum := mac.Sum(nil)
	return hmac.Equal(sum[:want], raw[off+4:off+4+want])
}

// LongTermKey is the RFC 8489 long-term credential key
// MD5(username ":" realm ":" password). (SASLprep/OpaqueString is the
// caller's business; WebRTC credentials are opaque strings in practice.)
func LongTermKey(username, realm, password string) []byte {
	h := md5.Sum([]byte(username + ":" + realm + ":" + password))
	return h[:]
}

// LongTermKeySHA256 is the key for PASSWORD-ALGORITHM SHA-256.
func LongTermKeySHA256(username, realm, password string) []byte {
	h := sha256.Sum256([]byte(username + ":" + realm + ":" + password))
	return h[:]
}

// NewTransactionID returns a random transaction id.
func NewTransactionID() (id [12]byte) {
	if _, err := rand.Read(id[:]); err != nil {
		panic("stun: crypto/rand failed: " + err.Error()) // unreachable in practice
	}
	return id
}

// New returns a message of type t with a fresh transaction id.
func New(t MessageType) *Message {
	return &Message{Type: t, TransactionID: NewTransactionID()}
}

// UnknownRequired returns the comprehension-required attribute types of m
// that known does not recognise (for a 420 answer), at most 16.
func (m *Message) UnknownRequired(known func(AttrType) bool) []AttrType {
	var out []AttrType
	for _, a := range m.Attrs {
		if a.Type.Required() && !known(a.Type) && len(out) < 16 {
			out = append(out, a.Type)
		}
	}
	return out
}
