package dbus_test

import (
	"os"
	"testing"

	"browser/platform/internal/dbus"
)

// TestRealSessionBus talks to the real session bus when
// BROWSER_DBUS_REAL=1 (manual interop check: Hello, GetId, and the portal's
// color-scheme setting when a portal runs).
func TestRealSessionBus(t *testing.T) {
	if os.Getenv("BROWSER_DBUS_REAL") != "1" {
		t.Skip("set BROWSER_DBUS_REAL=1 to talk to the session bus")
	}
	c, err := dbus.SessionBus(ctx(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t.Logf("unique name %s", c.UniqueName())
	r, err := c.Call(ctx(t), "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "GetId", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("bus id %v", r.Body)
	r, err = c.Call(ctx(t), "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "ListNames", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d names", len(r.Body[0].([]any)))
	r, err = c.Call(ctx(t), "org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop", "org.freedesktop.portal.Settings", "ReadOne", "ss", "org.freedesktop.appearance", "color-scheme")
	t.Logf("portal color-scheme: %v %v", r, err)
	v, err := c.GetProperty(ctx(t), "org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop", "org.freedesktop.portal.Settings", "version")
	t.Logf("portal Settings version: %v %v", v, err)
}
