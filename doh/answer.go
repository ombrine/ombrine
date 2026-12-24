package doh

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
)

// Extracting the answer to one question from a validated response:
// follow the CNAME chain from the query name (bounded), then take the
// records of the wanted type owned by the end of the chain.

const maxCNAMEs = 8

// errNoData marks a NOERROR response without records of the asked type.
var errNoData = errors.New("doh: no records")

// errNXDomain marks an NXDOMAIN response.
var errNXDomain = errors.New("doh: no such domain")

// serverError marks a response with an error RCODE (SERVFAIL, REFUSED,
// ...), with the server's Extended DNS Error text if any (e.g. "18:
// Service unavailable due to legal constraints").
type serverError struct {
	rcode int
	ede   string
}

func (e *serverError) Error() string {
	var s string
	switch e.rcode {
	case RCodeServFail:
		s = "server failure (SERVFAIL)"
	case RCodeRefused:
		s = "query refused (REFUSED)"
	case RCodeFormErr:
		s = "format error (FORMERR)"
	default:
		s = "DNS error code " + itoa(e.rcode)
	}
	if e.ede != "" {
		s += ", the server says: " + e.ede
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// answer is the usable content of one response.
type answer struct {
	addrs []netip.Addr
	svcb  []*SVCB
	ttl   uint32 // minimum TTL of the records used (chain included)
}

// extract returns the records of qtype answering qname in a raw response.
func extract(raw []byte, qname string, qtype uint16) (answer, error) {
	m, err := ParseMessage(raw)
	if err != nil {
		return answer{}, err
	}
	if err := m.checkResponse(qname, qtype); err != nil {
		return answer{}, err
	}
	switch m.RCode {
	case RCodeSuccess:
	case RCodeNXDomain:
		return answer{}, errNXDomain
	default:
		return answer{}, &serverError{rcode: m.RCode, ede: m.ExtendedError}
	}
	var a answer
	a.ttl = ^uint32(0)
	target := qname
	// follow CNAMEs in any order of the section, at most maxCNAMEs hops
	for hop := 0; hop <= maxCNAMEs; hop++ {
		next := ""
		for _, rr := range m.Answers {
			if rr.Type == TypeCNAME && rr.Class == ClassINET && strings.EqualFold(rr.Name, target) {
				t, err := m.cnameTarget(rr)
				if err != nil {
					return answer{}, err
				}
				next = t
				a.ttl = min(a.ttl, rrTTL(rr.TTL))
				break
			}
		}
		if next == "" {
			break
		}
		if hop == maxCNAMEs {
			return answer{}, errors.New("doh: CNAME chain too long")
		}
		target = next
	}
	for _, rr := range m.Answers {
		if rr.Type != qtype || rr.Class != ClassINET || !strings.EqualFold(rr.Name, target) {
			continue
		}
		switch qtype {
		case TypeA:
			if len(rr.Data) != 4 {
				return answer{}, errBadRData
			}
			if ip := netip.AddrFrom4([4]byte(rr.Data)); !slices.Contains(a.addrs, ip) {
				a.addrs = append(a.addrs, ip)
			}
		case TypeAAAA:
			if len(rr.Data) != 16 {
				return answer{}, errBadRData
			}
			if ip := netip.AddrFrom16([16]byte(rr.Data)); !slices.Contains(a.addrs, ip) {
				a.addrs = append(a.addrs, ip)
			}
		case TypeHTTPS, TypeSVCB:
			s, err := ParseSVCB(rr.Data)
			if errors.Is(err, ErrUnsupportedMandatory) {
				continue // ignored, as RFC 9460 2.4.3 requires
			}
			if err != nil {
				return answer{}, err
			}
			a.svcb = append(a.svcb, s)
		default:
			continue
		}
		a.ttl = min(a.ttl, rrTTL(rr.TTL))
	}
	if len(a.addrs) == 0 && len(a.svcb) == 0 {
		return answer{}, errNoData
	}
	return a, nil
}

// rrTTL is a record's TTL: values with the high bit set mean 0 (RFC 2181
// section 8), so ^uint32(0) stays free as "no TTL yet".
func rrTTL(ttl uint32) uint32 {
	if ttl >= 1<<31 {
		return 0
	}
	return ttl
}
