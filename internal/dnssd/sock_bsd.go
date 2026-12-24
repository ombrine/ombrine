//go:build darwin || freebsd || netbsd || openbsd

package dnssd

import "syscall"

// BSD kernels take a byte for IP_MULTICAST_TTL and IP_MULTICAST_LOOP.
func setMulticastTTL4(fd, v int) {
	_ = syscall.SetsockoptByte(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, byte(v))
}

func setMulticastLoop4(fd int) error {
	return syscall.SetsockoptByte(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
}
