package v4l2

import (
	"bytes"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// Hotplug: the kernel's KOBJECT_UEVENT netlink messages (device_linux.go)
// filtered to the video4linux subsystem, or polling of /dev when the
// socket is unavailable. Bursts (a camera brings two nodes, udev adds
// links afterwards) are coalesced into one notification.

const (
	maxUevent       = 8192 // bytes of one message (the kernel's limit is 2048)
	maxUeventFields = 128
)

// uevent is the part of a kernel uevent this package uses.
type uevent struct {
	action, devpath, subsystem, devname string
}

// parseUevent parses "ACTION@DEVPATH\0KEY=VALUE\0...". Messages relayed
// by udev ("libudev" header) and malformed ones are refused.
func parseUevent(b []byte) (uevent, bool) {
	var u uevent
	if len(b) == 0 || len(b) > maxUevent {
		return u, false
	}
	head, rest, _ := bytes.Cut(b, []byte{0})
	at := bytes.IndexByte(head, '@')
	if at <= 0 || bytes.HasPrefix(head, []byte("libudev")) {
		return u, false
	}
	u.action, u.devpath = string(head[:at]), string(head[at+1:])
	for n := 0; len(rest) > 0 && n < maxUeventFields; n++ {
		var f []byte
		f, rest, _ = bytes.Cut(rest, []byte{0})
		k, v, ok := bytes.Cut(f, []byte{'='})
		if !ok {
			continue
		}
		switch string(k) {
		case "ACTION":
			u.action = string(v)
		case "SUBSYSTEM":
			u.subsystem = string(v)
		case "DEVNAME":
			u.devname = string(v)
		case "DEVPATH":
			u.devpath = string(v)
		}
	}
	return u, true
}

// relevant reports whether a uevent changes the camera list.
func (u uevent) relevant() bool {
	if u.subsystem != "video4linux" {
		return false
	}
	switch u.action {
	case "add", "remove", "change", "bind", "unbind":
		return true
	}
	return false
}

// coalescer turns bursts of triggers into one fire after delay.
type coalescer struct {
	delay time.Duration
	after func(time.Duration, func())
	fire  func()

	mu      sync.Mutex
	pending bool
}

func (c *coalescer) trigger() {
	c.mu.Lock()
	if c.pending {
		c.mu.Unlock()
		return
	}
	c.pending = true
	c.mu.Unlock()
	c.after(c.delay, func() {
		c.mu.Lock()
		c.pending = false
		c.mu.Unlock()
		c.fire()
	})
}

// watchHub shares one OS listener among Watch callers.
type watchHub struct {
	mu   sync.Mutex
	ws   ptypes.Watchers
	stop chan struct{}
	co   *coalescer
}

func (e *env) watch(fn func()) func() {
	h := &e.hub
	h.mu.Lock()
	wcancel, _ := h.ws.Add(fn)
	if h.stop == nil {
		if h.co == nil {
			h.co = &coalescer{delay: e.coalesce, after: e.after, fire: h.ws.Notify}
		}
		stop := make(chan struct{})
		h.stop = stop
		trigger := h.co.trigger
		go func() {
			defer func() { recover() }()
			e.watchSrc(stop, trigger)
		}()
	}
	h.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			wcancel()
			h.mu.Lock()
			if h.ws.Len() == 0 && h.stop != nil {
				close(h.stop)
				h.stop = nil
			}
			h.mu.Unlock()
		})
	}
}

// pollSource triggers when list() changes, checking every interval.
func pollSource(list func() []string, interval time.Duration, stop <-chan struct{}, trigger func()) {
	prev := list()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		cur := list()
		if !equalStrings(prev, cur) {
			trigger()
		}
		prev = cur
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
