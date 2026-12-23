// Package dbus is a small pure-Go D-Bus client (and object server), shared
// by the platform code that talks to desktop services: the XDG Desktop
// Portal (color scheme), AT-SPI on the accessibility bus and the Secret
// Service.
//
// It speaks the D-Bus wire protocol over a Unix socket: SASL EXTERNAL
// authentication, the Hello handshake, method calls with replies, signal
// subscription (match rules) and exported objects that serve incoming
// method calls. Unix file-descriptor passing is not supported.
//
// The peer (the bus and anything routed through it) is untrusted: message
// sizes, nesting depth and the number of decoded values are bounded, every
// string, object path and signature is validated, every blocking
// operation has a timeout, and nothing a peer sends can panic the process.
//
// Value mapping (wire type: decoded Go type; accepted when encoding):
//
//	y byte            b bool          n int16     q uint16
//	i int32           u uint32        x int64     t uint64
//	d float64         s string        o ObjectPath
//	g Signature       h UnixFD (index only)
//	v Variant         (any value whose signature can be inferred is also accepted)
//	ay []byte         as []string (decoded as []any; []string accepted)
//	aX []any          (also typed slices such as []uint32, []ObjectPath, []Variant)
//	a{KV} []DictEntry (also map[string]Variant, map[string]any, map[string]string, map[string]uint32)
//	(…) Struct        ([]any accepted)
//
// int is accepted for any integer type when it fits.
package dbus

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ObjectPath is a D-Bus object path ("o").
type ObjectPath string

// Signature is a D-Bus type signature ("g").
type Signature string

// UnixFD is the index of a Unix file descriptor ("h"). File descriptors are
// never passed; the index is carried as a plain number.
type UnixFD uint32

// Variant is a value together with its signature ("v").
type Variant struct {
	Sig   Signature
	Value any
}

// MakeVariant wraps v in a Variant, inferring its signature (SignatureOf).
// It panics if the signature cannot be inferred: use it with values the
// caller constructs, never with decoded peer data of unknown shape.
func MakeVariant(v any) Variant {
	if vv, ok := v.(Variant); ok {
		return Variant{Sig: "v", Value: vv}
	}
	sig, err := SignatureOf(v)
	if err != nil {
		panic("dbus.MakeVariant: " + err.Error())
	}
	return Variant{Sig: sig, Value: v}
}

func (v Variant) String() string { return fmt.Sprintf("<%s %v>", v.Sig, v.Value) }

// Struct is a D-Bus struct value ("(…)").
type Struct []any

// DictEntry is one entry of a D-Bus dictionary ("a{KV}").
type DictEntry struct {
	Key, Value any
}

// Limits from the D-Bus specification and our own, smaller, caps.
const (
	maxSignatureLen = 255
	maxArrayDepth   = 32
	maxStructDepth  = 32
	maxTotalDepth   = 64 // containers, variants included
	maxNameLen      = 255
	// DefaultMaxMessageSize bounds a received message (header and body).
	// The specification allows 128 MiB; desktop services send far less.
	DefaultMaxMessageSize = 4 << 20
	// maxValues bounds the number of Go values decoded from one message,
	// so a large array of tiny elements cannot blow up memory.
	maxValues = 1 << 18
)

var (
	errBadSignature = errors.New("dbus: invalid signature")
	errTooDeep      = errors.New("dbus: nesting too deep")
)

// validSignature reports whether s is a valid signature of zero or more
// complete types.
func validSignature(s string) bool {
	if len(s) > maxSignatureLen {
		return false
	}
	for i := 0; i < len(s); {
		n, err := completeTypeLen(s[i:], 0, 0)
		if err != nil {
			return false
		}
		i += n
	}
	return true
}

// completeTypeLen returns the length of the single complete type at the
// start of s.
func completeTypeLen(s string, arr, str int) (int, error) {
	if s == "" {
		return 0, errBadSignature
	}
	if arr > maxArrayDepth || str > maxStructDepth || arr+str > maxTotalDepth {
		return 0, errTooDeep
	}
	switch s[0] {
	case 'y', 'b', 'n', 'q', 'i', 'u', 'x', 't', 'd', 's', 'o', 'g', 'h', 'v':
		return 1, nil
	case 'a':
		if len(s) > 1 && s[1] == '{' {
			// dict entry: basic key, one complete value, '}'
			if len(s) < 3 || !isBasic(s[2]) {
				return 0, errBadSignature
			}
			n, err := completeTypeLen(s[3:], arr+1, str+1)
			if err != nil {
				return 0, err
			}
			if 3+n >= len(s) || s[3+n] != '}' {
				return 0, errBadSignature
			}
			return 4 + n, nil
		}
		n, err := completeTypeLen(s[1:], arr+1, str)
		if err != nil {
			return 0, err
		}
		return 1 + n, nil
	case '(':
		i := 1
		for {
			if i >= len(s) {
				return 0, errBadSignature
			}
			if s[i] == ')' {
				if i == 1 {
					return 0, errBadSignature // empty struct
				}
				return i + 1, nil
			}
			n, err := completeTypeLen(s[i:], arr, str+1)
			if err != nil {
				return 0, err
			}
			i += n
		}
	}
	return 0, errBadSignature
}

func isBasic(c byte) bool {
	switch c {
	case 'y', 'b', 'n', 'q', 'i', 'u', 'x', 't', 'd', 's', 'o', 'g', 'h':
		return true
	}
	return false
}

// splitSignature splits a signature into its complete types.
func splitSignature(s string) ([]string, error) {
	if len(s) > maxSignatureLen {
		return nil, errBadSignature
	}
	var out []string
	for i := 0; i < len(s); {
		n, err := completeTypeLen(s[i:], 0, 0)
		if err != nil {
			return nil, err
		}
		out = append(out, s[i:i+n])
		i += n
	}
	return out, nil
}

// alignOf returns the wire alignment of the type starting with c.
func alignOf(c byte) int {
	switch c {
	case 'y', 'g', 'v':
		return 1
	case 'n', 'q':
		return 2
	case 'b', 'i', 'u', 's', 'o', 'a', 'h':
		return 4
	case 'x', 't', 'd', '(', '{':
		return 8
	}
	return 1
}

// validObjectPath reports whether p is a valid object path.
func validObjectPath(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	if p == "/" {
		return true
	}
	if p[len(p)-1] == '/' {
		return false
	}
	prevSlash := true
	for i := 1; i < len(p); i++ {
		c := p[i]
		if c == '/' {
			if prevSlash {
				return false
			}
			prevSlash = true
			continue
		}
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
		prevSlash = false
	}
	return true
}

// validInterfaceName checks an interface or error name.
func validInterfaceName(s string) bool {
	if s == "" || len(s) > maxNameLen {
		return false
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if !validElement(p, false) {
			return false
		}
	}
	return true
}

// validMemberName checks a method or signal name.
func validMemberName(s string) bool {
	return len(s) <= maxNameLen && validElement(s, false)
}

// validBusName checks a unique (":1.42") or well-known bus name.
func validBusName(s string) bool {
	if s == "" || len(s) > maxNameLen {
		return false
	}
	unique := s[0] == ':'
	if unique {
		s = s[1:]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			c := p[i]
			ok := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_' || c == '-' || c >= '0' && c <= '9'
			if !ok || (!unique && i == 0 && c >= '0' && c <= '9') {
				return false
			}
		}
	}
	return true
}

func validElement(p string, digitsFirst bool) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		ok := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_' || c >= '0' && c <= '9'
		if !ok || (!digitsFirst && i == 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// validString reports whether s may be sent as a D-Bus string: valid UTF-8
// without NUL bytes.
func validString(s string) bool {
	return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

// SignatureOf infers the signature of a Go value (see the package comment
// for the mapping). Empty []any cannot be inferred.
func SignatureOf(v any) (Signature, error) {
	s, err := sigOf(v, 0)
	return Signature(s), err
}

func sigOf(v any, depth int) (string, error) {
	if depth > maxTotalDepth {
		return "", errTooDeep
	}
	switch x := v.(type) {
	case byte:
		return "y", nil
	case bool:
		return "b", nil
	case int16:
		return "n", nil
	case uint16:
		return "q", nil
	case int32:
		return "i", nil
	case int:
		return "i", nil
	case uint32:
		return "u", nil
	case int64:
		return "x", nil
	case uint64:
		return "t", nil
	case float64:
		return "d", nil
	case string:
		return "s", nil
	case ObjectPath:
		return "o", nil
	case Signature:
		return "g", nil
	case UnixFD:
		return "h", nil
	case Variant:
		return "v", nil
	case []byte:
		return "ay", nil
	case []string:
		return "as", nil
	case []int32:
		return "ai", nil
	case []uint32:
		return "au", nil
	case []ObjectPath:
		return "ao", nil
	case []Variant:
		return "av", nil
	case map[string]Variant, map[string]any:
		return "a{sv}", nil
	case map[string]string:
		return "a{ss}", nil
	case map[string]uint32:
		return "a{su}", nil
	case Struct:
		if len(x) == 0 {
			return "", errors.New("dbus: empty struct")
		}
		var b strings.Builder
		b.WriteByte('(')
		for _, e := range x {
			s, err := sigOf(e, depth+1)
			if err != nil {
				return "", err
			}
			b.WriteString(s)
		}
		b.WriteByte(')')
		return b.String(), nil
	case []Struct:
		if len(x) == 0 {
			return "", errors.New("dbus: cannot infer the signature of an empty []Struct")
		}
		s, err := sigOf(x[0], depth+1)
		return "a" + s, err
	case []DictEntry:
		if len(x) == 0 {
			return "", errors.New("dbus: cannot infer the signature of an empty dict")
		}
		k, err := sigOf(x[0].Key, depth+1)
		if err != nil {
			return "", err
		}
		val, err := sigOf(x[0].Value, depth+1)
		if err != nil {
			return "", err
		}
		return "a{" + k + val + "}", nil
	case []any:
		if len(x) == 0 {
			return "", errors.New("dbus: cannot infer the signature of an empty []any")
		}
		s, err := sigOf(x[0], depth+1)
		return "a" + s, err
	}
	return "", fmt.Errorf("dbus: cannot infer a signature for %T", v)
}
