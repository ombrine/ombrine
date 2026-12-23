package mdns

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"testing"
	"time"

	"browser/rtc"
)

// sysNet is a minimal rtc.Net over the host's interfaces with
// SystemMulticast.
type sysNet struct{ MulticastNet }

func (sysNet) Interfaces() ([]rtc.Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []rtc.Interface
	for _, ifi := range ifs {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifi.Addrs()
		var ps []netip.Prefix
		for _, a := range addrs {
			if in, ok := a.(*net.IPNet); ok {
				ip, _ := netip.AddrFromSlice(in.IP)
				ones, _ := in.Mask.Size()
				ps = append(ps, netip.PrefixFrom(ip.Unmap(), ones))
			}
		}
		if len(ps) > 0 {
			out = append(out, rtc.Interface{Name: ifi.Name, Addrs: ps})
		}
	}
	return out, nil
}
func (sysNet) ListenUDP(netip.AddrPort) (rtc.PacketConn, error) { return nil, errors.New("unused") }
func (sysNet) DialTCP(context.Context, netip.Addr, netip.AddrPort) (net.Conn, error) {
	return nil, errors.New("unused")
}
func (sysNet) DialTLS(context.Context, netip.AddrPort, string) (net.Conn, error) {
	return nil, errors.New("unused")
}
func (sysNet) Resolve(context.Context, string) ([]netip.Addr, error) {
	return nil, errors.New("unused")
}

// TestSystemMulticastSmoke uses the real network: two responders in this
// process share port 5353, one registers a host address, the other
// resolves it over multicast loopback. Opt in with BROWSER_MDNS_SMOKE=1.
func TestSystemMulticastSmoke(t *testing.T) {
	if os.Getenv("BROWSER_MDNS_SMOKE") == "" {
		t.Skip("real-network test; set BROWSER_MDNS_SMOKE=1")
	}
	n := sysNet{SystemMulticast()}
	ifs, err := n.Interfaces()
	if err != nil || len(ifs) == 0 {
		t.Skipf("no multicast interface: %v", err)
	}
	var names []string
	var addr4, addr6 netip.Addr
	for _, ifc := range ifs {
		names = append(names, ifc.Name)
		for _, p := range ifc.Addrs {
			a := p.Addr()
			if a.Is4() && !addr4.IsValid() {
				addr4 = a
			}
			if a.Is6() && !a.IsLinkLocalUnicast() && !addr6.IsValid() {
				addr6 = a
			}
		}
	}
	// Raw check: our own multicast comes back with TTL 255.
	mc, err := n.ListenMulticast(group4, names)
	if err != nil {
		t.Fatalf("ListenMulticast: %v", err)
	}
	probe := queryPacket("00000000-0000-4000-8000-0000000000ff.local", typeA)
	if err := mc.WriteTo(probe, group4, 0); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	done := make(chan RecvInfo, 1)
	go func() {
		buf := make([]byte, maxPacket+1)
		for {
			k, info, err := mc.ReadFrom(buf)
			if err != nil {
				close(done)
				return
			}
			if string(buf[:k]) == string(probe) {
				done <- info
				return
			}
		}
	}()
	select {
	case info, ok := <-done:
		if !ok {
			t.Fatal("read failed")
		}
		t.Logf("looped-back probe: %+v", info)
		if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
			if info.HopLimit != 255 {
				t.Errorf("hop limit %d, want 255", info.HopLimit)
			}
		}
	case <-time.After(3 * time.Second):
		t.Error("multicast loopback not received")
	}
	mc.Close()

	a, err := Open(n, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(n, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, want := range []netip.Addr{addr4, addr6} {
		if !want.IsValid() {
			continue
		}
		name, release := a.Register(want)
		if name == "" {
			t.Fatalf("Register(%v) failed", want)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		start := time.Now()
		got, err := b.Resolve(ctx, name)
		cancel()
		t.Logf("%s -> %v, %v in %v", name, got, err, time.Since(start))
		if err != nil || got != want {
			t.Errorf("Resolve(%s) = %v, %v; want %v", name, got, err, want)
		}
		release()
	}
}
