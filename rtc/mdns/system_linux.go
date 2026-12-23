package mdns

import "syscall"

const (
	sockRecvHopLimit6 = syscall.IPV6_RECVHOPLIMIT
	cmsgHopLimit6     = syscall.IPV6_HOPLIMIT
	cmsgTTL4          = syscall.IP_TTL
	sockRecvPktinfo4  = syscall.IP_PKTINFO
	cmsgPktinfo4      = syscall.IP_PKTINFO
	sockRecvPktinfo6  = syscall.IPV6_RECVPKTINFO
	cmsgPktinfo6      = syscall.IPV6_PKTINFO
)

func setMulticastTTL4(fd, v int) error {
	return syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, v)
}
