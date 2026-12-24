//go:build !windows && !darwin

package platform

import (
	"context"
	"fmt"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/xdgportal"
)

// File dialogs on Linux/BSD: the XDG desktop portal's FileChooser over
// the session bus (GNOME, KDE and other desktops ship one; sandboxes go
// through it anyway). Without a bus or portal the reply is
// ErrNoFileDialog and the caller shows its own dialog.

func init() {
	systemOpenFileDialog = portalOpenFile
	systemSaveFileDialog = portalSaveFile
}

// portalDialTimeout bounds connecting to the session bus.
const portalDialTimeout = 2 * time.Second

// portalDialog runs fn with a fresh session-bus connection on its own
// goroutine (closed afterwards, so nothing outlives the dialog) and
// calls fail with an ErrNoFileDialog error when there is no bus or fn
// panics.
func portalDialog(fn func(c *dbus.Conn), fail func(error)) {
	go func() {
		replied := false
		defer func() {
			if r := recover(); r != nil && !replied {
				fail(fmt.Errorf("%w: portal: %v", ErrNoFileDialog, r))
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), portalDialTimeout)
		c, err := dbus.SessionBus(ctx, nil)
		cancel()
		if err != nil {
			replied = true
			fail(fmt.Errorf("%w: session bus: %v", ErrNoFileDialog, err))
			return
		}
		defer c.Close()
		fn(c)
		replied = true
	}()
}

func portalOpenFile(parent string, opts OpenFileOptions, reply func([]string, error)) {
	done := false
	portalDialog(func(c *dbus.Conn) {
		paths, err := xdgportal.OpenFile(context.Background(), c, parent, opts)
		done = true
		reply(paths, err)
	}, func(err error) {
		if !done {
			reply(nil, err)
		}
	})
}

func portalSaveFile(parent string, opts SaveFileOptions, reply func(string, error)) {
	done := false
	portalDialog(func(c *dbus.Conn) {
		path, err := xdgportal.SaveFile(context.Background(), c, parent, opts)
		done = true
		reply(path, err)
	}, func(err error) {
		if !done {
			reply("", err)
		}
	})
}
