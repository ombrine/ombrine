package dbus

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// MatchRule selects signals. Empty fields match anything. Args matches
// string arguments by position (arg0…arg63).
type MatchRule struct {
	Sender        string
	Path          ObjectPath
	PathNamespace ObjectPath
	Interface     string
	Member        string
	Args          map[int]string
}

// String renders the rule in the bus's match-rule syntax.
func (r MatchRule) String() string {
	parts := []string{"type='signal'"}
	add := func(k, v string) {
		if v != "" {
			parts = append(parts, k+"="+quoteMatch(v))
		}
	}
	add("sender", r.Sender)
	add("path", string(r.Path))
	add("path_namespace", string(r.PathNamespace))
	add("interface", r.Interface)
	add("member", r.Member)
	idx := make([]int, 0, len(r.Args))
	for i := range r.Args {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		parts = append(parts, fmt.Sprintf("arg%d=%s", i, quoteMatch(r.Args[i])))
	}
	return strings.Join(parts, ",")
}

// quoteMatch quotes a match-rule value: inside single quotes everything is
// literal, and a quote is written as '\”.
func quoteMatch(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

func (r MatchRule) validate() error {
	if r.Sender != "" && !validBusName(r.Sender) {
		return errors.New("dbus: invalid sender in match rule")
	}
	if r.Path != "" && !validObjectPath(string(r.Path)) {
		return errors.New("dbus: invalid path in match rule")
	}
	if r.PathNamespace != "" && !validObjectPath(string(r.PathNamespace)) {
		return errors.New("dbus: invalid path_namespace in match rule")
	}
	if r.Path != "" && r.PathNamespace != "" {
		return errors.New("dbus: path and path_namespace are exclusive")
	}
	if r.Interface != "" && !validInterfaceName(r.Interface) {
		return errors.New("dbus: invalid interface in match rule")
	}
	if r.Member != "" && !validMemberName(r.Member) {
		return errors.New("dbus: invalid member in match rule")
	}
	for i, v := range r.Args {
		if i < 0 || i > 63 || !validString(v) || len(v) > 1024 {
			return errors.New("dbus: invalid arg in match rule")
		}
	}
	return nil
}

// Matches reports whether the signal m satisfies the rule. Sender is only
// compared when it is a unique name or the bus: signals from the owner of
// a well-known name arrive with the owner's unique name, which a rule
// does not know. A Conn checks such senders against the name's current
// owner before delivering to a subscription.
func (r MatchRule) Matches(m *Message) bool {
	if r.Sender != "" && (r.Sender[0] == ':' || r.Sender == busName) && m.Sender != r.Sender {
		return false
	}
	return r.matchesExceptSender(m)
}

func (r MatchRule) matchesExceptSender(m *Message) bool {
	if m.Type != TypeSignal {
		return false
	}
	if r.Path != "" && m.Path != r.Path {
		return false
	}
	if ns := r.PathNamespace; ns != "" && ns != "/" && m.Path != ns && !strings.HasPrefix(string(m.Path), string(ns)+"/") {
		return false
	}
	if r.Interface != "" && m.Interface != r.Interface {
		return false
	}
	if r.Member != "" && m.Member != r.Member {
		return false
	}
	for i, want := range r.Args {
		if i >= len(m.Body) {
			return false
		}
		s, ok := m.Body[i].(string)
		if !ok || s != want {
			return false
		}
	}
	return true
}

// Subscription delivers the signals matching a rule.
type Subscription struct {
	c       *Conn
	rule    MatchRule
	ch      chan *Message
	closed  bool
	dropped int
	// sizes holds the wire sizes of the signals sent on ch that may not
	// have been received yet, oldest first: ch has one producer
	// (dispatch, under c.mu), so the first len(sizes)-len(ch) of them have
	// been received.
	sizes []int
	bytes int
}

// C returns the channel signals are delivered on. It is closed when the
// subscription or the connection is closed. Signals are dropped (Dropped)
// when the reader falls more than 64 behind, or when the signals waiting
// in all subscriptions of the connection reach 4 MiB.
func (s *Subscription) C() <-chan *Message { return s.ch }

// Dropped returns the number of signals dropped because C was full.
func (s *Subscription) Dropped() int {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	return s.dropped
}

func (s *Subscription) closeLocked() {
	if !s.closed {
		s.closed = true
		close(s.ch)
		s.c.sigBytes -= s.bytes
		s.bytes, s.sizes = 0, nil
	}
}

// settleLocked releases the budget of the signals the reader has taken.
func (s *Subscription) settleLocked() {
	got := len(s.sizes) - len(s.ch)
	if got <= 0 {
		return
	}
	for _, n := range s.sizes[:got] {
		s.bytes -= n
		s.c.sigBytes -= n
	}
	s.sizes = append(s.sizes[:0], s.sizes[got:]...)
}

// pushLocked queues m on s if the subscription and the connection have
// room (in messages and bytes), else counts a drop. c.mu held.
func (s *Subscription) pushLocked(m *Message, size int) {
	if s.closed {
		return
	}
	c := s.c
	s.settleLocked()
	if c.sigBytes+size > sigQueueBytes {
		for o := range c.subs {
			o.settleLocked()
		}
	}
	if len(s.ch) >= cap(s.ch) || c.sigBytes+size > sigQueueBytes {
		s.dropped++
		return
	}
	s.ch <- m // cannot block: one producer, room checked
	s.sizes = append(s.sizes, size)
	s.bytes += size
	c.sigBytes += size
}

// Close removes the subscription (and its bus match rule, best effort).
func (s *Subscription) Close() {
	c := s.c
	c.mu.Lock()
	if s.closed {
		c.mu.Unlock()
		return
	}
	delete(c.subs, s)
	s.closeLocked()
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		c.Call(ctx, busName, busPath, busName, "RemoveMatch", "s", s.rule.String())
	}()
}

// Subscribe adds the match rule on the bus (AddMatch) and returns a
// subscription receiving the matching signals. When the rule names a
// well-known sender, only signals from the name's current owner are
// delivered.
func (c *Conn) Subscribe(ctx context.Context, rule MatchRule) (*Subscription, error) {
	s, err := c.SubscribeLocal(rule)
	if err != nil {
		return nil, err
	}
	_, err = c.Call(ctx, busName, busPath, busName, "AddMatch", "s", rule.String())
	if err == nil && wellKnown(rule.Sender) && !c.opts.NoHello {
		err = c.watchName(ctx, rule.Sender)
	}
	if err != nil {
		c.mu.Lock()
		delete(c.subs, s)
		s.closeLocked()
		c.mu.Unlock()
		return nil, err
	}
	return s, nil
}

// SubscribeLocal returns a subscription for signals that reach this
// connection anyway (peer-to-peer connections, or signals addressed to
// us), without calling AddMatch. On a bus, a well-known sender in the
// rule only matches once its owner is followed (see Subscribe).
func (c *Conn) SubscribeLocal(rule MatchRule) (*Subscription, error) {
	if err := rule.validate(); err != nil {
		return nil, err
	}
	s := &Subscription{c: c, rule: rule, ch: make(chan *Message, subQueueLen)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, ErrClosed
	}
	if len(c.subs) >= maxSubscriptions {
		return nil, errors.New("dbus: too many subscriptions")
	}
	c.subs[s] = struct{}{}
	return s, nil
}
