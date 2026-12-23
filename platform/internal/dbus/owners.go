package dbus

import (
	"context"
	"errors"
)

// Reply and signal authentication on a message bus.
//
// The bus daemon writes the sender field of every message it routes, so a
// message's Sender is the true unique name of the connection that sent it.
// It does not stop one client from sending a method return with a guessed
// reply serial, or a signal, to another client. A reply is therefore only
// accepted from the unique name that owned the call's destination when
// the call was made (or as an error from the bus itself), and a
// subscription whose rule names a well-known sender only receives signals
// from that name's current owner. Owners of well-known names are learnt
// with GetNameOwner and then followed through NameOwnerChanged, for up to
// maxTrackedNames names. On peer-to-peer connections (Options.NoHello)
// messages carry no sender and none of this applies.

const errNameHasNoOwner = "org.freedesktop.DBus.Error.NameHasNoOwner"

// expectedSender returns the sender a reply to a call to dest must come
// from ("" when any sender is accepted: peer-to-peer connections). For a
// well-known name it resolves the owner, starting the service through the
// bus when it is activatable and not running, as sending the call would.
func (c *Conn) expectedSender(ctx context.Context, dest string) (string, error) {
	if c.opts.NoHello {
		return "", nil
	}
	if dest == "" || dest == busName {
		return busName, nil
	}
	if dest[0] == ':' {
		return dest, nil
	}
	return c.resolveOwner(ctx, dest, true)
}

// resolveOwner returns the unique name owning name. With start, a name
// without owner is activated (StartServiceByName) first.
func (c *Conn) resolveOwner(ctx context.Context, name string, start bool) (string, error) {
	e, err := c.trackName(ctx, name)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	if e.ok && e.known && e.owner != "" {
		o := e.owner
		c.mu.Unlock()
		return o, nil
	}
	c.mu.Unlock()
	owner, err := c.getNameOwner(ctx, name, e)
	if err != nil {
		return "", err
	}
	if owner == "" && start {
		m := &Message{Type: TypeMethodCall, Destination: busName, Path: busPath, Interface: busName,
			Member: "StartServiceByName", Signature: "su", Body: []any{name, uint32(0)}}
		if _, err := c.callTo(ctx, m, busName); err != nil {
			return "", err
		}
		if owner, err = c.getNameOwner(ctx, name, e); err != nil {
			return "", err
		}
	}
	if owner == "" {
		return "", NewError(errNameHasNoOwner, "no owner for "+name)
	}
	return owner, nil
}

// trackName returns the tracking entry of name, adding the
// NameOwnerChanged rule for it on first use. The entry is untracked
// (ok false) when too many names are tracked or the rule could not be
// added: its owner must then be asked for every time.
func (c *Conn) trackName(ctx context.Context, name string) (*nameOwner, error) {
	c.mu.Lock()
	e := c.owners[name]
	if e == nil {
		if len(c.owners) >= maxTrackedNames {
			c.mu.Unlock()
			return &nameOwner{}, nil
		}
		e = &nameOwner{ready: make(chan struct{})}
		c.owners[name] = e
		c.mu.Unlock()
		rule := MatchRule{Sender: busName, Path: busPath, Interface: busName, Member: "NameOwnerChanged", Args: map[int]string{0: name}}
		m := &Message{Type: TypeMethodCall, Destination: busName, Path: busPath, Interface: busName,
			Member: "AddMatch", Signature: "s", Body: []any{rule.String()}}
		_, err := c.callTo(ctx, m, busName)
		c.mu.Lock()
		if err == nil {
			e.ok = true
		} else if c.owners[name] == e {
			delete(c.owners, name) // try again next time
		}
		close(e.ready)
		c.mu.Unlock()
		return e, nil
	}
	c.mu.Unlock()
	select {
	case <-e.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, ErrClosed
	}
	return e, nil
}

// getNameOwner asks the bus for name's owner ("" when it has none) and
// records the answer in e unless a NameOwnerChanged signal arrived
// meanwhile: messages from the bus are ordered, so that signal is at
// least as recent as the answer.
func (c *Conn) getNameOwner(ctx context.Context, name string, e *nameOwner) (string, error) {
	c.mu.Lock()
	seq := e.seq
	c.mu.Unlock()
	m := &Message{Type: TypeMethodCall, Destination: busName, Path: busPath, Interface: busName,
		Member: "GetNameOwner", Signature: "s", Body: []any{name}}
	r, err := c.callTo(ctx, m, busName)
	owner := ""
	if err != nil {
		var de *Error
		if !errors.As(err, &de) || de.Name != errNameHasNoOwner {
			return "", err
		}
	} else {
		s, ok := bodyString(r, 0)
		if !ok || !validBusName(s) || s[0] != ':' {
			return "", errors.New("dbus: bad GetNameOwner reply")
		}
		owner = s
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !e.ok {
		return owner, nil
	}
	if e.seq == seq {
		e.owner, e.known = owner, true
	}
	return e.owner, nil
}

// watchName makes sure name's owner is followed (for a subscription whose
// rule names it as sender). A name without owner is fine: its signals are
// accepted once somebody owns it.
func (c *Conn) watchName(ctx context.Context, name string) error {
	e, err := c.trackName(ctx, name)
	if err != nil {
		return err
	}
	if !e.ok {
		return errors.New("dbus: cannot follow the owner of " + name)
	}
	_, err = c.getNameOwner(ctx, name, e)
	return err
}

// nameOwnerChangedLocked updates the owner of a tracked name from a
// NameOwnerChanged signal sent by the bus. c.mu held.
func (c *Conn) nameOwnerChangedLocked(m *Message) {
	if m.Interface != busName || m.Member != "NameOwnerChanged" || m.Path != busPath || m.Signature != "sss" || len(m.Body) != 3 {
		return
	}
	name, _ := m.Body[0].(string)
	owner, _ := m.Body[2].(string)
	e := c.owners[name]
	if e == nil || (owner != "" && (!validBusName(owner) || owner[0] != ':')) {
		return
	}
	e.owner, e.known = owner, true
	e.seq++
}

// senderMatchesLocked reports whether a signal from sender satisfies a
// rule's sender (see the comment at the top of this file). c.mu held.
func (c *Conn) senderMatchesLocked(want, sender string) bool {
	if want == "" || sender == want {
		return true
	}
	if want[0] == ':' || want == busName {
		return false
	}
	if c.opts.NoHello {
		return true // peer-to-peer: no senders
	}
	e := c.owners[want]
	return e != nil && e.known && e.owner != "" && e.owner == sender
}
