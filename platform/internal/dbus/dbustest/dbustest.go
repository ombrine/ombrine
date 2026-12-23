// Package dbustest is an in-process fake D-Bus message bus for tests of
// code built on platform/internal/dbus: it listens on a Unix socket,
// answers the SASL handshake, Hello, AddMatch and RemoveMatch, routes
// method calls to per-method handlers and lets a test send signals, method
// calls or raw (hostile) bytes to the client.
//
// Name ownership: every well-known name is owned by the unique name
// DefaultOwner unless SetOwner says otherwise; GetNameOwner and
// StartServiceByName answer accordingly, and replies to calls made to a
// name come from its owner, as on a real bus.
//
// It is a test helper: it is not hardened and must not be linked into the
// browser.
package dbustest

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/dbus"
)

// Handler serves one method call; it replies with p.Reply, p.ReplyError
// or p.WriteRaw (or not at all, to test timeouts).
type Handler func(p *Peer, call *dbus.Message)

// DefaultOwner is the unique name that owns every well-known name not
// set with SetOwner.
const DefaultOwner = ":1.0"

// Bus is a fake message bus.
type Bus struct {
	// Addr is the bus address to pass to dbus.Dial.
	Addr string

	ln       net.Listener
	mu       sync.Mutex
	auth     func(r *bufio.Reader, w io.Writer) error
	owners   map[string]string
	handlers map[string]Handler
	peers    []*Peer
	matches  []string
	calls    []*dbus.Message
	peerCh   chan *Peer
	next     int
}

// New starts a fake bus; it is closed at the end of the test.
func New(t testing.TB) *Bus {
	t.Helper()
	dir, err := os.MkdirTemp("", "dbt")
	if err != nil {
		t.Fatal(err)
	}
	// Not t.TempDir: socket paths must stay under the 108-byte sun_path limit.
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "bus")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bus{
		Addr:     "unix:path=" + path,
		ln:       ln,
		handlers: map[string]Handler{},
		owners:   map[string]string{},
		peerCh:   make(chan *Peer, 16),
	}
	t.Cleanup(b.Close)
	go b.accept()
	return b
}

// Close stops the bus and drops every connection.
func (b *Bus) Close() {
	b.ln.Close()
	b.mu.Lock()
	peers := b.peers
	b.mu.Unlock()
	for _, p := range peers {
		p.Close()
	}
}

// SetAuth replaces the server side of the SASL handshake for the
// connections accepted from now on. It reads the client's lines from r
// and writes replies to w.
func (b *Bus) SetAuth(auth func(r *bufio.Reader, w io.Writer) error) {
	b.mu.Lock()
	b.auth = auth
	b.mu.Unlock()
}

// SetOwner makes unique (a ":1.n" name, or "" for nobody) the owner of
// the well-known name, and sends NameOwnerChanged to every client.
func (b *Bus) SetOwner(name, unique string) {
	b.mu.Lock()
	old := b.ownerLocked(name)
	b.owners[name] = unique
	peers := append([]*Peer(nil), b.peers...)
	b.mu.Unlock()
	for _, p := range peers {
		p.Send(&dbus.Message{Type: dbus.TypeSignal, Sender: busName, Path: "/org/freedesktop/DBus", Interface: busName,
			Member: "NameOwnerChanged", Signature: "sss", Body: []any{name, old, unique}})
	}
}

// Owner returns the unique name owning name ("" for nobody).
func (b *Bus) Owner(name string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ownerLocked(name)
}

func (b *Bus) ownerLocked(name string) string {
	if strings.HasPrefix(name, ":") {
		return name
	}
	if name == busName {
		return busName
	}
	if o, ok := b.owners[name]; ok {
		return o
	}
	return DefaultOwner
}

const busName = "org.freedesktop.DBus"

// Handle routes calls to iface.member to h.
func (b *Bus) Handle(iface, member string, h Handler) {
	b.mu.Lock()
	b.handlers[iface+"."+member] = h
	b.mu.Unlock()
}

// Handler returns the handler of iface.member (nil if none), so that a
// test can wrap it.
func (b *Bus) Handler(iface, member string) Handler {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.handlers[iface+"."+member]
}

// Matches returns the match rules added so far, except the rules for
// NameOwnerChanged that a client adds to follow name owners.
func (b *Bus) Matches() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, m := range b.matches {
		if !strings.Contains(m, "member='NameOwnerChanged'") {
			out = append(out, m)
		}
	}
	return out
}

// Calls returns the method calls received so far (bus methods included).
func (b *Bus) Calls() []*dbus.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*dbus.Message(nil), b.calls...)
}

// WaitPeer returns the next client that completed the handshake.
func (b *Bus) WaitPeer(timeout time.Duration) (*Peer, error) {
	select {
	case p := <-b.peerCh:
		return p, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("dbustest: no client connected within %v", timeout)
	}
}

func (b *Bus) accept() {
	for {
		c, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.mu.Lock()
		b.next++
		p := &Peer{bus: b, conn: c, Name: fmt.Sprintf(":1.%d", b.next), r: bufio.NewReader(c)}
		b.peers = append(b.peers, p)
		b.mu.Unlock()
		go p.serve()
	}
}

// Peer is one client connection to the fake bus.
type Peer struct {
	Name string // the unique name Hello returns

	bus     *Bus
	conn    net.Conn
	r       *bufio.Reader
	wmu     sync.Mutex
	serial  uint32
	pending map[uint32]chan *dbus.Message
}

// Close drops the connection.
func (p *Peer) Close() { p.conn.Close() }

func defaultAuth(r *bufio.Reader, w io.Writer) error {
	nul, err := r.ReadByte()
	if err != nil || nul != 0 {
		return fmt.Errorf("dbustest: no leading NUL")
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "AUTH EXTERNAL ") {
		io.WriteString(w, "REJECTED EXTERNAL\r\n")
		return fmt.Errorf("dbustest: unexpected %q", line)
	}
	io.WriteString(w, "OK 0123456789abcdef0123456789abcdef\r\n")
	line, err = r.ReadString('\n')
	if err != nil {
		return err
	}
	if line != "BEGIN\r\n" {
		return fmt.Errorf("dbustest: expected BEGIN, got %q", line)
	}
	return nil
}

func (p *Peer) serve() {
	defer p.conn.Close()
	p.bus.mu.Lock()
	auth := p.bus.auth
	p.bus.mu.Unlock()
	if auth == nil {
		auth = defaultAuth
	}
	if err := auth(p.r, p.conn); err != nil {
		return
	}
	announced := false
	for {
		m, err := dbus.ReadMessage(p.r, 64<<20)
		if err != nil {
			if dbus.IsInvalid(err) {
				continue
			}
			return
		}
		if m.Type == dbus.TypeMethodReturn || m.Type == dbus.TypeError {
			p.wmu.Lock()
			ch := p.pending[m.ReplySerial]
			delete(p.pending, m.ReplySerial)
			p.wmu.Unlock()
			if ch != nil {
				ch <- m
			}
			continue
		}
		if m.Type != dbus.TypeMethodCall {
			continue
		}
		p.bus.mu.Lock()
		p.bus.calls = append(p.bus.calls, m)
		h := p.bus.handlers[m.Interface+"."+m.Member]
		p.bus.mu.Unlock()
		if h != nil {
			h(p, m)
			continue
		}
		if m.Destination == "org.freedesktop.DBus" {
			switch m.Member {
			case "Hello":
				p.Reply(m, "s", p.Name)
				if !announced {
					announced = true
					p.bus.peerCh <- p
				}
				continue
			case "GetNameOwner":
				name, _ := m.Body[0].(string)
				if o := p.bus.Owner(name); o != "" {
					p.Reply(m, "s", o)
				} else {
					p.ReplyError(m, "org.freedesktop.DBus.Error.NameHasNoOwner", "no owner")
				}
				continue
			case "StartServiceByName":
				name, _ := m.Body[0].(string)
				if p.bus.Owner(name) != "" {
					p.Reply(m, "u", uint32(2))
				} else {
					p.ReplyError(m, "org.freedesktop.DBus.Error.ServiceUnknown", "not activatable")
				}
				continue
			case "AddMatch", "RemoveMatch":
				if len(m.Body) == 1 {
					if s, ok := m.Body[0].(string); ok && m.Member == "AddMatch" {
						p.bus.mu.Lock()
						p.bus.matches = append(p.bus.matches, s)
						p.bus.mu.Unlock()
					}
				}
				p.Reply(m, "")
				continue
			}
		}
		if m.Flags&dbus.FlagNoReplyExpected == 0 {
			p.ReplyError(m, dbus.ErrNameUnknownMethod, "no such method")
		}
	}
}

// Send sends m to the client (serial assigned; Sender defaults to
// DefaultOwner).
func (p *Peer) Send(m *dbus.Message) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	p.serial++
	if m.Sender == "" {
		m.Sender = ":1.0"
	}
	if m.Destination == "" && m.Type != dbus.TypeSignal {
		m.Destination = p.Name
	}
	b, err := dbus.EncodeMessage(m, p.serial)
	if err != nil {
		return err
	}
	_, err = p.conn.Write(b)
	return err
}

// Reply answers call, as the owner of the call's destination.
func (p *Peer) Reply(call *dbus.Message, sig dbus.Signature, body ...any) error {
	return p.Send(&dbus.Message{Type: dbus.TypeMethodReturn, ReplySerial: call.Serial, Sender: p.replySender(call), Signature: sig, Body: body})
}

// ReplyError answers call with an error, as the owner of the call's
// destination.
func (p *Peer) ReplyError(call *dbus.Message, name, msg string) error {
	return p.Send(&dbus.Message{Type: dbus.TypeError, ReplySerial: call.Serial, ErrorName: name, Sender: p.replySender(call), Signature: "s", Body: []any{msg}})
}

func (p *Peer) replySender(call *dbus.Message) string {
	if call.Destination == "" {
		return busName
	}
	if o := p.bus.Owner(call.Destination); o != "" {
		return o
	}
	return busName // the bus answers for a name nobody owns
}

// Signal sends a signal from sender (":1.0" when empty).
func (p *Peer) Signal(sender string, path dbus.ObjectPath, iface, member string, sig dbus.Signature, body ...any) error {
	return p.Send(&dbus.Message{Type: dbus.TypeSignal, Sender: sender, Path: path, Interface: iface, Member: member, Signature: sig, Body: body})
}

// Call sends a method call to the client and waits (5 s) for its reply
// (a method return or an error message).
func (p *Peer) Call(path dbus.ObjectPath, iface, member string, sig dbus.Signature, body ...any) (*dbus.Message, error) {
	return p.CallFlags(0, path, iface, member, sig, body...)
}

// CallFlags is Call with message flags (FlagNoReplyExpected returns nil
// at once).
func (p *Peer) CallFlags(flags byte, path dbus.ObjectPath, iface, member string, sig dbus.Signature, body ...any) (*dbus.Message, error) {
	ch := make(chan *dbus.Message, 1)
	m := &dbus.Message{Type: dbus.TypeMethodCall, Flags: flags, Path: path, Interface: iface, Member: member, Signature: sig, Body: body, Destination: p.Name}
	p.wmu.Lock()
	p.serial++
	serial := p.serial
	m.Sender = ":1.0"
	b, err := dbus.EncodeMessage(m, serial)
	if err == nil {
		if p.pending == nil {
			p.pending = map[uint32]chan *dbus.Message{}
		}
		p.pending[serial] = ch
		_, err = p.conn.Write(b)
	}
	p.wmu.Unlock()
	if err != nil || flags&dbus.FlagNoReplyExpected != 0 {
		return nil, err
	}
	select {
	case r := <-ch:
		return r, nil
	case <-time.After(5 * time.Second):
		return nil, fmt.Errorf("dbustest: no reply to %s.%s", iface, member)
	}
}

// WriteRaw writes b to the client as is (hostile input).
func (p *Peer) WriteRaw(b []byte) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, err := p.conn.Write(b)
	return err
}

// NextSerial returns a fresh serial for hand-built raw messages.
func (p *Peer) NextSerial() uint32 {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	p.serial++
	return p.serial
}
