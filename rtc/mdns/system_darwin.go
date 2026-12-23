package mdns

import "syscall"

// RFC 3542 values of <netinet6/in6.h>, missing from package syscall.
const (
	sockRecvHopLimit6 = 0x25 // IPV6_RECVHOPLIMIT
	cmsgHopLimit6     = 0x2f // IPV6_HOPLIMIT
	cmsgTTL4          = syscall.IP_RECVTTL
	sockRecvPktinfo4  = syscall.IP_RECVPKTINFO
	cmsgPktinfo4      = syscall.IP_PKTINFO
	sockRecvPktinfo6  = 0x3d // IPV6_RECVPKTINFO
	cmsgPktinfo6      = 0x2e // IPV6_PKTINFO
)

// darwin takes a u_char for IP_MULTICAST_TTL.
func setMulticastTTL4(fd, v int) error {
	return syscall.SetsockoptByte(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, byte(v))
}
