// Package dnssd browses DNS-SD services (RFC 6763) on the local network
// over multicast DNS (RFC 6762), for driverless printer discovery
// (_ipp._tcp: IPP Everywhere, AirPrint, Mopria).
//
// It sends one-shot "legacy unicast" queries (RFC 6762 6.7): the query
// leaves from an ephemeral port, so responders answer by unicast to that
// port. No socket is bound to 5353 and no multicast group is joined,
// which lets it coexist with the system responder (Avahi, mDNSResponder,
// the Windows DNS client) and needs no privileges.
//
// Everything received is hostile input: packets, records per packet,
// packets per browse, instances, hosts, addresses and TXT keys are
// bounded; only replies from source port 5353 and private, loopback or
// link-local addresses are read, and only such addresses are returned.
package dnssd

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"
)

// Service is a resolved DNS-SD service instance.
type Service struct {
	Instance string // instance label, unescaped, valid UTF-8, control chars removed, <= 63 bytes ("HP LaserJet 400")
	Type     string // "_ipp._tcp"
	Host     string // SRV target, lowercase, no trailing dot ("printer.local"); escaped like nameKey if odd bytes. Connect to Addrs, not Host.
	Port     uint16
	Addrs    []netip.Addr      // usable addresses: IPv4 first; private, loopback, link-local, ULA; zone set for IPv6 link-local
	TXT      map[string]string // keys lowercased; first occurrence wins; <= 64 keys; boolean-only keys map to ""
}

// Options tune Browse.
type Options struct {
	Timeout     time.Duration // total browse time, default 1500ms, max 5s
	MaxServices int           // default 32, hard cap 64
	Net         Transport     // nil: real UDP sockets; tests inject a fake
}

// Transport sends queries and receives replies (tests inject a fake).
type Transport interface {
	// Send multicasts the query packet to the mDNS group(s) on every
	// usable interface. It fails only when it could send nowhere.
	Send(pkt []byte) error
	// Recv waits until deadline for one datagram, copies it into buf and
	// returns its length and source (with the zone for IPv6 link-local
	// sources). At the deadline it returns an error that satisfies
	// errors.Is(err, os.ErrDeadlineExceeded).
	Recv(buf []byte, deadline time.Time) (int, netip.AddrPort, error)
	Close() error
}

const (
	defaultTimeout   = 1500 * time.Millisecond
	maxTimeout       = 5 * time.Second
	defaultServices  = 32
	maxServicesCap   = 64
	maxPackets       = 512  // valid replies processed per browse
	maxDatagrams     = 8192 // datagrams looked at per browse (invalid ones included)
	maxAddrsPerHost  = 8
	maxFollowPackets = 8 // follow-up query packets per round
	followQuestions  = 8 // questions per follow-up packet
	maxSentIDs       = 64
	mdnsPort         = 5353
)

// ErrBadServiceType is returned for a malformed service type.
var ErrBadServiceType = errors.New("dnssd: bad service type")

type instance struct {
	label   string
	name    []string
	haveSRV bool
	port    uint16
	target  string // host key
	tname   []string
	haveTXT bool
	txt     map[string]string
}

type browser struct {
	svc       []string // "_ipp", "_tcp", "local"
	svcKey    string
	maxInst   int
	maxHosts  int
	insts     map[string]*instance
	order     []string // instance keys in discovery order
	hosts     map[string][]netip.Addr
	sentIDs   map[uint16]bool
	packets   int // valid replies
	datagrams int // everything received
	lastReply time.Time
}

func newBrowser(svc []string, maxServices int) *browser {
	return &browser{
		svc: svc, svcKey: nameKey(svc),
		maxInst: 2 * maxServices, maxHosts: 4 * maxServices,
		insts: map[string]*instance{}, hosts: map[string][]netip.Addr{}, sentIDs: map[uint16]bool{},
	}
}

// parseServiceType accepts "_ipp._tcp", "_ipp._tcp.local" and
// "_ipp._tcp.local.".
func parseServiceType(s string) ([]string, string, bool) {
	s = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	s = strings.TrimSuffix(s, ".local")
	parts := strings.Split(s, ".")
	if len(s) > 64 || len(parts) != 2 || (parts[1] != "_tcp" && parts[1] != "_udp") {
		return nil, "", false
	}
	p := parts[0]
	if len(p) < 2 || len(p) > 16 || p[0] != '_' {
		return nil, "", false
	}
	for i := 1; i < len(p); i++ {
		c := p[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return nil, "", false
		}
	}
	return []string{p, parts[1], "local"}, p + "." + parts[1], true
}

// Browse sends one-shot legacy-unicast mDNS queries for PTR
// <serviceType>.local on every usable interface, repeats the query,
// sends follow-up queries for missing SRV/TXT/address records, and
// returns the services that have an SRV record and at least one usable
// address, sorted by Instance. Cancelling ctx ends it early with what
// it has.
func Browse(ctx context.Context, serviceType string, o Options) ([]Service, error) {
	svc, typ, ok := parseServiceType(serviceType)
	if !ok {
		return nil, ErrBadServiceType
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	o.Timeout = min(o.Timeout, maxTimeout)
	if o.MaxServices <= 0 {
		o.MaxServices = defaultServices
	}
	o.MaxServices = min(o.MaxServices, maxServicesCap)
	tr := o.Net
	if tr == nil {
		var err error
		if tr, err = openSystem(); err != nil {
			return nil, err
		}
	}
	defer tr.Close()

	b := newBrowser(svc, o.MaxServices)
	start := time.Now()
	end := start.Add(o.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(end) {
		end = d
	}
	// schedule (fractions of the timeout): PTR at 0 and 0.2, follow-ups
	// at 0.4 and 0.65
	type step struct {
		at     time.Duration
		follow bool
	}
	steps := []step{{0, false}, {o.Timeout / 5, false}, {o.Timeout * 2 / 5, true}, {o.Timeout * 13 / 20, true}}
	ptrQ := []question{{name: svc, typ: typePTR}}
	if err := tr.Send(b.query(ptrQ)); err != nil {
		return nil, err
	}
	steps = steps[1:]
	buf := make([]byte, maxPacket)
	for ctx.Err() == nil {
		now := time.Now()
		if !now.Before(end) {
			break
		}
		for len(steps) > 0 && now.Sub(start) >= steps[0].at {
			if steps[0].follow {
				for _, q := range b.followUps() {
					_ = tr.Send(q)
				}
			} else {
				_ = tr.Send(b.query(ptrQ))
			}
			steps = steps[1:]
		}
		if b.done(now, now.Sub(start), o.Timeout) {
			break
		}
		wait := now.Add(100 * time.Millisecond)
		if end.Before(wait) {
			wait = end
		}
		if len(steps) > 0 {
			if at := start.Add(steps[0].at); at.Before(wait) {
				wait = at
			}
		}
		n, from, err := tr.Recv(buf, wait)
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				continue
			}
			break // transport closed or broken: return what we have
		}
		if b.handle(buf[:n], from) {
			b.lastReply = time.Now()
		}
	}
	return b.results(typ, o.MaxServices), nil
}

// query builds a query packet with a fresh, remembered id.
func (b *browser) query(qs []question) []byte {
	var idb [2]byte
	_, _ = rand.Read(idb[:])
	id := binary.BigEndian.Uint16(idb[:])
	if len(b.sentIDs) < maxSentIDs {
		b.sentIDs[id] = true
	}
	return buildQuery(id, qs)
}

// done reports whether browsing can stop early: past half the time,
// every instance complete and no reply for 200 ms.
func (b *browser) done(now time.Time, elapsed, timeout time.Duration) bool {
	if elapsed < timeout/2 || len(b.insts) == 0 || now.Sub(b.lastReply) < 200*time.Millisecond {
		return false
	}
	for _, in := range b.insts {
		if !in.haveSRV || !in.haveTXT || len(b.hosts[in.target]) == 0 {
			return false
		}
	}
	return true
}

// followUps builds queries for missing SRV/TXT and address records.
func (b *browser) followUps() [][]byte {
	var qs []question
	for _, k := range b.order {
		in := b.insts[k]
		if !in.haveSRV {
			qs = append(qs, question{name: in.name, typ: typeSRV})
		}
		if !in.haveTXT {
			qs = append(qs, question{name: in.name, typ: typeTXT})
		}
		if in.haveSRV && len(b.hosts[in.target]) == 0 {
			qs = append(qs, question{name: in.tname, typ: typeA}, question{name: in.tname, typ: typeAAAA})
		}
	}
	var out [][]byte
	for len(qs) > 0 && len(out) < maxFollowPackets {
		n := min(len(qs), followQuestions)
		if p := b.query(qs[:n]); p != nil {
			out = append(out, p)
		}
		qs = qs[n:]
	}
	return out
}

var cloudMetadataAddr = netip.MustParseAddr("169.254.169.254")

// usable reports whether a is an address we read from or return.
func usable(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || a == cloudMetadataAddr {
		return false
	}
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()
}

// handle processes one received datagram and reports whether it was a
// valid reply to our queries. Only valid replies count against
// maxPackets (invalid or spoofed datagrams must not blind the browse);
// maxDatagrams bounds the parsing work.
func (b *browser) handle(pkt []byte, from netip.AddrPort) bool {
	if b.packets >= maxPackets || b.datagrams >= maxDatagrams {
		return false
	}
	b.datagrams++
	if from.Port() != mdnsPort || !usable(from.Addr()) {
		return false
	}
	h, rrs, ok := parsePacket(pkt)
	if !ok || h.flags&0x8000 == 0 || (h.flags>>11)&0xF != 0 || h.flags&0xF != 0 || !b.sentIDs[h.id] {
		return false
	}
	b.packets++
	for i := range rrs {
		r := &rrs[i]
		if r.class&0x7FFF != classIN || r.ttl == 0 {
			continue
		}
		switch r.typ {
		case typePTR:
			if nameKey(r.name) != b.svcKey {
				continue
			}
			if t, ok := r.rdataName(0); ok {
				b.instance(t)
			}
		case typeSRV:
			in := b.instance(r.name)
			if in == nil || in.haveSRV {
				continue
			}
			if port, t, ok := r.srv(); ok && port != 0 && len(t) > 0 {
				in.haveSRV, in.port, in.tname, in.target = true, port, t, nameKey(t)
			}
		case typeTXT:
			in := b.instance(r.name)
			if in == nil || in.haveTXT {
				continue
			}
			in.haveTXT, in.txt = true, parseTXTRData(r.data())
		case typeA, typeAAAA:
			a, ok := r.addr()
			if !ok {
				continue
			}
			a = a.Unmap()
			if !usable(a) {
				continue
			}
			// A remote peer must not steer probes to our own loopback interface.
			if a.IsLoopback() && !from.Addr().Unmap().IsLoopback() {
				continue
			}
			if a.Is6() && a.IsLinkLocalUnicast() {
				// the zone is the interface the reply came on
				z := from.Addr().Zone()
				if z == "" {
					continue
				}
				a = a.WithZone(z)
			}
			b.addAddr(nameKey(r.name), a)
		}
	}
	return true
}

// instance returns (creating, within bounds) the instance named name, nil
// if name is not an instance of the browsed service.
func (b *browser) instance(name []string) *instance {
	label, ok := instanceOf(name, b.svc)
	if !ok {
		return nil
	}
	k := nameKey(name)
	if in := b.insts[k]; in != nil {
		return in
	}
	if len(b.insts) >= b.maxInst {
		return nil
	}
	in := &instance{label: label, name: slices.Clone(name)}
	b.insts[k] = in
	b.order = append(b.order, k)
	return in
}

func (b *browser) addAddr(host string, a netip.Addr) {
	l, known := b.hosts[host]
	if !known && len(b.hosts) >= b.maxHosts || len(l) >= maxAddrsPerHost || slices.Contains(l, a) {
		return
	}
	b.hosts[host] = append(l, a)
}

func (b *browser) results(typ string, max int) []Service {
	var out []Service
	for _, k := range b.order {
		in := b.insts[k]
		addrs := b.hosts[in.target]
		if !in.haveSRV || len(addrs) == 0 {
			continue
		}
		label := cleanInstance(in.label)
		if label == "" {
			continue
		}
		s := Service{Instance: label, Type: typ, Host: in.target, Port: in.port, TXT: in.txt}
		if s.TXT == nil {
			s.TXT = map[string]string{}
		}
		for _, a := range addrs {
			if a.Is4() {
				s.Addrs = append(s.Addrs, a)
			}
		}
		for _, a := range addrs {
			if !a.Is4() {
				s.Addrs = append(s.Addrs, a)
			}
		}
		out = append(out, s)
	}
	slices.SortStableFunc(out, func(x, y Service) int { return strings.Compare(x.Instance, y.Instance) })
	if len(out) > max {
		out = out[:max]
	}
	return out
}
