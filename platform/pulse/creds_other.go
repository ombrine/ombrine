//go:build !linux

package pulse

import "net"

// writeWithCreds writes b (credential passing is Linux-only; elsewhere
// the cookie authenticates).
func writeWithCreds(nc net.Conn, b []byte) error {
	_, err := nc.Write(b)
	return err
}
