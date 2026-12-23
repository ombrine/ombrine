package vnet

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/netip"
	"sync"

	"browser/rtc"
)

// Host is a machine with interfaces; it implements rtc.Net.
type Host struct {
	w      *World
	name   string
	router *Router // default router for AddInterface

	ifaces  []*Iface
	def     *Iface
	udp     map[netip.AddrPort]*UDPConn
	tcpUsed map[netip.AddrPort]bool // listeners and connection ends
	lis     map[netip.AddrPort]*Listener
	nextEph int
}

var _ rtc.Net = (*Host)(nil)

// NewHost creates a host whose interfaces attach to r by default.
func (r *Router) NewHost(name string) *Host {
	return &Host{
		w: r.w, name: name, router: r,
		udp:     map[netip.AddrPort]*UDPConn{},
		tcpUsed: map[netip.AddrPort]bool{},
		lis:     map[netip.AddrPort]*Listener{},
		nextEph: ephemeralPortFirst,
	}
}

// Name returns the host name.
func (h *Host) Name() string { return h.name }

// Iface is one interface of a host, attached to a router by a link
// (AB = host to router, BA = router to host).
type Iface struct {
	host   *Host
	name   string
	kind   rtc.NetKind
	addrs  []netip.Addr
	router *Router
	link   *Link
	up     bool
}

// AddInterface attaches a new interface with addr to the host's router.
func (h *Host) AddInterface(name string, addr netip.Addr, kind rtc.NetKind, up LinkConfig) (*Iface, error) {
	return h.AddInterfaceOn(h.router, name, addr, kind, up)
}

// AddInterfaceOn attaches a new interface with addr to router r (a host
// may sit on several networks: Wi-Fi behind one NAT, Ethernet behind
// another). The first interface is the default one.
func (h *Host) AddInterfaceOn(r *Router, name string, addr netip.Addr, kind rtc.NetKind, up LinkConfig) (*Iface, error) {
	w := h.w
	w.lock()
	defer w.unlock()
	if r == nil || r.w != w {
		return nil, fmt.Errorf("%w: router of another world", ErrTopology)
	}
	if len(h.ifaces) >= maxInterfacesOnHost {
		return nil, fmt.Errorf("%w: too many interfaces", ErrTopology)
	}
	ifc := &Iface{host: h, name: name, kind: kind, router: r, up: true}
	if err := ifc.addAddrLocked(addr); err != nil {
		return nil, err
	}
	ifc.link = NewLink(w.Clock, up, w.nextLinkSeed())
	h.ifaces = append(h.ifaces, ifc)
	if h.def == nil {
		h.def = ifc
	}
	return ifc, nil
}

func (ifc *Iface) addAddrLocked(addr netip.Addr) error {
	r := ifc.router
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() || addr.IsMulticast() {
		return fmt.Errorf("%w: bad interface address %v", ErrTopology, addr)
	}
	if len(ifc.addrs) >= maxAddrsPerIface {
		return fmt.Errorf("%w: too many addresses", ErrTopology)
	}
	if r.cfg.LAN.IsValid() && !r.cfg.LAN.Contains(addr) {
		return fmt.Errorf("%w: %v outside LAN %v of %q", ErrTopology, addr, r.cfg.LAN, r.cfg.Name)
	}
	if r.addrTaken(addr) || (r.isNAT() && r.cfg.PublicIP == addr) {
		return fmt.Errorf("%w: %v already used", ErrTopology, addr)
	}
	ifc.addrs = append(ifc.addrs, addr)
	r.ifaces[addr] = ifc
	return nil
}

// AddAddress adds another address (for example IPv6 next to IPv4).
func (ifc *Iface) AddAddress(addr netip.Addr) error {
	w := ifc.host.w
	w.lock()
	defer w.unlock()
	return ifc.addAddrLocked(addr)
}

// SetDefault makes ifc the default-route interface.
func (h *Host) SetDefault(ifc *Iface) {
	h.w.lock()
	if ifc != nil && ifc.host == h {
		h.def = ifc
	}
	h.w.unlock()
}

// SetUp brings the interface up or down. While down it sends and receives
// nothing (in-flight datagrams are dropped on arrival) and Interfaces
// omits it.
func (ifc *Iface) SetUp(up bool) {
	ifc.host.w.lock()
	ifc.up = up
	ifc.host.w.unlock()
}

// Up reports whether the interface is up.
func (ifc *Iface) Up() bool {
	ifc.host.w.lock()
	defer ifc.host.w.unlock()
	return ifc.up
}

// Name returns the interface name.
func (ifc *Iface) Name() string { return ifc.name }

// Addrs returns the interface addresses.
func (ifc *Iface) Addrs() []netip.Addr {
	ifc.host.w.lock()
	defer ifc.host.w.unlock()
	return append([]netip.Addr(nil), ifc.addrs...)
}

// Addr returns the first address.
func (ifc *Iface) Addr() netip.Addr { return ifc.addrs[0] }

// Link returns the access link (AB = host to router).
func (ifc *Iface) Link() *Link { return ifc.link }

// Host returns the owner.
func (ifc *Iface) Host() *Host { return ifc.host }

// Interfaces lists the interfaces that are up, the default one first.
func (h *Host) Interfaces() ([]rtc.Interface, error) {
	h.w.lock()
	defer h.w.unlock()
	var out []rtc.Interface
	add := func(ifc *Iface, def bool) {
		ri := rtc.Interface{Name: ifc.name, Default: def, Kind: ifc.kind}
		for _, a := range ifc.addrs {
			bits := a.BitLen()
			if l := ifc.router.cfg.LAN; l.IsValid() && l.Contains(a) {
				bits = l.Bits()
			}
			ri.Addrs = append(ri.Addrs, netip.PrefixFrom(a, bits))
		}
		out = append(out, ri)
	}
	def := h.defaultIface()
	if def != nil {
		add(def, true)
	}
	for _, ifc := range h.ifaces {
		if ifc.up && ifc != def {
			add(ifc, false)
		}
	}
	return out, nil
}

func (h *Host) defaultIface() *Iface {
	if h.def != nil && h.def.up {
		return h.def
	}
	for _, ifc := range h.ifaces {
		if ifc.up {
			return ifc
		}
	}
	return nil
}

// ifaceFor returns the interface owning a, nil if none.
func (h *Host) ifaceFor(a netip.Addr) *Iface {
	for _, ifc := range h.ifaces {
		for _, x := range ifc.addrs {
			if x == a {
				return ifc
			}
		}
	}
	return nil
}

// pickLocal resolves an unspecified or invalid local address to the
// default interface's address of the wanted family.
func (h *Host) pickLocal(a netip.Addr, want4 bool, wantKnown bool) (netip.Addr, error) {
	a = a.Unmap()
	if a.IsValid() && !a.IsUnspecified() {
		if a.IsLoopback() || h.ifaceFor(a) != nil {
			return a, nil
		}
		return netip.Addr{}, ErrAddrNotAvail
	}
	if a.IsValid() {
		wantKnown, want4 = true, a.Is4()
	}
	try := func(ifc *Iface) (netip.Addr, bool) {
		if ifc == nil || !ifc.up {
			return netip.Addr{}, false
		}
		for _, x := range ifc.addrs {
			if !wantKnown || x.Is4() == want4 {
				return x, true
			}
		}
		return netip.Addr{}, false
	}
	if x, ok := try(h.defaultIface()); ok {
		return x, nil
	}
	for _, ifc := range h.ifaces {
		if x, ok := try(ifc); ok {
			return x, nil
		}
	}
	return netip.Addr{}, ErrAddrNotAvail
}

func (h *Host) portUsed(ap netip.AddrPort, tcp bool) bool {
	if tcp {
		return h.tcpUsed[ap]
	}
	return h.udp[ap] != nil
}

func (h *Host) ephemeral(a netip.Addr, tcp bool) (uint16, error) {
	span := ephemeralPortLast - ephemeralPortFirst + 1
	for i := 0; i < span; i++ {
		p := h.nextEph
		h.nextEph++
		if h.nextEph > ephemeralPortLast {
			h.nextEph = ephemeralPortFirst
		}
		if !h.portUsed(netip.AddrPortFrom(a, uint16(p)), tcp) {
			return uint16(p), nil
		}
	}
	return 0, ErrTooManyPorts
}

func (h *Host) ownsAddr(a netip.Addr) bool { return a.IsLoopback() || h.ifaceFor(a) != nil }

// ListenUDP opens a UDP socket (rtc.Net).
func (h *Host) ListenUDP(local netip.AddrPort) (rtc.PacketConn, error) {
	c, err := h.ListenUDPConn(local)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// ListenUDPConn is ListenUDP returning the concrete socket type, which has
// TryReadFrom, SetNotify and Stats.
func (h *Host) ListenUDPConn(local netip.AddrPort) (*UDPConn, error) {
	w := h.w
	w.lock()
	defer w.unlock()
	if len(h.udp) >= maxSocketsPerHost {
		return nil, ErrTooManyPorts
	}
	a, err := h.pickLocal(local.Addr(), true, false)
	if err != nil {
		return nil, err
	}
	port := local.Port()
	if port == 0 {
		if port, err = h.ephemeral(a, false); err != nil {
			return nil, err
		}
	}
	ap := netip.AddrPortFrom(a, port)
	if h.udp[ap] != nil {
		return nil, ErrAddrInUse
	}
	c := &UDPConn{host: h, local: ap}
	c.cond = sync.NewCond(&c.mu)
	h.udp[ap] = c
	return c, nil
}

// Resolve looks name up in the world's DNS table (rtc.Net). Address
// literals resolve to themselves.
func (h *Host) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a.Unmap()}, nil
	}
	h.w.lock()
	defer h.w.unlock()
	addrs := h.w.dns[normName(host)]
	if len(addrs) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return append([]netip.Addr(nil), addrs...), nil
}

// DialTLS opens a TCP connection and runs a TLS client handshake verifying
// serverName against the world's TLS roots (rtc.Net). The handshake
// progresses as the virtual clock advances.
func (h *Host) DialTLS(ctx context.Context, remote netip.AddrPort, serverName string) (net.Conn, error) {
	c, err := h.DialTCP(ctx, netip.Addr{}, remote)
	if err != nil {
		return nil, err
	}
	h.w.lock()
	cfg := h.w.tlsCfg
	h.w.unlock()
	if cfg == nil {
		cfg = &tls.Config{}
	} else {
		cfg = cfg.Clone()
	}
	cfg.ServerName = serverName
	tc := tls.Client(c, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return tc, nil
}

// deliverUDP hands an arriving datagram to the socket bound to its
// destination. Called with w.mu held.
func (h *Host) deliverUDP(p *packet, via *Iface) {
	w := h.w
	if via != nil && !via.up {
		w.stats.IfaceDown++
		return
	}
	c := h.udp[p.dst]
	if c == nil {
		w.stats.NoSocket++
		return
	}
	if fn := c.enqueue(p); fn != nil {
		w.pending = append(w.pending, fn)
	}
}

// sendUDP routes a datagram from socket c. Called with w.mu held.
func (h *Host) sendUDP(c *UDPConn, data []byte, to netip.AddrPort) {
	w := h.w
	p := &packet{src: c.local, dst: to, data: data}
	if c.local.Addr().Is4() != to.Addr().Is4() {
		w.stats.FamilyMismatch++
		return
	}
	if h.ownsAddr(to.Addr()) {
		// Host-internal delivery (own address or loopback): no link.
		w.Clock.At(w.Clock.Now(), func() {
			w.lock()
			h.deliverUDP(p, nil)
			w.unlock()
		})
		return
	}
	if c.local.Addr().IsLoopback() {
		w.stats.Unroutable++
		return
	}
	ifc := h.ifaceFor(c.local.Addr())
	if ifc == nil || !ifc.up {
		w.stats.IfaceDown++
		return
	}
	ifc.link.AB.Send(len(data), func() {
		w.lock()
		if ifc.up {
			ifc.router.fromBelow(p)
		} else {
			w.stats.IfaceDown++
		}
		w.unlock()
	})
}
