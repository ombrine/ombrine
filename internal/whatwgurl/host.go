package whatwgurl

import (
	"strconv"
	"strings"
)

// isForbiddenHostCP reports forbidden host code points.
func isForbiddenHostCP(c rune) bool {
	switch c {
	case 0, '\t', '\n', '\r', ' ', '#', '/', ':', '<', '>', '?', '@', '[', '\\', ']', '^', '|':
		return true
	}
	return false
}

// isForbiddenDomainCP reports forbidden domain code points.
func isForbiddenDomainCP(c rune) bool {
	return isForbiddenHostCP(c) || (c >= 0 && c <= 0x1f) || c == '%' || c == 0x7f
}

// DomainToASCII implements "domain to ASCII" with beStrict=false: ASCII
// input is only lowercased (no Punycode validation of "xn--" labels);
// other input goes through UTS #46 ToASCII (uts46.go, Unicode
// uts46UnicodeVersion). The result never contains a
// forbidden domain code point and is never empty.
func DomainToASCII(d string) (string, bool) {
	ascii := true
	for i := 0; i < len(d); i++ {
		if d[i] >= 0x80 {
			ascii = false
			break
		}
	}
	var out string
	if ascii {
		out = asciiLower(d)
	} else {
		r, ok := uts46ToASCII(d)
		if !ok {
			return "", false
		}
		out = r
	}
	if out == "" {
		return "", false
	}
	for i := 0; i < len(out); i++ {
		if c := out[i]; c >= 0x80 || isForbiddenDomainCP(rune(c)) {
			return "", false
		}
	}
	return out, true
}

// DomainToUnicode implements "domain to Unicode" (beStrict=false); labels
// that are not valid Punycode, or decode to nothing or ASCII only, are
// kept.
func DomainToUnicode(d string) string {
	labels := strings.Split(d, ".")
	for i, l := range labels {
		if len(l) >= 4 && strings.EqualFold(l[:4], "xn--") {
			if u, ok := punycodeToUnicode(asciiLower(l[4:])); ok {
				labels[i] = u
			}
		}
	}
	return strings.Join(labels, ".")
}

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// ParseHost implements the host parser; the result is the serialized host
// (domain, dotted IPv4, bracketed IPv6 or opaque host). isOpaque is "not
// special".
func ParseHost(input string, isOpaque bool) (string, bool) {
	if strings.HasPrefix(input, "[") {
		if len(input) < 2 || !strings.HasSuffix(input, "]") {
			return "", false
		}
		addr, ok := ParseIPv6(input[1 : len(input)-1])
		if !ok {
			return "", false
		}
		return "[" + SerializeIPv6(addr) + "]", true
	}
	if isOpaque {
		for _, c := range input {
			if isForbiddenHostCP(c) {
				return "", false
			}
		}
		return PercentEncode(input, &C0ControlSet), true
	}
	if input == "" {
		return "", false
	}
	domain := input
	if strings.IndexByte(input, '%') >= 0 {
		domain = DecodeUTF8(PercentDecode(input))
	}
	ascii, ok := DomainToASCII(domain)
	if !ok {
		return "", false
	}
	if endsInNumber(ascii) {
		v, ok := ParseIPv4(ascii)
		if !ok {
			return "", false
		}
		return SerializeIPv4(v), true
	}
	return ascii, true
}

// endsInNumber is the "ends in a number checker".
func endsInNumber(s string) bool {
	if strings.HasSuffix(s, ".") {
		if len(s) == 1 {
			return false
		}
		s = s[:len(s)-1]
	}
	last := s
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		last = s[i+1:]
	}
	if last != "" {
		all := true
		for i := 0; i < len(last); i++ {
			if last[i] < '0' || last[i] > '9' {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	_, ok := parseIPv4Number(last)
	return ok
}

// parseIPv4Number is the IPv4 number parser; values saturate at 2^40 so
// long inputs cannot overflow (anything that large is rejected later).
func parseIPv4Number(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	r := uint64(10)
	if len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X") {
		s = s[2:]
		r = 16
	} else if len(s) >= 2 && s[0] == '0' {
		s = s[1:]
		r = 8
	}
	if s == "" {
		return 0, true
	}
	var v uint64
	for i := 0; i < len(s); i++ {
		d := hexVal(s[i])
		if d < 0 || uint64(d) >= r {
			return 0, false
		}
		if v < 1<<40 {
			v = v*r + uint64(d)
		}
	}
	if v > 1<<40 {
		v = 1 << 40
	}
	return v, true
}

// ParseIPv4 implements the IPv4 parser (validation errors that are not
// failures are ignored).
func ParseIPv4(s string) (uint32, bool) {
	parts := strings.SplitN(s, ".", 6)
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return 0, false
	}
	var nums [4]uint64
	for i, p := range parts {
		n, ok := parseIPv4Number(p)
		if !ok {
			return 0, false
		}
		nums[i] = n
	}
	last := len(parts) - 1
	for i := 0; i < last; i++ {
		if nums[i] > 255 {
			return 0, false
		}
	}
	if nums[last] >= uint64(1)<<(8*(5-len(parts))) {
		return 0, false
	}
	v := nums[last]
	for i := 0; i < last; i++ {
		v += nums[i] << (8 * (3 - i))
	}
	return uint32(v), true
}

// SerializeIPv4 serializes an IPv4 address as dotted decimal.
func SerializeIPv4(v uint32) string {
	return strconv.Itoa(int(v>>24)) + "." + strconv.Itoa(int(v>>16&255)) + "." + strconv.Itoa(int(v>>8&255)) + "." + strconv.Itoa(int(v&255))
}

// ParseIPv6 implements the IPv6 parser.
func ParseIPv6(s string) ([8]uint16, bool) {
	var addr [8]uint16
	const eof = -1
	pieceIndex, compress, p := 0, -1, 0
	at := func(i int) int {
		if i < len(s) {
			return int(s[i])
		}
		return eof
	}
	if at(p) == ':' {
		if at(p+1) != ':' {
			return addr, false
		}
		p += 2
		pieceIndex++
		compress = pieceIndex
	}
	for at(p) != eof {
		if pieceIndex == 8 {
			return addr, false
		}
		if at(p) == ':' {
			if compress != -1 {
				return addr, false
			}
			p++
			pieceIndex++
			compress = pieceIndex
			continue
		}
		value, length := 0, 0
		for length < 4 && at(p) != eof && hexVal(byte(at(p))) >= 0 {
			value = value*16 + hexVal(byte(at(p)))
			p++
			length++
		}
		if at(p) == '.' {
			if length == 0 {
				return addr, false
			}
			p -= length
			if pieceIndex > 6 {
				return addr, false
			}
			numbersSeen := 0
			for at(p) != eof {
				ipv4Piece := -1
				if numbersSeen > 0 {
					if at(p) == '.' && numbersSeen < 4 {
						p++
					} else {
						return addr, false
					}
				}
				if c := at(p); c == eof || c < '0' || c > '9' {
					return addr, false
				}
				for c := at(p); c != eof && c >= '0' && c <= '9'; c = at(p) {
					n := c - '0'
					if ipv4Piece == -1 {
						ipv4Piece = n
					} else if ipv4Piece == 0 {
						return addr, false
					} else {
						ipv4Piece = ipv4Piece*10 + n
					}
					if ipv4Piece > 255 {
						return addr, false
					}
					p++
				}
				addr[pieceIndex] = addr[pieceIndex]*0x100 + uint16(ipv4Piece)
				numbersSeen++
				if numbersSeen == 2 || numbersSeen == 4 {
					pieceIndex++
				}
			}
			if numbersSeen != 4 {
				return addr, false
			}
			break
		} else if at(p) == ':' {
			p++
			if at(p) == eof {
				return addr, false
			}
		} else if at(p) != eof {
			return addr, false
		}
		addr[pieceIndex] = uint16(value)
		pieceIndex++
	}
	if compress != -1 {
		swaps := pieceIndex - compress
		pieceIndex = 7
		for pieceIndex != 0 && swaps > 0 {
			addr[pieceIndex], addr[compress+swaps-1] = addr[compress+swaps-1], addr[pieceIndex]
			pieceIndex--
			swaps--
		}
	} else if pieceIndex != 8 {
		return addr, false
	}
	return addr, true
}

// SerializeIPv6 serializes an IPv6 address (RFC 5952 style compression
// of the first longest run of two or more zero pieces).
func SerializeIPv6(a [8]uint16) string {
	best, bestLen := -1, 1
	for i := 0; i < 8; {
		if a[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && a[j] == 0 {
			j++
		}
		if j-i > bestLen {
			best, bestLen = i, j-i
		}
		i = j
	}
	var b strings.Builder
	ignore0 := false
	for i := 0; i < 8; i++ {
		if ignore0 && a[i] == 0 {
			continue
		}
		ignore0 = false
		if best == i {
			if i == 0 {
				b.WriteString("::")
			} else {
				b.WriteString(":")
			}
			ignore0 = true
			continue
		}
		b.WriteString(strconv.FormatUint(uint64(a[i]), 16))
		if i != 7 {
			b.WriteByte(':')
		}
	}
	return b.String()
}
