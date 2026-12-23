//go:build !unix

package xdgportal

import (
	"context"

	"browser/platform/internal/dbus"
	"browser/platform/internal/ptypes"
)

// PortalConn is a session-bus connection able to receive Unix fds (Unix
// only).
type PortalConn struct {
	*dbus.Conn
}

// DialPortal reports ErrNoCapture: there are no portals here.
func DialPortal(ctx context.Context) (*PortalConn, error) { return nil, ptypes.ErrNoCapture }

// DialPortalAddr reports ErrNoCapture.
func DialPortalAddr(ctx context.Context, addr string) (*PortalConn, error) {
	return nil, ptypes.ErrNoCapture
}

func (c *PortalConn) Close() error    { return c.Conn.Close() }
func (c *PortalConn) FDPassing() bool { return false }
func closeFDs(fds []int)              {}
func (c *PortalConn) callFD(ctx context.Context, dest string, path dbus.ObjectPath, iface, member string, sig dbus.Signature, args ...any) (int, error) {
	return -1, ptypes.ErrNoCapture
}
