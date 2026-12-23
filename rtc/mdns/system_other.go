//go:build !linux && !darwin && !windows

package mdns

import (
	"errors"
	"net"
	"net/netip"
	"syscall"
)

// Other systems: plain stdlib socket on one interface.

func sysConfigure(rc syscall.RawConn, v6 bool) bool { return false }

func sysJoin(rc syscall.RawConn, group netip.Addr, ifi *net.Interface) error {
	return errors.New("mdns: extra interfaces unsupported on this system")
}

func sysSetInterface(rc syscall.RawConn, v6 bool, ifi *net.Interface) error { return nil }

func sysParseOOB(oob []byte, v6 bool) (int, netip.Addr, int) { return -1, netip.Addr{}, 0 }
