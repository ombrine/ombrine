package contentblock

import "strings"

// ReqType is a request type bit (filter options $script, $image, ...).
type ReqType uint16

// Request types.
const (
	TypeOther ReqType = 1 << iota
	TypeScript
	TypeImage
	TypeStylesheet
	TypeXHR // fetch() and XMLHttpRequest
	TypeSubdocument
	TypeFont
	TypeMedia
	TypeWebSocket
	TypePing // navigator.sendBeacon, <a ping>
	TypeObject
	TypeDocument // top-level navigation (only $document rules block it)
)

// networkTypes are the types a rule without type options applies to:
// every subresource and subframe type, never top-level documents.
const networkTypes = TypeOther | TypeScript | TypeImage | TypeStylesheet | TypeXHR | TypeSubdocument |
	TypeFont | TypeMedia | TypeWebSocket | TypePing | TypeObject

var typeNames = [...]string{"other", "script", "image", "stylesheet", "xmlhttprequest", "subdocument",
	"font", "media", "websocket", "ping", "object", "document"}

func (t ReqType) String() string {
	var parts []string
	for i, n := range typeNames {
		if t&(1<<i) != 0 {
			parts = append(parts, n)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "|")
}

// typeOptions maps option names to request types.
var typeOptions = map[string]ReqType{
	"other":          TypeOther,
	"script":         TypeScript,
	"image":          TypeImage,
	"stylesheet":     TypeStylesheet,
	"css":            TypeStylesheet,
	"xmlhttprequest": TypeXHR,
	"xhr":            TypeXHR,
	"subdocument":    TypeSubdocument,
	"frame":          TypeSubdocument,
	"font":           TypeFont,
	"media":          TypeMedia,
	"websocket":      TypeWebSocket,
	"ping":           TypePing,
	"beacon":         TypePing,
	"object":         TypeObject,
	"document":       TypeDocument,
	"doc":            TypeDocument,
	"all":            networkTypes | TypeDocument,
}

// ignoredTypeOptions are request types the browser never reports to the
// blocker (popups, inline resources, WebRTC): a rule restricted to them
// alone is dropped; mixed with supported types they are left out.
var ignoredTypeOptions = map[string]bool{
	"popup": true, "popunder": true, "inline-script": true, "inline-font": true,
	"webrtc": true, "object-subrequest": true,
}

// isTokenChar reports the characters URL tokens are made of.
func isTokenChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z'
}

// isSeparator reports the characters `^` matches (ABP: anything but a
// letter, a digit or one of _ - . %).
func isSeparator(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return false
	case c == '_' || c == '-' || c == '.' || c == '%':
		return false
	}
	return c < 0x80
}

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

func hasUpper(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			return true
		}
	}
	return false
}

func toLowerASCII(s string) string {
	if !hasUpper(s) {
		return s
	}
	b := []byte(s)
	for i, c := range b {
		b[i] = lowerASCII(c)
	}
	return string(b)
}

// hash32 is FNV-1a over s, never 0 (0 marks empty hash-table slots).
func hash32(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	if h == 0 {
		h = 1
	}
	return h
}

// hash32of2 is hash32(a + b) without building the string.
func hash32of2(a, b string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(a); i++ {
		h ^= uint32(a[i])
		h *= 16777619
	}
	for i := 0; i < len(b); i++ {
		h ^= uint32(b[i])
		h *= 16777619
	}
	if h == 0 {
		h = 1
	}
	return h
}

// hash64 is 64-bit FNV-1a over s (host names, selector keys).
func hash64(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

// validHostname reports a lower-case ASCII host name usable as a domain
// option or `||host^` key: labels of [a-z0-9_-], no empty label.
func validHostname(h string) bool {
	if h == "" || len(h) > 253 || h[0] == '.' || h[len(h)-1] == '.' {
		return false
	}
	prevDot := false
	for i := 0; i < len(h); i++ {
		c := h[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
			prevDot = false
		case c == '.':
			if prevDot {
				return false
			}
			prevDot = true
		default:
			return false
		}
	}
	return true
}

// maxSuffixes bounds the host suffixes one lookup uses.
const maxSuffixes = 16

// hostSuffixes stores host and its parent domains in out, most specific
// first ("a.b.c", "b.c", "c"), and returns their number. A host with
// more labels than out holds keeps itself and its len(out)-1 shortest
// parents: rules name registrable domains and the few labels above them,
// so prefixing a blocked host with many labels must not hide it.
func hostSuffixes(host string, out []string) int {
	if host == "" || len(out) == 0 {
		return 0
	}
	out[0] = host
	n := 1
	var starts [maxSuffixes]int
	k := 0
	for i := len(host) - 1; i >= 0 && k < len(out)-1 && k < len(starts); i-- {
		if host[i] == '.' {
			starts[k] = i + 1
			k++
		}
	}
	for j := k - 1; j >= 0; j-- {
		if s := host[starts[j]:]; s != "" && s != host {
			out[n] = s
			n++
		}
	}
	return n
}
