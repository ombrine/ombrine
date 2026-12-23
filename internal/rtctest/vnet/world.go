package vnet

import (
	"crypto/tls"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Bounds.
const (
	maxRouteDepth       = 32
	defaultMaxMappings  = 4096
	maxPermsPerMapping  = 1024
	maxDNSNames         = 4096
	maxAddrsPerDNSName  = 16
	maxUDPPayload       = 65507
	defaultMappingTTL   = 30 * time.Second
	natPortFirst        = 10000
	natPortLast         = 65535
	ephemeralPortFirst  = 49152
	ephemeralPortLast   = 65535
	maxSocketsPerHost   = 4096
	maxInterfacesOnHost = 16
	maxAddrsPerIface    = 8
)

// World is a virtual network: a clock, the root router ("the internet")
// and a DNS table.
type World struct {
	Clock *Clock

	mu      sync.Mutex
	pending []func() // run after mu is released (socket notify hooks)
	root    *Router
	seed    uint64
	links   uint64
	dns     map[string][]netip.Addr
	tlsCfg  *tls.Config
	stats   WorldStats
}

// WorldStats counts datagrams the topology could not route.
type WorldStats struct {
	Unroutable     uint64 // no router or host owns the destination
	FamilyMismatch uint64 // IPv4 to IPv6 or the reverse
	IfaceDown      uint64 // sent from or delivered to an interface that is down
	NoSocket       uint64 // arrived at a host port nobody listens on
}

// New returns a world with a fresh virtual clock starting at Epoch.
func New(seed uint64) *World { return NewWorld(NewClock(time.Time{}), seed) }

// NewWorld returns a world driven by clk. seed makes every random
// impairment reproducible.
func NewWorld(clk *Clock, seed uint64) *World {
	w := &World{Clock: clk, seed: seed, dns: map[string][]netip.Addr{}}
	w.root = &Router{w: w, cfg: NATConfig{Name: "internet", Type: NoNAT}}
	w.root.init()
	return w
}

// Internet returns the root router.
func (w *World) Internet() *Router { return w.root }

// NewNAT creates a NAT box (or a routed firewall, Type NoNAT) on the
// internet.
func (w *World) NewNAT(cfg NATConfig) (*Router, error) { return w.root.NewNAT(cfg) }

// NewHost creates a host on the internet; add interfaces with public
// addresses.
func (w *World) NewHost(name string) *Host { return w.root.NewHost(name) }

// AddDNS adds addresses for a name (case-insensitive, trailing dot
// ignored) to the resolver table.
func (w *World) AddDNS(name string, addrs ...netip.Addr) {
	name = normName(name)
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.dns[name]; !ok && len(w.dns) >= maxDNSNames {
		return
	}
	cur := w.dns[name]
	for _, a := range addrs {
		if len(cur) >= maxAddrsPerDNSName {
			break
		}
		cur = append(cur, a)
	}
	w.dns[name] = cur
}

// SetTLSConfig sets the base client configuration of DialTLS (typically
// RootCAs holding a test CA). ServerName is set per dial; nil means the
// system roots.
func (w *World) SetTLSConfig(cfg *tls.Config) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if cfg != nil {
		cfg = cfg.Clone()
	}
	w.tlsCfg = cfg
}

// Stats returns the world counters.
func (w *World) Stats() WorldStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stats
}

func normName(s string) string { return strings.TrimSuffix(strings.ToLower(s), ".") }

func (w *World) nextLinkSeed() uint64 {
	w.links++
	return w.seed*0x100000001b3 + w.links*2
}

// lock/unlock wrap mu; unlock runs the notifications queued meanwhile.
func (w *World) lock() { w.mu.Lock() }
func (w *World) unlock() {
	p := w.pending
	w.pending = nil
	w.mu.Unlock()
	for _, fn := range p {
		fn()
	}
}

// NATType is the behaviour of a box (RFC 4787 terms in the comments).
type NATType int

const (
	// NoNAT routes the LAN prefix unchanged (a plain router or, with
	// BlockUDP, a firewall in front of public addresses).
	NoNAT NATType = iota
	// FullCone: endpoint-independent mapping and filtering.
	FullCone
	// AddressRestricted: endpoint-independent mapping, address-dependent
	// filtering.
	AddressRestricted
	// PortRestricted: endpoint-independent mapping, address-and-port-
	// dependent filtering.
	PortRestricted
	// Symmetric: address-and-port-dependent mapping and filtering.
	Symmetric
)

func (t NATType) String() string {
	switch t {
	case FullCone:
		return "full-cone"
	case AddressRestricted:
		return "address-restricted"
	case PortRestricted:
		return "port-restricted"
	case Symmetric:
		return "symmetric"
	}
	return "no-nat"
}

// NATConfig configures a box created by NewNAT.
type NATConfig struct {
	Name string
	// PublicIP is the box's address on the parent network (required for
	// NAT types; for NoNAT the parent routes LAN to the box).
	PublicIP netip.Addr
	// LAN is the inside prefix; inside interfaces must be in it.
	LAN  netip.Prefix
	Type NATType
	// MappingTimeout is the idle lifetime of a UDP mapping and of its
	// filter permissions, refreshed by outbound traffic (default 30 s).
	MappingTimeout time.Duration
	// Hairpin lets inside hosts reach each other through the public
	// address.
	Hairpin bool
	// PortPreservation keeps the inside port as the outside port when
	// free.
	PortPreservation bool
	// BlockUDP drops every UDP datagram crossing the box (TCP passes).
	BlockUDP bool
	// MaxMappings bounds the mapping table (default 4096).
	MaxMappings int
	// Uplink impairs the link to the parent router.
	Uplink LinkConfig
}

// NATStats counts what a box did.
type NATStats struct {
	Mappings        int    // current
	MappingsCreated uint64 // total
	MappingsExpired uint64
	Forwarded       uint64 // datagrams passed outward
	Inbound         uint64 // datagrams passed inward
	Filtered        uint64 // inbound dropped by the filter or with no mapping
	TableFull       uint64 // outbound dropped because no mapping could be made
	BlockedUDP      uint64 // dropped by BlockUDP
	Hairpinned      uint64
	NoHost          uint64 // inside destination with no interface
}

// Router is the internet root or a box under it.
type Router struct {
	w        *World
	parent   *Router
	cfg      NATConfig
	up       *Link // to the parent: AB up, BA down
	ifaces   map[netip.Addr]*Iface
	children []*Router

	maps     map[mapKey]*mapping
	byExt    map[extKey]*mapping
	nextPort int
	stats    NATStats
}

type proto uint8

const (
	protoUDP proto = 17
	protoTCP proto = 6
)

type mapKey struct {
	proto    proto
	internal netip.AddrPort
	remote   netip.AddrPort // Symmetric and TCP only
}

type extKey struct {
	proto proto
	port  uint16
}

type mapping struct {
	key       mapKey
	ext       uint16
	expires   time.Time // zero: never (TCP leases)
	perms     map[netip.AddrPort]time.Time
	permAddrs map[netip.Addr]time.Time
}

func (r *Router) init() {
	r.ifaces = map[netip.Addr]*Iface{}
	r.maps = map[mapKey]*mapping{}
	r.byExt = map[extKey]*mapping{}
	r.nextPort = natPortFirst
	if r.cfg.MappingTimeout <= 0 {
		r.cfg.MappingTimeout = defaultMappingTTL
	}
	if r.cfg.MaxMappings <= 0 {
		r.cfg.MaxMappings = defaultMaxMappings
	}
}

func (r *Router) isNAT() bool { return r.cfg.Type != NoNAT }

// Name returns the configured name.
func (r *Router) Name() string { return r.cfg.Name }

// PublicIP returns the box's outside address (invalid for the root and for
// NoNAT boxes without one).
func (r *Router) PublicIP() netip.Addr { return r.cfg.PublicIP }

// Uplink returns the link to the parent (nil for the root).
func (r *Router) Uplink() *Link { return r.up }

// Type returns the NAT type.
func (r *Router) Type() NATType { return r.cfg.Type }

// SetBlockUDP switches the UDP-blocking firewall at run time.
func (r *Router) SetBlockUDP(on bool) {
	r.w.lock()
	r.cfg.BlockUDP = on
	r.w.unlock()
}

// Stats returns the box counters.
func (r *Router) Stats() NATStats {
	r.w.lock()
	defer r.w.unlock()
	s := r.stats
	s.Mappings = len(r.maps)
	return s
}

// NewNAT creates a box under r.
func (r *Router) NewNAT(cfg NATConfig) (*Router, error) {
	w := r.w
	w.lock()
	defer w.unlock()
	if cfg.Type < NoNAT || cfg.Type > Symmetric {
		return nil, fmt.Errorf("%w: NAT type %d", ErrTopology, cfg.Type)
	}
	if cfg.Type != NoNAT && !cfg.PublicIP.IsValid() {
		return nil, fmt.Errorf("%w: NAT %q needs a public IP", ErrTopology, cfg.Name)
	}
	if !cfg.LAN.IsValid() {
		return nil, fmt.Errorf("%w: NAT %q needs a LAN prefix", ErrTopology, cfg.Name)
	}
	cfg.LAN = cfg.LAN.Masked()
	if cfg.PublicIP.IsValid() && r.addrTaken(cfg.PublicIP) {
		return nil, fmt.Errorf("%w: %v already used under %q", ErrTopology, cfg.PublicIP, r.cfg.Name)
	}
	if r.cfg.LAN.IsValid() && cfg.PublicIP.IsValid() && !r.cfg.LAN.Contains(cfg.PublicIP) {
		return nil, fmt.Errorf("%w: %v outside %v", ErrTopology, cfg.PublicIP, r.cfg.LAN)
	}
	if cfg.Type == NoNAT {
		for _, c := range r.children {
			if c.cfg.Type == NoNAT && c.cfg.LAN.Overlaps(cfg.LAN) {
				return nil, fmt.Errorf("%w: LAN %v overlaps %v", ErrTopology, cfg.LAN, c.cfg.LAN)
			}
		}
	}
	n := &Router{w: w, parent: r, cfg: cfg}
	n.init()
	n.up = NewLink(w.Clock, cfg.Uplink, w.nextLinkSeed())
	r.children = append(r.children, n)
	return n, nil
}

// addrTaken reports whether addr is an interface or a box address here.
func (r *Router) addrTaken(a netip.Addr) bool {
	if r.ifaces[a] != nil {
		return true
	}
	for _, c := range r.children {
		if c.cfg.PublicIP == a || (c.cfg.Type == NoNAT && c.cfg.LAN.Contains(a)) {
			return true
		}
	}
	return false
}

// claims reports whether child c receives packets for a.
func (c *Router) claims(a netip.Addr) bool {
	if c.isNAT() {
		return c.cfg.PublicIP == a
	}
	return c.cfg.LAN.Contains(a) || (c.cfg.PublicIP.IsValid() && c.cfg.PublicIP == a)
}

func (r *Router) childFor(a netip.Addr) *Router {
	for _, c := range r.children {
		if c.claims(a) {
			return c
		}
	}
	return nil
}

type packet struct {
	src, dst netip.AddrPort
	data     []byte
}

// fromBelow handles a datagram from an inside interface or child box.
// Called with w.mu held.
func (r *Router) fromBelow(p *packet) {
	w := r.w
	dst := p.dst.Addr()
	if r.deliverLocal(p) {
		return
	}
	if r.isNAT() && dst == r.cfg.PublicIP {
		if !r.cfg.Hairpin {
			r.stats.Filtered++
			return
		}
		m := r.outboundMapping(protoUDP, p.src, p.dst)
		if m == nil {
			return
		}
		r.stats.Hairpinned++
		r.fromAbove(&packet{src: netip.AddrPortFrom(r.cfg.PublicIP, m.ext), dst: p.dst, data: p.data}, true)
		return
	}
	if r.cfg.LAN.IsValid() && r.cfg.LAN.Contains(dst) {
		r.stats.NoHost++
		return
	}
	if r.parent == nil {
		w.stats.Unroutable++
		return
	}
	if r.cfg.BlockUDP {
		r.stats.BlockedUDP++
		return
	}
	out := p
	if r.isNAT() {
		if dst.Is4() != r.cfg.PublicIP.Is4() {
			w.stats.FamilyMismatch++
			return
		}
		m := r.outboundMapping(protoUDP, p.src, p.dst)
		if m == nil {
			return
		}
		out = &packet{src: netip.AddrPortFrom(r.cfg.PublicIP, m.ext), dst: p.dst, data: p.data}
	}
	r.stats.Forwarded++
	parent := r.parent
	r.up.AB.Send(len(p.data), func() {
		w.lock()
		parent.fromBelow(out)
		w.unlock()
	})
}

// fromAbove handles a datagram from the parent (or hairpinned).
func (r *Router) fromAbove(p *packet, hairpin bool) {
	if r.cfg.BlockUDP && !hairpin {
		r.stats.BlockedUDP++
		return
	}
	in := p
	if r.isNAT() {
		m := r.byExt[extKey{protoUDP, p.dst.Port()}]
		now := r.w.Clock.Now()
		if m != nil && r.expired(m, now) {
			r.removeMapping(m)
			r.stats.MappingsExpired++
			m = nil
		}
		if m == nil || !r.permits(m, p.src, now) {
			r.stats.Filtered++
			return
		}
		in = &packet{src: p.src, dst: m.key.internal, data: p.data}
	}
	if !r.deliverLocal(in) {
		r.stats.NoHost++
		return
	}
	r.stats.Inbound++
}

// deliverLocal sends p down to an inside interface or child box; false
// when nothing here owns the destination.
func (r *Router) deliverLocal(p *packet) bool {
	w := r.w
	dst := p.dst.Addr()
	if ifc := r.ifaces[dst]; ifc != nil {
		if !ifc.up {
			w.stats.IfaceDown++
			return true
		}
		ifc.link.BA.Send(len(p.data), func() {
			w.lock()
			ifc.host.deliverUDP(p, ifc)
			w.unlock()
		})
		return true
	}
	if c := r.childFor(dst); c != nil {
		c.up.BA.Send(len(p.data), func() {
			w.lock()
			c.fromAbove(p, false)
			w.unlock()
		})
		return true
	}
	return false
}

func (r *Router) expired(m *mapping, now time.Time) bool {
	return !m.expires.IsZero() && !now.Before(m.expires)
}

func (r *Router) permits(m *mapping, src netip.AddrPort, now time.Time) bool {
	ttl := r.cfg.MappingTimeout
	switch r.cfg.Type {
	case FullCone:
		return true
	case AddressRestricted:
		t, ok := m.permAddrs[src.Addr()]
		return ok && now.Sub(t) < ttl
	case PortRestricted:
		t, ok := m.perms[src]
		return ok && now.Sub(t) < ttl
	case Symmetric:
		return src == m.key.remote
	}
	return false
}

// outboundMapping finds or creates the mapping for src -> dst and
// refreshes it; nil when the table is full or no port is free.
func (r *Router) outboundMapping(pr proto, src, dst netip.AddrPort) *mapping {
	now := r.w.Clock.Now()
	key := mapKey{proto: pr, internal: src}
	if r.cfg.Type == Symmetric || pr == protoTCP {
		key.remote = dst
	}
	m := r.maps[key]
	if m != nil && r.expired(m, now) {
		r.removeMapping(m)
		r.stats.MappingsExpired++
		m = nil
	}
	if m == nil {
		if len(r.maps) >= r.cfg.MaxMappings {
			r.purgeExpired(now)
		}
		if len(r.maps) >= r.cfg.MaxMappings {
			r.stats.TableFull++
			return nil
		}
		port := r.allocPort(pr, src.Port())
		if port == 0 {
			r.stats.TableFull++
			return nil
		}
		m = &mapping{key: key, ext: port}
		if pr == protoUDP {
			m.perms = map[netip.AddrPort]time.Time{}
			m.permAddrs = map[netip.Addr]time.Time{}
		}
		r.maps[key] = m
		r.byExt[extKey{pr, port}] = m
		r.stats.MappingsCreated++
	}
	if pr == protoUDP {
		m.expires = now.Add(r.cfg.MappingTimeout)
		setPerm(m.perms, dst, now)
		setPerm(m.permAddrs, dst.Addr(), now)
	}
	return m
}

// setPerm records a permission, evicting the oldest (ties: smallest key)
// when the map is full, deterministically.
func setPerm[K netip.Addr | netip.AddrPort](m map[K]time.Time, k K, now time.Time) {
	if _, ok := m[k]; !ok && len(m) >= maxPermsPerMapping {
		var victim K
		var vt time.Time
		first := true
		for kk, t := range m {
			if first || t.Before(vt) || (t.Equal(vt) && lessKey(kk, victim)) {
				victim, vt, first = kk, t, false
			}
		}
		delete(m, victim)
	}
	m[k] = now
}

func lessKey[K netip.Addr | netip.AddrPort](a, b K) bool {
	switch x := any(a).(type) {
	case netip.Addr:
		return x.Less(any(b).(netip.Addr))
	case netip.AddrPort:
		return x.Compare(any(b).(netip.AddrPort)) < 0
	}
	return false
}

func (r *Router) removeMapping(m *mapping) {
	delete(r.maps, m.key)
	delete(r.byExt, extKey{m.key.proto, m.ext})
}

func (r *Router) purgeExpired(now time.Time) {
	for _, m := range r.maps {
		if r.expired(m, now) {
			r.removeMapping(m)
			r.stats.MappingsExpired++
		}
	}
}

// allocPort picks an outside port: the inside port with
// PortPreservation when free, else the next free one in sequence.
func (r *Router) allocPort(pr proto, want uint16) uint16 {
	now := r.w.Clock.Now()
	free := func(p uint16) bool {
		m := r.byExt[extKey{pr, p}]
		if m == nil {
			return true
		}
		if r.expired(m, now) {
			r.removeMapping(m)
			r.stats.MappingsExpired++
			return true
		}
		return false
	}
	if r.cfg.PortPreservation && want != 0 && free(want) {
		return want
	}
	span := natPortLast - natPortFirst + 1
	for i := 0; i < span; i++ {
		p := r.nextPort
		r.nextPort++
		if r.nextPort > natPortLast {
			r.nextPort = natPortFirst
		}
		if free(uint16(p)) {
			return uint16(p)
		}
	}
	return 0
}
