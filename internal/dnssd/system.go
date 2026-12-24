package dnssd

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"time"
)

// The real transport: one UDP socket per address family on an ephemeral
// port (legacy unicast, RFC 6762 6.7), queries multicast on each usable
// interface, replies read by one goroutine per socket into a bounded
// queue. Socket options go through package syscall (sock_*.go):
// golang.org/x/net/ipv4 would pull in golang.org/x/sys, which is not an
// allowed dependency.

var (
	group4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: mdnsPort}
	group6 = net.ParseIP("ff02::fb")
)

type datagram struct {
	b    []byte
	from netip.AddrPort
}

type systemTransport struct {
	c4, c6   *net.UDPConn
	rc4, rc6 syscall.RawConn
	ch       chan datagram
	once     sync.Once
	done     chan struct{}
}

func openSystem() (Transport, error) {
	t := &systemTransport{ch: make(chan datagram, 64), done: make(chan struct{})}
	if c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero}); err == nil {
		t.c4 = c
		if rc, err := c.SyscallConn(); err == nil {
			t.rc4 = rc
			sysConfigure(rc, false)
		}
	}
	if c, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified}); err == nil {
		t.c6 = c
		if rc, err := c.SyscallConn(); err == nil {
			t.rc6 = rc
			sysConfigure(rc, true)
		}
	}
	if t.c4 == nil && t.c6 == nil {
		return nil, errors.New("dnssd: cannot open a UDP socket")
	}
	for _, c := range []*net.UDPConn{t.c4, t.c6} {
		if c != nil {
			go t.read(c)
		}
	}
	return t, nil
}

func (t *systemTransport) read(c *net.UDPConn) {
	buf := make([]byte, maxPacket+1)
	for {
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			select {
			case <-t.done:
				return
			default:
			}
			// transient errors (Windows ICMP port unreachable as
			// WSAECONNRESET): keep reading, but not in a hot loop
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if n > maxPacket {
			continue
		}
		d := datagram{b: append([]byte(nil), buf[:n]...), from: from}
		select {
		case t.ch <- d:
		case <-t.done:
			return
		default: // queue full: drop
		}
	}
}

func (t *systemTransport) Send(pkt []byte) error {
	if len(pkt) == 0 {
		return errors.New("dnssd: empty query")
	}
	ifs, _ := net.Interfaces()
	sent := 0
	for i := range ifs {
		ifi := &ifs[i]
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		a4, has6 := ifaceFamilies(ifi)
		if a4.IsValid() && t.rc4 != nil && sysSetInterface4(t.rc4, a4) == nil {
			if _, err := t.c4.WriteToUDP(pkt, group4); err == nil {
				sent++
			}
		}
		if has6 && t.rc6 != nil {
			_ = sysSetInterface6(t.rc6, ifi.Index)
			if _, err := t.c6.WriteToUDP(pkt, &net.UDPAddr{IP: group6, Port: mdnsPort, Zone: ifi.Name}); err == nil {
				sent++
			}
		}
	}
	if sent == 0 && t.c4 != nil {
		// no interface list (sandboxes): the default multicast route
		if _, err := t.c4.WriteToUDP(pkt, group4); err == nil {
			sent++
		}
	}
	if sent == 0 {
		return errors.New("dnssd: no interface to send the query on")
	}
	return nil
}

// ifaceFamilies returns ifi's first IPv4 address and whether it has an
// IPv6 link-local address.
func ifaceFamilies(ifi *net.Interface) (a4 netip.Addr, has6 bool) {
	addrs, err := ifi.Addrs()
	if err != nil {
		return a4, false
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if v4 := ipn.IP.To4(); v4 != nil {
			if !a4.IsValid() {
				a4 = netip.AddrFrom4([4]byte(v4))
			}
		} else if ipn.IP.IsLinkLocalUnicast() {
			has6 = true
		}
	}
	return
}

func control(rc syscall.RawConn, fn func(fd uintptr) error) error {
	var ferr error
	if err := rc.Control(func(fd uintptr) { ferr = fn(fd) }); err != nil {
		return err
	}
	return ferr
}

func (t *systemTransport) Recv(buf []byte, deadline time.Time) (int, netip.AddrPort, error) {
	d := time.Until(deadline)
	if d <= 0 {
		return 0, netip.AddrPort{}, os.ErrDeadlineExceeded
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case p := <-t.ch:
		return copy(buf, p.b), p.from, nil
	case <-timer.C:
		return 0, netip.AddrPort{}, os.ErrDeadlineExceeded
	case <-t.done:
		return 0, netip.AddrPort{}, net.ErrClosed
	}
}

func (t *systemTransport) Close() error {
	t.once.Do(func() {
		close(t.done)
		if t.c4 != nil {
			t.c4.Close()
		}
		if t.c6 != nil {
			t.c6.Close()
		}
	})
	return nil
}
