//go:build !windows && !darwin

package notify

import (
	"context"
	"os"
	"sync"
	"time"

	"browser/internal/brand"
	"browser/platform/internal/dbus"
)

// org.freedesktop.Notifications (Desktop Notifications Specification
// 1.2) over the session bus: Notify with a "default" action so a click
// on the body reports ActionInvoked, CloseNotification, and the
// ActionInvoked / NotificationClosed signals. The server is untrusted:
// replies and signals are type-checked, and a server that never answers
// costs one bounded call.

const (
	fdoDest  = "org.freedesktop.Notifications"
	fdoPath  = dbus.ObjectPath("/org/freedesktop/Notifications")
	fdoIface = "org.freedesktop.Notifications"

	callTimeout = 3 * time.Second
	maxLive     = 128 // ids remembered for events
	maxTitle    = 400 // bytes
	maxBody     = 4000
)

func system() Backend {
	if os.Getenv("BROWSER_NOTIFY") == "none" {
		return nil
	}
	if _, err := dbus.SessionBusAddress(); err != nil {
		return nil
	}
	return &fdoBackend{dial: func(ctx context.Context) (*dbus.Conn, error) { return dbus.SessionBus(ctx, nil) }}
}

type fdoBackend struct {
	dial func(ctx context.Context) (*dbus.Conn, error)

	mu     sync.Mutex
	conn   *dbus.Conn
	markup bool // the server renders body markup: escape the body
	live   map[uint32]func(Event)
	order  []uint32
}

// connect returns the connection, dialing and subscribing on first use
// or after the bus went away.
func (b *fdoBackend) connect(ctx context.Context) (*dbus.Conn, error) {
	b.mu.Lock()
	if c := b.conn; c != nil {
		select {
		case <-c.Done():
			b.conn = nil
			b.live, b.order = nil, nil
		default:
			b.mu.Unlock()
			return c, nil
		}
	}
	b.mu.Unlock()
	c, err := b.dial(ctx)
	if err != nil {
		return nil, err
	}
	subA, err := c.Subscribe(ctx, dbus.MatchRule{Sender: fdoDest, Path: fdoPath, Interface: fdoIface, Member: "ActionInvoked"})
	if err != nil {
		c.Close()
		return nil, err
	}
	subC, err := c.Subscribe(ctx, dbus.MatchRule{Sender: fdoDest, Path: fdoPath, Interface: fdoIface, Member: "NotificationClosed"})
	if err != nil {
		c.Close()
		return nil, err
	}
	markup := false
	if m, err := c.Call(ctx, fdoDest, fdoPath, fdoIface, "GetCapabilities", ""); err == nil && len(m.Body) == 1 {
		if caps, ok := m.Body[0].([]any); ok {
			for _, x := range caps {
				if s, _ := x.(string); s == "body-markup" {
					markup = true
				}
			}
		}
	}
	b.mu.Lock()
	if b.conn != nil { // lost a race: keep the first
		old := b.conn
		b.mu.Unlock()
		c.Close()
		return old, nil
	}
	b.conn, b.markup = c, markup
	b.mu.Unlock()
	go b.signals(c, subA, subC)
	return c, nil
}

// signals routes the server's signals to the notifications' callbacks.
func (b *fdoBackend) signals(c *dbus.Conn, subA, subC *dbus.Subscription) {
	defer subA.Close()
	defer subC.Close()
	for {
		var m *dbus.Message
		var ok bool
		select {
		case m, ok = <-subA.C():
		case m, ok = <-subC.C():
		case <-c.Done():
			return
		}
		if !ok {
			return
		}
		if len(m.Body) < 1 {
			continue
		}
		id, isU := m.Body[0].(uint32)
		if !isU {
			continue
		}
		var ev Event
		switch {
		case m.Member == "ActionInvoked" && m.Signature == "us":
			ev = Clicked
		case m.Member == "NotificationClosed" && m.Signature == "uu":
			ev = Closed
		default:
			continue
		}
		b.mu.Lock()
		fn := b.live[id]
		if ev == Closed {
			b.forgetLocked(id)
		}
		b.mu.Unlock()
		if fn != nil {
			fn(ev)
		}
	}
}

func (b *fdoBackend) forgetLocked(id uint32) {
	if _, ok := b.live[id]; !ok {
		return
	}
	delete(b.live, id)
	for i, x := range b.order {
		if x == id {
			b.order = append(b.order[:i], b.order[i+1:]...)
			break
		}
	}
}

// Show implements Backend.
func (b *fdoBackend) Show(ctx context.Context, n Notification, events func(Event)) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	c, err := b.connect(ctx)
	if err != nil {
		return nil, ErrUnavailable
	}
	b.mu.Lock()
	markup := b.markup
	b.mu.Unlock()
	app, summary, body, hints, timeout := fdoArgs(n, markup)
	m, err := c.Call(ctx, fdoDest, fdoPath, fdoIface, "Notify", "susssasa{sv}i",
		app, uint32(0), "", summary, body, []string{"default", "Open"}, hints, timeout)
	if err != nil {
		return nil, err
	}
	if len(m.Body) != 1 {
		return nil, ErrUnavailable
	}
	id, ok := m.Body[0].(uint32)
	if !ok || id == 0 {
		return nil, ErrUnavailable
	}
	b.mu.Lock()
	if b.live == nil {
		b.live = map[uint32]func(Event){}
	}
	if len(b.order) >= maxLive {
		b.forgetLocked(b.order[0])
	}
	b.live[id] = events
	b.order = append(b.order, id)
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			_, open := b.live[id]
			b.forgetLocked(id)
			b.mu.Unlock()
			if !open {
				return // already closed by the server (or forgotten)
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
				defer cancel()
				_, _ = c.Call(ctx, fdoDest, fdoPath, fdoIface, "CloseNotification", "u", id)
			}()
		})
	}, nil
}

// fdoArgs builds the Notify arguments of n.
func fdoArgs(n Notification, markup bool) (app, summary, body string, hints map[string]dbus.Variant, timeout int32) {
	app = n.AppName
	if app == "" {
		app = brand.Name
	}
	summary = clip(n.Title, maxTitle)
	body = clip(n.Body, maxBody)
	if n.Source != "" {
		// the attribution first, as Chromium does
		if body != "" {
			body = n.Source + "\n" + body
		} else {
			body = n.Source
		}
	}
	if markup {
		body = xmlEscape(body)
	}
	hints = map[string]dbus.Variant{
		"urgency":       {Sig: "y", Value: byte(1)},
		"desktop-entry": {Sig: "s", Value: brand.AppID},
	}
	if n.Silent {
		hints["suppress-sound"] = dbus.Variant{Sig: "b", Value: true}
	}
	timeout = -1 // the server's default
	if n.Persistent {
		timeout = 0 // never expires
	}
	return
}
