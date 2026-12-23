//go:build linux

package pulse

import (
	"net"
	"os"
	"syscall"
)

// writeWithCreds writes b, attaching SCM_CREDENTIALS when nc is a Unix
// socket (PulseAudio authorises same-uid clients by credentials when no
// cookie matches).
func writeWithCreds(nc net.Conn, b []byte) error {
	uc, ok := nc.(*net.UnixConn)
	if !ok {
		_, err := nc.Write(b)
		return err
	}
	oob := syscall.UnixCredentials(&syscall.Ucred{
		Pid: int32(os.Getpid()),
		Uid: uint32(os.Getuid()),
		Gid: uint32(os.Getgid()),
	})
	n, _, err := uc.WriteMsgUnix(b, oob, nil)
	if err == nil && n < len(b) {
		_, err = nc.Write(b[n:])
	}
	return err
}
